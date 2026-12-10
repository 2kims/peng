//! The runner against `pengoracle` (the Go engine behind the CLI
//! contract), plus fake engines that prove it fails loudly.
//!
//! `pengoracle` is built with `go build -tags=pengoracle`; a missing Go
//! toolchain fails these tests, it never skips them. The fake engines are
//! `tests/fixtures/fake-engine.js`, run with `node`.

use std::path::{Path, PathBuf};
use std::process::{Command, Output};
use std::sync::OnceLock;
use std::time::{Duration, Instant};

use peng_conformance::{
    CaseResult, CliEngine, Engine, MutantEngine, OutputMutant, digest_lines, run_scenarios,
    run_vectors,
};
use serde_json::json;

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

fn repo() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../..")
}

fn corpus() -> PathBuf {
    repo().join("corpus")
}

fn fixture(name: &str) -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures")
        .join(name)
}

/// Builds `pengoracle` once per test process. Several test processes may
/// build at once: each writes its own file and renames it into place.
fn oracle_path() -> &'static Path {
    static PATH: OnceLock<PathBuf> = OnceLock::new();
    PATH.get_or_init(|| {
        let dir = Path::new(env!("CARGO_TARGET_TMPDIR"));
        let out = dir.join(format!("pengoracle{}", std::env::consts::EXE_SUFFIX));
        let tmp = dir.join(format!(
            "pengoracle-{}{}",
            std::process::id(),
            std::env::consts::EXE_SUFFIX
        ));
        let status = Command::new("go")
            .args(["build", "-tags=pengoracle", "-o"])
            .arg(&tmp)
            .arg("./internal/tools/pengoracle")
            .current_dir(repo())
            .status()
            .unwrap_or_else(|e| {
                panic!("cannot run `go` to build pengoracle (Go is required): {e}")
            });
        assert!(status.success(), "go build pengoracle: {status}");
        std::fs::rename(&tmp, &out).expect("move pengoracle into place");
        out
    })
}

fn oracle() -> CliEngine {
    CliEngine {
        label: "oracle".into(),
        program: oracle_path().to_path_buf(),
        prefix_args: Vec::new(),
        env: Vec::new(),
        timeout: Duration::from_secs(120),
    }
}

fn fake(mode: &str, timeout: Duration) -> CliEngine {
    CliEngine {
        label: format!("fake:{mode}"),
        program: PathBuf::from("node"),
        prefix_args: vec![fixture("fake-engine.js").to_string_lossy().into_owned()],
        env: vec![("FAKE_ENGINE_MODE".into(), mode.into())],
        timeout,
    }
}

fn conformance(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_peng-conformance"))
        .args(args)
        .output()
        .expect("run peng-conformance")
}

fn text(b: &[u8]) -> String {
    String::from_utf8_lossy(b).into_owned()
}

fn failures(cases: &[CaseResult]) -> Vec<String> {
    cases
        .iter()
        .filter(|c| !c.passed())
        .map(|c| format!("{}/{} {}: {}", c.kind, c.id, c.outcome, c.detail))
        .collect()
}

#[test]
fn vectors_pass_on_oracle() {
    let cases = run_vectors(&oracle(), &corpus(), &[]).expect("drive the oracle");
    for k in VECTOR_KINDS {
        assert!(
            cases.iter().any(|c| c.kind == k),
            "the corpus has no {k} vectors"
        );
    }
    let failed = failures(&cases);
    assert!(failed.is_empty(), "{}", failed.join("\n"));
}

#[test]
fn scenarios_pass_on_oracle() {
    let cases = run_scenarios(&oracle(), &corpus(), None).expect("drive the oracle");
    assert!(!cases.is_empty(), "the corpus has no scenarios");
    let failed = failures(&cases);
    assert!(failed.is_empty(), "{}", failed.join("\n"));
}

fn assert_every_output_mutant_caught(corpus: &Path) {
    let oracle = oracle_path().to_string_lossy().into_owned();
    let out = conformance(&[
        "output-mutants",
        "--engine",
        &format!("cmd:{oracle}"),
        "--corpus",
        &corpus.to_string_lossy(),
    ]);
    let stdout = text(&out.stdout);
    assert_eq!(
        out.status.code(),
        Some(0),
        "stdout:\n{stdout}\nstderr:\n{}",
        text(&out.stderr)
    );
    for m in OutputMutant::ALL {
        assert!(
            stdout
                .lines()
                .any(|l| l.starts_with(&format!("CAUGHT {m:?}: "))),
            "{m:?} not caught:\n{stdout}"
        );
    }
    assert!(!stdout.contains("MISSED"), "{stdout}");
}

#[test]
fn output_mutants_every_mutant_is_caught() {
    assert_every_output_mutant_caught(&corpus());
}

#[test]
fn output_mutants_caught_on_fixture_corpus() {
    assert_every_output_mutant_caught(&fixture("good"));
}

#[test]
fn fixture_corpus_passes_on_oracle() {
    let o = oracle();
    let mut cases = run_vectors(&o, &fixture("good"), &[]).expect("vectors");
    cases.extend(run_scenarios(&o, &fixture("good"), None).expect("scenarios"));
    let failed = failures(&cases);
    assert!(failed.is_empty(), "{}", failed.join("\n"));
    // 23 cases, two of them unix-only (skipped, so absent, elsewhere).
    let unix_only = ["dsn/relative-without-base-dir", "collect/one-pair-labels"];
    let ran: Vec<String> = cases
        .iter()
        .map(|c| format!("{}/{}", c.kind, c.id))
        .collect();
    let skipped = unix_only
        .iter()
        .filter(|k| !ran.iter().any(|r| r == *k))
        .count();
    assert_eq!(ran.len() + skipped, 23, "{ran:?}");
    assert!(skipped == 0 || skipped == unix_only.len(), "{ran:?}");
    // Digests are deterministic across runs (fresh roots, timestamps).
    let mut again = run_vectors(&o, &fixture("good"), &[]).expect("vectors");
    again.extend(run_scenarios(&o, &fixture("good"), None).expect("scenarios"));
    assert_eq!(digest_lines(&cases), digest_lines(&again));
}

#[test]
fn wrong_expectation_fails() {
    let corpus = fixture("wrong");
    let oracle = format!("cmd:{}", oracle_path().display());
    let run = conformance(&[
        "run",
        "--engine",
        &oracle,
        "--corpus",
        &corpus.to_string_lossy(),
    ]);
    let stdout = text(&run.stdout);
    assert_eq!(run.status.code(), Some(1), "{stdout}");
    let fails: Vec<&str> = stdout.lines().filter(|l| l.starts_with("FAIL ")).collect();
    assert_eq!(fails.len(), 1, "{stdout}");
    assert!(
        fails[0].starts_with("FAIL checksum/wrong: mismatch: $.checksum: got "),
        "{stdout}"
    );
    assert!(stdout.contains("PASS checksum/right"), "{stdout}");
    assert!(stdout.contains("PASS scenario/commit-rejected"), "{stdout}");

    // digest still prints every line (exit 0); the wrong case is mismatch.
    let digest = conformance(&[
        "digest",
        "--engine",
        &oracle,
        "--corpus",
        &corpus.to_string_lossy(),
    ]);
    assert_eq!(digest.status.code(), Some(0), "{}", text(&digest.stderr));
    let lines: Vec<String> = text(&digest.stdout).lines().map(str::to_owned).collect();
    assert_eq!(lines.len(), 3, "{lines:?}");
    let outcomes: Vec<(&str, &str)> = lines
        .iter()
        .map(|l| {
            let f: Vec<&str> = l.split(' ').collect();
            assert_eq!(f.len(), 3, "{l}");
            assert_eq!(f[2].len(), 64, "{l}");
            (f[0], f[1])
        })
        .collect();
    assert_eq!(
        outcomes,
        [
            ("checksum/right", "ok"),
            ("checksum/wrong", "mismatch"),
            ("scenario/commit-rejected", "ok")
        ]
    );
}

#[test]
fn cases_without_expectations_fail() {
    let o = oracle();
    let mut cases = run_vectors(&o, &fixture("noexpect"), &[]).expect("vectors");
    cases.extend(run_scenarios(&o, &fixture("noexpect"), None).expect("scenarios"));
    let outcomes: Vec<(String, String)> = cases
        .iter()
        .map(|c| (format!("{}/{}", c.kind, c.id), c.outcome.clone()))
        .collect();
    assert_eq!(
        outcomes,
        [
            ("checksum/no-ok".to_owned(), "mismatch".to_owned()),
            ("checksum/empty-expect".to_owned(), "mismatch".to_owned()),
            ("scenario/no-checks".to_owned(), "mismatch".to_owned()),
            ("scenario/step-without-ok".to_owned(), "mismatch".to_owned()),
        ]
    );
}

#[test]
fn selections_that_match_nothing_fail() {
    let oracle = format!("cmd:{}", oracle_path().display());
    let good = fixture("good").to_string_lossy().into_owned();
    for args in [
        vec![
            "run",
            "--engine",
            &oracle,
            "--corpus",
            &good,
            "--filter",
            "no-such-case",
        ],
        vec![
            "run", "--engine", &oracle, "--corpus", &good, "--kinds", "checksum", "--filter",
            "scenario",
        ],
    ] {
        let out = conformance(&args);
        assert_ne!(
            out.status.code(),
            Some(0),
            "{args:?}: {}",
            text(&out.stdout)
        );
    }
    let empty = tempfile::tempdir().unwrap();
    std::fs::create_dir(empty.path().join("vectors")).unwrap();
    std::fs::create_dir(empty.path().join("scenarios")).unwrap();
    let out = conformance(&[
        "digest",
        "--engine",
        &oracle,
        "--corpus",
        &empty.path().to_string_lossy(),
    ]);
    assert_eq!(out.status.code(), Some(1), "{}", text(&out.stdout));
    assert_eq!(text(&out.stdout), "");
}

#[test]
fn usage_errors_exit_2() {
    for args in [
        vec![],
        vec!["bogus"],
        vec!["run"],
        vec!["run", "--engine", "cmd:x", "--nope", "1"],
        vec!["run", "--engine", "bad-spec"],
        vec!["digest", "--engine", "cmd:x", "--kinds", "nope"],
        vec!["digest", "--engine", "cmd:x", "--filter", "a"],
        vec!["mutants", "--engine", "cmd:x"],
        vec!["mutants", "--engine", "cmd:x", "--faults", "no_such_fault"],
    ] {
        let out = conformance(&args);
        assert_eq!(out.status.code(), Some(2), "{args:?}");
    }
}

#[test]
fn baseline_failures_are_printed_and_catch_nothing() {
    // checksum/wrong already fails without any mutant: it is listed as a
    // baseline failure and never counts as catching one.
    let oracle = format!("cmd:{}", oracle_path().display());
    let out = conformance(&[
        "output-mutants",
        "--engine",
        &oracle,
        "--corpus",
        &fixture("wrong").to_string_lossy(),
    ]);
    let stdout = text(&out.stdout);
    assert!(
        stdout.contains("BASELINE engine cmd: 3 cases, 2 pass, 1 fail"),
        "{stdout}"
    );
    assert!(
        stdout.contains("BASELINE FAIL checksum/wrong (mismatch): cannot catch anything"),
        "{stdout}"
    );
    let upper: Vec<&str> = stdout
        .lines()
        .filter(|l| l.starts_with("CAUGHT ChecksumUppercase: "))
        .collect();
    assert_eq!(
        upper,
        ["CAUGHT ChecksumUppercase: checksum/right (mismatch)"],
        "{stdout}"
    );
    // ExitZeroOnFailure is caught by the failing up; DropLastApplied has
    // no applied migration to drop here, so it is missed and the run fails.
    assert!(stdout.contains("MISSED DropLastApplied"), "{stdout}");
    assert_eq!(out.status.code(), Some(1), "{stdout}");
}

#[test]
fn mutants_on_an_engine_without_faults_miss() {
    // pengoracle ignores PENG_FAULT: nothing may count as caught.
    let oracle = format!("cmd:{}", oracle_path().display());
    let out = conformance(&[
        "mutants",
        "--engine",
        &oracle,
        "--corpus",
        &fixture("good").to_string_lossy(),
        "--faults",
        "validator_skipped,checksum_trimmed",
    ]);
    let stdout = text(&out.stdout);
    assert_eq!(out.status.code(), Some(1), "{stdout}");
    assert!(stdout.contains("MISSED validator_skipped"), "{stdout}");
    assert!(stdout.contains("MISSED checksum_trimmed"), "{stdout}");
    assert!(stdout.contains("0 of 2 caught"), "{stdout}");
}

#[test]
fn internal_category_fails() {
    let engine = fake("internal", Duration::from_secs(60));
    for corpus in [fixture("internal"), fixture("good")] {
        let mut cases = run_vectors(&engine, &corpus, &[]).expect("vectors");
        cases.extend(run_scenarios(&engine, &corpus, None).expect("scenarios"));
        assert!(!cases.is_empty());
        for c in &cases {
            assert_eq!(c.outcome, "internal", "{}/{}", c.kind, c.id);
            assert!(!c.passed());
        }
    }
    // The same through a wrapper: MutantEngine keeps the category check.
    let wrapped = MutantEngine {
        inner: engine,
        mutant: OutputMutant::ChecksumUppercase,
    };
    let cases = run_vectors(&wrapped, &fixture("internal"), &[]).expect("vectors");
    assert_eq!(cases[0].outcome, "internal");
}

#[test]
fn crash_and_bad_stdout_are_engine_errors() {
    let tmp = tempfile::tempdir().unwrap();
    let args: Vec<String> = ["status", "--dsn", "sqlite:x.db", "--dir", "m"]
        .map(String::from)
        .to_vec();
    let reqs = vec![
        json!({"kind": "checksum", "id": "a", "input_b64": "eA=="}),
        json!({"kind": "checksum", "id": "b", "input_b64": "eA=="}),
    ];
    let timeout = Duration::from_secs(2);
    let modes = [
        "silent",
        "two-lines",
        "not-json",
        "no-newline",
        "exit3",
        "abort",
        "hang",
    ];
    for mode in modes {
        let e = fake(mode, timeout);
        let start = Instant::now();
        let r = e.command(&args, tmp.path());
        assert!(r.is_err(), "{mode}: command gave {r:?}");
        let r = e.vectors(&reqs, tmp.path());
        assert!(r.is_err(), "{mode}: vectors gave {r:?}");
        // Killed at the timeout, not left to run.
        assert!(start.elapsed() < Duration::from_secs(20), "{mode}");
        if mode == "hang" {
            let msg = e.command(&args, tmp.path()).unwrap_err().0;
            assert!(msg.contains("timed out"), "{msg}");
        }
    }
    for mode in ["wrong-id", "short"] {
        let r = fake(mode, timeout).vectors(&reqs, tmp.path());
        assert!(r.is_err(), "{mode}: vectors gave {r:?}");
    }
    // A program that does not exist.
    let missing = CliEngine {
        label: "missing".into(),
        program: tmp.path().join("no-such-engine"),
        prefix_args: Vec::new(),
        env: Vec::new(),
        timeout,
    };
    assert!(missing.command(&args, tmp.path()).is_err());
    assert!(missing.vectors(&reqs, tmp.path()).is_err());
    // The runner turns an engine error into a failed run: no results.
    assert!(run_vectors(&fake("not-json", timeout), &fixture("good"), &["checksum"]).is_err());
    assert!(run_scenarios(&fake("silent", timeout), &fixture("good"), None).is_err());
    // And the binary exits 1 on `digest` without printing digest lines:
    // here the "engine" is peng-conformance itself, which answers
    // `vectors --stdio` and `up` with a usage message on stderr only.
    let me = env!("CARGO_BIN_EXE_peng-conformance");
    for kinds in ["checksum", "scenario"] {
        let out = conformance(&[
            "digest",
            "--engine",
            &format!("cmd:{me}"),
            "--corpus",
            &fixture("good").to_string_lossy(),
            "--kinds",
            kinds,
        ]);
        assert_eq!(out.status.code(), Some(1), "{}", text(&out.stderr));
        assert_eq!(text(&out.stdout), "");
        assert!(
            text(&out.stderr).contains("engine cmd: "),
            "{}",
            text(&out.stderr)
        );
    }
}
