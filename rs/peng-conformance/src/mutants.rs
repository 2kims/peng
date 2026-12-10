//! Owned by task R-m. R-0 stub: keep the signatures.
//!
//! Output-level planted mutants: an [`Engine`] wrapper that perturbs a real
//! engine's results, so the runner can be proven to catch each defect
//! class before the Rust engine exists (plan 5.2). Engine-level mutants are
//! `peng-migrate` built with `--features faults` and `PENG_FAULT` set.

use std::path::Path;

use serde_json::Value;

use crate::{CommandResult, Engine, EngineError};

/// A perturbation of engine output.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OutputMutant {
    /// `up` reports one fewer applied migration.
    DropLastApplied,
    /// Every failure exits 0.
    ExitZeroOnFailure,
    /// Error categories are replaced by `sql`.
    WrongCategory,
    /// Validator `line` is off by one.
    LineOffByOne,
    /// Exact messages lose their last character.
    TruncatedMessage,
    /// `status` reports nothing applied.
    StatusAllPending,
    /// Vector `checksum` responses are upper-case.
    ChecksumUppercase,
}

/// Wraps an engine and applies one [`OutputMutant`].
#[derive(Debug)]
pub struct MutantEngine<E> {
    pub inner: E,
    pub mutant: OutputMutant,
}

impl<E: Engine> Engine for MutantEngine<E> {
    fn name(&self) -> String {
        format!("mutant:{:?}", self.mutant)
    }

    fn command(&self, args: &[String], cwd: &Path) -> Result<CommandResult, EngineError> {
        self.inner.command(args, cwd)
    }

    fn vectors(&self, requests: &[Value], cwd: &Path) -> Result<Vec<Value>, EngineError> {
        self.inner.vectors(requests, cwd)
    }
}
