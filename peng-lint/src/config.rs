//! Configuration files.
//!
//! peng-lint reads `.peng-lint.toml`. It also reads squawk's `.squawk.toml`,
//! so a squawk project switches with no setup. Discovery walks up from the
//! current directory, and at each directory `.peng-lint.toml` wins over
//! `.squawk.toml`. `--config` names a file explicitly; a file named
//! `.squawk.toml` is read as squawk's format, any other as peng-lint's.
//!
//! A `.peng-lint.toml` takes squawk's keys plus `dialect`,
//! `sqlite_version`, `foreign_keys_off_directive` and `sqlc`, and rejects
//! unknown keys. A `.squawk.toml` is read as squawk reads it: unknown keys
//! (such as `[upload_to_github]`) are ignored, and the dialect is Postgres.

use std::path::{Path, PathBuf};

use serde::Deserialize;
use squawk_linter::Version;

use crate::sqlite;

pub const PENG_LINT_FILE: &str = ".peng-lint.toml";
pub const SQUAWK_FILE: &str = ".squawk.toml";

#[derive(Debug, Clone, Copy, PartialEq, Eq, Deserialize, clap::ValueEnum)]
#[serde(rename_all = "lowercase")]
pub enum Dialect {
    Postgres,
    Sqlite,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    PengLint,
    Squawk,
}

#[derive(Debug, Default, Clone)]
pub struct FileConfig {
    pub dialect: Option<Dialect>,
    pub excluded_paths: Vec<String>,
    /// Rule names, checked against every dialect's rules.
    pub excluded_rules: Vec<String>,
    pub included_rules: Vec<String>,
    pub pg_version: Option<Version>,
    pub sqlite_version: Option<sqlite::Version>,
    /// SQLite: the project's own "foreign keys off" first line.
    pub foreign_keys_off_directive: Option<String>,
    /// SQLite: `foreign_keys = "off"`, the tool runs migrations with
    /// foreign keys off.
    pub foreign_keys_off: bool,
    /// An sqlc config (sqlc.yaml or sqlc.json) to lint, resolved against
    /// the config file's directory.
    pub sqlc: Option<PathBuf>,
    pub assume_in_transaction: Option<bool>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PengLintToml {
    dialect: Option<Dialect>,
    #[serde(default)]
    excluded_paths: Vec<String>,
    #[serde(default)]
    excluded_rules: Vec<String>,
    #[serde(default)]
    included_rules: Vec<String>,
    // A string, parsed below: Version deserializes only from borrowed
    // strings, which toml does not provide.
    pg_version: Option<String>,
    assume_in_transaction: Option<bool>,
    sqlite_version: Option<String>,
    foreign_keys_off_directive: Option<String>,
    foreign_keys: Option<String>,
    sqlc: Option<PathBuf>,
}

#[derive(Deserialize)]
struct SquawkToml {
    #[serde(default)]
    excluded_paths: Vec<String>,
    #[serde(default)]
    excluded_rules: Vec<String>,
    #[serde(default)]
    included_rules: Vec<String>,
    pg_version: Option<String>,
    assume_in_transaction: Option<bool>,
}

pub fn kind_of(path: &Path) -> Kind {
    if path.file_name().is_some_and(|n| n == SQUAWK_FILE) {
        Kind::Squawk
    } else {
        Kind::PengLint
    }
}

/// Finds the nearest config file at or above `start`.
pub fn discover(start: &Path) -> Option<PathBuf> {
    let mut dir = Some(start);
    while let Some(d) = dir {
        for name in [PENG_LINT_FILE, SQUAWK_FILE] {
            let p = d.join(name);
            if p.is_file() {
                return Some(p);
            }
        }
        dir = d.parent();
    }
    None
}

fn pg_version(path: &Path, v: Option<String>) -> Result<Option<Version>, String> {
    v.map(|v| {
        v.parse::<Version>()
            .map_err(|e| format!("config {}: pg_version {v:?}: {e}", path.display()))
    })
    .transpose()
}

fn rule_names(path: &Path, key: &str, names: Vec<String>) -> Result<Vec<String>, String> {
    names
        .iter()
        .map(|n| {
            crate::rules::validate(n).map_err(|e| format!("config {}: {key}: {e}", path.display()))
        })
        .collect()
}

pub fn load(path: &Path) -> Result<FileConfig, String> {
    let text =
        std::fs::read_to_string(path).map_err(|e| format!("config {}: {e}", path.display()))?;
    let kind = kind_of(path);
    let bad = |e: toml::de::Error| format!("config {}: {}", path.display(), e.message());
    Ok(match kind {
        Kind::PengLint => {
            let t: PengLintToml = toml::from_str(&text).map_err(bad)?;
            FileConfig {
                dialect: t.dialect,
                excluded_paths: t.excluded_paths,
                excluded_rules: rule_names(path, "excluded_rules", t.excluded_rules)?,
                included_rules: rule_names(path, "included_rules", t.included_rules)?,
                pg_version: pg_version(path, t.pg_version)?,
                assume_in_transaction: t.assume_in_transaction,
                sqlite_version: t
                    .sqlite_version
                    .map(|v| {
                        v.parse()
                            .map_err(|e| format!("config {}: sqlite_version: {e}", path.display()))
                    })
                    .transpose()?,
                foreign_keys_off_directive: t.foreign_keys_off_directive,
                foreign_keys_off: match t.foreign_keys.as_deref() {
                    None | Some("on") => false,
                    Some("off") => true,
                    Some(other) => {
                        return Err(format!(
                            "config {}: foreign_keys must be \"on\" or \"off\", not {other:?}",
                            path.display()
                        ));
                    }
                },
                sqlc: t
                    .sqlc
                    .map(|p| path.parent().unwrap_or(Path::new(".")).join(p)),
            }
        }
        Kind::Squawk => {
            let t: SquawkToml = toml::from_str(&text).map_err(bad)?;
            FileConfig {
                dialect: Some(Dialect::Postgres),
                excluded_paths: t.excluded_paths,
                excluded_rules: rule_names(path, "excluded_rules", t.excluded_rules)?,
                included_rules: rule_names(path, "included_rules", t.included_rules)?,
                pg_version: pg_version(path, t.pg_version)?,
                assume_in_transaction: t.assume_in_transaction,
                sqlite_version: None,
                foreign_keys_off_directive: None,
                foreign_keys_off: false,
                sqlc: None,
            }
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn write(dir: &Path, name: &str, body: &str) -> PathBuf {
        let p = dir.join(name);
        std::fs::write(&p, body).unwrap();
        p
    }

    #[test]
    fn discover_prefers_peng_lint_at_each_level() {
        let tmp = tempfile::tempdir().unwrap();
        let sub = tmp.path().join("a/b");
        std::fs::create_dir_all(&sub).unwrap();
        assert_eq!(discover(&sub), None);
        let squawk = write(tmp.path(), SQUAWK_FILE, "");
        assert_eq!(discover(&sub), Some(squawk));
        let ours = write(tmp.path(), PENG_LINT_FILE, "");
        assert_eq!(discover(&sub), Some(ours));
        let nearer = write(&tmp.path().join("a"), SQUAWK_FILE, "");
        assert_eq!(discover(&sub), Some(nearer));
    }

    #[test]
    fn peng_lint_file_keys() {
        let tmp = tempfile::tempdir().unwrap();
        let p = write(
            tmp.path(),
            PENG_LINT_FILE,
            r#"
dialect = "postgres"
pg_version = "16"
excluded_rules = ["prefer-robust-stmts"]
included_rules = ["require-table-schema"]
excluded_paths = ["old/*.sql"]
assume_in_transaction = true
"#,
        );
        assert_eq!(kind_of(&p), Kind::PengLint);
        let l = load(&p).unwrap();
        assert_eq!(l.dialect, Some(Dialect::Postgres));
        assert_eq!(l.excluded_rules, vec!["prefer-robust-stmts"]);
        assert_eq!(l.included_rules.len(), 1);
        assert_eq!(l.excluded_paths, vec!["old/*.sql"]);
        assert_eq!(l.assume_in_transaction, Some(true));
        assert!(l.pg_version.is_some());
    }

    #[test]
    fn peng_lint_file_rejects_unknown_keys_and_rules() {
        let tmp = tempfile::tempdir().unwrap();
        let p = write(tmp.path(), PENG_LINT_FILE, "exclude_rules = []\n");
        let e = load(&p).unwrap_err();
        assert!(e.contains("exclude_rules"), "{e}");
        let p = write(
            tmp.path(),
            PENG_LINT_FILE,
            "excluded_rules = [\"no-such-rule\"]\n",
        );
        let e = load(&p).unwrap_err();
        assert!(e.contains("no-such-rule"), "{e}");
        let p = write(tmp.path(), PENG_LINT_FILE, "dialect = \"mysql\"\n");
        assert!(load(&p).is_err());
    }

    #[test]
    fn squawk_file_is_postgres_and_tolerant() {
        let tmp = tempfile::tempdir().unwrap();
        let p = write(
            tmp.path(),
            SQUAWK_FILE,
            "excluded_rules = [\"ban-drop-column\"]\n[upload_to_github]\nfail_on_violations = true\n",
        );
        assert_eq!(kind_of(&p), Kind::Squawk);
        let l = load(&p).unwrap();
        assert_eq!(l.dialect, Some(Dialect::Postgres));
        assert_eq!(l.excluded_rules, vec!["ban-drop-column"]);
    }
}
