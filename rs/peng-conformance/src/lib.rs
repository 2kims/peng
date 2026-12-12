//! Conformance runner for peng engines: runs `corpus/vectors` and
//! `corpus/scenarios` against any engine that implements the CLI contract
//! (`docs/rust-compat-contract.md`) and prints per-case digests
//! (`corpus/README.md`).
//!
//! This file, `canonical.rs` and `engine.rs` are frozen in R-0 and owned by
//! the coordinator. Task R-m implements `engine_cli`, `project`, `vectors`,
//! `scenarios`, `mutants` and the `peng-conformance` binary. After R-m
//! lands the whole crate is coordinator-owned (plan C3): engine tasks never
//! edit the runner that grades them.

pub mod canonical;
mod engine;
mod engine_cli;
mod mutants;
mod project;
mod scenarios;
mod vectors;

use std::path::Path;

pub use engine::{CommandResult, Engine, EngineError};
pub use engine_cli::CliEngine;
pub use mutants::{MutantEngine, OutputMutant};

/// One case's result.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CaseResult {
    /// Vector kind, or `scenario`.
    pub kind: String,
    pub id: String,
    /// `ok`, `mismatch` or `internal` (corpus/README.md, "Digests").
    pub outcome: String,
    /// [`canonical::digest`] of the projected results.
    pub hash: String,
    /// Human-readable explanation of a failure; not part of the digest.
    pub detail: String,
}

impl CaseResult {
    /// The digest line `<kind>/<id> <outcome> <hash>`.
    pub fn digest_line(&self) -> String {
        format!("{}/{} {} {}", self.kind, self.id, self.outcome, self.hash)
    }

    /// Whether every expectation matched.
    pub fn passed(&self) -> bool {
        self.outcome == "ok"
    }
}

/// The sorted digest lines of `results`, each ending in `\n`.
pub fn digest_lines(results: &[CaseResult]) -> String {
    let mut lines: Vec<String> = results.iter().map(CaseResult::digest_line).collect();
    lines.sort();
    let mut out = String::new();
    for l in lines {
        out.push_str(&l);
        out.push('\n');
    }
    out
}

/// Runs the vector files of the given kinds (every kind when empty) under
/// `corpus_dir/vectors`, skipping cases for another platform.
pub fn run_vectors(
    engine: &dyn Engine,
    corpus_dir: &Path,
    kinds: &[&str],
) -> Result<Vec<CaseResult>, EngineError> {
    vectors::run(engine, corpus_dir, kinds)
}

/// Runs the scenarios under `corpus_dir/scenarios` whose IDs match
/// `filter` (all when `None`), skipping those for another platform.
pub fn run_scenarios(
    engine: &dyn Engine,
    corpus_dir: &Path,
    filter: Option<&str>,
) -> Result<Vec<CaseResult>, EngineError> {
    scenarios::run(engine, corpus_dir, filter)
}

/// Applies the projection of `corpus/README.md` to one engine result;
/// `roots` are the case-root spellings to replace with `$ROOT`.
pub fn project(result: &serde_json::Value, roots: &[String]) -> serde_json::Value {
    project::project(result, roots)
}

/// Subset match of `corpus/README.md`: `Ok(())` or a description of the
/// first difference.
pub fn subset_match(expect: &serde_json::Value, actual: &serde_json::Value) -> Result<(), String> {
    project::subset_match(expect, actual)
}
