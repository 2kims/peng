//! Checking an app's queries against the schema its migrations build.
//!
//! After the schema files replay, every statement of a query file is
//! prepared, never executed, on the scratch database. A query that names
//! a table or column the migrations dropped or renamed then fails here,
//! as it would in the app. Query files are sqlc's: `-- name: X :one`
//! comments name the queries, and sqlc's macros become plain parameters
//! (`sqlc.arg(x)`, `sqlc.narg(x)` and `sqlc.slice(x)` become `?`,
//! `sqlc.embed(t)` becomes `t.*`).

use super::lex;
use super::replay::{Failure, Replay};
use crate::ignore::{Comment, Ignores};
use crate::lines::LineIndex;
use crate::model::{Finding, Level};
use crate::rules::{Selection, docs_url};

pub const RULE: &str = "sqlite-query-fails";

#[derive(Debug)]
pub struct QueryInput<'a> {
    pub source: &'a str,
}

/// sqlc's macros, rewritten to SQL SQLite prepares. Returns the rewritten
/// text; a statement without macros comes back unchanged.
pub fn rewrite_macros(sql: &str) -> String {
    let mut out = String::with_capacity(sql.len());
    let mut rest = sql;
    while let Some(at) = rest.find("sqlc.") {
        out.push_str(&rest[..at]);
        let after = &rest[at + 5..];
        let macro_name: String = after
            .chars()
            .take_while(|c| c.is_ascii_alphabetic())
            .collect();
        let args = after[macro_name.len()..].trim_start();
        let close = args
            .strip_prefix('(')
            .and_then(|a| a.find(')').map(|i| (a, i)));
        match (macro_name.as_str(), close) {
            ("arg" | "narg" | "slice", Some((a, i))) => {
                out.push('?');
                rest = &a[i + 1..];
            }
            ("embed", Some((a, i))) => {
                out.push_str(a[..i].trim());
                out.push_str(".*");
                rest = &a[i + 1..];
            }
            _ => {
                out.push_str("sqlc.");
                rest = after;
            }
        }
    }
    out.push_str(rest);
    out
}

/// The `-- name: X` comment that names the statement starting at `start`
/// (the last one between the previous statement and this one): the name
/// and the comment.
fn query_name<'s>(
    src: &'s str,
    comments: &[lex::Token],
    from: usize,
    start: usize,
) -> Option<(&'s str, lex::Token)> {
    comments
        .iter()
        .rev()
        .filter(|c| c.start >= from && c.end <= start)
        .find_map(|c| {
            let body = c.text(src).strip_prefix("--")?.trim();
            let name = body.strip_prefix("name:")?.split_whitespace().next()?;
            Some((name, *c))
        })
}

/// Prepares every statement of one query file. `replay` holds the schema.
pub const UNINDEXED: &str = "sqlite-query-unindexed-lookup";
pub const UNBOUNDED: &str = "sqlite-query-unbounded-write";
pub const DOUBLE_QUOTED: &str = "sqlite-double-quoted-string";

/// Prepares every statement of one query file (`sqlite-query-fails`), and
/// checks the ones that prepare against the opt-in query rules. `replay`
/// holds the schema.
pub fn check(replay: &Replay, q: &QueryInput<'_>, selection: &Selection) -> Vec<Finding> {
    let rules = [RULE, UNINDEXED, UNBOUNDED, DOUBLE_QUOTED];
    if !rules.iter().any(|r| selection.on(r)) {
        return Vec::new();
    }
    let src = q.source;
    let index = LineIndex::new(src);
    let lexed = lex::lex(src);
    let comments: Vec<Comment<'_>> = lexed
        .comments
        .iter()
        .filter_map(|t| Comment::from_token(t.text(src), t.start))
        .collect();
    let ignores = Ignores::new(src, &index, &comments);
    let mut out = Vec::new();
    // Findings at a token, not at the query's name line.
    let mut at_tokens = Vec::new();
    let mut prev_end = 0;
    let named_queries = lexed.comments.iter().any(|c| {
        c.text(src)
            .strip_prefix("--")
            .is_some_and(|b| b.trim_start().starts_with("name:"))
    });
    for s in &lexed.statements {
        let name = query_name(src, &lexed.comments, prev_end, s.start);
        prev_end = s.end;
        // sqlc's queries are the statements a `-- name:` comment names;
        // anything else in a query file (a schema sqlc also reads, say)
        // is not one, and unnamed DDL is schema in any query file.
        let ddl = ["CREATE", "ALTER", "DROP"].iter().any(|k| s.kw(src, 0, k));
        if name.is_none() && (named_queries || ddl) {
            continue;
        }
        let text = rewrite_macros(&src[s.start..s.end]);
        let what = name.map_or_else(|| "this query".to_owned(), |(n, _)| format!("query {n}"));
        // A query's findings are about it as a whole: at its `-- name:`
        // line (where an ignore comment above it applies), else at the
        // first line of the statement.
        let (start, end) = match name {
            Some((_, c)) => (c.start, c.end),
            None => (
                s.start,
                src[s.start..s.end]
                    .find('\n')
                    .map_or(s.end, |i| s.start + i),
            ),
        };
        let mut add = |rule: &str, message: String, help: String| {
            if !selection.on(rule) {
                return;
            }
            let f = Finding {
                rule: rule.to_owned(),
                level: Level::Warning,
                message,
                help: Some(help),
                start,
                end,
                start_pos: index.pos(src, start),
                end_pos: index.pos(src, end),
                fix: None,
                docs_url: docs_url(rule),
            };
            if !ignores.ignored(&f) {
                out.push(f);
            }
        };
        if let Err(Failure::Sql { message, .. }) = replay.prepare(&text) {
            add(
                RULE,
                format!("{what} does not prepare against the schema: {message}"),
                "The schema is the migrations as replayed in order. Fix the query, or the migration that changed what it uses.".into(),
            );
            continue;
        }
        let toks = lex::tokens(&text);
        if selection.on(DOUBLE_QUOTED) {
            // Macros change the text, not the double-quoted words: the n-th
            // one in the prepared text is the n-th in the file.
            let quoted = |t: &str, base: usize| -> Vec<usize> {
                lex::tokens(t)
                    .iter()
                    .filter(|k| t[k.start..].starts_with('"'))
                    .map(|k| base + k.start)
                    .collect()
            };
            let in_text = quoted(&text, 0);
            let in_src = quoted(&src[s.start..s.end], s.start);
            for r in replay.double_quoted_strings(&text) {
                let Some(n) = in_text.iter().position(|&p| p == r.start) else {
                    continue;
                };
                let (Some(&at), true) = (in_src.get(n), in_text.len() == in_src.len()) else {
                    continue;
                };
                let (start, end) = (at, at + r.len());
                let word = super::replay::unquote_double(&src[start..end]);
                let lit = format!("'{}'", word.replace('\'', "''"));
                let f = Finding {
                    rule: DOUBLE_QUOTED.to_owned(),
                    level: Level::Warning,
                    message: format!(
                        "{what}: `\"{word}\"` is an identifier: SQLite reads it as the string {lit} only because no column is named `{word}`"
                    ),
                    help: Some(format!(
                        "Write strings in single quotes ({lit}). A column named `{word}` added later would silently change what the query means, and SQLite builds without double-quoted strings (as SQLite recommends) reject it."
                    )),
                    start,
                    end,
                    start_pos: index.pos(src, start),
                    end_pos: index.pos(src, end),
                    fix: Some(crate::model::Fix {
                        title: format!("Write it as the string {lit}"),
                        edits: vec![crate::model::Edit {
                            start,
                            end,
                            text: lit.clone(),
                        }],
                        safe: true,
                    }),
                    docs_url: docs_url(DOUBLE_QUOTED),
                };
                if !ignores.ignored(&f) {
                    at_tokens.push(f);
                }
            }
        }
        if let Some((verb, table)) = unbounded_write(&text, &toks) {
            add(
                UNBOUNDED,
                format!("{what} {verb} every row of `{table}`: it has no WHERE clause"),
                "Add a WHERE clause, or, if the query really is for every row, say so with an ignore comment.".into(),
            );
        }
        if selection.on(UNINDEXED)
            && let Some(plan) = replay.query_plan(&text)
        {
            for (table, cols) in unindexed_lookups(replay, &text, &toks, &plan) {
                let list = cols.join(", ");
                let first = &cols[0];
                add(
                    UNINDEXED,
                    format!(
                        "{what} scans all of `{table}` to find rows by {list}: no index starts with {}",
                        if cols.len() == 1 { "it" } else { "any of them" }
                    ),
                    format!(
                        "Add an index in a migration, for example: CREATE INDEX IF NOT EXISTS {table}_{first}_idx ON {table} ({first});"
                    ),
                );
            }
        }
    }
    out.extend(at_tokens);
    out.extend(ignores.unknown);
    out.sort_by_key(|f| (f.start, f.end));
    out
}

/// Words that end a table reference instead of naming its alias.
const NOT_ALIAS: &[&str] = &[
    "WHERE",
    "JOIN",
    "LEFT",
    "RIGHT",
    "FULL",
    "INNER",
    "OUTER",
    "CROSS",
    "NATURAL",
    "ON",
    "USING",
    "GROUP",
    "ORDER",
    "LIMIT",
    "WINDOW",
    "SET",
    "UNION",
    "EXCEPT",
    "INTERSECT",
    "VALUES",
    "RETURNING",
    "INDEXED",
    "NOT",
    "HAVING",
    "FROM",
    "AS",
    "OFFSET",
    "DEFAULT",
    "SELECT",
];

/// `UPDATE` or `DELETE` with no WHERE at the statement's own level (a WHERE
/// inside a subquery does not limit the rows written): the verb and the
/// table.
pub(super) fn unbounded_write(src: &str, toks: &[lex::Token]) -> Option<(&'static str, String)> {
    write_target(src, toks)
        .and_then(|(verb, table, has_where)| (!has_where).then_some((verb, table)))
}

/// What an `UPDATE` or `DELETE` writes: the verb, the table (without its
/// schema), and whether it has a WHERE at its own level (one inside a
/// subquery or a CTE does not limit the rows written).
pub(super) fn write_target(src: &str, toks: &[lex::Token]) -> Option<(&'static str, String, bool)> {
    let mut depth = 0usize;
    let mut verb: Option<(usize, &'static str)> = None;
    let mut has_where = false;
    for (i, t) in toks.iter().enumerate() {
        if t.is_punct(src, "(") {
            depth += 1;
        } else if t.is_punct(src, ")") {
            depth = depth.saturating_sub(1);
        } else if depth == 0 {
            if verb.is_none() {
                if t.is_kw(src, "UPDATE") {
                    verb = Some((i, "updates"));
                } else if t.is_kw(src, "DELETE") {
                    verb = Some((i, "deletes"));
                } else if t.is_kw(src, "SELECT")
                    || t.is_kw(src, "INSERT")
                    || t.is_kw(src, "REPLACE")
                {
                    return None;
                }
            } else if t.is_kw(src, "WHERE") {
                has_where = true;
                break;
            }
        }
    }
    let (at, verb) = verb?;
    // UPDATE [OR …] [schema.]table / DELETE FROM [schema.]table
    let mut i = at + 1;
    while toks.get(i).is_some_and(|t| {
        [
            "OR", "FROM", "ROLLBACK", "ABORT", "REPLACE", "FAIL", "IGNORE",
        ]
        .iter()
        .any(|k| t.is_kw(src, k))
    }) {
        i += 1;
    }
    let (table, _) = super::qualified_name(src, toks, i)?;
    Some((verb, table, has_where))
}

/// Tables the query plan scans in full although the query looks rows up
/// in them by a parameter (`col = ?`, `col IN (?)`) on a column no index
/// starts with: each table and those columns.
fn unindexed_lookups(
    replay: &Replay,
    src: &str,
    toks: &[lex::Token],
    plan: &[String],
) -> Vec<(String, Vec<String>)> {
    let aliases = query_aliases(src, toks);
    let lookups = param_lookups(src, toks);
    unindexed_in_plan(replay, &aliases, &lookups, plan)
}

/// The names a query's plan may show for its tables: each alias, and each
/// table's own name (lower-cased), mapped to the table, from FROM, JOIN and
/// UPDATE at any depth.
pub(super) fn query_aliases(
    src: &str,
    toks: &[lex::Token],
) -> std::collections::HashMap<String, String> {
    let mut aliases: std::collections::HashMap<String, String> = std::collections::HashMap::new();
    for (i, t) in toks.iter().enumerate() {
        if !(t.is_kw(src, "FROM") || t.is_kw(src, "JOIN") || t.is_kw(src, "UPDATE")) {
            continue;
        }
        let mut j = i + 1;
        // UPDATE OR IGNORE t
        if t.is_kw(src, "UPDATE") && toks.get(j).is_some_and(|t| t.is_kw(src, "OR")) {
            j += 2;
        }
        while let Some(name) = toks.get(j).and_then(|t| t.name(src)) {
            if toks.get(j).is_some_and(|t| {
                t.kind == lex::Kind::Word && NOT_ALIAS.iter().any(|k| t.is_kw(src, k))
            }) {
                break;
            }
            let mut k = j + 1;
            let mut table = name;
            if toks.get(k).is_some_and(|t| t.is_punct(src, ".")) {
                let Some(n) = toks.get(k + 1).and_then(|t| t.name(src)) else {
                    break;
                };
                table = n;
                k += 2;
            }
            aliases.insert(table.to_lowercase(), table.clone());
            // A table-valued function: json_each(…) AS j.
            if toks.get(k).is_some_and(|t| t.is_punct(src, "(")) {
                k = super::split_parens(src, toks, k).1 + 1;
            }
            if toks.get(k).is_some_and(|t| t.is_kw(src, "AS")) {
                k += 1;
            }
            if let Some(a) = toks.get(k)
                && matches!(a.kind, lex::Kind::Word | lex::Kind::QuotedIdent)
                && !NOT_ALIAS.iter().any(|w| a.is_kw(src, w))
                && let Some(alias) = a.name(src)
            {
                aliases.insert(alias.to_lowercase(), table.clone());
                k += 1;
            }
            // FROM a, b: another table reference.
            if t.is_kw(src, "FROM") && toks.get(k).is_some_and(|t| t.is_punct(src, ",")) {
                j = k + 1;
                continue;
            }
            break;
        }
    }
    aliases
}

/// The columns a query looks rows up by with a parameter (`col = ?`,
/// `? = t.col`, `col IN (?, …)`), outside SET clauses: (qualifier,
/// column), lower-cased.
pub(super) fn param_lookups(src: &str, toks: &[lex::Token]) -> Vec<(Option<String>, String)> {
    let column_at = |i: usize| -> Option<(Option<String>, String)> {
        let t = toks.get(i)?;
        if !matches!(t.kind, lex::Kind::Word | lex::Kind::QuotedIdent) {
            return None;
        }
        let col = t.name(src)?.to_lowercase();
        let qual = if i >= 2 && toks[i - 1].is_punct(src, ".") {
            toks[i - 2].name(src).map(|q| q.to_lowercase())
        } else {
            None
        };
        Some((qual, col))
    };
    let is_param = |i: usize| toks.get(i).is_some_and(|t| t.kind == lex::Kind::Param);
    // Only a filter looks rows up: a WHERE or a JOIN's ON, at any depth.
    // `SET col = ?` assigns, and a comparison in a result column, a SET
    // value or ORDER BY is worked out per row. Each parenthesis starts in
    // its enclosing clause; a subquery's own keywords then move it on.
    const CLAUSES: &[&str] = &[
        "SELECT",
        "FROM",
        "WHERE",
        "SET",
        "GROUP",
        "HAVING",
        "ORDER",
        "LIMIT",
        "RETURNING",
        "ON",
        "VALUES",
        "JOIN",
        "USING",
        "WINDOW",
    ];
    let mut filtering: Vec<bool> = vec![false; toks.len()];
    let mut clause: Vec<&str> = vec![""];
    for (i, t) in toks.iter().enumerate() {
        if t.is_punct(src, "(") {
            let inherited = clause.last().copied().unwrap_or("");
            clause.push(inherited);
        } else if t.is_punct(src, ")") {
            if clause.len() > 1 {
                clause.pop();
            }
        } else if let Some(k) = CLAUSES.iter().find(|k| t.is_kw(src, k))
            && let Some(top) = clause.last_mut()
        {
            *top = k;
        }
        filtering[i] = clause.last().is_some_and(|c| *c == "WHERE" || *c == "ON");
    }
    let mut lookups: Vec<(Option<String>, String)> = Vec::new();
    for (i, t) in toks.iter().enumerate() {
        if !filtering[i] {
            continue;
        }
        let eq = t.is_punct(src, "=") || t.is_punct(src, "==");
        let is_in = t.is_kw(src, "IN") && !(i > 0 && toks[i - 1].is_kw(src, "NOT"));
        if eq && i > 0 {
            // col = ? or ? = col
            if is_param(i + 1)
                && let Some(c) = column_at(i - 1)
            {
                lookups.push(c);
            }
            if is_param(i - 1) {
                let at = if toks.get(i + 2).is_some_and(|t| t.is_punct(src, ".")) {
                    i + 3
                } else {
                    i + 1
                };
                if let Some(c) = column_at(at) {
                    lookups.push(c);
                }
            }
        } else if is_in
            && i > 0
            && toks.get(i + 1).is_some_and(|t| t.is_punct(src, "("))
            && is_param(i + 2)
            && let Some(c) = column_at(i - 1)
        {
            lookups.push(c);
        }
    }
    lookups
}

fn unindexed_in_plan(
    replay: &Replay,
    aliases: &std::collections::HashMap<String, String>,
    lookups: &[(Option<String>, String)],
    plan: &[String],
) -> Vec<(String, Vec<String>)> {
    let mut out: Vec<(String, Vec<String>)> = Vec::new();
    for detail in plan {
        let mut words = detail.split_whitespace();
        let (Some("SCAN"), Some(shown), None) = (words.next(), words.next(), words.next()) else {
            continue;
        };
        let shown = shown.trim_matches('"').to_lowercase();
        let table = aliases
            .get(&shown)
            .cloned()
            .unwrap_or_else(|| shown.clone());
        let Some(info) = replay.table_info(&table) else {
            continue;
        };
        let tl = table.to_lowercase();
        let mut cols: Vec<String> = lookups
            .iter()
            .filter(|(q, c)| match q {
                Some(q) => *q == shown || *q == tl,
                None => info.columns.contains(c),
            })
            .map(|(_, c)| c.clone())
            .filter(|c| info.columns.contains(c) && !info.leading.contains(c))
            .collect();
        cols.dedup();
        if !cols.is_empty() && !out.iter().any(|(t, _)| t.eq_ignore_ascii_case(&table)) {
            out.push((table, cols));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rules_of(r: &Replay, src: &str) -> Vec<(String, String)> {
        let sel = Selection::new(&[UNINDEXED.into(), UNBOUNDED.into()], &[]);
        check(r, &QueryInput { source: src }, &sel)
            .into_iter()
            .map(|f| (f.rule, f.message))
            .collect()
    }

    fn schema() -> Replay {
        let r = Replay::new().unwrap();
        for sql in [
            "CREATE TABLE projects (id INTEGER PRIMARY KEY, name TEXT)",
            "CREATE TABLE tasks (id INTEGER PRIMARY KEY, project_id INTEGER, agent_id INTEGER, key TEXT, closed_at TEXT)",
            "CREATE INDEX tasks_key ON tasks (key)",
            "CREATE INDEX tasks_open_agent ON tasks (agent_id) WHERE closed_at IS NULL",
            "CREATE TABLE usage (id INTEGER PRIMARY KEY, task_id INTEGER, cost REAL)",
            "CREATE VIRTUAL TABLE search USING fts5(body)",
        ] {
            r.exec(sql).unwrap();
        }
        r
    }

    #[test]
    fn unindexed_lookups() {
        let r = schema();
        let found = |src: &str| -> Vec<String> {
            rules_of(&r, src)
                .into_iter()
                .filter(|(rule, _)| rule == UNINDEXED)
                .map(|(_, m)| m)
                .collect()
        };
        // By a parameter on an unindexed column: reported, with the table.
        let m = found(
            "-- name: SumTaskCost :one\nSELECT sum(cost) FROM usage WHERE task_id = sqlc.arg(task_id);",
        );
        assert_eq!(
            m,
            [
                "query SumTaskCost scans all of `usage` to find rows by task_id: no index starts with it"
            ]
        );
        // Aliases, ? = col, and IN (sqlc.slice).
        assert_eq!(
            found("SELECT t.id FROM tasks AS t WHERE ? = t.project_id;").len(),
            1
        );
        assert_eq!(
            found("SELECT id FROM tasks t WHERE project_id IN (sqlc.slice(ids));").len(),
            1
        );
        // A partial index does not serve a lookup without its condition.
        assert_eq!(found("SELECT id FROM tasks WHERE agent_id = ?;").len(), 1);
        // Indexed columns, the primary key, literals, IS NULL, ranges: fine.
        for q in [
            "SELECT id FROM tasks WHERE key = ?;",
            "SELECT id FROM tasks WHERE id = ?;",
            "SELECT id FROM tasks WHERE project_id = 3;",
            "SELECT id FROM tasks WHERE closed_at IS NULL;",
            "SELECT id FROM tasks WHERE project_id > ?;",
            "SELECT id FROM tasks;",
            "SELECT rowid FROM search WHERE search MATCH ?;",
            "WITH x AS (SELECT 1 AS project_id) SELECT * FROM x WHERE project_id = ?;",
        ] {
            assert!(found(q).is_empty(), "{q}: {:?}", found(q));
        }
        // SET assigns; only the WHERE looks up.
        assert!(found("UPDATE tasks SET project_id = ? WHERE id = ?;").is_empty());
        assert_eq!(
            found("UPDATE tasks SET key = ? WHERE project_id = ?;").len(),
            1
        );
        // A join on keys, with the lookup on the inner table's rowid: fine.
        assert!(
            found(
                "SELECT p.name FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.key = ?;"
            )
            .is_empty()
        );
    }

    #[test]
    fn unbounded_writes() {
        let r = schema();
        let found = |src: &str| -> Vec<String> {
            rules_of(&r, src)
                .into_iter()
                .filter(|(rule, _)| rule == UNBOUNDED)
                .map(|(_, m)| m)
                .collect()
        };
        assert_eq!(
            found("-- name: ClearUsage :exec\nDELETE FROM usage;"),
            ["query ClearUsage deletes every row of `usage`: it has no WHERE clause"]
        );
        assert_eq!(
            found("UPDATE OR IGNORE tasks SET closed_at = NULL;").len(),
            1
        );
        assert_eq!(
            found(
                "WITH x AS (SELECT 1) UPDATE tasks SET key = (SELECT 1 FROM projects WHERE id = 1);"
            )
            .len(),
            1
        );
        for q in [
            "DELETE FROM usage WHERE task_id = ?;",
            "UPDATE tasks SET key = ? WHERE id = ?;",
            "SELECT * FROM tasks;",
            "INSERT INTO usage (task_id) SELECT id FROM tasks;",
            "INSERT INTO tasks (id, key) VALUES (?, ?) ON CONFLICT (id) DO UPDATE SET key = excluded.key;",
        ] {
            assert!(found(q).is_empty(), "{q}");
        }
        // Opt-in: off by default.
        assert!(
            check(
                &r,
                &QueryInput {
                    source: "DELETE FROM usage;"
                },
                &Selection::default()
            )
            .is_empty()
        );
    }

    #[test]
    fn macros() {
        assert_eq!(
            rewrite_macros(
                "SELECT sqlc.embed(users), n FROM users WHERE id = sqlc.arg(id) AND x IN (sqlc.slice('ids')) AND y = sqlc.narg( y )"
            ),
            "SELECT users.*, n FROM users WHERE id = ? AND x IN (?) AND y = ?"
        );
        assert_eq!(
            rewrite_macros("SELECT 'sqlc.other' FROM t"),
            "SELECT 'sqlc.other' FROM t"
        );
        assert_eq!(rewrite_macros("SELECT :a, @b, ?1"), "SELECT :a, @b, ?1");
    }

    #[test]
    fn prepares_against_the_schema() {
        let r = Replay::new().unwrap();
        r.exec("CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT)")
            .unwrap();
        let src = "-- name: GetUser :one\nSELECT id, email FROM users WHERE id = sqlc.arg(id);\n\n-- Renamed in a migration.\n-- name: GetName :one\nSELECT name\nFROM users WHERE id = @id;\n\n-- name: AddUser :exec\nINSERT INTO users (email) VALUES (sqlc.arg(email));\n\n-- peng-lint-ignore sqlite-query-fails\n-- name: Legacy :many\nSELECT old FROM gone;\n";
        let f = check(&r, &QueryInput { source: src }, &Selection::default());
        assert_eq!(f.len(), 1, "{f:?}");
        assert_eq!(f[0].rule, RULE);
        assert!(
            f[0].message.starts_with("query GetName does not prepare"),
            "{}",
            f[0].message
        );
        assert!(
            f[0].message.contains("no such column: name"),
            "{}",
            f[0].message
        );
        assert_eq!(f[0].start_pos.line, 5); // its -- name: line
        // Prepared, not executed: the INSERT added no row.
        assert_eq!(r.count("SELECT count(*) FROM users"), 0);
        let off = Selection::new(&[], &[RULE.into()]);
        assert!(check(&r, &QueryInput { source: src }, &off).is_empty());
    }
}
