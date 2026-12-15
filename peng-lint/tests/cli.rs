//! End-to-end tests of the peng-lint binary: exit codes, dialect and config
//! resolution, inputs, --since and reporters.

use std::io::Write;
use std::path::Path;
use std::process::{Command, Output, Stdio};

const BIN: &str = env!("CARGO_BIN_EXE_peng-lint");
const BAD: &str = "CREATE INDEX users_email_idx ON users (email);\n";
const GOOD: &str = "SELECT 1;\n";

fn cmd(dir: &Path) -> Command {
    let mut c = Command::new(BIN);
    c.current_dir(dir)
        .env_remove("GITHUB_ACTIONS")
        .env("NO_COLOR", "1")
        .stdin(Stdio::null());
    c
}

fn run(dir: &Path, args: &[&str]) -> Output {
    cmd(dir).args(args).output().unwrap()
}

fn code(o: &Output) -> i32 {
    o.status.code().unwrap()
}

fn stdout(o: &Output) -> String {
    String::from_utf8_lossy(&o.stdout).into_owned()
}

fn stderr(o: &Output) -> String {
    String::from_utf8_lossy(&o.stderr).into_owned()
}

fn write(dir: &Path, rel: &str, body: &str) {
    let p = dir.join(rel);
    std::fs::create_dir_all(p.parent().unwrap()).unwrap();
    std::fs::write(p, body).unwrap();
}

fn json(o: &Output) -> serde_json::Value {
    serde_json::from_slice(&o.stdout).unwrap_or_else(|e| panic!("{e}: {}", stdout(o)))
}

fn rules(v: &serde_json::Value) -> Vec<String> {
    v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["rule"].as_str().unwrap().to_owned())
        .collect()
}

#[test]
fn dialect_is_required_outside_a_config() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", BAD);
    let o = run(t.path(), &["m.sql"]);
    assert_eq!(code(&o), 2, "{}", stderr(&o));
    assert!(
        stderr(&o).contains("set --dialect postgres|sqlite"),
        "{}",
        stderr(&o)
    );
}

#[test]
fn exit_codes() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "bad.sql", BAD);
    write(t.path(), "good.sql", GOOD);
    let o = run(t.path(), &["--dialect", "postgres", "bad.sql"]);
    assert_eq!(code(&o), 1, "{}", stdout(&o));
    assert!(stdout(&o).contains("require-concurrent-index-creation"));
    let o = run(t.path(), &["--dialect", "postgres", "good.sql"]);
    assert_eq!(code(&o), 0, "{}", stdout(&o));
    assert!(
        stdout(&o).contains("No issues found (checked 1 file)"),
        "{}",
        stdout(&o)
    );
}

#[test]
fn squawk_config_means_postgres_and_is_honored() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "db/m.sql", BAD);
    write(
        t.path(),
        ".squawk.toml",
        "excluded_rules = [\"require-concurrent-index-creation\", \"prefer-robust-stmts\", \"require-timeout-settings\"]\n",
    );
    let sub = t.path().join("db");
    let o = run(&sub, &["m.sql"]);
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));
}

#[test]
fn peng_lint_config_and_cli_precedence() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", BAD);
    write(
        t.path(),
        ".peng-lint.toml",
        "dialect = \"postgres\"\nexcluded_rules = [\"require-concurrent-index-creation\"]\n",
    );
    let v = json(&run(t.path(), &["--reporter", "json", "m.sql"]));
    assert!(!rules(&v).contains(&"require-concurrent-index-creation".into()));
    // --exclude replaces the file's list.
    let v = json(&run(
        t.path(),
        &[
            "--reporter",
            "json",
            "--exclude",
            "prefer-robust-stmts",
            "m.sql",
        ],
    ));
    let r = rules(&v);
    assert!(
        r.contains(&"require-concurrent-index-creation".into()),
        "{r:?}"
    );
    assert!(!r.contains(&"prefer-robust-stmts".into()), "{r:?}");
}

#[test]
fn bad_config_and_sqlite_exit_2() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", GOOD);
    write(
        t.path(),
        ".peng-lint.toml",
        "dialect = \"postgres\"\nnot_a_key = 1\n",
    );
    let o = run(t.path(), &["m.sql"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("not_a_key"), "{}", stderr(&o));
    write(
        t.path(),
        ".peng-lint.toml",
        "dialect = \"sqlite\"\nsqlite_version = \"three\"\n",
    );
    let o = run(t.path(), &["m.sql"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("sqlite_version"), "{}", stderr(&o));
    write(t.path(), ".peng-lint.toml", "dialect = \"sqlite\"\n");
    let o = run(t.path(), &["m.sql"]);
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));
}

#[test]
fn unknown_rule_flag_is_a_usage_error() {
    let t = tempfile::tempdir().unwrap();
    let o = run(
        t.path(),
        &["--dialect", "postgres", "--exclude", "nope", "x.sql"],
    );
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("unknown rule"), "{}", stderr(&o));
}

#[test]
fn unmatched_and_missing_paths() {
    let t = tempfile::tempdir().unwrap();
    let o = run(t.path(), &["--dialect", "postgres", "missing/*.sql"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("no files match"), "{}", stderr(&o));
    let o = run(
        t.path(),
        &[
            "--dialect",
            "postgres",
            "--no-error-on-unmatched-pattern",
            "missing/*.sql",
        ],
    );
    assert_eq!(code(&o), 0, "{}", stderr(&o));
    let o = run(t.path(), &["--dialect", "postgres"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("no paths given"), "{}", stderr(&o));
}

#[test]
fn stdin_input() {
    let t = tempfile::tempdir().unwrap();
    for args in [
        vec!["--dialect", "postgres", "--reporter", "json", "-"],
        vec![
            "--dialect",
            "postgres",
            "--reporter",
            "json",
            "--stdin-filepath",
            "db/x.sql",
        ],
    ] {
        let mut child = cmd(t.path())
            .args(&args)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .unwrap();
        child
            .stdin
            .take()
            .unwrap()
            .write_all(BAD.as_bytes())
            .unwrap();
        let o = child.wait_with_output().unwrap();
        assert_eq!(code(&o), 1);
        let v = json(&o);
        let want = if args.contains(&"-") {
            "stdin"
        } else {
            "db/x.sql"
        };
        assert_eq!(v["violations"][0]["file"], want);
    }
}

#[test]
fn bom_is_not_a_column() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", &format!("\u{feff}{BAD}"));
    let v = json(&run(
        t.path(),
        &["--dialect", "postgres", "--reporter", "json", "m.sql"],
    ));
    let f = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .find(|f| f["rule"] == "require-concurrent-index-creation")
        .unwrap()
        .clone();
    // Lines and columns ignore the BOM; offsets are into the file on disk.
    assert_eq!(
        (
            f["line"].as_u64(),
            f["column"].as_u64(),
            f["offset"].as_u64()
        ),
        (Some(1), Some(1), Some(3))
    );
}

fn git(dir: &Path, args: &[&str]) {
    let o = Command::new("git")
        .current_dir(dir)
        .args([
            "-c",
            "user.name=t",
            "-c",
            "user.email=t@example.com",
            "-c",
            "commit.gpgsign=false",
        ])
        .args(args)
        .output()
        .unwrap();
    assert!(
        o.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&o.stderr)
    );
}

#[test]
fn since_lints_only_new_and_changed_files() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    git(d, &["init", "-q", "-b", "main"]);
    write(d, "m/001_old.sql", BAD);
    write(d, "m/002_edited.sql", GOOD);
    write(d, "m/003_deleted.sql", GOOD);
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    git(d, &["checkout", "-q", "-b", "feature"]);
    write(d, "m/004_committed.sql", BAD);
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "new"]);
    write(d, "m/002_edited.sql", BAD);
    std::fs::remove_file(d.join("m/003_deleted.sql")).unwrap();
    write(d, "m/005_untracked.sql", BAD);
    write(d, ".gitignore", "m/006_ignored.sql\n");
    write(d, "m/006_ignored.sql", BAD);

    let o = run(
        d,
        &[
            "--dialect",
            "postgres",
            "--reporter",
            "json",
            "--since",
            "main",
            "m",
        ],
    );
    let v = json(&o);
    assert_eq!(v["summary"]["files_checked"], 3, "{}", stdout(&o));
    let mut files: Vec<String> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["file"].as_str().unwrap().to_owned())
        .collect();
    files.sort();
    files.dedup();
    assert_eq!(
        files,
        [
            "m/002_edited.sql",
            "m/004_committed.sql",
            "m/005_untracked.sql"
        ]
    );

    // Nothing changed relative to HEAD's own branch point: no files, exit 0.
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "rest"]);
    let o = run(d, &["--dialect", "postgres", "--since", "HEAD", "m"]);
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));

    let o = run(d, &["--dialect", "postgres", "--since", "no-such-ref", "m"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("fetch-depth"), "{}", stderr(&o));
}

#[test]
fn github_annotations_in_actions() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", BAD);
    let o = cmd(t.path())
        .env("GITHUB_ACTIONS", "true")
        .args(["--dialect", "postgres", "m.sql"])
        .output()
        .unwrap();
    assert!(
        stdout(&o).contains("::warning file=m.sql,line=1,col=1,"),
        "{}",
        stdout(&o)
    );
    let o = cmd(t.path())
        .env("GITHUB_ACTIONS", "true")
        .env("SQUAWK_DISABLE_GITHUB_ANNOTATIONS", "1")
        .args(["--dialect", "postgres", "m.sql"])
        .output()
        .unwrap();
    assert!(!stdout(&o).contains("::warning"), "{}", stdout(&o));
    // Other reporters never get annotations mixed in.
    let o = cmd(t.path())
        .env("GITHUB_ACTIONS", "true")
        .args(["--dialect", "postgres", "--reporter", "json", "m.sql"])
        .output()
        .unwrap();
    json(&o);
}

#[test]
fn every_reporter_runs() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", BAD);
    for r in ["tty", "gcc", "json", "github", "gitlab", "sarif"] {
        let o = run(
            t.path(),
            &["--dialect", "postgres", "--reporter", r, "m.sql"],
        );
        assert_eq!(code(&o), 1, "{r}: {}", stderr(&o));
        assert!(
            stdout(&o).contains("require-concurrent-index-creation"),
            "{r}: {}",
            stdout(&o)
        );
        if matches!(r, "json" | "gitlab" | "sarif") {
            let _: serde_json::Value = serde_json::from_slice(&o.stdout).unwrap();
        }
    }
}

#[test]
fn list_rules_and_explain() {
    let t = tempfile::tempdir().unwrap();
    let o = run(t.path(), &["--list-rules"]);
    assert_eq!(code(&o), 0);
    let s = stdout(&o);
    for line in [
        "require-concurrent-index-creation  (postgres)",
        "ban-drop-table  (postgres, sqlite)",
        "prefer-strict-tables  (sqlite; opt-in)",
        "peng-down-not-a-marker  (postgres, sqlite; peng projects)",
    ] {
        assert!(s.lines().any(|l| l == line), "{line}: {s}");
    }
    let o = run(t.path(), &["--explain", "ban-drop-column"]);
    assert_eq!(code(&o), 0);
    assert!(stdout(&o).contains("https://squawkhq.com/docs/ban-drop-column"));
    let o = run(t.path(), &["--explain", "sqlite-bound-parameter"]);
    assert_eq!(code(&o), 0);
    assert!(
        stdout(&o).contains("docs/lint/rules/sqlite-bound-parameter.md"),
        "{}",
        stdout(&o)
    );
    let o = run(t.path(), &["--explain", "nope"]);
    assert_eq!(code(&o), 2);
}

#[test]
fn version_names_squawk() {
    let o = run(Path::new("."), &["--version"]);
    assert_eq!(code(&o), 0);
    assert!(stdout(&o).contains("(squawk-linter 2."), "{}", stdout(&o));
}

#[test]
fn excluding_every_file_is_an_error() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "db/m.sql", BAD);
    let o = run(
        t.path(),
        &["--dialect", "postgres", "--exclude-path", "db/*", "db"],
    );
    assert_eq!(code(&o), 2, "{}", stdout(&o));
    assert!(stderr(&o).contains("excluded"), "{}", stderr(&o));
}

#[test]
fn literal_path_with_glob_characters() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "db/[draft] x.sql", BAD);
    let o = run(t.path(), &["--dialect", "postgres", "db/[draft] x.sql"]);
    assert_eq!(code(&o), 1, "{}", stderr(&o));
}

#[test]
fn same_file_twice_is_linted_once() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "db/m.sql", BAD);
    let v = json(&run(
        t.path(),
        &[
            "--dialect",
            "postgres",
            "--reporter",
            "json",
            "db/m.sql",
            "./db/m.sql",
        ],
    ));
    assert_eq!(v["summary"]["files_checked"], 1);
}

#[test]
fn reporter_and_dialect_ignore_case() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m.sql", BAD);
    let o = run(
        t.path(),
        &["--dialect", "Postgres", "--reporter", "Json", "m.sql"],
    );
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    json(&o);
}

#[test]
fn closed_pipe_keeps_the_findings_exit_code() {
    let t = tempfile::tempdir().unwrap();
    // Enough output to overflow the pipe buffer once the reader is gone.
    write(t.path(), "m.sql", &BAD.repeat(5000));
    let mut child = cmd(t.path())
        .args(["--dialect", "postgres", "--reporter", "gcc", "m.sql"])
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    drop(child.stdout.take());
    let o = child.wait_with_output().unwrap();
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    assert!(stderr(&o).is_empty(), "{}", stderr(&o));
}

#[test]
fn since_from_outside_the_repository() {
    let t = tempfile::tempdir().unwrap();
    let repo = t.path().join("repo");
    std::fs::create_dir_all(&repo).unwrap();
    git(&repo, &["init", "-q", "-b", "main"]);
    write(&repo, "db/001.sql", GOOD);
    git(&repo, &["add", "."]);
    git(&repo, &["commit", "-q", "-m", "base"]);
    write(&repo, "db/002.sql", BAD);
    let o = run(
        t.path(),
        &[
            "--dialect",
            "postgres",
            "--reporter",
            "json",
            "--since",
            "main",
            "repo/db",
        ],
    );
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    assert_eq!(json(&o)["summary"]["files_checked"], 1);
}

#[cfg(unix)]
#[test]
fn since_includes_type_changes() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    git(d, &["init", "-q", "-b", "main"]);
    write(d, "db/001.sql", GOOD);
    write(d, "lib/new.sql", BAD);
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    std::fs::remove_file(d.join("db/001.sql")).unwrap();
    std::os::unix::fs::symlink("../lib/new.sql", d.join("db/001.sql")).unwrap();
    let o = run(
        d,
        &[
            "--dialect",
            "postgres",
            "--reporter",
            "json",
            "--since",
            "main",
            "db",
        ],
    );
    assert_eq!(code(&o), 1, "{}{}", stdout(&o), stderr(&o));
}

#[test]
fn unused_ignore_is_explained_not_listed() {
    let t = tempfile::tempdir().unwrap();
    let o = run(t.path(), &["--list-rules"]);
    assert!(
        !stdout(&o).lines().any(|l| l.starts_with("unused-ignore")),
        "{}",
        stdout(&o)
    );
    let o = run(t.path(), &["--explain", "unused-ignore"]);
    assert_eq!(code(&o), 0, "{}", stderr(&o));
    // Every listed rule can be explained and excluded.
    let listed = stdout(&run(t.path(), &["--list-rules"]));
    write(t.path(), "m.sql", GOOD);
    for line in listed.lines() {
        let rule = line.split_whitespace().next().unwrap();
        let o = run(t.path(), &["--explain", rule]);
        assert_eq!(code(&o), 0, "--explain {rule}: {}", stderr(&o));
        let o = run(
            t.path(),
            &["--dialect", "postgres", "--exclude", rule, "m.sql"],
        );
        assert_eq!(code(&o), 0, "--exclude {rule}: {}", stderr(&o));
    }
}

// ── SQLite ──────────────────────────────────────────────────────────

const SQLITE_SCHEMA: &str = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\nCREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER REFERENCES authors (id) ON DELETE CASCADE);\nCREATE INDEX books_author ON books (author_id);\n";
const SQLITE_REBUILD: &str = "CREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT);\nINSERT INTO authors_new (id) SELECT id FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_new RENAME TO authors;\n";

#[test]
fn sqlite_replays_the_directory() {
    let t = tempfile::tempdir().unwrap();
    write(t.path(), "m/001_schema.sql", SQLITE_SCHEMA);
    write(t.path(), "m/002_rebuild.sql", SQLITE_REBUILD);
    let o = run(
        t.path(),
        &["--dialect", "sqlite", "--reporter", "json", "m"],
    );
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    let v = json(&o);
    assert_eq!(rules(&v), ["sqlite-table-rebuild-with-foreign-keys-on"]);
    assert_eq!(v["violations"][0]["file"], "m/002_rebuild.sql");
    // Without replay the rebuild is still recognized from tokens (no
    // ban-drop-table), but the foreign-key hazard is not visible.
    let o = run(t.path(), &["--dialect", "sqlite", "--no-replay", "m"]);
    assert_eq!(code(&o), 0, "{}", stdout(&o));
}

#[test]
fn sqlite_since_replays_unchanged_files_as_context() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    git(d, &["init", "-q", "-b", "main"]);
    write(
        d,
        "m/001_schema.sql",
        &format!("{SQLITE_SCHEMA}DROP TABLE IF EXISTS legacy;\n"),
    );
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    write(d, "m/002_rebuild.sql", SQLITE_REBUILD);
    let o = run(
        d,
        &[
            "--dialect",
            "sqlite",
            "--reporter",
            "json",
            "--since",
            "main",
            "m",
        ],
    );
    let v = json(&o);
    // 001 is context: its DROP TABLE is not reported, but its schema is used.
    assert_eq!(v["summary"]["files_checked"], 1);
    assert_eq!(rules(&v), ["sqlite-table-rebuild-with-foreign-keys-on"]);
}

#[test]
fn sqlite_context_failure_warns() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    git(d, &["init", "-q", "-b", "main"]);
    write(d, "m/001.sql", "INSERT INTO missing VALUES (1);\n");
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    write(d, "m/002.sql", "SELECT 1;\n");
    let o = run(d, &["--dialect", "sqlite", "--since", "main", "m"]);
    assert_eq!(code(&o), 0, "{}", stdout(&o));
    assert!(
        stderr(&o).contains("m/001.sql:1: replay failed"),
        "{}",
        stderr(&o)
    );
}

// ── peng projects ───────────────────────────────────────────────────

fn peng_project(dir: &Path, yaml: &str) {
    write(dir, ".peng/peng.yaml", yaml);
    std::fs::create_dir_all(dir.join(".peng/migrations")).unwrap();
}

fn file_rules(v: &serde_json::Value) -> Vec<(String, String)> {
    let mut got: Vec<(String, String)> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| {
            let file = f["file"].as_str().unwrap();
            let base = file.rsplit('/').next().unwrap().to_owned();
            (base, f["rule"].as_str().unwrap().to_owned())
        })
        .collect();
    got.sort();
    got
}

#[test]
fn peng_sqlite_project_defaults_and_rules() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    peng_project(d, "dialect: sqlite\ndatabase_url: app.db\n");
    let m = ".peng/migrations";
    write(
        d,
        &format!("{m}/20260101000000_schema.up.sql"),
        SQLITE_SCHEMA,
    );
    write(
        d,
        &format!("{m}/20260101000000_schema.down.sql"),
        "DROP TABLE books;\nDROP TABLE authors;\n",
    );
    write(
        d,
        &format!("{m}/20260102000000_rebuild.up.sql"),
        &format!("-- peng:foreign_keys off\n{SQLITE_REBUILD}"),
    );
    write(
        d,
        &format!("{m}/20260102000000_rebuild.down.sql"),
        "-- forward only\n",
    );
    write(
        d,
        &format!("{m}/20260103000000_bad.up.sql"),
        "-- peng:foreign_keys off strict\nBEGIN;\nCREATE TABLE x (id INTEGER);\nCOMMIT;\n",
    );
    write(
        d,
        &format!("{m}/20260103000000_bad.down.sql"),
        "SELECT 'irreversible';\n",
    );
    // From a subdirectory, with no PATH: the project's migrations dir.
    let sub = d.join("src");
    std::fs::create_dir_all(&sub).unwrap();
    let o = run(&sub, &["--reporter", "json"]);
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    let v = json(&o);
    let want: Vec<(String, String)> = [
        // 20260101000000_schema.down.sql drops what its own up created:
        // not a finding.
        ("20260103000000_bad.down.sql", "peng-down-not-a-marker"),
        ("20260103000000_bad.up.sql", "peng-directive-typo"),
        (
            "20260103000000_bad.up.sql",
            "sqlite-not-allowed-in-transaction",
        ),
        (
            "20260103000000_bad.up.sql",
            "sqlite-not-allowed-in-transaction",
        ),
    ]
    .iter()
    .map(|(a, b)| ((*a).to_owned(), (*b).to_owned()))
    .collect();
    assert_eq!(file_rules(&v), want, "{}", stdout(&o));
    assert_eq!(v["summary"]["files_checked"], 6);

    // --no-peng: a plain lint, which needs a dialect.
    let o = run(d, &["--no-peng", m]);
    assert_eq!(code(&o), 2, "{}", stderr(&o));
}

#[test]
fn peng_postgres_project() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    peng_project(
        d,
        "database_url: postgres://localhost/app\nmigrations_dir: db/migrations\n",
    );
    write(
        d,
        "db/migrations/20260101000000_idx.up.sql",
        "CREATE INDEX CONCURRENTLY IF NOT EXISTS users_email ON users (email);\n",
    );
    write(
        d,
        "db/migrations/20260101000000_idx.down.sql",
        "-- peng:foreign_keys off\nDROP INDEX IF EXISTS users_email;\n",
    );
    write(d, "db/migrations/20260102000000_empty.up.sql", "-- todo\n");
    let o = run(d, &["--reporter", "json"]);
    let v = json(&o);
    let r = rules(&v);
    for want in [
        "peng-concurrently-in-transaction",
        "peng-directive-wrong-dialect",
        "peng-empty-migration",
        "peng-migration-files",
        "require-concurrent-index-deletion",
    ] {
        assert!(r.contains(&want.to_owned()), "{want}: {r:?}");
    }
    let help = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .find(|f| f["rule"] == "require-concurrent-index-deletion")
        .unwrap()["help"]
        .as_str()
        .unwrap()
        .to_owned();
    assert!(
        help.starts_with("peng runs every migration in a transaction"),
        "{help}"
    );
    // --dialect overrides peng.yaml's.
    let o = run(d, &["--dialect", "sqlite", "--reporter", "json"]);
    assert!(!rules(&json(&o)).contains(&"peng-concurrently-in-transaction".to_owned()));
}

#[test]
fn peng_mode_is_for_the_migrations_only() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    peng_project(d, "database_url: postgres://localhost/app\n");
    write(
        d,
        "other/x.sql",
        "SELECT 1;\nCREATE INDEX CONCURRENTLY i ON users (email);\n",
    );
    let v = json(&run(d, &["--reporter", "json", "other"]));
    let r = rules(&v);
    assert!(
        !r.contains(&"peng-concurrently-in-transaction".to_owned()),
        "{r:?}"
    );
    // Not in a transaction either: squawk's in-transaction rule is quiet.
    assert!(
        !r.contains(&"ban-concurrent-index-creation-in-transaction".to_owned()),
        "{r:?}"
    );
    assert!(!r.iter().any(|r| r.starts_with("peng-")), "{r:?}");
}

#[test]
fn empty_migrations_dir_is_fine() {
    let t = tempfile::tempdir().unwrap();
    peng_project(t.path(), "dialect: sqlite\ndatabase_url: app.db\n");
    let o = run(t.path(), &[]);
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));
}

#[test]
fn list_rules_into_a_closed_pipe() {
    let t = tempfile::tempdir().unwrap();
    for args in [&["--list-rules"][..], &["--explain", "ban-drop-table"][..]] {
        let mut child = cmd(t.path())
            .args(args)
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .spawn()
            .unwrap();
        drop(child.stdout.take());
        let o = child.wait_with_output().unwrap();
        assert_eq!(code(&o), 0, "{args:?}: {}", stderr(&o));
        assert!(stderr(&o).is_empty(), "{args:?}: {}", stderr(&o));
    }
}

#[test]
fn annotations_use_repository_paths_in_actions() {
    let t = tempfile::tempdir().unwrap();
    let repo = t.path();
    write(repo, "services/api/db/m.sql", BAD);
    let o = cmd(&repo.join("services/api"))
        .env("GITHUB_ACTIONS", "true")
        .env("GITHUB_WORKSPACE", repo)
        .args(["--dialect", "postgres", "--reporter", "github", "db"])
        .output()
        .unwrap();
    assert!(
        stdout(&o).contains("file=services/api/db/m.sql,"),
        "{}",
        stdout(&o)
    );
    let o = cmd(&repo.join("services/api"))
        .env("GITHUB_WORKSPACE", repo)
        .args(["--dialect", "postgres", "--reporter", "sarif", "db"])
        .output()
        .unwrap();
    assert!(
        stdout(&o).contains("\"uri\":\"services/api/db/m.sql\""),
        "{}",
        stdout(&o)
    );
    // The other reporters keep the path as given.
    let o = cmd(&repo.join("services/api"))
        .env("GITHUB_WORKSPACE", repo)
        .args(["--dialect", "postgres", "--reporter", "gcc", "db"])
        .output()
        .unwrap();
    assert!(stdout(&o).starts_with("db/m.sql:"), "{}", stdout(&o));
}

// ── sqlc projects ───────────────────────────────────────────────────

fn sqlc_project(d: &Path) {
    write(
        d,
        "sqlc.yaml",
        "version: '2'\nsql:\n  - engine: sqlite\n    schema: db/migrations\n    queries: db/queries\n  - engine: sqlite\n    schema: db/migrations\n    queries: db/files\n  - engine: sqlite\n    schema: db/catalog/schema.sql\n    queries: db/catalog/queries\n  - engine: postgresql\n    schema: pg/schema.sql\n    queries: pg/queries\n",
    );
    write(
        d,
        "db/migrations/0001_users.sql",
        "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nCREATE TABLE notes (id INTEGER PRIMARY KEY, user_id INTEGER REFERENCES users (id) ON DELETE CASCADE);\nCREATE INDEX notes_user ON notes (user_id);\n",
    );
    write(
        d,
        "db/migrations/0002_rebuild.sql",
        "-- migrate: foreign keys off\nCREATE TABLE users_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, email TEXT);\nINSERT INTO users_new (id, name) SELECT id, name FROM users;\nDROP TABLE users;\nALTER TABLE users_new RENAME TO users;\n",
    );
    write(
        d,
        "db/queries/users.sql",
        "-- name: GetUser :one\nSELECT id, name, email FROM users WHERE id = sqlc.arg(id);\n",
    );
    write(
        d,
        "db/files/users.sql",
        "-- name: CountUsers :one\nSELECT count(*) FROM users WHERE name = @name;\n",
    );
    // Describes SQLite's own tables for sqlc; cannot run.
    write(
        d,
        "db/catalog/schema.sql",
        "CREATE TABLE sqlite_master (type TEXT, name TEXT);\n",
    );
    write(
        d,
        "db/catalog/queries/catalog.sql",
        "-- name: Tables :many\nSELECT name FROM sqlite_master;\n",
    );
    write(d, "pg/schema.sql", "CREATE TABLE t (id int PRIMARY KEY);\n");
    write(
        d,
        "pg/queries/q.sql",
        "-- name: Q :one\nSELECT id FROM t WHERE id = $1;\n",
    );
}

#[test]
fn sqlc_lints_migrations_and_queries() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    sqlc_project(d);
    write(
        d,
        ".peng-lint.toml",
        "sqlc = \"sqlc.yaml\"\nassume_in_transaction = true\nforeign_keys_off_directive = \"-- migrate: foreign keys off\"\nexcluded_paths = [\"db/catalog/*\"]\n",
    );
    let o = run(d, &["--reporter", "json"]);
    let v = json(&o);
    // Clean: the rebuild is under the project's directive, every query
    // prepares, the catalog entry is excluded, and the Postgres schema
    // gets squawk's rules (a new table: only its version-dependent ones).
    let r = rules(&v);
    assert!(
        !r.iter().any(|r| r.starts_with("sqlite-")),
        "{r:?}\n{}",
        stderr(&o)
    );
    // Each migration once, though two entries share them; every query file.
    let files: Vec<&str> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .filter_map(|f| f["file"].as_str())
        .collect();
    assert!(
        !files.iter().any(|f| f.starts_with("db/catalog")),
        "{files:?}"
    );
    // 2 migrations, 2 SQLite query files, the Postgres schema. Postgres
    // queries are not checked, and not counted.
    assert_eq!(v["summary"]["files_checked"], 5, "{}", stdout(&o));
    assert!(
        stderr(&o).contains("queries are checked for SQLite schemas only"),
        "{}",
        stderr(&o)
    );

    // A migration renames a column two queries use: both are reported, at
    // their -- name: lines, though neither query file changed.
    write(
        d,
        "db/migrations/0003_rename.sql",
        "ALTER TABLE users RENAME COLUMN name TO full_name;\n",
    );
    let v = json(&run(d, &["--reporter", "json"]));
    let mut got: Vec<(String, String, u64)> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| {
            (
                f["file"].as_str().unwrap().to_owned(),
                f["rule"].as_str().unwrap().to_owned(),
                f["line"].as_u64().unwrap(),
            )
        })
        .collect();
    got.retain(|(f, _, _)| f.starts_with("db/"));
    got.sort();
    assert_eq!(
        got,
        [
            (
                "db/files/users.sql".to_owned(),
                "sqlite-query-fails".to_owned(),
                1
            ),
            (
                "db/migrations/0003_rename.sql".to_owned(),
                "renaming-column".to_owned(),
                1
            ),
            (
                "db/queries/users.sql".to_owned(),
                "sqlite-query-fails".to_owned(),
                1
            ),
        ]
    );

    // Without the directive, the rebuild is reported.
    write(
        d,
        ".peng-lint.toml",
        "sqlc = \"sqlc.yaml\"\nassume_in_transaction = true\nexcluded_paths = [\"db/catalog/*\"]\n",
    );
    std::fs::remove_file(d.join("db/migrations/0003_rename.sql")).unwrap();
    let r = rules(&json(&run(
        d,
        &["--reporter", "json", "--dialect", "sqlite"],
    )));
    assert_eq!(r, ["sqlite-table-rebuild-with-foreign-keys-on"]);

    // The catalog entry declares sqlite_master for sqlc: replay skips the
    // declaration, so the entry can be linted, and its query is checked.
    write(
        d,
        ".peng-lint.toml",
        "sqlc = \"sqlc.yaml\"\nassume_in_transaction = true\nforeign_keys_off_directive = \"-- migrate: foreign keys off\"\n",
    );
    let v = json(&run(d, &["--reporter", "json", "--dialect", "sqlite"]));
    assert_eq!(v["summary"]["violations"], 0, "{v}");
    assert_eq!(v["summary"]["files_checked"], 6, "{v}"); // + catalog schema and query
    write(
        d,
        "db/catalog/queries/catalog.sql",
        "-- name: Tables :many\nSELECT name, nope FROM sqlite_master;\n",
    );
    let v = json(&run(d, &["--reporter", "json", "--dialect", "sqlite"]));
    assert_eq!(rules(&v), ["sqlite-query-fails"], "{v}");

    // Explicit paths win over the config's sqlc.
    let o = run(
        d,
        &["--reporter", "json", "--dialect", "sqlite", "db/queries"],
    );
    assert_eq!(json(&o)["summary"]["files_checked"], 1);
}

#[test]
fn sqlc_errors() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    write(
        d,
        "sqlc.yaml",
        "version: '2'\nsql:\n  - engine: sqlite\n    schema: missing\n    queries: q\n",
    );
    let o = run(d, &["--sqlc", "sqlc.yaml"]);
    assert_eq!(code(&o), 2);
    assert!(stderr(&o).contains("does not exist"), "{}", stderr(&o));
    let o = run(d, &["--sqlc", "nope.yaml"]);
    assert_eq!(code(&o), 2);
    let o = run(d, &["--sqlc", "sqlc.yaml", "x.sql"]);
    assert_eq!(code(&o), 2, "--sqlc conflicts with paths");
}

#[test]
fn since_knows_tables_new_in_the_change() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    git(d, &["init", "-q", "-b", "main"]);
    write(
        d,
        "m/001_old.sql",
        "CREATE TABLE old (id INTEGER PRIMARY KEY, a TEXT);\n",
    );
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    git(d, &["checkout", "-q", "-b", "feature"]);
    // Two new migrations: the first creates `reports`, the second changes
    // it and `old`. Only the changes to `old`, which has shipped, count.
    write(
        d,
        "m/002_reports.sql",
        "CREATE TABLE reports (id INTEGER PRIMARY KEY, title TEXT);\n",
    );
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "reports"]);
    write(
        d,
        "m/003_changes.sql",
        "ALTER TABLE reports RENAME COLUMN title TO name;\nALTER TABLE old RENAME COLUMN a TO b;\nALTER TABLE reports ADD COLUMN n TEXT NOT NULL;\n",
    );
    let v = json(&run(
        d,
        &[
            "--dialect",
            "sqlite",
            "--reporter",
            "json",
            "--since",
            "main",
            "m",
        ],
    ));
    let got: Vec<(String, u64)> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| {
            (
                f["rule"].as_str().unwrap().to_owned(),
                f["line"].as_u64().unwrap(),
            )
        })
        .collect();
    assert_eq!(got, [("renaming-column".to_owned(), 2)], "{v}");
    // Without --since nothing is known to be new: all three are reported.
    let v = json(&run(
        d,
        &[
            "--dialect",
            "sqlite",
            "--reporter",
            "json",
            "m/003_changes.sql",
            "m/002_reports.sql",
            "m/001_old.sql",
        ],
    ));
    assert_eq!(v["summary"]["violations"], 3, "{v}");
    // A modified migration (it existed on main) is not new.
    write(
        d,
        "m/001_old.sql",
        "CREATE TABLE old (id INTEGER PRIMARY KEY, a TEXT);\nCREATE TABLE extra (id INTEGER PRIMARY KEY, x TEXT);\n",
    );
    write(
        d,
        "m/003_changes.sql",
        "ALTER TABLE extra RENAME COLUMN x TO y;\n",
    );
    let v = json(&run(
        d,
        &[
            "--dialect",
            "sqlite",
            "--reporter",
            "json",
            "--since",
            "main",
            "m",
        ],
    ));
    let rules: Vec<&str> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["rule"].as_str().unwrap())
        .collect();
    assert_eq!(rules, ["renaming-column"], "{v}");
}

// ── --fix ───────────────────────────────────────────────────────────

#[test]
fn fix_applies_the_safe_fixes() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    write(
        d,
        ".peng-lint.toml",
        "dialect = \"sqlite\"\nassume_in_transaction = true\nforeign_keys_off_directive = \"-- migrate: foreign keys off\"\n",
    );
    write(d, "m/001.sql", SQLITE_SCHEMA);
    // A rebuild with foreign keys on, transaction control, and a new
    // foreign key with no index: three safe fixes in one file.
    write(
        d,
        "m/002.sql",
        &format!(
            "\u{feff}BEGIN;\n{SQLITE_REBUILD}CREATE TABLE notes (id INTEGER PRIMARY KEY, book_id INTEGER REFERENCES books (id));\nCOMMIT;\n"
        ),
    );
    let before = rules(&json(&run(d, &["--reporter", "json", "m"])));
    for r in [
        "sqlite-table-rebuild-with-foreign-keys-on",
        "sqlite-not-allowed-in-transaction",
        "sqlite-foreign-key-without-index",
    ] {
        assert!(before.contains(&r.to_owned()), "{r}: {before:?}");
    }
    // Reached through the directory: not edited.
    let o = run(d, &["--fix", "m"]);
    assert_eq!(code(&o), 1);
    assert!(
        stderr(&o).contains("did not edit 1 file(s) with fixes"),
        "{}",
        stderr(&o)
    );
    // Named on the command line: edited.
    let o = run(
        d,
        &["--fix", "--reporter", "json", "m/001.sql", "m/002.sql"],
    );
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));
    assert!(
        stderr(&o).contains("fixed 4 finding(s) in 1 file(s)"),
        "{}",
        stderr(&o)
    );
    let fixed = std::fs::read_to_string(d.join("m/002.sql")).unwrap();
    assert_eq!(
        fixed,
        format!(
            "\u{feff}-- migrate: foreign keys off\n{SQLITE_REBUILD}CREATE TABLE notes (id INTEGER PRIMARY KEY, book_id INTEGER REFERENCES books (id));\nCREATE INDEX IF NOT EXISTS notes_book_id_idx ON notes (book_id);\n"
        )
    );
    // Nothing left to fix: a second run changes nothing.
    let o = run(d, &["--fix", "m/001.sql", "m/002.sql"]);
    assert_eq!(code(&o), 0, "{}{}", stdout(&o), stderr(&o));
    assert_eq!(std::fs::read_to_string(d.join("m/002.sql")).unwrap(), fixed);
}

#[test]
fn fix_leaves_unsafe_fixes_and_stdin() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    write(d, "m.sql", "CREATE TABLE t (id int PRIMARY KEY);\n");
    // squawk's fixes (prefer-bigint-over-int) are shown, marked unsafe, and
    // not applied.
    let v = json(&run(
        d,
        &["--dialect", "postgres", "--reporter", "json", "m.sql"],
    ));
    let f = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .find(|f| f["rule"] == "prefer-bigint-over-int")
        .unwrap()
        .clone();
    assert_eq!(f["fix"]["safe"], false);
    let o = run(d, &["--dialect", "postgres", "--fix", "m.sql"]);
    assert_eq!(code(&o), 1);
    assert_eq!(
        std::fs::read_to_string(d.join("m.sql")).unwrap(),
        "CREATE TABLE t (id int PRIMARY KEY);\n"
    );
    let o = run(d, &["--dialect", "postgres", "--fix", "-"]);
    assert_eq!(code(&o), 2);
    assert!(
        stderr(&o).contains("--fix cannot be used with stdin"),
        "{}",
        stderr(&o)
    );
}

#[test]
fn fix_in_a_peng_project_edits_only_new_migrations() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    peng_project(d, "dialect: sqlite\ndatabase_url: app.db\n");
    let m = ".peng/migrations";
    git(d, &["init", "-q", "-b", "main"]);
    write(
        d,
        &format!("{m}/20260101000000_a.up.sql"),
        "-- peng:foreign_keys off strict\nCREATE TABLE a (id INTEGER PRIMARY KEY);\n",
    );
    write(
        d,
        &format!("{m}/20260101000000_a.down.sql"),
        "-- forward only\n",
    );
    git(d, &["add", "."]);
    git(d, &["commit", "-q", "-m", "base"]);
    // A shipped migration is not edited, with a note saying why.
    let o = run(d, &["--fix"]);
    assert_eq!(code(&o), 1, "{}", stderr(&o));
    assert!(
        stderr(&o).contains("did not edit 1 file(s) with fixes"),
        "{}",
        stderr(&o)
    );
    assert!(
        std::fs::read_to_string(d.join(format!("{m}/20260101000000_a.up.sql")))
            .unwrap()
            .starts_with("-- peng:foreign_keys off strict")
    );
    // A migration added in the change is.
    write(
        d,
        &format!("{m}/20260102000000_b.up.sql"),
        "-- peng:foreign_keys off strict\nCREATE TABLE b (id INTEGER PRIMARY KEY);\n",
    );
    write(
        d,
        &format!("{m}/20260102000000_b.down.sql"),
        "SELECT 'irreversible';\n",
    );
    let o = run(d, &["--fix", "--since", "main"]);
    let up = std::fs::read_to_string(d.join(format!("{m}/20260102000000_b.up.sql"))).unwrap();
    assert!(up.starts_with("-- peng:foreign_keys off-strict\n"), "{up}");
    // The down marker's fix is unsafe: shown, not applied.
    assert_eq!(
        std::fs::read_to_string(d.join(format!("{m}/20260102000000_b.down.sql"))).unwrap(),
        "SELECT 'irreversible';\n"
    );
    assert_eq!(code(&o), 1, "{}{}", stdout(&o), stderr(&o));
    let v = json(&run(d, &["--reporter", "json", "--since", "main"]));
    let f = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .find(|f| f["rule"] == "peng-down-not-a-marker")
        .unwrap()
        .clone();
    assert_eq!(f["fix"]["safe"], false);
    assert_eq!(f["fix"]["edits"][0]["text"], "-- irreversible\n");
}

#[test]
fn fix_edits_sqlc_query_files() {
    let t = tempfile::tempdir().unwrap();
    let d = t.path();
    sqlc_project(d);
    write(
        d,
        ".peng-lint.toml",
        "sqlc = \"sqlc.yaml\"\nassume_in_transaction = true\nforeign_keys_off_directive = \"-- migrate: foreign keys off\"\nexcluded_paths = [\"db/catalog/*\"]\n",
    );
    write(
        d,
        "db/files/users.sql",
        "-- name: CountUsers :one\nSELECT count(*) FROM users WHERE name = \"bob\";\n",
    );
    let o = run(d, &["--fix"]);
    // Query files are not migrations: nothing has shipped, so the fix applies.
    assert_eq!(
        std::fs::read_to_string(d.join("db/files/users.sql")).unwrap(),
        "-- name: CountUsers :one\nSELECT count(*) FROM users WHERE name = 'bob';\n",
        "{}",
        stderr(&o)
    );
}
