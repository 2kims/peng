//! SQLite's own grammar as an oracle for the token-level statement shapes
//! the SQLite rules depend on: what an ALTER TABLE does and to which table,
//! which table a CREATE or DROP names, and whether an UPDATE or DELETE has
//! a WHERE of its own, which table an INSERT writes to; and, for queries,
//! the table aliases and parameter lookups sqlite-query-unindexed-lookup
//! reads. Any statement where the tokens and the grammar disagree is a bug
//! in the tokens.
//!
//! The corpus is tests/fixtures/sqlite/shapes.sql, plus every *.sql file
//! under the directories in PENG_LINT_ORACLE_SQL (separated by the
//! platform's path separator), for checking real projects locally.

use sqlite3_parser::ast::{
    AlterTableBody, As, Cmd, Expr, FromClause, InsertBody, JoinConstraint, Limit, Name, OneSelect,
    Operator, QualifiedName, ResultColumn, Select, SelectTable, Set, Stmt, Upsert, UpsertDo, With,
};
use sqlite3_parser::lexer::sql::Parser;
use sqlite3_parser::{Bump, FallibleIterator as _};

use super::lex;
use super::queries::{param_lookups, query_aliases, rewrite_macros, write_target};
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

/// What sqlite-query-unindexed-lookup reads from a query, as the grammar
/// sees it: the names the plan may show for its tables, and the columns
/// looked up by a parameter.
#[derive(Default)]
struct Lookups {
    aliases: std::collections::HashMap<String, String>,
    lookups: Vec<(Option<String>, String)>,
    /// Inside a WHERE or a JOIN's ON: comparisons there look rows up.
    filter: bool,
}

impl Lookups {
    /// Walks `e` as a filter (`true`) or as a value worked out per row.
    fn clause(&mut self, filter: bool, e: &Expr<'_>) {
        let outer = std::mem::replace(&mut self.filter, filter);
        self.expr(e);
        self.filter = outer;
    }

    fn values<'e, 'b: 'e>(&mut self, es: impl Iterator<Item = &'e Expr<'b>>) {
        for e in es {
            self.clause(false, e);
        }
    }

    fn filters<'e, 'b: 'e>(&mut self, es: impl Iterator<Item = &'e Expr<'b>>) {
        for e in es {
            self.clause(true, e);
        }
    }
    fn table(&mut self, qn: &QualifiedName<'_>, alias: Option<&As<'_>>) {
        let table = name(&qn.name);
        self.aliases.insert(table.clone(), table.clone());
        let alias = alias
            .map(|a| match a {
                As::As(n) | As::Elided(n) => n,
            })
            .or(qn.alias.as_ref());
        if let Some(a) = alias {
            self.aliases.insert(name(a), table);
        }
    }

    fn from(&mut self, f: &FromClause<'_>) {
        if let Some(t) = f.select {
            self.select_table(t);
        }
        for j in f.joins.iter().flatten() {
            self.select_table(&j.table);
            match &j.constraint {
                Some(JoinConstraint::On(e)) => self.clause(true, e),
                Some(JoinConstraint::Using(_)) | None => {}
            }
        }
    }

    fn select_table(&mut self, t: &SelectTable<'_>) {
        match t {
            SelectTable::Table(qn, a, _) => self.table(qn, a.as_ref()),
            SelectTable::TableCall(qn, args, a) => {
                self.table(qn, a.as_ref());
                self.values(args.iter().flat_map(|a| a.iter()));
            }
            // A subquery's alias names no table the plan could scan.
            SelectTable::Select(s, _) => self.select(s),
            SelectTable::Sub(f, _) => self.from(f),
        }
    }

    fn with(&mut self, w: Option<&With<'_>>) {
        for cte in w.iter().flat_map(|w| w.ctes.iter()) {
            self.select(cte.select);
        }
    }

    fn select(&mut self, s: &Select<'_>) {
        self.with(s.with.as_ref());
        self.one_select(&s.body.select);
        for c in s.body.compounds.iter().flat_map(|c| c.iter()) {
            self.one_select(&c.select);
        }
        self.values(s.order_by.iter().flat_map(|o| o.iter()).map(|o| &o.expr));
        if let Some(l) = s.limit {
            self.limit(l);
        }
    }

    fn limit(&mut self, l: &Limit<'_>) {
        self.clause(false, &l.expr);
        self.values(l.offset.iter());
    }

    fn one_select(&mut self, s: &OneSelect<'_>) {
        match s {
            OneSelect::Select {
                columns,
                from,
                where_clause,
                group_by,
                having,
                ..
            } => {
                self.columns(columns);
                if let Some(f) = from {
                    self.from(f);
                }
                self.filters(where_clause.iter().copied());
                self.values(group_by.iter().flat_map(|g| g.iter()));
                self.values(having.iter().copied());
            }
            OneSelect::Values(rows) => {
                for row in rows.iter() {
                    self.values(row.iter());
                }
            }
        }
    }

    fn columns(&mut self, cols: &[ResultColumn<'_>]) {
        for c in cols {
            if let ResultColumn::Expr(e, _) = c {
                self.clause(false, e);
            }
        }
    }

    fn exprs<'e, 'b: 'e>(&mut self, es: impl Iterator<Item = &'e Expr<'b>>) {
        for e in es {
            self.expr(e);
        }
    }

    fn column(e: &Expr<'_>) -> Option<(Option<String>, String)> {
        match e {
            Expr::Id(id) => Some((None, unquote(id.0))),
            Expr::Name(n) => Some((None, name(n))),
            Expr::Qualified(t, c) | Expr::DoublyQualified(_, t, c) => {
                Some((Some(name(t)), name(c)))
            }
            _ => None,
        }
    }

    fn param(e: &Expr<'_>) -> bool {
        match e {
            Expr::Variable(_) => true,
            Expr::Collate(e, _) => Self::param(e),
            _ => false,
        }
    }

    fn expr(&mut self, e: &Expr<'_>) {
        match e {
            Expr::Binary(l, op, r) => {
                if self.filter && *op == Operator::Equals {
                    if Self::param(r)
                        && let Some(c) = Self::column(l)
                    {
                        self.lookups.push(c);
                    }
                    if Self::param(l)
                        && let Some(c) = Self::column(r)
                    {
                        self.lookups.push(c);
                    }
                }
                self.expr(l);
                self.expr(r);
            }
            Expr::InList { lhs, not, rhs } => {
                if self.filter
                    && !not
                    && rhs.and_then(|r| r.first()).is_some_and(Self::param)
                    && let Some(c) = Self::column(lhs)
                {
                    self.lookups.push(c);
                }
                self.expr(lhs);
                self.exprs(rhs.iter().flat_map(|r| r.iter()));
            }
            Expr::Between {
                lhs, start, end, ..
            } => {
                self.expr(lhs);
                self.expr(start);
                self.expr(end);
            }
            Expr::Case {
                base,
                when_then_pairs,
                else_expr,
            } => {
                self.exprs(base.iter().copied());
                for (w, t) in when_then_pairs.iter() {
                    self.expr(w);
                    self.expr(t);
                }
                self.exprs(else_expr.iter().copied());
            }
            Expr::Cast { expr, .. } | Expr::Collate(expr, _) | Expr::Unary(_, expr) => {
                self.expr(expr)
            }
            Expr::IsNull(e) | Expr::NotNull(e) => self.expr(e),
            Expr::Exists(s) | Expr::Subquery(s) => self.select(s),
            Expr::FunctionCall { args, .. } => self.exprs(args.iter().flat_map(|a| a.iter())),
            Expr::InSelect { lhs, rhs, .. } => {
                self.expr(lhs);
                self.select(rhs);
            }
            Expr::InTable { lhs, args, .. } => {
                self.expr(lhs);
                self.exprs(args.iter().flat_map(|a| a.iter()));
            }
            Expr::Like {
                lhs, rhs, escape, ..
            } => {
                self.expr(lhs);
                self.expr(rhs);
                self.exprs(escape.iter().copied());
            }
            Expr::Parenthesized(es) => self.exprs(es.iter()),
            Expr::Raise(_, e) => self.exprs(e.iter().copied()),
            _ => {}
        }
    }

    fn sets(&mut self, sets: &[Set<'_>]) {
        // `SET col = ?` assigns; only what the value reads is a lookup.
        self.values(sets.iter().map(|s| &s.expr));
    }

    fn upsert(&mut self, mut u: Option<&Upsert<'_>>) {
        while let Some(x) = u {
            if let Some(i) = &x.index {
                self.values(i.targets.iter().map(|t| &t.expr));
                self.filters(i.where_clause.iter());
            }
            if let UpsertDo::Set { sets, where_clause } = &x.do_clause {
                self.sets(sets);
                self.filters(where_clause.iter());
            }
            u = x.next;
        }
    }

    /// `None` for statements that are not queries.
    fn of(sql: &str) -> Option<Lookups> {
        let bump = Bump::new();
        let mut p = Parser::new(&bump, sql.as_bytes());
        let Ok(Some(Cmd::Stmt(stmt))) = p.next() else {
            return None;
        };
        let mut l = Lookups::default();
        match stmt {
            Stmt::Select(s) => l.select(s),
            Stmt::Insert {
                with,
                body,
                returning,
                ..
            } => {
                l.with(with.as_ref());
                if let InsertBody::Select(s, u) = body {
                    l.select(s);
                    l.upsert(u);
                }
                l.columns(returning.unwrap_or_default());
            }
            Stmt::Update {
                with,
                tbl_name,
                sets,
                from,
                where_clause,
                returning,
                order_by,
                limit,
                ..
            } => {
                l.with(with.as_ref());
                l.table(&tbl_name, None);
                l.sets(sets);
                if let Some(f) = &from {
                    l.from(f);
                }
                l.filters(where_clause.iter());
                l.columns(returning.unwrap_or_default());
                l.values(order_by.iter().flat_map(|o| o.iter()).map(|o| &o.expr));
                if let Some(x) = limit {
                    l.limit(x);
                }
            }
            Stmt::Delete {
                with,
                tbl_name,
                where_clause,
                returning,
                order_by,
                limit,
                ..
            } => {
                l.with(with.as_ref());
                l.table(&tbl_name, None);
                l.filters(where_clause.iter());
                l.columns(returning.unwrap_or_default());
                l.values(order_by.iter().flat_map(|o| o.iter()).map(|o| &o.expr));
                if let Some(x) = limit {
                    l.limit(x);
                }
            }
            _ => return None,
        }
        Some(l)
    }
}

#[test]
fn query_lookups_agree_with_sqlite_grammar() {
    let mut checked = 0;
    let mut disagreements = Vec::new();
    let db = rusqlite::Connection::open_in_memory().unwrap();
    let syntax_error = |sql: &str| {
        db.prepare(sql).err().is_some_and(|e| {
            let e = e.to_string();
            ["syntax error", "incomplete input", "unrecognized token"]
                .iter()
                .any(|m| e.contains(m))
        })
    };
    let norm = |mut v: Vec<(Option<String>, String)>| {
        v.sort();
        v.dedup();
        v
    };
    for (path, text) in corpus() {
        let text = text.strip_prefix('\u{feff}').unwrap_or(&text).to_owned();
        for s in lex::lex(&text).statements {
            let sql = rewrite_macros(&text[s.start..s.end]);
            if syntax_error(&sql) {
                continue;
            }
            let Some(grammar) = Lookups::of(&sql) else {
                continue;
            };
            let toks = lex::tokens(&sql);
            let mut aliases = query_aliases(&sql, &toks);
            let mut expected = grammar.aliases;
            // A name used for two tables at different depths: the plan
            // says which, and neither side can.
            expected.retain(|k, v| aliases.get(k).is_none_or(|t| t.to_lowercase() == *v));
            aliases.retain(|k, _| expected.contains_key(k));
            let aliases: std::collections::BTreeMap<String, String> = aliases
                .into_iter()
                .map(|(k, v)| (k, v.to_lowercase()))
                .collect();
            let expected: std::collections::BTreeMap<String, String> =
                expected.into_iter().collect();
            let lookups = norm(param_lookups(&sql, &toks));
            let expected_lookups = norm(grammar.lookups);
            checked += 1;
            if aliases != expected || lookups != expected_lookups {
                let short: String = sql
                    .split_whitespace()
                    .collect::<Vec<_>>()
                    .join(" ")
                    .chars()
                    .take(160)
                    .collect();
                disagreements.push(format!(
                    "{path}: {short}\n    grammar: {expected:?} {expected_lookups:?}\n    tokens:  {aliases:?} {lookups:?}"
                ));
            }
        }
    }
    assert!(checked >= 10, "only {checked} queries");
    assert!(
        disagreements.is_empty(),
        "{} of {checked} queries:\n{}",
        disagreements.len(),
        disagreements.join("\n")
    );
    eprintln!("query lookups agree with SQLite's grammar on {checked} queries");
}
