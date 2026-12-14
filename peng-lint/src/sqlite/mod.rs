//! The SQLite engine: peng-lint's own rules (squawk has none for SQLite).
//!
//! Files are linted in replay order. Every statement is checked from its
//! tokens, then replayed on a scratch database (replay.rs), which tells the
//! rules what the schema is and catches statements SQLite rejects. Files
//! that are only context (not changed since `--since`) are replayed but get
//! no findings.

pub mod lex;
mod replay;

use std::collections::HashSet;

use crate::ignore::{Comment, Ignores};
use crate::lines::LineIndex;
use crate::model::{Finding, Level};
use crate::rules::{Selection, docs_url};
use lex::{Kind, Statement, Token};
use replay::{Failure, Replay};

#[derive(Debug, Clone, Default)]
pub struct Settings {
    pub selection: Selection,
    pub assume_in_transaction: bool,
    /// The oldest SQLite the migrations must run on.
    pub sqlite_version: Option<Version>,
    pub replay: bool,
    /// A peng project: the engine's validator and directive apply.
    pub peng: bool,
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
    pub name: &'a str,
    pub source: &'a str,
    /// Report findings for this file (false: replay it as context only).
    pub lint: bool,
}

/// Lints `inputs`, which are in path order. Returns findings per input,
/// in input order. `warn` receives notes about replay (printed to stderr).
pub fn lint(
    inputs: &[Input<'_>],
    settings: &Settings,
    warn: &mut dyn FnMut(String),
) -> Vec<Vec<Finding>> {
    let mut out: Vec<Vec<Finding>> = inputs.iter().map(|_| Vec::new()).collect();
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
    for i in replay_order(inputs) {
        let input = &inputs[i];
        let mut file = FileLint::new(input, settings);
        for (range, down) in sections(input.name, input.source) {
            file.run_part(range, down, &mut replay, warn);
        }
        out[i] = file.finish();
    }
    out
}

/// Replay order: path order, except that `X.down.sql` comes right after
/// `X.up.sql` (golang-migrate, peng), so a down file replays against the
/// schema its up file left.
fn replay_order(inputs: &[Input<'_>]) -> Vec<usize> {
    let mut order: Vec<usize> = Vec::with_capacity(inputs.len());
    let ups: Vec<Option<&str>> = inputs
        .iter()
        .map(|f| f.name.strip_suffix(".up.sql"))
        .collect();
    let mut placed = vec![false; inputs.len()];
    for (i, f) in inputs.iter().enumerate() {
        if placed[i] {
            continue;
        }
        if let Some(stem) = f.name.strip_suffix(".down.sql")
            && ups.contains(&Some(stem))
        {
            continue; // placed after its up file
        }
        order.push(i);
        placed[i] = true;
        if let Some(stem) = ups[i]
            && let Some(j) = inputs
                .iter()
                .position(|d| d.name.strip_suffix(".down.sql") == Some(stem))
        {
            order.push(j);
            placed[j] = true;
        }
    }
    order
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
        let marker = lower.strip_prefix("--").map(str::trim_start);
        if matches!(marker, Some("migrate:down") | Some("+goose down")) {
            down_at = Some(at);
            break;
        }
        at += line.len();
    }
    match down_at {
        Some(d) => vec![(0..d, false), (d..src.len(), true)],
        None => vec![(0..src.len(), name.ends_with(".down.sql"))],
    }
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
    } else if stmt_is_drop_column {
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
    /// Lower-cased names of tables some `ALTER TABLE … RENAME TO` in this
    /// file renames a table to: a DROP of one of them is a rebuild.
    rename_targets: HashSet<String>,
    dropped: HashSet<String>,
    fk_off_by_directive: bool,
    fk_off_by_pragma: bool,
    replay_failed: bool,
}

impl<'a, 's> FileLint<'a, 's> {
    fn new(input: &'a Input<'a>, settings: &'s Settings) -> Self {
        let src = input.source;
        let index = LineIndex::new(src);
        let lexed = lex::lex(src);
        let comments: Vec<Comment<'_>> = lexed
            .comments
            .iter()
            .filter_map(|t| Comment::from_token(t.text(src), t.start))
            .collect();
        let ignores = Ignores::new(src, &index, &comments);
        let assume_tx = settings.assume_in_transaction && !ignores.disable_assume_in_transaction;
        let mut rename_targets = HashSet::new();
        for s in &lexed.statements {
            if let Some(alter) = alter_table(src, s)
                && let AlterOp::RenameTable { to, .. } = alter.op
            {
                rename_targets.insert(to.to_lowercase());
            }
        }
        let fk_off_by_directive = settings.peng
            && matches!(
                peng_core::foreign_keys_directive_mode(input.name, src.as_bytes()),
                Ok(peng_core::FkMode::Off | peng_core::FkMode::OffStrict)
            );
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
            dropped: HashSet::new(),
            fk_off_by_directive,
            fk_off_by_pragma: false,
            replay_failed: false,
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
        if !self.input.lint || (rule != "syntax-error" && !self.settings.selection.on(rule)) {
            return;
        }
        self.findings.push(Finding {
            rule: rule.to_owned(),
            level,
            message,
            help,
            start,
            end,
            start_pos: self.index.pos(self.src, start),
            end_pos: self.index.pos(self.src, end),
            fix: None,
            docs_url: docs_url(rule),
        });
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
        for s in &stmts {
            self.check_tokens(s);
            self.check_replay(s, replay, warn);
        }
        if saved && let Some(r) = replay.as_ref() {
            r.rollback_savepoint();
        }
    }

    fn finish(mut self) -> Vec<Finding> {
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
        f
    }

    // ── token rules ─────────────────────────────────────────────────

    fn check_tokens(&mut self, s: &Statement) {
        let src = self.src;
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
        match kw.as_str() {
            "BEGIN" | "COMMIT" | "END" | "ROLLBACK" | "SAVEPOINT" | "RELEASE" if self.assume_tx => {
                self.add(
                    "sqlite-not-allowed-in-transaction",
                    Level::Warning,
                    first.start,
                    first.end,
                    format!("{kw} inside a migration that already runs in a transaction"),
                    Some(if self.settings.peng {
                        "peng runs every migration in its own transaction, with its bookkeeping row; remove the transaction control.".into()
                    } else {
                        "The migration tool wraps each file in a transaction; remove the transaction control.".into()
                    }),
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
            "CREATE" => self.check_create(s),
            _ => {}
        }
        self.check_versions(s);
        if self.settings.peng {
            self.check_engine_validator(s);
        }
    }

    fn track_pragmas(&mut self, s: &Statement) {
        if let Some((name, value)) = pragma(self.src, s)
            && name == "foreign_keys"
            && let Some(v) = value
        {
            self.fk_off_by_pragma = matches!(v.as_str(), "off" | "0" | "false" | "no");
        }
    }

    fn check_pragma(&mut self, s: &Statement) {
        self.track_pragmas(s);
        let Some((name, _)) = pragma(self.src, s) else {
            return;
        };
        if !self.assume_tx {
            return;
        }
        if let Some((_, why)) = TX_PRAGMAS.iter().find(|(n, _)| *n == name) {
            let help = if name == "foreign_keys" && self.settings.peng {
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
                if !self.dropped.contains(&to.to_lowercase()) {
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
                // SQLite checks this only against existing rows, so the
                // empty scratch tables of replay never see it fail.
                let not_null = def
                    .windows(2)
                    .position(|w| w[0].is_kw(src, "NOT") && w[1].is_kw(src, "NULL"));
                let has_default = def.iter().any(|t| t.is_kw(src, "DEFAULT"));
                let generated = def.iter().any(|t| t.is_kw(src, "GENERATED") || t.is_kw(src, "AS"));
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
                    let non_constant = ["CURRENT_TIME", "CURRENT_DATE", "CURRENT_TIMESTAMP"]
                        .iter()
                        .any(|k| v.is_kw(src, k))
                        || v.is_punct(src, "(");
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
        if !self.rename_targets.contains(&lower) {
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
        let Some((_, next)) = qualified_name(src, &s.toks, i) else {
            return;
        };
        if !s.toks.get(next).is_some_and(|t| t.is_punct(src, "(")) {
            return; // CREATE TABLE … AS SELECT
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
        for def in defs {
            let Some(first) = def.first() else { continue };
            let table_constraint = ["CONSTRAINT", "PRIMARY", "UNIQUE", "CHECK", "FOREIGN"]
                .iter()
                .any(|k| first.is_kw(src, k));
            if !table_constraint {
                self.check_column_def(def, strict);
            }
        }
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
        if NOT_REPLAYED.contains(&kw.as_str()) {
            return;
        }
        if kw == "DROP" && s.kw(src, 1, "TABLE") {
            self.check_drop_references(s, r);
        }
        let text = &src[s.start..s.end];
        match r.exec(text) {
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
                self.replay_failed = true;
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
                    Some("Replayed on SQLite 3.54.1 with the earlier migrations applied; later statements in this file are replayed without reporting further failures.".into())
                } else {
                    None
                };
                self.add(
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

    fn check_drop_references(&mut self, s: &Statement, r: &Replay) {
        if !self.on("sqlite-table-rebuild-with-foreign-keys-on")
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
        let help = if self.settings.peng {
            "Put `-- peng:foreign_keys off` on the first line of the migration: peng turns foreign keys off for it and checks them before commit.".to_owned()
        } else {
            "Turn foreign keys off for the rebuild (PRAGMA foreign_keys = OFF outside any transaction) and run PRAGMA foreign_key_check before committing.".to_owned()
        };
        self.warn_at(
            "sqlite-table-rebuild-with-foreign-keys-on",
            &s.toks,
            format!(
                "Dropping `{table}` while foreign keys are on deletes rows that reference it (ON DELETE CASCADE) or fails; referenced by {list}"
            ),
            Some(help),
        );
    }
}

// ── statement shapes ────────────────────────────────────────────────

/// `name` or `schema.name` at `toks[i]`: the name and the index after it.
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
        let integer_word = u.split(|c: char| !c.is_ascii_alphanumeric()).any(|w| {
            matches!(
                w,
                "INT"
                    | "INTEGER"
                    | "TINYINT"
                    | "SMALLINT"
                    | "MEDIUMINT"
                    | "BIGINT"
                    | "INT2"
                    | "INT4"
                    | "INT8"
            )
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
mod tests;
