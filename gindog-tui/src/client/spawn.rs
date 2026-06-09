//! Spawn `gindog serve --ipc` as a child process and hand its pipes to
//! the connection layer.
//!
//! Locates the gindog binary the same way diff.rs used to: sibling to
//! the gindog-tui binary first (release archives put them together),
//! then PATH. Honors `GINDOG_DATABASE_URL` (passed through as
//! `--live-dsn`) and an optional `GINDOG_MIGRATIONS_DIR` so the server
//! can come up without a gindog.yaml.

use anyhow::{anyhow, Context, Result};
use std::path::PathBuf;
use std::process::{Command, Stdio};
use std::sync::Arc;

use super::conn::Conn;

/// Locate the gindog executable. Prefers a sibling to gindog-tui,
/// falls back to PATH. Mirrors the prior locate_gindog() in diff.rs.
fn locate_gindog() -> Option<PathBuf> {
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            let candidate = dir.join(if cfg!(windows) {
                "gindog.exe"
            } else {
                "gindog"
            });
            if candidate.is_file() {
                return Some(candidate);
            }
        }
    }
    which("gindog")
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

/// Spawn a gindog server child and return a wired Conn.
pub fn spawn() -> Result<Arc<Conn>> {
    let bin = locate_gindog().ok_or_else(|| {
        anyhow!("gindog binary not found (looked next to gindog-tui and on $PATH)")
    })?;
    let mut cmd = Command::new(&bin);
    cmd.arg("serve").arg("--ipc");

    // Pass DSN explicitly so the server doesn't have to re-resolve from
    // gindog.yaml. Without this, an env-expanded yaml from a working
    // dir we may not be running in could mismatch our live DB.
    if let Ok(dsn) = std::env::var("GINDOG_DATABASE_URL") {
        cmd.arg("--live-dsn").arg(dsn);
    }
    if let Ok(dir) = std::env::var("GINDOG_MIGRATIONS_DIR") {
        cmd.arg("--migrations-dir").arg(dir);
    }
    if let Ok(dir) = std::env::var("GINDOG_QUERIES_DIR") {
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
