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
pub fn check(replay: &Replay, q: &QueryInput<'_>, selection: &Selection) -> Vec<Finding> {
    if !selection.on(RULE) {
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
    let mut prev_end = 0;
    for s in &lexed.statements {
        let name = query_name(src, &lexed.comments, prev_end, s.start);
        prev_end = s.end;
        let text = rewrite_macros(&src[s.start..s.end]);
        let Err(Failure::Sql { message, .. }) = replay.prepare(&text) else {
            continue;
        };
        let what = name.map_or_else(|| "this query".to_owned(), |(n, _)| format!("query {n}"));
        // The query as a whole is wrong: report it at its `-- name:` line
        // (where an ignore comment above it applies), else at the first
        // line of the statement.
        let (start, end) = match name {
            Some((_, c)) => (c.start, c.end),
            None => (
                s.start,
                src[s.start..s.end]
                    .find('\n')
                    .map_or(s.end, |i| s.start + i),
            ),
        };
        let f = Finding {
            rule: RULE.to_owned(),
            level: Level::Warning,
            message: format!("{what} does not prepare against the schema: {message}"),
            help: Some(
                "The schema is the migrations as replayed in order. Fix the query, or the migration that changed what it uses."
                    .into(),
            ),
            start,
            end,
            start_pos: index.pos(src, start),
            end_pos: index.pos(src, end),
            fix: None,
            docs_url: docs_url(RULE),
        };
        if !ignores.ignored(&f) {
            out.push(f);
        }
    }
    out.extend(ignores.unknown);
    out.sort_by_key(|f| (f.start, f.end));
    out
}

#[cfg(test)]
mod tests {
    use super::*;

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
