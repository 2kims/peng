//! Owned by task R-a1. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a1 implements it. Keep the signatures.

use crate::FileNameMatch;

/// Contract 5.2, pattern `^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$` (ASCII digits).
pub(crate) fn parse(_file_name: &str) -> Option<FileNameMatch> {
    None
}
