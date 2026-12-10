//! Owned by task R-m. R-0 stub: keep the signatures.

use std::path::Path;

use crate::{CaseResult, Engine, EngineError};

pub(crate) fn run(
    _engine: &dyn Engine,
    _corpus_dir: &Path,
    _sel: Option<&str>,
) -> Result<Vec<CaseResult>, EngineError> {
    Err(EngineError("not implemented (R-m): scenarios".into()))
}
