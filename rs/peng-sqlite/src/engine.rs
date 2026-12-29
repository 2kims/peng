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
    DownOutcome, DriftIssue, DriftKind, DriftReport, MigrationStatus, Migrator, OutOfOrder, Policy,
    Progress, UpOutcome, fk, lock, order,
};

/// An optional progress observer (contract 1.1); `None` costs nothing.
pub(crate) type Observer<'o> = Option<&'o mut dyn FnMut(Progress<'_>)>;

pub(crate) fn up(m: &Migrator, observer: Observer<'_>) -> UpOutcome {
    if let Err(e) = require_migrations(m) {
        return UpOutcome {
            error: Some(settle(m, e)),
            ..UpOutcome::default()
        };
    }
    let mut applied = Vec::new();
    let mut warnings = Vec::new();
    let result = with_write_lock(m, observer, |conn, mut observer| {
        let set = order::load(m)?;
        let rows = store::list(&conn.db).map_err(|e| e.wrap("list applied"))?;
        guards(m, &set, &rows, &mut warnings)?;
        let all = &set.migrations;
        let done: BTreeSet<&str> = rows.iter().map(|r| r.version.as_str()).collect();
        let allow_late = m.options.out_of_order == OutOfOrder::Warn;
        match &set.order {
            Some(o) => o.check_up(&set, &rows, m.options.dev, allow_late)?,
            None if allow_late => {}
            None => refuse_out_of_order(all, &rows, &done)?,
        }

        if m.options.atomic {
            let pending: Vec<&Migration> = all
                .iter()
                .filter(|x| !done.contains(x.version.as_str()))
                .collect();
            up_atomic(conn, &pending, observer)?;
            applied = pending.iter().map(|x| x.id()).collect();
            return Ok(());
        }
        for x in all {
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
    UpOutcome {
        applied,
        error,
        warnings,
    }
}

/// Without an order file: fails when a pending migration is older than the
/// head (contract 5.3 step 2).
fn refuse_out_of_order(
    all: &[Migration],
    rows: &[Record],
    done: &BTreeSet<&str>,
) -> Result<(), Error> {
    let head = rows.iter().map(|r| r.version.as_str()).max().unwrap_or("");

    let ooo: Vec<&Migration> = all
        .iter()
        .filter(|x| !done.contains(x.version.as_str()) && x.version.as_str() < head)
        .collect();
    if !ooo.is_empty() {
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
    Ok(())
}

/// `require_migrations`: fails when the source holds no migrations or its
/// directory does not exist, before the lock or the database is touched
/// (Go `checkRequired`).
fn require_migrations(m: &Migrator) -> Result<(), Error> {
    if !m.options.require_migrations {
        return Ok(());
    }
    let dir = m.source.dir();
    let error = |what: &str| {
        let d = dir.map(|d| d.to_string_lossy().into_owned());
        let msg = match &d {
            Some(d) => format!("peng/sqlite: migrations directory {d} {what}"),
            None => format!("peng/sqlite: {} hold no migrations", m.source.describe()),
        };
        Error::new(Category::MigrationsDir, msg).with(|f| f.path = d)
    };
    if dir.is_some_and(peng_core::dir_is_missing) {
        return Err(error("does not exist"));
    }
    if m.source.load()?.is_empty() {
        return Err(error("holds no migrations"));
    }
    Ok(())
}

/// The `newer` and `checksum_changed` guards, in that order: an error with
/// [`Policy::Error`], a warning with [`Policy::Warn`] (Go `checkGuards`).
fn guards(
    m: &Migrator,
    set: &order::Set,
    rows: &[Record],
    warnings: &mut Vec<Error>,
) -> Result<(), Error> {
    type Check = fn(&order::Set, &[Record]) -> Option<Error>;
    let checks: [(Option<Policy>, Check); 2] = [
        (m.options.newer, newer_error),
        (m.options.checksum_changed, checksum_error),
    ];
    for (policy, check) in checks {
        let Some(policy) = policy else { continue };
        if let Some(e) = check(set, rows) {
            match policy {
                Policy::Error => return Err(e),
                Policy::Warn => warnings.push(e),
            }
        }
    }
    Ok(())
}

fn newer_error(set: &order::Set, rows: &[Record]) -> Option<Error> {
    let all = &set.migrations;
    let (head, latest) = if let Some(o) = &set.order {
        (o.newer(set, rows)?.version.as_str(), all.last())
    } else {
        let head = rows.iter().map(|r| r.version.as_str()).max()?;
        let latest = all.iter().max_by(|a, b| a.version.cmp(&b.version));
        if latest.is_some_and(|l| head <= l.version.as_str()) {
            return None;
        }
        (head, latest)
    };
    let id = latest.map(|l| format!("{}_{}", l.version, l.name));
    Some(
        Error::new(
            Category::NewerDatabase,
            format!(
                "peng/sqlite: the database is newer than the migrations: applied version {head} is above the highest migration, {}",
                id.as_deref().unwrap_or("none")
            ),
        )
        .with(|f| {
            f.head = Some(head.to_owned());
            f.migrations = id.into_iter().collect();
        }),
    )
}

fn checksum_error(set: &order::Set, rows: &[Record]) -> Option<Error> {
    let recorded: BTreeMap<&str, &str> = rows
        .iter()
        .map(|r| (r.version.as_str(), r.checksum.as_str()))
        .collect();
    let mut issues = Vec::new();
    let mut ids = Vec::new();
    for x in &set.migrations {
        let Some(&rec) = recorded.get(x.version.as_str()) else {
            continue;
        };
        let cur = x.up_checksum();
        if rec.is_empty() || rec == cur {
            continue;
        }
        issues.push(peng_core::Issue {
            kind: DriftKind::ChecksumChanged.as_str().to_owned(),
            version: x.version.clone(),
            name: x.name.clone(),
            detail: format!(
                "applied checksum {}, current file {}",
                short_hash(rec),
                short_hash(&cur)
            ),
        });
        ids.push(format!("{}_{}", x.version, x.name));
    }
    if issues.is_empty() {
        return None;
    }
    Some(
        Error::new(
            Category::Drift,
            format!(
                "peng/sqlite: applied migration(s) changed since they were applied: {}",
                ids.join(", ")
            ),
        )
        .with(|f| f.issues = issues),
    )
}

/// `atomic`: every pending migration and its bookkeeping row in one
/// transaction (Go `upAtomic`). All bodies pass their pre-flight checks
/// first; an FK-off directive (`off` or `off-strict`) is refused
/// (`atomic_unsupported`) before anything runs. BEGIN failing is reported
/// against the first pending migration, COMMIT failing against the last.
/// Progress (contract 1.1): `migration_started` before each body, and
/// every `migration_applied` only after the one COMMIT succeeded.
fn up_atomic(
    conn: &mut Conn,
    pending: &[&Migration],
    mut observer: Observer<'_>,
) -> Result<(), Error> {
    let (Some(first), Some(last)) = (pending.first(), pending.last()) else {
        return Ok(());
    };
    let apply = |x: &Migration| format!("apply {}_{}", x.version, x.name);
    for x in pending {
        let value = match preflight(x, Direction::Up).map_err(|e| e.wrap(apply(x)))? {
            FkMode::On => continue,
            FkMode::Off => "off",
            FkMode::OffStrict => "off-strict",
        };
        return Err(Error::new(
            Category::AtomicUnsupported,
            format!(
                "peng/sqlite: an atomic up cannot apply {}_{}: its \"-- peng:foreign_keys {value}\" directive turns foreign keys off outside a transaction",
                x.version, x.name
            ),
        )
        .with(|f| {
            f.version = Some(x.version.clone());
            f.name = Some(x.name.clone());
        }));
    }
    if conn.cancelled() {
        return Err(Error::new(Category::Cancelled, "context canceled"));
    }
    conn.begin().map_err(|e| {
        sql_fields(
            sqlite_error(Category::Sql, "begin tx", &e),
            first,
            Direction::Up,
        )
        .wrap(apply(first))
    })?;
    let mut durations = Vec::with_capacity(pending.len());
    for x in pending {
        let start = observer.as_deref_mut().map(|o| {
            o(Progress::MigrationStarted {
                version: &x.version,
                name: &x.name,
            });
            Instant::now()
        });
        let r = if conn.cancelled() {
            Err(Error::new(Category::Cancelled, "context canceled"))
        } else {
            body_step(conn, x, Direction::Up)
        };
        if let Err(e) = r {
            conn.rollback();
            return Err(sql_fields(e, x, Direction::Up).wrap(apply(x)));
        }
        durations.push(start.map(|s| s.elapsed()).unwrap_or_default());
    }
    if conn.cancelled() {
        conn.rollback();
        return Err(Error::new(Category::Cancelled, "commit: context canceled").wrap(apply(last)));
    }
    conn.commit().map_err(|e| {
        sql_fields(
            sqlite_error(Category::Sql, "commit", &e),
            last,
            Direction::Up,
        )
        .wrap(apply(last))
    })?;
    if let Some(o) = observer {
        for (x, duration) in pending.iter().zip(durations) {
            o(Progress::MigrationApplied {
                version: &x.version,
                name: &x.name,
                duration,
            });
        }
    }
    Ok(())
}

pub(crate) fn down(m: &Migrator) -> DownOutcome {
    let mut reverted = None;
    let result = with_write_lock(m, None, |conn, _| {
        let rows = store::list(&conn.db).map_err(|e| e.wrap("list applied"))?;
        let Some(last) = rows.last() else {
            return Ok(());
        };
        let set = order::load(m)?;
        let target = match &set.order {
            Some(o) => o.down_target(&set, &rows)?,
            None => set.migrations.iter().find(|x| x.version == last.version),
        };
        let Some(target) = target else {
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
    require_migrations(m).map_err(|e| settle(m, e))?;
    status_internal(m)
        .map(|(s, _, _)| s)
        .map_err(|e| settle(m, e))
}

pub(crate) fn drift(m: &Migrator) -> Result<DriftReport, Error> {
    let (statuses, applied, set) = status_internal(m).map_err(|e| settle(m, e))?;
    Ok(drift_report(&statuses, &applied, &set))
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
    let fk = preflight(x, dir)?;
    execute_mode(conn, x, dir, fk)
}

/// The pre-flight checks of one body (contract 5.5): empty, validator,
/// directive. Returns the directive's mode.
fn preflight(x: &Migration, dir: Direction) -> Result<FkMode, Error> {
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
    peng_core::foreign_keys_directive_mode(label, body)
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
    let label = match dir {
        Direction::Up => &x.up_label,
        Direction::Down => &x.down_label,
    };
    if conn.cancelled() {
        return Err(Error::new(Category::Cancelled, "context canceled"));
    }

    let step = |c: &Conn| body_step(c, x, dir);
    let result = match fk {
        FkMode::On => conn.in_tx(step),
        FkMode::Off => fk::run_fk_off(conn, label, step),
        FkMode::OffStrict => fk::run_fk_off_strict(conn, label, step),
    };
    result.map_err(|e| sql_fields(e, x, dir))
}

/// The body and its bookkeeping change, inside a transaction already open.
fn body_step(c: &Conn, x: &Migration, dir: Direction) -> Result<(), Error> {
    let body = match dir {
        Direction::Up => &x.up,
        Direction::Down => &x.down,
    };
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
}

/// Gives an `sql` error the migration's `version`, `name` and `direction`.
fn sql_fields(e: Error, x: &Migration, dir: Direction) -> Error {
    if e.category != Category::Sql {
        return e;
    }
    e.with(|f| {
        f.version = Some(x.version.clone());
        f.name = Some(x.name.clone());
        f.direction = Some(dir.as_str().to_owned());
    })
}

/// The shared core of Status and Drift: collect first, then read the
/// applied rows without writing.
fn status_internal(m: &Migrator) -> Result<(Vec<MigrationStatus>, Vec<Record>, order::Set), Error> {
    let set = order::load(m)?;
    let applied = applied_rows(m)?;
    let head = applied
        .iter()
        .map(|r| r.version.as_str())
        .max()
        .unwrap_or("");
    let by_version: BTreeMap<&str, &Record> =
        applied.iter().map(|r| (r.version.as_str(), r)).collect();
    let late = set.late(&applied);
    let out = set
        .migrations
        .iter()
        .enumerate()
        .map(|(i, x)| {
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
                    unordered: set.unordered(i),
                    applied_checksum: r.checksum.clone(),
                    current_checksum: current,
                },
                None => MigrationStatus {
                    version: x.version.clone(),
                    name: x.name.clone(),
                    out_of_order: match set.order {
                        Some(_) => late.contains(x.version.as_str()),
                        None => x.version.as_str() < head,
                    },
                    unordered: set.unordered(i),
                    current_checksum: current,
                    ..MigrationStatus::default()
                },
            }
        })
        .collect();
    Ok((out, applied, set))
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
fn drift_report(statuses: &[MigrationStatus], applied: &[Record], set: &order::Set) -> DriftReport {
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
                detail: match set.order {
                    Some(_) => "not applied, although a later migration in the order file is",
                    None => "version older than current head",
                }
                .to_owned(),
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
    issues.extend(set.mismatches().into_iter().map(|x| DriftIssue {
        kind: DriftKind::OrderMismatch,
        version: x.id.version,
        name: x.id.name,
        detail: x.detail.to_owned(),
    }));
    DriftReport { issues }
}

/// The first 8 bytes of a checksum, or all of it when shorter (Go
/// `shortHash`).
fn short_hash(s: &str) -> &str {
    s.get(..8).unwrap_or(s)
}

#[cfg(test)]
mod tests;
