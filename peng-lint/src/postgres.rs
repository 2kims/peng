//! The Postgres engine: squawk's linter, unchanged.
//!
//! peng-lint's Postgres findings are squawk's: the same rules, triggers,
//! messages and ignore comments. This module only adapts squawk's types to
//! ours, and accepts `peng-lint-*` spellings of squawk's comment keywords.

use squawk_linter::{Linter, Rule, Version};
use squawk_syntax::{SourceFile, SyntaxKind};

use crate::lines::LineIndex;
use crate::model::{Edit, Finding, Fix, Level};

/// The pinned squawk-linter version (Cargo.toml). A test checks they agree.
pub const SQUAWK_LINTER_VERSION: &str = "2.68.0";

#[derive(Debug, Clone, Default)]
pub struct Settings {
    pub included_rules: Vec<Rule>,
    pub excluded_rules: Vec<Rule>,
    pub pg_version: Option<Version>,
    pub assume_in_transaction: bool,
}

pub fn docs_url(rule: &str) -> String {
    format!("https://squawkhq.com/docs/{rule}")
}

/// Lints `sql` (already without a leading BOM).
pub fn lint(sql: &str, settings: &Settings) -> Vec<Finding> {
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
        // As squawk: a file that does not parse gets only its syntax errors.
        return errors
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
    }

    let mut linter = Linter::with_rules(&settings.included_rules, &settings.excluded_rules);
    if let Some(v) = settings.pg_version {
        linter.settings.pg_version = v;
    }
    linter.settings.assume_in_transaction = settings.assume_in_transaction;
    linter
        .lint(&parse, text)
        .into_iter()
        .map(|v| {
            let fix = v.fix.map(|f| Fix {
                title: f.title,
                edits: f
                    .edits
                    .into_iter()
                    .map(|e| Edit {
                        start: e.text_range.start().into(),
                        end: e.text_range.end().into(),
                        text: e.text.unwrap_or_default(),
                    })
                    .collect(),
            });
            finding(
                v.code.to_string(),
                Level::Warning,
                v.message,
                v.help,
                v.text_range.start().into(),
                v.text_range.end().into(),
                fix,
            )
        })
        .collect()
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
        lint(sql, settings).into_iter().map(|f| f.rule).collect()
    }

    #[test]
    fn pinned_version_matches_cargo_toml() {
        let manifest = include_str!("../Cargo.toml");
        let pin = format!("squawk-linter = \"={SQUAWK_LINTER_VERSION}\"");
        assert!(manifest.contains(&pin), "Cargo.toml must pin {pin}");
        let syntax = format!("squawk-syntax = \"={SQUAWK_LINTER_VERSION}\"");
        assert!(manifest.contains(&syntax), "Cargo.toml must pin {syntax}");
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
        let f = lint(sql, &Settings::default());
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
    fn positions_are_one_based() {
        let sql = "SELECT 1;\n  CREATE INDEX i ON users (email);";
        let f = lint(sql, &Settings::default());
        let c = f
            .iter()
            .find(|f| f.rule == "require-concurrent-index-creation")
            .unwrap();
        assert_eq!((c.start_pos.line, c.start_pos.column), (2, 3));
    }
}
