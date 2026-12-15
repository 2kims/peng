//! The SQLite engine: peng-lint's own rules (squawk has none for SQLite).
//!
//! Files are linted in replay order. Every statement is checked from its
//! tokens, then replayed on a scratch database (replay.rs), which tells the
//! rules what the schema is and catches statements SQLite rejects. Files
//! that are only context (not changed since `--since`) are replayed but get
//! no findings.

pub mod lex;
pub mod queries;
mod replay;

use std::collections::HashSet;

use crate::ignore::{Comment, Ignores};
use crate::lines::LineIndex;
use crate::model::{Edit, Finding, Fix, Level};
use crate::rules::{Selection, docs_url};
use lex::{Kind, Statement, Token};
use replay::{Failure, FkProblem, Replay};

#[derive(Debug, Clone, Default)]
pub struct Settings {
    pub selection: Selection,
    /// The oldest SQLite the migrations must run on.
    pub sqlite_version: Option<Version>,
    pub replay: bool,
    /// A first line that the project's migration tool reads as "run this
    /// file with foreign keys off" (for example `-- migrate: foreign keys
    /// off`), as peng reads `-- peng:foreign_keys off`.
    pub foreign_keys_off_directive: Option<String>,
    /// The tool runs every migration with foreign keys off (it turns them
    /// off on the connection first): rebuilds cannot cascade.
    pub foreign_keys_off: bool,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
pub struct Version(pub u32, pub u32, pub u32);

impl std::str::FromStr for Version {
    type Err = String;
    fn from_str(s: &str) -> Result<Self, String> {
        let bad = || format!("bad SQLite version {s:?} (want e.g. 3.35 or 3.45.1)");
        let mut parts = s
            .trim()
            .split('.')
            .map(|p| p.parse::<u32>().map_err(|_| bad()));
        let major = parts.next().ok_or_else(bad)??;
        let minor = parts.next().transpose()?.unwrap_or(0);
        let patch = parts.next().transpose()?.unwrap_or(0);
        if parts.next().is_some() || major != 3 {
            return Err(bad());
        }
        Ok(Version(major, minor, patch))
    }
}

impl std::fmt::Display for Version {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}.{}.{}", self.0, self.1, self.2)
    }
}

#[derive(Debug)]
pub struct Input<'a> {
    /// Added in the change being linted (`--since`): tables it creates are
    /// new, so later files of the change may alter them freely.
    pub new_in_change: bool,
    pub name: &'a str,
    pub source: &'a str,
    /// Report findings for this file (false: replay it as context only).
    pub lint: bool,
    /// The tool runs this file in a transaction.
    pub assume_in_transaction: bool,
    /// A migration of a peng project: the engine's validator and
    /// directive apply, and replay orders it as peng does.
    pub peng: bool,
}

/// Lints `inputs`, which are in path order. Returns findings per input,
/// in input order. `warn` receives notes about replay (printed to stderr).
#[cfg(test)]
pub fn lint(
    inputs: &[Input<'_>],
    settings: &Settings,
    warn: &mut dyn FnMut(String),
) -> Vec<Vec<Finding>> {
    lint_with_queries(inputs, &[], settings, warn).0
}

/// [`lint`], then checks `queries` against the schema the inputs built.
/// Returns findings per input and per query file. Without replay (off, or
/// stopped by a failing context file), queries are not checked, with a
/// note through `warn`.
pub fn lint_with_queries(
    inputs: &[Input<'_>],
    query_files: &[queries::QueryInput<'_>],
    settings: &Settings,
    warn: &mut dyn FnMut(String),
) -> (Vec<Vec<Finding>>, Vec<Vec<Finding>>) {
    let mut out: Vec<Vec<Finding>> = inputs.iter().map(|_| Vec::new()).collect();
    // The schema without replay's findings, for the probes that need a
    // schema when replay is off (or a failing context file turned it off):
    // every statement runs, and those that fail are skipped.
    let mut shadow = settings
        .selection
        .on("sqlite-unique-index-on-existing-table")
        .then(|| Replay::new().ok())
        .flatten();
    let mut replay = if settings.replay {
        match Replay::new() {
            Ok(r) => Some(r),
            Err(e) => {
                warn(format!("{e}; linting without replay"));
                None
            }
        }
    } else {
        None
    };
    // Foreign keys the linted files add, and every table rename, in replay
    // order: checked against the final schema below.
    let mut watches: Vec<((usize, usize), usize, FkWatch)> = Vec::new();
    let mut renames: Vec<((usize, usize), String, String)> = Vec::new();
    // Tables created by files new in the change, as of the current file.
    let mut new_tables: HashSet<String> = HashSet::new();
    // The up migration just replayed: its key and the tables it created.
    type UpKey = (String, Vec<u8>, String);
    let mut last_up: Option<(UpKey, HashSet<String>)> = None;
    for (k, i) in replay_order(inputs).into_iter().enumerate() {
        let input = &inputs[i];
        // A down migration undoes its own up: the tables that up created
        // are new to it (dropping them is the point).
        let (dir, key, stem, down) = replay_key(input);
        let mut visible = new_tables.clone();
        if down == 1
            && let Some((up_key, created)) = &last_up
            && *up_key == (dir.clone(), key.clone(), stem.clone())
        {
            visible.extend(created.iter().cloned());
        }
        let mut file = FileLint::new(input, settings, &visible);
        for (range, down) in sections(input.name, input.source) {
            file.run_part(range, down, &mut replay, &mut shadow, warn);
        }
        let (findings, w, r, created, own) = file.finish();
        if let Some(created) = created {
            new_tables = created;
        }
        last_up = (down == 0).then_some(((dir, key, stem), own));
        out[i] = findings;
        watches.extend(w.into_iter().map(|w| ((k, w.start), i, w)));
        renames.extend(r.into_iter().map(|(at, from, to)| ((k, at), from, to)));
    }
    if let Some(r) = &replay {
        for (i, f) in fk_findings(r, inputs, watches, &renames, settings) {
            out[i].push(f);
        }
        for f in &mut out {
            f.sort_by_key(|f| (f.start, f.end));
        }
    }
    let query_findings = match (&replay, query_files.is_empty()) {
        (_, true) => Vec::new(),
        (Some(r), false) => query_files
            .iter()
            .map(|q| queries::check(r, q, &settings.selection))
            .collect(),
        (None, false) => {
            warn(
                "queries were not checked: there is no replayed schema to check them against"
                    .into(),
            );
            query_files.iter().map(|_| Vec::new()).collect()
        }
    };
    (out, query_findings)
}

/// Replay order: the order the migration tools apply files in. Within a
/// directory, peng migrations sort by version string, then name (peng's
/// `collect`); other files by the number their name starts with (as
/// golang-migrate, goose and dbmate do, so `10_b` follows `2_a`), then
/// name. `X.down.sql` comes right after `X.up.sql`, so a down file
/// replays against the schema its up file left. Directories keep path
/// order.
fn replay_order(inputs: &[Input<'_>]) -> Vec<usize> {
    let mut order: Vec<usize> = (0..inputs.len()).collect();
    order.sort_by_cached_key(|&i| replay_key(&inputs[i]));
    order
}

/// A migration file's directory, its stem (what an up and its down share)
/// and whether it is the down half: `X.up.sql`/`X.down.sql`
/// (golang-migrate, peng, sqlx), or `X/up.sql`/`X/down.sql` (Diesel), where
/// the migration is the directory.
fn migration_parts(name: &str) -> (&str, &str, u8) {
    let (dir, file) = name.rsplit_once('/').unwrap_or(("", name));
    if file == "up.sql" || file == "down.sql" {
        let (parent, stem) = dir.rsplit_once('/').unwrap_or(("", dir));
        return (parent, stem, u8::from(file == "down.sql"));
    }
    if let Some(s) = file.strip_suffix(".down.sql") {
        (dir, s, 1)
    } else {
        (dir, file.strip_suffix(".up.sql").unwrap_or(file), 0)
    }
}

fn replay_key(input: &Input<'_>) -> (String, Vec<u8>, String, u8) {
    let file = input.name.rsplit_once('/').map_or(input.name, |(_, f)| f);
    let (dir, stem, down) = migration_parts(input.name);
    if input.peng
        && let Some(m) = peng_core::parse_filename(file)
    {
        return (dir.to_owned(), m.version.into_bytes(), m.name, down);
    }
    let digits: &str = &stem[..stem.bytes().take_while(u8::is_ascii_digit).count()];
    let number = digits.trim_start_matches('0');
    // Files that start with a number sort by its value, before the others.
    let key = if digits.is_empty() {
        vec![u8::MAX]
    } else {
        let mut k = vec![u8::try_from(number.len()).unwrap_or(u8::MAX - 1)];
        k.extend_from_slice(number.as_bytes());
        k
    };
    (dir.to_owned(), key, stem[digits.len()..].to_owned(), down)
}

/// The parts of a file and whether each is a down migration: one part for
/// `*.up.sql`/`*.down.sql`/plain files; up and down sections for dbmate
/// (`-- migrate:up`, `-- migrate:down`) and goose (`-- +goose Up`,
/// `-- +goose Down`) files.
fn sections(name: &str, src: &str) -> Vec<(std::ops::Range<usize>, bool)> {
    let mut down_at = None;
    let mut at = 0;
    for line in src.split_inclusive('\n') {
        let t = line.trim();
        let lower = t.to_ascii_lowercase();
        let marker = lower.strip_prefix("--").map(str::trim_start).unwrap_or("");
        // dbmate allows options after the marker (`migrate:down transaction:false`).
        let is_marker = |m: &str| {
            marker
                .strip_prefix(m)
                .is_some_and(|rest| rest.is_empty() || rest.starts_with(char::is_whitespace))
        };
        if is_marker("migrate:down") || is_marker("+goose down") {
            down_at = Some(at);
            break;
        }
        at += line.len();
    }
    match down_at {
        Some(d) => vec![(0..d, false), (d..src.len(), true)],
        None => vec![(0..src.len(), migration_parts(name).2 == 1)],
    }
}

/// Whether the file asks its migration tool to run it outside a
/// transaction: sqlx's `-- no-transaction` (first line), goose's
/// `-- +goose NO TRANSACTION`, or dbmate's `transaction:false` on its
/// `-- migrate:up` line.
fn no_transaction_marker(src: &str) -> bool {
    let mut lines = src.lines().map(str::trim).filter(|l| !l.is_empty());
    if lines
        .clone()
        .next()
        .is_some_and(|l| l.eq_ignore_ascii_case("-- no-transaction"))
    {
        return true;
    }
    lines.any(|l| {
        let lower = l.to_ascii_lowercase();
        let Some(rest) = lower.strip_prefix("--").map(str::trim_start) else {
            return false;
        };
        rest == "+goose no transaction"
            || (rest.starts_with("migrate:up")
                && rest.split_whitespace().any(|w| w == "transaction:false"))
    })
}

/// Rules whose findings come from replay errors, by SQLite's message.
fn rule_for_error(message: &str, stmt_is_drop_column: bool) -> (&'static str, Level) {
    let m = message;
    if m.contains("syntax error")
        || m.contains("incomplete input")
        || m.contains("unrecognized token")
    {
        ("syntax-error", Level::Error)
    } else if m.contains("Cannot add a NOT NULL column with default value NULL") {
        ("sqlite-add-column-not-null-without-default", Level::Warning)
    } else if m.contains("Cannot add a PRIMARY KEY column")
        || m.contains("Cannot add a UNIQUE column")
    {
        ("sqlite-add-column-unsupported-constraint", Level::Warning)
    } else if stmt_is_drop_column
        // "cannot drop UNIQUE column", "error in index i after drop column",
        // "error in view v: …": SQLite refusing the drop, not a typo.
        && (m.contains("cannot drop")
            || m.contains("after drop column")
            || m.starts_with("error in view")
            || m.starts_with("error in trigger"))
    {
        ("sqlite-drop-column-unsupported", Level::Warning)
    } else {
        ("sqlite-statement-fails", Level::Warning)
    }
}

/// Statements replay never executes: they could touch files, or they are
/// transaction control the replay manages itself.
const NOT_REPLAYED: &[&str] = &[
    "BEGIN",
    "COMMIT",
    "END",
    "ROLLBACK",
    "SAVEPOINT",
    "RELEASE",
    "VACUUM",
    "ATTACH",
    "DETACH",
    "PRAGMA",
];

/// PRAGMAs that fail or do nothing inside a transaction (peng's
/// `rejectedPragmas`, minus the two peng refuses as policy, which peng
/// mode reports through the engine's own validator).
const TX_PRAGMAS: &[(&str, &str)] = &[
    ("foreign_keys", "it does nothing inside a transaction"),
    (
        "journal_mode",
        "the journal mode cannot be changed inside a transaction",
    ),
    (
        "synchronous",
        "the safety level cannot be changed inside a transaction",
    ),
    (
        "locking_mode",
        "the locking mode cannot be changed safely inside a transaction",
    ),
    (
        "temp_store",
        "temp_store cannot be changed inside a transaction",
    ),
    (
        "auto_vacuum",
        "it only takes effect after VACUUM, which cannot run inside a transaction",
    ),
    (
        "page_size",
        "it only takes effect after VACUUM, which cannot run inside a transaction",
    ),
];

struct FileLint<'a, 's> {
    input: &'a Input<'a>,
    settings: &'s Settings,
    src: &'a str,
    index: LineIndex,
    lexed: lex::Lexed,
    ignores: Ignores,
    assume_tx: bool,
    findings: Vec<Finding>,
    /// `ALTER TABLE … RENAME TO` in this file: (statement start,
    /// lower-cased new name). A DROP of a table that a later statement
    /// renames another table to is a rebuild.
    rename_targets: Vec<(usize, String)>,
    dropped: HashSet<String>,
    fk_off_by_directive: bool,
    fk_off_by_pragma: bool,
    replay_failed: bool,
    /// Foreign keys this file adds, to check for an index once it has
    /// replayed: tables it creates, and columns it adds.
    fk_watch: Vec<FkWatch>,
    /// `(statement start, from, to)` of each `ALTER TABLE … RENAME TO`.
    renames: Vec<(usize, String, String)>,
    /// Lower-cased tables that have never shipped: created earlier in this
    /// file, or in an earlier file new in the change.
    new_tables: HashSet<String>,
    /// The current statement alters or drops one of `new_tables`.
    on_new_table: bool,
    /// `new_tables` as the file started: what it created is the rest.
    inherited_new: HashSet<String>,
    /// The current statement renames or drops a column that has never
    /// shipped, or swaps one.
    on_new_column: bool,
    /// Rebuilds that rename the table away first: (statement start,
    /// lower-cased table, lower-cased temporary name).
    renamed_away: Vec<(usize, String, String)>,
    /// For a DROP TABLE, whether replay has the table: dropping a table
    /// that does not exist (`IF EXISTS`) changes nothing.
    drop_target_exists: Option<bool>,
    /// For a CREATE UNIQUE INDEX over columns this file added, whether it
    /// fails on rows the migration filled in itself (replay's probe).
    unique_collides: Option<bool>,
}

/// Rules about changes that break running code or existing rows: none
/// applies to a table that has never shipped (squawk exempts tables
/// created in the same file; with `--since`, peng-lint also knows which
/// files are new).
const NEW_TABLE_EXEMPT: &[&str] = &[
    "renaming-table",
    "renaming-column",
    "ban-drop-column",
    "ban-drop-table",
    "sqlite-add-column-not-null-without-default",
    "sqlite-add-column-non-constant-default",
];

/// Where a file adds foreign keys: a created table (all its keys) or an
/// added column (the keys on it), and the statement to report and fix at.
#[derive(Debug, Clone)]
struct FkWatch {
    table: String,
    column: Option<String>,
    start: usize,
    end: usize,
    stmt_end: usize,
}

impl<'a, 's> FileLint<'a, 's> {
    fn new(input: &'a Input<'a>, settings: &'s Settings, new_tables: &HashSet<String>) -> Self {
        let src = input.source;
        let index = LineIndex::new(src);
        let lexed = lex::lex(src);
        let comments: Vec<Comment<'_>> = lexed
            .comments
            .iter()
            .filter_map(|t| Comment::from_token(t.text(src), t.start))
            .collect();
        let ignores = Ignores::new(src, &index, &comments);
        // A file the tool runs outside a transaction, by the tool's own
        // marker. peng has none, and runs every file in one.
        let tool_says_no_tx = !input.peng && no_transaction_marker(src);
        let assume_tx = input.assume_in_transaction
            && !ignores.disable_assume_in_transaction
            && !tool_says_no_tx;
        let mut rename_targets = Vec::new();
        for s in &lexed.statements {
            if let Some(alter) = alter_table(src, s)
                && let AlterOp::RenameTable { to, .. } = alter.op
            {
                rename_targets.push((s.start, to.to_lowercase()));
            }
        }
        // The other rebuild: RENAME x TO y, CREATE TABLE x, copy, DROP y.
        // The rename and the drop are its steps; x keeps its name.
        let mut renamed_away = Vec::new();
        for (i, s) in lexed.statements.iter().enumerate() {
            let Some(alter) = alter_table(src, s) else {
                continue;
            };
            let AlterOp::RenameTable { to } = &alter.op else {
                continue;
            };
            let (x, y) = (alter.table.to_lowercase(), to.to_lowercase());
            let later = &lexed.statements[i + 1..];
            let recreated = later.iter().any(|l| {
                l.kw(src, 0, "CREATE")
                    && created_table(src, l).is_some_and(|t| t.to_lowercase() == x)
            });
            let dropped = later.iter().any(|l| {
                statement_table(src, l).is_some_and(|t| t.to_lowercase() == y)
                    && l.kw(src, 0, "DROP")
            });
            if recreated && dropped {
                renamed_away.push((s.start, x, y));
            }
        }
        let peng_directive = input.peng
            && matches!(
                peng_core::foreign_keys_directive_mode(input.name, src.as_bytes()),
                Ok(peng_core::FkMode::Off | peng_core::FkMode::OffStrict)
            );
        // The project's own directive, on the first non-blank line.
        let own_directive = settings
            .foreign_keys_off_directive
            .as_deref()
            .is_some_and(|d| src.lines().map(str::trim).find(|l| !l.is_empty()) == Some(d.trim()));
        let fk_off_by_directive = peng_directive || own_directive;
        Self {
            input,
            settings,
            src,
            index,
            lexed,
            ignores,
            assume_tx,
            findings: Vec::new(),
            rename_targets,
            renamed_away,
            drop_target_exists: None,
            unique_collides: None,
            dropped: HashSet::new(),
            fk_off_by_directive,
            fk_off_by_pragma: false,
            replay_failed: false,
            fk_watch: Vec::new(),
            renames: Vec::new(),
            new_tables: new_tables.clone(),
            on_new_table: false,
            inherited_new: new_tables.clone(),
            on_new_column: false,
        }
    }

    fn on(&self, rule: &str) -> bool {
        self.input.lint && self.settings.selection.on(rule)
    }

    fn add(
        &mut self,
        rule: &str,
        level: Level,
        start: usize,
        end: usize,
        message: String,
        help: Option<String>,
    ) {
        self.report(rule, level, start, end, message, help);
    }

    /// Records a finding unless its rule is off or an ignore comment
    /// covers it; returns whether it was recorded.
    fn report(
        &mut self,
        rule: &str,
        level: Level,
        start: usize,
        end: usize,
        message: String,
        help: Option<String>,
    ) -> bool {
        self.report_fix(rule, level, start, end, message, help, None)
    }

    /// [`report`](Self::report), with a fix.
    #[allow(clippy::too_many_arguments)]
    fn report_fix(
        &mut self,
        rule: &str,
        level: Level,
        start: usize,
        end: usize,
        message: String,
        help: Option<String>,
        fix: Option<Fix>,
    ) -> bool {
        if !self.input.lint || (rule != "syntax-error" && !self.settings.selection.on(rule)) {
            return false;
        }
        if self.on_new_table && NEW_TABLE_EXEMPT.contains(&rule) {
            return false;
        }
        if self.on_new_column && matches!(rule, "renaming-column" | "ban-drop-column") {
            return false;
        }
        let f = Finding {
            rule: rule.to_owned(),
            level,
            message,
            help,
            start,
            end,
            start_pos: self.index.pos(self.src, start),
            end_pos: self.index.pos(self.src, end),
            fix,
            docs_url: docs_url(rule),
        };
        if self.ignores.ignored(&f) {
            return false;
        }
        self.findings.push(f);
        true
    }

    fn warn_at(&mut self, rule: &str, toks: &[Token], message: String, help: Option<String>) {
        if let (Some(a), Some(b)) = (toks.first(), toks.last()) {
            self.add(rule, Level::Warning, a.start, b.end, message, help);
        }
    }

    fn run_part(
        &mut self,
        range: std::ops::Range<usize>,
        down: bool,
        replay: &mut Option<Replay>,
        shadow: &mut Option<Replay>,
        warn: &mut dyn FnMut(String),
    ) {
        let stmts: Vec<Statement> = self
            .lexed
            .statements
            .iter()
            .filter(|s| s.start >= range.start && s.start < range.end)
            .cloned()
            .collect();
        let saved = down && replay.as_ref().is_some_and(Replay::savepoint);
        let shadow_saved = down && shadow.as_ref().is_some_and(Replay::savepoint);
        for s in &stmts {
            self.drop_target_exists = match (
                replay.as_ref(),
                s.kw(self.src, 0, "DROP") && s.kw(self.src, 1, "TABLE"),
            ) {
                (Some(r), true) => statement_table(self.src, s).map(|t| r.table_exists(&t)),
                _ => None,
            };
            self.unique_collides = match (
                replay.as_ref().or(shadow.as_ref()),
                created_index(self.src, s),
            ) {
                (Some(r), Some((table, true))) => self.probe_unique_index(r, s, &table),
                _ => None,
            };
            self.check_tokens(s);
            self.check_replay(s, replay, warn);
            if let Some(sh) = shadow.as_ref()
                && self.replayable(s, sh)
                && sh.exec(&self.src[s.start..s.end]) == Err(Failure::TooSlow)
            {
                // Quietly, like the shadow itself: the probe falls back to
                // reading the tokens.
                *shadow = None;
            }
        }
        if down {
            // Keys a down part adds are rolled back with it.
            self.fk_watch
                .retain(|w| !(range.start..range.end).contains(&w.start));
        }
        if saved && let Some(r) = replay.as_ref() {
            r.rollback_savepoint();
        }
        if shadow_saved && let Some(sh) = shadow.as_ref() {
            sh.rollback_savepoint();
        }
    }

    /// Whether replay runs `s`: not the statements it never executes, nor a
    /// declaration of one of SQLite's own tables (an sqlc schema describing
    /// sqlite_master or pragma_table_info for its queries: the table already
    /// exists, and creating it would fail or hide it).
    fn replayable(&self, s: &Statement, r: &Replay) -> bool {
        let src = self.src;
        let Some(first) = s.toks.first() else {
            return false;
        };
        let kw = first.text(src).to_ascii_uppercase();
        if NOT_REPLAYED.contains(&kw.as_str()) {
            return false;
        }
        !(kw == "CREATE" && created_table(src, s).is_some_and(|name| r.is_builtin_table(&name)))
    }

    /// The file's findings, the foreign keys it adds (none when it is
    /// context, or its replay failed), its table renames, its new tables
    /// when it is new in the change, and the tables it created.
    #[allow(clippy::type_complexity)]
    fn finish(
        mut self,
    ) -> (
        Vec<Finding>,
        Vec<FkWatch>,
        Vec<(usize, String, String)>,
        Option<HashSet<String>>,
        HashSet<String>,
    ) {
        let watches = if self.input.lint && !self.replay_failed {
            std::mem::take(&mut self.fk_watch)
        } else {
            Vec::new()
        };
        let renames = std::mem::take(&mut self.renames);
        let own: HashSet<String> = self
            .new_tables
            .difference(&self.inherited_new)
            .cloned()
            .collect();
        let new_tables = self
            .input
            .new_in_change
            .then(|| std::mem::take(&mut self.new_tables));
        let ignores = std::mem::take(&mut self.ignores);
        let mut f: Vec<Finding> = self
            .findings
            .into_iter()
            .filter(|f| !ignores.ignored(f))
            .collect();
        if self.input.lint {
            f.extend(ignores.unknown);
        }
        f.sort_by_key(|f| (f.start, f.end));
        (f, watches, renames, new_tables, own)
    }

    // ── token rules ─────────────────────────────────────────────────

    fn check_tokens(&mut self, s: &Statement) {
        let src = self.src;
        if let Some(alter) = alter_table(src, s)
            && let AlterOp::RenameTable { to } = &alter.op
        {
            self.renames
                .push((s.start, alter.table.clone(), to.clone()));
        }
        if !self.input.lint {
            self.track_pragmas(s);
            return;
        }
        for t in &s.toks {
            if t.kind == Kind::Param {
                self.add(
                    "sqlite-bound-parameter",
                    Level::Warning,
                    t.start,
                    t.end,
                    format!("`{}` is a bound parameter; migrations run with no values bound, so it is NULL", t.text(src)),
                    Some("Write the value into the SQL, or use a string literal if you meant text.".into()),
                );
            }
        }
        let Some(first) = s.toks.first() else { return };
        let kw = first.text(src).to_ascii_uppercase();
        self.on_new_table =
            statement_table(src, s).is_some_and(|t| self.new_tables.contains(&t.to_lowercase()));
        self.on_new_column = self.column_never_shipped(s);
        match kw.as_str() {
            "BEGIN" | "COMMIT" | "END" | "ROLLBACK" | "SAVEPOINT" | "RELEASE" if self.assume_tx => {
                // BEGIN, COMMIT and END only open or close the transaction
                // the tool already holds: removing them keeps the meaning.
                // ROLLBACK, SAVEPOINT and RELEASE change it.
                let fix = matches!(kw.as_str(), "BEGIN" | "COMMIT" | "END").then(|| Fix {
                    title: format!("Remove {kw}"),
                    edits: vec![delete_statement(src, s)],
                    safe: true,
                });
                self.report_fix(
                    "sqlite-not-allowed-in-transaction",
                    Level::Warning,
                    first.start,
                    first.end,
                    format!("{kw} inside a migration that already runs in a transaction"),
                    Some(if self.input.peng {
                        "peng runs every migration in its own transaction, with its bookkeeping row; remove the transaction control.".into()
                    } else {
                        "The migration tool wraps each file in a transaction; remove the transaction control.".into()
                    }),
                    fix,
                );
            }
            "VACUUM" if self.assume_tx => self.add(
                "sqlite-not-allowed-in-transaction",
                Level::Warning,
                first.start,
                first.end,
                "VACUUM cannot run inside a transaction".into(),
                Some("Run VACUUM outside the migration, during a maintenance window.".into()),
            ),
            "VACUUM" => self.add(
                "sqlite-vacuum-in-migration",
                Level::Warning,
                first.start,
                first.end,
                "VACUUM rewrites the whole database and holds an exclusive lock until it finishes"
                    .into(),
                Some("Run VACUUM outside the migration, during a maintenance window.".into()),
            ),
            "ATTACH" | "DETACH" if self.assume_tx => self.add(
                "sqlite-not-allowed-in-transaction",
                Level::Warning,
                first.start,
                first.end,
                format!("{kw} cannot run inside a transaction"),
                None,
            ),
            "PRAGMA" => self.check_pragma(s),
            "ALTER" => self.check_alter(s),
            "DROP" => self.check_drop(s),
            "CREATE" => {
                self.check_create(s);
                self.check_create_index(s);
            }
            "UPDATE" | "DELETE" | "WITH" => self.check_backfill(s),
            _ => {}
        }
        self.check_versions(s);
        if self.input.peng {
            self.check_engine_validator(s);
        }
        self.on_new_table = false;
        self.on_new_column = false;
        self.track_new_tables(s);
    }

    /// Keeps `new_tables` current after a statement: CREATE TABLE adds the
    /// table, DROP TABLE removes it, and RENAME moves it, except onto the
    /// name of a table this file dropped (a rebuild: the old rows are in
    /// it, so it is not new).
    fn track_new_tables(&mut self, s: &Statement) {
        let src = self.src;
        if s.kw(src, 0, "CREATE") {
            let mut i = 1;
            if s.kw(src, i, "TEMP") || s.kw(src, i, "TEMPORARY") {
                i += 1;
            }
            if !s.kw(src, i, "TABLE") {
                return;
            }
            i += 1;
            if s.kw(src, i, "IF") && s.kw(src, i + 1, "NOT") && s.kw(src, i + 2, "EXISTS") {
                i += 3;
            }
            if let Some((t, _)) = qualified_name(src, &s.toks, i) {
                let lower = t.to_lowercase();
                // Recreated by a rebuild: it gets the old rows.
                if !self
                    .renamed_away
                    .iter()
                    .any(|(at, x, _)| *at < s.start && *x == lower)
                {
                    self.new_tables.insert(lower);
                }
            }
        } else if s.kw(src, 0, "DROP") && s.kw(src, 1, "TABLE") {
            if let Some(t) = statement_table(src, s) {
                self.new_tables.remove(&t.to_lowercase());
            }
        } else if let Some(alter) = alter_table(src, s) {
            let table = alter.table.to_lowercase();
            match (&alter.op, alter_columns(src, s, &alter)) {
                (AlterOp::RenameTable { to }, _) => {
                    if self.new_tables.remove(&table) && !self.dropped.contains(&to.to_lowercase())
                    {
                        self.new_tables.insert(to.to_lowercase());
                    }
                }
                // A column added, or a name renamed into, in this change is
                // new: dropping or renaming it again breaks nothing.
                (AlterOp::AddColumn { .. }, (Some(c), _)) => {
                    self.new_tables.insert(column_key(&table, &c));
                }
                (AlterOp::RenameColumn, (Some(from), Some(to))) => {
                    self.new_tables.remove(&column_key(&table, &from));
                    self.new_tables.insert(column_key(&table, &to));
                }
                (AlterOp::DropColumn, (Some(c), _)) => {
                    self.new_tables.remove(&column_key(&table, &c));
                }
                _ => {}
            }
        }
    }

    /// The statement renames or drops a column that has never shipped (see
    /// `track_new_tables`), or renames a column whose name a later
    /// statement of the file adds back (a column swap: rename `c` to
    /// `c_old`, add `c`, copy, drop `c_old`; the name stays).
    fn column_never_shipped(&self, s: &Statement) -> bool {
        let src = self.src;
        let Some(alter) = alter_table(src, s) else {
            return false;
        };
        let table = alter.table.to_lowercase();
        let (Some(col), to) = alter_columns(src, s, &alter) else {
            return false;
        };
        match alter.op {
            AlterOp::DropColumn => self.new_tables.contains(&column_key(&table, &col)),
            AlterOp::RenameColumn => {
                let _ = to;
                self.new_tables.contains(&column_key(&table, &col))
                    || self.lexed.statements.iter().any(|l| {
                        l.start > s.start
                            && alter_table(src, l).is_some_and(|a| {
                                a.table.eq_ignore_ascii_case(&table)
                                    && matches!(a.op, AlterOp::AddColumn { .. })
                                    && alter_columns(src, l, &a)
                                        .0
                                        .is_some_and(|c| c.eq_ignore_ascii_case(&col))
                            })
                    })
            }
            _ => false,
        }
    }

    /// `PRAGMA foreign_keys = OFF` turns foreign keys off for the rest of
    /// the file, but only when the file does not run in a transaction:
    /// inside one the pragma does nothing.
    fn track_pragmas(&mut self, s: &Statement) {
        if self.assume_tx {
            return;
        }
        if let Some((name, value)) = pragma(self.src, s)
            && name == "foreign_keys"
            && let Some(v) = value
        {
            self.fk_off_by_pragma = matches!(v.as_str(), "off" | "0" | "false" | "no");
        }
    }

    fn check_pragma(&mut self, s: &Statement) {
        self.track_pragmas(s);
        let Some((name, value)) = pragma(self.src, s) else {
            return;
        };
        // Reading a pragma is harmless in a transaction; peng's validator
        // refuses the statement either way, so peng mode reports both.
        if !self.assume_tx || (value.is_none() && !self.input.peng) {
            return;
        }
        if let Some((_, why)) = TX_PRAGMAS.iter().find(|(n, _)| *n == name) {
            let help = if name == "foreign_keys" && self.input.peng {
                Some("Put `-- peng:foreign_keys off` on the first line instead: peng turns foreign keys off outside the transaction and checks them before commit.".into())
            } else if name == "foreign_keys" {
                Some("Turn foreign keys off outside the transaction (most tools have a per-migration option), and run PRAGMA foreign_key_check before committing.".into())
            } else {
                None
            };
            // From the name, which is where the engine reports it.
            let name_at = if s.toks.get(2).is_some_and(|t| t.is_punct(self.src, ".")) {
                3
            } else {
                1
            };
            self.warn_at(
                "sqlite-not-allowed-in-transaction",
                &s.toks[name_at.min(s.toks.len() - 1)..],
                format!("PRAGMA {name} in a migration that runs in a transaction: {why}"),
                help,
            );
        }
    }

    fn check_alter(&mut self, s: &Statement) {
        let src = self.src;
        let Some(alter) = alter_table(src, s) else {
            return;
        };
        let op_toks = &s.toks[alter.op_at..];
        match alter.op {
            AlterOp::RenameTable { to, .. } => {
                let renamed_away = self.renamed_away.iter().any(|(at, _, _)| *at == s.start);
                if !self.dropped.contains(&to.to_lowercase()) && !renamed_away {
                    self.warn_at(
                        "renaming-table",
                        op_toks,
                        format!("Renaming table `{}` to `{to}` may break existing clients.", alter.table),
                        Some("Add the new table name alongside the old one (or a view), and remove the old name once no client uses it.".into()),
                    );
                }
            }
            AlterOp::RenameColumn => self.warn_at(
                "renaming-column",
                op_toks,
                "Renaming a column may break existing clients.".into(),
                Some("Add the new column alongside the old one, backfill it, and drop the old column once no client uses it.".into()),
            ),
            AlterOp::DropColumn => self.warn_at(
                "ban-drop-column",
                op_toks,
                "Dropping a column may break existing clients.".into(),
                Some("Stop using the column in the application first; drop it in a later release.".into()),
            ),
            AlterOp::AddColumn { def_at } => {
                let def = &s.toks[def_at..];
                self.check_column_def(def, false);
                if def.iter().any(|t| t.is_kw(src, "REFERENCES"))
                    && let Some(column) = def.first().and_then(|t| t.name(src))
                {
                    self.fk_watch.push(FkWatch {
                        table: alter.table.clone(),
                        column: Some(column),
                        start: op_toks.first().map_or(s.start, |t| t.start),
                        end: op_toks.last().map_or(s.end, |t| t.end),
                        stmt_end: s.end,
                    });
                }
                // SQLite checks this only against existing rows, so the
                // empty scratch tables of replay never see it fail.
                let not_null = def
                    .windows(2)
                    .position(|w| w[0].is_kw(src, "NOT") && w[1].is_kw(src, "NULL"));
                let has_default = def.iter().any(|t| t.is_kw(src, "DEFAULT"));
                // GENERATED ALWAYS AS (…), or the short `AS (…)`; an AS inside
                // parentheses (CAST(… AS …) in a DEFAULT or CHECK) is not one.
                let generated = {
                    let mut depth = 0usize;
                    def.iter().any(|t| {
                        if t.is_punct(src, "(") {
                            depth += 1;
                        } else if t.is_punct(src, ")") {
                            depth = depth.saturating_sub(1);
                        }
                        t.is_kw(src, "GENERATED") || (depth == 0 && t.is_kw(src, "AS"))
                    })
                };
                if let Some(i) = not_null
                    && !has_default
                    && !generated
                {
                    self.warn_at(
                        "sqlite-add-column-not-null-without-default",
                        &def[i..=i + 1],
                        "ALTER TABLE … ADD COLUMN … NOT NULL with no default fails when the table has rows (\"Cannot add a NOT NULL column with default value NULL\")".into(),
                        Some("Give the column a DEFAULT, or add it nullable, backfill it, and enforce NOT NULL with a table rebuild.".into()),
                    );
                }
                if let Some(i) = def.iter().position(|t| t.is_kw(src, "DEFAULT"))
                    && let Some(v) = def.get(i + 1)
                {
                    // A parenthesized default may still be constant (`(0)`,
                    // `(-1)`, `('x')`): SQLite decides, on a table with a row.
                    let non_constant = ["CURRENT_TIME", "CURRENT_DATE", "CURRENT_TIMESTAMP"]
                        .iter()
                        .any(|k| v.is_kw(src, k))
                        || (v.is_punct(src, "(")
                            && def.get(split_parens(src, def, i + 1).1).is_some_and(|close| {
                                Replay::constant_default(&src[v.start..close.end]) != Some(true)
                            }));
                    if non_constant {
                        self.warn_at(
                            "sqlite-add-column-non-constant-default",
                            &def[i..=i + 1],
                            "ALTER TABLE … ADD COLUMN with a non-constant default fails when the table has rows (\"Cannot add a column with non-constant default\")".into(),
                            Some("Add the column with a constant default (or none), then UPDATE the existing rows; or rebuild the table.".into()),
                        );
                    }
                }
            }
            AlterOp::Other => {}
        }
    }

    fn check_drop(&mut self, s: &Statement) {
        let src = self.src;
        if !s.kw(src, 1, "TABLE") {
            return;
        }
        let mut i = 2;
        if s.kw(src, i, "IF") && s.kw(src, i + 1, "EXISTS") {
            i += 2;
        }
        let Some((table, _)) = qualified_name(src, &s.toks, i) else {
            return;
        };
        let lower = table.to_lowercase();
        self.dropped.insert(lower.clone());
        let rebuild = self
            .rename_targets
            .iter()
            .any(|(at, to)| *at > s.start && *to == lower)
            || self
                .renamed_away
                .iter()
                .any(|(at, _, y)| *at < s.start && *y == lower);
        if !rebuild && self.drop_target_exists != Some(false) {
            self.warn_at(
                "ban-drop-table",
                &s.toks,
                "Dropping a table may break existing clients.".into(),
                Some(
                    "Stop using the table in the application first; drop it in a later release."
                        .into(),
                ),
            );
        }
    }

    fn check_create(&mut self, s: &Statement) {
        let src = self.src;
        let mut i = 1;
        let temp = s.kw(src, i, "TEMP") || s.kw(src, i, "TEMPORARY");
        if temp {
            i += 1;
        }
        if !s.kw(src, i, "TABLE") {
            return;
        }
        i += 1;
        if s.kw(src, i, "IF") && s.kw(src, i + 1, "NOT") && s.kw(src, i + 2, "EXISTS") {
            i += 3;
        }
        let Some((table, next)) = qualified_name(src, &s.toks, i) else {
            return;
        };
        if !s.toks.get(next).is_some_and(|t| t.is_punct(src, "(")) {
            return; // CREATE TABLE … AS SELECT
        }
        if !temp {
            self.fk_watch.push(FkWatch {
                table: table.clone(),
                column: None,
                start: s.start,
                end: s.toks[next - 1].end,
                stmt_end: s.end,
            });
        }
        let (defs, close) = split_parens(src, &s.toks, next);
        let options = &s.toks[(close + 1).min(s.toks.len())..];
        let strict = options.iter().any(|t| t.is_kw(src, "STRICT"));
        if let Some(at) = options.iter().position(|t| t.is_kw(src, "STRICT")) {
            self.need_version(Version(3, 37, 0), "STRICT tables", &options[at..=at]);
        } else if !temp {
            self.warn_at(
                "prefer-strict-tables",
                &s.toks[..next],
                "CREATE TABLE without STRICT: SQLite stores any value in any column".into(),
                Some("Add STRICT after the closing parenthesis (SQLite 3.37+).".into()),
            );
        }
        for def in &defs {
            let Some(first) = def.first() else { continue };
            let table_constraint = ["CONSTRAINT", "PRIMARY", "UNIQUE", "CHECK", "FOREIGN"]
                .iter()
                .any(|k| first.is_kw(src, k));
            if !table_constraint {
                self.check_column_def(def, strict);
            }
        }
        let without_rowid = options
            .windows(2)
            .any(|w| w[0].is_kw(src, "WITHOUT") && w[1].is_kw(src, "ROWID"));
        if !temp && !strict && !without_rowid {
            self.check_primary_key_null(s, &table, &defs);
        }
    }

    /// `sqlite-primary-key-allows-null`: in an ordinary table (not STRICT,
    /// not WITHOUT ROWID) a PRIMARY KEY column accepts NULL, any number of
    /// times, unless it is declared NOT NULL or is the rowid (a single
    /// INTEGER PRIMARY KEY, which turns NULL into a new rowid).
    fn check_primary_key_null(&mut self, s: &Statement, table: &str, defs: &[&[Token]]) {
        let src = self.src;
        let depth0 = |def: &[Token]| -> Vec<Token> {
            let mut d = 0usize;
            let mut out = Vec::new();
            for t in def {
                if t.is_punct(src, "(") {
                    d += 1;
                } else if t.is_punct(src, ")") {
                    d = d.saturating_sub(1);
                } else if d == 0 {
                    out.push(*t);
                }
            }
            out
        };
        let has_seq = |toks: &[Token], a: &str, b: &str| {
            toks.windows(2)
                .any(|w| w[0].is_kw(src, a) && w[1].is_kw(src, b))
        };
        // Columns: name, definition, type, NOT NULL, column-level PRIMARY KEY
        // (and whether it is DESC, which keeps INTEGER from being the rowid).
        struct Col<'t> {
            name: String,
            def: &'t [Token],
            ty: String,
            not_null: bool,
            pk: Option<bool>,
        }
        let mut cols: Vec<Col<'_>> = Vec::new();
        let mut table_pk: Vec<String> = Vec::new();
        for def in defs {
            let Some(first) = def.first() else { continue };
            let top = depth0(def);
            let starts_constraint = ["CONSTRAINT", "PRIMARY", "UNIQUE", "CHECK", "FOREIGN"]
                .iter()
                .any(|k| first.is_kw(src, k));
            if starts_constraint {
                // [CONSTRAINT name] PRIMARY KEY (a [COLLATE x] [ASC|DESC], …)
                if let Some(p) = def
                    .windows(2)
                    .position(|w| w[0].is_kw(src, "PRIMARY") && w[1].is_kw(src, "KEY"))
                    && def.get(p + 2).is_some_and(|t| t.is_punct(src, "("))
                {
                    let (items, _) = split_parens(src, def, p + 2);
                    table_pk.extend(
                        items
                            .iter()
                            .filter_map(|i| i.first().and_then(|t| t.name(src)))
                            .map(|n| n.to_lowercase()),
                    );
                }
                continue;
            }
            let Some(name) = first.name(src) else {
                continue;
            };
            let ty: Vec<&Token> = def
                .iter()
                .skip(1)
                .take_while(|t| {
                    t.kind == Kind::Word
                        && ![
                            "CONSTRAINT",
                            "PRIMARY",
                            "NOT",
                            "NULL",
                            "UNIQUE",
                            "CHECK",
                            "DEFAULT",
                            "COLLATE",
                            "REFERENCES",
                            "GENERATED",
                            "AS",
                        ]
                        .iter()
                        .any(|k| t.is_kw(src, k))
                })
                .collect();
            let ty = ty
                .iter()
                .map(|t| t.text(src).to_ascii_uppercase())
                .collect::<Vec<_>>()
                .join(" ");
            let pk = top
                .windows(2)
                .position(|w| w[0].is_kw(src, "PRIMARY") && w[1].is_kw(src, "KEY"))
                .map(|p| top.get(p + 2).is_some_and(|t| t.is_kw(src, "DESC")));
            cols.push(Col {
                name: name.to_lowercase(),
                def,
                ty,
                not_null: has_seq(&top, "NOT", "NULL"),
                pk,
            });
        }
        let pk_cols: Vec<&Col<'_>> = cols
            .iter()
            .filter(|c| c.pk.is_some() || table_pk.contains(&c.name))
            .collect();
        let rowid = match pk_cols.as_slice() {
            [c] => c.ty == "INTEGER" && c.pk != Some(true),
            _ => false,
        };
        if rowid {
            return;
        }
        // A rebuild copies the old rows in: they may hold NULLs, so adding
        // NOT NULL is not a safe fix there.
        let lower = table.to_lowercase();
        let copied_into = self.lexed.statements.iter().any(|l| {
            l.start > s.start
                && (l.kw(src, 0, "INSERT") || l.kw(src, 0, "REPLACE"))
                && l.toks.iter().any(|t| t.is_kw(src, "SELECT"))
                && l.toks
                    .iter()
                    .position(|t| t.is_kw(src, "INTO"))
                    .and_then(|i| qualified_name(src, &l.toks, i + 1))
                    .is_some_and(|(t, _)| t.to_lowercase() == lower)
        });
        for c in pk_cols.into_iter().filter(|c| !c.not_null) {
            let (Some(a), Some(b)) = (c.def.first(), c.def.last()) else {
                continue;
            };
            let int_note = if c.ty.contains("INT") && c.ty != "INTEGER" {
                format!(
                    " (`{}` is not INTEGER, so this is not the rowid either)",
                    c.ty
                )
            } else {
                String::new()
            };
            let name = a.text(src);
            self.report_fix(
                "sqlite-primary-key-allows-null",
                Level::Warning,
                a.start,
                b.end,
                format!(
                    "Primary key column `{name}` of `{table}` accepts NULL{int_note}: in an ordinary SQLite table only INTEGER PRIMARY KEY, NOT NULL, STRICT or WITHOUT ROWID refuse it, so any number of rows can have a NULL `{name}`"
                ),
                Some("Declare the column NOT NULL (or make the table STRICT or WITHOUT ROWID).".into()),
                Some(Fix {
                    title: format!("Declare `{name}` NOT NULL"),
                    edits: vec![Edit {
                        start: b.end,
                        end: b.end,
                        text: " NOT NULL".into(),
                    }],
                    safe: !copied_into,
                }),
            );
        }
    }

    /// The columns this file adds to `table` before statement `s`: each
    /// name and its definition.
    fn added_columns(&self, s: &Statement, table: &str) -> Vec<(String, Vec<Token>)> {
        let src = self.src;
        self.lexed
            .statements
            .iter()
            .filter(|l| l.start < s.start)
            .filter_map(|l| {
                let a = alter_table(src, l)?;
                let AlterOp::AddColumn { def_at } = a.op else {
                    return None;
                };
                if !a.table.eq_ignore_ascii_case(table) {
                    return None;
                }
                let name = l.toks.get(def_at)?.name(src)?;
                Some((name, l.toks[def_at..].to_vec()))
            })
            .collect()
    }

    /// The statements of this file before `s` that write to `table`:
    /// UPDATE, DELETE, INSERT and REPLACE.
    fn writes_before(&self, s: &Statement, table: &str) -> Vec<&'a str> {
        let src = self.src;
        self.lexed
            .statements
            .iter()
            .filter(|l| l.start < s.start)
            // Not a trigger's body: it writes later, not here.
            .filter(|l| {
                ["UPDATE", "DELETE", "INSERT", "REPLACE", "WITH"]
                    .iter()
                    .any(|k| l.kw(src, 0, k))
            })
            .filter(|l| {
                queries::write_target(src, &l.toks)
                    .map(|(_, t, _)| t)
                    .or_else(|| insert_target(src, &l.toks))
                    .is_some_and(|t| t.eq_ignore_ascii_case(table))
            })
            .map(|l| &src[l.start..l.end])
            .collect()
    }

    /// Replay's probe for a CREATE UNIQUE INDEX on a table this file added
    /// columns to or wrote to before it: the file's writes to the table,
    /// run on rows built to collide. `None` when it did neither, or the
    /// probe could not run.
    fn probe_unique_index(&self, r: &Replay, s: &Statement, table: &str) -> Option<bool> {
        let src = self.src;
        let added: Vec<String> = self
            .added_columns(s, table)
            .into_iter()
            .map(|(n, _)| n.to_lowercase())
            .collect();
        let updates = self.writes_before(s, table);
        if added.is_empty() && updates.is_empty() {
            return None;
        }
        // A partial index is probed whole: its condition may hold on old
        // rows the probe's made-up values never match, and if the whole
        // index cannot fail, neither can a part of it.
        let on = s.toks.iter().position(|t| t.is_kw(src, "ON"))?;
        let mut depth = 0usize;
        let mut end = s.end;
        for t in &s.toks[on..] {
            if t.is_punct(src, "(") {
                depth += 1;
            } else if t.is_punct(src, ")") {
                depth = depth.saturating_sub(1);
            } else if depth == 0 && t.is_kw(src, "WHERE") {
                end = t.start;
                break;
            }
        }
        r.unique_index_collides(table, &added, &updates, &src[s.start..end])
    }

    /// Whether `table` (lower-cased) is one this file rebuilds: dropped and
    /// replaced by a renamed copy, or renamed away and created again.
    fn rebuilt(&self, table: &str) -> bool {
        self.dropped.contains(table) || self.renamed_away.iter().any(|(_, x, _)| x == table)
    }

    /// `sqlite-unique-index-on-existing-table` and
    /// `sqlite-index-on-existing-table`: an index on a table that has
    /// shipped, outside a rebuild (which recreates the old table's indexes).
    fn check_create_index(&mut self, s: &Statement) {
        let src = self.src;
        let Some((table, unique)) = created_index(src, s) else {
            return;
        };
        let lower = table.to_lowercase();
        if self.new_tables.contains(&lower) || self.rebuilt(&lower) {
            return;
        }
        let Some(on) = s.toks.iter().position(|t| t.is_kw(src, "ON")) else {
            return;
        };
        let head = &s.toks[..(on + 2).min(s.toks.len())];
        // A column added earlier in this file holds what the migration wrote
        // in every existing row. Replay's probe runs the migration's own
        // UPDATEs and the index on rows built to collide: if the index still
        // builds, old data cannot make it fail. Without replay: a column added
        // with no default is NULL in every row, and NULLs never conflict.
        let null_in_old_rows = |col: &str| {
            self.added_columns(s, &table).iter().any(|(name, def)| {
                name.eq_ignore_ascii_case(col)
                    && def
                        .iter()
                        .position(|t| t.is_kw(src, "DEFAULT"))
                        .is_none_or(|d| def.get(d + 1).is_some_and(|t| t.is_kw(src, "NULL")))
            })
        };
        let indexed: Vec<String> = match s.toks.get(on + 2) {
            Some(t) if t.is_punct(src, "(") => split_parens(src, &s.toks, on + 2)
                .0
                .iter()
                .filter_map(|c| match c {
                    [name] => name.name(src),
                    [name, rest @ ..] if rest.iter().all(|t| t.kind == Kind::Word) => {
                        name.name(src)
                    }
                    _ => None,
                })
                .collect(),
            _ => Vec::new(),
        };
        // Without the probe, a write to the table may have filled the NULL
        // column, so only an untouched one counts.
        let filled_safely = match self.unique_collides {
            Some(collides) => !collides,
            None => {
                self.writes_before(s, &table).is_empty()
                    && indexed.iter().any(|c| null_in_old_rows(c))
            }
        };
        if unique && !filled_safely {
            self.warn_at(
                "sqlite-unique-index-on-existing-table",
                head,
                format!(
                    "A unique index on `{table}`, which has shipped, fails the migration if existing rows hold duplicates; replay cannot tell, because its tables are empty"
                ),
                Some("Check production data first, or remove duplicates in the same migration before creating the index (e.g. DELETE … WHERE rowid NOT IN (SELECT min(rowid) … GROUP BY the indexed columns)).".into()),
            );
        }
        self.warn_at(
            "sqlite-index-on-existing-table",
            head,
            format!(
                "Building an index on `{table}`, which has shipped, reads the whole table and blocks every writer until it finishes"
            ),
            Some("Fine for small tables. For a large one, build it when writes are quiet, and make sure the app's busy timeout covers the build.".into()),
        );
    }

    /// `sqlite-backfill-in-migration`: UPDATE or DELETE of a table that has
    /// shipped. A rebuild's own temporary tables are new, so are skipped,
    /// and so are SQLite's own tables.
    fn check_backfill(&mut self, s: &Statement) {
        let src = self.src;
        let Some((verb, table, has_where)) = queries::write_target(src, &s.toks) else {
            return;
        };
        let lower = table.to_lowercase();
        // SQLite's own tables (resetting sqlite_sequence, editing
        // sqlite_schema with writable_schema) hold no app data.
        if lower.starts_with("sqlite_")
            || self.new_tables.contains(&lower)
            || self.renamed_away.iter().any(|(_, _, y)| *y == lower)
        {
            return;
        }
        let Some(at) = s
            .toks
            .iter()
            .position(|t| t.name(src).as_deref() == Some(table.as_str()))
        else {
            return;
        };
        let rows = if has_where { "rows of" } else { "every row of" };
        self.warn_at(
            "sqlite-backfill-in-migration",
            &s.toks[..=at],
            format!(
                "This {verb} {rows} `{table}`, which has shipped, inside the migration: on a large table it holds the write lock for as long as it runs"
            ),
            Some("Backfill in batches from the application or a job, or keep it here if the table is known to be small.".into()),
        );
    }

    /// Checks one column definition (name, type, constraints).
    fn check_column_def(&mut self, def: &[Token], strict: bool) {
        let src = self.src;
        let stops = [
            "CONSTRAINT",
            "PRIMARY",
            "NOT",
            "NULL",
            "UNIQUE",
            "CHECK",
            "DEFAULT",
            "COLLATE",
            "REFERENCES",
            "GENERATED",
            "AS",
        ];
        let type_toks: Vec<Token> = def
            .iter()
            .skip(1)
            .take_while(|t| t.kind == Kind::Word && !stops.iter().any(|k| t.is_kw(src, k)))
            .copied()
            .collect();
        if !strict && let (Some(a), Some(b)) = (type_toks.first(), type_toks.last()) {
            let ty = src[a.start..b.end].to_owned();
            if let Some(why) = affinity_surprise(&ty) {
                self.add(
                    "sqlite-type-affinity-surprise",
                    Level::Warning,
                    a.start,
                    b.end,
                    format!("Column type `{ty}` gets {why}"),
                    Some("Use INTEGER, REAL, TEXT, BLOB or NUMERIC (or a STRICT table) so the column stores what its name says.".into()),
                );
            }
        }
        if let Some(t) = def.iter().find(|t| t.is_kw(src, "AUTOINCREMENT")) {
            self.add(
                "prefer-without-autoincrement",
                Level::Warning,
                t.start,
                t.end,
                "AUTOINCREMENT adds the sqlite_sequence table and extra work on every insert".into(),
                Some("INTEGER PRIMARY KEY already assigns unused rowids; use AUTOINCREMENT only if ids must never be reused.".into()),
            );
        }
        if let Some(i) = def.iter().position(|t| t.is_kw(src, "GENERATED")) {
            self.need_version(
                Version(3, 31, 0),
                "generated columns",
                &def[i..(i + 2).min(def.len())],
            );
        }
    }

    fn need_version(&mut self, needed: Version, what: &str, at: &[Token]) {
        if let Some(have) = self.settings.sqlite_version
            && have < needed
        {
            self.warn_at(
                "sqlite-requires-version",
                at,
                format!("{what} need SQLite {}.{}, but sqlite_version is {have}", needed.0, needed.1),
                Some("Rewrite this for the older SQLite, or raise sqlite_version if every database is newer.".into()),
            );
        }
    }

    fn check_versions(&mut self, s: &Statement) {
        if self.settings.sqlite_version.is_none() {
            return;
        }
        let src = self.src;
        let t = &s.toks;
        if let Some(alter) = alter_table(src, s) {
            match alter.op {
                AlterOp::RenameColumn => self.need_version(
                    Version(3, 25, 0),
                    "ALTER TABLE … RENAME COLUMN",
                    &t[alter.op_at..],
                ),
                AlterOp::DropColumn => self.need_version(
                    Version(3, 35, 0),
                    "ALTER TABLE … DROP COLUMN",
                    &t[alter.op_at..],
                ),
                _ => {}
            }
        }
        for (i, tok) in t.iter().enumerate() {
            let next_kw = |k: &str| t.get(i + 1).is_some_and(|n| n.is_kw(src, k));
            if tok.is_kw(src, "RETURNING") {
                self.need_version(Version(3, 35, 0), "RETURNING clauses", &t[i..=i]);
            } else if tok.is_kw(src, "DO") && (next_kw("UPDATE") || next_kw("NOTHING")) {
                self.need_version(
                    Version(3, 24, 0),
                    "upserts (ON CONFLICT … DO)",
                    &t[i..=i + 1],
                );
            } else if tok.is_punct(src, "->") || tok.is_punct(src, "->>") {
                self.need_version(Version(3, 38, 0), "the -> and ->> operators", &t[i..=i]);
            } else if tok.is_kw(src, "DISTINCT")
                && i > 0
                && (t[i - 1].is_kw(src, "IS") || t[i - 1].is_kw(src, "NOT"))
                && next_kw("FROM")
            {
                self.need_version(Version(3, 39, 0), "IS [NOT] DISTINCT FROM", &t[i..=i + 1]);
            } else if (tok.is_kw(src, "RIGHT") || tok.is_kw(src, "FULL"))
                && (next_kw("JOIN") || next_kw("OUTER"))
            {
                self.need_version(Version(3, 39, 0), "RIGHT and FULL joins", &t[i..=i + 1]);
            } else if tok.is_kw(src, "unixepoch")
                && t.get(i + 1).is_some_and(|n| n.is_punct(src, "("))
            {
                self.need_version(Version(3, 38, 0), "unixepoch()", &t[i..=i]);
            }
        }
    }

    /// peng mode: the engine's own validator, run on each statement, so the
    /// lint refuses everything `peng up` refuses. Statements a rule above
    /// already reported are skipped.
    fn check_engine_validator(&mut self, s: &Statement) {
        let text = &self.src[s.start..s.end];
        let Err(e) = peng_core::validate_migration_sql(self.input.name, text.as_bytes()) else {
            return;
        };
        let already = self.findings.iter().any(|f| {
            f.rule == "sqlite-not-allowed-in-transaction" && f.start >= s.start && f.start < s.end
        });
        if already {
            return;
        }
        // The engine's message is "<file>:<line>: <what>"; keep <what>.
        let prefix = format!("{}:", self.input.name);
        let message = e
            .message
            .strip_prefix(&prefix)
            .and_then(|m| m.split_once(": ").map(|(_, rest)| rest.to_owned()))
            .unwrap_or(e.message.clone());
        self.warn_at(
            "peng-migration-rejected",
            &s.toks[..s.toks.len().min(4)],
            message,
            Some("peng up refuses this migration as written.".into()),
        );
    }

    // ── replay ──────────────────────────────────────────────────────

    fn check_replay(
        &mut self,
        s: &Statement,
        replay: &mut Option<Replay>,
        warn: &mut dyn FnMut(String),
    ) {
        let Some(r) = replay.as_ref() else { return };
        let src = self.src;
        let Some(first) = s.toks.first() else { return };
        let kw = first.text(src).to_ascii_uppercase();
        if !self.replayable(s, r) {
            return;
        }
        if kw == "DROP" && s.kw(src, 1, "TABLE") {
            self.check_drop_references(s, r);
        }
        let text = &src[s.start..s.end];
        if self.on("sqlite-double-quoted-string") {
            for range in r.double_quoted_strings(text) {
                self.report_double_quoted(s.start + range.start, s.start + range.end);
            }
        }
        let mut result = r.exec(text);
        // A table in a database the migrations attach at run time: attach
        // an empty in-memory one under that name, and run it again.
        if let Err(Failure::Sql { message, .. }) = &result
            && let Some(schema) = message.strip_prefix("unknown database ")
            && r.attach_memory(schema.trim())
        {
            result = r.exec(text);
        }
        match result {
            Ok(()) => {}
            Err(Failure::TooSlow) => {
                warn(format!(
                    "{}:{}: replay stopped: the statement ran too long on the scratch database; replay is off for the rest of the run",
                    self.input.name,
                    self.index.pos(src, s.start).line
                ));
                *replay = None;
            }
            Err(Failure::Sql { message, offset }) => {
                if !self.input.lint {
                    warn(format!(
                        "{}:{}: replay failed ({message}); replay is off for later files, so their findings are from tokens only",
                        self.input.name,
                        self.index.pos(src, s.start).line
                    ));
                    *replay = None;
                    return;
                }
                if self.replay_failed {
                    return; // later failures in the file are likely knock-on
                }
                let drop_column =
                    alter_table(src, s).is_some_and(|a| matches!(a.op, AlterOp::DropColumn));
                let (rule, level) = rule_for_error(&message, drop_column);
                let (start, end) = match offset {
                    Some(o) if o < text.len() => {
                        let at = s.start + o;
                        let tok_end = s
                            .toks
                            .iter()
                            .find(|t| t.start <= at && at < t.end)
                            .map_or(s.end, |t| t.end);
                        (at, tok_end)
                    }
                    _ => (s.start, s.end),
                };
                let help = if rule == "sqlite-statement-fails" || rule == "syntax-error" {
                    Some(format!(
                        "Replayed on SQLite {} with the earlier migrations applied; later statements in this file are replayed without reporting further failures.",
                        rusqlite::version()
                    ))
                } else {
                    None
                };
                // Only a reported failure hides later ones: an excluded or
                // ignored failure (an extension function, say) must not
                // silence real failures after it.
                self.replay_failed = self.report(
                    rule,
                    level,
                    start,
                    end,
                    format!("SQLite rejects this statement: {message}"),
                    help,
                );
            }
        }
    }

    fn report_double_quoted(&mut self, start: usize, end: usize) {
        let word = replay::unquote_double(&self.src[start..end]);
        let lit = format!("'{}'", word.replace('\'', "''"));
        self.report_fix(
            "sqlite-double-quoted-string",
            Level::Warning,
            start,
            end,
            format!(
                "`\"{word}\"` is an identifier: SQLite reads it as the string {lit} only because no column is named `{word}`"
            ),
            Some(format!(
                "Write strings in single quotes ({lit}). A column named `{word}` added later would silently change what this means, and SQLite builds without double-quoted strings (as SQLite recommends) reject it."
            )),
            Some(Fix {
                title: format!("Write it as the string {lit}"),
                edits: vec![Edit {
                    start,
                    end,
                    text: lit.clone(),
                }],
                safe: true,
            }),
        );
    }

    fn check_drop_references(&mut self, s: &Statement, r: &Replay) {
        if !self.on("sqlite-table-rebuild-with-foreign-keys-on")
            || self.settings.foreign_keys_off
            || self.fk_off_by_directive
            || self.fk_off_by_pragma
        {
            return;
        }
        let src = self.src;
        let mut i = 2;
        if s.kw(src, i, "IF") && s.kw(src, i + 1, "EXISTS") {
            i += 2;
        }
        let Some((table, _)) = qualified_name(src, &s.toks, i) else {
            return;
        };
        let refs = r.referencing_tables(&table);
        if refs.is_empty() {
            return;
        }
        let list = refs
            .iter()
            .map(|t| format!("`{t}`"))
            .collect::<Vec<_>>()
            .join(", ");
        let help = if self.input.peng {
            "Put `-- peng:foreign_keys off` on the first line of the migration: peng turns foreign keys off for it and checks them before commit.".to_owned()
        } else {
            "Turn foreign keys off for the rebuild (PRAGMA foreign_keys = OFF outside any transaction) and run PRAGMA foreign_key_check before committing.".to_owned()
        };
        // The directive goes on the first line: peng's in a peng project,
        // else the one the project configured. Without one, the fix depends
        // on the tool, so there is none.
        let directive = if self.input.peng {
            Some("-- peng:foreign_keys off".to_owned())
        } else {
            self.settings.foreign_keys_off_directive.clone()
        };
        let fix = directive.map(|d| Fix {
            title: format!("Run the migration with foreign keys off ({d})"),
            edits: vec![Edit {
                start: 0,
                end: 0,
                text: format!("{d}\n"),
            }],
            safe: true,
        });
        let (start, end) = (s.toks[0].start, s.toks[s.toks.len() - 1].end);
        self.report_fix(
            "sqlite-table-rebuild-with-foreign-keys-on",
            Level::Warning,
            start,
            end,
            format!(
                "Dropping `{table}` while foreign keys are on deletes rows that reference it (ON DELETE CASCADE) or fails; referenced by {list}"
            ),
            Some(help),
            fix,
        );
    }
}

// ── statement shapes ────────────────────────────────────────────────

/// A foreign key: lower-cased child table and columns.
type FkKey = (String, Vec<String>);
/// Where it was last declared: input index, the declaration, its child
/// columns and parent table.
type FkDecl = (usize, FkWatch, Vec<String>, String);

/// `sqlite-foreign-key-without-index` and `sqlite-foreign-key-mismatch`,
/// against the final schema: a key the linted files add is reported only
/// if it is still unindexed (or still broken) once every migration has
/// run, once, at the statement that last declared it (a table rebuild
/// declares its keys again). Renames after a declaration follow the table
/// to its final name. A broken key gets no index advice.
fn fk_findings(
    r: &Replay,
    inputs: &[Input<'_>],
    mut watches: Vec<((usize, usize), usize, FkWatch)>,
    renames: &[((usize, usize), String, String)],
    settings: &Settings,
) -> Vec<(usize, Finding)> {
    const UNINDEXED: &str = "sqlite-foreign-key-without-index";
    const MISMATCH: &str = "sqlite-foreign-key-mismatch";
    let (unindexed_on, mismatch_on) = (
        settings.selection.on(UNINDEXED),
        settings.selection.on(MISMATCH),
    );
    if !unindexed_on && !mismatch_on {
        return Vec::new();
    }
    for (at, from, to) in renames {
        for (w_at, _, w) in &mut watches {
            if *w_at < *at && w.table.eq_ignore_ascii_case(from) {
                w.table.clone_from(to);
            }
        }
    }
    let wanted = |w: &FkWatch, cols: &[String]| {
        w.column
            .as_ref()
            .is_none_or(|c| cols.iter().any(|x| x.eq_ignore_ascii_case(c)))
    };
    let key = |w: &FkWatch, cols: &[String]| -> FkKey {
        (
            w.table.to_lowercase(),
            cols.iter().map(|c| c.to_lowercase()).collect(),
        )
    };
    // The last declaration of each (table, columns) wins.
    let mut unindexed: std::collections::BTreeMap<FkKey, FkDecl> =
        std::collections::BTreeMap::new();
    let mut broken: std::collections::BTreeMap<FkKey, (FkDecl, FkProblem)> =
        std::collections::BTreeMap::new();
    watches.sort_by_key(|(at, _, _)| *at);
    for (_, i, w) in watches {
        for (cols, parent, problem) in r.foreign_key_problems(&w.table) {
            if wanted(&w, &cols) {
                broken.insert(key(&w, &cols), ((i, w.clone(), cols, parent), problem));
            }
        }
        for (cols, parent) in r.unindexed_foreign_keys(&w.table) {
            if wanted(&w, &cols) {
                unindexed.insert(key(&w, &cols), (i, w.clone(), cols, parent));
            }
        }
    }
    let mut per_file: std::collections::BTreeMap<usize, Vec<Finding>> =
        std::collections::BTreeMap::new();
    let finding = |i: usize, w: &FkWatch, rule: &str, message: String, help: String, fix| {
        let src = inputs[i].source;
        let index = LineIndex::new(src);
        Finding {
            rule: rule.to_owned(),
            level: Level::Warning,
            message,
            help: Some(help),
            start: w.start,
            end: w.end,
            start_pos: index.pos(src, w.start),
            end_pos: index.pos(src, w.end),
            fix,
            docs_url: docs_url(rule),
        }
    };
    if mismatch_on {
        for ((i, w, cols, parent), problem) in broken.values() {
            let list = cols.join(", ");
            let (message, help) = match problem {
                FkProblem::MissingParent => (
                    format!(
                        "Foreign key `{}({list})` references `{parent}`, which no migration creates: with foreign keys on, every insert into `{}` fails (no such table)",
                        w.table, w.table
                    ),
                    format!("Create `{parent}` in an earlier migration, or fix the table name."),
                ),
                FkProblem::Mismatch => (
                    format!(
                        "Foreign key `{}({list})` → `{parent}` does not match `{parent}`'s primary key or a unique index: with foreign keys on, every write to `{}` fails (foreign key mismatch)",
                        w.table, w.table
                    ),
                    format!(
                        "Reference columns of `{parent}` that are its PRIMARY KEY, or have a UNIQUE constraint or a unique index that is not partial (with the same collation); a bare REFERENCES {parent} needs an explicit PRIMARY KEY."
                    ),
                ),
            };
            per_file
                .entry(*i)
                .or_default()
                .push(finding(*i, w, MISMATCH, message, help, None));
        }
    }
    if unindexed_on {
        for (k, (i, w, cols, parent)) in unindexed {
            if broken.contains_key(&k) {
                continue;
            }
            let list = cols.join(", ");
            let create = format!(
                "CREATE INDEX IF NOT EXISTS {} ON {} ({});",
                quote_ident(&format!("{}_{}_idx", w.table, cols.join("_"))),
                quote_ident(&w.table),
                cols.iter()
                    .map(|c| quote_ident(c))
                    .collect::<Vec<_>>()
                    .join(", ")
            );
            let fix = Fix {
                safe: true,
                title: format!("Add an index on {}({list})", w.table),
                edits: vec![Edit {
                    start: w.stmt_end,
                    end: w.stmt_end,
                    text: format!("\n{create}"),
                }],
            };
            per_file.entry(i).or_default().push(finding(
                i,
                &w,
                UNINDEXED,
                format!(
                    "Foreign key `{}({list})` → `{parent}` has no index on ({list}): every delete or key change in `{parent}` scans all of `{}`",
                    w.table, w.table
                ),
                format!("Index the child columns: {create}"),
                Some(fix),
            ));
        }
    }
    per_file
        .into_iter()
        .flat_map(|(i, f)| {
            crate::ignore::filter_sqlite(inputs[i].source, f)
                .into_iter()
                .map(move |f| (i, f))
        })
        .collect()
}

/// An edit that deletes statement `s`: its whole line when nothing else is
/// on it (with the line ending), else just the statement.
fn delete_statement(src: &str, s: &Statement) -> Edit {
    let line_start = src[..s.start].rfind('\n').map_or(0, |i| i + 1);
    let line_end = src[s.end..].find('\n').map_or(src.len(), |i| s.end + i + 1);
    let alone =
        src[line_start..s.start].trim().is_empty() && src[s.end..line_end].trim().is_empty();
    let (start, end) = if alone {
        (line_start, line_end)
    } else {
        (s.start, s.end)
    };
    Edit {
        start,
        end,
        text: String::new(),
    }
}

/// `new_tables` also holds columns that have never shipped, as
/// `table\0column` (lower-cased), which no table name can be.
fn column_key(table: &str, column: &str) -> String {
    format!("{}\0{}", table.to_lowercase(), column.to_lowercase())
}

/// The columns an `ALTER TABLE` names: (the column added, renamed or
/// dropped; the new name of a renamed one).
fn alter_columns(src: &str, s: &Statement, alter: &Alter) -> (Option<String>, Option<String>) {
    let t = &s.toks;
    let at = alter.op_at;
    let name = |i: usize| t.get(i).and_then(|t| t.name(src));
    match alter.op {
        AlterOp::AddColumn { def_at } => (name(def_at), None),
        AlterOp::DropColumn => {
            let i = if s.kw(src, at + 1, "COLUMN") {
                at + 2
            } else {
                at + 1
            };
            (name(i), None)
        }
        AlterOp::RenameColumn => {
            let i = if s.kw(src, at + 1, "COLUMN") {
                at + 2
            } else {
                at + 1
            };
            // RENAME [COLUMN] old TO new
            (
                name(i),
                if s.kw(src, i + 1, "TO") {
                    name(i + 2)
                } else {
                    None
                },
            )
        }
        _ => (None, None),
    }
}

/// The table a `CREATE [TEMP] TABLE [IF NOT EXISTS]` statement creates.
fn created_table(src: &str, s: &Statement) -> Option<String> {
    let mut i = 1;
    if s.kw(src, i, "TEMP") || s.kw(src, i, "TEMPORARY") {
        i += 1;
    }
    if !s.kw(src, i, "TABLE") {
        return None;
    }
    i += 1;
    if s.kw(src, i, "IF") && s.kw(src, i + 1, "NOT") && s.kw(src, i + 2, "EXISTS") {
        i += 3;
    }
    qualified_name(src, &s.toks, i).map(|(t, _)| t)
}

/// The table a `CREATE [UNIQUE] INDEX` builds an index on, and whether
/// the index is unique.
fn created_index(src: &str, s: &Statement) -> Option<(String, bool)> {
    if !s.kw(src, 0, "CREATE") {
        return None;
    }
    let unique = s.kw(src, 1, "UNIQUE");
    let mut i = 1 + usize::from(unique);
    if !s.kw(src, i, "INDEX") {
        return None;
    }
    i += 1;
    if s.kw(src, i, "IF") && s.kw(src, i + 1, "NOT") && s.kw(src, i + 2, "EXISTS") {
        i += 3;
    }
    let (_, next) = qualified_name(src, &s.toks, i)?;
    if !s.kw(src, next, "ON") {
        return None;
    }
    let table = s.toks.get(next + 1)?.name(src)?;
    Some((table, unique))
}

/// The table an `ALTER TABLE` or `DROP TABLE` statement changes.
fn statement_table(src: &str, s: &Statement) -> Option<String> {
    if let Some(alter) = alter_table(src, s) {
        return Some(alter.table);
    }
    if s.kw(src, 0, "DROP") && s.kw(src, 1, "TABLE") {
        let i = if s.kw(src, 2, "IF") && s.kw(src, 3, "EXISTS") {
            4
        } else {
            2
        };
        return qualified_name(src, &s.toks, i).map(|(t, _)| t);
    }
    None
}

/// `name` as an SQL identifier: bare when it is a plain word, else quoted.
fn quote_ident(name: &str) -> String {
    let plain = name
        .chars()
        .next()
        .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
        && name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_');
    if plain {
        name.to_owned()
    } else {
        format!("\"{}\"", name.replace('"', "\"\""))
    }
}

/// `name` or `schema.name` at `toks[i]`: the name and the index after it.
/// The table an INSERT or REPLACE writes to (`INSERT [OR …] INTO
/// [schema.]table`, after any WITH clause).
fn insert_target(src: &str, toks: &[Token]) -> Option<String> {
    if !["INSERT", "REPLACE", "WITH"]
        .iter()
        .any(|k| toks.first().is_some_and(|t| t.is_kw(src, k)))
    {
        return None;
    }
    let mut depth = 0usize;
    let mut verb = false;
    for (i, t) in toks.iter().enumerate() {
        if t.is_punct(src, "(") {
            depth += 1;
        } else if t.is_punct(src, ")") {
            depth = depth.saturating_sub(1);
        } else if depth > 0 {
            continue;
        } else if !verb {
            if t.is_kw(src, "INSERT") || t.is_kw(src, "REPLACE") {
                verb = true;
            } else if ["SELECT", "UPDATE", "DELETE", "VALUES"]
                .iter()
                .any(|k| t.is_kw(src, k))
            {
                return None;
            }
        } else if t.is_kw(src, "INTO") {
            return qualified_name(src, toks, i + 1).map(|(n, _)| n);
        }
    }
    None
}

fn qualified_name(src: &str, toks: &[Token], i: usize) -> Option<(String, usize)> {
    let first = toks.get(i)?.name(src)?;
    if toks.get(i + 1).is_some_and(|t| t.is_punct(src, ".")) {
        let second = toks.get(i + 2)?.name(src)?;
        Some((second, i + 3))
    } else {
        Some((first, i + 1))
    }
}

/// The comma-separated items inside the parentheses that open at
/// `toks[open]`, and the index of the closing parenthesis.
fn split_parens<'t>(src: &str, toks: &'t [Token], open: usize) -> (Vec<&'t [Token]>, usize) {
    let mut depth = 0usize;
    let mut items = Vec::new();
    let mut item_start = open + 1;
    for (i, t) in toks.iter().enumerate().skip(open) {
        if t.is_punct(src, "(") {
            depth += 1;
        } else if t.is_punct(src, ")") {
            depth -= 1;
            if depth == 0 {
                items.push(&toks[item_start..i]);
                return (items, i);
            }
        } else if depth == 1 && t.is_punct(src, ",") {
            items.push(&toks[item_start..i]);
            item_start = i + 1;
        }
    }
    items.push(&toks[item_start.min(toks.len())..]);
    (items, toks.len())
}

#[derive(Debug)]
enum AlterOp {
    RenameTable { to: String },
    RenameColumn,
    DropColumn,
    AddColumn { def_at: usize },
    Other,
}

#[derive(Debug)]
struct Alter {
    table: String,
    op: AlterOp,
    /// Index of the operation's first token (RENAME, DROP, ADD).
    op_at: usize,
}

fn alter_table(src: &str, s: &Statement) -> Option<Alter> {
    if !(s.kw(src, 0, "ALTER") && s.kw(src, 1, "TABLE")) {
        return None;
    }
    let (table, at) = qualified_name(src, &s.toks, 2)?;
    let op = if s.kw(src, at, "RENAME") {
        if s.kw(src, at + 1, "TO") {
            AlterOp::RenameTable {
                to: s.toks.get(at + 2)?.name(src)?,
            }
        } else {
            AlterOp::RenameColumn
        }
    } else if s.kw(src, at, "DROP") {
        AlterOp::DropColumn
    } else if s.kw(src, at, "ADD") {
        let def_at = if s.kw(src, at + 1, "COLUMN") {
            at + 2
        } else {
            at + 1
        };
        AlterOp::AddColumn { def_at }
    } else {
        AlterOp::Other
    };
    Some(Alter {
        table,
        op,
        op_at: at,
    })
}

/// `PRAGMA [schema.]name [= value | (value)]`: the lower-cased name and
/// value.
fn pragma(src: &str, s: &Statement) -> Option<(String, Option<String>)> {
    if !s.kw(src, 0, "PRAGMA") {
        return None;
    }
    let (name, at) = qualified_name(src, &s.toks, 1)?;
    let value = match (s.toks.get(at), s.toks.get(at + 1)) {
        (Some(eq), Some(v)) if eq.is_punct(src, "=") => Some(v),
        (Some(open), Some(v)) if open.is_punct(src, "(") => Some(v),
        _ => None,
    }
    .map(|v| {
        v.name(src)
            .unwrap_or_else(|| v.text(src).to_owned())
            .to_lowercase()
    });
    Some((name.to_lowercase(), value))
}

/// SQLite's affinity rules (datatype3.html, 3.1), for type names that do
/// not get the affinity their name suggests.
fn affinity_surprise(ty: &str) -> Option<&'static str> {
    let u = ty.to_ascii_uppercase();
    if u.contains("INT") {
        // INT, INTEGER, BIGINT, INT8, INT64, UINT32, UNSIGNED BIG INT, …
        let integer_word = u.split(|c: char| !c.is_ascii_alphanumeric()).any(|w| {
            let w = w
                .strip_prefix('U')
                .filter(|r| r.contains("INT"))
                .unwrap_or(w);
            ["", "TINY", "SMALL", "MEDIUM", "BIG"].iter().any(|size| {
                w.strip_prefix(size)
                    .and_then(|r| r.strip_prefix("INT"))
                    .is_some_and(|r| {
                        r.is_empty() || r == "EGER" || r.bytes().all(|b| b.is_ascii_digit())
                    })
            })
        });
        return (!integer_word).then_some(
            "INTEGER affinity, because its name contains \"INT\": text and decimals in it are stored as integers when they look like one",
        );
    }
    if ["CHAR", "CLOB", "TEXT", "BLOB", "REAL", "FLOA", "DOUB"]
        .iter()
        .any(|k| u.contains(k))
    {
        return None;
    }
    if u.contains("STRING") {
        return Some(
            "NUMERIC affinity, not TEXT: a value that looks like a number is stored as one ('007' becomes 7)",
        );
    }
    None
}

#[cfg(test)]
mod oracle_tests;
#[cfg(test)]
mod tests;
