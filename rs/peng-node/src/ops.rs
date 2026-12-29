//! The asynchronous operations. Each resolves with the JSON object the CLI
//! would print (contract section 2), read through `JSON.parse`.
//!
//! `status` and `drift` never wait for the lock and run on the libuv pool.
//! `up` and `down` can wait for the lock indefinitely, so each runs on a
//! thread of its own and resolves through a deferred promise: lock waits
//! never occupy pool threads that `status`, `drift` or other add-ons need.

use std::panic::{AssertUnwindSafe, catch_unwind};

use napi::Env;
use napi::ScopedTask;
use napi::bindgen_prelude::{Object, Unknown};
use peng_core::Error;
use peng_sqlite::{
    Adopt, AdoptOutcome, DirSource, DownOutcome, MemorySource, Migrator, Options, OrderedSource,
    UpOutcome,
};
use serde_json::Value;

use crate::args::{Parsed, Source};
use crate::progress::Sink;

/// Which operation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum Command {
    Up,
    Down,
    Adopt(Adopt),
    Status,
    Drift,
}

/// A `status` or `drift`, moved to a pool thread.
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
        let command = self.command.clone();
        let input = self
            .input
            .take()
            .ok_or_else(|| napi::Error::from_reason("peng-node: operation ran twice"))?;
        guard(move || run(command, input)).map_err(napi::Error::from_reason)
    }

    fn resolve(&mut self, env: &'task Env, output: Value) -> napi::Result<Unknown<'task>> {
        crate::json::to_js(env, &output)
    }
}

/// Starts an `up`, `down` or `adopt` on a thread of its own and returns its promise.
pub(crate) fn spawn<'e>(env: &'e Env, command: Command, input: Parsed) -> napi::Result<Object<'e>> {
    spawn_with(env, command, input, None)
}

/// [`spawn`] with an optional progress sink (`up` only): its events are
/// all delivered before the promise settles.
pub(crate) fn spawn_with<'e>(
    env: &'e Env,
    command: Command,
    input: Parsed,
    sink: Option<Sink>,
) -> napi::Result<Object<'e>> {
    let (deferred, promise) = env.create_deferred()?;
    let label = format!("{command:?}");
    std::thread::Builder::new()
        .name(format!("peng-node-{label}").to_lowercase())
        .spawn(move || {
            let result = guard(|| match &sink {
                Some(s) if command == Command::Up => {
                    run_up_with(input, &mut |p| s.send(p)).to_string()
                }
                _ => run(command, input).to_string(),
            });
            if let Some(s) = sink {
                s.flush();
            }
            match result {
                Ok(text) => deferred.resolve(move |env: Env| crate::json::parse(&env, text)),
                Err(msg) => deferred.reject(napi::Error::from_reason(msg)),
            }
        })
        .map_err(|e| napi::Error::from_reason(format!("peng-node: start {label} thread: {e}")))?;
    Ok(promise)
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
        Source::Memory(list, None) => Migrator::new(dsn, MemorySource(list), options),
        Source::Memory(list, Some(order)) => {
            let source = OrderedSource {
                source: MemorySource(list),
                order: order.into_bytes(),
            };
            Migrator::new(dsn, source, options)
        }
    }
}

/// `up` reporting progress to `observer`, encoded as [`run`] encodes it.
pub(crate) fn run_up_with(
    input: Parsed,
    observer: &mut dyn FnMut(peng_sqlite::Progress<'_>),
) -> Value {
    peng_report::up(&match migrator(input) {
        Ok(m) => m.up_with_progress(observer),
        Err(e) => UpOutcome {
            error: Some(e),
            ..UpOutcome::default()
        },
    })
}

/// Runs one operation and encodes its result exactly as `peng-migrate`
/// does (`rs/peng-migrate/src/cli.rs`, `execute`).
pub(crate) fn run(command: Command, input: Parsed) -> Value {
    match command {
        Command::Up => peng_report::up(&match migrator(input) {
            Ok(m) => m.up(),
            Err(e) => UpOutcome {
                error: Some(e),
                ..UpOutcome::default()
            },
        }),
        Command::Down => peng_report::down(&match migrator(input) {
            Ok(m) => m.down(),
            Err(e) => DownOutcome {
                reverted: None,
                error: Some(e),
            },
        }),
        Command::Adopt(how) => peng_report::adopt(&match migrator(input) {
            Ok(m) => m.adopt(how),
            Err(e) => AdoptOutcome {
                adopted: Vec::new(),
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
            (Command::Adopt(Adopt::FromUserVersion), "adopt"),
            (Command::Status, "status"),
            (Command::Drift, "drift"),
        ] {
            let v = run(
                command,
                Parsed {
                    dsn: "   ".into(),
                    source: Source::Memory(Vec::new(), None),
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
