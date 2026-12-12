//! [`CliEngine`]: drives a program that implements the CLI contract
//! (`docs/rust-compat-contract.md` sections 1 and 7) as a child process.
//!
//! Anything that is not a well-formed answer is an [`EngineError`]: a
//! spawn failure, a timeout (the child is killed), death by a signal, an
//! exit status other than 0, 1 or 2, stdout that is not exactly one JSON
//! object followed by `\n`, and for `vectors --stdio` a missing, extra,
//! malformed or mismatched response line.

use std::io::{BufRead, BufReader, Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdout, Command, ExitStatus, Stdio};
use std::sync::mpsc;
use std::thread;
use std::time::{Duration, Instant};

use serde_json::Value;

use crate::{CommandResult, Engine, EngineError};

/// An engine reached by spawning a program: `peng-migrate`, `pengoracle`,
/// or `node rs/node-shim/cli.js`.
#[derive(Debug, Clone)]
pub struct CliEngine {
    pub label: String,
    pub program: PathBuf,
    /// Arguments placed before the command (for example the shim script).
    pub prefix_args: Vec<String>,
    /// Extra environment (for example `PENG_FAULT`).
    pub env: Vec<(String, String)>,
    /// Kill the process and fail after this long.
    pub timeout: std::time::Duration,
}

/// How much of stderr an error message quotes.
const STDERR_TAIL: usize = 2000;

impl CliEngine {
    fn spawn(&self, args: &[&str], cwd: &Path, stdin: Stdio) -> Result<Child, EngineError> {
        let mut cmd = Command::new(&self.program);
        cmd.args(&self.prefix_args)
            .args(args)
            .current_dir(cwd)
            .stdin(stdin)
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        // A fault planted in the runner's own environment must not leak
        // into an engine that was not asked for one.
        cmd.env_remove("PENG_FAULT");
        for (k, v) in &self.env {
            cmd.env(k, v);
        }
        cmd.spawn().map_err(|e| {
            self.error(&format!(
                "cannot start {} in {}: {e}",
                self.program.display(),
                cwd.display()
            ))
        })
    }

    fn error(&self, what: &str) -> EngineError {
        EngineError(format!("engine {}: {what}", self.label))
    }

    fn error_with_stderr(&self, what: &str, stderr: &str) -> EngineError {
        let mut tail = stderr.trim_end();
        if tail.len() > STDERR_TAIL {
            let mut cut = tail.len() - STDERR_TAIL;
            while !tail.is_char_boundary(cut) {
                cut += 1;
            }
            tail = &tail[cut..];
        }
        if tail.is_empty() {
            self.error(what)
        } else {
            self.error(&format!("{what}; stderr: {tail}"))
        }
    }

    /// Waits until `deadline`; kills the child when it passes.
    fn wait(&self, child: &mut Child, deadline: Instant) -> Result<ExitStatus, EngineError> {
        let mut pause = Duration::from_millis(1);
        loop {
            match child.try_wait() {
                Ok(Some(status)) => return Ok(status),
                Ok(None) => {}
                Err(e) => {
                    kill(child);
                    return Err(self.error(&format!("wait: {e}")));
                }
            }
            let now = Instant::now();
            if now >= deadline {
                kill(child);
                return Err(self.error(&format!(
                    "timed out after {} ms; killed",
                    self.timeout.as_millis()
                )));
            }
            thread::sleep(pause.min(deadline - now));
            pause = (pause * 2).min(Duration::from_millis(20));
        }
    }

    /// The exit code of a finished process, if it is one a conforming
    /// engine uses.
    fn exit_code(&self, status: ExitStatus, stderr: &str) -> Result<i32, EngineError> {
        match status.code() {
            Some(c @ 0..=2) => Ok(c),
            Some(c) => Err(self.error_with_stderr(
                &format!("exit status {c} (a conforming engine exits 0, 1 or 2)"),
                stderr,
            )),
            None => Err(self.error_with_stderr(&format!("killed by a signal ({status})"), stderr)),
        }
    }
}

fn kill(child: &mut Child) {
    let _ = child.kill();
    let _ = child.wait();
}

/// How long to wait for a pipe to close after its process has exited (a
/// grandchild may still hold it open).
const PIPE_GRACE: Duration = Duration::from_secs(2);

/// Reads a pipe to its end on a thread.
fn read_all<R: Read + Send + 'static>(r: Option<R>) -> mpsc::Receiver<Vec<u8>> {
    let (tx, rx) = mpsc::channel();
    thread::spawn(move || {
        let mut buf = Vec::new();
        if let Some(mut r) = r {
            let _ = r.read_to_end(&mut buf);
        }
        let _ = tx.send(buf);
    });
    rx
}

/// What [`read_all`] read, or `None` when the pipe stayed open.
fn finish(rx: &mpsc::Receiver<Vec<u8>>) -> Option<Vec<u8>> {
    rx.recv_timeout(PIPE_GRACE).ok()
}

fn finish_text(rx: &mpsc::Receiver<Vec<u8>>) -> String {
    String::from_utf8_lossy(&finish(rx).unwrap_or_default()).into_owned()
}

/// Parses `line` (without its `\n`) as exactly one JSON object with
/// nothing before or after it.
pub(crate) fn parse_object_line(line: &[u8]) -> Result<Value, String> {
    let text = std::str::from_utf8(line).map_err(|e| format!("not UTF-8: {e}"))?;
    if !text.starts_with('{') {
        return Err(format!("not a JSON object: {}", quote(text)));
    }
    if text.contains('\n') {
        return Err(format!("more than one line: {}", quote(text)));
    }
    let mut stream = serde_json::Deserializer::from_str(text).into_iter::<Value>();
    let value = match stream.next() {
        Some(Ok(v @ Value::Object(_))) => v,
        Some(Ok(_)) | None => return Err(format!("not a JSON object: {}", quote(text))),
        Some(Err(e)) => return Err(format!("invalid JSON ({e}): {}", quote(text))),
    };
    if stream.byte_offset() != text.len() {
        return Err(format!(
            "trailing data after the JSON object: {}",
            quote(text)
        ));
    }
    Ok(value)
}

/// Parses a command's whole stdout: one JSON object followed by `\n`.
pub(crate) fn parse_stdout(out: &[u8]) -> Result<Value, String> {
    match out.strip_suffix(b"\n") {
        Some(line) => parse_object_line(line),
        None if out.is_empty() => Err("no output on stdout".into()),
        None => Err(format!(
            "stdout does not end in a newline: {}",
            quote(&String::from_utf8_lossy(out))
        )),
    }
}

fn quote(s: &str) -> String {
    const MAX: usize = 300;
    if s.len() <= MAX {
        return format!("{s:?}");
    }
    let mut cut = MAX;
    while !s.is_char_boundary(cut) {
        cut -= 1;
    }
    format!("{:?}…", &s[..cut])
}

/// One stdout line of `vectors --stdio`, or the end of stdout.
enum Line {
    Text(Vec<u8>),
    Eof,
    Failed(String),
}

fn read_lines(stdout: ChildStdout, tx: mpsc::Sender<Line>) {
    let mut r = BufReader::new(stdout);
    loop {
        let mut buf = Vec::new();
        let msg = match r.read_until(b'\n', &mut buf) {
            Ok(0) => Line::Eof,
            Ok(_) => Line::Text(buf),
            Err(e) => Line::Failed(e.to_string()),
        };
        let done = !matches!(msg, Line::Text(_));
        if tx.send(msg).is_err() || done {
            return;
        }
    }
}

impl Engine for CliEngine {
    fn name(&self) -> String {
        self.label.clone()
    }

    fn command(&self, args: &[String], cwd: &Path) -> Result<CommandResult, EngineError> {
        let deadline = Instant::now() + self.timeout;
        let argv: Vec<&str> = args.iter().map(String::as_str).collect();
        let mut child = self.spawn(&argv, cwd, Stdio::null())?;
        let out = read_all(child.stdout.take());
        let err = read_all(child.stderr.take());
        let in_command = |e: EngineError| EngineError(format!("{e} (command: {})", argv.join(" ")));
        let status = self.wait(&mut child, deadline).map_err(in_command)?;
        let stderr = finish_text(&err);
        let exit = self.exit_code(status, &stderr).map_err(in_command)?;
        let Some(stdout) = finish(&out) else {
            return Err(in_command(self.error_with_stderr(
                "stdout stayed open after the process exited",
                &stderr,
            )));
        };
        let json =
            parse_stdout(&stdout).map_err(|e| in_command(self.error_with_stderr(&e, &stderr)))?;
        Ok(CommandResult { exit, json, stderr })
    }

    fn vectors(&self, requests: &[Value], cwd: &Path) -> Result<Vec<Value>, EngineError> {
        let deadline = Instant::now() + self.timeout;
        let mut lines = Vec::with_capacity(requests.len());
        for r in requests {
            if !r.is_object() {
                return Err(self.error(&format!("vector request is not an object: {r}")));
            }
            let mut l = serde_json::to_vec(r).map_err(|e| self.error(&e.to_string()))?;
            l.push(b'\n');
            lines.push(l);
        }
        let mut child = self.spawn(&["vectors", "--stdio"], cwd, Stdio::piped())?;
        let stdin = child.stdin.take();
        // Write from a thread: an engine that answers before reading all
        // input must not deadlock against a full pipe.
        let writer = thread::spawn(move || {
            if let Some(mut w) = stdin {
                for l in lines {
                    if w.write_all(&l).is_err() {
                        return;
                    }
                }
                let _ = w.flush();
            }
        });
        let err = read_all(child.stderr.take());
        let (tx, rx) = mpsc::channel();
        if let Some(out) = child.stdout.take() {
            thread::spawn(move || read_lines(out, tx));
        }
        let result = self.collect_responses(requests, &rx, deadline);
        let result = match result {
            Ok(responses) => match self.wait(&mut child, deadline) {
                Ok(status) => {
                    let stderr = finish_text(&err);
                    match self.exit_code(status, &stderr) {
                        Ok(0) => Ok(responses),
                        Ok(c) => Err(self.error_with_stderr(
                            &format!("vectors --stdio exited {c} after its responses"),
                            &stderr,
                        )),
                        Err(e) => Err(e),
                    }
                }
                Err(e) => Err(e),
            },
            Err(what) => {
                kill(&mut child);
                Err(self.error_with_stderr(&format!("vectors --stdio: {what}"), &finish_text(&err)))
            }
        };
        // The writer ends once the child is gone (a broken pipe at worst).
        drop(writer);
        result
    }
}

impl CliEngine {
    /// Reads one response line per request, then the end of stdout.
    fn collect_responses(
        &self,
        requests: &[Value],
        rx: &mpsc::Receiver<Line>,
        deadline: Instant,
    ) -> Result<Vec<Value>, String> {
        let next = || -> Result<Line, String> {
            let left = deadline.saturating_duration_since(Instant::now());
            match rx.recv_timeout(left) {
                Ok(l) => Ok(l),
                Err(mpsc::RecvTimeoutError::Timeout) => Err(format!(
                    "timed out after {} ms; killed",
                    self.timeout.as_millis()
                )),
                Err(mpsc::RecvTimeoutError::Disconnected) => Ok(Line::Eof),
            }
        };
        let mut out = Vec::with_capacity(requests.len());
        for (i, req) in requests.iter().enumerate() {
            let line = match next()? {
                Line::Text(t) => t,
                Line::Eof => {
                    return Err(format!(
                        "stdout ended after {i} of {} responses",
                        requests.len()
                    ));
                }
                Line::Failed(e) => return Err(format!("read stdout: {e}")),
            };
            let Some(body) = line.strip_suffix(b"\n") else {
                return Err(format!(
                    "response {i} does not end in a newline: {}",
                    quote(&String::from_utf8_lossy(&line))
                ));
            };
            let resp = parse_object_line(body).map_err(|e| format!("response {i}: {e}"))?;
            if let Some(id) = req.get("id")
                && resp.get("id") != Some(id)
            {
                return Err(format!(
                    "response {i} has id {}, want {id}",
                    resp.get("id").map_or("none".into(), Value::to_string)
                ));
            }
            out.push(resp);
        }
        match next()? {
            Line::Eof => Ok(out),
            Line::Text(t) => Err(format!(
                "extra output after {} responses: {}",
                requests.len(),
                quote(&String::from_utf8_lossy(&t))
            )),
            Line::Failed(e) => Err(format!("read stdout: {e}")),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn stdout_must_be_one_object_and_a_newline() {
        assert_eq!(parse_stdout(b"{\"ok\":true}\n"), Ok(json!({"ok": true})));
        for bad in [
            &b""[..],
            b"\n",
            b"{\"ok\":true}",
            b"{\"ok\":true}\n\n",
            b"{\"ok\":true}\n{\"ok\":true}\n",
            b"{\"ok\":true} {}\n",
            b" {\"ok\":true}\n",
            b"{\"ok\":true} \n",
            b"[1]\n",
            b"\"x\"\n",
            b"not json\n",
            b"{\"ok\":\n",
            b"{\"ok\":\xff}\n",
        ] {
            assert!(
                parse_stdout(bad).is_err(),
                "{:?}",
                String::from_utf8_lossy(bad)
            );
        }
    }
}
