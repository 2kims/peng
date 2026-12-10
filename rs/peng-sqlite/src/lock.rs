//! Owned by task R-a4. R-0 stub: keep the signatures.
//!
//! Contract 5.8: sidecar `<resolved db path>.peng-lock` (0600, dirs 0755,
//! never deleted); `flock(2)` exclusive non-blocking on Unix, `LockFileEx`
//! on a range including byte 0 on Windows (std `File::try_lock` does both);
//! retry every 50 ms until acquired, timed out or cancelled. Planted fault:
//! `LockIgnoresSymlinks` skips path resolution.

use std::path::{Path, PathBuf};
use std::time::Duration;

use peng_core::Error;

use crate::CancelToken;

/// A held lock; released when dropped.
#[derive(Debug)]
pub(crate) struct LockGuard {
    #[allow(dead_code)]
    file: std::fs::File,
}

/// The sidecar path for a database path, after symlink resolution.
#[allow(dead_code)]
pub(crate) fn lock_path(db_path: &Path) -> PathBuf {
    let mut s = db_path.as_os_str().to_owned();
    s.push(".peng-lock");
    PathBuf::from(s)
}

/// Blocks until the lock is held, `timeout` passes or `cancel` fires.
/// Errors are category `lock` with `path` (and `cancelled: true` when
/// cancelled), messages as contract section 6 (`peng/sqlite: ...`).
#[allow(dead_code)]
pub(crate) fn acquire(
    db_path: &Path,
    _timeout: Option<Duration>,
    _cancel: Option<&CancelToken>,
) -> Result<LockGuard, Error> {
    Err(Error::internal(format!(
        "not implemented (R-a4): lock {}",
        db_path.display()
    )))
}
