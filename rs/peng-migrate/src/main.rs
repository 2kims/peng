//! `peng-migrate`: the CLI of `docs/rust-compat-contract.md` sections 1, 2
//! and 7. Coordinator-owned entry point (R-0); task R-cli implements
//! `cli.rs` (argument parsing, commands, exit status) and `stdio.rs`
//! (`vectors --stdio`).

mod cli;
mod stdio;

use std::io::Write;

fn main() {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let code = if args.first().map(String::as_str) == Some("vectors") {
        stdio::main(&args[1..])
    } else {
        let (json, code) = cli::run(&args);
        let mut out = std::io::stdout().lock();
        let _ = serde_json::to_writer(&mut out, &json);
        let _ = out.write_all(b"\n");
        let _ = out.flush();
        code
    };
    std::process::exit(code);
}
