//! The Postgres engine: squawk's linter, unchanged, plus peng mode.
//!
//! Outside peng mode, peng-lint's Postgres findings are squawk's: the same
//! rules, triggers, messages and ignore comments. This module adapts
//! squawk's types to ours, accepts `peng-lint-*` spellings of squawk's
//! comment keywords, and lets ignore comments name peng-lint's own rules.
//!
//! In peng mode (every migration runs in a transaction) it also reports
//! CONCURRENTLY wherever squawk does not, and changes the index rules'
//! advice, which would otherwise recommend CONCURRENTLY.

use squawk_linter::{Linter, Version};
use squawk_syntax::{SourceFile, SyntaxKind};

use crate::ignore::{Comment, Ignores};
use crate::lines::LineIndex;
use crate::model::{Edit, Finding, Fix, Level};
use crate::rules::{Selection, docs_url};

/// The pinned squawk-linter version, read from Cargo.toml's exact pin
/// (`squawk-linter = "=X.Y.Z"`), so a Renovate bump edits one file.
pub fn squawk_linter_version() -> &'static str {
    static V: std::sync::OnceLock<String> = std::sync::OnceLock::new();
    V.get_or_init(|| {
        include_str!("../Cargo.toml")
            .lines()
            .find_map(|l| l.strip_prefix("squawk-linter = \"="))
            .and_then(|v| v.split('"').next())
            .unwrap_or("unknown")
            .to_owned()
    })
}

#[derive(Debug, Clone, Default)]
pub struct Settings {
    pub selection: Selection,
    pub pg_version: Option<Version>,
    pub assume_in_transaction: bool,
    /// A peng project's migration.
    pub peng: bool,
}

const PENG_INDEX_HELP: &str = "peng runs every migration in a transaction, where CONCURRENTLY cannot run. \
Set a short lock timeout first (SET LOCAL lock_timeout = '2s') so the build fails fast instead of queueing writes; \
for a large table, build the index outside peng with CREATE INDEX CONCURRENTLY IF NOT EXISTS, and write this \
statement with IF NOT EXISTS so the migration is a no-op where the index exists.";
const PENG_DROP_INDEX_HELP: &str = "peng runs every migration in a transaction, where CONCURRENTLY cannot run. \
Set a short lock timeout first (SET LOCAL lock_timeout = '2s'); for a busy table, drop the index outside peng with \
DROP INDEX CONCURRENTLY IF EXISTS, and write this statement with IF EXISTS.";

/// Lints `sql` (already without a leading BOM). `own` are peng-lint's own
/// findings for the file (peng mode's file rules); they are filtered by
/// the file's ignore comments and merged in.
pub fn lint(sql: &str, settings: &Settings, own: Vec<Finding>) -> Vec<Finding> {
    let text = rewrite_aliases(sql);
    let text = text.as_deref().unwrap_or(sql);
    let index = LineIndex::new(sql);
    let finding =
        |rule: String, level, message: String, help, start: usize, end: usize, fix| Finding {
            docs_url: docs_url(&rule),
            rule,
            level,
            message,
            help,
            start,
            end,
            start_pos: index.pos(sql, start),
            end_pos: index.pos(sql, end),
            fix,
        };

    let parse = SourceFile::parse(text);
    let errors = parse.errors();
    if !errors.is_empty() {
        // As squawk: a file that does not parse gets only its syntax
        // errors from the rules; peng mode's file findings (a missing
        // .down.sql, a bad name) do not depend on parsing and are kept.
        let out: Vec<Finding> = errors
            .into_iter()
            .map(|e| {
                let r = e.range();
                finding(
                    "syntax-error".to_owned(),
                    Level::Error,
                    e.message().to_owned(),
                    None,
                    r.start().into(),
                    r.end().into(),
                    None,
                )
            })
            .collect();
        return merge_own(sql, &index, &parse, out, own);
    }

    let sel = &settings.selection;
    let mut linter = Linter::with_rules(&sel.squawk_included(), &sel.squawk_excluded());
    if let Some(v) = settings.pg_version {
        linter.settings.pg_version = v;
    }
    linter.settings.assume_in_transaction = settings.assume_in_transaction;
    let mut out: Vec<Finding> = linter
        .lint(&parse, text)
        .into_iter()
        .filter(|v| {
            // An ignore comment may name peng-lint's own rules, which
            // squawk does not know.
            let named = &text[usize::from(v.text_range.start())..usize::from(v.text_range.end())];
            !(v.code.to_string() == "unused-ignore" && crate::rules::own(named).is_some())
        })
        .map(|v| {
            // squawk's fixes are suggestions; peng-lint does not apply them.
            let fix = v.fix.map(|f| Fix {
                safe: false,
                title: f.title.into_owned(),
                edits: f
                    .edits
                    .into_iter()
                    .map(|e| Edit {
                        start: e.text_range.start().into(),
                        end: e.text_range.end().into(),
                        text: e.text.map(|t| t.into_owned()).unwrap_or_default(),
                    })
                    .collect(),
            });
            finding(
                v.code.to_string(),
                Level::Warning,
                v.message.into_owned(),
                v.help.map(|h| h.into_owned()),
                v.text_range.start().into(),
                v.text_range.end().into(),
                fix,
            )
        })
        .collect();

    let mut mine = own;
    if settings.peng {
        for f in &mut out {
            let help = match f.rule.as_str() {
                "require-concurrent-index-creation" => PENG_INDEX_HELP,
                "require-concurrent-index-deletion" => PENG_DROP_INDEX_HELP,
                _ => continue,
            };
            f.help = Some(help.to_owned());
            f.fix = None; // squawk's fix adds CONCURRENTLY
        }
        if sel.on("peng-concurrently-in-transaction") {
            let reported: Vec<usize> = out
                .iter()
                .filter(|f| f.rule == "ban-concurrent-index-creation-in-transaction")
                .map(|f| f.start)
                .collect();
            for tok in parse
                .syntax_node()
                .descendants_with_tokens()
                .filter_map(|e| e.into_token())
            {
                if tok.kind() != SyntaxKind::CONCURRENTLY_KW {
                    continue;
                }
                let (a, b) = (
                    usize::from(tok.text_range().start()),
                    usize::from(tok.text_range().end()),
                );
                if reported.contains(&a) {
                    continue;
                }
                mine.push(finding(
                    "peng-concurrently-in-transaction".to_owned(),
                    Level::Warning,
                    "CONCURRENTLY cannot run inside a transaction, and peng runs every migration in one: peng up will fail".into(),
                    Some(PENG_INDEX_HELP.to_owned()),
                    a,
                    b,
                    None,
                ));
            }
        }
    }

    merge_own(sql, &index, &parse, out, mine)
}

/// Adds peng-lint's own findings to squawk's, minus those the file's
/// ignore comments cover.
fn merge_own(
    sql: &str,
    index: &LineIndex,
    parse: &squawk_syntax::Parse<SourceFile>,
    mut out: Vec<Finding>,
    mine: Vec<Finding>,
) -> Vec<Finding> {
    if mine.is_empty() {
        return out;
    }
    let comments: Vec<Comment<'_>> = parse
        .syntax_node()
        .descendants_with_tokens()
        .filter_map(|e| e.into_token())
        .filter(|t| t.kind() == SyntaxKind::COMMENT)
        .filter_map(|t| {
            let start = usize::from(t.text_range().start());
            let end = usize::from(t.text_range().end());
            Comment::from_token(&sql[start..end], start)
        })
        .collect();
    let ignores = Ignores::new(sql, index, &comments);
    out.extend(mine.into_iter().filter(|f| !ignores.ignored(f)));
    out.sort_by_key(|f| (f.start, f.end));
    out
}

/// `peng-lint-*` comment keywords and the squawk keyword each stands for.
/// Each alias is exactly three bytes longer than its squawk keyword, so
/// replacing it with three spaces plus the keyword keeps every byte offset
/// in the file the same. The spaces go before the keyword: squawk trims
/// leading whitespace before it looks for its keyword, while whitespace
/// after the keyword would become part of the rule list (so
/// `peng-lint-ignore,rule` would report an empty rule name). Longest first: `peng-lint-ignore` is a prefix of
/// `peng-lint-ignore-file`.
const ALIASES: [(&str, &str); 3] = [
    (
        "peng-lint-disable-assume-in-transaction",
        "squawk-disable-assume-in-transaction",
    ),
    ("peng-lint-ignore-file", "squawk-ignore-file"),
    ("peng-lint-ignore", "squawk-ignore"),
];

/// Returns `sql` with each comment that starts with a `peng-lint-*`
/// keyword rewritten to squawk's keyword, or `None` when there is none.
/// Only comment tokens are touched, and only at the start of the comment
/// body, where squawk looks for its own keywords.
fn rewrite_aliases(sql: &str) -> Option<String> {
    if !sql.contains("peng-lint-") {
        return None;
    }
    let parse = SourceFile::parse(sql);
    let mut out: Option<String> = None;
    for el in parse.syntax_node().descendants_with_tokens() {
        let Some(tok) = el.into_token() else { continue };
        if tok.kind() != SyntaxKind::COMMENT {
            continue;
        }
        let t = tok.text();
        let body_at = if t.starts_with("--") || t.starts_with("/*") {
            2
        } else {
            continue;
        };
        let body = &t[body_at..];
        let lead = body.len() - body.trim_start().len();
        let rest = &body[lead..];
        for (alias, keyword) in ALIASES {
            debug_assert_eq!(alias.len(), keyword.len() + 3);
            if rest.starts_with(alias) {
                let at = usize::from(tok.text_range().start()) + body_at + lead;
                let s = out.get_or_insert_with(|| sql.to_owned());
                s.replace_range(at..at + alias.len(), &format!("   {keyword}"));
                break;
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rules(sql: &str, settings: &Settings) -> Vec<String> {
        lint(sql, settings, Vec::new())
            .into_iter()
            .map(|f| f.rule)
            .collect()
    }

    #[test]
    fn pinned_version_matches_cargo_toml() {
        let v = squawk_linter_version();
        assert!(v.split('.').count() == 3 && v != "unknown", "{v}");
        let manifest = include_str!("../Cargo.toml");
        let syntax = format!("squawk-syntax = \"={v}\"");
        assert!(
            manifest.contains(&syntax),
            "Cargo.toml must pin {syntax} too"
        );
        // Without "\r": Windows checkouts may have CRLF line endings.
        let lock = include_str!("../Cargo.lock").replace("\r\n", "\n");
        assert!(
            lock.contains(&format!("name = \"squawk-linter\"\nversion = \"{v}\"")),
            "Cargo.lock"
        );
    }

    #[test]
    fn squawk_rules_fire() {
        let r = rules("CREATE INDEX i ON users (email);", &Settings::default());
        assert!(
            r.contains(&"require-concurrent-index-creation".to_owned()),
            "{r:?}"
        );
    }

    #[test]
    fn syntax_error_only() {
        let f = lint(
            "ALTER TABLE users ADD COLUMN;\nCREATE INDEX i ON t (a);",
            &Settings::default(),
            Vec::new(),
        );
        assert!(!f.is_empty());
        assert!(
            f.iter()
                .all(|f| f.rule == "syntax-error" && f.level == Level::Error),
            "{f:?}"
        );
    }

    #[test]
    fn peng_lint_ignore_aliases() {
        let base = "CREATE INDEX i ON users (email);";
        let s = Settings::default();
        let all = rules(base, &s);
        assert!(all.contains(&"require-concurrent-index-creation".to_owned()));

        for prefix in [
            "-- peng-lint-ignore require-concurrent-index-creation\n",
            "-- squawk-ignore require-concurrent-index-creation\n",
            "/* peng-lint-ignore require-concurrent-index-creation */\n",
            "  --   peng-lint-ignore require-concurrent-index-creation -- why\n",
        ] {
            let r = rules(&format!("{prefix}{base}"), &s);
            assert!(
                !r.contains(&"require-concurrent-index-creation".to_owned()),
                "{prefix:?}: {r:?}"
            );
            assert!(
                r.contains(&"prefer-robust-stmts".to_owned()),
                "{prefix:?}: {r:?}"
            );
        }

        // Comma straight after the keyword, as squawk allows.
        let squawk = rules(
            &format!("-- squawk-ignore,require-concurrent-index-creation\n{base}"),
            &s,
        );
        let ours = rules(
            &format!("-- peng-lint-ignore,require-concurrent-index-creation\n{base}"),
            &s,
        );
        assert_eq!(ours, squawk);
        assert!(!ours.contains(&"unused-ignore".to_owned()), "{ours:?}");

        let r = rules(&format!("-- peng-lint-ignore-file\n{base}"), &s);
        assert!(r.is_empty(), "{r:?}");

        // Not at the start of the comment body: an ordinary comment.
        let r = rules(
            &format!("-- see peng-lint-ignore require-concurrent-index-creation\n{base}"),
            &s,
        );
        assert!(r.contains(&"require-concurrent-index-creation".to_owned()));

        // In a string literal: not a comment, left alone.
        let sql = "SELECT '-- peng-lint-ignore-file';\nCREATE INDEX i ON users (email);";
        assert_eq!(rewrite_aliases(sql), None);
    }

    #[test]
    fn unknown_rule_in_alias_reported_at_same_offset() {
        let sql = "-- peng-lint-ignore no-such-rule\nSELECT 1;";
        let f = lint(sql, &Settings::default(), Vec::new());
        let u = f
            .iter()
            .find(|f| f.rule == "unused-ignore")
            .expect("unused-ignore");
        assert_eq!(&sql[u.start..u.end], "no-such-rule");
    }

    #[test]
    fn disable_assume_in_transaction_alias() {
        let sql = "CREATE INDEX CONCURRENTLY i ON users (email);\nSELECT 1;";
        let on = Settings {
            assume_in_transaction: true,
            ..Settings::default()
        };
        let r = rules(sql, &on);
        assert!(
            r.contains(&"ban-concurrent-index-creation-in-transaction".to_owned()),
            "{r:?}"
        );
        let r = rules(
            &format!("-- peng-lint-disable-assume-in-transaction\n{sql}"),
            &on,
        );
        assert!(
            !r.contains(&"ban-concurrent-index-creation-in-transaction".to_owned()),
            "{r:?}"
        );
    }

    #[test]
    fn peng_mode_concurrently_and_index_advice() {
        let peng = Settings {
            peng: true,
            assume_in_transaction: true,
            ..Settings::default()
        };
        // A single statement: squawk's ban-concurrent rule does not fire.
        let r = rules(
            "CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON users (email);",
            &peng,
        );
        assert!(
            r.contains(&"peng-concurrently-in-transaction".to_owned()),
            "{r:?}"
        );
        assert!(
            !r.contains(&"ban-concurrent-index-creation-in-transaction".to_owned()),
            "{r:?}"
        );
        // Several statements: squawk's rule fires, ours does not repeat it.
        let r = rules(
            "SELECT 1;\nCREATE INDEX CONCURRENTLY i ON users (email);",
            &peng,
        );
        assert!(
            r.contains(&"ban-concurrent-index-creation-in-transaction".to_owned()),
            "{r:?}"
        );
        assert!(
            !r.contains(&"peng-concurrently-in-transaction".to_owned()),
            "{r:?}"
        );
        // DROP INDEX CONCURRENTLY: only ours.
        let r = rules("DROP INDEX CONCURRENTLY IF EXISTS i;", &peng);
        assert!(
            r.contains(&"peng-concurrently-in-transaction".to_owned()),
            "{r:?}"
        );
        // Not in peng mode: squawk only.
        let r = rules(
            "CREATE INDEX CONCURRENTLY IF NOT EXISTS i ON users (email);",
            &Settings::default(),
        );
        assert!(
            !r.contains(&"peng-concurrently-in-transaction".to_owned()),
            "{r:?}"
        );

        let f = lint("CREATE INDEX i ON users (email);", &peng, Vec::new());
        let c = f
            .iter()
            .find(|f| f.rule == "require-concurrent-index-creation")
            .unwrap();
        assert!(
            c.help
                .as_deref()
                .unwrap()
                .starts_with("peng runs every migration"),
            "{c:?}"
        );
        assert!(c.fix.is_none());
        let f = lint(
            "CREATE INDEX i ON users (email);",
            &Settings::default(),
            Vec::new(),
        );
        let c = f
            .iter()
            .find(|f| f.rule == "require-concurrent-index-creation")
            .unwrap();
        assert_eq!(
            c.help.as_deref(),
            Some("use `concurrently` to avoid blocking writes")
        );
    }

    #[test]
    fn syntax_errors_keep_own_findings() {
        let own = lint("SELECT 1;", &Settings::default(), Vec::new());
        assert!(own.is_empty());
        let mut f = lint("CREATE TABLE a (id int;", &Settings::default(), Vec::new());
        assert!(f.iter().all(|f| f.rule == "syntax-error"));
        let extra = Finding {
            rule: "peng-migration-files".into(),
            ..f.remove(0)
        };
        let got = lint("CREATE TABLE a (id int;", &Settings::default(), vec![extra]);
        assert!(
            got.iter().any(|f| f.rule == "peng-migration-files"),
            "{got:?}"
        );
    }

    #[test]
    fn ignore_comments_may_name_own_rules() {
        let peng = Settings {
            peng: true,
            assume_in_transaction: true,
            ..Settings::default()
        };
        let sql = "-- peng-lint-ignore peng-concurrently-in-transaction\nCREATE INDEX CONCURRENTLY IF NOT EXISTS i ON users (email);";
        let r = rules(sql, &peng);
        assert!(
            !r.contains(&"peng-concurrently-in-transaction".to_owned()),
            "{r:?}"
        );
        assert!(!r.contains(&"unused-ignore".to_owned()), "{r:?}");
    }

    #[test]
    fn positions_are_one_based() {
        let sql = "SELECT 1;\n  CREATE INDEX i ON users (email);";
        let f = lint(sql, &Settings::default(), Vec::new());
        let c = f
            .iter()
            .find(|f| f.rule == "require-concurrent-index-creation")
            .unwrap();
        assert_eq!((c.start_pos.line, c.start_pos.column), (2, 3));
    }
}
