//! Editor-pane query execution. Phase 3.5 swapped the direct
//! tokio-postgres connection for an IPC call to `gindog serve --ipc`
//! (`POST /query`). The connection logic, type catalog, and value
//! formatting now live on the Go side; we just shape the response
//! into [`QueryRows`] for the renderer.

use std::time::Duration;

use serde_json::Value;

use crate::client::api::QueryResponse;
use crate::client::client;

/// What the worker thread sends back to the App once a query finishes.
pub enum QueryThreadResult {
    Ok(QueryRows),
    /// Connection-failed, statement-failed, and decode-failed cases —
    /// the App renders the message in the results pane identically.
    Err(String),
}

/// Materialized rows ready for display.
pub struct QueryRows {
    pub columns: Vec<String>,
    pub rows: Vec<Vec<String>>,
    pub duration: Duration,
}

/// Run a query via the IPC server. Synchronous — designed to be called
/// from a worker thread (the App spawns one per query, polls the
/// receiver each tick).
///
/// `row_limit` of 0 = server default (currently 1000). `timeout_ms` of
/// 0 = server default (currently 30000).
pub fn execute(query: &str, row_limit: i32, timeout_ms: i32) -> QueryThreadResult {
    let started = std::time::Instant::now();
    let c = match client() {
        Ok(c) => c,
        Err(e) => return QueryThreadResult::Err(format!("connect to gindog: {e:#}")),
    };
    match c.run_query(query, row_limit, timeout_ms) {
        Ok(res) => QueryThreadResult::Ok(shape_response(res, started)),
        Err(e) => QueryThreadResult::Err(format!("{e:#}")),
    }
}

/// Convert the JSON-shaped response into the renderer's
/// columns + Vec<Vec<String>> layout.
///
/// The server normalizes byte/text quirks already (printable []byte →
/// String; timestamps → RFC3339), so we mostly stringify values
/// per-type. Truncation marker is folded into the columns header so
/// the renderer doesn't need a new flag.
fn shape_response(res: QueryResponse, started: std::time::Instant) -> QueryRows {
    let columns: Vec<String> = if res.columns.is_empty() {
        // Non-returning statement (INSERT/UPDATE/DELETE).
        vec!["status".into()]
    } else {
        res.columns.iter().map(|c| c.name.clone()).collect()
    };

    let rows: Vec<Vec<String>> = if res.columns.is_empty() && res.rows.is_empty() {
        // Non-returning statement: synthesize a single status row.
        vec![vec![format!("{} row(s) affected", res.rows_affected)]]
    } else {
        res.rows
            .iter()
            .map(|row| row.iter().map(format_cell).collect())
            .collect()
    };

    let duration = if res.duration_ms > 0 {
        Duration::from_millis(res.duration_ms as u64)
    } else {
        started.elapsed()
    };
    let mut out = QueryRows {
        columns,
        rows,
        duration,
    };
    if res.truncated {
        // Subtle nudge in the header — keeps the renderer simple.
        if let Some(s) = out.columns.first_mut() {
            *s = format!("{s} (truncated)");
        }
    }
    out
}

/// Stringify one JSON cell for display. Keeps NULL distinguishable
/// from the literal string "null"; nested objects/arrays use compact
/// JSON so the user can still read them inline.
pub fn format_cell(v: &Value) -> String {
    match v {
        Value::Null => "NULL".into(),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => n.to_string(),
        Value::String(s) => s.clone(),
        Value::Array(_) | Value::Object(_) => v.to_string(),
    }
}
