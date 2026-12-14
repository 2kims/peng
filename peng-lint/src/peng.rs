//! Peng mode: what peng-lint knows when the files belong to a peng
//! project (`.peng/peng.yaml` at or above the current directory).
//!
//! - The dialect and migrations directory come from peng.yaml, and with no
//!   PATH the migrations directory is linted.
//! - assume_in_transaction is on: peng runs every migration in a
//!   transaction.
//! - The peng-* rules apply to files in the migrations directory. They use
//!   the engine's own code (`rs/peng-core`) where the engine has a rule,
//!   so the lint refuses exactly what `peng up` and `peng down` refuse.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use crate::config::Dialect;
use crate::lines::LineIndex;
use crate::model::{Edit, Finding, Fix, Level};
use crate::rules::{Selection, docs_url};
use crate::sqlite::lex::{self, Kind};

pub const CONFIG: &str = ".peng/peng.yaml";
pub const DEFAULT_MIGRATIONS_DIR: &str = ".peng/migrations";

#[derive(Debug, Clone)]
pub struct Project {
    pub dialect: Dialect,
    /// Absolute (root-joined) migrations directory.
    pub migrations_dir: PathBuf,
}

/// Finds the peng project at or above `start`.
pub fn discover(start: &Path) -> Result<Option<Project>, String> {
    let mut dir = Some(start);
    while let Some(d) = dir {
        let config = d.join(CONFIG);
        if config.is_file() {
            return load(d, &config).map(Some);
        }
        dir = d.parent();
    }
    Ok(None)
}

fn load(root: &Path, config: &Path) -> Result<Project, String> {
    let text = std::fs::read_to_string(config).map_err(|e| format!("{}: {e}", config.display()))?;
    let keys = top_level_scalars(&text);
    // As peng (cli/dialect_detect.go): empty means postgres.
    let dialect = match keys.get("dialect").map(String::as_str).unwrap_or("") {
        "" | "postgres" => Dialect::Postgres,
        "sqlite" => Dialect::Sqlite,
        other => {
            return Err(format!(
                "{}: unsupported dialect {other:?} (supported: \"postgres\", \"sqlite\")",
                config.display()
            ));
        }
    };
    // As peng: migrations_dir is relative to the project root, where peng runs.
    let dir = keys
        .get("migrations_dir")
        .filter(|d| !d.is_empty())
        .map_or(DEFAULT_MIGRATIONS_DIR, String::as_str);
    Ok(Project {
        dialect,
        migrations_dir: root.join(dir),
    })
}

/// The top-level `key: scalar` pairs of a YAML document. peng.yaml is
/// flat; nested mappings, lists and block scalars are skipped, and only
/// `dialect` and `migrations_dir` are read.
fn top_level_scalars(text: &str) -> BTreeMap<String, String> {
    let mut out = BTreeMap::new();
    for line in text.lines() {
        if line.starts_with([' ', '\t', '#', '-']) || line.trim().is_empty() {
            continue;
        }
        let Some((key, value)) = line.split_once(':') else {
            continue;
        };
        let value = value.trim();
        let value = if let Some(q) = value.strip_prefix('"') {
            q.split_once('"').map_or(q, |(v, _)| v).to_owned()
        } else if let Some(q) = value.strip_prefix('\'') {
            q.split_once('\'').map_or(q, |(v, _)| v).to_owned()
        } else {
            value.split(" #").next().unwrap_or("").trim().to_owned()
        };
        out.insert(key.trim().to_owned(), value);
    }
    out
}

impl Project {
    /// Whether `path` is a file directly in the migrations directory.
    pub fn owns(&self, path: &Path) -> bool {
        let (Ok(dir), Some(parent)) = (self.migrations_dir.canonicalize(), path.parent()) else {
            return false;
        };
        let parent = if parent.as_os_str().is_empty() {
            Path::new(".")
        } else {
            parent
        };
        parent.canonicalize().is_ok_and(|p| p == dir)
    }
}

struct Out<'a> {
    src: &'a str,
    index: LineIndex,
    selection: &'a Selection,
    findings: Vec<Finding>,
}

impl Out<'_> {
    fn add(&mut self, rule: &str, start: usize, end: usize, message: String, help: Option<&str>) {
        self.add_fix(rule, start, end, message, help, None);
    }

    fn add_fix(
        &mut self,
        rule: &str,
        start: usize,
        end: usize,
        message: String,
        help: Option<&str>,
        fix: Option<Fix>,
    ) {
        if !self.selection.on(rule) {
            return;
        }
        self.findings.push(Finding {
            rule: rule.to_owned(),
            level: Level::Warning,
            message,
            help: help.map(str::to_owned),
            start,
            end,
            start_pos: self.index.pos(self.src, start),
            end_pos: self.index.pos(self.src, end),
            fix,
            docs_url: docs_url(rule),
        });
    }

    /// The byte span of 1-based `line` (without its line ending).
    fn line_span(&self, line: usize) -> (usize, usize) {
        let mut at = 0;
        for (i, l) in self.src.split_inclusive('\n').enumerate() {
            if i + 1 == line {
                let text = l.trim_end_matches(['\n', '\r']);
                return (at, at + text.len());
            }
            at += l.len();
        }
        (self.src.len(), self.src.len())
    }
}

/// The peng-* findings for one migration file (`path` as found, `label`
/// as reported, `src` without a BOM).
pub fn lint_file(
    project: &Project,
    dialect: Dialect,
    path: &Path,
    label: &str,
    src: &str,
    selection: &Selection,
) -> Vec<Finding> {
    let mut out = Out {
        src,
        index: LineIndex::new(src),
        selection,
        findings: Vec::new(),
    };
    let file_name = path
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_default();
    let parsed = peng_core::parse_filename(&file_name);
    let first_line_end = src.find('\n').unwrap_or(src.len());
    let whole_first_line = (0, first_line_end.max(src.len().min(1)));

    // File names and pairs, as peng's collect() sees the directory.
    match &parsed {
        None => out.add(
            "peng-migration-files",
            whole_first_line.0,
            whole_first_line.1,
            format!("peng ignores `{file_name}`: migration files are named <version>_<name>.up.sql and .down.sql"),
            Some("Rename it (peng create makes the right names), or move it out of the migrations directory."),
        ),
        Some(m) => {
            let siblings = directory_index(&project.migrations_dir);
            let other = match m.direction {
                peng_core::Direction::Up => "down",
                peng_core::Direction::Down => "up",
            };
            let pair = format!("{}_{}.{other}.sql", m.version, m.name);
            if !siblings.iter().any(|(_, f)| *f == pair) {
                out.add(
                    "peng-migration-files",
                    whole_first_line.0,
                    whole_first_line.1,
                    format!("migration {}_{} is missing its .{other}.sql file (every migration must have both files)", m.version, m.name),
                    Some("Add the other half; a forward-only down file holds only `--` comments."),
                );
            }
            let dupes: Vec<&String> = siblings
                .iter()
                .filter(|(v, f)| *v == m.version && peng_core::parse_filename(f).is_some_and(|o| o.name != m.name))
                .map(|(_, f)| f)
                .collect();
            if let Some(d) = dupes.first() {
                out.add(
                    "peng-migration-files",
                    whole_first_line.0,
                    whole_first_line.1,
                    format!("version {} is also used by `{d}`; peng refuses duplicate versions", m.version),
                    Some("Give one of the migrations a new version (peng create)."),
                );
            }
        }
    }

    let direction = parsed.as_ref().map(|m| m.direction);
    let empty = peng_core::is_effectively_empty(src.as_bytes());
    if empty && direction == Some(peng_core::Direction::Up) {
        out.add(
            "peng-empty-migration",
            whole_first_line.0,
            whole_first_line.1,
            "this up migration has no SQL; peng up refuses it (empty_migration)".into(),
            Some("Write the migration, or delete both files if it is not needed."),
        );
    }
    if !empty && direction == Some(peng_core::Direction::Down) {
        check_down_marker(&mut out);
    }

    match dialect {
        Dialect::Sqlite => check_sqlite_directives(&mut out, label),
        Dialect::Postgres => check_postgres_directives(&mut out),
    }
    out.findings
}

/// `(version, file name)` of each migration-looking file in `dir`.
fn directory_index(dir: &Path) -> Vec<(String, String)> {
    let Ok(rd) = std::fs::read_dir(dir) else {
        return Vec::new();
    };
    rd.filter_map(Result::ok)
        .filter_map(|e| {
            let n = e.file_name().to_string_lossy().into_owned();
            peng_core::parse_filename(&n).map(|m| (m.version, n))
        })
        .collect()
}

/// A down file meant as a forward-only marker must hold only `--`
/// comments (docs/migrations.md). A block comment or `SELECT 'literal'`
/// is SQL to peng: `peng down` runs it, deletes the bookkeeping row and
/// leaves the schema as it was.
fn check_down_marker(out: &mut Out<'_>) {
    let src = out.src;
    let lexed = lex::lex(src);
    let help = Some(
        "Make the file only `--` line comments: peng down then refuses it and leaves the version applied.",
    );
    // The same words, as `--` comments. Not safe: peng down then refuses
    // the migration instead of running it, which is the point, but a
    // change in behavior.
    let as_comments = |words: Vec<String>| Fix {
        title: "Turn the file into -- comments".into(),
        edits: vec![Edit {
            start: 0,
            end: src.len(),
            text: words
                .iter()
                .flat_map(|w| w.lines())
                .map(|l| l.trim().trim_start_matches('*').trim())
                .filter(|l| !l.is_empty())
                .map(|l| format!("-- {l}\n"))
                .collect::<String>(),
        }],
        safe: false,
    };
    if lexed.statements.is_empty() {
        let (a, b) = lexed.comments.first().map_or((0, 0), |t| (t.start, t.end));
        let words = lexed
            .comments
            .iter()
            .map(|c| {
                let t = c.text(src);
                t.strip_prefix("/*")
                    .map(|x| x.strip_suffix("*/").unwrap_or(x))
                    .or_else(|| t.strip_prefix("--"))
                    .unwrap_or(t)
                    .to_owned()
            })
            .collect();
        out.add_fix(
            "peng-down-not-a-marker",
            a,
            b,
            "this down file is only a block comment, which peng runs as SQL: peng down would succeed, delete the bookkeeping row and leave the schema unchanged".into(),
            help,
            Some(as_comments(words)),
        );
        return;
    }
    // `SELECT 'irreversible';` reads as a marker but is SQL. `SELECT 1;` is
    // what peng's own messages suggest for a deliberate no-op, so a
    // statement without a string literal is not flagged.
    let marker_selects = lexed.statements.iter().all(|s| {
        s.kw(src, 0, "SELECT")
            && s.toks.len() > 1
            && s.toks[1..].iter().all(|t| {
                matches!(t.kind, Kind::String | Kind::Number)
                    || t.is_punct(src, ",")
                    || t.is_kw(src, "NULL")
            })
    }) && lexed
        .statements
        .iter()
        .any(|s| s.toks.iter().any(|t| t.kind == Kind::String));
    if marker_selects {
        let s = &lexed.statements[0];
        let mut words: Vec<String> = lexed
            .comments
            .iter()
            .map(|c| c.text(src).trim_start_matches('-').to_owned())
            .collect();
        words.extend(
            lexed
                .statements
                .iter()
                .flat_map(|s| s.toks.iter())
                .filter(|t| t.kind == Kind::String)
                .filter_map(|t| t.name(src)),
        );
        out.add_fix(
            "peng-down-not-a-marker",
            s.start,
            s.end,
            "this down file only SELECTs a string: peng down would run it, delete the bookkeeping row and leave the schema unchanged".into(),
            help,
            Some(as_comments(words)),
        );
    }
}

fn comment_lines(src: &str) -> impl Iterator<Item = (usize, &str)> {
    src.lines().enumerate().filter_map(|(i, l)| {
        let t = l.trim();
        let rest = t.strip_prefix("--")?.trim_start();
        let is_peng = rest.len() >= 5 && rest.as_bytes()[..5].eq_ignore_ascii_case(b"peng:");
        is_peng.then_some((i + 1, t))
    })
}

fn check_sqlite_directives(out: &mut Out<'_>, label: &str) {
    let src = out.src;
    if let Err(e) = peng_core::foreign_keys_directive_mode(label, src.as_bytes()) {
        let line = e.fields.line.map_or(1, |l| l as usize);
        let prefix = format!("{label}:{line}: ");
        let message = e
            .message
            .strip_prefix(&prefix)
            .unwrap_or(&e.message)
            .to_owned();
        let (a, b) = out.line_span(line);
        out.add(
            "peng-directive-invalid",
            a,
            b,
            message,
            Some("peng refuses the migration until the directive is fixed: `-- peng:foreign_keys off` or `off-strict`, on the first line."),
        );
    }
    let lines: Vec<(usize, String)> = comment_lines(src).map(|(n, t)| (n, t.to_owned())).collect();
    for (n, t) in lines {
        let is_directive = match peng_core::foreign_keys_directive_mode("x", t.as_bytes()) {
            Err(_) | Ok(peng_core::FkMode::Off | peng_core::FkMode::OffStrict) => true,
            Ok(peng_core::FkMode::On) => {
                let words: Vec<String> = t[2..]
                    .split_whitespace()
                    .map(str::to_ascii_lowercase)
                    .collect();
                words == ["peng:foreign_keys", "on"]
            }
        };
        if is_directive {
            continue;
        }
        let (a, b) = out.line_span(n);
        let about_fk = t.to_ascii_lowercase().contains("foreign_keys");
        let words: Vec<String> = t[2..]
            .split_whitespace()
            .map(str::to_ascii_lowercase)
            .collect();
        // `off strict`, written as two words: the directive meant is clear.
        let fix = (words == ["peng:foreign_keys", "off", "strict"]).then(|| Fix {
            title: "Write off-strict as one word".into(),
            edits: vec![Edit {
                start: a,
                end: b,
                text: "-- peng:foreign_keys off-strict".into(),
            }],
            safe: true,
        });
        out.add_fix(
            "peng-directive-typo",
            a,
            b,
            if about_fk {
                format!("`{t}` looks like a peng directive, but peng reads it as an ordinary comment, so the migration runs with foreign keys on")
            } else {
                format!("`{t}` looks like a peng directive, but peng has no such directive; it is an ordinary comment")
            },
            Some("The directive is `-- peng:foreign_keys off` or `-- peng:foreign_keys off-strict` (one word), on the first line."),
            fix,
        );
    }
}

fn check_postgres_directives(out: &mut Out<'_>) {
    let lines: Vec<(usize, String)> = comment_lines(out.src)
        .map(|(n, t)| (n, t.to_owned()))
        .collect();
    for (n, t) in lines {
        let (a, b) = out.line_span(n);
        out.add(
            "peng-directive-wrong-dialect",
            a,
            b,
            format!("`{t}`: peng reads -- peng: directives only in SQLite projects; in a Postgres project this is an ordinary comment"),
            Some("Remove it. Postgres migrations need no directive to change constraints."),
        );
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn project(dir: &Path, dialect: Dialect) -> Project {
        Project {
            dialect,
            migrations_dir: dir.join(".peng/migrations"),
        }
    }

    fn write(p: &Path, body: &str) {
        std::fs::create_dir_all(p.parent().unwrap()).unwrap();
        std::fs::write(p, body).unwrap();
    }

    fn rules(p: &Project, d: Dialect, file: &str, src: &str) -> Vec<String> {
        let path = p.migrations_dir.join(file);
        write(&path, src);
        lint_file(p, d, &path, file, src, &Selection::default())
            .into_iter()
            .map(|f| f.rule)
            .collect()
    }

    #[test]
    fn discover_reads_dialect_and_dir() {
        let t = tempfile::tempdir().unwrap();
        let sub = t.path().join("app/src");
        std::fs::create_dir_all(&sub).unwrap();
        assert!(discover(&sub).unwrap().is_none());
        write(
            &t.path().join("app/.peng/peng.yaml"),
            "# peng\ndialect: \"sqlite\"   \ndatabase_url: ${DB}\nmigrations_dir: db/migrations # here\nnested:\n  dialect: postgres\n",
        );
        let p = discover(&sub).unwrap().unwrap();
        assert_eq!(p.dialect, Dialect::Sqlite);
        assert_eq!(p.migrations_dir, t.path().join("app/db/migrations"));
        write(&t.path().join("app/.peng/peng.yaml"), "database_url: x\n");
        let p = discover(&sub).unwrap().unwrap();
        assert_eq!(p.dialect, Dialect::Postgres);
        assert_eq!(p.migrations_dir, t.path().join("app/.peng/migrations"));
        write(&t.path().join("app/.peng/peng.yaml"), "dialect: mysql\n");
        assert!(discover(&sub).is_err());
    }

    #[test]
    fn file_names_and_pairs() {
        let t = tempfile::tempdir().unwrap();
        let p = project(t.path(), Dialect::Sqlite);
        write(
            &p.migrations_dir.join("20260101000000_a.down.sql"),
            "-- forward only\n",
        );
        assert!(
            rules(
                &p,
                Dialect::Sqlite,
                "20260101000000_a.up.sql",
                "CREATE TABLE a (x);"
            )
            .is_empty()
        );
        assert_eq!(
            rules(
                &p,
                Dialect::Sqlite,
                "20260102000000_b.up.sql",
                "CREATE TABLE b (x);"
            ),
            ["peng-migration-files"]
        );
        assert_eq!(
            rules(
                &p,
                Dialect::Sqlite,
                "2026-01-03_c.up.sql",
                "CREATE TABLE c (x);"
            ),
            ["peng-migration-files"]
        );
        write(
            &p.migrations_dir.join("20260101000000_other.down.sql"),
            "-- x\n",
        );
        let r = rules(
            &p,
            Dialect::Sqlite,
            "20260101000000_other.up.sql",
            "CREATE TABLE o (x);",
        );
        assert_eq!(r, ["peng-migration-files"], "duplicate version");
    }

    #[test]
    fn empty_and_down_markers() {
        let t = tempfile::tempdir().unwrap();
        let p = project(t.path(), Dialect::Postgres);
        write(&p.migrations_dir.join("1_a.down.sql"), "-- x\n");
        write(&p.migrations_dir.join("2_b.up.sql"), "SELECT 1;\n");
        write(&p.migrations_dir.join("3_c.up.sql"), "SELECT 1;\n");
        write(&p.migrations_dir.join("4_d.up.sql"), "SELECT 1;\n");
        assert_eq!(
            rules(&p, Dialect::Postgres, "1_a.up.sql", "-- nothing\n\n"),
            ["peng-empty-migration"]
        );
        assert_eq!(
            rules(
                &p,
                Dialect::Postgres,
                "2_b.down.sql",
                "/* irreversible */\n"
            ),
            ["peng-down-not-a-marker"]
        );
        assert_eq!(
            rules(
                &p,
                Dialect::Postgres,
                "3_c.down.sql",
                "SELECT 'irreversible';\n"
            ),
            ["peng-down-not-a-marker"]
        );
        assert!(rules(&p, Dialect::Postgres, "4_d.down.sql", "-- forward-only\n").is_empty());
        // `SELECT 1;` is peng's own suggestion for a deliberate no-op.
        write(&p.migrations_dir.join("5_e.up.sql"), "SELECT 1;\n");
        assert!(
            rules(
                &p,
                Dialect::Postgres,
                "5_e.down.sql",
                "-- nothing to undo\nSELECT 1;\n"
            )
            .is_empty()
        );
    }

    #[test]
    fn directives() {
        let t = tempfile::tempdir().unwrap();
        let s = project(t.path(), Dialect::Sqlite);
        for f in ["1_a", "2_b", "3_c", "4_d", "5_e"] {
            write(&s.migrations_dir.join(format!("{f}.down.sql")), "-- x\n");
        }
        assert!(
            rules(
                &s,
                Dialect::Sqlite,
                "1_a.up.sql",
                "-- peng:foreign_keys off\nSELECT 1;"
            )
            .is_empty()
        );
        assert!(
            rules(
                &s,
                Dialect::Sqlite,
                "2_b.up.sql",
                "-- peng:foreign_keys on\nSELECT 1;"
            )
            .is_empty()
        );
        assert_eq!(
            rules(
                &s,
                Dialect::Sqlite,
                "3_c.up.sql",
                "-- peng:foreign_keys off strict\nSELECT 1;"
            ),
            ["peng-directive-typo"]
        );
        assert_eq!(
            rules(
                &s,
                Dialect::Sqlite,
                "4_d.up.sql",
                "SELECT 1;\n-- peng:foreign_keys off\n"
            ),
            ["peng-directive-invalid"]
        );
        assert_eq!(
            rules(
                &s,
                Dialect::Sqlite,
                "5_e.up.sql",
                "-- peng:foreign_keys maybe\nSELECT 1;"
            ),
            ["peng-directive-invalid"]
        );
        let pg = project(t.path(), Dialect::Postgres);
        write(&pg.migrations_dir.join("6_f.down.sql"), "-- x\n");
        assert_eq!(
            rules(
                &pg,
                Dialect::Postgres,
                "6_f.up.sql",
                "-- peng:foreign_keys off\nSELECT 1;"
            ),
            ["peng-directive-wrong-dialect"]
        );
    }
}
