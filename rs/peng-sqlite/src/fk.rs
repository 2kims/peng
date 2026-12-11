//! Foreign-key-off runs (contract 5.7; Go `withForeignKeysOff` and
//! `foreign_keys_check.go`). Planted faults: `FkCompareCounts`,
//! `FkCheckSkipped`, `FkNotRestored`.

use std::collections::{BTreeMap, BTreeSet};

use peng_core::faults::{self, Fault};
use peng_core::{Category, Error, FkValue, Violation};
use rusqlite::Connection;
use rusqlite::types::ValueRef;

use crate::conn::{Conn, sqlite_error};

/// A violation by content: (child table, FK id, encoded values, parent).
/// Rowids are not part of it. The field order is the report's sort order
/// (Go sorts by table, FK id, then values).
type Key = (String, i64, String, String);

/// How many child rows have each key.
type Violations = BTreeMap<Key, u32>;

/// One foreign key of a child table.
#[derive(Debug, Default, Clone)]
struct FkDef {
    from: Vec<String>,
    /// Parent columns; `""` when the key targets the parent's primary key.
    to: Vec<String>,
}

/// How many violations an error lists.
const MAX_REPORTED: usize = 5;

/// Runs `step` (body and bookkeeping) in a write transaction with foreign
/// keys off: off outside the transaction and verified; violations
/// snapshotted before and after `step`; any key whose count rose fails
/// and rolls back (`fk_violation`). Foreign keys are turned back on and
/// verified on every path, cancellation included; if that fails and
/// nothing else did, the error is `fk_toggle`.
pub(crate) fn run_fk_off(
    conn: &mut Conn,
    label: &str,
    step: impl FnOnce(&Conn) -> Result<(), Error>,
) -> Result<(), Error> {
    let result = fk_off_inner(conn, label, step);
    if faults::active(Fault::FkNotRestored) {
        return result;
    }
    // The restore must not be interrupted by a cancellation.
    conn.detach_cancel();
    let restored = set_foreign_keys(&conn.db, true);
    // Later migrations of the same operation are interruptible again.
    conn.attach_cancel();
    match (result, restored) {
        (Ok(()), Err(e)) => Err(e.wrap("restore foreign keys")),
        (r, _) => r,
    }
}

fn fk_off_inner(
    conn: &Conn,
    label: &str,
    step: impl FnOnce(&Conn) -> Result<(), Error>,
) -> Result<(), Error> {
    set_foreign_keys(&conn.db, false).map_err(|e| e.wrap("disable foreign keys"))?;
    conn.in_tx(|c| {
        let check = !faults::active(Fault::FkCheckSkipped);
        let before = if check {
            snapshot(&c.db).map_err(|e| e.wrap("foreign key check before migration"))?
        } else {
            Violations::new()
        };
        step(c)?;
        if !check {
            return Ok(());
        }
        let after = snapshot(&c.db).map_err(|e| e.wrap("foreign key check"))?;
        let added = new_violations(&before, &after);
        if added.is_empty() {
            return Ok(());
        }
        Err(describe(&c.db, label, &added))
    })
}

/// `PRAGMA foreign_keys = ON|OFF`, then reads it back (`fk_toggle`).
fn set_foreign_keys(db: &Connection, on: bool) -> Result<(), Error> {
    let toggle = |e: &rusqlite::Error| sqlite_error(Category::FkToggle, "", e);
    db.execute_batch(if on {
        "PRAGMA foreign_keys = ON"
    } else {
        "PRAGMA foreign_keys = OFF"
    })
    .map_err(|e| toggle(&e))?;
    let now: i64 = db
        .query_row("PRAGMA foreign_keys", [], |r| r.get(0))
        .map_err(|e| toggle(&e))?;
    if (now == 1) != on {
        let state = if on { "off" } else { "on" };
        return Err(Error::new(
            Category::FkToggle,
            format!("PRAGMA foreign_keys is still {state}"),
        ));
    }
    Ok(())
}

/// Every row `PRAGMA foreign_key_check` reports, keyed by content. Rows
/// of WITHOUT ROWID tables (no rowid) are re-derived per foreign key.
fn snapshot(db: &Connection) -> Result<Violations, Error> {
    let sql = |p: &str, e: &rusqlite::Error| sqlite_error(Category::Sql, p, e);
    let mut reported = Vec::new();
    {
        let mut st = db
            .prepare("PRAGMA foreign_key_check")
            .map_err(|e| sql("", &e))?;
        let mut rows = st.query([]).map_err(|e| sql("", &e))?;
        while let Some(r) = rows.next().map_err(|e| sql("", &e))? {
            let get = |i| r.get_ref(i).map_err(|e| sql("", &e));
            let table = text(get(0)?);
            let rowid = match get(1)? {
                ValueRef::Integer(i) => Some(i),
                _ => None,
            };
            let parent = text(get(2)?);
            let fkid = r.get::<_, i64>(3).map_err(|e| sql("", &e))?;
            reported.push((table, rowid, parent, fkid));
        }
    }

    let mut out = Violations::new();
    let mut defs: BTreeMap<String, BTreeMap<i64, FkDef>> = BTreeMap::new();
    let mut without_rowid: BTreeSet<(String, String, i64)> = BTreeSet::new();
    for (table, rowid, parent, fkid) in reported {
        if !defs.contains_key(&table) {
            let d = foreign_key_defs(db, &table)
                .map_err(|e| sql(&format!("foreign keys of {table}"), &e))?;
            defs.insert(table.clone(), d);
        }
        let Some(def) = defs.get(&table).and_then(|d| d.get(&fkid)) else {
            return Err(Error::new(
                Category::Sql,
                format!(
                    "foreign_key_check reported foreign key {fkid} of {table}, which pragma_foreign_key_list does not list"
                ),
            ));
        };
        let Some(rowid) = rowid else {
            without_rowid.insert((table, parent, fkid));
            continue;
        };
        let q = format!(
            "SELECT {} FROM main.{} WHERE rowid = ?",
            value_exprs("", &def.from),
            quote_ident(&table)
        );
        let values = db
            .query_row(&q, [rowid], |r| read_values(r, def.from.len()))
            .map_err(|e| sql(&format!("read {table} rowid {rowid}"), &e))?;
        add(&mut out, table, parent, fkid, &values);
    }

    for (table, parent, fkid) in without_rowid {
        let def = defs
            .get(&table)
            .and_then(|d| d.get(&fkid))
            .cloned()
            .unwrap_or_default();
        dangling_without_rowid(db, &table, &parent, fkid, &def, &mut out)
            .map_err(|e| e.wrap(format!("foreign key {fkid} of {table}")))?;
    }
    Ok(out)
}

/// Counts one violating row.
fn add(out: &mut Violations, table: String, parent: String, fkid: i64, values: &[FkValue]) {
    let key = if faults::active(Fault::FkCompareCounts) {
        (table, 0, String::new(), parent)
    } else {
        (table, fkid, peng_core::encode_fk_values(values), parent)
    };
    *out.entry(key).or_insert(0) += 1;
}

/// The foreign keys of `table` by id, columns in key order.
fn foreign_key_defs(db: &Connection, table: &str) -> rusqlite::Result<BTreeMap<i64, FkDef>> {
    let mut st =
        db.prepare("SELECT id, \"from\", \"to\" FROM pragma_foreign_key_list(?) ORDER BY id, seq")?;
    let mut rows = st.query([table])?;
    let mut out: BTreeMap<i64, FkDef> = BTreeMap::new();
    while let Some(r) = rows.next()? {
        let id: i64 = r.get(0)?;
        let d = out.entry(id).or_default();
        d.from.push(text(r.get_ref(1)?));
        d.to.push(text(r.get_ref(2)?));
    }
    Ok(out)
}

/// The violations of one foreign key of a WITHOUT ROWID table: child rows
/// whose non-NULL key has no parent row, or every such row when the parent
/// table does not exist.
fn dangling_without_rowid(
    db: &Connection,
    table: &str,
    parent: &str,
    fkid: i64,
    def: &FkDef,
    out: &mut Violations,
) -> Result<(), Error> {
    let sql = |e: &rusqlite::Error| sqlite_error(Category::Sql, "", e);
    let mut conds: Vec<String> = def
        .from
        .iter()
        .map(|c| format!("c.{} IS NOT NULL", quote_ident(c)))
        .collect();
    // SQLite resolves the REFERENCES name case-insensitively (ASCII), so
    // "REFERENCES P" names table p.
    let parent_exists: i64 = db
        .query_row(
            "SELECT COUNT(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ? COLLATE NOCASE",
            [parent],
            |r| r.get(0),
        )
        .map_err(|e| sql(&e))?;
    // A missing parent has no primary key to resolve: every non-NULL row
    // is a violation (contract 5.7).
    if parent_exists > 0 {
        let mut to = def.to.clone();
        if to.iter().any(String::is_empty) {
            let pk = primary_key_columns(db, parent).map_err(|e| sql(&e))?;
            if pk.len() != def.from.len() {
                return Err(Error::new(
                    Category::Sql,
                    format!(
                        "parent {parent} has {} primary key column(s), the foreign key has {}",
                        pk.len(),
                        def.from.len()
                    ),
                ));
            }
            to = pk;
        }
        let matches: Vec<String> = def
            .from
            .iter()
            .zip(&to)
            .map(|(c, p)| format!("p.{} = c.{}", quote_ident(p), quote_ident(c)))
            .collect();
        conds.push(format!(
            "NOT EXISTS (SELECT 1 FROM main.{} AS p WHERE {})",
            quote_ident(parent),
            matches.join(" AND ")
        ));
    }
    let q = format!(
        "SELECT {} FROM main.{} AS c WHERE {}",
        value_exprs("c.", &def.from),
        quote_ident(table),
        conds.join(" AND ")
    );
    let mut st = db.prepare(&q).map_err(|e| sql(&e))?;
    let mut rows = st.query([]).map_err(|e| sql(&e))?;
    while let Some(r) = rows.next().map_err(|e| sql(&e))? {
        let values = read_values(r, def.from.len()).map_err(|e| sql(&e))?;
        add(out, table.to_owned(), parent.to_owned(), fkid, &values);
    }
    Ok(())
}

fn primary_key_columns(db: &Connection, table: &str) -> rusqlite::Result<Vec<String>> {
    let mut st = db.prepare("SELECT name FROM pragma_table_info(?) WHERE pk > 0 ORDER BY pk")?;
    let mut rows = st.query([table])?;
    let mut out = Vec::new();
    while let Some(r) = rows.next()? {
        out.push(text(r.get_ref(0)?));
    }
    Ok(out)
}

/// Keys whose count rose, in report order, with how many more rows each
/// has.
fn new_violations(before: &Violations, after: &Violations) -> Vec<(Key, u32)> {
    after
        .iter()
        .filter_map(|(k, &n)| {
            let was = before.get(k).copied().unwrap_or(0);
            (n > was).then(|| (k.clone(), n - was))
        })
        .collect()
}

/// The `fk_violation` error for new violations (Go `describeViolations`):
/// at most [`MAX_REPORTED`] listed as `table(columns) = values → parent`,
/// `(N new rows)` when more than one, then `and N more`.
fn describe(db: &Connection, label: &str, added: &[(Key, u32)]) -> Error {
    let mut defs: BTreeMap<&str, BTreeMap<i64, FkDef>> = BTreeMap::new();
    let mut parts = Vec::new();
    let mut violations = Vec::new();
    for ((table, fkid, values, parent), new_rows) in added.iter().take(MAX_REPORTED) {
        if !defs.contains_key(table.as_str())
            && let Ok(d) = foreign_key_defs(db, table)
        {
            defs.insert(table, d);
        }
        let columns = defs
            .get(table.as_str())
            .and_then(|d| d.get(fkid))
            .map_or_else(|| "?".to_owned(), |d| d.from.join(", "));
        let mut s = format!("{table}({columns}) = {values} → {parent}");
        if *new_rows > 1 {
            s.push_str(&format!(" ({new_rows} new rows)"));
        }
        parts.push(s);
        violations.push(Violation {
            table: table.clone(),
            columns,
            values: values.clone(),
            parent: parent.clone(),
            new_rows: *new_rows,
        });
    }
    let more = added.len().saturating_sub(MAX_REPORTED);
    if more > 0 {
        parts.push(format!("and {more} more"));
    }
    Error::new(
        Category::FkViolation,
        format!(
            "{label} ran with foreign keys off and left new foreign key violation(s): {}; the migration was rolled back",
            parts.join("; ")
        ),
    )
    .with(|f| {
        f.file = Some(label.to_owned());
        f.violations = violations;
        f.more = Some(u32::try_from(more).unwrap_or(u32::MAX));
    })
}

/// The FK columns as `+col` (contract 5.7): the stored value, with no
/// declared type.
fn value_exprs(prefix: &str, cols: &[String]) -> String {
    cols.iter()
        .map(|c| format!("+{prefix}{}", quote_ident(c)))
        .collect::<Vec<_>>()
        .join(", ")
}

fn quote_ident(s: &str) -> String {
    format!("\"{}\"", s.replace('"', "\"\""))
}

fn read_values(r: &rusqlite::Row<'_>, n: usize) -> rusqlite::Result<Vec<FkValue>> {
    (0..n)
        .map(|i| {
            Ok(match r.get_ref(i)? {
                ValueRef::Null => FkValue::Null,
                ValueRef::Integer(v) => FkValue::Integer(v),
                ValueRef::Real(v) => FkValue::Real(v),
                ValueRef::Text(b) => FkValue::Text(b.to_vec()),
                ValueRef::Blob(b) => FkValue::Blob(b.to_vec()),
            })
        })
        .collect()
}

/// A name SQLite returned, as text.
fn text(v: ValueRef<'_>) -> String {
    match v {
        ValueRef::Text(b) | ValueRef::Blob(b) => peng_core::go_lossy_utf8(b),
        ValueRef::Integer(i) => i.to_string(),
        ValueRef::Real(f) => peng_core::go_format_float_g(f),
        ValueRef::Null => String::new(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn key(table: &str, values: &str) -> Key {
        (table.to_owned(), 0, values.to_owned(), "p".to_owned())
    }

    // Go newViolations and describeViolations: a key counts when its row
    // count rose, its "(N new rows)" is after[k] - before[k] and shown
    // only when above 1, and "and N more" appears only past
    // maxReportedViolations (5).
    #[test]
    fn new_rows_are_the_increase_and_reported_like_go() {
        let before: Violations = [(key("c", "(1)"), 2), (key("c", "(2)"), 4)].into();
        let after: Violations = [
            (key("c", "(1)"), 5),
            (key("c", "(2)"), 4),
            (key("c", "(3)"), 1),
        ]
        .into();
        let added = new_violations(&before, &after);
        assert_eq!(added, vec![(key("c", "(1)"), 3), (key("c", "(3)"), 1)]);

        let db = Connection::open_in_memory().expect("open");
        let e = describe(&db, "1_x.up.sql", &added);
        assert_eq!(
            e.message,
            "1_x.up.sql ran with foreign keys off and left new foreign key violation(s): \
             c(?) = (1) → p (3 new rows); c(?) = (3) → p; the migration was rolled back"
        );
        let rows: Vec<u32> = e.fields.violations.iter().map(|v| v.new_rows).collect();
        assert_eq!(rows, [3, 1]);
    }
}
