//! The engine abstraction (frozen in R-0; coordinator-owned).

use std::fmt;
use std::path::Path;

use serde_json::Value;

/// What one CLI invocation produced.
#[derive(Debug, Clone, PartialEq)]
pub struct CommandResult {
    /// Process exit status (0, 1 or 2 for a conforming engine).
    pub exit: i32,
    /// The single JSON object printed to stdout.
    pub json: Value,
    /// Captured stderr, for diagnostics only.
    pub stderr: String,
}

/// A failure to drive the engine at all (spawn failure, crash, timeout,
/// stdout that is not exactly one JSON object). Always a test failure.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct EngineError(pub String);

impl fmt::Display for EngineError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

impl std::error::Error for EngineError {}

/// An engine that implements the CLI contract.
pub trait Engine: Send + Sync {
    /// A short name for reports (`rust`, `oracle`, `node`, `mutant:<x>`).
    fn name(&self) -> String;

    /// Runs one command (`args` excludes the program name) with `cwd` as
    /// the working directory.
    fn command(&self, args: &[String], cwd: &Path) -> Result<CommandResult, EngineError>;

    /// Sends vector requests (contract 7) to one `vectors --stdio` process
    /// started with `cwd` as its working directory (the vector root,
    /// `corpus/README.md`) and returns one response per request, in order.
    fn vectors(&self, requests: &[Value], cwd: &Path) -> Result<Vec<Value>, EngineError>;
}
