//! Connection layer: pumps frames in and out of the spawned gindog
//! process, routes responses back to the originating caller, and exposes
//! a channel of server-pushed events.

use std::collections::HashMap;
use std::io::BufReader;
use std::process::{Child, ChildStdin, ChildStdout};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{channel, sync_channel, Receiver, SyncSender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

use anyhow::{anyhow, Context, Result};
use serde_json::Value;

use super::envelope::{Event, Inbound, Request};
use super::frame::{read_frame, write_frame};

/// A successful response from the server. Non-2xx statuses are not
/// errors at this layer — handlers may legitimately return 404/409 and
/// callers want to inspect the body. The typed API layer translates
/// 4xx/5xx into [`anyhow::Error`] where appropriate.
#[derive(Debug, Clone)]
pub struct Response {
    pub status: u16,
    pub body: Value,
}

/// A live IPC connection to a spawned gindog server. Cheap to clone
/// via `Arc<Conn>`; do not construct directly — see `client::spawn`.
pub struct Conn {
    writer: Mutex<ChildStdin>,
    pending: Arc<Mutex<HashMap<String, SyncSender<Result<Response>>>>>,
    events_rx: Mutex<Receiver<Event>>,
    next_id: AtomicU64,
    _child: Mutex<Child>,
}

impl Conn {
    /// Wire up reader/writer over the given child process pipes. Spawns
    /// one OS thread for the reader. The returned Conn owns the child;
    /// dropping it kills the process.
    pub fn new(child: Child, stdin: ChildStdin, stdout: ChildStdout) -> Arc<Self> {
        let (event_tx, event_rx) = channel::<Event>();
        let pending: Arc<Mutex<HashMap<String, SyncSender<Result<Response>>>>> =
            Arc::new(Mutex::new(HashMap::new()));
        let pending_for_reader = Arc::clone(&pending);

        // Reader thread: parse frames, decode envelopes, route.
        thread::spawn(move || {
            let mut r = BufReader::new(stdout);
            loop {
                let raw = match read_frame(&mut r) {
                    Ok(Some(b)) => b,
                    Ok(None) => break, // clean EOF
                    Err(e) => {
                        // Best-effort: fail every pending request with
                        // the error and exit. The connection is dead.
                        let msg = format!("ipc reader: {e}");
                        let mut p = pending_for_reader.lock().unwrap();
                        for (_, tx) in p.drain() {
                            let _ = tx.send(Err(anyhow!(msg.clone())));
                        }
                        break;
                    }
                };
                let inbound: Inbound = match serde_json::from_slice(&raw) {
                    Ok(v) => v,
                    Err(e) => {
                        eprintln!("ipc reader: malformed envelope: {e}");
                        continue;
                    }
                };
                match inbound {
                    Inbound::Response { id, status, body } => {
                        if let Some(tx) = pending_for_reader.lock().unwrap().remove(&id) {
                            let _ = tx.send(Ok(Response { status, body }));
                        }
                    }
                    Inbound::Error {
                        id,
                        status,
                        problem,
                    } => {
                        if let Some(tx) = pending_for_reader.lock().unwrap().remove(&id) {
                            let _ = tx.send(Ok(Response {
                                status,
                                body: problem,
                            }));
                        }
                    }
                    Inbound::Event {
                        event_id,
                        kind,
                        payload,
                    } => {
                        let _ = event_tx.send(Event {
                            event_id,
                            kind,
                            payload,
                        });
                    }
                    // The first viz cut doesn't subscribe to streams via
                    // the /events route — events come as unsolicited
                    // envelopes — so chunk/stream_end are dropped quietly.
                    Inbound::Chunk { .. } => {}
                    Inbound::StreamEnd { .. } => {}
                }
            }
            // Reader exit: drop sentinel into events_rx via send-fail.
        });

        Arc::new(Self {
            writer: Mutex::new(stdin),
            pending,
            events_rx: Mutex::new(event_rx),
            next_id: AtomicU64::new(1),
            _child: Mutex::new(child),
        })
    }

    /// Synchronously send a request and wait for its response. Blocks
    /// the calling thread until the reader thread routes the response
    /// (or the connection dies). Safe to call from many threads.
    ///
    /// `timeout` defaults to 30s if None.
    pub fn call(
        &self,
        method: &str,
        path: &str,
        body: Option<&Value>,
        timeout: Option<Duration>,
    ) -> Result<Response> {
        let id = self.next_id.fetch_add(1, Ordering::SeqCst).to_string();
        let (tx, rx) = sync_channel::<Result<Response>>(1);
        self.pending.lock().unwrap().insert(id.clone(), tx);

        let req = Request::new(&id, method, path, body);
        let payload = serde_json::to_vec(&req).context("encode request")?;
        {
            let mut w = self.writer.lock().unwrap();
            if let Err(e) = write_frame(&mut *w, &payload) {
                self.pending.lock().unwrap().remove(&id);
                return Err(e).context("write frame");
            }
        }

        let to = timeout.unwrap_or(Duration::from_secs(30));
        match rx.recv_timeout(to) {
            Ok(Ok(res)) => Ok(res),
            Ok(Err(e)) => Err(e),
            Err(_) => {
                self.pending.lock().unwrap().remove(&id);
                Err(anyhow!("ipc call timed out after {to:?}"))
            }
        }
    }

    /// Non-blocking event poll. Returns Some(event) if one is queued,
    /// None otherwise. Callers (the TUI event loop) should call this
    /// in a tight loop on each tick.
    pub fn try_next_event(&self) -> Option<Event> {
        self.events_rx.lock().unwrap().try_recv().ok()
    }
}

impl std::fmt::Debug for Conn {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let pending = self.pending.lock().unwrap().len();
        write!(f, "Conn{{pending:{pending}}}")
    }
}
