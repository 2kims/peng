//! Pure, byte-oriented parts of peng's SQLite migration engine: migration
//! discovery, checksums, the validator, the foreign-key directive, DSN
//! normalization, `applied_at` parsing and foreign-key value encoding.
//!
//! The behavior is defined by `docs/rust-compat-contract.md`; the Go engine
//! is the reference, and the corpus under `corpus/` pins it.
//!
//! This file, `error.rs`, `types.rs` and `faults.rs` are frozen in R-0 and
//! owned by the coordinator. Each private module is owned by one task:
//!
//! | Module | Task |
//! |---|---|
//! | `filename`, `checksum`, `timestamp`, `source` | R-a1 |
//! | `dsn`, `gofmt`, `fkenc` | R-a2 |
//! | `validate`, `directive`, `empty` | R-a3 |
//!
//! A task implements the `pub(crate)` functions its module declares, with
//! exactly the signatures below; the public API cannot change without the
//! coordinator.

mod error;
pub mod faults;
mod utf8;
pub use utf8::go_lossy_utf8;
mod types;

mod checksum;
mod directive;
mod dsn;
mod empty;
mod filename;
mod fkenc;
mod gofmt;
mod order;
mod source;
mod timestamp;
mod validate;

use std::path::Path;

pub use directive::FkMode;
pub use error::{Category, Error, Fields, Issue, Violation};
pub use order::{
    ORDER_FILE_NAME, OrderEntry, OrderFile, OrderMismatch, order_mismatch_error, order_mismatches,
    parse_order,
};
pub use types::{
    DirSource, Direction, EmbeddedMigration, FileNameMatch, FkValue, MemorySource, Migration,
    MigrationId, MigrationSource, OrderedSource, ParsedDsn, StaticSource, TxLock,
};

/// Parses a migration file name (contract 5.2). `None` when it does not
/// match the pattern.
pub fn parse_filename(file_name: &str) -> Option<FileNameMatch> {
    filename::parse(file_name)
}

/// Lower-case hex SHA-256 of exactly these bytes.
pub fn checksum(bytes: &[u8]) -> String {
    checksum::sha256_hex(bytes)
}

/// Parses a stored `applied_at` value (contract 5.1) and returns it
/// formatted as Go's `time.RFC3339Nano` in UTC. The error is the unwrapped
/// `unrecognized applied_at timestamp "<s>"` with category `bookkeeping`.
pub fn parse_applied_at(s: &str) -> Result<String, Error> {
    timestamp::parse_applied_at(s)
}

/// Collects the migrations in `dir` (contract 5.2): what [`DirSource`]
/// loads.
pub fn collect(dir: &Path) -> Result<Vec<Migration>, Error> {
    source::load_dir(dir)
}

/// Reads the migration order file in `dir`, if there is one (contract
/// 5.12): what [`DirSource`] returns.
pub fn read_order(dir: &Path) -> Result<Option<OrderFile>, Error> {
    order::read_dir(dir)
}

/// Whether a migrations directory does not exist (Go `os.Stat` and
/// `fs.ErrNotExist`): `require_migrations`' "missing" case.
pub fn dir_is_missing(dir: &Path) -> bool {
    source::dir_is_missing(dir)
}

/// Go's `filepath.Join(dir, file)`: joins and cleans (contract 5.2,
/// labels).
pub fn join_label(dir: &Path, file: &str) -> String {
    source::join_label(dir, file)
}

/// Whether a body is effectively empty (contract 5.5, step 1).
pub fn is_effectively_empty(sql: &[u8]) -> bool {
    empty::is_effectively_empty(sql)
}

/// Rejects statements that cannot run inside peng's transaction
/// (contract 5.6). `label` names the file in messages.
pub fn validate_migration_sql(label: &str, sql: &[u8]) -> Result<(), Error> {
    validate::validate_migration_sql(label, sql)
}

/// Reads the `-- peng:foreign_keys` directive (contract 5.7): `Ok(true)`
/// when the body asks for foreign keys off.
pub fn foreign_keys_directive(label: &str, sql: &[u8]) -> Result<bool, Error> {
    directive::foreign_keys_directive(label, sql)
}

/// Reads the `-- peng:foreign_keys` directive (contract 5.7), telling
/// `off` from `off-strict`.
pub fn foreign_keys_directive_mode(label: &str, sql: &[u8]) -> Result<FkMode, Error> {
    directive::foreign_keys_directive_mode(label, sql)
}

/// Normalizes a DSN (contract 5.9). A relative path is resolved against
/// `base_dir`, or the working directory when `None`.
pub fn normalize_dsn(dsn: &str, base_dir: Option<&Path>) -> Result<String, Error> {
    dsn::normalize(dsn, base_dir)
}

/// Takes a normalized DSN apart for opening (contract 5.9, D-R8): the path,
/// the `_pragma` values to apply and the `_txlock` mode. Unsupported `_`
/// keys fail with `dsn_invalid`.
pub fn parse_normalized_dsn(normalized: &str) -> Result<ParsedDsn, Error> {
    dsn::parse_normalized(normalized.as_bytes())
}

/// [`normalize_dsn`] before the lossy UTF-8 conversion: the bytes Go's
/// string holds. On Unix the path in them can be any bytes, and the engine
/// opens and locks that path, as Go does.
pub fn normalize_dsn_bytes(dsn: &str, base_dir: Option<&Path>) -> Result<Vec<u8>, Error> {
    dsn::normalize_bytes(dsn, base_dir)
}

/// A path held as Go string bytes (from [`normalize_dsn_bytes`]) as a
/// native path: the bytes themselves on Unix, lossy UTF-8 elsewhere (where
/// Go's paths are UTF-16 converted the same way).
pub fn path_from_go_bytes(bytes: &[u8]) -> std::path::PathBuf {
    dsn::gopath::to_path(bytes)
}

/// A path as reports show it (contract 2): its bytes as Go's string holds
/// them, each byte that does not start valid UTF-8 replaced by one U+FFFD,
/// as Go's `encoding/json` and `%s` of a converted string do.
pub fn go_path_string(path: &Path) -> String {
    go_lossy_utf8(&dsn::gopath::from_path(path))
}

/// [`parse_normalized_dsn`] of the bytes [`normalize_dsn_bytes`] returns.
pub fn parse_normalized_dsn_bytes(normalized: &[u8]) -> Result<ParsedDsn, Error> {
    dsn::parse_normalized(normalized)
}

/// Encodes foreign-key column values as a violation key (contract 5.7).
pub fn encode_fk_values(values: &[FkValue]) -> String {
    fkenc::encode(values)
}

/// Go's `strconv.Quote` of `bytes` (invalid UTF-8 escaped as `\x..`).
pub fn go_quote(bytes: &[u8]) -> String {
    gofmt::quote(bytes)
}

/// Go's `strconv.FormatFloat(f, 'g', -1, 64)`.
pub fn go_format_float_g(f: f64) -> String {
    gofmt::format_float_g(f)
}
