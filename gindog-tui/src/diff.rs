//! Schema-diff worker: asks the gindog server to synthesize the diff
//! between the live schema and what pending migrations would produce.
//!
//! Phase 4a extended the wire to include typed before/after schema
//! models alongside the textual diff, so the modal's Diagram mode can
//! render a colored "after" diagram + per-table delta drawer.

use crate::client;
use crate::wire::Schema;

/// Outcome of one diff invocation. `Ok.diff` empty means "no pending
/// migrations would change the schema." `before`/`after` may be `None`
/// when the server is older than 0.4 or didn't return them for some
/// reason — the Diagram mode falls back to a friendly banner in that
/// case.
///
/// `large_enum_variant`: constructed once per diff run on a worker
/// thread and immediately sent through a channel; the size disparity
/// doesn't matter in practice and boxing would add a fix-up step at
/// the call site without saving allocations.
#[allow(clippy::large_enum_variant)]
pub enum DiffResult {
    Ok {
        diff: String,
        before: Option<Schema>,
        after: Option<Schema>,
    },
    Err(String),
}

/// Run the diff over IPC, asking the server for the typed schema
/// models too. Can take several seconds (the server spins up a scratch
/// DB + dumps both sides), so callers should invoke this from a
/// worker thread.
pub fn run_gindog_schema_preview() -> DiffResult {
    let c = match client::client() {
        Ok(c) => c,
        Err(e) => return DiffResult::Err(format!("connect to gindog: {e:#}")),
    };
    match c.schema_preview_with_models() {
        Ok(res) => DiffResult::Ok {
            diff: res.diff,
            before: res.before,
            after: res.after,
        },
        Err(e) => DiffResult::Err(format!("{e:#}")),
    }
}
