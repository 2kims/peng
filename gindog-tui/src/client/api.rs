//! Typed wrappers around the IPC mux. One method per handler that viz
//! consumes; each returns a strongly-typed result rather than a raw
//! `serde_json::Value`.

use anyhow::{anyhow, Context, Result};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::sync::Arc;

use super::conn::{Conn, Response};
use crate::wire::Schema;

/// One migration's status as returned by `GET /migrations`.
#[derive(Debug, Clone, Deserialize)]
pub struct MigrationStatus {
    #[serde(rename = "Migration")]
    pub migration: MigrationRef,
    #[serde(rename = "Applied")]
    pub applied: bool,
    #[serde(rename = "AppliedAt", default)]
    pub applied_at: Option<String>,
    #[serde(rename = "DurationMs", default)]
    pub duration_ms: i64,
    #[serde(rename = "AppliedChecksum", default)]
    pub applied_checksum: String,
    #[serde(rename = "CurrentChecksum", default)]
    pub current_checksum: String,
    #[serde(rename = "ChecksumChanged", default)]
    pub checksum_changed: bool,
    #[serde(rename = "OutOfOrder", default)]
    pub out_of_order: bool,
}

/// The disk-side migration record nested inside [`MigrationStatus`].
/// Field names match `gindog.Migration` JSON tags (Go capitalization,
/// since the Go side encodes the struct with default tags).
#[derive(Debug, Clone, Deserialize)]
pub struct MigrationRef {
    #[serde(rename = "Version")]
    pub version: String,
    #[serde(rename = "Name")]
    pub name: String,
    #[serde(rename = "UpSQL", default)]
    pub up_sql: String,
    #[serde(rename = "DownSQL", default)]
    pub down_sql: String,
    #[serde(rename = "UpPath", default)]
    pub up_path: String,
    #[serde(rename = "DownPath", default)]
    pub down_path: String,
}

/// Full content of a migration returned by `GET /migrations/{version}`.
#[derive(Debug, Clone, Deserialize)]
pub struct MigrationContent {
    pub version: String,
    pub name: String,
    pub up_sql: String,
    pub down_sql: String,
    pub up_path: String,
    pub down_path: String,
    #[serde(default)]
    pub applied: bool,
}

/// One parameter declared in a named query file header.
#[derive(Debug, Clone, Deserialize)]
pub struct NamedQueryParam {
    pub name: String,
    #[serde(rename = "type", default)]
    pub type_hint: String,
    #[serde(default)]
    pub description: String,
}

/// A named query as returned by `GET /queries/{name}` (includes SQL).
#[derive(Debug, Clone, Deserialize)]
pub struct NamedQueryContent {
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub params: Vec<NamedQueryParam>,
    #[serde(default)]
    pub sql: String,
}

/// A named query as returned by `GET /queries` (no SQL body).
#[derive(Debug, Clone, Deserialize)]
pub struct NamedQuerySummary {
    pub name: String,
    #[serde(default)]
    pub description: String,
    #[serde(default)]
    pub params: Vec<NamedQueryParam>,
}

/// Body for `POST /query`.
#[derive(Debug, Clone, Serialize)]
pub struct RunQueryRequest<'a> {
    pub sql: &'a str,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub row_limit: i32,
    #[serde(skip_serializing_if = "is_zero_i32")]
    pub timeout_ms: i32,
}

fn is_zero_i32(n: &i32) -> bool {
    *n == 0
}

/// One column descriptor in a query result. `db_type` is the canonical
/// Postgres type name for common types (text, int4, timestamptz, …) or
/// `oid:NNN` for types the server didn't catalogue.
#[derive(Debug, Clone, Deserialize)]
pub struct QueryColumn {
    pub name: String,
    pub db_type: String,
}

/// Response from `POST /query`. Rows are `Vec<Vec<Value>>` to preserve
/// each cell's JSON shape (numbers stay numbers, strings stay strings,
/// null becomes Value::Null). The viz renderer stringifies cells for
/// display via [`crate::db::format_cell`].
#[derive(Debug, Clone, Deserialize)]
pub struct QueryResponse {
    #[serde(default)]
    pub columns: Vec<QueryColumn>,
    #[serde(default)]
    pub rows: Vec<Vec<Value>>,
    #[serde(default)]
    pub rows_affected: i64,
    #[serde(default)]
    pub duration_ms: i64,
    #[serde(default)]
    pub truncated: bool,
}

/// Body for `POST /migrations`.
#[derive(Debug, Clone, Serialize)]
pub struct CreateMigration<'a> {
    pub name: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    pub up_sql: &'a str,
    #[serde(skip_serializing_if = "str::is_empty")]
    pub down_sql: &'a str,
}

/// Body for `PUT /migrations/{version}`.
#[derive(Debug, Clone, Serialize)]
pub struct UpdateMigration<'a> {
    #[serde(skip_serializing_if = "Option::is_none")]
    pub up_sql: Option<&'a str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub down_sql: Option<&'a str>,
}

/// Result of `POST /schema/preview`.
///
/// `before` and `after` are populated only when the request body included
/// `include_models: true`. They mirror what `p.SchemaModel(ctx)` returns
/// on the Go side and let viz render the diagram-diff mode of the modal.
#[derive(Debug, Clone, Deserialize)]
pub struct DiffResult {
    pub diff: String,
    #[serde(default)]
    pub before: Option<Schema>,
    #[serde(default)]
    pub after: Option<Schema>,
}

/// One drift issue from `GET /migrations/drift`.
#[derive(Debug, Clone, Deserialize)]
pub struct DriftIssue {
    #[serde(rename = "Kind")]
    pub kind: i64,
    #[serde(rename = "Version")]
    pub version: String,
    #[serde(rename = "Name", default)]
    pub name: String,
    #[serde(rename = "Detail", default)]
    pub detail: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct DriftReport {
    #[serde(rename = "Issues", default)]
    pub issues: Vec<DriftIssue>,
}

/// Thin wrapper around [`Conn`] with typed accessors. Construct via
/// [`crate::client::client`] which lazily spawns the server on first use.
#[derive(Clone)]
pub struct Client(pub Arc<Conn>);

impl Client {
    pub fn list_migrations(&self) -> Result<Vec<MigrationStatus>> {
        let res = self.0.call("GET", "/migrations", None, None)?;
        ok_or_err(&res)?;
        let v = res
            .body
            .get("migrations")
            .cloned()
            .unwrap_or(Value::Array(vec![]));
        serde_json::from_value(v).context("decode migrations")
    }

    pub fn get_migration(&self, version: &str) -> Result<MigrationContent> {
        let path = format!("/migrations/{version}");
        let res = self.0.call("GET", &path, None, None)?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode migration")
    }

    pub fn create_migration(
        &self,
        name: &str,
        up_sql: &str,
        down_sql: &str,
    ) -> Result<MigrationContent> {
        let body = serde_json::to_value(CreateMigration {
            name,
            up_sql,
            down_sql,
        })?;
        let res = self.0.call("POST", "/migrations", Some(&body), None)?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode created migration")
    }

    pub fn update_migration(
        &self,
        version: &str,
        up_sql: Option<&str>,
        down_sql: Option<&str>,
    ) -> Result<()> {
        let body = serde_json::to_value(UpdateMigration { up_sql, down_sql })?;
        let path = format!("/migrations/{version}");
        let res = self.0.call("PUT", &path, Some(&body), None)?;
        ok_or_err(&res)?;
        Ok(())
    }

    pub fn delete_migration(&self, version: &str) -> Result<()> {
        let path = format!("/migrations/{version}");
        let res = self.0.call("DELETE", &path, None, None)?;
        ok_or_err(&res)?;
        Ok(())
    }

    pub fn list_queries(&self) -> Result<Vec<NamedQuerySummary>> {
        let res = self.0.call("GET", "/queries", None, None)?;
        ok_or_err(&res)?;
        let v = res
            .body
            .get("queries")
            .cloned()
            .unwrap_or(Value::Array(vec![]));
        serde_json::from_value(v).context("decode queries")
    }

    pub fn get_query(&self, name: &str) -> Result<NamedQueryContent> {
        let path = format!("/queries/{name}");
        let res = self.0.call("GET", &path, None, None)?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode query")
    }

    pub fn drift(&self) -> Result<DriftReport> {
        let res = self.0.call("GET", "/migrations/drift", None, None)?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode drift report")
    }

    pub fn schema_model(&self) -> Result<Schema> {
        let res = self.0.call("GET", "/schema/model", None, None)?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode schema model")
    }

    /// Run arbitrary SQL against the server's configured live DSN.
    /// Takes the same `timeout` budget the server uses internally (the
    /// IPC timeout we wait for, server-side timeout, and HTTP timeout
    /// all need to agree — we pass 1.5× the server's so the server
    /// errors first).
    pub fn run_query(&self, sql: &str, row_limit: i32, timeout_ms: i32) -> Result<QueryResponse> {
        let req = RunQueryRequest {
            sql,
            row_limit,
            timeout_ms,
        };
        let body = serde_json::to_value(&req)?;
        let ipc_timeout =
            std::time::Duration::from_millis((timeout_ms.max(1000) as u64).saturating_mul(3) / 2);
        let res = self
            .0
            .call("POST", "/query", Some(&body), Some(ipc_timeout))?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode query response")
    }

    pub fn schema_preview(&self) -> Result<String> {
        // Body is empty — the server falls back to the configured DSNs.
        let body = json!({});
        let res = self.0.call(
            "POST",
            "/schema/preview",
            Some(&body),
            Some(std::time::Duration::from_secs(120)),
        )?;
        ok_or_err(&res)?;
        let r: DiffResult = serde_json::from_value(res.body)?;
        Ok(r.diff)
    }

    /// Like [`Self::schema_preview`] but asks the server to include the
    /// typed before/after schema models in the response. Used by the
    /// diagram-diff mode of viz's diff modal.
    pub fn schema_preview_with_models(&self) -> Result<DiffResult> {
        let body = json!({"include_models": true});
        let res = self.0.call(
            "POST",
            "/schema/preview",
            Some(&body),
            Some(std::time::Duration::from_secs(120)),
        )?;
        ok_or_err(&res)?;
        serde_json::from_value(res.body).context("decode preview-with-models")
    }

    /// Drains queued events. Empty Vec when nothing is pending.
    pub fn drain_events(&self) -> Vec<super::envelope::Event> {
        let mut out = Vec::new();
        while let Some(ev) = self.0.try_next_event() {
            out.push(ev);
        }
        out
    }
}

/// Map non-2xx responses to errors so callers don't have to inspect
/// `status` on every call. Problem+json body is extracted into the
/// error message.
fn ok_or_err(res: &Response) -> Result<()> {
    if (200..300).contains(&res.status) {
        return Ok(());
    }
    let title = res
        .body
        .get("title")
        .and_then(|v| v.as_str())
        .unwrap_or("error");
    let detail = res
        .body
        .get("detail")
        .and_then(|v| v.as_str())
        .unwrap_or("");
    Err(anyhow!("{} (status {}): {}", title, res.status, detail))
}
