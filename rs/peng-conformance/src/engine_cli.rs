//! Owned by task R-m. R-0 stub: keep the signatures.

use std::path::{Path, PathBuf};

use serde_json::Value;

use crate::{CommandResult, Engine, EngineError};

/// An engine reached by spawning a program: `peng-migrate`, `pengoracle`,
/// or `node rs/node-shim/cli.js`.
#[derive(Debug, Clone)]
pub struct CliEngine {
    pub label: String,
    pub program: PathBuf,
    /// Arguments placed before the command (for example the shim script).
    pub prefix_args: Vec<String>,
    /// Extra environment (for example `PENG_FAULT`).
    pub env: Vec<(String, String)>,
    /// Kill the process and fail after this long.
    pub timeout: std::time::Duration,
}

impl Engine for CliEngine {
    fn name(&self) -> String {
        self.label.clone()
    }

    fn command(&self, _args: &[String], _cwd: &Path) -> Result<CommandResult, EngineError> {
        Err(EngineError(
            "not implemented (R-m): CliEngine::command".into(),
        ))
    }

    fn vectors(&self, _requests: &[Value], _cwd: &Path) -> Result<Vec<Value>, EngineError> {
        Err(EngineError(
            "not implemented (R-m): CliEngine::vectors".into(),
        ))
    }
}
