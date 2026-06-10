//! Spawn `peng serve --ipc` as a child process and hand its pipes to
//! the connection layer.
//!
//! Locates the peng binary the same way diff.rs used to: sibling to
//! the peng-tui binary first (release archives put them together),
//! then PATH. Honors `PENG_DATABASE_URL` (passed through as
//! `--live-dsn`) and an optional `PENG_MIGRATIONS_DIR` so the server
//! can come up without a peng.yaml.

use anyhow::{anyhow, Context, Result};
use std::path::PathBuf;
use std::process::{Command, Stdio};
use std::sync::Arc;

use super::conn::Conn;

/// Locate the peng executable. Prefers a sibling to peng-tui,
/// falls back to PATH. Mirrors the prior locate_peng() in diff.rs.
fn locate_peng() -> Option<PathBuf> {
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            let candidate = dir.join(if cfg!(windows) {
                "peng.exe"
            } else {
                "peng"
            });
            if candidate.is_file() {
                return Some(candidate);
            }
        }
    }
    which("peng")
}

/// Minimal PATH lookup (avoids pulling a dep for one call).
fn which(name: &str) -> Option<PathBuf> {
    let path = std::env::var_os("PATH")?;
    for dir in std::env::split_paths(&path) {
        let c = dir.join(name);
        if c.is_file() {
            return Some(c);
        }
    }
    None
}

/// Spawn a peng server child and return a wired Conn.
pub fn spawn() -> Result<Arc<Conn>> {
    let bin = locate_peng().ok_or_else(|| {
        anyhow!("peng binary not found (looked next to peng-tui and on $PATH)")
    })?;
    let mut cmd = Command::new(&bin);
    cmd.arg("serve").arg("--ipc");

    // Pass DSN explicitly so the server doesn't have to re-resolve from
    // peng.yaml. Without this, an env-expanded yaml from a working
    // dir we may not be running in could mismatch our live DB.
    if let Ok(dsn) = std::env::var("PENG_DATABASE_URL") {
        cmd.arg("--live-dsn").arg(dsn);
    }
    if let Ok(dir) = std::env::var("PENG_MIGRATIONS_DIR") {
        cmd.arg("--migrations-dir").arg(dir);
    }
    if let Ok(dir) = std::env::var("PENG_QUERIES_DIR") {
        cmd.arg("--queries-dir").arg(dir);
    }

    cmd.stdin(Stdio::piped())
        .stdout(Stdio::piped())
        // Pipe stderr through so the user sees server-side errors. In
        // production we'd capture this into a buffer for /info-style
        // diagnostics; for now, parent stderr is fine.
        .stderr(Stdio::inherit());

    let mut child = cmd
        .spawn()
        .with_context(|| format!("spawn {}", bin.display()))?;
    let stdin = child.stdin.take().ok_or_else(|| anyhow!("missing stdin"))?;
    let stdout = child
        .stdout
        .take()
        .ok_or_else(|| anyhow!("missing stdout"))?;
    Ok(Conn::new(child, stdin, stdout))
}
