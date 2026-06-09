//! Wire-protocol types shared with `internal/transport/ipc/server.go`.
//!
//! Each frame body is a JSON object whose `type` field discriminates the
//! variant. Outgoing (client→server) envelopes are simple — only
//! `request` and `cancel`. Incoming envelopes (`response`, `chunk`,
//! `stream_end`, `event`, `error`) are decoded into [`Inbound`], which
//! the connection's reader thread fan-outs to the right consumer.

use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::BTreeMap;

/// Client→server request envelope. Body is left as a serde Value so
/// callers can pass any JSON-encodable shape without us defining types
/// for each route.
#[derive(Debug, Clone, Serialize)]
pub struct Request<'a> {
    pub id: &'a str,
    #[serde(rename = "type")]
    pub kind: &'static str, // always "request"
    pub method: &'a str,
    pub path: &'a str,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub body: Option<&'a Value>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub query: Option<BTreeMap<&'a str, &'a str>>,
}

impl<'a> Request<'a> {
    pub fn new(id: &'a str, method: &'a str, path: &'a str, body: Option<&'a Value>) -> Self {
        Self {
            id,
            kind: "request",
            method,
            path,
            body,
            query: None,
        }
    }
}

/// Anything that can arrive from the server. Distinguished by the
/// envelope's `type` field via serde's tag.
#[derive(Debug, Clone, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
pub enum Inbound {
    /// Final response for a request. `id` correlates to the original
    /// request's id; the writer thread routes by this id.
    Response {
        id: String,
        status: u16,
        #[serde(default)]
        body: Value,
    },
    /// One chunk of a streaming response (e.g. /events as a stream).
    Chunk { id: String, frame: Value },
    /// End-of-stream marker for a streaming request.
    StreamEnd { id: String },
    /// Server-pushed event, unsolicited. No id correlation; routed to
    /// the events channel.
    Event {
        event_id: u64,
        kind: String,
        #[serde(default)]
        payload: Value,
    },
    /// Error in lieu of a normal response or chunk.
    Error {
        #[serde(default)]
        id: String,
        status: u16,
        problem: Value,
    },
}

/// Decoded representation of a server-pushed event. Used by the
/// connection's events channel.
#[derive(Debug, Clone)]
pub struct Event {
    pub event_id: u64,
    pub kind: String,
    pub payload: Value,
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn decode_response() {
        let raw = r#"{"id":"r1","type":"response","status":200,"body":{"ok":true}}"#;
        let inbound: Inbound = serde_json::from_str(raw).unwrap();
        match inbound {
            Inbound::Response { id, status, .. } => {
                assert_eq!(id, "r1");
                assert_eq!(status, 200);
            }
            other => panic!("unexpected: {other:?}"),
        }
    }

    #[test]
    fn decode_event() {
        let raw =
            r#"{"type":"event","event_id":42,"kind":"migration_added","payload":{"name":"a"}}"#;
        let inbound: Inbound = serde_json::from_str(raw).unwrap();
        match inbound {
            Inbound::Event { event_id, kind, .. } => {
                assert_eq!(event_id, 42);
                assert_eq!(kind, "migration_added");
            }
            other => panic!("unexpected: {other:?}"),
        }
    }

    #[test]
    fn decode_error() {
        let raw = r#"{"id":"r2","type":"error","status":404,"problem":{"title":"not found"}}"#;
        let inbound: Inbound = serde_json::from_str(raw).unwrap();
        match inbound {
            Inbound::Error { id, status, .. } => {
                assert_eq!(id, "r2");
                assert_eq!(status, 404);
            }
            other => panic!("unexpected: {other:?}"),
        }
    }

    #[test]
    fn encode_request_minimal() {
        let req = Request::new("r1", "GET", "/healthz", None);
        let s = serde_json::to_string(&req).unwrap();
        assert!(s.contains(r#""type":"request""#));
        assert!(s.contains(r#""path":"/healthz""#));
        assert!(!s.contains(r#""body":"#));
    }
}
