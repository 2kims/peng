//! Ignore comments for peng-lint's own rules, with squawk's syntax and
//! squawk's matching (squawk-linter `ignore.rs`, `ignore_index.rs`):
//!
//! - `-- squawk-ignore r1, r2` (or `peng-lint-ignore`) ignores those rules
//!   for findings that start on the comment's line or the next line. With
//!   no rule names it ignores nothing.
//! - `-- squawk-ignore-file [r1, …]` (or `peng-lint-ignore-file`) ignores
//!   those rules in the whole file; with no names, every rule.
//! - Text after a second `--` in the comment is a note, not a rule name.
//! - `squawk-disable-assume-in-transaction` (or the `peng-lint-` spelling)
//!   turns assume_in_transaction off for the file.
//!
//! squawk applies these to its own findings; this module applies them to
//! ours, and reports unknown rule names as squawk does (`unused-ignore`).

use std::collections::{HashMap, HashSet};

use crate::lines::LineIndex;
use crate::model::{Finding, Level};

/// A comment: its text without `--` or `/* */`, and where that text
/// starts in the file.
#[derive(Debug, Clone, Copy)]
pub struct Comment<'a> {
    pub body: &'a str,
    pub start: usize,
}

impl<'a> Comment<'a> {
    /// Builds a comment from its full text (`-- …` or `/* … */`).
    pub fn from_token(text: &'a str, start: usize) -> Option<Self> {
        if let Some(body) = text.strip_prefix("--") {
            Some(Self {
                body,
                start: start + 2,
            })
        } else {
            let body = text.strip_prefix("/*")?;
            Some(Self {
                body: body.strip_suffix("*/").unwrap_or(body),
                start: start + 2,
            })
        }
    }
}

const FILE_KEYWORDS: [&str; 2] = ["squawk-ignore-file", "peng-lint-ignore-file"];
const LINE_KEYWORDS: [&str; 2] = ["squawk-ignore", "peng-lint-ignore"];
const DISABLE_ASSUME: [&str; 2] = [
    "squawk-disable-assume-in-transaction",
    "peng-lint-disable-assume-in-transaction",
];

fn trim_note(s: &str) -> &str {
    let t = s.trim();
    t.find("--").map_or(t, |i| t[..i].trim_end())
}

#[derive(Debug, Default)]
pub struct Ignores {
    all: bool,
    file: HashSet<String>,
    /// 1-based line → rule names.
    lines: HashMap<usize, HashSet<String>>,
    /// Findings for unknown names in ignore comments.
    pub unknown: Vec<Finding>,
    pub disable_assume_in_transaction: bool,
}

impl Ignores {
    pub fn new(src: &str, index: &LineIndex, comments: &[Comment<'_>]) -> Self {
        let mut me = Self::default();
        for c in comments {
            let lead = c.body.len() - c.body.trim_start().len();
            let body = trim_note(c.body);
            if DISABLE_ASSUME.contains(&body) {
                me.disable_assume_in_transaction = true;
                continue;
            }
            let (rest, file) =
                if let Some(r) = FILE_KEYWORDS.iter().find_map(|k| body.strip_prefix(k)) {
                    (r, true)
                } else if let Some(r) = LINE_KEYWORDS.iter().find_map(|k| body.strip_prefix(k)) {
                    (r, false)
                } else {
                    continue;
                };
            // Where `rest` starts in the file.
            let rest_at = c.start + lead + (body.len() - rest.len());
            let mut names = HashSet::new();
            let mut offset = 0;
            for piece in rest.split(',') {
                let name = piece.trim();
                if !name.is_empty() {
                    if crate::rules::validate(name).is_ok() {
                        names.insert(name.to_owned());
                    } else {
                        let start = rest_at + offset + (piece.len() - piece.trim_start().len());
                        let end = start + name.len();
                        me.unknown.push(Finding {
                            rule: "unused-ignore".to_owned(),
                            level: Level::Warning,
                            message: format!("unknown name {name}"),
                            help: None,
                            start,
                            end,
                            start_pos: index.pos(src, start),
                            end_pos: index.pos(src, end),
                            fix: None,
                            docs_url: crate::rules::docs_url("unused-ignore"),
                        });
                    }
                }
                offset += piece.len() + 1;
            }
            if file {
                if rest.trim().is_empty() {
                    me.all = true;
                } else {
                    me.file.extend(names);
                }
            } else {
                let line = index.pos(src, rest_at).line;
                me.lines.insert(line, names);
            }
        }
        me
    }

    pub fn ignored(&self, f: &Finding) -> bool {
        if self.all || self.file.contains(&f.rule) {
            return true;
        }
        let line = f.start_pos.line;
        [line, line.saturating_sub(1)]
            .iter()
            .any(|l| self.lines.get(l).is_some_and(|s| s.contains(&f.rule)))
    }
}

/// Drops the findings a SQLite file's ignore comments cover. Unknown names
/// are not reported here: the SQLite engine reports them once per file.
pub fn filter_sqlite(src: &str, findings: Vec<Finding>) -> Vec<Finding> {
    let lexed = crate::sqlite::lex::lex(src);
    let comments: Vec<Comment<'_>> = lexed
        .comments
        .iter()
        .filter_map(|t| Comment::from_token(t.text(src), t.start))
        .collect();
    let ignores = Ignores::new(src, &LineIndex::new(src), &comments);
    findings
        .into_iter()
        .filter(|f| !ignores.ignored(f))
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::lines::Pos;

    fn finding(rule: &str, line: usize) -> Finding {
        Finding {
            rule: rule.to_owned(),
            level: Level::Warning,
            message: String::new(),
            help: None,
            start: 0,
            end: 0,
            start_pos: Pos { line, column: 1 },
            end_pos: Pos { line, column: 1 },
            fix: None,
            docs_url: String::new(),
        }
    }

    fn ignores(src: &str) -> Ignores {
        let toks = crate::sqlite::lex::lex(src);
        let comments: Vec<Comment<'_>> = toks
            .comments
            .iter()
            .filter_map(|t| Comment::from_token(t.text(src), t.start))
            .collect();
        Ignores::new(src, &LineIndex::new(src), &comments)
    }

    #[test]
    fn line_and_file_ignores() {
        let src = "SELECT 1;\n-- peng-lint-ignore ban-drop-table, sqlite-bound-parameter -- legacy\nDROP TABLE t;\n";
        let i = ignores(src);
        assert!(i.ignored(&finding("ban-drop-table", 3)));
        assert!(i.ignored(&finding("sqlite-bound-parameter", 2)));
        assert!(!i.ignored(&finding("ban-drop-table", 4)));
        assert!(!i.ignored(&finding("renaming-table", 3)));
        assert!(i.unknown.is_empty());

        let i = ignores("/* squawk-ignore-file ban-drop-table */\nDROP TABLE t;");
        assert!(i.ignored(&finding("ban-drop-table", 9)));
        assert!(!i.ignored(&finding("renaming-table", 9)));
        let i = ignores("-- squawk-ignore-file\nDROP TABLE t;");
        assert!(i.ignored(&finding("renaming-table", 9)));
        // A bare line ignore ignores nothing, as in squawk.
        let i = ignores("-- squawk-ignore\nDROP TABLE t;");
        assert!(!i.ignored(&finding("ban-drop-table", 2)));
    }

    #[test]
    fn unknown_names_are_reported_where_they_are() {
        let src = "-- peng-lint-ignore ban-drop-table,  nope\nSELECT 1;";
        let i = ignores(src);
        assert_eq!(i.unknown.len(), 1);
        assert_eq!(&src[i.unknown[0].start..i.unknown[0].end], "nope");
    }

    #[test]
    fn disable_assume_in_transaction() {
        assert!(
            ignores("-- peng-lint-disable-assume-in-transaction\nSELECT 1;")
                .disable_assume_in_transaction
        );
        assert!(
            ignores("-- squawk-disable-assume-in-transaction -- why\nSELECT 1;")
                .disable_assume_in_transaction
        );
        assert!(!ignores("-- squawk-ignore x\nSELECT 1;").disable_assume_in_transaction);
    }
}
