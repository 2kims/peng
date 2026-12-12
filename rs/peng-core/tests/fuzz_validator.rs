//! Token-soup fuzzing of the validator, the foreign-key directive and the
//! empty check (task R-f, layer C).
//!
//! A generator strings together tokens from the alphabet that breaks
//! hand-written lexers: the transaction-control and PRAGMA keywords in
//! random case (with the non-ASCII letters whose Go case mapping lands on
//! ASCII), trigger and CASE fragments, quotes, brackets, blob prefixes,
//! comment openers and closers, BOMs, every whitespace byte, Unicode
//! spaces that Go's `strings.TrimSpace` trims, and invalid UTF-8.
//!
//! - `token_soup_matches_go_engine` runs every generated body through
//!   `validate_migration_sql`, `foreign_keys_directive` and
//!   `is_effectively_empty`, sends the same bodies in one batch to
//!   `pengoracle vectors --stdio` (the Go engine, built here with
//!   `go build -tags=pengoracle`; without Go the test fails, it never
//!   skips) and requires identical projected responses: `ok`, the result
//!   value and the error's category, line, what and message. A difference
//!   is shrunk and printed as `FUZZ-VECTOR <json>` lines in the corpus
//!   vector format (with Go's response as the expectation) for the
//!   coordinator to promote.
//! - The `proptest!` properties check the Rust functions alone: errors are
//!   well formed, empty bodies pass the validator, and the verdicts do not
//!   move under a trailing newline (or, for the validator, a leading one,
//!   which shifts the line by one).
//!
//! `PROPTEST_CASES` sets the number of cases and `PROPTEST_RNG_SEED` the
//! seed (default 24301, so every run is reproducible); the contract runs
//! 50,000 cases with seed 24301.

use std::collections::BTreeMap;
use std::fmt::Write as _;
use std::io::{BufRead, BufReader, BufWriter, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::OnceLock;

use peng_core::{Category, Error};
use proptest::prelude::*;
use proptest::strategy::ValueTree;
use proptest::test_runner::{Config, FileFailurePersistence, RngSeed, TestRunner};

/// The label every body is checked under.
const LABEL: &str = "m/1_fuzz.up.sql";

/// The seed when `PROPTEST_RNG_SEED` is not set.
const DEFAULT_SEED: u64 = 24301;

/// How many differing inputs are shrunk and printed.
const MAX_REPORTED: usize = 5;

/// Shrinking steps per differing input.
const MAX_SHRINK_ITERS: u32 = 4096;

// ── configuration ────────────────────────────────────────────────

/// Proptest's configuration from the environment (`PROPTEST_CASES`,
/// `PROPTEST_RNG_SEED`, ...), with seed 24301 when none is given. Failing
/// cases of the properties are saved to
/// `rs/peng-core/proptest-regressions/fuzz_validator.txt` (proptest's
/// default looks for a `lib.rs` next to the test and finds none).
fn fuzz_config() -> Config {
    let mut config = Config {
        failure_persistence: Some(Box::new(FileFailurePersistence::Direct(
            "proptest-regressions/fuzz_validator.txt",
        ))),
        ..Config::default()
    };
    if std::env::var_os("PROPTEST_RNG_SEED").is_none() {
        config.rng_seed = RngSeed::Fixed(DEFAULT_SEED);
    }
    config
}

// ── the generator ────────────────────────────────────────────────

/// Words and fragments whose letters get a random case and, sometimes, one
/// tricky non-ASCII letter.
const WORDS: &[&str] = &[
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
    "CASE",
    "WHEN",
    "THEN",
    "ELSE",
    "CREATE",
    "TEMP",
    "TEMPORARY",
    "TRIGGER",
    "TRANSACTION",
    "DEFERRED",
    "IMMEDIATE",
    "SELECT",
    "INSERT",
    "ON",
    "t",
    "x",
    "main",
    "foreign_keys",
    "journal_mode",
    "synchronous",
    "locking_mode",
    "temp_store",
    "legacy_alter_table",
    "auto_vacuum",
    "page_size",
    "writable_schema",
    "defer_foreign_keys",
    "on",
    "off",
    "yes",
    "true",
    "no",
    "CREATE TEMP TRIGGER",
    "CREATE TRIGGER tr AFTER INSERT ON t BEGIN",
    "SELECT CASE WHEN 1 THEN 2 END",
    "PRAGMA foreign_keys",
    "PRAGMA main.journal_mode",
    "PRAGMA defer_foreign_keys = ON",
    "-- peng:foreign_keys off",
    "--peng:foreign_keys",
    "peng:foreign_keys",
];

/// Letters replaced by a non-ASCII look-alike: `ı` and `ſ` upper-case to
/// `I` and `S` in Go, `İ` and the Kelvin sign lower-case to `i` and `k`;
/// the others map to nothing ASCII (`ß` upper-cases to `SS` only with full
/// case mapping, `ﬁ` to `FI`).
const TRICKY: &[(char, &str)] = &[
    ('i', "\u{131}"),
    ('s', "\u{17F}"),
    ('i', "\u{130}"),
    ('k', "\u{212A}"),
    ('s', "\u{DF}"),
    ('f', "\u{FB01}"),
    ('e', "\u{E9}"),
    ('a', "\u{212B}"),
];

/// Whitespace and line breaks, as the lexer and `TrimSpace` see them.
const SPACES: &[&[u8]] = &[
    b" ",
    b"\n",
    b"\t",
    b"\r",
    b"\r\n",
    b"\x0c",
    b"\x0b",
    b"\xef\xbb\xbf",
    b"\xc2\x85",
    b"\xc2\xa0",
    b"\xe2\x80\xa8",
    b"\xe3\x80\x80",
];

/// Punctuation, quotes, brackets, literals and comments.
const PUNCT: &[&[u8]] = &[
    b";", b";", b".", b"(", b")", b"=", b",", b"*", b"/", b"-", b"'", b"\"", b"`", b"[", b"]",
    b"x'", b"X'", b"''", b"\"\"", b"``", b"--", b"/*", b"*/", b"'a'", b"\"on\"", b"[x]", b"x'00'",
];

/// Numbers and parameters.
const OTHER: &[&[u8]] = &[
    b"?", b"?1", b":x", b"@p", b"$v", b"1", b"0", b"1.5", b"1e3", b"0x1F", b"9.",
];

/// Non-ASCII letters, a lone BOM and invalid UTF-8.
const BYTES: &[&[u8]] = &[
    "\u{131}".as_bytes(),
    "\u{17F}".as_bytes(),
    "\u{130}".as_bytes(),
    "\u{212A}".as_bytes(),
    "\u{DF}".as_bytes(),
    "\u{E9}".as_bytes(),
    "\u{FB01}".as_bytes(),
    b"\xef\xbb\xbf",
    b"\xff",
    b"\x80",
    b"\xc3",
    b"\xc2",
    b"\xef\xbb",
    b"\xbb\xbf",
    b"\xed\xa0\x80",
    b"\xe2\x80",
    b"\x00",
];

/// `word` with each ASCII letter's case taken from `mask` and, when `sub`
/// names an entry of [`TRICKY`] whose letter occurs, its first occurrence
/// replaced.
fn twist(word: &str, mask: u32, sub: Option<usize>) -> Vec<u8> {
    let mut s: String = word
        .chars()
        .enumerate()
        .map(|(i, c)| {
            if mask >> (i % 24) & 1 == 1 {
                c.to_ascii_uppercase()
            } else {
                c.to_ascii_lowercase()
            }
        })
        .collect();
    if let Some(&(letter, with)) = sub.and_then(|i| TRICKY.get(i))
        && let Some(pos) = s.find(|c: char| c.eq_ignore_ascii_case(&letter))
    {
        s.replace_range(pos..pos + 1, with);
    }
    s.into_bytes()
}

/// Token slots per weight unit.
const SLOT: u16 = 64;

/// The token classes and their weights (in units of [`SLOT`] indexes).
const CLASSES: [(u16, &[&[u8]]); 4] = [(4, SPACES), (4, PUNCT), (1, OTHER), (2, BYTES)];

/// Weight of the twisted words.
const WORD_WEIGHT: u16 = 6;

/// The number of token indexes.
const TOKEN_INDEXES: u16 = SLOT * (WORD_WEIGHT + 4 + 4 + 1 + 2);

/// The token an index and a random word picks. Indexes below
/// `WORD_WEIGHT * SLOT` are words: the low 24 bits of `bits` set the case
/// of each letter, the top 8 bits pick a [`TRICKY`] substitution half of
/// the time. Smaller indexes and bits are simpler, so shrinking moves
/// towards lower-case plain words.
fn token(index: u16, bits: u32) -> Vec<u8> {
    let class = index / SLOT;
    let k = usize::from(index % SLOT);
    if class < WORD_WEIGHT {
        let word = WORDS[(usize::from(class) * usize::from(SLOT) + k) % WORDS.len()];
        let sub = ((bits >> 24) as usize % (2 * TRICKY.len())).checked_sub(TRICKY.len());
        return twist(word, bits & 0x00FF_FFFF, sub);
    }
    let mut unit = WORD_WEIGHT;
    for (weight, list) in CLASSES {
        if class < unit + weight {
            let n = usize::from(class - unit) * usize::from(SLOT) + k;
            return list[n % list.len()].to_vec();
        }
        unit += weight;
    }
    unreachable!("index {index} is below TOKEN_INDEXES")
}

/// A body: up to 48 tokens, concatenated with nothing in between (spaces
/// are tokens too, so words also run into each other). Tokens are drawn as
/// plain integers and mapped through a table: proptest's `prop_oneof!` is
/// an order of magnitude slower to generate in a debug build.
fn soup() -> impl Strategy<Value = Vec<u8>> {
    prop::collection::vec((0..TOKEN_INDEXES, any::<u32>()), 0..48)
        .prop_map(|v| v.into_iter().flat_map(|(i, b)| token(i, b)).collect())
}

// ── verdicts ─────────────────────────────────────────────────────

/// The three vector kinds a body goes through.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Kind {
    Validator,
    Directive,
    Empty,
}

const KINDS: [Kind; 3] = [Kind::Validator, Kind::Directive, Kind::Empty];

impl Kind {
    fn name(self) -> &'static str {
        match self {
            Kind::Validator => "validator",
            Kind::Directive => "directive",
            Kind::Empty => "empty",
        }
    }

    /// The response field that holds the result value, if any.
    fn value_key(self) -> Option<&'static str> {
        match self {
            Kind::Validator => None,
            Kind::Directive => Some("fk_off"),
            Kind::Empty => Some("empty"),
        }
    }
}

/// A projected response: what both engines must agree on.
#[derive(Debug, Clone, PartialEq, Eq)]
struct Verdict {
    ok: bool,
    value: Option<bool>,
    category: Option<String>,
    line: Option<u64>,
    what: Option<String>,
    message: Option<String>,
}

impl Verdict {
    fn ok(value: Option<bool>) -> Verdict {
        Verdict {
            ok: true,
            value,
            category: None,
            line: None,
            what: None,
            message: None,
        }
    }

    fn err(e: &Error) -> Verdict {
        Verdict {
            ok: false,
            value: None,
            category: Some(e.category.as_str().to_owned()),
            line: e.fields.line.map(u64::from),
            what: e.fields.what.clone(),
            message: Some(e.message.clone()),
        }
    }

    /// The verdict as a corpus `expect` object.
    fn expect_json(&self, kind: Kind) -> String {
        let mut s = format!("{{\"ok\":{}", self.ok);
        if let (Some(key), Some(v)) = (kind.value_key(), self.value) {
            let _ = write!(s, ",\"{key}\":{v}");
        }
        if !self.ok {
            s.push_str(",\"error\":{");
            let mut fields = Vec::new();
            if let Some(c) = &self.category {
                fields.push(format!("\"category\":{}", json_string(c)));
            }
            if let Some(l) = self.line {
                fields.push(format!("\"line\":{l}"));
            }
            if let Some(w) = &self.what {
                fields.push(format!("\"what\":{}", json_string(w)));
            }
            if let Some(m) = &self.message {
                fields.push(format!("\"message\":{}", json_string(m)));
            }
            s.push_str(&fields.join(","));
            s.push('}');
        }
        s.push('}');
        s
    }
}

/// The Rust engine's verdict.
fn rust_verdict(kind: Kind, body: &[u8]) -> Verdict {
    match kind {
        Kind::Validator => match peng_core::validate_migration_sql(LABEL, body) {
            Ok(()) => Verdict::ok(None),
            Err(e) => Verdict::err(&e),
        },
        Kind::Directive => match peng_core::foreign_keys_directive(LABEL, body) {
            Ok(off) => Verdict::ok(Some(off)),
            Err(e) => Verdict::err(&e),
        },
        Kind::Empty => Verdict::ok(Some(peng_core::is_effectively_empty(body))),
    }
}

/// A verdict from a `vectors --stdio` response line.
fn parse_verdict(kind: Kind, line: &str) -> Result<Verdict, String> {
    let Json::Obj(obj) = parse_json(line)? else {
        return Err("response is not an object".into());
    };
    let ok = match obj.get("ok") {
        Some(Json::Bool(b)) => *b,
        _ => return Err("response has no boolean \"ok\"".into()),
    };
    let value = match kind.value_key().and_then(|k| obj.get(k)) {
        Some(Json::Bool(b)) => Some(*b),
        Some(_) => return Err("result value is not a boolean".into()),
        None => None,
    };
    let mut v = Verdict {
        ok,
        value,
        category: None,
        line: None,
        what: None,
        message: None,
    };
    if let Some(Json::Obj(e)) = obj.get("error") {
        let s = |k: &str| match e.get(k) {
            Some(Json::Str(s)) => Some(s.clone()),
            _ => None,
        };
        v.category = s("category");
        v.what = s("what");
        v.message = s("message");
        v.line = match e.get("line") {
            Some(Json::Num(n)) => Some(*n as u64),
            _ => None,
        };
    }
    Ok(v)
}

/// One `vectors --stdio` request.
fn request(id: &str, kind: Kind, body: &[u8]) -> String {
    let mut s = format!("{{\"id\":\"{id}\",\"kind\":\"{}\"", kind.name());
    if kind != Kind::Empty {
        let _ = write!(s, ",\"label\":{}", json_string(LABEL));
    }
    let _ = write!(s, ",\"input_b64\":\"{}\"}}", b64(body));
    s
}

/// The kinds on which the engines disagree for `body`, with both verdicts.
type Mismatch = (Kind, Verdict, Verdict);

fn mismatches(body: &[u8], go: &[Verdict]) -> Vec<Mismatch> {
    KINDS
        .iter()
        .zip(go)
        .filter_map(|(&kind, g)| {
            let r = rust_verdict(kind, body);
            (r != *g || r.category.as_deref() == Some(Category::Internal.as_str()))
                .then(|| (kind, g.clone(), r))
        })
        .collect()
}

// ── pengoracle ───────────────────────────────────────────────────

/// `pengoracle`, built once per test process from this worktree.
fn pengoracle_bin() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let repo = Path::new(env!("CARGO_MANIFEST_DIR")).join("../..");
        let out = Path::new(env!("CARGO_TARGET_TMPDIR"))
            .join(format!("pengoracle-fuzz{}", std::env::consts::EXE_SUFFIX));
        let res = Command::new("go")
            .args(["build", "-tags=pengoracle", "-o"])
            .arg(&out)
            .arg("./internal/tools/pengoracle")
            .current_dir(&repo)
            .output();
        match res {
            Err(e) => panic!(
                "cannot run `go build` in {}: {e} (this test needs Go and never skips)",
                repo.display()
            ),
            Ok(o) if !o.status.success() => panic!(
                "go build -tags=pengoracle ./internal/tools/pengoracle failed: {}\n{}",
                o.status,
                String::from_utf8_lossy(&o.stderr)
            ),
            Ok(_) => out,
        }
    })
}

/// A long-lived `pengoracle vectors --stdio`.
struct Oracle {
    child: Child,
    stdin: ChildStdin,
    stdout: BufReader<ChildStdout>,
    next_id: u64,
}

impl Oracle {
    fn start() -> Oracle {
        let bin = pengoracle_bin();
        let mut child = Command::new(bin)
            .args(["vectors", "--stdio"])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::inherit())
            .spawn()
            .unwrap_or_else(|e| panic!("cannot start {}: {e}", bin.display()));
        let stdin = child.stdin.take().expect("piped stdin");
        let stdout = BufReader::new(child.stdout.take().expect("piped stdout"));
        Oracle {
            child,
            stdin,
            stdout,
            next_id: 0,
        }
    }

    /// Go's verdicts for every kind of every body, sent as one batch (a
    /// writer thread feeds the requests while this thread reads).
    fn verdicts(&mut self, bodies: &[Vec<u8>]) -> Vec<Vec<Verdict>> {
        let base = self.next_id;
        self.next_id += (bodies.len() * KINDS.len()) as u64;
        let requests: Vec<(String, Kind)> = bodies
            .iter()
            .enumerate()
            .flat_map(|(i, body)| {
                KINDS.iter().enumerate().map(move |(k, &kind)| {
                    let id = format!("f{}", base + (i * KINDS.len() + k) as u64);
                    (request(&id, kind, body), kind)
                })
            })
            .collect();
        let stdin = &mut self.stdin;
        let stdout = &mut self.stdout;
        let lines = std::thread::scope(|s| {
            let reqs = &requests;
            let writer = s.spawn(move || -> std::io::Result<()> {
                let mut w = BufWriter::new(stdin);
                for (r, _) in reqs {
                    w.write_all(r.as_bytes())?;
                    w.write_all(b"\n")?;
                }
                w.flush()
            });
            let mut lines = Vec::with_capacity(requests.len());
            for _ in 0..requests.len() {
                let mut line = String::new();
                let n = stdout
                    .read_line(&mut line)
                    .expect("reading pengoracle's output");
                assert!(n > 0, "pengoracle closed its output early");
                lines.push(line);
            }
            writer
                .join()
                .expect("writer thread")
                .expect("writing to pengoracle");
            lines
        });
        let mut out: Vec<Vec<Verdict>> = Vec::with_capacity(bodies.len());
        for (n, ((req, kind), line)) in requests.iter().zip(&lines).enumerate() {
            let id = format!("\"id\":\"f{}\"", base + n as u64);
            assert!(
                line.contains(&id),
                "pengoracle answered out of order: request {req}, response {line}"
            );
            let v = parse_verdict(*kind, line.trim_end())
                .unwrap_or_else(|e| panic!("bad pengoracle response {line:?}: {e}"));
            if n % KINDS.len() == 0 {
                out.push(Vec::with_capacity(KINDS.len()));
            }
            out.last_mut().expect("pushed above").push(v);
        }
        out
    }

    /// Whether the engines disagree on `body`.
    fn differs(&mut self, body: &[u8]) -> bool {
        let go = self.verdicts(&[body.to_vec()]);
        !mismatches(body, &go[0]).is_empty()
    }
}

impl Drop for Oracle {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

// ── shrinking and reporting ──────────────────────────────────────

/// Shrinks a differing case with proptest's value tree (as its runner
/// does), then drops single bytes while the difference stays.
fn shrink(tree: &mut impl ValueTree<Value = Vec<u8>>, oracle: &mut Oracle) -> Vec<u8> {
    let mut best = tree.current();
    let mut iters = 0;
    if tree.simplify() {
        while iters < MAX_SHRINK_ITERS {
            iters += 1;
            let cur = tree.current();
            if oracle.differs(&cur) {
                best = cur;
                if !tree.simplify() {
                    break;
                }
            } else if !tree.complicate() {
                break;
            }
        }
    }
    let mut i = best.len();
    while i > 0 {
        i -= 1;
        let mut cand = best.clone();
        cand.remove(i);
        if oracle.differs(&cand) {
            best = cand;
            i = i.min(best.len());
        }
    }
    best
}

/// The report for one minimized body: a `FUZZ-VECTOR` line per differing
/// kind (corpus vector format, Go's response as the expectation) and the
/// Rust engine's response.
fn describe(body: &[u8], oracle: &mut Oracle) -> String {
    let go = oracle.verdicts(&[body.to_vec()]);
    let sum = fnv64(body);
    let mut s = format!("input {:?} (base64 {})\n", Bytes(body), b64(body));
    for (kind, g, r) in mismatches(body, &go[0]) {
        let mut request = String::from("{");
        if kind != Kind::Empty {
            let _ = write!(request, "\"label\":{},", json_string(LABEL));
        }
        let _ = write!(request, "\"input_b64\":\"{}\"}}", b64(body));
        let _ = writeln!(
            s,
            "FUZZ-VECTOR {{\"kind\":\"{}\",\"case\":{{\"id\":\"fuzz-{}\",\"platform\":\"any\",\"request\":{request},\"expect\":{}}}}}",
            kind.name(),
            sum,
            g.expect_json(kind)
        );
        let _ = writeln!(s, "  rust: {}", r.expect_json(kind));
    }
    s
}

/// A short stable id for a body (64-bit FNV-1a, hex).
fn fnv64(body: &[u8]) -> String {
    let h = body.iter().fold(0xcbf2_9ce4_8422_2325_u64, |h, &b| {
        (h ^ u64::from(b)).wrapping_mul(0x0000_0100_0000_01b3)
    });
    format!("{h:016x}")
}

/// Bytes shown as a Rust byte string.
struct Bytes<'a>(&'a [u8]);

impl std::fmt::Debug for Bytes<'_> {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("b\"")?;
        for &b in self.0 {
            write!(f, "{}", std::ascii::escape_default(b))?;
        }
        f.write_str("\"")
    }
}

// ── the differential test ────────────────────────────────────────

#[test]
fn token_soup_matches_go_engine() {
    let config = fuzz_config();
    let cases = config.cases as usize;
    let strategy = soup();

    // Generate every body first; the value trees are not kept (50,000 of
    // them would not fit comfortably), a differing case's tree is
    // regenerated from the same seed for shrinking.
    let mut runner = TestRunner::new(config.clone());
    let bodies: Vec<Vec<u8>> = (0..cases)
        .map(|_| {
            strategy
                .new_tree(&mut runner)
                .expect("generating a body")
                .current()
        })
        .collect();

    let mut oracle = Oracle::start();
    let go = oracle.verdicts(&bodies);
    let failing: Vec<usize> = (0..cases)
        .filter(|&i| !mismatches(&bodies[i], &go[i]).is_empty())
        .collect();
    if failing.is_empty() {
        return;
    }

    let mut report = String::new();
    let mut runner = TestRunner::new(config);
    let mut next = 0;
    let mut seen = Vec::new();
    for &i in failing.iter().take(MAX_REPORTED) {
        let mut tree = loop {
            let t = strategy.new_tree(&mut runner).expect("regenerating");
            next += 1;
            if next == i + 1 {
                break t;
            }
        };
        assert_eq!(tree.current(), bodies[i], "regeneration is deterministic");
        let min = shrink(&mut tree, &mut oracle);
        if seen.contains(&min) {
            let _ = writeln!(report, "case {i}: shrinks to the same input as above");
            continue;
        }
        let _ = writeln!(report, "case {i}:");
        report.push_str(&describe(&min, &mut oracle));
        seen.push(min);
    }
    panic!(
        "{} of {cases} generated bodies get a different response from the Rust and the Go engine \
         (the first {} shrunk below; FUZZ-VECTOR lines carry Go's response as the expectation):\n{report}",
        failing.len(),
        failing.len().min(MAX_REPORTED)
    );
}

// ── properties of the Rust functions ─────────────────────────────

/// The line count of a body, as the lexer counts lines.
fn lines(body: &[u8]) -> u32 {
    1 + body.iter().filter(|&&b| b == b'\n').count() as u32
}

/// Checks the shape of a validator or directive error.
fn check_error(e: &Error, want: Category, body: &[u8]) -> Result<(), TestCaseError> {
    prop_assert_eq!(e.category, want, "{}", e.message);
    let line = e.fields.line;
    prop_assert!(line.is_some(), "no line: {}", e.message);
    let line = line.unwrap_or_default();
    prop_assert!(
        (1..=lines(body)).contains(&line),
        "line {} out of range: {}",
        line,
        e.message
    );
    let prefix = format!("{LABEL}:{line}: ");
    prop_assert!(
        e.message.starts_with(&prefix),
        "message does not start with {:?}: {}",
        prefix,
        e.message
    );
    Ok(())
}

proptest! {
    #![proptest_config(fuzz_config())]

    #[test]
    fn errors_are_well_formed(body in soup()) {
        if let Err(e) = peng_core::validate_migration_sql(LABEL, &body) {
            check_error(&e, Category::Validation, &body)?;
        }
        if let Err(e) = peng_core::foreign_keys_directive(LABEL, &body) {
            check_error(&e, Category::Directive, &body)?;
        }
    }

    #[test]
    fn empty_bodies_pass_the_validator(body in soup()) {
        if peng_core::is_effectively_empty(&body) {
            prop_assert_eq!(peng_core::validate_migration_sql(LABEL, &body), Ok(()));
        }
    }

    #[test]
    fn trailing_newline_changes_nothing(body in soup()) {
        let mut more = body.clone();
        more.push(b'\n');
        prop_assert_eq!(
            peng_core::validate_migration_sql(LABEL, &body),
            peng_core::validate_migration_sql(LABEL, &more)
        );
        prop_assert_eq!(
            peng_core::foreign_keys_directive(LABEL, &body),
            peng_core::foreign_keys_directive(LABEL, &more)
        );
        prop_assert_eq!(
            peng_core::is_effectively_empty(&body),
            peng_core::is_effectively_empty(&more)
        );
    }

    #[test]
    fn leading_newline_shifts_validator_lines(body in soup()) {
        let mut more = vec![b'\n'];
        more.extend_from_slice(&body);
        match (
            peng_core::validate_migration_sql(LABEL, &body),
            peng_core::validate_migration_sql(LABEL, &more),
        ) {
            (Ok(()), Ok(())) => {}
            (Err(a), Err(b)) => {
                let (la, lb) = (a.fields.line.unwrap_or(0), b.fields.line.unwrap_or(0));
                prop_assert_eq!(la + 1, lb);
                let tail_a = a.message.strip_prefix(&format!("{LABEL}:{la}: ")).map(str::to_owned);
                let tail_b = b.message.strip_prefix(&format!("{LABEL}:{lb}: ")).map(str::to_owned);
                prop_assert!(tail_a.is_some());
                prop_assert_eq!(tail_a, tail_b);
                prop_assert_eq!(a.fields.what, b.fields.what);
            }
            (a, b) => prop_assert!(false, "{:?} became {:?}", a, b),
        }
    }
}

// ── JSON and base64 helpers (peng-core has no serde_json) ───────

/// Standard base64 with padding.
fn b64(bytes: &[u8]) -> String {
    const ALPHABET: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(bytes.len().div_ceil(3) * 4);
    for chunk in bytes.chunks(3) {
        let n = chunk
            .iter()
            .enumerate()
            .fold(0u32, |n, (i, &b)| n | u32::from(b) << (16 - 8 * i));
        for i in 0..4 {
            if i <= chunk.len() {
                out.push(char::from(ALPHABET[(n >> (18 - 6 * i) & 63) as usize]));
            } else {
                out.push('=');
            }
        }
    }
    out
}

/// A JSON string literal.
fn json_string(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            c if u32::from(c) < 0x20 || c == '\u{7f}' => {
                let _ = write!(out, "\\u{:04x}", u32::from(c));
            }
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

/// A parsed JSON value.
#[derive(Debug, Clone, PartialEq)]
enum Json {
    Null,
    Bool(bool),
    Num(f64),
    Str(String),
    Arr(Vec<Json>),
    Obj(BTreeMap<String, Json>),
}

fn parse_json(s: &str) -> Result<Json, String> {
    let mut p = JsonParser {
        s: s.as_bytes(),
        i: 0,
    };
    let v = p.value()?;
    p.ws();
    if p.i != p.s.len() {
        return Err(format!("trailing data at byte {}", p.i));
    }
    Ok(v)
}

struct JsonParser<'a> {
    s: &'a [u8],
    i: usize,
}

impl JsonParser<'_> {
    fn ws(&mut self) {
        while self.i < self.s.len() && matches!(self.s[self.i], b' ' | b'\t' | b'\n' | b'\r') {
            self.i += 1;
        }
    }

    fn peek(&self) -> Option<u8> {
        self.s.get(self.i).copied()
    }

    fn eat(&mut self, lit: &str) -> Result<(), String> {
        if self.s[self.i..].starts_with(lit.as_bytes()) {
            self.i += lit.len();
            Ok(())
        } else {
            Err(format!("expected {lit:?} at byte {}", self.i))
        }
    }

    fn value(&mut self) -> Result<Json, String> {
        self.ws();
        match self.peek() {
            Some(b'{') => {
                self.i += 1;
                let mut m = BTreeMap::new();
                self.ws();
                if self.peek() == Some(b'}') {
                    self.i += 1;
                    return Ok(Json::Obj(m));
                }
                loop {
                    self.ws();
                    let k = self.string()?;
                    self.ws();
                    self.eat(":")?;
                    let v = self.value()?;
                    m.insert(k, v);
                    self.ws();
                    match self.peek() {
                        Some(b',') => self.i += 1,
                        Some(b'}') => {
                            self.i += 1;
                            return Ok(Json::Obj(m));
                        }
                        _ => return Err(format!("bad object at byte {}", self.i)),
                    }
                }
            }
            Some(b'[') => {
                self.i += 1;
                let mut a = Vec::new();
                self.ws();
                if self.peek() == Some(b']') {
                    self.i += 1;
                    return Ok(Json::Arr(a));
                }
                loop {
                    a.push(self.value()?);
                    self.ws();
                    match self.peek() {
                        Some(b',') => self.i += 1,
                        Some(b']') => {
                            self.i += 1;
                            return Ok(Json::Arr(a));
                        }
                        _ => return Err(format!("bad array at byte {}", self.i)),
                    }
                }
            }
            Some(b'"') => self.string().map(Json::Str),
            Some(b't') => self.eat("true").map(|()| Json::Bool(true)),
            Some(b'f') => self.eat("false").map(|()| Json::Bool(false)),
            Some(b'n') => self.eat("null").map(|()| Json::Null),
            Some(b'-' | b'0'..=b'9') => {
                let start = self.i;
                while matches!(
                    self.peek(),
                    Some(b'-' | b'+' | b'.' | b'e' | b'E' | b'0'..=b'9')
                ) {
                    self.i += 1;
                }
                let text =
                    std::str::from_utf8(&self.s[start..self.i]).map_err(|e| e.to_string())?;
                text.parse()
                    .map(Json::Num)
                    .map_err(|e| format!("bad number {text:?}: {e}"))
            }
            _ => Err(format!("unexpected input at byte {}", self.i)),
        }
    }

    fn hex4(&mut self) -> Result<u32, String> {
        let h = self
            .s
            .get(self.i..self.i + 4)
            .and_then(|h| std::str::from_utf8(h).ok())
            .and_then(|h| u32::from_str_radix(h, 16).ok())
            .ok_or_else(|| format!("bad \\u escape at byte {}", self.i))?;
        self.i += 4;
        Ok(h)
    }

    fn string(&mut self) -> Result<String, String> {
        self.eat("\"")?;
        let mut out = Vec::new();
        loop {
            let Some(c) = self.peek() else {
                return Err("unterminated string".into());
            };
            self.i += 1;
            match c {
                b'"' => break,
                b'\\' => {
                    let Some(e) = self.peek() else {
                        return Err("unterminated escape".into());
                    };
                    self.i += 1;
                    let ch = match e {
                        b'"' => '"',
                        b'\\' => '\\',
                        b'/' => '/',
                        b'b' => '\u{8}',
                        b'f' => '\u{c}',
                        b'n' => '\n',
                        b'r' => '\r',
                        b't' => '\t',
                        b'u' => {
                            let hi = self.hex4()?;
                            let cp = if (0xD800..0xDC00).contains(&hi)
                                && self.s[self.i..].starts_with(b"\\u")
                            {
                                self.i += 2;
                                let lo = self.hex4()?;
                                0x10000 + ((hi - 0xD800) << 10) + (lo.wrapping_sub(0xDC00) & 0x3FF)
                            } else {
                                hi
                            };
                            char::from_u32(cp).unwrap_or('\u{FFFD}')
                        }
                        _ => return Err(format!("bad escape at byte {}", self.i)),
                    };
                    let mut buf = [0u8; 4];
                    out.extend_from_slice(ch.encode_utf8(&mut buf).as_bytes());
                }
                c => out.push(c),
            }
        }
        String::from_utf8(out).map_err(|e| e.to_string())
    }
}

#[test]
fn helpers_round_trip() {
    assert_eq!(b64(b""), "");
    assert_eq!(b64(b"f"), "Zg==");
    assert_eq!(b64(b"fo"), "Zm8=");
    assert_eq!(b64(b"foo"), "Zm9v");
    assert_eq!(b64(b"\xef\xbb\xbf--"), "77u/LS0=");
    let v = parse_json(
        r#"{"a":[1,-2.5e1,true,false,null],"b":"x\"\\\u00e9\ud83d\ude00\ufffd","c":{}}"#,
    )
    .expect("parses");
    let Json::Obj(m) = v else {
        panic!("not an object")
    };
    assert_eq!(
        m["a"],
        Json::Arr(vec![
            Json::Num(1.0),
            Json::Num(-25.0),
            Json::Bool(true),
            Json::Bool(false),
            Json::Null
        ])
    );
    assert_eq!(m["b"], Json::Str("x\"\\\u{e9}\u{1F600}\u{FFFD}".into()));
    assert_eq!(m["c"], Json::Obj(BTreeMap::new()));
    assert_eq!(json_string("a\"\n\u{e9}"), "\"a\\\"\\u000a\u{e9}\"");
    assert_eq!(twist("commit", 0b11, Some(0)), "COmm\u{131}t".as_bytes());
    assert_eq!(twist("PRAGMA", 0, None), b"pragma");
}
