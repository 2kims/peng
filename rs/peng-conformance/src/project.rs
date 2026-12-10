//! Owned by task R-m. R-0 stub: keep the signatures.

use serde_json::Value;

pub(crate) fn project(result: &Value, _roots: &[String]) -> Value {
    result.clone()
}

pub(crate) fn subset_match(_expect: &Value, _actual: &Value) -> Result<(), String> {
    Err("not implemented (R-m): subset_match".into())
}
