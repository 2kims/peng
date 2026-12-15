//! SQLite's own grammar as an oracle for the token-level statement shapes
//! the SQLite rules depend on: what an ALTER TABLE does and to which table,
//! which table a CREATE or DROP names, and whether an UPDATE or DELETE has
//! a WHERE of its own. Any statement where the tokens and the grammar
//! disagree is a bug in the tokens.
//!
//! The corpus is tests/fixtures/sqlite/shapes.sql, plus every *.sql file
//! under the directories in PENG_LINT_ORACLE_SQL (separated by the
//! platform's path separator), for checking real projects locally.

use sqlite3_parser::ast::{AlterTableBody, Cmd, Name, Stmt};
use sqlite3_parser::lexer::sql::Parser;
use sqlite3_parser::{Bump, FallibleIterator as _};

use super::lex;
use super::queries::{rewrite_macros, write_target};
use super::{AlterOp, alter_columns, alter_table, created_index, created_table, statement_table};

/// What a statement does, as far as the rules care.
#[derive(Debug, Clone, PartialEq, Eq)]
enum Shape {
    RenameTable {
        table: String,
        to: String,
    },
    RenameColumn {
        table: String,
        from: String,
        to: String,
    },
    DropColumn {
        table: String,
        column: String,
    },
    AddColumn {
        table: String,
        column: String,
    },
    OtherAlter {
        table: String,
    },
    CreateTable {
        table: String,
    },
    CreateIndex {
        table: String,
        unique: bool,
    },
    DropTable {
        table: String,
    },
    Write {
        table: String,
        has_where: bool,
    },
    Insert {
        table: String,
    },
    Other,
}

/// A name as written, unquoted the way SQLite does.
fn unquote(s: &str) -> String {
    let b = s.as_bytes();
    match (b.first(), b.last()) {
        (Some(b'"'), Some(b'"')) => s[1..s.len() - 1].replace("\"\"", "\""),
        (Some(b'`'), Some(b'`')) => s[1..s.len() - 1].replace("``", "`"),
        (Some(b'\''), Some(b'\'')) => s[1..s.len() - 1].replace("''", "'"),
        (Some(b'['), Some(b']')) => s[1..s.len() - 1].to_owned(),
        _ => s.to_owned(),
    }
    .to_lowercase()
}

fn name(n: &Name<'_>) -> String {
    unquote(n.0)
}

fn by_grammar(sql: &str) -> Shape {
    let bump = Bump::new();
    let mut p = Parser::new(&bump, sql.as_bytes());
    let cmd = match p.next() {
        Ok(Some(c)) => c,
        other => panic!("SQLite's grammar rejects {sql:?}: {other:?}"),
    };
    let Cmd::Stmt(stmt) = cmd else {
        return Shape::Other;
    };
    match stmt {
        Stmt::AlterTable(q, body) => {
            let table = name(&q.name);
            match body {
                AlterTableBody::RenameTo(to) => Shape::RenameTable {
                    table,
                    to: name(&to),
                },
                AlterTableBody::RenameColumn { old, new } => Shape::RenameColumn {
                    table,
                    from: name(&old),
                    to: name(&new),
                },
                AlterTableBody::DropColumn(c) => Shape::DropColumn {
                    table,
                    column: name(&c),
                },
                AlterTableBody::AddColumn(def) => Shape::AddColumn {
                    table,
                    column: name(&def.col_name),
                },
                _ => Shape::OtherAlter { table },
            }
        }
        Stmt::CreateTable { tbl_name, .. } => Shape::CreateTable {
            table: name(&tbl_name.name),
        },
        Stmt::CreateIndex {
            tbl_name, unique, ..
        } => Shape::CreateIndex {
            table: name(&tbl_name),
            unique,
        },
        Stmt::DropTable { tbl_name, .. } => Shape::DropTable {
            table: name(&tbl_name.name),
        },
        Stmt::Update {
            tbl_name,
            where_clause,
            ..
        } => Shape::Write {
            table: name(&tbl_name.name),
            has_where: where_clause.is_some(),
        },
        Stmt::Delete {
            tbl_name,
            where_clause,
            ..
        } => Shape::Write {
            table: name(&tbl_name.name),
            has_where: where_clause.is_some(),
        },
        Stmt::Insert { tbl_name, .. } => Shape::Insert {
            table: name(&tbl_name.name),
        },
        _ => Shape::Other,
    }
}

fn by_tokens(src: &str, s: &lex::Statement) -> Shape {
    let lower = |t: String| t.to_lowercase();
    if let Some(alter) = alter_table(src, s) {
        let table = lower(alter.table.clone());
        let (col, to_col) = alter_columns(src, s, &alter);
        let col = col.map(lower).unwrap_or_default();
        let to_col = to_col.map(lower).unwrap_or_default();
        return match alter.op {
            AlterOp::RenameTable { to } => Shape::RenameTable {
                table,
                to: lower(to),
            },
            AlterOp::RenameColumn => Shape::RenameColumn {
                table,
                from: col,
                to: to_col,
            },
            AlterOp::DropColumn => Shape::DropColumn { table, column: col },
            AlterOp::AddColumn { def_at } => Shape::AddColumn {
                table,
                column: s
                    .toks
                    .get(def_at)
                    .and_then(|t| t.name(src))
                    .map(lower)
                    .unwrap_or_default(),
            },
            AlterOp::Other => Shape::OtherAlter { table },
        };
    }
    if s.kw(src, 0, "CREATE")
        && let Some(t) = created_table(src, s)
    {
        return Shape::CreateTable { table: lower(t) };
    }
    if let Some((t, unique)) = created_index(src, s) {
        return Shape::CreateIndex {
            table: lower(t),
            unique,
        };
    }
    if s.kw(src, 0, "DROP")
        && let Some(t) = statement_table(src, s)
    {
        return Shape::DropTable { table: lower(t) };
    }
    let text = &src[s.start..s.end];
    let toks = lex::tokens(text);
    let writes = s.kw(src, 0, "UPDATE") || s.kw(src, 0, "DELETE") || s.kw(src, 0, "WITH");
    if writes && let Some((_, table, has_where)) = write_target(text, &toks) {
        return Shape::Write {
            table: lower(table),
            has_where,
        };
    }
    if let Some(table) = super::insert_target(text, &toks) {
        return Shape::Insert {
            table: lower(table),
        };
    }
    Shape::Other
}

fn corpus() -> Vec<(String, String)> {
    let mut files: Vec<std::path::PathBuf> = vec![
        std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/sqlite/shapes.sql"),
    ];
    if let Some(dirs) = std::env::var_os("PENG_LINT_ORACLE_SQL") {
        for dir in std::env::split_paths(&dirs) {
            let mut found = Vec::new();
            crate::files::discover(&[dir.to_string_lossy().into_owned()], &[], false)
                .unwrap_or_else(|e| panic!("PENG_LINT_ORACLE_SQL: {e}"))
                .into_iter()
                .for_each(|p| found.push(p));
            files.extend(found);
        }
    }
    files
        .into_iter()
        .map(|p| {
            let text = std::fs::read_to_string(&p).unwrap();
            (p.display().to_string(), text)
        })
        .collect()
}

#[test]
fn token_shapes_agree_with_sqlite_grammar() {
    let mut checked = 0;
    let mut rejected = 0;
    let mut disagreements = Vec::new();
    // Real projects carry SQL that SQLite itself rejects (sqlc's test data
    // has some on purpose); the grammar has nothing to say about those.
    let db = rusqlite::Connection::open_in_memory().unwrap();
    let syntax_error = |sql: &str| {
        db.prepare(sql).err().is_some_and(|e| {
            let e = e.to_string();
            ["syntax error", "incomplete input", "unrecognized token"]
                .iter()
                .any(|m| e.contains(m))
        })
    };
    for (path, text) in corpus() {
        let text = text.strip_prefix('\u{feff}').unwrap_or(&text).to_owned();
        let query = path.contains("/queries/");
        for s in lex::lex(&text).statements {
            let stmt = &text[s.start..s.end];
            let sql = if query {
                rewrite_macros(stmt)
            } else {
                stmt.to_owned()
            };
            // Shapes are taken from the statement as written; for queries,
            // re-lex the rewritten text so both sides see the same SQL.
            let relexed = lex::lex(&sql);
            let Some(rs) = relexed.statements.first() else {
                continue;
            };
            if syntax_error(&sql) {
                rejected += 1;
                continue;
            }
            let grammar = by_grammar(&sql);
            let tokens = by_tokens(&sql, rs);
            checked += 1;
            if grammar != tokens {
                let short: String = sql
                    .split_whitespace()
                    .collect::<Vec<_>>()
                    .join(" ")
                    .chars()
                    .take(140)
                    .collect();
                disagreements.push(format!(
                    "{path}: {short}\n    grammar: {grammar:?}\n    tokens:  {tokens:?}"
                ));
            }
        }
    }
    assert!(checked >= 40, "only {checked} statements");
    assert!(
        disagreements.is_empty(),
        "{} of {checked} statements:\n{}",
        disagreements.len(),
        disagreements.join("\n")
    );
    eprintln!(
        "token shapes agree with SQLite's grammar on {checked} statements \
         ({rejected} that SQLite itself rejects skipped)"
    );
}
