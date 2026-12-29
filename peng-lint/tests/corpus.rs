//! The real-world corpus (tests/corpus/projects.toml): public projects with
//! SQLite migrations or sqlc queries, pinned to a commit and cloned at test
//! time, linted as their tools run them, and compared with the reviewed
//! findings in tests/corpus/expected/.
//!
//! Runs only with PENG_LINT_CORPUS=<cache dir> (it needs the network the
//! first time). PENG_LINT_CORPUS_BLESS=1 rewrites the expected files; review
//! the diff before committing it. The run also writes
//! <cache>/oracle-dirs, the SQLite files and directories for the grammar oracle:
//!   PENG_LINT_ORACLE_SQL="$(cat <cache>/oracle-dirs)" cargo test --bin peng-lint oracle

use std::path::{Path, PathBuf};
use std::process::Command;

use serde::Deserialize;

const BIN: &str = env!("CARGO_BIN_EXE_peng-lint");

#[derive(Deserialize)]
struct Projects {
    project: Vec<Project>,
}

#[derive(Deserialize)]
struct Project {
    name: String,
    repo: String,
    rev: String,
    #[allow(dead_code)]
    license: String,
    #[serde(default)]
    runs: Vec<Vec<String>>,
    /// A .peng-lint.toml for the runs, as the project would write it.
    config: Option<String>,
    #[serde(default)]
    sqlc_configs: Vec<String>,
    #[serde(default)]
    oracle: Vec<String>,
}

fn manifest_dir() -> &'static Path {
    Path::new(env!("CARGO_MANIFEST_DIR"))
}

fn git(args: &[&str], dir: &Path) -> Result<(), String> {
    let o = Command::new("git")
        .current_dir(dir)
        .args(args)
        .output()
        .map_err(|e| e.to_string())?;
    if o.status.success() {
        Ok(())
    } else {
        Err(format!(
            "git {args:?}: {}",
            String::from_utf8_lossy(&o.stderr)
        ))
    }
}

/// The project at its pinned commit, cloned into the cache once.
fn checkout(cache: &Path, p: &Project) -> PathBuf {
    let dir = cache.join(&p.name);
    let stamp = dir.join(".peng-lint-corpus-rev");
    if std::fs::read_to_string(&stamp).is_ok_and(|r| r == p.rev) {
        return dir;
    }
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    git(&["init", "-q"], &dir).unwrap();
    git(&["fetch", "-q", "--depth", "1", &p.repo, &p.rev], &dir)
        .unwrap_or_else(|e| panic!("{}: {e}", p.name));
    git(&["checkout", "-q", "FETCH_HEAD"], &dir).unwrap();
    std::fs::write(&stamp, &p.rev).unwrap();
    dir
}

/// `file:line rule`, from the gcc reporter's `file:line:col: level: rule …`.
fn findings(out: &str, prefix: &str) -> Vec<String> {
    out.lines()
        .filter_map(|l| {
            let (loc, rest) = l.split_once(": ")?;
            let mut parts = loc.rsplitn(3, ':');
            let (_col, line, file) = (parts.next()?, parts.next()?, parts.next()?);
            let rule = rest.split_once(": ")?.1.split_whitespace().next()?;
            Some(format!("{prefix}{file}:{line} {rule}"))
        })
        .collect()
}

fn lint(dir: &Path, args: &[String], config: Option<&Path>) -> String {
    let mut cmd = Command::new(BIN);
    cmd.current_dir(dir)
        .env_remove("GITHUB_ACTIONS")
        .args(["--no-peng", "--reporter", "gcc"]);
    if let Some(c) = config {
        cmd.arg("--config").arg(c);
    }
    let o = cmd.args(args).output().unwrap();
    assert!(
        matches!(o.status.code(), Some(0 | 1)),
        "peng-lint {args:?} in {}: {}",
        dir.display(),
        String::from_utf8_lossy(&o.stderr)
    );
    String::from_utf8_lossy(&o.stdout).into_owned()
}

/// The SQLite sqlc configs under `root` (a path with "sqlite" in it),
/// without the ones that expect sqlc to fail (a stderr file beside them).
fn sqlc_configs(root: &Path, out: &mut Vec<PathBuf>) {
    let Ok(rd) = std::fs::read_dir(root) else {
        return;
    };
    let mut entries: Vec<PathBuf> = rd.filter_map(Result::ok).map(|e| e.path()).collect();
    entries.sort();
    let expects_failure = entries.iter().any(|p| {
        p.file_name()
            .is_some_and(|n| n.to_string_lossy().starts_with("stderr"))
    });
    for p in entries {
        let name = p
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
            .unwrap_or_default();
        if p.is_dir() {
            sqlc_configs(&p, out);
        } else if !expects_failure
            && ["sqlc.yaml", "sqlc.yml", "sqlc.json"].contains(&name.as_str())
            && p.to_string_lossy().contains("sqlite")
        {
            out.push(p);
        }
    }
}

#[test]
fn real_world_corpus() {
    let Some(cache) = std::env::var_os("PENG_LINT_CORPUS").map(PathBuf::from) else {
        eprintln!("skipping: set PENG_LINT_CORPUS=<cache dir> to run the real-world corpus");
        return;
    };
    std::fs::create_dir_all(&cache).unwrap();
    let cache = cache.canonicalize().unwrap();
    let bless = std::env::var_os("PENG_LINT_CORPUS_BLESS").is_some();
    let projects: Projects = toml::from_str(
        &std::fs::read_to_string(manifest_dir().join("tests/corpus/projects.toml")).unwrap(),
    )
    .unwrap();
    let mut failures = Vec::new();
    let mut oracle_dirs = Vec::new();
    for p in &projects.project {
        let dir = checkout(&cache, p);
        oracle_dirs.extend(p.oracle.iter().map(|o| dir.join(o)));
        let config = p.config.as_ref().map(|c| {
            let path = cache.join(format!("{}.peng-lint.toml", p.name));
            std::fs::write(&path, c).unwrap();
            path
        });
        let mut got: Vec<String> = Vec::new();
        for args in &p.runs {
            got.extend(findings(&lint(&dir, args, config.as_deref()), ""));
        }
        let mut configs = Vec::new();
        for root in &p.sqlc_configs {
            sqlc_configs(&dir.join(root), &mut configs);
        }
        oracle_dirs.extend(configs.iter().map(|c| c.parent().unwrap().to_path_buf()));
        for c in &configs {
            let at = c.parent().unwrap();
            let rel = at
                .strip_prefix(&dir)
                .unwrap()
                .to_string_lossy()
                .replace('\\', "/");
            let name = c.file_name().unwrap().to_string_lossy().into_owned();
            got.extend(findings(
                &lint(at, &["--sqlc".into(), name], None),
                &format!("{rel}/"),
            ));
        }
        got.sort();
        got.dedup();
        let expected_path = manifest_dir().join(format!("tests/corpus/expected/{}.txt", p.name));
        let body = got.join("\n");
        let header = format!(
            "# peng-lint findings on {} at {}, reviewed in tests/corpus/REVIEW.md.\n",
            p.name,
            &p.rev[..12]
        );
        if bless {
            let body = if body.is_empty() {
                body
            } else {
                format!("{body}\n")
            };
            std::fs::write(&expected_path, format!("{header}{body}")).unwrap();
            continue;
        }
        let expected: Vec<String> = std::fs::read_to_string(&expected_path)
            .unwrap_or_default()
            .lines()
            .filter(|l| !l.starts_with('#') && !l.trim().is_empty())
            .map(str::to_owned)
            .collect();
        if expected != got {
            let missing: Vec<&String> = expected.iter().filter(|e| !got.contains(e)).collect();
            let extra: Vec<&String> = got.iter().filter(|g| !expected.contains(g)).collect();
            let mut msg = format!(
                "{}: {} finding(s) no longer reported, {} new:",
                p.name,
                missing.len(),
                extra.len()
            );
            for m in missing {
                msg.push_str(&format!("\n  - {m}"));
            }
            for e in extra {
                msg.push_str(&format!("\n  + {e}"));
            }
            failures.push(msg);
        }
        eprintln!(
            "{}: {} finding(s), {} sqlc config(s)",
            p.name,
            got.len(),
            configs.len()
        );
    }
    let list = std::env::join_paths(&oracle_dirs).unwrap();
    std::fs::write(cache.join("oracle-dirs"), list.to_string_lossy().as_bytes()).unwrap();
    assert!(
        failures.is_empty(),
        "findings changed; review them, and bless (PENG_LINT_CORPUS_BLESS=1) only if the change is right:\n{}",
        failures.join("\n")
    );
}
