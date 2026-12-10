//! Owned by task R-a2. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a2 implements it. Keep the signatures.

use std::path::Path;

use crate::{Error, ParsedDsn};

/// Contract 5.9.
pub(crate) fn normalize(dsn: &str, _base_dir: Option<&Path>) -> Result<String, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a2): normalize {dsn:?}"
    )))
}

/// Contract 5.9, D-R8.
pub(crate) fn parse_normalized(normalized: &str) -> Result<ParsedDsn, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a2): parse_normalized {normalized:?}"
    )))
}
