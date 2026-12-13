//! Planted-defect hooks for the conformance canaries (frozen in R-0;
//! coordinator-owned).
//!
//! With the `faults` feature, [`active`] reports whether a fault was
//! requested in the `PENG_FAULT` environment variable (comma-separated
//! names). Without it, [`active`] is a constant `false` that the compiler
//! removes, so release artifacts carry no hooks.
//!
//! Each fault names a defect class the corpus, the differential tests or
//! the blind suite must catch (plan 5.2, "Planted mutants"). The task that
//! owns the code inserts `if faults::active(Fault::X) { <defect> }` at the
//! point its contract names.

/// A planted defect.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Fault {
    /// R-b: the bookkeeping insert is skipped.
    StoreDropsInsert,
    /// R-b: listing applied rows returns nothing.
    StoreListEmpty,
    /// R-b: Up and Down take no lock.
    NoLock,
    /// R-b: the body and the bookkeeping row commit separately.
    SeparateTransactions,
    /// R-b: Up reports success when a migration fails.
    UpSwallowsErrors,
    /// R-a3: the validator accepts everything.
    ValidatorSkipped,
    /// R-a3: a BOM is not whitespace for the lexer.
    BomNotWhitespace,
    /// R-a3: the directive is accepted on any line.
    DirectiveLaterLine,
    /// R-b: FK-off compares violation counts per table pair, not keys.
    FkCompareCounts,
    /// R-b: FK-off skips the violation check.
    FkCheckSkipped,
    /// R-b: foreign keys are not turned back on after FK-off.
    FkNotRestored,
    /// R-a1: the checksum covers the trimmed body.
    ChecksumTrimmed,
    /// R-a1: versions are ordered numerically.
    NumericVersionOrder,
    /// R-b: Status creates the database file.
    StatusCreatesDatabase,
    /// R-a4: the lock path does not resolve symlinks.
    LockIgnoresSymlinks,
    /// R-a2: FK text values are always quoted (the pre-PR #6 Go bug).
    FkKeyQuotesNumericText,
    /// R-a1: duplicate versions are accepted.
    DuplicateVersionsAccepted,
    /// R-cli: the CLI exits 0 when the operation failed.
    CliExitZeroOnFailure,
    /// I-adopt: Adopt aborts the process after inserting its rows, before
    /// COMMIT (a crash in the middle of the transaction).
    AdoptCrashBeforeCommit,
}

impl Fault {
    /// Every fault.
    pub const ALL: [Fault; 19] = [
        Fault::StoreDropsInsert,
        Fault::StoreListEmpty,
        Fault::NoLock,
        Fault::SeparateTransactions,
        Fault::UpSwallowsErrors,
        Fault::ValidatorSkipped,
        Fault::BomNotWhitespace,
        Fault::DirectiveLaterLine,
        Fault::FkCompareCounts,
        Fault::FkCheckSkipped,
        Fault::FkNotRestored,
        Fault::ChecksumTrimmed,
        Fault::NumericVersionOrder,
        Fault::StatusCreatesDatabase,
        Fault::LockIgnoresSymlinks,
        Fault::FkKeyQuotesNumericText,
        Fault::DuplicateVersionsAccepted,
        Fault::CliExitZeroOnFailure,
        Fault::AdoptCrashBeforeCommit,
    ];

    /// The snake_case name used in `PENG_FAULT`.
    pub const fn name(self) -> &'static str {
        match self {
            Fault::StoreDropsInsert => "store_drops_insert",
            Fault::StoreListEmpty => "store_list_empty",
            Fault::NoLock => "no_lock",
            Fault::SeparateTransactions => "separate_transactions",
            Fault::UpSwallowsErrors => "up_swallows_errors",
            Fault::ValidatorSkipped => "validator_skipped",
            Fault::BomNotWhitespace => "bom_not_whitespace",
            Fault::DirectiveLaterLine => "directive_later_line",
            Fault::FkCompareCounts => "fk_compare_counts",
            Fault::FkCheckSkipped => "fk_check_skipped",
            Fault::FkNotRestored => "fk_not_restored",
            Fault::ChecksumTrimmed => "checksum_trimmed",
            Fault::NumericVersionOrder => "numeric_version_order",
            Fault::StatusCreatesDatabase => "status_creates_database",
            Fault::LockIgnoresSymlinks => "lock_ignores_symlinks",
            Fault::FkKeyQuotesNumericText => "fk_key_quotes_numeric_text",
            Fault::DuplicateVersionsAccepted => "duplicate_versions_accepted",
            Fault::CliExitZeroOnFailure => "cli_exit_zero_on_failure",
            Fault::AdoptCrashBeforeCommit => "adopt_crash_before_commit",
        }
    }

    /// Parses a name.
    pub fn parse(s: &str) -> Option<Fault> {
        Fault::ALL.into_iter().find(|f| f.name() == s)
    }
}

/// Whether `fault` is planted in this process.
#[cfg(feature = "faults")]
pub fn active(fault: Fault) -> bool {
    use std::sync::OnceLock;
    static SET: OnceLock<Vec<Fault>> = OnceLock::new();
    SET.get_or_init(|| {
        std::env::var("PENG_FAULT")
            .unwrap_or_default()
            .split(',')
            .filter_map(|s| {
                let s = s.trim();
                if s.is_empty() {
                    return None;
                }
                match Fault::parse(s) {
                    Some(f) => Some(f),
                    None => panic!("PENG_FAULT: unknown fault {s:?}"),
                }
            })
            .collect()
    })
    .contains(&fault)
}

/// Whether `fault` is planted in this process: never, without the
/// `faults` feature.
#[cfg(not(feature = "faults"))]
#[inline(always)]
pub const fn active(_fault: Fault) -> bool {
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names_round_trip() {
        for f in Fault::ALL {
            assert_eq!(Fault::parse(f.name()), Some(f));
        }
    }
}
