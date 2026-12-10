//! Owned by task R-a3. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a3 implements it. Keep the signatures.

use crate::Error;

/// Contract 5.6. Planted faults: `ValidatorSkipped` accepts everything;
/// `BomNotWhitespace` lexes a BOM as a word.
pub(crate) fn validate_migration_sql(label: &str, _sql: &[u8]) -> Result<(), Error> {
    Err(Error::internal(format!(
        "not implemented (R-a3): validate {label}"
    )))
}
