//! Owned by task R-b. R-0 stub: keep the signatures.
//!
//! Contract 5.3 (Up), 5.4 (Down), 5.5 (one body), 5.10 (Status, Drift).
//! Planted faults: `NoLock`, `UpSwallowsErrors`, `SeparateTransactions`,
//! `StatusCreatesDatabase` (here or in `conn`/`store`, wherever the
//! defect naturally lives).

use peng_core::Error;

use crate::{DownOutcome, DriftReport, MigrationStatus, Migrator, UpOutcome};

pub(crate) fn up(_m: &Migrator) -> UpOutcome {
    UpOutcome {
        applied: Vec::new(),
        error: Some(Error::internal("not implemented (R-b): up")),
    }
}

pub(crate) fn down(_m: &Migrator) -> DownOutcome {
    DownOutcome {
        reverted: None,
        error: Some(Error::internal("not implemented (R-b): down")),
    }
}

pub(crate) fn status(_m: &Migrator) -> Result<Vec<MigrationStatus>, Error> {
    Err(Error::internal("not implemented (R-b): status"))
}

pub(crate) fn drift(_m: &Migrator) -> Result<DriftReport, Error> {
    Err(Error::internal("not implemented (R-b): drift"))
}
