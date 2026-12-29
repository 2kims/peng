//! The engine's error type (frozen in R-0; coordinator-owned).
//!
//! Every error carries a [`Category`] from the compatibility contract
//! (`docs/rust-compat-contract.md`, section 4), the full message text, and
//! the typed fields of that category. Go errors are plain wrapped strings;
//! [`Error::wrap`] reproduces Go's `fmt.Errorf("prefix: %w", err)` so the
//! message stays byte-identical where the contract requires it.

use std::fmt;

/// Error categories, contract section 4.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Category {
    Usage,
    DsnInvalid,
    DatabaseNotFound,
    MigrationsDir,
    MigrationPair,
    OutOfOrder,
    EmptyMigration,
    Validation,
    Directive,
    Lock,
    Sql,
    FkViolation,
    FkToggle,
    Bookkeeping,
    MissingFiles,
    Cancelled,
    NewerDatabase,
    Drift,
    AtomicUnsupported,
    MigrationOrder,
    Internal,
}

impl Category {
    /// Every category, in contract order.
    pub const ALL: [Category; 21] = [
        Category::Usage,
        Category::DsnInvalid,
        Category::DatabaseNotFound,
        Category::MigrationsDir,
        Category::MigrationPair,
        Category::OutOfOrder,
        Category::EmptyMigration,
        Category::Validation,
        Category::Directive,
        Category::Lock,
        Category::Sql,
        Category::FkViolation,
        Category::FkToggle,
        Category::Bookkeeping,
        Category::MissingFiles,
        Category::Cancelled,
        Category::NewerDatabase,
        Category::Drift,
        Category::AtomicUnsupported,
        Category::MigrationOrder,
        Category::Internal,
    ];

    /// The contract's snake_case name.
    pub const fn as_str(self) -> &'static str {
        match self {
            Category::Usage => "usage",
            Category::DsnInvalid => "dsn_invalid",
            Category::DatabaseNotFound => "database_not_found",
            Category::MigrationsDir => "migrations_dir",
            Category::MigrationPair => "migration_pair",
            Category::OutOfOrder => "out_of_order",
            Category::EmptyMigration => "empty_migration",
            Category::Validation => "validation",
            Category::Directive => "directive",
            Category::Lock => "lock",
            Category::Sql => "sql",
            Category::FkViolation => "fk_violation",
            Category::FkToggle => "fk_toggle",
            Category::Bookkeeping => "bookkeeping",
            Category::MissingFiles => "missing_files",
            Category::Cancelled => "cancelled",
            Category::NewerDatabase => "newer_database",
            Category::Drift => "drift",
            Category::AtomicUnsupported => "atomic_unsupported",
            Category::MigrationOrder => "migration_order",
            Category::Internal => "internal",
        }
    }

    /// Parses a contract name.
    pub fn parse(s: &str) -> Option<Category> {
        Category::ALL.into_iter().find(|c| c.as_str() == s)
    }

    /// Whether the contract requires byte-identical messages for this
    /// category (contract 4.1, D-R5). `migrations_dir` is not exact: its
    /// message ends in the operating system's error text.
    pub const fn message_is_exact(self) -> bool {
        matches!(
            self,
            Category::MigrationPair
                | Category::OutOfOrder
                | Category::EmptyMigration
                | Category::Validation
                | Category::Directive
                | Category::MissingFiles
                | Category::DsnInvalid
                | Category::DatabaseNotFound
                | Category::NewerDatabase
                | Category::Drift
                | Category::AtomicUnsupported
                | Category::MigrationOrder
        )
    }
}

impl fmt::Display for Category {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(self.as_str())
    }
}

/// One foreign-key violation (contract section 4, `violations`).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Violation {
    pub table: String,
    /// The FK's child columns joined with `", "`.
    pub columns: String,
    /// The encoded key, see [`crate::encode_fk_values`].
    pub values: String,
    pub parent: String,
    /// Rows with this key that were not there before the migration; 0 is
    /// possible only under `off-strict`.
    pub new_rows: u32,
    /// Rows with this key that were there before: set only under
    /// `off-strict` (contract 5.7).
    pub existing_rows: Option<u32>,
}

/// One drift issue carried by a `drift` error (contract 4, `issues`;
/// the shape of `drift`'s issues, section 2).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Issue {
    /// `checksum_changed`, `orphaned`, `out_of_order` or `order_mismatch`.
    pub kind: String,
    pub version: String,
    pub name: String,
    pub detail: String,
}

/// Typed fields; which are set depends on the category (contract 4).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Fields {
    pub path: Option<String>,
    pub file: Option<String>,
    pub line: Option<u32>,
    pub what: Option<String>,
    pub version: Option<String>,
    pub name: Option<String>,
    pub other_name: Option<String>,
    /// `"up"` or `"down"` for an incomplete pair.
    pub missing: Option<String>,
    /// `"up"` or `"down"` for a failed body.
    pub direction: Option<String>,
    pub head: Option<String>,
    pub migrations: Vec<String>,
    pub sqlite_code: Option<String>,
    pub sqlite_message: Option<String>,
    pub violations: Vec<Violation>,
    pub more: Option<u32>,
    pub cancelled: Option<bool>,
    /// Drift issues (`drift`).
    pub issues: Vec<Issue>,
}

/// An engine error.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Error {
    pub category: Category,
    pub message: String,
    pub fields: Box<Fields>,
}

impl Error {
    /// An error with no extra fields.
    pub fn new(category: Category, message: impl Into<String>) -> Error {
        Error {
            category,
            message: message.into(),
            fields: Box::default(),
        }
    }

    /// An `internal` error. A conforming engine never returns one on the
    /// corpus; the R-0 stubs return it until a task implements them.
    pub fn internal(message: impl Into<String>) -> Error {
        Error::new(Category::Internal, message)
    }

    /// Sets fields: `Error::new(..).with(|f| f.line = Some(3))`.
    pub fn with(mut self, set: impl FnOnce(&mut Fields)) -> Error {
        set(&mut self.fields);
        self
    }

    /// Go's `fmt.Errorf("<prefix>: %w", err)`: prepends `prefix` and `": "`
    /// to the message, keeping category and fields.
    pub fn wrap(mut self, prefix: impl AsRef<str>) -> Error {
        self.message = format!("{}: {}", prefix.as_ref(), self.message);
        self
    }
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.message)
    }
}

impl std::error::Error for Error {}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn category_names_round_trip() {
        for c in Category::ALL {
            assert_eq!(Category::parse(c.as_str()), Some(c));
        }
        assert_eq!(Category::parse("nope"), None);
    }

    #[test]
    fn exact_message_categories_are_contract_4_1() {
        let exact = [
            Category::MigrationPair,
            Category::OutOfOrder,
            Category::EmptyMigration,
            Category::Validation,
            Category::Directive,
            Category::MissingFiles,
            Category::DsnInvalid,
            Category::DatabaseNotFound,
            Category::NewerDatabase,
            Category::Drift,
            Category::AtomicUnsupported,
            Category::MigrationOrder,
        ];
        for c in Category::ALL {
            assert_eq!(c.message_is_exact(), exact.contains(&c), "{c}");
        }
    }

    #[test]
    fn display_shows_the_name_and_the_message() {
        for c in Category::ALL {
            assert_eq!(c.to_string(), c.as_str());
        }
        let e = Error::new(Category::Validation, "f.sql:1: x");
        assert_eq!(e.to_string(), "f.sql:1: x");
    }

    #[test]
    fn wrap_prepends_like_go() {
        let e = Error::new(Category::Validation, "f.sql:1: x").wrap("apply 1_a");
        assert_eq!(e.message, "apply 1_a: f.sql:1: x");
        assert_eq!(e.category, Category::Validation);
    }
}
