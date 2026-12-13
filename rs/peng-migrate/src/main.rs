//! `peng-migrate`: the CLI of `docs/rust-compat-contract.md` sections 1, 2
//! and 7. Coordinator-owned entry point (R-0); task R-cli implements
//! `cli.rs` (argument parsing, commands, exit status) and `stdio.rs`
//! (`vectors --stdio`). R-b added the interrupt handler.

mod cli;
mod stdin;
mod stdio;

use std::io::Write;

fn main() {
    let args: Vec<String> = match std::env::args_os()
        .skip(1)
        .map(|a| a.into_string())
        .collect::<Result<_, _>>()
    {
        Ok(args) => args,
        Err(bad) => {
            let e = peng_core::Error::new(
                peng_core::Category::Usage,
                format!("argument {bad:?} is not valid UTF-8"),
            );
            println!("{}", peng_report::failure("", &e));
            std::process::exit(2);
        }
    };
    let code = if args.first().map(String::as_str) == Some("vectors") {
        stdio::main(&args[1..])
    } else {
        let (json, code) = cli::run(&args, interrupt_token());
        let mut out = std::io::stdout().lock();
        let _ = serde_json::to_writer(&mut out, &json);
        let _ = out.write_all(b"\n");
        let _ = out.flush();
        code
    };
    std::process::exit(code);
}

/// A token a stop signal cancels (contract 1: SIGINT, SIGTERM and SIGHUP
/// through ctrlc's `termination` feature; Ctrl-C and Ctrl-Break on
/// Windows), like the Go engine's `signal.NotifyContext(ctx,
/// StopSignals...)`: the running operation stops
/// with category `cancelled` (or `lock` with `cancelled: true`), the JSON
/// is still written and the exit status is 1. Every later stop signal
/// is absorbed too. `None` if the handler cannot be installed; the process
/// then keeps the default disposition.
///
/// A stop signal ignored at start stays ignored, as Go's oracle leaves it
/// out of its stop signals: SIGHUP under `nohup` (a run meant to outlive
/// the session), SIGINT for a job a non-interactive shell starts in the
/// background (`peng-migrate up &` in a script).
fn interrupt_token() -> Option<peng_sqlite::CancelToken> {
    let token = peng_sqlite::CancelToken::new();
    let on_interrupt = token.clone();
    let ignored = stop_signals::ignored();
    let installed = ctrlc::set_handler(move || on_interrupt.cancel()).is_ok();
    stop_signals::ignore(&ignored);
    installed.then_some(token)
}

/// The stop signals' dispositions (Unix; elsewhere there are none).
#[cfg(unix)]
#[allow(unsafe_code)] // two libc calls; the workspace denies unsafe elsewhere
mod stop_signals {
    const SIGNALS: [libc::c_int; 3] = [libc::SIGINT, libc::SIGTERM, libc::SIGHUP];

    /// The stop signals that are ignored (`SIG_IGN`).
    pub(super) fn ignored() -> Vec<libc::c_int> {
        SIGNALS
            .into_iter()
            .filter(|&sig| {
                // SAFETY: sigaction with a null new action only reads the
                // current one into `old`, a zeroed plain C struct it fully
                // writes.
                unsafe {
                    let mut old: libc::sigaction = std::mem::zeroed();
                    libc::sigaction(sig, std::ptr::null(), &mut old) == 0
                        && old.sa_sigaction == libc::SIG_IGN
                }
            })
            .collect()
    }

    /// Sets each of `signals` back to ignored.
    pub(super) fn ignore(signals: &[libc::c_int]) {
        for &sig in signals {
            // SAFETY: SIG_IGN installs no handler code; it only changes the
            // disposition of one signal.
            unsafe {
                libc::signal(sig, libc::SIG_IGN);
            }
        }
    }
}

#[cfg(not(unix))]
mod stop_signals {
    pub(super) fn ignored() -> Vec<i32> {
        Vec::new()
    }
    pub(super) fn ignore(_: &[i32]) {}
}
