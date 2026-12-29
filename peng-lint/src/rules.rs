//! Every rule name peng-lint knows: squawk's (Postgres), peng-lint's own
//! (SQLite, and peng-mode rules for both dialects), and which rules are on.
//!
//! A name is valid in `--include`, `--exclude`, config files and ignore
//! comments whichever dialect is being linted, so one config can serve a
//! repository with both.

use std::collections::HashSet;

use squawk_linter::Rule;

#[derive(Debug)]
pub struct OwnRule {
    pub name: &'static str,
    pub postgres: bool,
    pub sqlite: bool,
    /// Only in peng projects (`.peng/peng.yaml` found).
    pub peng_only: bool,
    pub opt_in: bool,
    pub summary: &'static str,
}

const fn rule(
    name: &'static str,
    postgres: bool,
    sqlite: bool,
    peng_only: bool,
    opt_in: bool,
    summary: &'static str,
) -> OwnRule {
    OwnRule {
        name,
        postgres,
        sqlite,
        peng_only,
        opt_in,
        summary,
    }
}

pub const OWN: &[OwnRule] = &[
    rule(
        "sqlite-statement-fails",
        false,
        true,
        false,
        false,
        "a statement fails when the migrations are replayed on a scratch database",
    ),
    rule(
        "sqlite-add-column-not-null-without-default",
        false,
        true,
        false,
        false,
        "ADD COLUMN … NOT NULL with no default, which SQLite rejects",
    ),
    rule(
        "sqlite-add-column-unsupported-constraint",
        false,
        true,
        false,
        false,
        "ADD COLUMN with PRIMARY KEY or UNIQUE, which SQLite rejects",
    ),
    rule(
        "sqlite-add-column-non-constant-default",
        false,
        true,
        false,
        false,
        "ADD COLUMN with a CURRENT_* or parenthesized default, which fails on a table with rows",
    ),
    rule(
        "sqlite-drop-column-unsupported",
        false,
        true,
        false,
        false,
        "DROP COLUMN on a column SQLite cannot drop (indexed, a key, or used by a view or trigger)",
    ),
    rule(
        "sqlite-table-rebuild-with-foreign-keys-on",
        false,
        true,
        false,
        false,
        "DROP TABLE on a table other tables reference while foreign keys are on",
    ),
    rule(
        "sqlite-not-allowed-in-transaction",
        false,
        true,
        false,
        false,
        "transaction control, VACUUM, ATTACH or a PRAGMA that fails or does nothing inside the migration's transaction",
    ),
    rule(
        "sqlite-vacuum-in-migration",
        false,
        true,
        false,
        false,
        "VACUUM, which rewrites the whole database under an exclusive lock",
    ),
    rule(
        "sqlite-type-affinity-surprise",
        false,
        true,
        false,
        false,
        "a column type whose SQLite affinity is not what its name suggests (STRING, POINT, …)",
    ),
    rule(
        "sqlite-bound-parameter",
        false,
        true,
        false,
        false,
        "a bound parameter (?, :name, @name, $name), which is NULL when a migration runs",
    ),
    rule(
        "sqlite-foreign-key-without-index",
        false,
        true,
        false,
        false,
        "a foreign key whose child columns have no index, so parent deletes scan the child table",
    ),
    rule(
        "sqlite-foreign-key-mismatch",
        false,
        true,
        false,
        false,
        "a foreign key to a parent key that is not its primary key or a unique index, or to a table that does not exist, so every write to the child fails",
    ),
    rule(
        "sqlite-double-quoted-string",
        false,
        true,
        false,
        false,
        "a double-quoted word that SQLite reads as a string only because no column has that name",
    ),
    rule(
        "sqlite-primary-key-allows-null",
        false,
        true,
        false,
        false,
        "a PRIMARY KEY (other than INTEGER PRIMARY KEY) that accepts NULL, as SQLite's ordinary tables allow",
    ),
    rule(
        "sqlite-unique-index-on-existing-table",
        false,
        true,
        false,
        false,
        "CREATE UNIQUE INDEX on a table that has shipped, which fails if its rows already hold duplicates",
    ),
    rule(
        "sqlite-index-on-existing-table",
        false,
        true,
        false,
        true,
        "CREATE INDEX on a table that has shipped, which blocks writers while the index is built",
    ),
    rule(
        "sqlite-backfill-in-migration",
        false,
        true,
        false,
        true,
        "UPDATE or DELETE of a table that has shipped, which rewrites its rows inside the migration",
    ),
    rule(
        "sqlite-query-fails",
        false,
        true,
        false,
        false,
        "a query (--sqlc) that does not prepare against the schema the migrations build",
    ),
    rule(
        "sqlite-query-unindexed-lookup",
        false,
        true,
        false,
        true,
        "a query (--sqlc) that looks rows up by a parameter on a column no index starts with, so it scans the table",
    ),
    rule(
        "sqlite-query-unbounded-write",
        false,
        true,
        false,
        true,
        "a query (--sqlc) that updates or deletes every row: no WHERE clause",
    ),
    rule(
        "sqlite-requires-version",
        false,
        true,
        false,
        false,
        "syntax newer than the configured sqlite_version",
    ),
    rule(
        "prefer-strict-tables",
        false,
        true,
        false,
        true,
        "CREATE TABLE without STRICT",
    ),
    rule(
        "prefer-without-autoincrement",
        false,
        true,
        false,
        true,
        "AUTOINCREMENT, which adds a bookkeeping table and is rarely needed",
    ),
    rule(
        "peng-concurrently-in-transaction",
        true,
        false,
        true,
        false,
        "CONCURRENTLY in a peng migration, which always runs in a transaction",
    ),
    rule(
        "peng-down-not-a-marker",
        true,
        true,
        true,
        false,
        "a down file meant as a forward-only marker that peng down runs as SQL",
    ),
    rule(
        "peng-empty-migration",
        true,
        true,
        true,
        false,
        "an up file with no SQL, which peng up refuses",
    ),
    rule(
        "peng-directive-invalid",
        false,
        true,
        true,
        false,
        "a -- peng:foreign_keys directive peng refuses",
    ),
    rule(
        "peng-directive-typo",
        false,
        true,
        true,
        false,
        "a comment that looks like a peng directive but is an ordinary comment to peng",
    ),
    rule(
        "peng-directive-wrong-dialect",
        true,
        false,
        true,
        false,
        "a -- peng: directive in a Postgres project, where peng ignores it",
    ),
    rule(
        "peng-migration-files",
        true,
        true,
        true,
        false,
        "a migration file peng ignores, or one missing its up or down half, or a duplicate version",
    ),
    rule(
        "peng-migration-rejected",
        false,
        true,
        true,
        false,
        "a statement peng's validator refuses",
    ),
];

/// squawk rules that peng-lint also implements for SQLite, under squawk's
/// name, so one exclusion covers both dialects.
pub const SQLITE_SHARED: &[&str] = &[
    "ban-drop-column",
    "ban-drop-table",
    "renaming-column",
    "renaming-table",
];

pub fn own(name: &str) -> Option<&'static OwnRule> {
    OWN.iter().find(|r| r.name == name)
}

fn squawk_rule(name: &str) -> Option<Rule> {
    name.parse::<Rule>().ok()
}

pub fn docs_url(name: &str) -> String {
    if own(name).is_some() {
        format!("https://github.com/2kims/peng/blob/main/docs/lint/rules/{name}.md")
    } else {
        format!("https://squawkhq.com/docs/{name}")
    }
}

/// Checks a user-written rule name.
pub fn validate(name: &str) -> Result<String, String> {
    let n = name.trim();
    if own(n).is_some() || squawk_rule(n).is_some() {
        Ok(n.to_owned())
    } else {
        Err(format!("unknown rule {name:?} (see --list-rules)"))
    }
}

/// Which rules are on: the default rules, plus opt-in rules that are
/// included, minus excluded ones (squawk's semantics).
#[derive(Debug, Clone, Default)]
pub struct Selection {
    included: HashSet<String>,
    excluded: HashSet<String>,
}

impl Selection {
    pub fn new(included: &[String], excluded: &[String]) -> Self {
        Self {
            included: included.iter().cloned().collect(),
            excluded: excluded.iter().cloned().collect(),
        }
    }

    /// Whether one of peng-lint's own rules (or a shared squawk name, which
    /// is on by default) is on.
    pub fn on(&self, name: &str) -> bool {
        if self.excluded.contains(name) {
            return false;
        }
        match own(name) {
            Some(r) if r.opt_in => self.included.contains(name),
            _ => true,
        }
    }

    pub fn squawk_included(&self) -> Vec<Rule> {
        self.included
            .iter()
            .filter_map(|n| squawk_rule(n))
            .collect()
    }

    pub fn squawk_excluded(&self) -> Vec<Rule> {
        self.excluded
            .iter()
            .filter_map(|n| squawk_rule(n))
            .collect()
    }
}

/// One row of `--list-rules`.
#[derive(Debug)]
pub struct Listed {
    pub name: String,
    pub dialects: &'static str,
    pub opt_in: bool,
    pub peng_only: bool,
}

/// Every rule a user can name, sorted. squawk's internal `unused-ignore`
/// has no name squawk parses, so it cannot be included, excluded or
/// explained, and is left out.
pub fn list() -> Vec<Listed> {
    let mut v: Vec<Listed> = enum_iterator::all::<Rule>()
        .filter(|r| squawk_rule(&r.to_string()).is_some())
        .map(|r| {
            let name = r.to_string();
            let dialects = if SQLITE_SHARED.contains(&name.as_str()) {
                "postgres, sqlite"
            } else {
                "postgres"
            };
            Listed {
                name,
                dialects,
                opt_in: r.is_opt_in(),
                peng_only: false,
            }
        })
        .chain(OWN.iter().map(|r| Listed {
            name: r.name.to_owned(),
            dialects: match (r.postgres, r.sqlite) {
                (true, true) => "postgres, sqlite",
                (true, false) => "postgres",
                _ => "sqlite",
            },
            opt_in: r.opt_in,
            peng_only: r.peng_only,
        }))
        .collect();
    v.sort_by(|a, b| a.name.cmp(&b.name));
    v
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn own_names_do_not_collide_with_squawk() {
        for r in OWN {
            assert!(squawk_rule(r.name).is_none(), "{} is a squawk rule", r.name);
            assert!(r.postgres || r.sqlite, "{}", r.name);
        }
        for n in SQLITE_SHARED {
            assert!(squawk_rule(n).is_some(), "{n}");
        }
    }

    /// Every finding links to docs_url; for peng-lint's rules that is a
    /// page in docs/lint/rules, which must exist and be listed in
    /// docs/lint.md.
    #[test]
    fn every_own_rule_has_a_docs_page() {
        let docs = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../docs");
        let guide = std::fs::read_to_string(docs.join("lint.md")).unwrap();
        for r in OWN {
            let page = docs.join(format!("lint/rules/{}.md", r.name));
            // Without "\r": Windows checkouts may have CRLF line endings.
            let text = std::fs::read_to_string(&page)
                .unwrap_or_else(|e| panic!("{}: {e}", page.display()))
                .replace("\r\n", "\n");
            assert!(
                text.starts_with(&format!("# {}\n", r.name)),
                "{}",
                page.display()
            );
            assert!(
                guide.contains(&format!("(lint/rules/{}.md)", r.name)),
                "docs/lint.md does not list {}",
                r.name
            );
        }
        let pages = std::fs::read_dir(docs.join("lint/rules")).unwrap().count();
        assert_eq!(pages, OWN.len(), "a page in docs/lint/rules has no rule");
    }

    #[test]
    fn selection() {
        let s = Selection::new(
            &["prefer-strict-tables".into()],
            &["sqlite-bound-parameter".into()],
        );
        assert!(s.on("prefer-strict-tables"));
        assert!(!s.on("prefer-without-autoincrement"));
        assert!(!s.on("sqlite-bound-parameter"));
        assert!(s.on("ban-drop-table"));
        assert!(validate("nope").is_err());
        assert_eq!(validate(" ban-drop-table ").unwrap(), "ban-drop-table");
    }
}
