//! Owned by task R-cli. R-0 stub: keep the signature.
//!
//! Contract section 1: parse arguments, run the command through
//! `peng_sqlite::Migrator` / `peng_core`, encode with `peng_report`, and
//! return the JSON object with the exit status (0 ok, 1 failed, 2 usage).
//! Planted fault: `CliExitZeroOnFailure` returns 0 for a failed operation.

use peng_core::{Category, Error};
use serde_json::Value;

pub(crate) fn run(args: &[String]) -> (Value, i32) {
    let cmd = args.first().cloned().unwrap_or_default();
    (
        peng_report::failure(
            &cmd,
            &Error::new(Category::Internal, "not implemented (R-cli)"),
        ),
        1,
    )
}
