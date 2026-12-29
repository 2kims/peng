//! peng's SQLite migration engine: the cross-process lock, bookkeeping,
//! Up, Down, Status, Drift and foreign-key-off runs, on a bundled SQLite
//! 3.54.1 built with the same compile options as the Go engine's driver.
//!
//! Behavior: `docs/rust-compat-contract.md`. A Go engine and this engine
//! can work on the same database file in either order.
//!
//! This file is frozen in R-0 and owned by the coordinator. Modules:
//!
//! | Module | Task |
//! |---|---|
//! | `lock` | R-a4 |
//! | `engine`, `store`, `fk`, `conn`, `ffi` (the only unsafe code) | R-b |
//!
//! ```no_run
//! use peng_sqlite::{DirSource, Migrator, Options};
//! let m = Migrator::new("sqlite:app.db", DirSource("migrations".into()), Options::default())?;
//! let out = m.up();
//! if let Some(err) = out.error { eprintln!("{err}"); }
//! # Ok::<(), peng_sqlite::Error>(())
//! ```

mod adopt;
mod conn;
mod engine;
mod ffi;
mod fk;
mod lock;
mod order;
mod store;

use std::fmt;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;

pub use peng_core::{
    Category, DirSource, EmbeddedMigration, Error, Fields, Issue, MemorySource, Migration,
    MigrationId, MigrationSource, OrderedSource, ParsedDsn, StaticSource, TxLock, Violation,
};

/// What Up does with pending migrations older than the head (contract 5.3).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum OutOfOrder {
    /// Refuse before applying anything (the default).
    #[default]
    Error,
    /// Apply them in version order with the rest.
    Warn,
}

/// What an opt-in Up guard ([`Options::newer`],
/// [`Options::checksum_changed`]) does when its condition holds.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Policy {
    /// Fail Up before any migration is applied.
    Error,
    /// Report it in [`UpOutcome::warnings`] and proceed.
    Warn,
}

/// Cancels a running operation: a lock wait stops, and a running SQL
/// statement is interrupted (`sqlite3_interrupt`). Clones share state.
#[derive(Clone, Default)]
pub struct CancelToken {
    inner: Arc<CancelInner>,
}

#[derive(Default)]
struct CancelInner {
    cancelled: AtomicBool,
    next_id: AtomicU64,
    interrupts: Mutex<Vec<(u64, rusqlite::InterruptHandle)>>,
}

impl CancelToken {
    /// A token that is not cancelled.
    pub fn new() -> CancelToken {
        CancelToken::default()
    }

    /// Cancels: sets the flag and interrupts every registered connection.
    pub fn cancel(&self) {
        self.inner.cancelled.store(true, Ordering::SeqCst);
        let handles = self
            .inner
            .interrupts
            .lock()
            .unwrap_or_else(|e| e.into_inner());
        for (_, h) in handles.iter() {
            h.interrupt();
        }
    }

    /// Whether [`CancelToken::cancel`] was called.
    pub fn is_cancelled(&self) -> bool {
        self.inner.cancelled.load(Ordering::SeqCst)
    }

    /// Registers a connection to interrupt on cancel until the guard drops.
    /// If the token is already cancelled the connection is interrupted now.
    #[allow(dead_code)] // used by the engine (R-b)
    pub(crate) fn register(&self, handle: rusqlite::InterruptHandle) -> InterruptGuard {
        let id = self.inner.next_id.fetch_add(1, Ordering::SeqCst);
        if self.is_cancelled() {
            handle.interrupt();
        }
        self.inner
            .interrupts
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .push((id, handle));
        InterruptGuard {
            token: self.clone(),
            id,
        }
    }
}

impl fmt::Debug for CancelToken {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("CancelToken")
            .field("cancelled", &self.is_cancelled())
            .finish()
    }
}

/// Unregisters a connection from a [`CancelToken`] when dropped.
#[derive(Debug)]
pub(crate) struct InterruptGuard {
    token: CancelToken,
    id: u64,
}

impl Drop for InterruptGuard {
    fn drop(&mut self) {
        let mut v = self
            .token
            .inner
            .interrupts
            .lock()
            .unwrap_or_else(|e| e.into_inner());
        v.retain(|(id, _)| *id != self.id);
    }
}

/// Options for a [`Migrator`].
#[derive(Debug, Clone, Default)]
pub struct Options {
    pub out_of_order: OutOfOrder,
    /// Bound on the wait for the cross-process lock; `None` waits forever.
    pub lock_timeout: Option<Duration>,
    pub cancel: Option<CancelToken>,
    /// Directory a relative database path resolves against; `None` means
    /// the working directory.
    pub base_dir: Option<PathBuf>,
    /// Up and Status fail (`migrations_dir`) when the source holds no
    /// migrations, or its directory does not exist, before anything is
    /// created.
    pub require_migrations: bool,
    /// Up: an applied version above the highest migration
    /// (`newer_database`). `None` is off.
    pub newer: Option<Policy>,
    /// Up: an applied migration whose up body changed (`drift`). `None` is
    /// off.
    pub checksum_changed: Option<Policy>,
    /// Up applies every pending migration in one transaction; nothing is
    /// applied on failure.
    pub atomic: bool,
    /// Up, on a development database with a migration order file: also
    /// apply migrations that are not in the file yet, after the others,
    /// and ones the database should have had before what it already has.
    pub dev: bool,
    /// A missing migration order file is an error (`migration_order`).
    pub require_order: bool,
}

/// One step of a running [`Migrator::up_with_progress`] (contract 1.1,
/// issue #11). Events arrive in order: [`Progress::LockWait`], then
/// [`Progress::LockAcquired`] once the lock is held, then for each pending
/// migration [`Progress::MigrationStarted`] and, when its transaction has
/// committed, [`Progress::MigrationApplied`]. A run that fails stops
/// reporting where it failed.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
#[non_exhaustive]
pub enum Progress<'a> {
    /// About to wait for the cross-process lock; `timeout` is
    /// [`Options::lock_timeout`] (`None` waits forever). Reported before
    /// the first attempt, so also when the lock is free.
    LockWait { timeout: Option<Duration> },
    /// The lock is held.
    LockAcquired,
    /// A migration's transaction is about to start.
    MigrationStarted { version: &'a str, name: &'a str },
    /// A migration's transaction committed. `duration` is the wall time
    /// from its start event to the commit; with `atomic`, which commits
    /// once after every body, it is the body's own time and the commit is
    /// in no event's duration.
    MigrationApplied {
        version: &'a str,
        name: &'a str,
        duration: Duration,
    },
}

/// Result of [`Migrator::up`]: the migrations applied, in order, and the
/// error that stopped it, if any. Both can be set.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct UpOutcome {
    pub applied: Vec<MigrationId>,
    pub error: Option<Error>,
    /// The errors of guards set to [`Policy::Warn`].
    pub warnings: Vec<Error>,
}

/// What [`Migrator::adopt`] records migrations through (contract 5.11).
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Adopt {
    /// The migration whose counter is the database's `PRAGMA
    /// user_version` (counter versions only).
    FromUserVersion,
    /// The migration with exactly this version, of any naming: every
    /// migration that sorts at or below it in byte order is adopted.
    Through(String),
}

/// Result of [`Migrator::adopt`]: the migrations recorded as applied, in
/// version order (empty for a no-op), or the error.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct AdoptOutcome {
    pub adopted: Vec<MigrationId>,
    pub error: Option<Error>,
}

/// Result of [`Migrator::down`].
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DownOutcome {
    pub reverted: Option<MigrationId>,
    pub error: Option<Error>,
}

/// One entry of [`Migrator::status`] (contract section 2).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct MigrationStatus {
    pub version: String,
    pub name: String,
    pub applied: bool,
    /// Go `time.RFC3339Nano` in UTC; `None` when pending.
    pub applied_at: Option<String>,
    pub duration_ms: i64,
    pub checksum_changed: bool,
    pub out_of_order: bool,
    /// Not in the migration order file yet.
    pub unordered: bool,
    pub applied_checksum: String,
    pub current_checksum: String,
}

/// Drift issue kinds (contract 5.10).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DriftKind {
    ChecksumChanged,
    Orphaned,
    OutOfOrder,
    /// A line of the migration order file does not match the migrations.
    OrderMismatch,
}

impl DriftKind {
    /// The contract name.
    pub const fn as_str(self) -> &'static str {
        match self {
            DriftKind::ChecksumChanged => "checksum_changed",
            DriftKind::Orphaned => "orphaned",
            DriftKind::OutOfOrder => "out_of_order",
            DriftKind::OrderMismatch => "order_mismatch",
        }
    }
}

/// One drift issue.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DriftIssue {
    pub kind: DriftKind,
    pub version: String,
    pub name: String,
    pub detail: String,
}

/// Result of [`Migrator::drift`].
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DriftReport {
    pub issues: Vec<DriftIssue>,
}

impl DriftIssue {
    /// The issue as an error field (`drift` errors, contract 4).
    pub fn to_issue(&self) -> Issue {
        Issue {
            kind: self.kind.as_str().to_owned(),
            version: self.version.clone(),
            name: self.name.clone(),
            detail: self.detail.clone(),
        }
    }
}

impl DriftReport {
    /// A `drift` error carrying the issues, `None` for a clean report
    /// (`drift --exit-code`; Go `sqlite.DriftReportError`).
    pub fn error(&self) -> Option<Error> {
        if self.issues.is_empty() {
            return None;
        }
        let issues = self.issues.iter().map(DriftIssue::to_issue).collect();
        Some(
            Error::new(
                Category::Drift,
                format!(
                    "peng/sqlite: drift detected: {} issue(s)",
                    self.issues.len()
                ),
            )
            .with(|f| f.issues = issues),
        )
    }
}

/// Runs migrations from one source against one database file.
pub struct Migrator {
    /// As reported (lossy UTF-8, as Go's JSON writes it).
    pub(crate) normalized_dsn: String,
    /// As Go's string holds it: what the engine opens and locks.
    pub(crate) normalized_bytes: Vec<u8>,
    pub(crate) db: ParsedDsn,
    pub(crate) source: Box<dyn MigrationSource>,
    pub(crate) options: Options,
}

impl fmt::Debug for Migrator {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("Migrator")
            .field("dsn", &self.normalized_dsn)
            .field("source", &self.source.describe())
            .field("options", &self.options)
            .finish()
    }
}

impl Migrator {
    /// Normalizes `dsn` (contract 5.9) and prepares a migrator. Nothing is
    /// opened or created until an operation runs.
    pub fn new(
        dsn: &str,
        source: impl MigrationSource + 'static,
        options: Options,
    ) -> Result<Migrator, Error> {
        // A SQLite built without peng's flags (a crate outside rs/ that did
        // not set LIBSQLITE3_FLAGS) fails here, before any file is touched.
        crate::conn::check_sqlite_build()?;
        let normalized_bytes = peng_core::normalize_dsn_bytes(dsn, options.base_dir.as_deref())?;
        let db = peng_core::parse_normalized_dsn_bytes(&normalized_bytes)?;
        Ok(Migrator {
            normalized_dsn: peng_core::go_lossy_utf8(&normalized_bytes),
            normalized_bytes,
            db,
            source: Box::new(source),
            options,
        })
    }

    /// The normalized DSN.
    pub fn normalized_dsn(&self) -> &str {
        &self.normalized_dsn
    }

    /// The database file path.
    pub fn database_path(&self) -> &Path {
        &self.db.path
    }

    /// Applies every pending migration (contract 5.3).
    pub fn up(&self) -> UpOutcome {
        engine::up(self, None)
    }

    /// [`Migrator::up`], calling `observer` on the calling thread at each
    /// step (see [`Progress`]). The observer cannot change the run; it
    /// runs while the lock (and, for `MigrationApplied`, no transaction)
    /// is held, so it should return quickly.
    pub fn up_with_progress(&self, observer: &mut dyn FnMut(Progress<'_>)) -> UpOutcome {
        engine::up(self, Some(observer))
    }

    /// Reverts the most recently applied migration (contract 5.4).
    pub fn down(&self) -> DownOutcome {
        engine::down(self)
    }

    /// Takes over a database another runner built with counter versions
    /// (contract 5.11): under the lock, in one transaction, records every
    /// migration whose version is at most N (`PRAGMA user_version` or the
    /// given version) as applied, with the checksum Up records, without
    /// running it. A no-op when the file is missing or empty (nothing is
    /// created), when bookkeeping already has rows, or when N is 0.
    pub fn adopt(&self, how: Adopt) -> AdoptOutcome {
        adopt::adopt(self, how)
    }

    /// Every migration with its applied state (contract 5.10). Never
    /// creates the database or takes the lock.
    pub fn status(&self) -> Result<Vec<MigrationStatus>, Error> {
        engine::status(self)
    }

    /// Drift between the database and the migrations (contract 5.10).
    pub fn drift(&self) -> Result<DriftReport, Error> {
        engine::drift(self)
    }
}

/// Engine and SQLite build information (`version` command).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EngineInfo {
    pub engine_version: String,
    pub sqlite_version: String,
    pub compile_options: Vec<String>,
}

/// This engine's version, its SQLite version and `PRAGMA compile_options`.
pub fn engine_info() -> Result<EngineInfo, Error> {
    let sql_err = |e: rusqlite::Error| Error::internal(format!("engine info: {e}"));
    let c = rusqlite::Connection::open_in_memory().map_err(sql_err)?;
    let mut st = c.prepare("PRAGMA compile_options").map_err(sql_err)?;
    let compile_options = st
        .query_map([], |r| r.get::<_, String>(0))
        .map_err(sql_err)?
        .collect::<Result<Vec<_>, _>>()
        .map_err(sql_err)?;
    Ok(EngineInfo {
        engine_version: env!("CARGO_PKG_VERSION").to_owned(),
        sqlite_version: rusqlite::version().to_owned(),
        compile_options,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bundled_sqlite_is_the_go_engines_version() {
        // D-R1: modernc.org/sqlite v1.64.0 embeds 3.54.1.
        assert_eq!(engine_info().unwrap().sqlite_version, "3.54.1");
    }

    // Each guard unregisters its own connection, and only that one, so a
    // closed connection is never interrupted by a later cancel.
    #[test]
    fn interrupt_guard_unregisters_only_its_connection() {
        let token = CancelToken::new();
        let a = rusqlite::Connection::open_in_memory().unwrap();
        let b = rusqlite::Connection::open_in_memory().unwrap();
        let ids = |t: &CancelToken| -> Vec<u64> {
            t.inner
                .interrupts
                .lock()
                .unwrap()
                .iter()
                .map(|(id, _)| *id)
                .collect()
        };
        let ga = token.register(a.get_interrupt_handle());
        let gb = token.register(b.get_interrupt_handle());
        let (ia, ib) = (ga.id, gb.id);
        assert_ne!(ia, ib);
        assert_eq!(ids(&token), vec![ia, ib]);
        drop(ga);
        assert_eq!(ids(&token), vec![ib]);
        drop(gb);
        assert!(ids(&token).is_empty());
    }

    // The accessor returns the DSN as `normalize_dsn` gives it (contract 5.9).
    #[test]
    fn normalized_dsn_is_the_normalized_form() {
        #[derive(Debug)]
        struct NoSource;
        impl MigrationSource for NoSource {
            fn load(&self) -> Result<Vec<peng_core::Migration>, Error> {
                Ok(Vec::new())
            }
            fn describe(&self) -> String {
                String::new()
            }
        }
        let dir = tempfile::tempdir().unwrap();
        let dsn = format!(
            "sqlite:{}/app.db?_pragma=cache_size(-10)",
            dir.path().display()
        );
        let m = Migrator::new(&dsn, NoSource, Options::default()).unwrap();
        let want = peng_core::normalize_dsn(&dsn, None).unwrap();
        assert!(want.starts_with("file:"), "{want}");
        assert!(want.contains("cache_size"), "{want}");
        assert_eq!(m.normalized_dsn(), want);
    }

    #[test]
    fn cancel_token_clones_share_state() {
        let a = CancelToken::new();
        let b = a.clone();
        assert!(!b.is_cancelled());
        a.cancel();
        assert!(b.is_cancelled());
    }
}
