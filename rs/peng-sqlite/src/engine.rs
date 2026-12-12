//! Up, Down, Status and Drift (contract 5.3, 5.4, 5.5, 5.10), as
//! `sqlite/migrate.go` does them.
//!
//! Planted faults: `NoLock`, `UpSwallowsErrors`, `SeparateTransactions`
//! (here) and `StatusCreatesDatabase` (the open in [`applied_rows`]).

use std::collections::{BTreeMap, BTreeSet};
use std::time::Instant;

use peng_core::faults::{self, Fault};
use peng_core::{Category, Direction, Error, FkMode, Migration};

use crate::conn::{self, Conn, exec_error, sqlite_error};
use crate::store::{self, Record};
use crate::{
    DownOutcome, DriftIssue, DriftKind, DriftReport, MigrationStatus, Migrator, OutOfOrder,
    Progress, UpOutcome, fk, lock,
};

/// An optional progress observer (contract 1.1); `None` costs nothing.
pub(crate) type Observer<'o> = Option<&'o mut dyn FnMut(Progress<'_>)>;

pub(crate) fn up(m: &Migrator, observer: Observer<'_>) -> UpOutcome {
    let mut applied = Vec::new();
    let result = with_write_lock(m, observer, |conn, mut observer| {
        let all = m.source.load()?;
        let rows = store::list(&conn.db).map_err(|e| e.wrap("list applied"))?;
        let done: BTreeSet<&str> = rows.iter().map(|r| r.version.as_str()).collect();
        let head = rows.iter().map(|r| r.version.as_str()).max().unwrap_or("");

        let ooo: Vec<&Migration> = all
            .iter()
            .filter(|x| !done.contains(x.version.as_str()) && x.version.as_str() < head)
            .collect();
        if !ooo.is_empty() && m.options.out_of_order == OutOfOrder::Error {
            let names: Vec<String> = ooo
                .iter()
                .map(|x| format!("{}_{}", x.version, x.name))
                .collect();
            return Err(Error::new(
                Category::OutOfOrder,
                format!(
                    "peng/sqlite: out-of-order migration(s) rejected (current head: {head}): {} — rebase them to a version > {head}, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway",
                    names.join(", ")
                ),
            )
            .with(|f| {
                f.head = Some(head.to_owned());
                f.migrations = names;
            }));
        }

        for x in &all {
            if done.contains(x.version.as_str()) {
                continue;
            }
            let start = observer.as_deref_mut().map(|o| {
                o(Progress::MigrationStarted {
                    version: &x.version,
                    name: &x.name,
                });
                Instant::now()
            });
            run_migration(conn, x, Direction::Up)
                .map_err(|e| e.wrap(format!("apply {}_{}", x.version, x.name)))?;
            applied.push(x.id());
            if let (Some(o), Some(start)) = (observer.as_deref_mut(), start) {
                o(Progress::MigrationApplied {
                    version: &x.version,
                    name: &x.name,
                    duration: start.elapsed(),
                });
            }
        }
        Ok(())
    });
    let mut error = result.err().map(|e| settle(m, e));
    if faults::active(Fault::UpSwallowsErrors) {
        error = None;
    }
    UpOutcome { applied, error }
}

pub(crate) fn down(m: &Migrator) -> DownOutcome {
    let mut reverted = None;
    let result = with_write_lock(m, None, |conn, _| {
        let rows = store::list(&conn.db).map_err(|e| e.wrap("list applied"))?;
        let Some(last) = rows.last() else {
            return Ok(());
        };
        let all = m.source.load()?;
        let Some(target) = all.iter().find(|x| x.version == last.version) else {
            return Err(Error::new(
                Category::MissingFiles,
                format!(
                    "migration {} ({}) is recorded as applied but its files are missing from {}",
                    last.version,
                    last.name,
                    m.source.describe()
                ),
            )
            .with(|f| {
                f.version = Some(last.version.clone());
                f.name = Some(last.name.clone());
            }));
        };
        run_migration(conn, target, Direction::Down)
            .map_err(|e| e.wrap(format!("revert {}_{}", target.version, target.name)))?;
        reverted = Some(target.id());
        Ok(())
    });
    DownOutcome {
        reverted,
        error: result.err().map(|e| settle(m, e)),
    }
}

pub(crate) fn status(m: &Migrator) -> Result<Vec<MigrationStatus>, Error> {
    status_internal(m).map(|(s, _)| s).map_err(|e| settle(m, e))
}

pub(crate) fn drift(m: &Migrator) -> Result<DriftReport, Error> {
    let (statuses, applied) = status_internal(m).map_err(|e| settle(m, e))?;
    Ok(drift_report(&statuses, &applied))
}

/// Takes the lock (contract 5.8), opens the database creating it, runs
/// the bookkeeping DDL, then `f`. The lock is held until `f` returns.
/// `observer` sees the lock wait and the lock taken.
fn with_write_lock<'o>(
    m: &Migrator,
    mut observer: Observer<'o>,
    f: impl FnOnce(&mut Conn, Observer<'o>) -> Result<(), Error>,
) -> Result<(), Error> {
    let _lock = if faults::active(Fault::NoLock) {
        None
    } else {
        if let Some(o) = observer.as_deref_mut() {
            o(Progress::LockWait {
                timeout: m.options.lock_timeout,
            });
        }
        let guard = lock::acquire(
            &m.db.path,
            m.options.lock_timeout,
            m.options.cancel.as_ref(),
        )
        .map_err(|e| e.wrap("acquire lock"))?;
        if let Some(o) = observer.as_deref_mut() {
            o(Progress::LockAcquired);
        }
        Some(guard)
    };
    let Some(mut conn) = conn::open(m, true)? else {
        return Err(Error::internal("database not opened"));
    };
    store::ensure_tables(&conn.db).map_err(|e| e.wrap("ensure tables"))?;
    f(&mut conn, observer)
}

/// Category rules applied to every error an operation returns: after a
/// cancellation every error is `cancelled` (contract 5.5), except a lock
/// error, which carries `cancelled: true` itself.
pub(crate) fn settle(m: &Migrator, mut e: Error) -> Error {
    let cancelled = m
        .options
        .cancel
        .as_ref()
        .is_some_and(crate::CancelToken::is_cancelled);
    if cancelled && e.category != Category::Lock {
        // Contract 4: `cancelled` has no extra fields (Go's oracle reports
        // only the category and the message), so the version, name,
        // direction, file and SQLite fields of the error it replaces go.
        e.category = Category::Cancelled;
        e.fields = Box::default();
    }
    e
}

/// Applies (up) or reverts (down) one migration with its bookkeeping
/// change in one transaction (contract 5.5; Go `runMigration`).
fn run_migration(conn: &mut Conn, x: &Migration, dir: Direction) -> Result<(), Error> {
    let (body, label) = match dir {
        Direction::Up => (&x.up, &x.up_label),
        Direction::Down => (&x.down, &x.down_label),
    };
    if peng_core::is_effectively_empty(body) {
        return Err(Error::new(
            Category::EmptyMigration,
            format!("{label} is empty — add SQL or `SELECT 1;` for a deliberate no-op"),
        )
        .with(|f| f.file = Some(label.clone())));
    }
    peng_core::validate_migration_sql(label, body)?;
    let fk = peng_core::foreign_keys_directive_mode(label, body)?;
    execute_mode(conn, x, dir, fk)
}

/// Runs one body after its pre-flight checks: `BEGIN`, the body, the
/// bookkeeping change, `COMMIT`; with `fk_off`, inside an FK-off run.
/// `sql` errors get the migration's `version`, `name` and `direction`.
#[cfg(test)]
fn execute(conn: &mut Conn, x: &Migration, dir: Direction, fk_off: bool) -> Result<(), Error> {
    let fk = if fk_off { FkMode::Off } else { FkMode::On };
    execute_mode(conn, x, dir, fk)
}

/// [`execute`] with the directive's mode: `off-strict` fails on any
/// violation left before commit.
fn execute_mode(conn: &mut Conn, x: &Migration, dir: Direction, fk: FkMode) -> Result<(), Error> {
    let (body, label) = match dir {
        Direction::Up => (&x.up, &x.up_label),
        Direction::Down => (&x.down, &x.down_label),
    };
    if conn.cancelled() {
        return Err(Error::new(Category::Cancelled, "context canceled"));
    }

    let step = |c: &Conn| -> Result<(), Error> {
        let start = Instant::now();
        conn::exec_script(c, body).map_err(|f| {
            let verb = if dir == Direction::Up {
                "exec up"
            } else {
                "exec down"
            };
            exec_error(Category::Sql, verb, f)
        })?;
        if faults::active(Fault::SeparateTransactions) {
            c.commit()
                .map_err(|e| sqlite_error(Category::Sql, "commit", &e))?;
            c.begin()
                .map_err(|e| sqlite_error(Category::Sql, "begin tx", &e))?;
        }
        match dir {
            Direction::Up => {
                let ms = i64::try_from(start.elapsed().as_millis()).unwrap_or(i64::MAX);
                store::insert(&c.db, &x.version, &x.name, ms, &x.up_checksum())
                    .map_err(|e| e.wrap("record applied"))
            }
            Direction::Down => {
                store::delete(&c.db, &x.version).map_err(|e| e.wrap("remove applied row"))
            }
        }
    };
    let result = match fk {
        FkMode::On => conn.in_tx(step),
        FkMode::Off => fk::run_fk_off(conn, label, step),
        FkMode::OffStrict => fk::run_fk_off_strict(conn, label, step),
    };
    result.map_err(|e| {
        if e.category != Category::Sql {
            return e;
        }
        e.with(|f| {
            f.version = Some(x.version.clone());
            f.name = Some(x.name.clone());
            f.direction = Some(dir.as_str().to_owned());
        })
    })
}

/// The shared core of Status and Drift: collect first, then read the
/// applied rows without writing.
fn status_internal(m: &Migrator) -> Result<(Vec<MigrationStatus>, Vec<Record>), Error> {
    let all = m.source.load()?;
    let applied = applied_rows(m)?;
    let head = applied
        .iter()
        .map(|r| r.version.as_str())
        .max()
        .unwrap_or("");
    let by_version: BTreeMap<&str, &Record> =
        applied.iter().map(|r| (r.version.as_str(), r)).collect();
    let out = all
        .iter()
        .map(|x| {
            let current = x.up_checksum();
            match by_version.get(x.version.as_str()) {
                Some(r) => MigrationStatus {
                    version: x.version.clone(),
                    name: x.name.clone(),
                    applied: true,
                    applied_at: Some(r.applied_at.clone()),
                    duration_ms: r.duration_ms,
                    // Rows recorded without a checksum are not drift.
                    checksum_changed: !r.checksum.is_empty() && r.checksum != current,
                    out_of_order: false,
                    applied_checksum: r.checksum.clone(),
                    current_checksum: current,
                },
                None => MigrationStatus {
                    version: x.version.clone(),
                    name: x.name.clone(),
                    out_of_order: x.version.as_str() < head,
                    current_checksum: current,
                    ..MigrationStatus::default()
                },
            }
        })
        .collect();
    Ok((out, applied))
}

/// The applied rows, read in a read transaction on a connection opened
/// without create; a missing file or table has none, and nothing is
/// written (contract 5.1).
fn applied_rows(m: &Migrator) -> Result<Vec<Record>, Error> {
    let create = faults::active(Fault::StatusCreatesDatabase);
    let Some(conn) = conn::open(m, create)? else {
        return Ok(Vec::new());
    };
    conn.db
        .execute_batch("BEGIN")
        .map_err(|e| sqlite_error(Category::Bookkeeping, "begin read tx", &e))?;
    if !store::migrations_table_exists(&conn.db).map_err(|e| e.wrap("list applied"))? {
        return Ok(Vec::new());
    }
    store::list(&conn.db).map_err(|e| e.wrap("list applied"))
}

/// Go `buildDriftReport`.
fn drift_report(statuses: &[MigrationStatus], applied: &[Record]) -> DriftReport {
    let mut issues = Vec::new();
    let on_disk: BTreeSet<&str> = statuses.iter().map(|s| s.version.as_str()).collect();
    for s in statuses {
        if s.checksum_changed {
            issues.push(DriftIssue {
                kind: DriftKind::ChecksumChanged,
                version: s.version.clone(),
                name: s.name.clone(),
                detail: format!(
                    "applied checksum {}, current file {}",
                    short_hash(&s.applied_checksum),
                    short_hash(&s.current_checksum)
                ),
            });
        }
        if s.out_of_order {
            issues.push(DriftIssue {
                kind: DriftKind::OutOfOrder,
                version: s.version.clone(),
                name: s.name.clone(),
                detail: "version older than current head".to_owned(),
            });
        }
    }
    for r in applied {
        if !on_disk.contains(r.version.as_str()) {
            issues.push(DriftIssue {
                kind: DriftKind::Orphaned,
                version: r.version.clone(),
                name: r.name.clone(),
                detail: "applied row has no matching .up.sql file on disk".to_owned(),
            });
        }
    }
    DriftReport { issues }
}

/// The first 8 bytes of a checksum, or all of it when shorter (Go
/// `shortHash`).
fn short_hash(s: &str) -> &str {
    s.get(..8).unwrap_or(s)
}

#[cfg(test)]
mod tests;
