//! Migration-list and migration-content operations.
//!
//! In Phase 3 these went from direct filesystem reads to IPC calls
//! against `gindog serve --ipc` (see `client/mod.rs`). The server walks
//! the disk + joins applied state from the bookkeeping table; viz just
//! renders the result. The public surface stays close to the old
//! filesystem-backed version so call sites in `app/state.rs` change
//! minimally.

use std::path::PathBuf;

use crate::client::{api::MigrationStatus, Client};

/// One migration as shown in the right-side panel.
#[derive(Debug, Clone)]
pub struct Migration {
    /// Numeric timestamp from the filename (e.g. "20260101120000").
    pub version: String,
    /// Human-readable name from the filename (e.g. "create_users").
    pub name: String,
    /// `.up.sql` path as reported by the server. Kept for display only
    /// (status bar after save); body I/O now goes through the IPC API.
    pub path: PathBuf,
    /// True when this version appears in `gindog_migrations`.
    pub applied: bool,
}

impl Migration {
    /// Display label used in the file tree: "20260101_create_users".
    pub fn label(&self) -> String {
        format!("{}_{}", self.version, self.name)
    }
}

impl From<MigrationStatus> for Migration {
    fn from(s: MigrationStatus) -> Self {
        let r = s.migration;
        Self {
            version: r.version,
            name: r.name,
            path: PathBuf::from(r.up_path),
            applied: s.applied,
        }
    }
}

/// List all migrations + applied state via IPC. On error returns an
/// empty list — the UI shows the underlying error through
/// `migrations_db_status`, not through this function's signature.
pub fn discover_migrations(client: &Client) -> Result<Vec<Migration>, String> {
    client
        .list_migrations()
        .map(|v| v.into_iter().map(Migration::from).collect())
        .map_err(|e| format!("{e:#}"))
}

/// Fetch one migration's `up.sql` body by version.
pub fn read_migration_sql(client: &Client, version: &str) -> Result<String, String> {
    client
        .get_migration(version)
        .map(|m| m.up_sql)
        .map_err(|e| format!("{e:#}"))
}

/// Save edited body. The server refuses with 409 when the migration is
/// applied + the recorded checksum still matches — that error bubbles
/// up as a human-readable string suitable for the migration_status bar.
pub fn write_migration_sql(client: &Client, version: &str, up_sql: &str) -> Result<(), String> {
    client
        .update_migration(version, Some(up_sql), None)
        .map_err(|e| format!("{e:#}"))
}

/// Create a new migration pair via the server. Returns the new
/// [`Migration`] (with applied=false; freshly created can never be
/// applied yet). Filename templates are the server's defaults.
pub fn create_migration(client: &Client, name: &str) -> Result<Migration, String> {
    let m = client
        .create_migration(name, "", "")
        .map_err(|e| format!("{e:#}"))?;
    Ok(Migration {
        version: m.version,
        name: m.name,
        path: PathBuf::from(m.up_path),
        applied: false,
    })
}

/// Delete both halves of a migration by version. The server refuses
/// applied migrations with 409 — that surfaces as an Err here.
pub fn delete_migration(client: &Client, version: &str) -> Result<(), String> {
    client
        .delete_migration(version)
        .map_err(|e| format!("{e:#}"))
}
