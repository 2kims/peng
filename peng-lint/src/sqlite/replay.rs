//! Replaying migrations on a scratch in-memory SQLite database, so rules
//! see the schema each statement runs against and statements that fail
//! are caught before `peng up` (or any other tool) runs them.
//!
//! Replay runs SQL from the files being linted, which may come from
//! anywhere, so it is fenced in:
//! - the database is `:memory:`, and the statements that could touch files
//!   (ATTACH, DETACH, VACUUM, PRAGMA) are never executed (the caller skips
//!   them; the authorizer refuses ATTACH as a second line of defence);
//! - `load_extension` is compiled out (SQLITE_OMIT_LOAD_EXTENSION);
//! - a progress handler interrupts a statement after a fixed number of
//!   VM steps, so a runaway recursive CTE cannot hang a CI job.

use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering};

use rusqlite::Connection;
use rusqlite::hooks::{AuthAction, AuthContext, Authorization};

/// Progress-handler callbacks per statement before it is interrupted.
/// The handler runs every 1000 VM instructions, so this is about 200
/// million instructions: far more than any schema migration needs.
const STEP_BUDGET: u64 = 200_000;

/// What the query rules need to know about a table.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TableInfo {
    /// Lower-cased column names.
    pub columns: Vec<String>,
    /// Lower-cased columns an index (not partial) or the primary key
    /// starts with: a lookup on one of them does not scan the table.
    pub leading: Vec<String>,
}

pub struct Replay {
    conn: Connection,
    ticks: Arc<AtomicU64>,
}

impl std::fmt::Debug for Replay {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("Replay")
    }
}

/// Why a statement did not run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Failure {
    /// SQLite's error message, and the byte offset in the statement it
    /// points at, when SQLite gives one.
    Sql {
        message: String,
        offset: Option<usize>,
    },
    /// The step budget ran out.
    TooSlow,
}

impl Replay {
    pub fn new() -> Result<Self, String> {
        let mut conn = Connection::open_in_memory().map_err(|e| format!("replay: {e}"))?;
        conn.authorizer(Some(|ctx: AuthContext<'_>| match ctx.action {
            // Only an in-memory database may be attached (attach_memory):
            // a file name could create or read a file.
            AuthAction::Attach {
                filename: ":memory:",
            } => Authorization::Allow,
            AuthAction::Attach { .. } | AuthAction::Detach { .. } => Authorization::Deny,
            _ => Authorization::Allow,
        }))
        .map_err(|e| format!("replay: {e}"))?;
        let ticks = Arc::new(AtomicU64::new(0));
        let t = Arc::clone(&ticks);
        conn.progress_handler(
            1000,
            Some(move || t.fetch_add(1, Ordering::Relaxed) >= STEP_BUDGET),
        )
        .map_err(|e| format!("replay: {e}"))?;
        Ok(Self { conn, ticks })
    }

    /// Whether SQLite takes `expr` as the DEFAULT of a column added to a
    /// table that has rows: SQLite's own verdict, on a scratch table.
    /// `None` when the expression fails for another reason.
    pub fn constant_default(expr: &str) -> Option<bool> {
        let r = Self::new().ok()?;
        r.exec("CREATE TABLE peng_lint_default (a)").ok()?;
        r.exec("INSERT INTO peng_lint_default VALUES (1)").ok()?;
        match r.exec(&format!(
            "ALTER TABLE peng_lint_default ADD COLUMN c DEFAULT {expr}"
        )) {
            Ok(()) => Some(true),
            Err(Failure::Sql { message, .. }) if message.contains("non-constant default") => {
                Some(false)
            }
            Err(_) => None,
        }
    }

    /// Runs one statement.
    pub fn exec(&self, sql: &str) -> Result<(), Failure> {
        self.ticks.store(0, Ordering::Relaxed);
        // Prepare first: a syntax or name error then carries an offset.
        if let Err(e) = self.conn.prepare(sql) {
            return Err(self.failure(e));
        }
        self.conn.execute_batch(sql).map_err(|e| self.failure(e))
    }

    /// Prepares one statement without running it: whether the names it
    /// uses exist in the schema.
    pub fn prepare(&self, sql: &str) -> Result<(), Failure> {
        self.ticks.store(0, Ordering::Relaxed);
        self.conn
            .prepare(sql)
            .map(drop)
            .map_err(|e| self.failure(e))
    }

    /// The single integer `sql` selects (tests).
    #[cfg(test)]
    pub fn count(&self, sql: &str) -> i64 {
        self.conn.query_row(sql, [], |r| r.get(0)).unwrap()
    }

    fn failure(&self, e: rusqlite::Error) -> Failure {
        if self.ticks.load(Ordering::Relaxed) >= STEP_BUDGET {
            return Failure::TooSlow;
        }
        match e {
            rusqlite::Error::SqlInputError { msg, offset, .. } => Failure::Sql {
                message: msg,
                offset: usize::try_from(offset).ok(),
            },
            rusqlite::Error::SqliteFailure(err, msg) => Failure::Sql {
                message: msg.unwrap_or_else(|| err.to_string()),
                offset: None,
            },
            other => Failure::Sql {
                message: other.to_string(),
                offset: None,
            },
        }
    }

    pub fn savepoint(&self) -> bool {
        self.conn.execute_batch("SAVEPOINT peng_lint_down").is_ok()
    }

    pub fn rollback_savepoint(&self) {
        let _ = self
            .conn
            .execute_batch("ROLLBACK TO peng_lint_down; RELEASE peng_lint_down");
    }

    /// Tables, other than `table` itself, with a foreign key that
    /// references `table` (case-insensitively, as SQLite compares names).
    pub fn referencing_tables(&self, table: &str) -> Vec<String> {
        let sql = "SELECT DISTINCT m.name FROM sqlite_schema AS m, pragma_foreign_key_list(m.name) AS f \
                   WHERE m.type = 'table' AND f.\"table\" = ?1 COLLATE NOCASE AND m.name <> ?1 COLLATE NOCASE \
                   ORDER BY 1";
        self.ticks.store(0, Ordering::Relaxed);
        let Ok(mut st) = self.conn.prepare(sql) else {
            return Vec::new();
        };
        st.query_map([table], |r| r.get::<_, String>(0))
            .map(|rows| rows.filter_map(Result::ok).collect())
            .unwrap_or_default()
    }

    /// Attaches an empty in-memory database as `schema`, for migrations
    /// that create tables in an attached database (`CREATE TABLE
    /// other.t …`). Nothing is written anywhere.
    pub fn attach_memory(&self, schema: &str) -> bool {
        let quoted = format!("\"{}\"", schema.replace('"', "\"\""));
        self.conn
            .execute_batch(&format!("ATTACH ':memory:' AS {quoted}"))
            .is_ok()
    }

    /// Whether a table (or view) named `name` exists.
    pub fn table_exists(&self, name: &str) -> bool {
        self.conn
            .query_row(
                "SELECT count(*) FROM sqlite_schema WHERE type IN ('table', 'view') AND name = ?1 COLLATE NOCASE",
                [name],
                |r| r.get::<_, i64>(0),
            )
            .is_ok_and(|n| n > 0)
    }

    /// Whether `name` is one of SQLite's own tables: `sqlite_…` (which no
    /// one may create), or `pragma_X` for a pragma X that SQLite offers as a
    /// table-valued function. sqlc schemas declare these to type queries
    /// that read them; replay must not create them.
    pub fn is_builtin_table(&self, name: &str) -> bool {
        let lower = name.to_lowercase();
        if lower.starts_with("sqlite_") {
            return true;
        }
        let Some(pragma) = lower.strip_prefix("pragma_") else {
            return false;
        };
        self.conn
            .query_row(
                "SELECT count(*) FROM pragma_pragma_list WHERE name = ?1",
                [pragma],
                |r| r.get::<_, i64>(0),
            )
            .is_ok_and(|n| n > 0)
    }

    /// SQLite's query plan for `sql` (the detail column of EXPLAIN QUERY
    /// PLAN), with its parameters unbound; `None` if it does not prepare.
    pub fn query_plan(&self, sql: &str) -> Option<Vec<String>> {
        self.ticks.store(0, Ordering::Relaxed);
        let mut st = self
            .conn
            .prepare(&format!("EXPLAIN QUERY PLAN {sql}"))
            .ok()?;
        let mut rows = st.raw_query();
        let mut out = Vec::new();
        while let Ok(Some(row)) = rows.next() {
            out.push(row.get::<_, String>(3).ok()?);
        }
        Some(out)
    }

    /// `table`'s columns, and the columns some index (not a partial one)
    /// or the primary key starts with, lower-cased. `None` for anything but
    /// an ordinary table: a view, a virtual table, a CTE.
    pub fn table_info(&self, table: &str) -> Option<TableInfo> {
        self.ticks.store(0, Ordering::Relaxed);
        let ordinary: bool = self
            .conn
            .query_row(
                "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?1 COLLATE NOCASE \
                 AND sql NOT LIKE 'CREATE VIRTUAL%'",
                [table],
                |r| r.get::<_, i64>(0),
            )
            .ok()?
            > 0;
        if !ordinary {
            return None;
        }
        let list = |sql: &str, arg: &str| -> Vec<String> {
            let Ok(mut st) = self.conn.prepare(sql) else {
                return Vec::new();
            };
            st.query_map([arg], |r| r.get::<_, Option<String>>(0))
                .map(|rows| {
                    rows.filter_map(Result::ok)
                        .flatten()
                        .map(|s| s.to_lowercase())
                        .collect()
                })
                .unwrap_or_default()
        };
        let columns = list("SELECT name FROM pragma_table_info(?1)", table);
        let mut leading: Vec<String> =
            list("SELECT name FROM pragma_table_info(?1) WHERE pk = 1", table);
        for index in list(
            "SELECT name FROM pragma_index_list(?1) WHERE partial = 0",
            table,
        ) {
            leading.extend(list(
                "SELECT name FROM pragma_index_info(?1) WHERE seqno = 0",
                &index,
            ));
        }
        Some(TableInfo { columns, leading })
    }

    /// The foreign keys of `table` whose child columns are not the leading
    /// columns of an index SQLite can use for them: `(child columns,
    /// parent table)`. SQLite does not index child keys itself, so without
    /// one, every delete or key change in the parent scans `table`. The
    /// primary key counts; partial indexes and expression indexes do not.
    pub fn unindexed_foreign_keys(&self, table: &str) -> Vec<(Vec<String>, String)> {
        self.ticks.store(0, Ordering::Relaxed);
        let strings = |sql: &str, arg: &str| -> Vec<Vec<Option<String>>> {
            let Ok(mut st) = self.conn.prepare(sql) else {
                return Vec::new();
            };
            let n = st.column_count();
            st.query_map([arg], |r| {
                (0..n).map(|i| r.get::<_, Option<String>>(i)).collect()
            })
            .map(|rows| rows.filter_map(Result::ok).collect())
            .unwrap_or_default()
        };
        // Foreign keys: id, child column, parent table, in column order.
        let mut fks: Vec<(String, Vec<String>, String)> = Vec::new();
        for row in strings(
            "SELECT CAST(id AS TEXT), \"from\", \"table\" FROM pragma_foreign_key_list(?1) ORDER BY id, seq",
            table,
        ) {
            let (Some(id), Some(col), Some(parent)) =
                (row[0].clone(), row[1].clone(), row[2].clone())
            else {
                continue;
            };
            match fks.last_mut() {
                Some(fk) if fk.0 == id => fk.1.push(col),
                _ => fks.push((id, vec![col], parent)),
            }
        }
        if fks.is_empty() {
            return Vec::new();
        }
        // Column lists of the indexes that can serve them.
        let mut indexes: Vec<Vec<String>> = Vec::new();
        for row in strings(
            "SELECT name FROM pragma_index_list(?1) WHERE partial = 0",
            table,
        ) {
            let Some(name) = row[0].clone() else { continue };
            let cols: Vec<Option<String>> = strings(
                "SELECT name FROM pragma_index_info(?1) ORDER BY seqno",
                &name,
            )
            .into_iter()
            .map(|r| r[0].clone())
            .collect();
            indexes.push(cols.into_iter().map_while(|c| c).collect());
        }
        let pk: Vec<String> = strings(
            "SELECT name FROM pragma_table_info(?1) WHERE pk > 0 ORDER BY pk",
            table,
        )
        .into_iter()
        .filter_map(|r| r[0].clone())
        .collect();
        indexes.push(pk);
        let covers = |idx: &[String], cols: &[String]| {
            idx.len() >= cols.len() && idx.iter().zip(cols).all(|(a, b)| a.eq_ignore_ascii_case(b))
        };
        let mut out: Vec<(Vec<String>, String)> = fks
            .into_iter()
            .filter(|(_, cols, _)| !indexes.iter().any(|i| covers(i, cols)))
            .map(|(_, cols, parent)| (cols, parent))
            .collect();
        out.sort();
        out
    }
}

/// What is wrong with a foreign key, against the final schema.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum FkProblem {
    /// The parent table does not exist.
    MissingParent,
    /// The parent columns are not the parent's primary key or the columns
    /// of a unique index (not partial) on it, so SQLite cannot check the
    /// key: "foreign key mismatch".
    Mismatch,
}

/// The marker SQLite adds to the error when it would have read a
/// double-quoted identifier as a string.
const DQS_HINT: &str = "should this be a string literal in single-quotes?";

impl Replay {
    /// The byte ranges in `sql` of double-quoted words SQLite reads as
    /// strings only because no column of that name is in scope. Found by
    /// preparing `sql` with double-quoted strings turned off: each failure
    /// points at one, which is then written as a string and the statement
    /// prepared again. Nothing runs.
    pub fn double_quoted_strings(&self, sql: &str) -> Vec<std::ops::Range<usize>> {
        use rusqlite::config::DbConfig;
        let set = |on: bool| {
            let _ = self
                .conn
                .set_db_config(DbConfig::SQLITE_DBCONFIG_DQS_DML, on);
            let _ = self
                .conn
                .set_db_config(DbConfig::SQLITE_DBCONFIG_DQS_DDL, on);
        };
        // Accepted as it is, with double-quoted strings on: else the
        // statement fails for another reason, and replay reports that.
        self.ticks.store(0, Ordering::Relaxed);
        if self.conn.prepare(sql).is_err() {
            return Vec::new();
        }
        set(false);
        let mut found: Vec<std::ops::Range<usize>> = Vec::new();
        for _ in 0..64 {
            // The statement with every word found so far written as a
            // string, and where each original byte moved to.
            let mut text = String::with_capacity(sql.len());
            let mut origin: Vec<usize> = Vec::with_capacity(sql.len());
            let mut at = 0;
            let mut sorted = found.clone();
            sorted.sort_by_key(|r| r.start);
            for r in &sorted {
                text.push_str(&sql[at..r.start]);
                origin.extend(at..r.start);
                let lit = format!("'{}'", unquote_double(&sql[r.clone()]).replace('\'', "''"));
                origin.extend(std::iter::repeat_n(r.start, lit.len()));
                text.push_str(&lit);
                at = r.end;
            }
            text.push_str(&sql[at..]);
            origin.extend(at..sql.len());
            self.ticks.store(0, Ordering::Relaxed);
            let Err(e) = self.conn.prepare(&text) else {
                break;
            };
            let Failure::Sql {
                message,
                offset: Some(o),
            } = self.failure(e)
            else {
                break;
            };
            if !message.contains(DQS_HINT) {
                break;
            }
            let Some(&start) = origin.get(o) else { break };
            let Some(len) = double_quoted_len(&sql[start..]) else {
                break;
            };
            if found.iter().any(|r| r.start == start) {
                break;
            }
            found.push(start..start + len);
        }
        set(true);
        found.sort_by_key(|r| r.start);
        found
    }

    /// The foreign keys of `table` that cannot work: `(child columns,
    /// parent table, problem)`. SQLite accepts both when the table is
    /// created and fails every write to it later, when foreign keys are on.
    pub fn foreign_key_problems(&self, table: &str) -> Vec<(Vec<String>, String, FkProblem)> {
        self.ticks.store(0, Ordering::Relaxed);
        // id, child column, parent table, parent column (None: the parent's
        // primary key), in column order.
        type Fk = (i64, Vec<String>, String, Vec<Option<String>>);
        let mut fks: Vec<Fk> = Vec::new();
        let Ok(mut st) = self.conn.prepare(
            "SELECT id, \"from\", \"table\", \"to\" FROM pragma_foreign_key_list(?1) ORDER BY id, seq",
        ) else {
            return Vec::new();
        };
        let rows = st.query_map([table], |r| {
            Ok((
                r.get::<_, i64>(0)?,
                r.get::<_, String>(1)?,
                r.get::<_, String>(2)?,
                r.get::<_, Option<String>>(3)?,
            ))
        });
        for (id, from, parent, to) in rows.into_iter().flatten().flatten() {
            match fks.last_mut() {
                Some(fk) if fk.0 == id => {
                    fk.1.push(from);
                    fk.3.push(to);
                }
                _ => fks.push((id, vec![from], parent, vec![to])),
            }
        }
        drop(st);
        // SQLite's own check: an error names a mismatched key's parent.
        let checked = self
            .conn
            .execute_batch(&format!("PRAGMA foreign_key_check({})", quote(table)));
        let mismatch = checked.is_err_and(|e| e.to_string().contains("foreign key mismatch"));
        let mut out = Vec::new();
        for (_, cols, parent, to) in fks {
            if !self.table_exists(&parent) {
                out.push((cols, parent, FkProblem::MissingParent));
            } else if mismatch && !self.key_matches(&parent, &to) {
                out.push((cols, parent, FkProblem::Mismatch));
            }
        }
        out
    }

    /// Whether `index_sql`, a CREATE UNIQUE INDEX on `table`, can fail on
    /// rows the migration filled in itself. Inside a savepoint that is rolled
    /// back, it inserts pairs of rows built to collide: equal in every column
    /// but the ones a unique key forces apart, with no NULLs, with each
    /// nullable column NULL on its own, and with all of them NULL, so a WHERE
    /// that skips NULLs leaves a pair behind. Columns in
    /// `added` (the migration added them) are left to their defaults. Then it
    /// runs the migration's writes to the table and the index: `Some(true)` if the index
    /// fails on duplicates, `Some(false)` if it builds, `None` if the rows or
    /// the writes could not run. The table's own rows are set aside first,
    /// so that a seed row cannot collide with the probe's on a key the
    /// probe keeps apart.
    pub fn unique_index_collides(
        &self,
        table: &str,
        added: &[String],
        writes: &[&str],
        index_sql: &str,
    ) -> Option<bool> {
        self.ticks.store(0, Ordering::Relaxed);
        // Deferred foreign keys: rows that point at the ones set aside do not
        // stop the DELETE, and everything is rolled back before a commit.
        let deferred: i64 = self
            .conn
            .query_row("PRAGMA defer_foreign_keys", [], |r| r.get(0))
            .unwrap_or(0);
        let result = self
            .conn
            .execute_batch(&format!(
                "SAVEPOINT peng_lint_empty; PRAGMA defer_foreign_keys = ON; DELETE FROM {};",
                quote(table)
            ))
            .ok()
            .and_then(|()| self.probe_rows(table, added, writes, index_sql));
        let _ = self
            .conn
            .execute_batch(&format!(
                "ROLLBACK TO peng_lint_empty; RELEASE peng_lint_empty; PRAGMA defer_foreign_keys = {deferred}"
            ));
        result
    }

    /// [`Self::unique_index_collides`] on the emptied table.
    fn probe_rows(
        &self,
        table: &str,
        added: &[String],
        updates: &[&str],
        index_sql: &str,
    ) -> Option<bool> {
        // name, declared type, NOT NULL, primary-key position, has a default.
        type Col = (String, String, bool, i64, bool);
        let cols: Vec<Col> = {
            let mut st = self
                .conn
                .prepare(
                    "SELECT name, type, \"notnull\", pk, dflt_value IS NOT NULL FROM pragma_table_xinfo(?1) WHERE hidden = 0 ORDER BY cid",
                )
                .ok()?;
            st.query_map([table], |r| {
                Ok((
                    r.get(0)?,
                    r.get(1)?,
                    r.get::<_, i64>(2)? != 0,
                    r.get(3)?,
                    r.get::<_, i64>(4)? != 0,
                ))
            })
            .ok()?
            .collect::<Result<_, _>>()
            .ok()?
        };
        let lower = |s: &str| s.to_lowercase();
        let given: Vec<&Col> = cols
            .iter()
            .filter(|c| !added.contains(&lower(&c.0)))
            .collect();
        // The columns each unique key (the primary key, unique indexes) is
        // kept apart by: one per key, preferring one the updates do not name,
        // so that copying it does not make the probe rows unique.
        let mentioned = |c: &str| {
            updates.iter().any(|u| {
                super::lex::tokens(u)
                    .iter()
                    .any(|t| t.name(u).is_some_and(|n| n.eq_ignore_ascii_case(c)))
            })
        };
        let mut keys: Vec<Vec<String>> = Vec::new();
        let mut pk: Vec<(i64, String)> = cols
            .iter()
            .filter(|c| c.3 > 0)
            .map(|c| (c.3, c.0.clone()))
            .collect();
        pk.sort();
        keys.push(pk.into_iter().map(|(_, n)| n).collect());
        {
            let mut st = self
                .conn
                .prepare("SELECT name FROM pragma_index_list(?1) WHERE \"unique\" = 1")
                .ok()?;
            let names: Vec<String> = st
                .query_map([table], |r| r.get(0))
                .ok()?
                .collect::<Result<_, _>>()
                .ok()?;
            for name in names {
                let mut st = self
                    .conn
                    .prepare("SELECT name FROM pragma_index_info(?1) ORDER BY seqno")
                    .ok()?;
                let key: Vec<Option<String>> = st
                    .query_map([&name], |r| r.get(0))
                    .ok()?
                    .collect::<Result<_, _>>()
                    .ok()?;
                keys.push(key.into_iter().flatten().collect());
            }
        }
        let mut apart: Vec<String> = Vec::new();
        for key in keys.iter().filter(|k| !k.is_empty()) {
            if key.iter().any(|k| apart.contains(&lower(k))) {
                continue;
            }
            let pick = key
                .iter()
                .rev()
                .find(|k| !mentioned(k))
                .unwrap_or(&key[key.len() - 1]);
            apart.push(lower(pick));
        }
        let value = |ty: &str, row: usize, distinct: bool| -> String {
            let n = if distinct { row + 1 } else { 1 };
            let ty = ty.to_ascii_uppercase();
            if ty.contains("INT") {
                n.to_string()
            } else if ty.contains("CHAR")
                || ty.contains("CLOB")
                || ty.contains("TEXT")
                || ty.is_empty()
                || ty == "ANY"
            {
                format!("'v{n}'")
            } else if ty.contains("BLOB") {
                format!("x'{n:02x}'")
            } else if ty.contains("REAL") || ty.contains("FLOA") || ty.contains("DOUB") {
                format!("{n}.5")
            } else {
                n.to_string()
            }
        };
        // Pairs of equal rows: nothing NULL, then each nullable column NULL on
        // its own, then all of them NULL. A WHERE that skips NULLs in any
        // column leaves a pair at the shared default.
        let nullable: Vec<&str> = given
            .iter()
            .filter(|c| !c.2 && c.3 == 0 && !apart.contains(&lower(&c.0)))
            .map(|c| c.0.as_str())
            .take(16)
            .collect();
        let mut variants: Vec<Vec<&str>> = vec![Vec::new()];
        variants.extend(nullable.iter().map(|c| vec![*c]));
        if nullable.len() > 1 {
            variants.push(nullable.clone());
        }
        // A made-up value may break one of the table's CHECKs. SQLite names
        // the check that failed; its literals are what it allows, so each
        // column it names tries them in turn until a trial row inserts.
        let mut overrides: std::collections::HashMap<String, (usize, String)> =
            std::collections::HashMap::new();
        let row_sql =
            |row: usize,
             nulls: &[&str],
             overrides: &std::collections::HashMap<String, (usize, String)>| {
                let mut names = Vec::new();
                let mut values = Vec::new();
                for c in &given {
                    let distinct = apart.contains(&lower(&c.0));
                    let v = if nulls.contains(&c.0.as_str()) {
                        "NULL".to_owned()
                    } else if c.4 && !distinct {
                        // A column with a default keeps it (it meets the table's
                        // own CHECKs).
                        continue;
                    } else if let Some((_, v)) = overrides.get(&lower(&c.0)).filter(|_| !distinct) {
                        v.clone()
                    } else {
                        value(&c.1, row, distinct)
                    };
                    names.push(quote(&c.0));
                    values.push(v);
                }
                if names.is_empty() {
                    format!("INSERT INTO {} DEFAULT VALUES;", quote(table))
                } else {
                    format!(
                        "INSERT INTO {} ({}) VALUES ({});",
                        quote(table),
                        names.join(", "),
                        values.join(", ")
                    )
                }
            };
        let table_sql: String = self
            .conn
            .query_row(
                "SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = ?1 COLLATE NOCASE",
                [table],
                |r| r.get(0),
            )
            .unwrap_or_default();
        for _ in 0..64 {
            self.ticks.store(0, Ordering::Relaxed);
            let trial = format!(
                "SAVEPOINT peng_lint_trial; {} ",
                row_sql(0, &[], &overrides)
            );
            let result = self.conn.execute_batch(&trial);
            let _ = self
                .conn
                .execute_batch("ROLLBACK TO peng_lint_trial; RELEASE peng_lint_trial");
            let Err(e) = result else { break };
            let message = e.to_string();
            let (_, failed) = message.split_once("CHECK constraint failed: ")?;
            let check = check_expression(&table_sql, failed).unwrap_or_else(|| failed.to_owned());
            let toks = super::lex::tokens(&check);
            let literals: Vec<String> = toks
                .iter()
                .filter(|t| matches!(t.kind, super::lex::Kind::String | super::lex::Kind::Number))
                .map(|t| t.text(&check).to_owned())
                .collect();
            let named: Vec<String> = toks
                .iter()
                .filter_map(|t| {
                    t.name(&check)
                        .filter(|_| t.kind != super::lex::Kind::String)
                })
                .map(|n| lower(&n))
                .filter(|n| {
                    given
                        .iter()
                        .any(|c| lower(&c.0) == *n && !(c.4 || apart.contains(n)))
                })
                .collect();
            // The next untried literal for the first column that has one.
            let next = named.iter().find_map(|col| {
                let i = overrides.get(col).map_or(0, |(i, _)| i + 1);
                literals.get(i).map(|v| (col.clone(), (i, v.clone())))
            });
            let (col, choice) = next?;
            overrides.insert(col, choice);
        }
        let mut sql = String::from("SAVEPOINT peng_lint_probe;");
        for (row, nulls) in variants.iter().flat_map(|v| [v, v]).enumerate() {
            sql.push_str(&row_sql(row, nulls, &overrides));
        }
        let rollback = || {
            let _ = self
                .conn
                .execute_batch("ROLLBACK TO peng_lint_probe; RELEASE peng_lint_probe");
        };
        if self.conn.execute_batch(&sql).is_err() {
            rollback();
            return None;
        }
        for u in updates {
            self.ticks.store(0, Ordering::Relaxed);
            if self.conn.execute_batch(u).is_err() {
                rollback();
                return None;
            }
        }
        // Writes that delete every probe row (a DELETE whose condition the
        // made-up values happen to meet) leave nothing to learn from.
        let left: i64 = self
            .conn
            .query_row(&format!("SELECT count(*) FROM {}", quote(table)), [], |r| {
                r.get(0)
            })
            .unwrap_or(0);
        if left == 0 {
            rollback();
            return None;
        }
        self.ticks.store(0, Ordering::Relaxed);
        let result = match self.conn.execute_batch(index_sql) {
            Ok(()) => Some(false),
            Err(e) if e.to_string().contains("UNIQUE constraint failed") => Some(true),
            Err(_) => None,
        };
        rollback();
        result
    }

    /// Whether a foreign key to `parent(to)` can be checked: SQLite's own
    /// verdict, on a throwaway child table holding only that key.
    fn key_matches(&self, parent: &str, to: &[Option<String>]) -> bool {
        let cols: Vec<String> = (0..to.len()).map(|i| format!("c{i}")).collect();
        let parent_cols = if to.iter().all(Option::is_some) {
            format!(
                " ({})",
                to.iter()
                    .flatten()
                    .map(|c| quote(c))
                    .collect::<Vec<_>>()
                    .join(", ")
            )
        } else {
            String::new()
        };
        let probe = "peng_lint_fk_probe";
        let sql = format!(
            "SAVEPOINT {probe}; CREATE TABLE {probe} ({c}, FOREIGN KEY ({c}) REFERENCES {}{parent_cols});",
            quote(parent),
            c = cols.join(", "),
        );
        let ok = self.conn.execute_batch(&sql).is_ok()
            && self
                .conn
                .execute_batch(&format!("PRAGMA foreign_key_check({probe})"))
                .is_ok();
        let _ = self
            .conn
            .execute_batch(&format!("ROLLBACK TO {probe}; RELEASE {probe}"));
        ok
    }
}

/// The expression of the CHECK that SQLite reports as `failed`: the
/// expression itself for an unnamed check, else the one named so in the
/// table's CREATE statement (`CONSTRAINT failed CHECK (…)`).
fn check_expression(table_sql: &str, failed: &str) -> Option<String> {
    let toks = super::lex::tokens(table_sql);
    // The name may also be a column's, so look for the whole
    // `CONSTRAINT name CHECK` rather than its first mention.
    let at = (1..toks.len().saturating_sub(1)).find(|&i| {
        toks[i]
            .name(table_sql)
            .is_some_and(|n| n.eq_ignore_ascii_case(failed.trim()))
            && toks[i - 1].is_kw(table_sql, "CONSTRAINT")
            && toks[i + 1].is_kw(table_sql, "CHECK")
    })?;
    let open = toks.get(at + 2)?;
    let mut depth = 0usize;
    for t in &toks[at + 2..] {
        if t.is_punct(table_sql, "(") {
            depth += 1;
        } else if t.is_punct(table_sql, ")") {
            depth -= 1;
            if depth == 0 {
                return Some(table_sql[open.end..t.start].to_owned());
            }
        }
    }
    None
}

/// `name` as a double-quoted SQL identifier.
fn quote(name: &str) -> String {
    format!("\"{}\"", name.replace('"', "\"\""))
}

/// The length of the double-quoted identifier `s` starts with.
fn double_quoted_len(s: &str) -> Option<usize> {
    let b = s.as_bytes();
    if b.first() != Some(&b'"') {
        return None;
    }
    let mut i = 1;
    while i < b.len() {
        if b[i] == b'"' {
            if b.get(i + 1) == Some(&b'"') {
                i += 2;
                continue;
            }
            return Some(i + 1);
        }
        i += 1;
    }
    None
}

/// The text of a double-quoted identifier.
pub fn unquote_double(s: &str) -> String {
    s[1..s.len() - 1].replace("\"\"", "\"")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn runs_and_reports() {
        let r = Replay::new().unwrap();
        r.exec("CREATE TABLE a (id INTEGER PRIMARY KEY)").unwrap();
        r.exec("CREATE TABLE b (a_id INTEGER REFERENCES a(id))")
            .unwrap();
        r.exec("CREATE TABLE c (x INTEGER REFERENCES \"A\"(id)) STRICT")
            .unwrap();
        assert_eq!(r.referencing_tables("a"), ["b", "c"]);
        match r.exec("ALTER TABLE a ADD COLUMN n TEXT UNIQUE") {
            Err(Failure::Sql { message, .. }) => {
                assert!(message.contains("Cannot add a UNIQUE column"), "{message}");
            }
            other => panic!("{other:?}"),
        }
        match r.exec("SELECT nope FROM a") {
            Err(Failure::Sql { message, offset }) => {
                assert!(message.contains("no such column"), "{message}");
                assert_eq!(offset, Some(7));
            }
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn unindexed_foreign_keys() {
        let r = Replay::new().unwrap();
        r.exec("CREATE TABLE p (id INTEGER PRIMARY KEY, a INT, b INT, UNIQUE (a, b))")
            .unwrap();
        r.exec(
            "CREATE TABLE c (id INTEGER PRIMARY KEY, \
             p1 INTEGER REFERENCES p(id), \
             p2 INTEGER REFERENCES p(id), \
             p3 INTEGER REFERENCES p(id), \
             p4 INTEGER REFERENCES p(id), \
             x INT, y INT, FOREIGN KEY (x, y) REFERENCES p(a, b))",
        )
        .unwrap();
        r.exec("CREATE INDEX c_p1 ON c (p1)").unwrap();
        r.exec("CREATE INDEX c_p2_x ON c (p2, x)").unwrap();
        r.exec("CREATE INDEX c_p3_partial ON c (p3) WHERE p3 IS NOT NULL")
            .unwrap();
        r.exec("CREATE INDEX c_x ON c (x)").unwrap();
        let got = r.unindexed_foreign_keys("c");
        assert_eq!(
            got,
            [
                (vec!["p3".to_owned()], "p".to_owned()),
                (vec!["p4".to_owned()], "p".to_owned()),
                (vec!["x".to_owned(), "y".to_owned()], "p".to_owned()),
            ]
        );
        // The primary key's own columns count (WITHOUT ROWID or rowid alias).
        r.exec("CREATE TABLE j (p_id INTEGER REFERENCES p(id), k TEXT, PRIMARY KEY (p_id, k)) WITHOUT ROWID")
            .unwrap();
        assert!(r.unindexed_foreign_keys("j").is_empty());
        assert!(r.unindexed_foreign_keys("p").is_empty());
    }

    #[test]
    fn attaches_only_in_memory_databases() {
        let r = Replay::new().unwrap();
        assert!(r.attach_memory("baz"));
        r.exec("CREATE TABLE baz.users (id INTEGER PRIMARY KEY)")
            .unwrap();
        r.exec("SELECT id FROM baz.users").unwrap();
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("x.db");
        assert!(
            r.exec(&format!("ATTACH '{}' AS x", path.display()))
                .is_err()
        );
        assert!(!path.exists());
    }

    #[test]
    fn builtin_tables() {
        let r = Replay::new().unwrap();
        for n in [
            "sqlite_master",
            "SQLITE_TEMP_MASTER",
            "pragma_table_info",
            "pragma_foreign_key_list",
            "pragma_user_version",
        ] {
            assert!(r.is_builtin_table(n), "{n}");
        }
        for n in ["pragma_notes", "users", "sqlitex"] {
            assert!(!r.is_builtin_table(n), "{n}");
        }
    }

    #[test]
    fn attach_is_refused_and_creates_no_file() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("x.db");
        let r = Replay::new().unwrap();
        let sql = format!("ATTACH '{}' AS x", path.display());
        assert!(r.exec(&sql).is_err());
        assert!(!path.exists());
        // The caller never executes VACUUM; the authorizer refuses it
        // anyway, because VACUUM INTO attaches its target.
        let sql = format!("VACUUM INTO '{}'", path.display());
        assert!(r.exec(&sql).is_err());
        assert!(!path.exists(), "VACUUM INTO wrote a file");
    }

    #[test]
    fn runaway_statement_is_interrupted() {
        let r = Replay::new().unwrap();
        let e = r
            .exec("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n) SELECT count(*) FROM n")
            .unwrap_err();
        assert_eq!(e, Failure::TooSlow);
        // The connection still works afterwards.
        r.exec("CREATE TABLE ok (x)").unwrap();
    }
}
