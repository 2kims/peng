//! Owned by task R-a1. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a1 implements it. Keep the signatures.

use crate::Error;

/// Contract 5.1: Go `time.Parse` with seven layouts, result formatted as
/// `time.RFC3339Nano` in UTC.
pub(crate) fn parse_applied_at(s: &str) -> Result<String, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a1): parse_applied_at {s:?}"
    )))
}
