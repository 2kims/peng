//! Bookkeeping in `main.peng_migrations` (contract 5.1), the SQL of
//! `internal/queries/sqlite`. Every query names `main.`, so a TEMP table
//! of the same name cannot shadow it. Planted faults: `StoreDropsInsert`,
//! `StoreListEmpty`.

use peng_core::faults::{self, Fault};
use peng_core::{Category, Error};
use rusqlite::Connection;
use rusqlite::types::ValueRef;

use crate::conn::sqlite_error;

/// The DDL every writing operation executes, byte for byte (contract 5.1;
/// Go `ensureTablesSQL`).
pub(crate) const ENSURE_TABLES_SQL: &str = "
CREATE TABLE IF NOT EXISTS main.peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS main.peng_seeds (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL
);
";

const LIST_SQL: &str = "SELECT version, name, applied_at, duration_ms, checksum
FROM main.peng_migrations
ORDER BY version ASC";

const INSERT_SQL: &str = "INSERT INTO main.peng_migrations (version, name, duration_ms, checksum)
VALUES (?1, ?2, ?3, ?4)";

const DELETE_SQL: &str = "DELETE FROM main.peng_migrations WHERE version = ?1";

const TABLES_SQL: &str = "SELECT name FROM main.sqlite_schema WHERE type = 'table' AND name IN ('peng_migrations', 'peng_seeds')";

/// One applied row.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Record {
    pub(crate) version: String,
    pub(crate) name: String,
    /// Go `time.RFC3339Nano` in UTC ([`peng_core::parse_applied_at`]).
    pub(crate) applied_at: String,
    pub(crate) duration_ms: i64,
    pub(crate) checksum: String,
}

/// Creates the bookkeeping tables if missing. The error is SQLite's,
/// unwrapped (category `bookkeeping`).
pub(crate) fn ensure_tables(db: &Connection) -> Result<(), Error> {
    db.execute_batch(ENSURE_TABLES_SQL)
        .map_err(|e| unprefixed(&e))
}

/// Whether `main.peng_migrations` exists (read-only operations check
/// instead of creating it).
pub(crate) fn migrations_table_exists(db: &Connection) -> Result<bool, Error> {
    let mut st = db.prepare(TABLES_SQL).map_err(|e| unprefixed(&e))?;
    let mut rows = st.query([]).map_err(|e| unprefixed(&e))?;
    let mut found = false;
    while let Some(r) = rows.next().map_err(|e| unprefixed(&e))? {
        if text(r.get_ref(0).map_err(|e| unprefixed(&e))?) == "peng_migrations" {
            found = true;
        }
    }
    Ok(found)
}

/// Every applied row in version order (binary collation). An unparseable
/// `applied_at` fails the whole list: `peng_migrations <version>:
/// unrecognized applied_at timestamp "<s>"` (category `bookkeeping`).
pub(crate) fn list(db: &Connection) -> Result<Vec<Record>, Error> {
    if faults::active(Fault::StoreListEmpty) {
        return Ok(Vec::new());
    }
    let mut st = db.prepare(LIST_SQL).map_err(|e| unprefixed(&e))?;
    let mut rows = st.query([]).map_err(|e| unprefixed(&e))?;
    let mut out = Vec::new();
    while let Some(r) = rows.next().map_err(|e| unprefixed(&e))? {
        let col = |i| r.get_ref(i).map_err(|e| unprefixed(&e));
        let version = text(col(0)?);
        let name = text(col(1)?);
        let raw_at = text(col(2)?);
        let duration_ms = r.get::<_, i64>(3).map_err(|e| unprefixed(&e))?;
        let checksum = text(col(4)?);
        let applied_at = peng_core::parse_applied_at(&raw_at)
            .map_err(|e| e.wrap(format!("peng_migrations {version}")))?;
        out.push(Record {
            version,
            name,
            applied_at,
            duration_ms,
            checksum,
        });
    }
    Ok(out)
}

/// Records an applied migration; `applied_at` comes from the column
/// default.
pub(crate) fn insert(
    db: &Connection,
    version: &str,
    name: &str,
    duration_ms: i64,
    checksum: &str,
) -> Result<(), Error> {
    if faults::active(Fault::StoreDropsInsert) {
        return Ok(());
    }
    db.execute(
        INSERT_SQL,
        rusqlite::params![version, name, duration_ms, checksum],
    )
    .map(drop)
    .map_err(|e| unprefixed(&e))
}

/// Removes a reverted migration's row.
pub(crate) fn delete(db: &Connection, version: &str) -> Result<(), Error> {
    db.execute(DELETE_SQL, [version])
        .map(drop)
        .map_err(|e| unprefixed(&e))
}

/// A column value as Go's `database/sql` scans it into a string: text and
/// blobs as their bytes, numbers in decimal (`strconv.FormatFloat(f, 'g',
/// -1, 64)` for reals), NULL as empty.
fn text(v: ValueRef<'_>) -> String {
    match v {
        ValueRef::Null => String::new(),
        ValueRef::Integer(i) => i.to_string(),
        ValueRef::Real(f) => peng_core::go_format_float_g(f),
        ValueRef::Text(b) | ValueRef::Blob(b) => peng_core::go_lossy_utf8(b),
    }
}

/// A SQLite error as a `bookkeeping` error whose message is SQLite's own
/// text (callers add the Go wrapping).
fn unprefixed(e: &rusqlite::Error) -> Error {
    sqlite_error(Category::Bookkeeping, "", e)
}
