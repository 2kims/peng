//! peng-lint: a migration linter for Postgres and SQLite.
//!
//! Postgres findings come from squawk's linter, unchanged (postgres.rs);
//! SQLite rules are peng-lint's own (sqlite/); in a peng project the
//! peng-* rules apply too (peng.rs). Exit codes: 0 no findings, 1
//! findings, 2 usage, configuration or I/O errors.

mod config;
mod files;
mod fix;
mod ignore;
mod lines;
mod model;
mod peng;
mod postgres;
mod report;
mod rules;
mod sqlc;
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
    /// token rules run). sqlite-unique-index-on-existing-table still builds
    /// the schema quietly, ignoring errors, to probe the migration's writes.
    #[arg(long)]
    no_replay: bool,

    /// Don't use the peng project (.peng/peng.yaml) found at or above the
    /// current directory.
    #[arg(long)]
    no_peng: bool,

    /// Lint what an sqlc config lists: for each entry, its schema files as
    /// migrations, in the entry's dialect, and (SQLite) its queries against
    /// the schema they build. Default: `sqlc` in the config file, when no
    /// PATH is given.
    #[arg(long, value_name = "FILE", conflicts_with_all = ["paths", "stdin_filepath"])]
    sqlc: Option<PathBuf>,

    /// Config file. Default: the nearest .peng-lint.toml or .squawk.toml
    /// at or above the current directory.
    #[arg(short = 'c', long = "config", value_name = "FILE")]
    config: Option<PathBuf>,

    /// The name to report for stdin input (implies reading stdin when no
    /// PATH is given).
    #[arg(long, value_name = "NAME")]
    stdin_filepath: Option<String>,

    /// Apply the safe fixes, then report what is left. Only files added in
    /// the change (--since) or named on the command line are edited: a
    /// migration that has already run is not run again, so editing it
    /// changes nothing in the databases that ran it.
    #[arg(long)]
    fix: bool,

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
    /// Added since `--since` (or untracked): its migrations have not shipped.
    new: bool,
    /// Named on the command line as a file (not reached through a
    /// directory, a glob or sqlc.yaml): `--fix` may edit it.
    explicit: bool,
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
    let excluded_paths = opts.excluded_paths.unwrap_or(fc.excluded_paths);
    let excluded: Vec<glob::Pattern> = excluded_paths
        .iter()
        .map(|p| glob::Pattern::new(p).map_err(|e| format!("bad exclude path {p:?}: {e}")))
        .collect::<Result<_, _>>()?;

    let ctx = Ctx {
        selection,
        project,
        flag_tx,
        config_tx,
        pg_version: opts.pg_version.or(fc.pg_version),
        sqlite: sqlite::Settings {
            selection: Selection::default(), // set below
            sqlite_version: opts.sqlite_version.or(fc.sqlite_version),
            replay: !opts.no_replay,
            foreign_keys_off_directive: fc.foreign_keys_off_directive.clone(),
            foreign_keys_off: fc.foreign_keys_off,
        },
    };
    let ctx = Ctx {
        sqlite: sqlite::Settings {
            selection: ctx.selection.clone(),
            ..ctx.sqlite.clone()
        },
        ..ctx
    };

    let sqlc_file =
        opts.sqlc
            .clone()
            .or(if opts.paths.is_empty() && opts.stdin_filepath.is_none() {
                fc.sqlc.clone()
            } else {
                None
            });
    if opts.fix && (opts.paths == ["-"] || (opts.paths.is_empty() && opts.stdin_filepath.is_some()))
    {
        return Err("--fix cannot be used with stdin input".into());
    }
    // Reads the files and lints them; again after --fix has edited them.
    let lint_all = || -> Result<Run, Failure> {
        let groups = match &sqlc_file {
            Some(file) => sqlc_groups(file, opts.dialect, opts.since.as_deref(), &excluded, &cwd)?,
            None => {
                let dialect = opts
                    .dialect
                    .or(ctx.project.as_ref().map(|p| p.dialect))
                    .or(fc.dialect)
                    .ok_or("set --dialect postgres|sqlite (or `dialect` in .peng-lint.toml)")?;
                let sources = read_inputs(
                    &opts.paths,
                    opts.stdin_filepath.clone(),
                    opts.since.as_deref(),
                    &excluded,
                    opts.no_error_on_unmatched_pattern,
                    ctx.project.as_ref(),
                    &cwd,
                )?;
                vec![Group {
                    dialect,
                    sources,
                    queries: Vec::new(),
                }]
            }
        };
        let workspace = annotation_root();
        let mut run = Run { files: Vec::new() };
        for group in groups {
            let (findings, query_findings) = lint_group(&ctx, &group);
            let files = group
                .sources
                .into_iter()
                .zip(findings)
                .chain(group.queries.into_iter().zip(query_findings));
            for (s, f) in files {
                if !s.lint {
                    continue;
                }
                let repo_path = match (&workspace, &s.path) {
                    (Some(root), Some(p)) => repo_relative(root, &cwd, p),
                    _ => None,
                };
                run.files.push(FileReport {
                    repo_path: repo_path.unwrap_or_else(|| s.label.clone()),
                    path: s.label,
                    file: s.path,
                    fixable: s.new || s.explicit,
                    source: s.text,
                    bom_len: s.bom_len,
                    findings: f,
                });
            }
        }
        Ok(run)
    };
    let mut run = lint_all()?;
    if opts.fix {
        let applied = fix::apply(&run)?;
        for note in &applied.notes {
            eprintln!("peng-lint: {note}");
        }
        if applied.findings > 0 {
            eprintln!(
                "peng-lint: fixed {} finding(s) in {} file(s)",
                applied.findings, applied.files
            );
            run = lint_all()?;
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

/// What the run needs to lint a group of files.
struct Ctx {
    selection: Selection,
    project: Option<peng::Project>,
    /// --assume-in-transaction (true) or --no-assume-in-transaction (false).
    flag_tx: Option<bool>,
    config_tx: bool,
    pg_version: Option<Version>,
    sqlite: sqlite::Settings,
}

impl Ctx {
    /// Per file: a peng migration always runs in a transaction; other files
    /// follow the flags and the config file.
    fn assume_tx(&self, peng_migration: bool) -> bool {
        self.flag_tx.unwrap_or(peng_migration || self.config_tx)
    }
}

/// Files linted together, in one dialect: one per run, or one per sqlc
/// entry. `queries` are checked against the schema `sources` build.
struct Group {
    dialect: Dialect,
    sources: Vec<Source>,
    queries: Vec<Source>,
}

/// Findings per source and per query file of a group.
fn lint_group(ctx: &Ctx, g: &Group) -> (Vec<Vec<Finding>>, Vec<Vec<Finding>>) {
    // Peng mode applies to the project's migrations, not to other files
    // linted from inside the project (seeds, queries, …).
    let is_peng: Vec<bool> = g
        .sources
        .iter()
        .map(|s| match (&ctx.project, &s.path) {
            (Some(p), Some(path)) => p.owns(path),
            _ => false,
        })
        .collect();
    let peng_findings: Vec<Vec<Finding>> = g
        .sources
        .iter()
        .zip(&is_peng)
        .map(|(s, &peng)| match (&ctx.project, &s.path) {
            (Some(p), Some(path)) if s.lint && peng => {
                peng::lint_file(p, g.dialect, path, &s.label, &s.text, &ctx.selection)
            }
            _ => Vec::new(),
        })
        .collect();
    match g.dialect {
        Dialect::Postgres => {
            let findings = g
                .sources
                .iter()
                .zip(peng_findings)
                .zip(&is_peng)
                .map(|((s, own), &peng)| {
                    if !s.lint {
                        return Vec::new();
                    }
                    let settings = postgres::Settings {
                        selection: ctx.selection.clone(),
                        pg_version: ctx.pg_version,
                        assume_in_transaction: ctx.assume_tx(peng),
                        peng,
                    };
                    postgres::lint(&s.text, &settings, own)
                })
                .collect();
            // sqlc_groups gives Postgres groups no queries.
            (findings, Vec::new())
        }
        Dialect::Sqlite => {
            let inputs: Vec<sqlite::Input<'_>> = g
                .sources
                .iter()
                .zip(&is_peng)
                .map(|(s, &peng)| sqlite::Input {
                    name: &s.label,
                    source: &s.text,
                    lint: s.lint,
                    assume_in_transaction: ctx.assume_tx(peng),
                    peng,
                    new_in_change: s.new,
                })
                .collect();
            let queries: Vec<sqlite::queries::QueryInput<'_>> = g
                .queries
                .iter()
                .map(|q| sqlite::queries::QueryInput { source: &q.text })
                .collect();
            let (mut out, query_findings) =
                sqlite::lint_with_queries(&inputs, &queries, &ctx.sqlite, &mut |w| {
                    eprintln!("peng-lint: {w}")
                });
            for ((f, own), s) in out.iter_mut().zip(peng_findings).zip(&g.sources) {
                if !own.is_empty() {
                    f.extend(ignore::filter_sqlite(&s.text, own));
                    f.sort_by_key(|f| (f.start, f.end));
                }
            }
            (out, query_findings)
        }
    }
}

/// One group per sqlc entry. A schema file shared by several entries is
/// linted once (the first time) and replayed as context after that; a
/// query file is checked once. An entry whose schema files are all
/// excluded (`excluded_paths`) is skipped with its queries.
fn sqlc_groups(
    file: &Path,
    only: Option<Dialect>,
    since: Option<&str>,
    excluded: &[glob::Pattern],
    cwd: &Path,
) -> Result<Vec<Group>, Failure> {
    let mut groups = Vec::new();
    let mut linted = std::collections::HashSet::new();
    let mut checked = std::collections::HashSet::new();
    for e in sqlc::load(file)? {
        let dialect = match e.engine.as_str() {
            "sqlite" => Dialect::Sqlite,
            "postgresql" => Dialect::Postgres,
            other => {
                eprintln!(
                    "peng-lint: {}: skipping an entry with engine {other:?}",
                    file.display()
                );
                continue;
            }
        };
        if only.is_some_and(|d| d != dialect) {
            continue;
        }
        let names = |paths: &[PathBuf]| -> Result<Vec<String>, Failure> {
            paths
                .iter()
                .map(|p| {
                    if p.exists() {
                        let rel = p.strip_prefix(cwd).unwrap_or(p);
                        Ok(rel.to_string_lossy().into_owned())
                    } else {
                        Err(format!("{}: {} does not exist", file.display(), p.display()).into())
                    }
                })
                .collect()
        };
        let mut sources = read_files(files::discover(&names(&e.schema)?, excluded, true)?, since)?;
        if sources.is_empty() {
            continue;
        }
        for s in &mut sources {
            let key = s.path.as_ref().and_then(|p| p.canonicalize().ok());
            if s.lint && !key.is_some_and(|k| linted.insert(k)) {
                s.lint = false;
            }
        }
        // Queries are prepared on the SQLite replay; Postgres has none.
        if dialect == Dialect::Postgres && !e.queries.is_empty() {
            eprintln!(
                "peng-lint: queries are checked for SQLite schemas only; not checking the Postgres queries in {}",
                file.display()
            );
        }
        let query_paths = if dialect == Dialect::Sqlite {
            &e.queries[..]
        } else {
            &[]
        };
        let mut queries = read_files(files::discover(&names(query_paths)?, excluded, true)?, None)?;
        queries.retain(|q| {
            q.path
                .as_ref()
                .and_then(|p| p.canonicalize().ok())
                .is_some_and(|k| checked.insert(k))
        });
        // Query files are not migrations: nothing has shipped in a way an
        // edit could break, so `--fix` may edit them like a file named on
        // the command line.
        for q in &mut queries {
            q.explicit = true;
        }
        groups.push(Group {
            dialect,
            sources,
            queries,
        });
    }
    Ok(groups)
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
            new: false,
            explicit: false,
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
    let named: Vec<PathBuf> = paths
        .iter()
        .map(Path::new)
        .filter(|p| p.is_file())
        .filter_map(|p| p.canonicalize().ok())
        .collect();
    let mut sources = read_files(found, since)?;
    for s in &mut sources {
        s.explicit = s
            .path
            .as_ref()
            .and_then(|p| p.canonicalize().ok())
            .is_some_and(|p| named.contains(&p));
    }
    Ok(sources)
}

/// Reads `found`. With `since`, files not changed since that ref are kept
/// as context (`lint: false`), for SQLite replay.
fn read_files(found: Vec<PathBuf>, since: Option<&str>) -> Result<Vec<Source>, Failure> {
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
        // Without --since every file is linted, and none is known to be new.
        let status = match &changed {
            None => Some(false),
            Some(c) => p.canonicalize().ok().and_then(|abs| c.get(&abs).copied()),
        };
        let (lint, new) = (status.is_some(), status == Some(true));
        let bytes = std::fs::read(&p).map_err(|e| format!("{}: {e}", p.display()))?;
        let sql = String::from_utf8(bytes).map_err(|_| format!("{}: not UTF-8", p.display()))?;
        let (bom_len, text) = strip_bom(sql);
        out.push(Source {
            label: display(&p),
            path: Some(p),
            text,
            bom_len,
            lint,
            new,
            explicit: false,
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
