//! Owned by task R-a2. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a2 implements it. Keep the signatures.

use crate::FkValue;

/// Contract 5.7, value encoding. Planted fault: `FkKeyQuotesNumericText`
/// always quotes text.
pub(crate) fn encode(_values: &[FkValue]) -> String {
    String::new()
}
