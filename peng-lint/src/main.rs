//! peng-lint: a migration linter for Postgres and SQLite.
//!
//! Postgres findings come from squawk's linter, unchanged (see
//! postgres.rs). Exit codes: 0 no findings, 1 findings, 2 usage,
//! configuration or I/O errors.

mod config;
mod files;
mod lines;
mod model;
mod postgres;
mod report;

use std::io::{self, IsTerminal, Read, Write};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::sync::OnceLock;

use clap::{CommandFactory, FromArgMatches, Parser};
use squawk_linter::{Rule, Version};

use config::Dialect;
use model::{FileReport, Run};
use report::Reporter;

/// peng-lint's version: PENG_LINT_VERSION when the release build sets it
/// (peng's tag), else the crate version.
pub fn version() -> &'static str {
    option_env!("PENG_LINT_VERSION").unwrap_or(env!("CARGO_PKG_VERSION"))
}

fn long_version() -> &'static str {
    static V: OnceLock<String> = OnceLock::new();
    V.get_or_init(|| {
        format!(
            "{} (squawk-linter {})",
            version(),
            postgres::SQUAWK_LINTER_VERSION
        )
    })
}

/// Lint SQL migrations for Postgres and SQLite.
///
/// Postgres rules are squawk's (https://squawkhq.com/docs/rules), and
/// `.squawk.toml` and `-- squawk-ignore` comments work unchanged.
#[derive(Parser, Debug)]
#[command(name = "peng-lint")]
struct Opts {
    /// Files, directories (every *.sql under them) or glob patterns. `-`
    /// reads one file from stdin.
    #[arg(value_name = "PATH")]
    paths: Vec<String>,

    /// The SQL dialect. Required unless the config file sets it; a
    /// .squawk.toml means postgres.
    #[arg(long, value_enum, ignore_case = true)]
    dialect: Option<Dialect>,

    /// Lint only files added or changed since the merge base with GIT_REF
    /// (committed, staged, unstaged or untracked).
    #[arg(long, value_name = "GIT_REF")]
    since: Option<String>,

    /// Output format.
    #[arg(long, value_enum, ignore_case = true, default_value_t = Reporter::Tty)]
    reporter: Reporter,

    /// Rules to turn off, comma-separated. Replaces the config file's list.
    #[arg(short = 'e', long = "exclude", value_name = "RULE", value_delimiter = ',', value_parser = parse_rule)]
    excluded_rules: Option<Vec<Rule>>,

    /// Opt-in rules to turn on, comma-separated. Replaces the config file's list.
    #[arg(short = 'i', long = "include", value_name = "RULE", value_delimiter = ',', value_parser = parse_rule)]
    included_rules: Option<Vec<Rule>>,

    /// Glob of paths to skip; repeatable. Replaces the config file's list.
    #[arg(long = "exclude-path", value_name = "GLOB")]
    excluded_paths: Option<Vec<String>>,

    /// The oldest Postgres version the migrations must run on, e.g. 13 or 16.4.
    #[arg(long, value_name = "VERSION", value_parser = parse_pg_version)]
    pg_version: Option<Version>,

    /// The migration tool runs each file in a transaction.
    #[arg(long)]
    assume_in_transaction: bool,

    /// Overrides assume_in_transaction = true in the config file.
    #[arg(long, conflicts_with = "assume_in_transaction")]
    no_assume_in_transaction: bool,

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

fn parse_rule(s: &str) -> Result<Rule, String> {
    s.trim()
        .parse::<Rule>()
        .map_err(|_| format!("unknown rule {s:?} (see --list-rules)"))
}

fn parse_pg_version(s: &str) -> Result<Version, String> {
    s.parse::<Version>()
        .map_err(|e| format!("bad Postgres version {s:?}: {e}"))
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
    let loaded = match &opts.config {
        Some(p) => Some(config::load(p)?),
        None => config::discover(&cwd)
            .map(|p| config::load(&p))
            .transpose()?,
    };
    let fc = loaded.unwrap_or_default();

    let dialect = opts
        .dialect
        .or(fc.dialect)
        .ok_or("set --dialect postgres|sqlite (or `dialect` in .peng-lint.toml)")?;
    if dialect == Dialect::Sqlite {
        return Err("SQLite support is not available yet; it comes in the next release".into());
    }

    let settings = postgres::Settings {
        included_rules: opts.included_rules.unwrap_or(fc.included_rules),
        excluded_rules: opts.excluded_rules.unwrap_or(fc.excluded_rules),
        pg_version: opts.pg_version.or(fc.pg_version),
        assume_in_transaction: if opts.assume_in_transaction {
            true
        } else if opts.no_assume_in_transaction {
            false
        } else {
            fc.assume_in_transaction.unwrap_or(false)
        },
    };
    let excluded_paths = opts.excluded_paths.unwrap_or(fc.excluded_paths);
    let excluded: Vec<glob::Pattern> = excluded_paths
        .iter()
        .map(|p| glob::Pattern::new(p).map_err(|e| format!("bad exclude path {p:?}: {e}")))
        .collect::<Result<_, _>>()?;

    let stdin_only =
        opts.paths == ["-"] || (opts.paths.is_empty() && opts.stdin_filepath.is_some());
    let mut inputs: Vec<(String, String)> = Vec::new();
    if stdin_only {
        if opts.since.is_some() {
            return Err("--since cannot be used with stdin input".into());
        }
        let mut sql = String::new();
        io::stdin()
            .read_to_string(&mut sql)
            .map_err(|e| format!("stdin: {e}"))?;
        let name = opts.stdin_filepath.unwrap_or_else(|| "stdin".to_owned());
        inputs.push((name, sql));
    } else {
        if opts.paths.is_empty() {
            return Err(
                "no paths given (pass files, directories or globs; `-` reads stdin)".into(),
            );
        }
        if opts.paths.iter().any(|p| p == "-") {
            return Err("`-` (stdin) cannot be combined with other paths".into());
        }
        let mut paths =
            files::discover(&opts.paths, &excluded, opts.no_error_on_unmatched_pattern)?;
        if let Some(base) = &opts.since
            && let Some(first) = paths.first()
        {
            // Ask git from where the files are, not from the current
            // directory, which may be outside the repository.
            let anchor = match first.parent() {
                Some(d) if !d.as_os_str().is_empty() => d.to_owned(),
                _ => PathBuf::from("."),
            };
            let changed = files::changed_since(base, &anchor)?;
            paths.retain(|p| p.canonicalize().is_ok_and(|c| changed.contains(&c)));
        }
        for p in paths {
            let sql = read_sql(&p)?;
            inputs.push((display(&p), sql));
        }
    }

    let mut run = Run { files: Vec::new() };
    for (path, sql) in inputs {
        let (bom_len, source) = match sql.strip_prefix('\u{feff}') {
            Some(rest) => ('\u{feff}'.len_utf8(), rest.to_owned()),
            None => (0, sql),
        };
        let findings = postgres::lint(&source, &settings);
        run.files.push(FileReport {
            path,
            source,
            bom_len,
            findings,
        });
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

fn read_sql(p: &Path) -> Result<String, Failure> {
    let bytes = std::fs::read(p).map_err(|e| format!("{}: {e}", p.display()))?;
    String::from_utf8(bytes).map_err(|_| format!("{}: not UTF-8", p.display()).into())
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

/// The rules a user can name: squawk's internal `unused-ignore` (reported
/// for an ignore comment that names an unknown rule) has no name squawk
/// parses, so it cannot be included, excluded or explained.
fn all_rules() -> Vec<Rule> {
    let mut v: Vec<Rule> = enum_iterator::all::<Rule>()
        .filter(|r| r.to_string().parse::<Rule>().is_ok())
        .collect();
    v.sort_by_key(|r| r.to_string());
    v
}

fn list_rules() -> Result<(), Failure> {
    let mut out = io::stdout().lock();
    for r in all_rules() {
        let note = if r.is_opt_in() { "  (opt-in)" } else { "" };
        writeln!(out, "{r}{note}").map_err(|e| e.to_string())?;
    }
    Ok(())
}

fn explain(name: &str) -> Result<(), Failure> {
    if name.trim() == "unused-ignore" {
        println!(
            "unused-ignore\n  reported for a squawk-ignore or peng-lint-ignore comment that names an unknown rule\n  always on: fix or remove the rule name in the comment"
        );
        return Ok(());
    }
    let rule = parse_rule(name)?;
    let state = if rule.is_opt_in() {
        "opt-in: turn it on with --include or included_rules"
    } else {
        "on by default: turn it off with --exclude or excluded_rules"
    };
    println!(
        "{rule}\n  dialect: postgres (from squawk-linter {})\n  {state}\n  docs: {}",
        postgres::SQUAWK_LINTER_VERSION,
        postgres::docs_url(&rule.to_string())
    );
    Ok(())
}
