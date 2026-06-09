//! End-to-end IPC integration test: spawn `gindog serve --ipc --no-db`
//! as a subprocess and exercise the framed JSON-RPC protocol against it.
//!
//! Requires the `gindog` binary to be on PATH (or installed at
//! ~/.local/bin/gindog or ~/go/bin/gindog — covers the dev workflow).
//! Skipped silently if no binary can be located.

use std::io::BufReader;
use std::path::PathBuf;
use std::process::{Command, Stdio};

#[path = "../src/client/frame.rs"]
mod frame;

fn find_gindog() -> Option<PathBuf> {
    for candidate in [
        std::env::var("GINDOG_TEST_BIN").ok().map(PathBuf::from),
        Some(PathBuf::from("/usr/local/bin/gindog")),
        std::env::var("HOME")
            .ok()
            .map(|h| PathBuf::from(h + "/.local/bin/gindog")),
        std::env::var("HOME")
            .ok()
            .map(|h| PathBuf::from(h + "/go/bin/gindog")),
    ]
    .into_iter()
    .flatten()
    {
        if candidate.is_file() {
            return Some(candidate);
        }
    }
    // PATH lookup last.
    let path = std::env::var_os("PATH")?;
    for dir in std::env::split_paths(&path) {
        let c = dir.join("gindog");
        if c.is_file() {
            return Some(c);
        }
    }
    None
}

#[test]
fn ipc_healthz_round_trip() {
    let Some(bin) = find_gindog() else {
        eprintln!("gindog binary not found — skipping");
        return;
    };

    let mut child = Command::new(&bin)
        .arg("serve")
        .arg("--ipc")
        .arg("--no-db")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn gindog serve");

    let mut stdin = child.stdin.take().expect("stdin");
    let stdout = child.stdout.take().expect("stdout");
    let mut reader = BufReader::new(stdout);

    let req = br#"{"id":"r1","type":"request","method":"GET","path":"/healthz"}"#.as_slice();
    frame::write_frame(&mut stdin, req).expect("write request frame");

    let body = frame::read_frame(&mut reader)
        .expect("read response frame")
        .expect("response frame present");
    let parsed: serde_json::Value = serde_json::from_slice(&body).expect("response is JSON");

    assert_eq!(parsed["id"], "r1");
    assert_eq!(parsed["type"], "response");
    assert_eq!(parsed["status"], 200);
    assert_eq!(parsed["body"]["ok"], true);

    // Tear down: close stdin, server should EOF and exit.
    drop(stdin);
    let _ = child.wait();
}

#[test]
fn ipc_404_round_trip() {
    let Some(bin) = find_gindog() else { return };

    let mut child = Command::new(&bin)
        .arg("serve")
        .arg("--ipc")
        .arg("--no-db")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn gindog serve");

    let mut stdin = child.stdin.take().expect("stdin");
    let stdout = child.stdout.take().expect("stdout");
    let mut reader = BufReader::new(stdout);

    let req = br#"{"id":"r2","type":"request","method":"GET","path":"/nope"}"#.as_slice();
    frame::write_frame(&mut stdin, req).expect("write");

    let body = frame::read_frame(&mut reader).expect("read").expect("some");
    let parsed: serde_json::Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(parsed["id"], "r2");
    assert_eq!(parsed["status"], 404);

    drop(stdin);
    let _ = child.wait();
}
