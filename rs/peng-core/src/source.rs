//! Owned by task R-a1. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a1 implements it. Keep the signatures.

use std::path::Path;

use crate::{EmbeddedMigration, Error, Migration};

/// Contract 5.2: read, pair, check (duplicate versions, missing halves, in
/// (version, name) order) and sort a directory. Planted faults:
/// `NumericVersionOrder` sorts versions numerically;
/// `DuplicateVersionsAccepted` skips the duplicate-version check.
pub(crate) fn load_dir(dir: &Path) -> Result<Vec<Migration>, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a1): load_dir {}",
        dir.display()
    )))
}

/// Embedded migrations: labels `<version>_<name>.up.sql` / `.down.sql`;
/// sorted and duplicate-checked like a directory.
pub(crate) fn load_static(_migrations: &[EmbeddedMigration]) -> Result<Vec<Migration>, Error> {
    Err(Error::internal("not implemented (R-a1): load_static"))
}

/// In-memory migrations: sorted and duplicate-checked like a directory.
pub(crate) fn load_memory(_migrations: &[Migration]) -> Result<Vec<Migration>, Error> {
    Err(Error::internal("not implemented (R-a1): load_memory"))
}

/// Go `filepath.Join(dir, file)` (joins, then `filepath.Clean`).
pub(crate) fn join_label(dir: &Path, file: &str) -> String {
    format!("{}/{file}", dir.display())
}
