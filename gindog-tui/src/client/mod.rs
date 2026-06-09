//! gindog IPC client. Spawns `gindog serve --ipc` as a child process
//! and exposes typed calls against its handler mux.
//!
//! The API surface is deliberately broader than what viz currently
//! calls — fields like `MigrationStatus::checksum_changed` are
//! populated via serde so any future caller can use them without
//! re-shaping the wire types. Same for routes (drift, schema_model)
//! and the events channel. Allow dead_code at the module level so
//! CI's `-D warnings` doesn't flag the parts that haven't grown a
//! caller yet.
#![allow(dead_code)]
//!
//! Layered:
//!   - [`frame`]     — LSP-style Content-Length framing.
//!   - [`envelope`]  — JSON envelope types (request, response, event…).
//!   - [`conn`]      — reader thread + writer mutex + request map.
//!   - [`spawn`]     — locate & spawn the gindog binary.
//!   - [`api`]       — typed methods for each handler viz consumes.

mod conn;
mod envelope;
mod frame;
mod spawn;

pub mod api;
pub use api::Client;
#[allow(unused_imports)]
pub use api::{MigrationContent, MigrationStatus};
#[allow(unused_imports)]
pub use envelope::Event;

use anyhow::Result;
use std::sync::OnceLock;

/// Process-wide [`Client`] singleton. Spawns the server on first call.
/// Subsequent calls return the same instance. If spawn fails, the
/// error is returned on every call — there's no automatic retry.
pub fn client() -> Result<Client> {
    static CELL: OnceLock<std::result::Result<Client, String>> = OnceLock::new();
    let res = CELL.get_or_init(|| match spawn::spawn() {
        Ok(conn) => Ok(Client(conn)),
        Err(e) => Err(format!("{e:#}")),
    });
    res.clone().map_err(|s| anyhow::anyhow!(s))
}
