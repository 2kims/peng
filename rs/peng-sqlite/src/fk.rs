//! Foreign-key-off runs (contract 5.7; Go `withForeignKeysOff` and
//! `foreign_keys_check.go`). Planted faults: `FkCompareCounts`,
//! `FkCheckSkipped`, `FkNotRestored`.

use std::collections::{BTreeMap, BTreeSet};

use peng_core::faults::{self, Fault};
use peng_core::{Category, Error, FkValue, Violation};
use rusqlite::Connection;
use rusqlite::types::ValueRef;

use crate::conn::{Conn, ExecFailure, exec_error, sqlite_error};
use crate::ffi::{self, Column, Param};

/// A table or column name: bytes, as Go keeps them in a string (contract
/// 5.5, 5.7); converted for reports only.
type Name = Vec<u8>;

/// A violation by content: (child table, FK id, encoded values, parent).
/// Rowids are not part of it. The field order is the report's sort order
/// (Go sorts by table bytes, FK id, then values).
type Key = (Name, i64, String, Name);

/// How many child rows have each key.
type Violations = BTreeMap<Key, u32>;

/// One foreign key of a child table.
#[derive(Debug, Default, Clone)]
struct FkDef {
    from: Vec<Name>,
    /// Parent columns; empty when the key targets the parent's primary key.
    to: Vec<Name>,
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
    run(conn, label, false, step)
}

/// [`run_fk_off`] for `off-strict`: any violation left before commit
/// fails, including rows that were already there.
pub(crate) fn run_fk_off_strict(
    conn: &mut Conn,
    label: &str,
    step: impl FnOnce(&Conn) -> Result<(), Error>,
) -> Result<(), Error> {
    run(conn, label, true, step)
}

fn run(
    conn: &mut Conn,
    label: &str,
    strict: bool,
    step: impl FnOnce(&Conn) -> Result<(), Error>,
) -> Result<(), Error> {
    let result = fk_off_inner(conn, label, strict, step);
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
    strict: bool,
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
        if strict {
            if after.is_empty() {
                return Ok(());
            }
            return Err(describe_strict(&c.db, label, &before, &after));
        }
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
/// Names stay bytes in every lookup (Go strings); only reports convert
/// them.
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
            let table = name(get(0)?);
            let rowid = match get(1)? {
                ValueRef::Integer(i) => Some(i),
                _ => None,
            };
            let parent = name(get(2)?);
            let fkid = r.get::<_, i64>(3).map_err(|e| sql("", &e))?;
            reported.push((table, rowid, parent, fkid));
        }
    }

    let failed = |p: String, f: ExecFailure| exec_error(Category::Sql, &p, f);
    let mut out = Violations::new();
    let mut defs: BTreeMap<Name, BTreeMap<i64, FkDef>> = BTreeMap::new();
    let mut rowid_names: BTreeMap<Name, Option<String>> = BTreeMap::new();
    let mut without_rowid: BTreeSet<(Name, Name, i64)> = BTreeSet::new();
    for (table, rowid, parent, fkid) in reported {
        let shown = lossy(&table);
        if !defs.contains_key(&table) {
            let d = foreign_key_defs(db, &table)
                .map_err(|f| failed(format!("foreign keys of {shown}"), f))?;
            defs.insert(table.clone(), d);
        }
        let Some(def) = defs.get(&table).and_then(|d| d.get(&fkid)) else {
            return Err(Error::new(
                Category::Sql,
                format!(
                    "foreign_key_check reported foreign key {fkid} of {shown}, which pragma_foreign_key_list does not list"
                ),
            ));
        };
        let Some(rowid) = rowid else {
            without_rowid.insert((table, parent, fkid));
            continue;
        };
        if !rowid_names.contains_key(&table) {
            let n = rowid_column_name(db, &table)
                .map_err(|f| failed(format!("columns of {shown}"), f))?;
            rowid_names.insert(table.clone(), n);
        }
        let Some(Some(by)) = rowid_names.get(&table) else {
            return Err(Error::new(
                Category::Sql,
                format!(
                    "read {shown} rowid {rowid}: the table declares columns named rowid, _rowid_ and oid, so its rowid cannot be selected"
                ),
            ));
        };
        let mut q = b"SELECT ".to_vec();
        q.extend(value_exprs(b"", &def.from));
        q.extend_from_slice(b" FROM main.");
        q.extend(quote_ident(&table));
        q.extend_from_slice(format!(" WHERE {by} = ?").as_bytes());
        let read = |f| failed(format!("read {shown} rowid {rowid}"), f);
        let rows = ffi::query_bytes(db, &q, &[Param::Integer(rowid)]).map_err(read)?;
        let Some(row) = rows.first() else {
            // Go's database/sql error for a row that is not there.
            return Err(Error::new(
                Category::Sql,
                format!("read {shown} rowid {rowid}: sql: no rows in result set"),
            ));
        };
        let values = fk_values(row);
        add(&mut out, table, parent, fkid, &values);
    }

    for (table, parent, fkid) in without_rowid {
        let def = defs
            .get(&table)
            .and_then(|d| d.get(&fkid))
            .cloned()
            .unwrap_or_default();
        dangling_without_rowid(db, &table, &parent, fkid, &def, &mut out)
            .map_err(|e| e.wrap(format!("foreign key {fkid} of {}", lossy(&table))))?;
    }
    Ok(out)
}

/// Picks the first of rowid, _rowid_ and oid that a table does not declare
/// as a column (Go `rowidNameQuery`, contract 5.7): a declared column
/// hides the alias of the same name, matched case-insensitively (ASCII);
/// `pragma_table_xinfo` lists hidden and generated columns too.
const ROWID_NAME_QUERY: &[u8] = b"SELECT n FROM (SELECT 1 AS o, 'rowid' AS n UNION ALL SELECT 2, '_rowid_' UNION ALL SELECT 3, 'oid') \
WHERE NOT EXISTS (SELECT 1 FROM pragma_table_xinfo(?, 'main') WHERE name = n COLLATE NOCASE) ORDER BY o LIMIT 1";

/// The name `table`'s rowid can be selected by; `None` when the table
/// declares all three.
fn rowid_column_name(db: &Connection, table: &[u8]) -> Result<Option<String>, ExecFailure> {
    let rows = ffi::query_bytes(db, ROWID_NAME_QUERY, &[Param::Text(table)])?;
    Ok(rows.first().and_then(|r| match r.first() {
        Some(Column::Text(n)) => Some(lossy(n)),
        _ => None,
    }))
}

/// Counts one violating row.
fn add(out: &mut Violations, table: Name, parent: Name, fkid: i64, values: &[FkValue]) {
    let key = if faults::active(Fault::FkCompareCounts) {
        (table, 0, String::new(), parent)
    } else {
        (table, fkid, peng_core::encode_fk_values(values), parent)
    };
    *out.entry(key).or_insert(0) += 1;
}

/// The foreign keys of `table` by id, columns in key order.
fn foreign_key_defs(db: &Connection, table: &[u8]) -> Result<BTreeMap<i64, FkDef>, ExecFailure> {
    let rows = ffi::query_bytes(
        db,
        b"SELECT id, \"from\", \"to\" FROM pragma_foreign_key_list(?, 'main') ORDER BY id, seq",
        &[Param::Text(table)],
    )?;
    let mut out: BTreeMap<i64, FkDef> = BTreeMap::new();
    for r in rows {
        let id = match r.first() {
            Some(Column::Integer(i)) => *i,
            _ => 0,
        };
        let d = out.entry(id).or_default();
        d.from.push(r.get(1).map(column_name).unwrap_or_default());
        d.to.push(r.get(2).map(column_name).unwrap_or_default());
    }
    Ok(out)
}

/// The violations of one foreign key of a WITHOUT ROWID table: child rows
/// whose non-NULL key has no parent row, or every such row when the parent
/// table does not exist.
fn dangling_without_rowid(
    db: &Connection,
    table: &[u8],
    parent: &[u8],
    fkid: i64,
    def: &FkDef,
    out: &mut Violations,
) -> Result<(), Error> {
    let sql = |f: ExecFailure| exec_error(Category::Sql, "", f);
    let mut conds: Vec<Vec<u8>> = def
        .from
        .iter()
        .map(|c| [b"c.".as_slice(), &quote_ident(c), b" IS NOT NULL"].concat())
        .collect();
    // SQLite resolves the REFERENCES name case-insensitively (ASCII), so
    // "REFERENCES P" names table p.
    let parent_exists = ffi::query_bytes(
        db,
        b"SELECT COUNT(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ? COLLATE NOCASE",
        &[Param::Text(parent)],
    )
    .map_err(sql)?;
    // A missing parent has no primary key to resolve: every non-NULL row
    // is a violation (contract 5.7).
    if matches!(parent_exists.first().and_then(|r| r.first()), Some(Column::Integer(n)) if *n > 0) {
        let mut to = def.to.clone();
        if to.iter().any(Vec::is_empty) {
            let pk = primary_key_columns(db, parent).map_err(sql)?;
            if pk.len() != def.from.len() {
                return Err(Error::new(
                    Category::Sql,
                    format!(
                        "parent {} has {} primary key column(s), the foreign key has {}",
                        lossy(parent),
                        pk.len(),
                        def.from.len()
                    ),
                ));
            }
            to = pk;
        }
        let matches: Vec<Vec<u8>> = def
            .from
            .iter()
            .zip(&to)
            .map(|(c, p)| [b"p.".as_slice(), &quote_ident(p), b" = c.", &quote_ident(c)].concat())
            .collect();
        conds.push(
            [
                b"NOT EXISTS (SELECT 1 FROM main.".as_slice(),
                &quote_ident(parent),
                b" AS p WHERE ",
                &matches.join(b" AND ".as_slice()),
                b")",
            ]
            .concat(),
        );
    }
    let q = [
        b"SELECT ".as_slice(),
        &value_exprs(b"c.", &def.from),
        b" FROM main.",
        &quote_ident(table),
        b" AS c WHERE ",
        &conds.join(b" AND ".as_slice()),
    ]
    .concat();
    for row in ffi::query_bytes(db, &q, &[]).map_err(sql)? {
        add(out, table.to_vec(), parent.to_vec(), fkid, &fk_values(&row));
    }
    Ok(())
}

fn primary_key_columns(db: &Connection, table: &[u8]) -> Result<Vec<Name>, ExecFailure> {
    let rows = ffi::query_bytes(
        db,
        b"SELECT name FROM pragma_table_info(?, 'main') WHERE pk > 0 ORDER BY pk",
        &[Param::Text(table)],
    )?;
    Ok(rows
        .iter()
        .map(|r| r.first().map(column_name).unwrap_or_default())
        .collect())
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
    let mut defs: BTreeMap<&[u8], BTreeMap<i64, FkDef>> = BTreeMap::new();
    let mut parts = Vec::new();
    let mut violations = Vec::new();
    for ((table, fkid, values, parent), new_rows) in added.iter().take(MAX_REPORTED) {
        if !defs.contains_key(table.as_slice())
            && let Ok(d) = foreign_key_defs(db, table)
        {
            defs.insert(table, d);
        }
        let columns = columns_text(defs.get(table.as_slice()).and_then(|d| d.get(fkid)));
        let (table, parent) = (lossy(table), lossy(parent));
        let mut s = format!("{table}({columns}) = {values} → {parent}");
        if *new_rows > 1 {
            s.push_str(&format!(" ({new_rows} new rows)"));
        }
        parts.push(s);
        violations.push(Violation {
            table,
            columns,
            values: values.clone(),
            parent,
            new_rows: *new_rows,
            existing_rows: None,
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

/// The `fk_violation` error for `off-strict` (Go
/// `describeStrictViolations`): every key with violating rows after the
/// migration, at most [`MAX_REPORTED`] listed as `table(columns) = values
/// → parent (existing rows: E, new rows: N)`, then `and N more`.
fn describe_strict(db: &Connection, label: &str, before: &Violations, after: &Violations) -> Error {
    let mut defs: BTreeMap<&[u8], BTreeMap<i64, FkDef>> = BTreeMap::new();
    let mut parts = Vec::new();
    let mut violations = Vec::new();
    for (key, &n) in after.iter().take(MAX_REPORTED) {
        let (table, fkid, values, parent) = key;
        if !defs.contains_key(table.as_slice())
            && let Ok(d) = foreign_key_defs(db, table)
        {
            defs.insert(table, d);
        }
        let columns = columns_text(defs.get(table.as_slice()).and_then(|d| d.get(fkid)));
        let was = before.get(key).copied().unwrap_or(0);
        let (existing, new_rows) = (was.min(n), n.saturating_sub(was));
        let (table, parent) = (lossy(table), lossy(parent));
        parts.push(format!(
            "{table}({columns}) = {values} → {parent} (existing rows: {existing}, new rows: {new_rows})"
        ));
        violations.push(Violation {
            table,
            columns,
            values: values.clone(),
            parent,
            new_rows,
            existing_rows: Some(existing),
        });
    }
    let more = after.len().saturating_sub(MAX_REPORTED);
    if more > 0 {
        parts.push(format!("and {more} more"));
    }
    Error::new(
        Category::FkViolation,
        format!(
            "{label} ran with foreign keys off-strict and left foreign key violation(s): {}; the migration was rolled back",
            parts.join("; ")
        ),
    )
    .with(|f| {
        f.file = Some(label.to_owned());
        f.violations = violations;
        f.more = Some(u32::try_from(more).unwrap_or(u32::MAX));
    })
}

/// The FK's child columns joined with `", "`, or `?` when unknown.
fn columns_text(def: Option<&FkDef>) -> String {
    def.map_or_else(
        || "?".to_owned(),
        |d| {
            d.from
                .iter()
                .map(|c| lossy(c))
                .collect::<Vec<_>>()
                .join(", ")
        },
    )
}

/// The FK columns as `+col` (contract 5.7): the stored value, with no
/// declared type.
fn value_exprs(prefix: &[u8], cols: &[Name]) -> Vec<u8> {
    cols.iter()
        .map(|c| [b"+".as_slice(), prefix, &quote_ident(c)].concat())
        .collect::<Vec<_>>()
        .join(b", ".as_slice())
}

fn quote_ident(s: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(s.len() + 2);
    out.push(b'"');
    for &b in s {
        if b == b'"' {
            out.push(b'"');
        }
        out.push(b);
    }
    out.push(b'"');
    out
}

fn fk_values(row: &[Column]) -> Vec<FkValue> {
    row.iter()
        .map(|c| match c {
            Column::Null => FkValue::Null,
            Column::Integer(v) => FkValue::Integer(*v),
            Column::Real(v) => FkValue::Real(*v),
            Column::Text(b) => FkValue::Text(b.clone()),
            Column::Blob(b) => FkValue::Blob(b.clone()),
        })
        .collect()
}

/// A name SQLite returned, as its bytes (Go `Scan` into a string).
fn name(v: ValueRef<'_>) -> Name {
    match v {
        ValueRef::Text(b) | ValueRef::Blob(b) => b.to_vec(),
        ValueRef::Integer(i) => i.to_string().into_bytes(),
        ValueRef::Real(f) => peng_core::go_format_float_g(f).into_bytes(),
        ValueRef::Null => Vec::new(),
    }
}

/// [`name`] for a [`ffi::query_bytes`] column.
fn column_name(c: &Column) -> Name {
    match c {
        Column::Text(b) | Column::Blob(b) => b.clone(),
        Column::Integer(i) => i.to_string().into_bytes(),
        Column::Real(f) => peng_core::go_format_float_g(*f).into_bytes(),
        Column::Null => Vec::new(),
    }
}

/// A name as reports show it (contract 2).
fn lossy(b: &[u8]) -> String {
    peng_core::go_lossy_utf8(b)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn key(table: &str, values: &str) -> Key {
        (table.into(), 0, values.to_owned(), b"p".to_vec())
    }

    // A child table with two foreign keys: each is read by its own id
    // (pragma_foreign_key_list numbers the last declared 0), so an orphan
    // of either is keyed by that key's own column and parent.
    #[test]
    fn snapshot_keeps_each_foreign_key_of_a_table_apart() {
        let db = Connection::open_in_memory().unwrap();
        db.execute_batch(
            "CREATE TABLE a (id INTEGER PRIMARY KEY);
             CREATE TABLE b (id INTEGER PRIMARY KEY);
             CREATE TABLE c (x REFERENCES a(id), y REFERENCES b(id));
             INSERT INTO c VALUES (7, NULL), (NULL, 9);",
        )
        .unwrap();
        let got = snapshot(&db).unwrap();
        let mut keys: Vec<(Vec<u8>, i64, Vec<u8>)> = got
            .keys()
            .map(|(t, id, _, p)| (t.clone(), *id, p.clone()))
            .collect();
        keys.sort();
        assert_eq!(
            keys,
            vec![
                (b"c".to_vec(), 0, b"b".to_vec()),
                (b"c".to_vec(), 1, b"a".to_vec())
            ]
        );
        assert_eq!(got.values().sum::<u32>(), 2);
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
