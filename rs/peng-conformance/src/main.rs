//! Owned by task R-m. R-0 stub; the command shapes below are frozen (the
//! task contracts in `.agents/tasks/` call them).
//!
//! ```text
//! peng-conformance run     --engine <spec> [--corpus <dir>] [--kinds k1,k2] [--filter s]
//! peng-conformance digest  --engine <spec> [--corpus <dir>] [--kinds k1,k2]
//! peng-conformance mutants --engine <spec> [--corpus <dir>] --faults f1,f2
//! peng-conformance output-mutants --engine <spec> [--corpus <dir>]
//! ```
//!
//! - `--corpus` defaults to `../corpus` (relative to `rs/`).
//! - `--kinds` takes vector kinds and `scenario`; absent means all.
//! - `run` prints a line per case (`PASS`/`FAIL kind/id: detail`) and a
//!   summary; exit 0 when every case passed, 1 otherwise.
//! - `digest` prints the sorted digest lines of `corpus/README.md` and
//!   exits 0 even when cases fail (the verifier compares the lines), but
//!   exits 1 when the engine cannot be driven at all.
//! - `mutants` runs the corpus once per planted fault (`PENG_FAULT=<f>`
//!   on an engine built with `--features faults`) and exits 0 only when
//!   every named fault makes at least one case fail; it prints, per fault,
//!   the cases that caught it.
//! - `output-mutants` does the same for every `OutputMutant` wrapped
//!   around the engine.
//! - Engine specs: `cmd:<path>` (a program implementing the CLI contract),
//!   `node:<addon path>` (`node rs/node-shim/cli.js` with
//!   `PENG_NODE_ADDON`).
//! - Exit 2 on usage errors.

fn main() {
    eprintln!("peng-conformance: not implemented (R-m)");
    std::process::exit(2);
}
