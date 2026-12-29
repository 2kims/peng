//! Shared data types (frozen in R-0; coordinator-owned).

use std::borrow::Cow;
use std::path::{Path, PathBuf};

use crate::{Error, OrderFile};

/// Which body of a migration.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum Direction {
    Up,
    Down,
}

impl Direction {
    /// `"up"` or `"down"`.
    pub const fn as_str(self) -> &'static str {
        match self {
            Direction::Up => "up",
            Direction::Down => "down",
        }
    }
}

/// A migration's identity.
#[derive(Debug, Clone, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub struct MigrationId {
    pub version: String,
    pub name: String,
}

/// One migration: both bodies as exact bytes, plus the labels used in
/// error messages (contract 5.2: a cleaned path for directory sources,
/// `<version>_<name>.up.sql` for embedded ones).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Migration {
    pub version: String,
    pub name: String,
    pub up: Cow<'static, [u8]>,
    pub down: Cow<'static, [u8]>,
    pub up_label: String,
    pub down_label: String,
}

impl Migration {
    /// Its identity.
    pub fn id(&self) -> MigrationId {
        MigrationId {
            version: self.version.clone(),
            name: self.name.clone(),
        }
    }

    /// The checksum recorded for it: [`crate::checksum`] of the up body.
    pub fn up_checksum(&self) -> String {
        crate::checksum(&self.up)
    }
}

/// Where migrations come from. Implementations must return migrations
/// sorted by version (byte-wise) and reject incomplete pairs and duplicate
/// versions exactly as the contract's discovery rules say (5.2).
pub trait MigrationSource: Send + Sync {
    /// Loads every migration.
    fn load(&self) -> Result<Vec<Migration>, Error>;
    /// How messages name the source: the directory exactly as given for
    /// [`DirSource`] (used by the `missing_files` message), a fixed
    /// description otherwise.
    fn describe(&self) -> String;
    /// The directory the migrations are read from, for sources that read
    /// one ([`DirSource`]); `None` otherwise.
    fn dir(&self) -> Option<&Path> {
        None
    }
    /// The migration order file (contract 5.12); `None` when there is
    /// none, and migrations are then applied in version order.
    fn order(&self) -> Result<Option<OrderFile>, Error> {
        Ok(None)
    }
}

/// Migrations read from a directory (contract 5.2).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct DirSource(pub PathBuf);

/// A migration compiled into the binary by `peng_embed::embed_migrations!`.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct EmbeddedMigration {
    pub version: &'static str,
    pub name: &'static str,
    pub up: &'static [u8],
    pub down: &'static [u8],
}

/// Migrations compiled into the binary, with the content of their order
/// file if they have one.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct StaticSource(pub &'static [EmbeddedMigration], pub Option<&'static [u8]>);

/// Migrations held in memory (for example passed in from JavaScript).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MemorySource(pub Vec<Migration>);

/// Another source with the content of a migration order file, for
/// migrations that do not come from a directory.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OrderedSource<S> {
    pub source: S,
    pub order: Vec<u8>,
}

/// How messages name an order that is not a file.
fn order_in_memory(source: &impl MigrationSource, content: &[u8]) -> OrderFile {
    OrderFile {
        label: "the migration order".to_owned(),
        dir: source.describe(),
        content: content.to_vec(),
    }
}

impl<S: MigrationSource> MigrationSource for OrderedSource<S> {
    fn load(&self) -> Result<Vec<Migration>, Error> {
        self.source.load()
    }
    fn describe(&self) -> String {
        self.source.describe()
    }
    fn dir(&self) -> Option<&Path> {
        self.source.dir()
    }
    fn order(&self) -> Result<Option<OrderFile>, Error> {
        Ok(Some(order_in_memory(&self.source, &self.order)))
    }
}

impl MigrationSource for DirSource {
    fn load(&self) -> Result<Vec<Migration>, Error> {
        crate::source::load_dir(&self.0)
    }
    fn describe(&self) -> String {
        self.0.to_string_lossy().into_owned()
    }
    fn dir(&self) -> Option<&Path> {
        Some(&self.0)
    }
    fn order(&self) -> Result<Option<OrderFile>, Error> {
        crate::order::read_dir(&self.0)
    }
}

impl MigrationSource for StaticSource {
    fn load(&self) -> Result<Vec<Migration>, Error> {
        crate::source::load_static(self.0)
    }
    fn describe(&self) -> String {
        "embedded migrations".to_owned()
    }
    fn order(&self) -> Result<Option<OrderFile>, Error> {
        Ok(self.1.map(|content| order_in_memory(self, content)))
    }
}

impl MigrationSource for MemorySource {
    fn load(&self) -> Result<Vec<Migration>, Error> {
        crate::source::load_memory(&self.0)
    }
    fn describe(&self) -> String {
        "in-memory migrations".to_owned()
    }
}

/// A file name that matches the migration pattern (contract 5.2).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FileNameMatch {
    pub version: String,
    pub name: String,
    pub direction: Direction,
}

/// A value read from a foreign-key column, for [`crate::encode_fk_values`].
/// Text is bytes: SQLite text is not guaranteed to be valid UTF-8.
#[derive(Debug, Clone, PartialEq)]
pub enum FkValue {
    Null,
    Integer(i64),
    Real(f64),
    Text(Vec<u8>),
    Blob(Vec<u8>),
}

/// How a transaction begins (`_txlock`, contract 5.9).
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum TxLock {
    Deferred,
    #[default]
    Immediate,
    Exclusive,
}

/// A normalized DSN taken apart for opening (contract 5.9, D-R8).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParsedDsn {
    /// The database file path.
    pub path: PathBuf,
    /// `_pragma` values as `(name, value)` where `name` is the PRAGMA name
    /// (text before `(`, trimmed, lower-cased) and `value` is the whole
    /// `_pragma` value as given (`("busy_timeout", "busy_timeout(5000)")`),
    /// in the order to apply them,
    /// the modernc driver's order (contract 5.9): values whose trimmed,
    /// lower-cased text starts with `busy_timeout` first, then the rest
    /// sorted by trimmed, lower-cased text. The engine runs each as
    /// `pragma <value>` where `<value>` is the whole `_pragma` value.
    pub pragmas: Vec<(String, String)>,
    pub txlock: TxLock,
}
