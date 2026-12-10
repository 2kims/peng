//! Owned by task R-a3. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a3 implements it. Keep the signatures.

use crate::Error;

/// Contract 5.7, directive. Planted fault: `DirectiveLaterLine` accepts
/// the directive on any line.
pub(crate) fn foreign_keys_directive(label: &str, _sql: &[u8]) -> Result<bool, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a3): directive {label}"
    )))
}
