//! The asynchronous operations (`up`, `down`, `status`, `drift`): each
//! runs on the libuv thread pool and resolves with the JSON object the CLI
//! would print (contract section 2).

use std::panic::{AssertUnwindSafe, catch_unwind};

use napi::Env;
use napi::ScopedTask;
use napi::bindgen_prelude::Unknown;
use peng_core::Error;
use peng_sqlite::{DirSource, DownOutcome, MemorySource, Migrator, Options, UpOutcome};
use serde_json::Value;

use crate::args::{Parsed, Source};

/// Which operation.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Command {
    Up,
    Down,
    Status,
    Drift,
}

/// One operation, moved to a pool thread.
#[derive(Debug)]
pub struct Operation {
    command: Command,
    input: Option<Parsed>,
}

impl Operation {
    pub(crate) fn new(command: Command, input: Parsed) -> Operation {
        Operation {
            command,
            input: Some(input),
        }
    }
}

impl<'task> ScopedTask<'task> for Operation {
    type Output = Value;
    type JsValue = Unknown<'task>;

    fn compute(&mut self) -> napi::Result<Value> {
        let command = self.command;
        let input = self
            .input
            .take()
            .ok_or_else(|| napi::Error::from_reason("peng-node: operation ran twice"))?;
        guard(move || run(command, input)).map_err(napi::Error::from_reason)
    }

    fn resolve(&mut self, env: &'task Env, output: Value) -> napi::Result<Unknown<'task>> {
        env.to_js_value(&output)
    }
}

/// Runs `f`, turning a panic into an error: a panic must not unwind across
/// the thread pool's C frames (that aborts the host process).
///
/// The error is a `String`, not a `napi::Error`, on purpose: dropping a
/// `napi::Error` references Node-API symbols (`napi_delete_reference`, ...)
/// that only the host process provides. The cdylib links with them left
/// undefined, but this crate's unit-test binary does not, so any code a
/// Rust test reaches must not create one.
pub(crate) fn guard<T>(f: impl FnOnce() -> T) -> Result<T, String> {
    catch_unwind(AssertUnwindSafe(f)).map_err(|payload| {
        let what = payload
            .downcast_ref::<&str>()
            .map(|s| (*s).to_owned())
            .or_else(|| payload.downcast_ref::<String>().cloned())
            .unwrap_or_else(|| "unknown panic payload".to_owned());
        format!("peng-node: panic in the engine: {what}")
    })
}

fn migrator(input: Parsed) -> Result<Migrator, Error> {
    let Parsed {
        dsn,
        source,
        options,
    } = input;
    new_migrator(&dsn, source, options)
}

fn new_migrator(dsn: &str, source: Source, options: Options) -> Result<Migrator, Error> {
    match source {
        Source::Dir(d) => Migrator::new(dsn, DirSource(d), options),
        Source::Memory(list) => Migrator::new(dsn, MemorySource(list), options),
    }
}

/// Runs one operation and encodes its result exactly as `peng-migrate`
/// does (`rs/peng-migrate/src/cli.rs`, `execute`).
pub(crate) fn run(command: Command, input: Parsed) -> Value {
    match command {
        Command::Up => peng_report::up(&match migrator(input) {
            Ok(m) => m.up(),
            Err(e) => UpOutcome {
                applied: Vec::new(),
                error: Some(e),
            },
        }),
        Command::Down => peng_report::down(&match migrator(input) {
            Ok(m) => m.down(),
            Err(e) => DownOutcome {
                reverted: None,
                error: Some(e),
            },
        }),
        Command::Status => peng_report::status(&migrator(input).and_then(|m| m.status())),
        Command::Drift => peng_report::drift(&migrator(input).and_then(|m| m.drift())),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_panic_becomes_an_error() {
        let e = guard(|| -> u8 { panic!("boom {}", 7) }).unwrap_err();
        assert!(e.contains("boom 7"), "{e}");
        let e = guard(|| -> u8 { panic!("static") }).unwrap_err();
        assert!(e.contains("static"), "{e}");
        assert_eq!(guard(|| 3).unwrap(), 3);
    }

    #[test]
    fn a_bad_dsn_fails_every_operation_without_panicking() {
        for (command, name) in [
            (Command::Up, "up"),
            (Command::Down, "down"),
            (Command::Status, "status"),
            (Command::Drift, "drift"),
        ] {
            let v = run(
                command,
                Parsed {
                    dsn: "   ".into(),
                    source: Source::Memory(Vec::new()),
                    options: Options::default(),
                },
            );
            assert_eq!(v["command"], name);
            assert_eq!(v["ok"], false);
            assert_eq!(v["schema"], 1);
            assert!(v["error"]["category"].is_string());
        }
    }
}
