//! The `peng-conformance` binary. Command shapes (frozen; the task
//! contracts in `.agents/tasks/` call them):
//!
//! ```text
//! peng-conformance run     --engine <spec> [--corpus <dir>] [--kinds k1,k2] [--filter s]
//! peng-conformance digest  --engine <spec> [--corpus <dir>] [--kinds k1,k2]
//! peng-conformance mutants --engine <spec> [--corpus <dir>] --faults f1,f2|all
//! peng-conformance output-mutants --engine <spec> [--corpus <dir>]
//! ```
//!
//! - `--corpus` defaults to `../corpus` (relative to `rs/`).
//! - `--kinds` takes vector kinds and `scenario`; absent means all.
//! - `run` prints a line per case (`PASS`/`FAIL kind/id: detail`) and a
//!   summary; exit 0 when every case passed, 1 otherwise.
//! - `digest` prints the sorted digest lines of `corpus/README.md` and
//!   exits 0 even when cases fail (the verifier compares the lines), but
//!   exits 1 when the engine cannot be driven at all.
//! - `mutants` runs the corpus once per planted fault (`PENG_FAULT=<f>`
//!   on an engine built with `--features faults`) and exits 0 only when
//!   every named fault makes at least one case fail; it prints, per fault,
//!   the cases that caught it.
//! - `output-mutants` does the same for every `OutputMutant` wrapped
//!   around the engine.
//! - Engine specs: `cmd:<path>` (a program implementing the CLI contract),
//!   `node:<addon path>` (`node rs/node-shim/cli.js` with
//!   `PENG_NODE_ADDON`).
//! - Exit 2 on usage errors.
//!
//! Details this implementation adds:
//!
//! - Selecting no case at all (an empty corpus, `--kinds` or `--filter`
//!   that match nothing) is a failure (exit 1), never a pass.
//! - `mutants` and `output-mutants` first run the unmodified engine (the
//!   baseline). A fault or mutant is caught by a case that is `ok` on the
//!   baseline and not `ok` with the fault (or by the engine becoming
//!   impossible to drive), so a case that already fails cannot catch
//!   anything; the baseline summary and its failing cases are printed
//!   (`BASELINE ...` lines). A baseline that cannot be driven at all is
//!   exit 1.
//! - `PENG_CONFORMANCE_TIMEOUT_MS` overrides the per-process timeout
//!   (default 120000 ms; the process is killed and the run fails).

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::time::Duration;

use peng_conformance::{
    CaseResult, CliEngine, Engine, EngineError, MutantEngine, OutputMutant, digest_lines,
    run_scenarios, run_vectors,
};
use peng_core::faults::Fault;

const VECTOR_KINDS: [&str; 9] = [
    "filename",
    "checksum",
    "applied_at",
    "empty",
    "validator",
    "directive",
    "dsn",
    "fk_encode",
    "collect",
];

const DEFAULT_TIMEOUT_MS: u64 = 120_000;

const USAGE: &str = "usage:
  peng-conformance run     --engine <spec> [--corpus <dir>] [--kinds k1,k2] [--filter s]
  peng-conformance digest  --engine <spec> [--corpus <dir>] [--kinds k1,k2]
  peng-conformance mutants --engine <spec> [--corpus <dir>] --faults f1,f2|all
  peng-conformance output-mutants --engine <spec> [--corpus <dir>]
engine specs: cmd:<program>, node:<addon path>";

struct Usage(String);

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match real_main(&args) {
        Ok(code) => code,
        Err(Usage(msg)) => {
            eprintln!("peng-conformance: {msg}\n{USAGE}");
            ExitCode::from(2)
        }
    }
}

/// Which cases to run.
struct Selection {
    /// `None`: no vectors; `Some(empty)`: every kind.
    vector_kinds: Option<Vec<String>>,
    scenarios: bool,
    filter: Option<String>,
}

fn real_main(args: &[String]) -> Result<ExitCode, Usage> {
    let Some((command, rest)) = args.split_first() else {
        return Err(Usage("no command".into()));
    };
    let allowed: &[&str] = match command.as_str() {
        "run" => &["engine", "corpus", "kinds", "filter"],
        "digest" => &["engine", "corpus", "kinds"],
        "mutants" => &["engine", "corpus", "faults"],
        "output-mutants" => &["engine", "corpus"],
        "-h" | "--help" | "help" => {
            println!("{USAGE}");
            return Ok(ExitCode::SUCCESS);
        }
        other => return Err(Usage(format!("unknown command {other:?}"))),
    };
    let flags = parse_flags(rest, allowed)?;
    let engine = parse_engine(
        flags
            .get("engine")
            .ok_or_else(|| Usage("--engine is required".into()))?,
    )?;
    let corpus = PathBuf::from(flags.get("corpus").map_or("../corpus", String::as_str));
    let sel = selection(flags.get("kinds"), flags.get("filter").cloned())?;
    Ok(match command.as_str() {
        "run" => cmd_run(&engine, &corpus, &sel),
        "digest" => cmd_digest(&engine, &corpus, &sel),
        "mutants" => {
            let faults = parse_faults(
                flags
                    .get("faults")
                    .ok_or_else(|| Usage("--faults is required".into()))?,
            )?;
            cmd_mutants(&engine, &corpus, &faults)
        }
        _ => cmd_output_mutants(&engine, &corpus),
    })
}

fn parse_flags(args: &[String], allowed: &[&str]) -> Result<BTreeMap<String, String>, Usage> {
    let mut out = BTreeMap::new();
    let mut it = args.iter();
    while let Some(a) = it.next() {
        let Some(name) = a.strip_prefix("--") else {
            return Err(Usage(format!("unexpected argument {a:?}")));
        };
        let (name, value) = match name.split_once('=') {
            Some((n, v)) => (n.to_owned(), v.to_owned()),
            None => (
                name.to_owned(),
                it.next()
                    .ok_or_else(|| Usage(format!("--{name} needs a value")))?
                    .clone(),
            ),
        };
        if !allowed.contains(&name.as_str()) {
            return Err(Usage(format!("unknown flag --{name}")));
        }
        if out.insert(name.clone(), value).is_some() {
            return Err(Usage(format!("--{name} given twice")));
        }
    }
    Ok(out)
}

fn timeout() -> Result<Duration, Usage> {
    match std::env::var("PENG_CONFORMANCE_TIMEOUT_MS") {
        Err(_) => Ok(Duration::from_millis(DEFAULT_TIMEOUT_MS)),
        Ok(s) => s
            .parse::<u64>()
            .ok()
            .filter(|&ms| ms > 0)
            .map(Duration::from_millis)
            .ok_or_else(|| Usage(format!("bad PENG_CONFORMANCE_TIMEOUT_MS {s:?}"))),
    }
}

/// A path made absolute, so it survives the engine's working directory
/// being the case root.
fn absolute(p: &str) -> Result<PathBuf, Usage> {
    std::path::absolute(p).map_err(|e| Usage(format!("bad path {p:?}: {e}")))
}

fn parse_engine(spec: &str) -> Result<CliEngine, Usage> {
    let timeout = timeout()?;
    if let Some(p) = spec.strip_prefix("cmd:").filter(|p| !p.is_empty()) {
        // A bare name is looked up on PATH; anything with a separator is
        // a path.
        let program = if p.contains('/') || p.contains(std::path::MAIN_SEPARATOR) {
            absolute(p)?
        } else {
            PathBuf::from(p)
        };
        return Ok(CliEngine {
            label: "cmd".into(),
            program,
            prefix_args: Vec::new(),
            env: Vec::new(),
            timeout,
        });
    }
    if let Some(addon) = spec.strip_prefix("node:").filter(|p| !p.is_empty()) {
        let shim = Path::new(env!("CARGO_MANIFEST_DIR")).join("../node-shim/cli.js");
        return Ok(CliEngine {
            label: "node".into(),
            program: PathBuf::from("node"),
            prefix_args: vec![shim.to_string_lossy().into_owned()],
            env: vec![(
                "PENG_NODE_ADDON".into(),
                absolute(addon)?.to_string_lossy().into_owned(),
            )],
            timeout,
        });
    }
    Err(Usage(format!(
        "bad engine spec {spec:?} (want cmd:<program> or node:<addon path>)"
    )))
}

fn selection(kinds: Option<&String>, filter: Option<String>) -> Result<Selection, Usage> {
    let Some(kinds) = kinds else {
        return Ok(Selection {
            vector_kinds: Some(Vec::new()),
            scenarios: true,
            filter,
        });
    };
    let mut vector_kinds = Vec::new();
    let mut scenarios = false;
    for k in kinds.split(',').map(str::trim) {
        if k == "scenario" {
            scenarios = true;
        } else if VECTOR_KINDS.contains(&k) {
            if !vector_kinds.iter().any(|x| x == k) {
                vector_kinds.push(k.to_owned());
            }
        } else {
            return Err(Usage(format!("unknown kind {k:?}")));
        }
    }
    Ok(Selection {
        vector_kinds: (!vector_kinds.is_empty()).then_some(vector_kinds),
        scenarios,
        filter,
    })
}

fn parse_faults(s: &str) -> Result<Vec<Fault>, Usage> {
    if s.trim() == "all" {
        return Ok(Fault::ALL.to_vec());
    }
    let mut out = Vec::new();
    for name in s.split(',').map(str::trim) {
        let f = Fault::parse(name).ok_or_else(|| Usage(format!("unknown fault {name:?}")))?;
        if !out.contains(&f) {
            out.push(f);
        }
    }
    Ok(out)
}

/// One corpus run, vectors and scenarios separately so one part that
/// cannot be driven does not hide the other's results.
struct Run {
    parts: Vec<(&'static str, Result<Vec<CaseResult>, EngineError>)>,
}

impl Run {
    fn cases(&self) -> impl Iterator<Item = &CaseResult> {
        self.parts
            .iter()
            .filter_map(|(_, r)| r.as_ref().ok())
            .flatten()
    }

    fn errors(&self) -> impl Iterator<Item = (&'static str, &EngineError)> {
        self.parts
            .iter()
            .filter_map(|(n, r)| r.as_ref().err().map(|e| (*n, e)))
    }

    /// Every case, or the first reason the run is unusable.
    fn all(&self) -> Result<Vec<&CaseResult>, String> {
        if let Some((part, e)) = self.errors().next() {
            return Err(format!("{part}: {e}"));
        }
        let cases: Vec<&CaseResult> = self.cases().collect();
        if cases.is_empty() {
            return Err("no case ran: the selection matched nothing".into());
        }
        Ok(cases)
    }
}

fn run_corpus(engine: &dyn Engine, corpus: &Path, sel: &Selection) -> Run {
    let mut parts = Vec::new();
    if let Some(kinds) = &sel.vector_kinds {
        let k: Vec<&str> = kinds.iter().map(String::as_str).collect();
        let mut r = run_vectors(engine, corpus, &k);
        if let (Ok(cases), Some(f)) = (&mut r, &sel.filter) {
            cases.retain(|c| c.id.contains(f.as_str()));
        }
        parts.push(("vectors", r));
    }
    if sel.scenarios {
        parts.push((
            "scenarios",
            run_scenarios(engine, corpus, sel.filter.as_deref()),
        ));
    }
    Run { parts }
}

fn sorted(mut cases: Vec<&CaseResult>) -> Vec<&CaseResult> {
    cases.sort_by(|a, b| (&a.kind, &a.id).cmp(&(&b.kind, &b.id)));
    cases
}

fn cmd_run(engine: &dyn Engine, corpus: &Path, sel: &Selection) -> ExitCode {
    let run = run_corpus(engine, corpus, sel);
    let cases = match run.all() {
        Ok(c) => c,
        Err(e) => {
            eprintln!("peng-conformance: {e}");
            return ExitCode::FAILURE;
        }
    };
    let mut failed = 0;
    let total = cases.len();
    for c in sorted(cases) {
        if c.passed() {
            println!("PASS {}/{}", c.kind, c.id);
        } else {
            failed += 1;
            println!("FAIL {}/{}: {}: {}", c.kind, c.id, c.outcome, c.detail);
        }
    }
    println!(
        "{} cases on engine {}: {} passed, {failed} failed",
        total,
        engine.name(),
        total - failed
    );
    if failed == 0 {
        ExitCode::SUCCESS
    } else {
        ExitCode::FAILURE
    }
}

fn cmd_digest(engine: &dyn Engine, corpus: &Path, sel: &Selection) -> ExitCode {
    let run = run_corpus(engine, corpus, sel);
    let cases = match run.all() {
        Ok(c) => c,
        Err(e) => {
            eprintln!("peng-conformance: {e}");
            return ExitCode::FAILURE;
        }
    };
    let failed: Vec<&&CaseResult> = cases.iter().filter(|c| !c.passed()).collect();
    for c in &failed {
        eprintln!("FAIL {}/{}: {}: {}", c.kind, c.id, c.outcome, c.detail);
    }
    eprintln!("{} cases, {} failed", cases.len(), failed.len());
    let owned: Vec<CaseResult> = cases.into_iter().cloned().collect();
    print!("{}", digest_lines(&owned));
    ExitCode::SUCCESS
}

/// The cases that catch a mutant: `ok` on the baseline, not `ok` now; or
/// a part of the corpus the mutant made impossible to drive.
fn catching(baseline: &BTreeMap<String, bool>, run: &Run) -> Vec<String> {
    let mut out: Vec<String> = run
        .cases()
        .filter(|c| !c.passed() && baseline.get(&key(c)) == Some(&true))
        .map(|c| format!("{} ({})", key(c), c.outcome))
        .collect();
    out.sort();
    for (part, e) in run.errors() {
        out.push(format!("{part}: engine error: {e}"));
    }
    out
}

fn key(c: &CaseResult) -> String {
    format!("{}/{}", c.kind, c.id)
}

/// Runs the baseline; `None` (after printing why) when it is unusable.
fn baseline(engine: &dyn Engine, corpus: &Path, sel: &Selection) -> Option<BTreeMap<String, bool>> {
    let run = run_corpus(engine, corpus, sel);
    if let Some((part, e)) = run.errors().next() {
        eprintln!("peng-conformance: baseline {part}: {e}");
        return None;
    }
    let map: BTreeMap<String, bool> = run.cases().map(|c| (key(c), c.passed())).collect();
    let passing = map.values().filter(|&&p| p).count();
    println!(
        "BASELINE engine {}: {} cases, {passing} pass, {} fail",
        engine.name(),
        map.len(),
        map.len() - passing
    );
    let mut failing: Vec<&CaseResult> = run.cases().filter(|c| !c.passed()).collect();
    failing.sort_by_key(|c| key(c));
    for c in failing {
        println!(
            "BASELINE FAIL {} ({}): cannot catch anything: {}",
            key(c),
            c.outcome,
            c.detail
        );
    }
    if passing == 0 {
        eprintln!("peng-conformance: no case passes on the baseline; nothing can catch a mutant");
        return None;
    }
    Some(map)
}

fn whole_corpus() -> Selection {
    Selection {
        vector_kinds: Some(Vec::new()),
        scenarios: true,
        filter: None,
    }
}

fn report(results: &[(String, Vec<String>)]) -> ExitCode {
    let mut missed = BTreeSet::new();
    for (name, caught_by) in results {
        if caught_by.is_empty() {
            println!("MISSED {name}");
            missed.insert(name.as_str());
        } else {
            println!("CAUGHT {name}: {}", caught_by.join(", "));
        }
    }
    println!(
        "{} of {} caught",
        results.len() - missed.len(),
        results.len()
    );
    if missed.is_empty() {
        ExitCode::SUCCESS
    } else {
        ExitCode::FAILURE
    }
}

fn cmd_mutants(engine: &CliEngine, corpus: &Path, faults: &[Fault]) -> ExitCode {
    let sel = whole_corpus();
    let Some(base) = baseline(engine, corpus, &sel) else {
        return ExitCode::FAILURE;
    };
    let mut results = Vec::new();
    for f in faults {
        let mut e = engine.clone();
        e.label = format!("{}+{}", engine.label, f.name());
        e.env.push(("PENG_FAULT".into(), f.name().into()));
        let run = run_corpus(&e, corpus, &sel);
        results.push((f.name().to_owned(), catching(&base, &run)));
    }
    report(&results)
}

fn cmd_output_mutants(engine: &CliEngine, corpus: &Path) -> ExitCode {
    let sel = whole_corpus();
    let Some(base) = baseline(engine, corpus, &sel) else {
        return ExitCode::FAILURE;
    };
    let mut results = Vec::new();
    for m in OutputMutant::ALL {
        let e = MutantEngine {
            inner: engine.clone(),
            mutant: m,
        };
        let run = run_corpus(&e, corpus, &sel);
        results.push((format!("{m:?}"), catching(&base, &run)));
    }
    report(&results)
}
