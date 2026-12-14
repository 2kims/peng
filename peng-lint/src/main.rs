//! peng-lint: a migration linter for Postgres and SQLite.
//!
//! Postgres findings come from squawk's linter, unchanged (postgres.rs);
//! SQLite rules are peng-lint's own (sqlite/); in a peng project the
//! peng-* rules apply too (peng.rs). Exit codes: 0 no findings, 1
//! findings, 2 usage, configuration or I/O errors.

mod config;
mod files;
mod ignore;
mod lines;
mod model;
mod peng;
mod postgres;
mod report;
mod rules;
mod sqlite;

use std::io::{self, IsTerminal, Read, Write};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::OnceLock;

use clap::{CommandFactory, FromArgMatches, Parser};
use squawk_linter::Version;

use config::Dialect;
use model::{FileReport, Finding, Run};
use report::Reporter;
use rules::Selection;

/// peng-lint's version: PENG_LINT_VERSION when the release build sets it
/// (peng's tag), else the crate version.
pub fn version() -> &'static str {
    option_env!("PENG_LINT_VERSION").unwrap_or(env!("CARGO_PKG_VERSION"))
}

fn long_version() -> &'static str {
    static V: OnceLock<String> = OnceLock::new();
    V.get_or_init(|| {
        format!(
            "{} (squawk-linter {}, SQLite {})",
            version(),
            postgres::squawk_linter_version(),
            rusqlite::version()
        )
    })
}

/// Lint SQL migrations for Postgres and SQLite.
///
/// Postgres rules are squawk's (https://squawkhq.com/docs/rules), and
/// `.squawk.toml` and `-- squawk-ignore` comments work unchanged. SQLite
/// rules are peng-lint's own. In a peng project (.peng/peng.yaml), the
/// dialect and migrations directory come from peng.yaml and the peng-*
/// rules apply.
#[derive(Parser, Debug)]
#[command(name = "peng-lint")]
struct Opts {
    /// Files, directories (every *.sql under them) or glob patterns. `-`
    /// reads one file from stdin. Default in a peng project: its
    /// migrations directory.
    #[arg(value_name = "PATH")]
    paths: Vec<String>,

    /// The SQL dialect. Default: peng.yaml's, else the config file's; a
    /// .squawk.toml means postgres.
    #[arg(long, value_enum, ignore_case = true)]
    dialect: Option<Dialect>,

    /// Lint only files added or changed since the merge base with GIT_REF
    /// (committed, staged, unstaged or untracked). SQLite replays the
    /// other files as context.
    #[arg(long, value_name = "GIT_REF")]
    since: Option<String>,

    /// Output format.
    #[arg(long, value_enum, ignore_case = true, default_value_t = Reporter::Tty)]
    reporter: Reporter,

    /// Rules to turn off, comma-separated. Replaces the config file's list.
    #[arg(short = 'e', long = "exclude", value_name = "RULE", value_delimiter = ',', value_parser = rules::validate)]
    excluded_rules: Option<Vec<String>>,

    /// Opt-in rules to turn on, comma-separated. Replaces the config file's list.
    #[arg(short = 'i', long = "include", value_name = "RULE", value_delimiter = ',', value_parser = rules::validate)]
    included_rules: Option<Vec<String>>,

    /// Glob of paths to skip; repeatable. Replaces the config file's list.
    #[arg(long = "exclude-path", value_name = "GLOB")]
    excluded_paths: Option<Vec<String>>,

    /// The oldest Postgres version the migrations must run on, e.g. 13 or 16.4.
    #[arg(long, value_name = "VERSION", value_parser = parse_pg_version)]
    pg_version: Option<Version>,

    /// The oldest SQLite version the migrations must run on, e.g. 3.31.
    #[arg(long, value_name = "VERSION", value_parser = parse_sqlite_version)]
    sqlite_version: Option<sqlite::Version>,

    /// The migration tool runs each file in a transaction (always so in a
    /// peng project).
    #[arg(long)]
    assume_in_transaction: bool,

    /// Overrides assume_in_transaction from the config file or peng mode.
    #[arg(long, conflicts_with = "assume_in_transaction")]
    no_assume_in_transaction: bool,

    /// SQLite: don't replay the migrations on a scratch database (only the
    /// token rules run).
    #[arg(long)]
    no_replay: bool,

    /// Don't use the peng project (.peng/peng.yaml) found at or above the
    /// current directory.
    #[arg(long)]
    no_peng: bool,

    /// Config file. Default: the nearest .peng-lint.toml or .squawk.toml
    /// at or above the current directory.
    #[arg(short = 'c', long = "config", value_name = "FILE")]
    config: Option<PathBuf>,

    /// The name to report for stdin input (implies reading stdin when no
    /// PATH is given).
    #[arg(long, value_name = "NAME")]
    stdin_filepath: Option<String>,

    /// Don't fail when a PATH matches no file.
    #[arg(long)]
    no_error_on_unmatched_pattern: bool,

    /// List the rules and exit.
    #[arg(long, exclusive = true)]
    list_rules: bool,

    /// Show what a rule checks and where its docs are, then exit.
    #[arg(long, value_name = "RULE", exclusive = true)]
    explain: Option<String>,
}

fn parse_pg_version(s: &str) -> Result<Version, String> {
    s.parse::<Version>()
        .map_err(|e| format!("bad Postgres version {s:?}: {e}"))
}

fn parse_sqlite_version(s: &str) -> Result<sqlite::Version, String> {
    s.parse()
}

struct Failure(String);

impl<T: Into<String>> From<T> for Failure {
    fn from(s: T) -> Self {
        Failure(s.into())
    }
}

fn main() -> ExitCode {
    let cmd = Opts::command().version(long_version());
    let opts = match Opts::from_arg_matches(&cmd.get_matches()) {
        Ok(o) => o,
        Err(e) => e.exit(),
    };
    match run(opts) {
        Ok(code) => code,
        Err(Failure(msg)) => {
            eprintln!("peng-lint: {msg}");
            ExitCode::from(2)
        }
    }
}

/// A file to lint, or to replay as context.
struct Source {
    path: Option<PathBuf>,
    label: String,
    text: String,
    bom_len: usize,
    lint: bool,
}

fn run(opts: Opts) -> Result<ExitCode, Failure> {
    if opts.list_rules {
        list_rules()?;
        return Ok(ExitCode::SUCCESS);
    }
    if let Some(name) = &opts.explain {
        explain(name)?;
        return Ok(ExitCode::SUCCESS);
    }

    let cwd = std::env::current_dir().map_err(|e| format!("current directory: {e}"))?;
    let fc = match &opts.config {
        Some(p) => config::load(p)?,
        None => config::discover(&cwd)
            .map(|p| config::load(&p))
            .transpose()?
            .unwrap_or_default(),
    };
    let project = if opts.no_peng {
        None
    } else {
        peng::discover(&cwd)?
    };

    let dialect = opts
        .dialect
        .or(project.as_ref().map(|p| p.dialect))
        .or(fc.dialect)
        .ok_or("set --dialect postgres|sqlite (or `dialect` in .peng-lint.toml)")?;
    let selection = Selection::new(
        &opts.included_rules.unwrap_or(fc.included_rules),
        &opts.excluded_rules.unwrap_or(fc.excluded_rules),
    );
    // Per file: a peng migration always runs in a transaction; other files
    // follow the flags and the config file.
    let flag_tx = if opts.assume_in_transaction {
        Some(true)
    } else if opts.no_assume_in_transaction {
        Some(false)
    } else {
        None
    };
    let config_tx = fc.assume_in_transaction.unwrap_or(false);
    let assume_tx = |peng_migration: bool| flag_tx.unwrap_or(peng_migration || config_tx);
    let excluded_paths = opts.excluded_paths.unwrap_or(fc.excluded_paths);
    let excluded: Vec<glob::Pattern> = excluded_paths
        .iter()
        .map(|p| glob::Pattern::new(p).map_err(|e| format!("bad exclude path {p:?}: {e}")))
        .collect::<Result<_, _>>()?;

    let sources = read_inputs(
        &opts.paths,
        opts.stdin_filepath,
        opts.since.as_deref(),
        &excluded,
        opts.no_error_on_unmatched_pattern,
        project.as_ref(),
        &cwd,
    )?;

    // Peng mode applies to the project's migrations, not to other files
    // linted from inside the project (seeds, queries, …).
    let is_peng: Vec<bool> = sources
        .iter()
        .map(|s| match (&project, &s.path) {
            (Some(p), Some(path)) => p.owns(path),
            _ => false,
        })
        .collect();
    let peng_findings: Vec<Vec<Finding>> = sources
        .iter()
        .zip(&is_peng)
        .map(|(s, &peng)| match (&project, &s.path) {
            (Some(p), Some(path)) if s.lint && peng => {
                peng::lint_file(p, dialect, path, &s.label, &s.text, &selection)
            }
            _ => Vec::new(),
        })
        .collect();

    let mut findings: Vec<Vec<Finding>> = match dialect {
        Dialect::Postgres => {
            let pg_version = opts.pg_version.or(fc.pg_version);
            sources
                .iter()
                .zip(peng_findings)
                .zip(&is_peng)
                .map(|((s, own), &peng)| {
                    if !s.lint {
                        return Vec::new();
                    }
                    let settings = postgres::Settings {
                        selection: selection.clone(),
                        pg_version,
                        assume_in_transaction: assume_tx(peng),
                        peng,
                    };
                    postgres::lint(&s.text, &settings, own)
                })
                .collect()
        }
        Dialect::Sqlite => {
            let settings = sqlite::Settings {
                selection: selection.clone(),
                sqlite_version: opts.sqlite_version.or(fc.sqlite_version),
                replay: !opts.no_replay,
            };
            let inputs: Vec<sqlite::Input<'_>> = sources
                .iter()
                .zip(&is_peng)
                .map(|(s, &peng)| sqlite::Input {
                    name: &s.label,
                    source: &s.text,
                    lint: s.lint,
                    assume_in_transaction: assume_tx(peng),
                    peng,
                })
                .collect();
            let mut out = sqlite::lint(&inputs, &settings, &mut |w| eprintln!("peng-lint: {w}"));
            for ((f, own), s) in out.iter_mut().zip(peng_findings).zip(&sources) {
                if !own.is_empty() {
                    f.extend(ignore::filter_sqlite(&s.text, own));
                    f.sort_by_key(|f| (f.start, f.end));
                }
            }
            out
        }
    };

    let workspace = annotation_root();
    let mut run = Run { files: Vec::new() };
    for (s, f) in sources.into_iter().zip(findings.drain(..)) {
        if s.lint {
            let repo_path = match (&workspace, &s.path) {
                (Some(root), Some(p)) => repo_relative(root, &cwd, p),
                _ => None,
            };
            run.files.push(FileReport {
                repo_path: repo_path.unwrap_or_else(|| s.label.clone()),
                path: s.label,
                source: s.text,
                bom_len: s.bom_len,
                findings: f,
            });
        }
    }

    let stdout = io::stdout();
    // no-color.org: only a non-empty NO_COLOR turns color off.
    let styled = stdout.is_terminal() && std::env::var_os("NO_COLOR").is_none_or(|v| v.is_empty());
    let github_annotations = std::env::var_os("GITHUB_ACTIONS").is_some()
        && std::env::var_os("PENG_LINT_DISABLE_GITHUB_ANNOTATIONS").is_none()
        && std::env::var_os("SQUAWK_DISABLE_GITHUB_ANNOTATIONS").is_none();
    let mut out = stdout.lock();
    let written = report::write(
        &mut out,
        opts.reporter,
        &run,
        &report::Options {
            styled,
            github_annotations,
        },
    )
    .and_then(|()| out.flush());
    match written {
        // The reader went away (`peng-lint … | head`): not an error of
        // ours; the exit code still says whether there were findings.
        Err(e) if e.kind() == io::ErrorKind::BrokenPipe => {}
        Err(e) => return Err(format!("writing the report: {e}").into()),
        Ok(()) => {}
    }

    Ok(if run.total_findings() == 0 {
        ExitCode::SUCCESS
    } else {
        ExitCode::FAILURE
    })
}

/// Reads stdin or the files the paths name. With `since`, files not
/// changed are kept as context (`lint: false`), for SQLite replay.
fn read_inputs(
    paths: &[String],
    stdin_filepath: Option<String>,
    since: Option<&str>,
    excluded: &[glob::Pattern],
    allow_unmatched: bool,
    project: Option<&peng::Project>,
    cwd: &Path,
) -> Result<Vec<Source>, Failure> {
    let stdin_only = paths == ["-"] || (paths.is_empty() && stdin_filepath.is_some());
    if stdin_only {
        if since.is_some() {
            return Err("--since cannot be used with stdin input".into());
        }
        let mut sql = String::new();
        io::stdin()
            .read_to_string(&mut sql)
            .map_err(|e| format!("stdin: {e}"))?;
        let (bom_len, text) = strip_bom(sql);
        return Ok(vec![Source {
            path: None,
            label: stdin_filepath.unwrap_or_else(|| "stdin".to_owned()),
            text,
            bom_len,
            lint: true,
        }]);
    }
    if paths.iter().any(|p| p == "-") {
        return Err("`-` (stdin) cannot be combined with other paths".into());
    }
    let defaulted;
    // An empty migrations directory is a project with no migrations yet,
    // as peng sees it, not a mistyped path.
    let from_project = paths.is_empty();
    let paths = if paths.is_empty() {
        let Some(p) = project else {
            return Err(
                "no paths given (pass files, directories or globs; `-` reads stdin)".into(),
            );
        };
        let dir = p
            .migrations_dir
            .strip_prefix(cwd)
            .map_or(p.migrations_dir.clone(), Path::to_path_buf);
        let dir = if dir.as_os_str().is_empty() {
            PathBuf::from(".")
        } else {
            dir
        };
        if !dir.is_dir() {
            return Err(format!(
                "the peng project's migrations directory {} does not exist",
                dir.display()
            )
            .into());
        }
        defaulted = vec![dir.to_string_lossy().into_owned()];
        &defaulted
    } else {
        paths
    };
    let found = files::discover(paths, excluded, allow_unmatched || from_project)?;
    let changed = match (since, found.first()) {
        (Some(base), Some(first)) => {
            // Ask git from where the files are, not from the current
            // directory, which may be outside the repository.
            let anchor = match first.parent() {
                Some(d) if !d.as_os_str().is_empty() => d.to_owned(),
                _ => PathBuf::from("."),
            };
            Some(files::changed_since(base, &anchor)?)
        }
        _ => None,
    };
    let mut out = Vec::with_capacity(found.len());
    for p in found {
        let lint = changed
            .as_ref()
            .is_none_or(|c| p.canonicalize().is_ok_and(|abs| c.contains(&abs)));
        let bytes = std::fs::read(&p).map_err(|e| format!("{}: {e}", p.display()))?;
        let sql = String::from_utf8(bytes).map_err(|_| format!("{}: not UTF-8", p.display()))?;
        let (bom_len, text) = strip_bom(sql);
        out.push(Source {
            label: display(&p),
            path: Some(p),
            text,
            bom_len,
            lint,
        });
    }
    Ok(out)
}

/// In GitHub Actions, the repository root ($GITHUB_WORKSPACE): GitHub
/// matches annotations and SARIF results to files by their path from it.
fn annotation_root() -> Option<PathBuf> {
    let w = std::env::var_os("GITHUB_WORKSPACE")?;
    PathBuf::from(w).canonicalize().ok()
}

/// `p` relative to `root`, with forward slashes, if it is inside it.
fn repo_relative(root: &Path, cwd: &Path, p: &Path) -> Option<String> {
    let abs = cwd.join(p).canonicalize().ok()?;
    let rel = abs.strip_prefix(root).ok()?;
    Some(display(rel))
}

fn strip_bom(sql: String) -> (usize, String) {
    match sql.strip_prefix('\u{feff}') {
        Some(rest) => ('\u{feff}'.len_utf8(), rest.to_owned()),
        None => (0, sql),
    }
}

/// Paths print with forward slashes on every platform, so reports and
/// annotations are the same everywhere.
fn display(p: &Path) -> String {
    let s = p.to_string_lossy();
    if cfg!(windows) {
        s.replace('\\', "/")
    } else {
        s.into_owned()
    }
}

/// Writes to stdout; a reader that went away (`| head`) is not an error.
fn print(text: &str) -> Result<(), Failure> {
    let mut out = io::stdout().lock();
    match out.write_all(text.as_bytes()).and_then(|()| out.flush()) {
        Err(e) if e.kind() != io::ErrorKind::BrokenPipe => Err(e.to_string().into()),
        _ => Ok(()),
    }
}

fn list_rules() -> Result<(), Failure> {
    let mut out = String::new();
    for r in rules::list() {
        let mut notes = vec![r.dialects.to_owned()];
        if r.peng_only {
            notes.push("peng projects".to_owned());
        }
        if r.opt_in {
            notes.push("opt-in".to_owned());
        }
        out.push_str(&format!("{}  ({})\n", r.name, notes.join("; ")));
    }
    print(&out)
}

fn explain(name: &str) -> Result<(), Failure> {
    let name = name.trim();
    if name == "unused-ignore" {
        return print(
            "unused-ignore\n  reported for an ignore comment that names an unknown rule\n  always on: fix or remove the rule name in the comment\n",
        );
    }
    let name = rules::validate(name)?;
    let row = rules::list()
        .into_iter()
        .find(|r| r.name == name)
        .ok_or("unknown rule")?;
    let state = if row.opt_in {
        "opt-in: turn it on with --include or included_rules"
    } else {
        "on by default: turn it off with --exclude or excluded_rules"
    };
    let summary = rules::own(&name).map_or_else(
        || {
            format!(
                "squawk's rule (squawk-linter {})",
                postgres::squawk_linter_version()
            )
        },
        |r| r.summary.to_owned(),
    );
    let scope = if row.peng_only {
        "\n  applies in peng projects only"
    } else {
        ""
    };
    print(&format!(
        "{name}\n  {summary}\n  dialect: {}{scope}\n  {state}\n  docs: {}\n",
        row.dialects,
        rules::docs_url(&name)
    ))
}
