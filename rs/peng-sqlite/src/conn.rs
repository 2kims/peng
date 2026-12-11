//! Opening a database and running SQL on it (contract 5.9).
//!
//! One connection per operation, no pool. The normalized DSN is opened as
//! a SQLite URI, so parameters without a leading `_` (`cache`, `vfs`,
//! `immutable`, ...) reach SQLite; the `_pragma` values are applied on the
//! new connection in [`ParsedDsn`] order and `_txlock` selects the `BEGIN`
//! mode. Errors from SQLite carry the extended result code's name and
//! `sqlite3_errmsg` (contract 4).

use std::collections::BTreeSet;
use std::path::Path;
use std::sync::OnceLock;

use peng_core::{Category, Error, Fields, TxLock};
use rusqlite::{Connection, OpenFlags};

pub(crate) use crate::ffi::ExecFailure;
use crate::{CancelToken, InterruptGuard, Migrator, ffi};

/// An open connection, registered with the operation's cancel token.
#[derive(Debug)]
pub(crate) struct Conn {
    // `db` is declared first so it is dropped (closed) before `busy`,
    // the busy handler's context.
    pub(crate) db: Connection,
    txlock: TxLock,
    interrupt: Option<InterruptGuard>,
    cancel: Option<CancelToken>,
    busy: Option<Box<ffi::BusyWait>>,
}

impl Conn {
    /// Whether the operation was cancelled.
    pub(crate) fn cancelled(&self) -> bool {
        self.cancel.as_ref().is_some_and(CancelToken::is_cancelled)
    }

    /// Stops interrupting this connection on cancel: the foreign-key
    /// restore runs on a path cancellation cannot reach.
    pub(crate) fn detach_cancel(&mut self) {
        self.interrupt = None;
    }

    /// Interrupts this connection on cancel again, after
    /// [`Conn::detach_cancel`].
    pub(crate) fn attach_cancel(&mut self) {
        if self.interrupt.is_none()
            && let Some(c) = &self.cancel
        {
            self.interrupt = Some(c.register(self.db.get_interrupt_handle()));
        }
    }

    /// `BEGIN` in the DSN's `_txlock` mode (a write transaction).
    pub(crate) fn begin(&self) -> Result<(), rusqlite::Error> {
        self.db.execute_batch(match self.txlock {
            TxLock::Deferred => "BEGIN DEFERRED",
            TxLock::Immediate => "BEGIN IMMEDIATE",
            TxLock::Exclusive => "BEGIN EXCLUSIVE",
        })
    }

    /// `COMMIT`; when it fails and the transaction is still open, it is
    /// rolled back (as modernc's `Tx.Commit` does).
    pub(crate) fn commit(&self) -> Result<(), rusqlite::Error> {
        let r = self.db.execute_batch("COMMIT");
        if r.is_err() {
            self.rollback();
        }
        r
    }

    /// Runs `f` in a write transaction and commits it; on any error the
    /// transaction is rolled back (Go `inTx`). `begin tx: …` and
    /// `commit: …` are category `sql` (contract 5.5). A cancel that fired
    /// before `COMMIT` rolls back instead, as Go's `Tx.Commit` does with a
    /// done context.
    pub(crate) fn in_tx(&self, f: impl FnOnce(&Conn) -> Result<(), Error>) -> Result<(), Error> {
        self.begin()
            .map_err(|e| sqlite_error(Category::Sql, "begin tx", &e))?;
        if let Err(e) = f(self) {
            self.rollback();
            return Err(e);
        }
        if self.cancelled() {
            self.rollback();
            return Err(Error::new(Category::Cancelled, "commit: context canceled"));
        }
        self.commit()
            .map_err(|e| sqlite_error(Category::Sql, "commit", &e))
    }

    /// Rolls back an open transaction; a no-op otherwise.
    pub(crate) fn rollback(&self) {
        if !self.db.is_autocommit() {
            // The rollback's own error is not reported: the error that
            // caused it is.
            let _ = self.db.execute_batch("ROLLBACK");
        }
    }
}

/// Opens the migrator's database read-write, as Go's `Open` does. With
/// `create` the directory (0755) and the file are created (`mode=rwc`);
/// without, the file must exist (`mode=rw`, no `SQLITE_OPEN_CREATE`) and
/// `Ok(None)` means it does not, with nothing created. Status and Drift
/// open this way and never write themselves: the DSN's pragmas run as they
/// do in Go, so a busy database or a pragma that writes (`journal_mode`)
/// behaves the same in both engines.
pub(crate) fn open(m: &Migrator, create: bool) -> Result<Option<Conn>, Error> {
    check_sqlite_build()?;
    let path = &m.db.path;
    let mut flags = OpenFlags::SQLITE_OPEN_URI | OpenFlags::SQLITE_OPEN_NO_MUTEX;
    if create {
        if let Some(dir) = path.parent() {
            create_dir(dir).map_err(|e| {
                Error::new(
                    Category::Bookkeeping,
                    format!("peng/sqlite: create database directory: {e}"),
                )
            })?;
        }
        flags |= OpenFlags::SQLITE_OPEN_READ_WRITE | OpenFlags::SQLITE_OPEN_CREATE;
    } else {
        if let Err(e) = std::fs::metadata(path)
            && e.kind() == std::io::ErrorKind::NotFound
        {
            return Ok(None);
        }
        flags |= OpenFlags::SQLITE_OPEN_READ_WRITE;
    }
    let open_err = |e: &rusqlite::Error| {
        sqlite_error(
            Category::Bookkeeping,
            &format!("peng/sqlite: open {}", peng_core::go_path_string(path)),
            e,
        )
    };
    // The URI keeps the path's bytes (contract 5.9): on Unix a name that is
    // not UTF-8 opens the file Go opens, not a lossily renamed one.
    let uri = sqlite_uri(&m.normalized_bytes);
    let db = Connection::open_with_flags(peng_core::path_from_go_bytes(&uri), flags)
        .map_err(|e| open_err(&without_uri_suffix(e, &String::from_utf8_lossy(&uri))))?;
    let cancel = m.options.cancel.clone();
    let interrupt = cancel
        .as_ref()
        .map(|c| c.register(db.get_interrupt_handle()));
    let mut conn = Conn {
        db,
        txlock: m.db.txlock,
        interrupt,
        cancel,
        busy: None,
    };
    // Contract 5.9: each `_pragma` value runs as `pragma <value>`, in the
    // order `ParsedDsn` gives (modernc's).
    for (_, value) in &m.db.pragmas {
        let mut sql = Vec::with_capacity(7 + value.len());
        sql.extend_from_slice(b"pragma ");
        sql.extend_from_slice(value.as_bytes());
        exec_script(&conn, &sql).map_err(|f| {
            exec_error(
                Category::Bookkeeping,
                &format!("peng/sqlite: open {}", peng_core::go_path_string(path)),
                f,
            )
        })?;
    }
    // The DSN's busy timeout, waited out by a handler a cancel ends early.
    if let Some(cancel) = conn.cancel.clone() {
        let timeout: i64 = conn
            .db
            .query_row("PRAGMA busy_timeout", [], |r| r.get(0))
            .map_err(|e| {
                sqlite_error(
                    Category::Bookkeeping,
                    &format!("peng/sqlite: open {}", peng_core::go_path_string(path)),
                    &e,
                )
            })?;
        if timeout > 0 {
            conn.busy = Some(ffi::install_busy_handler(&conn.db, timeout, cancel));
        }
    }
    // Go's `Open` verifies the connection with a ping, which modernc runs as
    // `select 1`: preparing it reads the schema, so a database another
    // connection holds exclusively fails here, at open, as in Go.
    exec_script(&conn, b"select 1").map_err(|f| {
        exec_error(
            Category::Bookkeeping,
            &format!("peng/sqlite: open {}", peng_core::go_path_string(path)),
            f,
        )
    })?;
    Ok(Some(conn))
}

/// `PRAGMA compile_options` of the SQLite peng requires: the Go engine's
/// (modernc.org/sqlite), which the bundled SQLite matches when it is built
/// with `LIBSQLITE3_FLAGS` from `rs/.cargo/config.toml` (D-R2), without
/// the entries in [`IGNORED_COMPILE_OPTIONS`].
pub(crate) const REQUIRED_COMPILE_OPTIONS: &[&str] = &[
    "DEFAULT_AUTOVACUUM",
    "DEFAULT_CACHE_SIZE=-2000",
    "DEFAULT_FILE_FORMAT=4",
    "DEFAULT_JOURNAL_SIZE_LIMIT=-1",
    "DEFAULT_MEMSTATUS=0",
    "DEFAULT_MMAP_SIZE=0",
    "DEFAULT_PAGE_SIZE=4096",
    "DEFAULT_PCACHE_INITSZ=20",
    "DEFAULT_RECURSIVE_TRIGGERS",
    "DEFAULT_SECTOR_SIZE=4096",
    "DEFAULT_SYNCHRONOUS=2",
    "DEFAULT_WAL_AUTOCHECKPOINT=1000",
    "DEFAULT_WAL_SYNCHRONOUS=2",
    "DEFAULT_WORKER_THREADS=0",
    "DIRECT_OVERFLOW_READ",
    "ENABLE_COLUMN_METADATA",
    "ENABLE_DBPAGE_VTAB",
    "ENABLE_DBSTAT_VTAB",
    "ENABLE_FTS5",
    "ENABLE_GEOPOLY",
    "ENABLE_MATH_FUNCTIONS",
    "ENABLE_MEMORY_MANAGEMENT",
    "ENABLE_OFFSET_SQL_FUNC",
    "ENABLE_PREUPDATE_HOOK",
    "ENABLE_RBU",
    "ENABLE_RTREE",
    "ENABLE_SESSION",
    "ENABLE_SNAPSHOT",
    "ENABLE_STAT4",
    "ENABLE_UNLOCK_NOTIFY",
    "LIKE_DOESNT_MATCH_BLOBS",
    "MALLOC_SOFT_LIMIT=1024",
    "MAX_ATTACHED=10",
    "MAX_COLUMN=2000",
    "MAX_COMPOUND_SELECT=500",
    "MAX_DEFAULT_PAGE_SIZE=8192",
    "MAX_EXPR_DEPTH=1000",
    "MAX_FUNCTION_ARG=1000",
    "MAX_LENGTH=1000000000",
    "MAX_LIKE_PATTERN_LENGTH=50000",
    "MAX_MMAP_SIZE=0x7fff0000",
    "MAX_PAGE_COUNT=0xfffffffe",
    "MAX_PAGE_SIZE=65536",
    "MAX_SCHEMA=10000000",
    "MAX_SQL_LENGTH=1000000000",
    "MAX_TRIGGER_DEPTH=1000",
    "MAX_VARIABLE_NUMBER=32766",
    "MAX_VDBE_OP=250000000",
    "MAX_WORKER_THREADS=8",
    "SOUNDEX",
    "SYSTEM_MALLOC",
    "TEMP_STORE=1",
    "THREADSAFE=1",
];

/// The option names `rs/sqlite-options.allow` ignores (`ignore NAME`):
/// build artefacts with no SQL-visible effect. An option is compared
/// without them by its name, the text before any `=`.
pub(crate) const IGNORED_COMPILE_OPTIONS: &[&str] = &[
    "COMPILER",
    "DISABLE_INTRINSIC",
    "MUTEX_NOOP",
    "MUTEX_PTHREADS",
    "MUTEX_W32",
    "HAVE_ISNAN",
    "ATOMIC_INTRINSICS",
    "OMIT_LOAD_EXTENSION",
];

/// The error for a SQLite whose `compile_options` are not the required
/// set; `None` when they are. A crate built outside `rs/` gets
/// libsqlite3-sys's default flags unless it sets `LIBSQLITE3_FLAGS`, and
/// then SQL that works in the Go engine (`sqrt()`, ...) fails.
pub(crate) fn compile_options_mismatch(actual: &[String]) -> Option<String> {
    let name = |o: &str| o.split('=').next().unwrap_or_default().to_owned();
    let have: BTreeSet<&str> = actual
        .iter()
        .map(String::as_str)
        .filter(|o| !IGNORED_COMPILE_OPTIONS.contains(&name(o).as_str()))
        .collect();
    let want: BTreeSet<&str> = REQUIRED_COMPILE_OPTIONS.iter().copied().collect();
    let missing: Vec<&str> = want.difference(&have).copied().collect();
    let unexpected: Vec<&str> = have.difference(&want).copied().collect();
    let mut parts = Vec::new();
    if !missing.is_empty() {
        parts.push(format!("missing {}", missing.join(" ")));
    }
    if !unexpected.is_empty() {
        parts.push(format!("unexpected {}", unexpected.join(" ")));
    }
    if parts.is_empty() {
        return None;
    }
    Some(format!(
        "peng/sqlite: SQLite was built with different compile options than peng requires ({}); set LIBSQLITE3_FLAGS as described in docs/rust-engine.md",
        parts.join(", ")
    ))
}

/// Fails (category `bookkeeping`) unless the linked SQLite was built with
/// the required compile options. They are fixed for the process, so the
/// answer is computed once.
pub(crate) fn check_sqlite_build() -> Result<(), Error> {
    static MISMATCH: OnceLock<Option<String>> = OnceLock::new();
    let mismatch = match MISMATCH.get() {
        Some(m) => m,
        None => {
            let options = linked_compile_options().map_err(|e| {
                sqlite_error(Category::Bookkeeping, "peng/sqlite: check SQLite build", &e)
            })?;
            MISMATCH.get_or_init(|| compile_options_mismatch(&options))
        }
    };
    match mismatch {
        None => Ok(()),
        Some(m) => Err(Error::new(Category::Bookkeeping, m.clone())),
    }
}

/// `PRAGMA compile_options` of the linked SQLite.
pub(crate) fn linked_compile_options() -> Result<Vec<String>, rusqlite::Error> {
    let c = Connection::open_in_memory()?;
    let mut st = c.prepare("PRAGMA compile_options")?;
    let rows = st.query_map([], |r| r.get::<_, String>(0))?;
    rows.collect()
}

#[cfg(unix)]
fn create_dir(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::DirBuilderExt;
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o755)
        .create(dir)
}

#[cfg(not(unix))]
fn create_dir(dir: &Path) -> std::io::Result<()> {
    std::fs::create_dir_all(dir)
}

/// The normalized DSN as the URI SQLite opens: the `_` parameters, which
/// are peng's own (D-R8), are removed; the rest reach SQLite.
/// rusqlite appends `: <uri>` to an `SQLITE_CANTOPEN` message; Go's
/// message is SQLite's alone (the path is already in the prefix).
fn without_uri_suffix(e: rusqlite::Error, uri: &str) -> rusqlite::Error {
    match e {
        rusqlite::Error::SqliteFailure(f, Some(msg)) => {
            let msg = match msg.strip_suffix(uri).and_then(|m| m.strip_suffix(": ")) {
                Some(m) => m.to_owned(),
                None => msg,
            };
            rusqlite::Error::SqliteFailure(f, Some(msg))
        }
        other => other,
    }
}

pub(crate) fn sqlite_uri(normalized: &[u8]) -> Vec<u8> {
    let Some(q) = normalized.iter().position(|&c| c == b'?') else {
        return normalized.to_vec();
    };
    let (path, query) = (&normalized[..q], &normalized[q + 1..]);
    let mut out = Vec::with_capacity(normalized.len());
    out.extend_from_slice(path);
    let mut sep = b'?';
    for param in query.split(|&c| c == b'&') {
        if param.is_empty() || param.starts_with(b"_") {
            continue;
        }
        out.push(sep);
        out.extend_from_slice(param);
        sep = b'&';
    }
    out
}

/// Executes a body (or any SQL text) as bytes, like the Go driver
/// (contract 5.5): see [`ffi::exec_bytes`].
pub(crate) fn exec_script(conn: &Conn, sql: &[u8]) -> Result<(), ExecFailure> {
    ffi::exec_bytes(&conn.db, sql, &|| conn.cancelled())
}

/// A failed script as an engine error: `<prefix>: <message>` with the
/// SQLite fields when SQLite reported it.
pub(crate) fn exec_error(category: Category, prefix: &str, f: ExecFailure) -> Error {
    match f {
        ExecFailure::Sqlite { code, message } => {
            let name = result_code_name(code);
            Error::new(category, prefixed(prefix, &message))
                .with(|fl| sqlite_fields(category, fl, name, message))
        }
        ExecFailure::Driver(msg) => Error::new(category, prefixed(prefix, &msg)),
    }
}

/// The SQLite fields a category carries (contract 4): `sqlite_code` for
/// `sql` and `bookkeeping`, `sqlite_message` for `sql` only.
fn sqlite_fields(category: Category, fl: &mut Fields, code: String, message: String) {
    if matches!(category, Category::Sql | Category::Bookkeeping) {
        fl.sqlite_code = Some(code);
    }
    if category == Category::Sql {
        fl.sqlite_message = Some(message);
    }
}

/// `<prefix>: <text>`, or `<text>` alone when `prefix` is empty.
fn prefixed(prefix: &str, text: &str) -> String {
    if prefix.is_empty() {
        text.to_owned()
    } else {
        format!("{prefix}: {text}")
    }
}

/// A SQLite failure as an engine error: `<prefix>: <sqlite3_errmsg>`, with
/// `sqlite_code` (the extended result code's name) and `sqlite_message`
/// as [`sqlite_fields`] allows.
/// Other rusqlite errors carry only their text.
pub(crate) fn sqlite_error(category: Category, prefix: &str, e: &rusqlite::Error) -> Error {
    match e {
        rusqlite::Error::SqliteFailure(f, msg) => {
            let text = match msg {
                Some(m) => m.clone(),
                None => f.to_string(),
            };
            let code = result_code_name(f.extended_code);
            Error::new(category, prefixed(prefix, &text))
                .with(|fl| sqlite_fields(category, fl, code, text))
        }
        other => Error::new(category, prefixed(prefix, &other.to_string())),
    }
}

/// The name of a SQLite (extended) result code, as `sqlite/errors.go`
/// `resultCodeName`: an unknown extended code falls back to its primary
/// code's name followed by `(<code>)`, an unknown code to `SQLITE(<code>)`.
pub(crate) fn result_code_name(code: i32) -> String {
    if let Some(n) = code_name(code) {
        return n.to_owned();
    }
    match code_name(code & 0xff) {
        Some(n) => format!("{n}({code})"),
        None => format!("SQLITE({code})"),
    }
}

/// SQLite 3.54.1's primary and extended result codes
/// (<https://sqlite.org/rescode.html>, `sqlite3.h`).
fn code_name(code: i32) -> Option<&'static str> {
    Some(match code {
        0 => "SQLITE_OK",
        1 => "SQLITE_ERROR",
        2 => "SQLITE_INTERNAL",
        3 => "SQLITE_PERM",
        4 => "SQLITE_ABORT",
        5 => "SQLITE_BUSY",
        6 => "SQLITE_LOCKED",
        7 => "SQLITE_NOMEM",
        8 => "SQLITE_READONLY",
        9 => "SQLITE_INTERRUPT",
        10 => "SQLITE_IOERR",
        11 => "SQLITE_CORRUPT",
        12 => "SQLITE_NOTFOUND",
        13 => "SQLITE_FULL",
        14 => "SQLITE_CANTOPEN",
        15 => "SQLITE_PROTOCOL",
        16 => "SQLITE_EMPTY",
        17 => "SQLITE_SCHEMA",
        18 => "SQLITE_TOOBIG",
        19 => "SQLITE_CONSTRAINT",
        20 => "SQLITE_MISMATCH",
        21 => "SQLITE_MISUSE",
        22 => "SQLITE_NOLFS",
        23 => "SQLITE_AUTH",
        24 => "SQLITE_FORMAT",
        25 => "SQLITE_RANGE",
        26 => "SQLITE_NOTADB",
        27 => "SQLITE_NOTICE",
        28 => "SQLITE_WARNING",
        100 => "SQLITE_ROW",
        101 => "SQLITE_DONE",
        256 => "SQLITE_OK_LOAD_PERMANENTLY",
        257 => "SQLITE_ERROR_MISSING_COLLSEQ",
        261 => "SQLITE_BUSY_RECOVERY",
        262 => "SQLITE_LOCKED_SHAREDCACHE",
        264 => "SQLITE_READONLY_RECOVERY",
        266 => "SQLITE_IOERR_READ",
        267 => "SQLITE_CORRUPT_VTAB",
        270 => "SQLITE_CANTOPEN_NOTEMPDIR",
        275 => "SQLITE_CONSTRAINT_CHECK",
        279 => "SQLITE_AUTH_USER",
        283 => "SQLITE_NOTICE_RECOVER_WAL",
        284 => "SQLITE_WARNING_AUTOINDEX",
        512 => "SQLITE_OK_SYMLINK",
        513 => "SQLITE_ERROR_RETRY",
        516 => "SQLITE_ABORT_ROLLBACK",
        517 => "SQLITE_BUSY_SNAPSHOT",
        518 => "SQLITE_LOCKED_VTAB",
        520 => "SQLITE_READONLY_CANTLOCK",
        522 => "SQLITE_IOERR_SHORT_READ",
        523 => "SQLITE_CORRUPT_SEQUENCE",
        526 => "SQLITE_CANTOPEN_ISDIR",
        531 => "SQLITE_CONSTRAINT_COMMITHOOK",
        539 => "SQLITE_NOTICE_RECOVER_ROLLBACK",
        769 => "SQLITE_ERROR_SNAPSHOT",
        773 => "SQLITE_BUSY_TIMEOUT",
        776 => "SQLITE_READONLY_ROLLBACK",
        778 => "SQLITE_IOERR_WRITE",
        779 => "SQLITE_CORRUPT_INDEX",
        782 => "SQLITE_CANTOPEN_FULLPATH",
        787 => "SQLITE_CONSTRAINT_FOREIGNKEY",
        795 => "SQLITE_NOTICE_RBU",
        1025 => "SQLITE_ERROR_RESERVESIZE",
        1032 => "SQLITE_READONLY_DBMOVED",
        1034 => "SQLITE_IOERR_FSYNC",
        1038 => "SQLITE_CANTOPEN_CONVPATH",
        1043 => "SQLITE_CONSTRAINT_FUNCTION",
        1281 => "SQLITE_ERROR_KEY",
        1288 => "SQLITE_READONLY_CANTINIT",
        1290 => "SQLITE_IOERR_DIR_FSYNC",
        1294 => "SQLITE_CANTOPEN_DIRTYWAL",
        1299 => "SQLITE_CONSTRAINT_NOTNULL",
        1537 => "SQLITE_ERROR_UNABLE",
        1544 => "SQLITE_READONLY_DIRECTORY",
        1546 => "SQLITE_IOERR_TRUNCATE",
        1550 => "SQLITE_CANTOPEN_SYMLINK",
        1555 => "SQLITE_CONSTRAINT_PRIMARYKEY",
        1802 => "SQLITE_IOERR_FSTAT",
        1811 => "SQLITE_CONSTRAINT_TRIGGER",
        2058 => "SQLITE_IOERR_UNLOCK",
        2067 => "SQLITE_CONSTRAINT_UNIQUE",
        2314 => "SQLITE_IOERR_RDLOCK",
        2323 => "SQLITE_CONSTRAINT_VTAB",
        2570 => "SQLITE_IOERR_DELETE",
        2579 => "SQLITE_CONSTRAINT_ROWID",
        2826 => "SQLITE_IOERR_BLOCKED",
        2835 => "SQLITE_CONSTRAINT_PINNED",
        3082 => "SQLITE_IOERR_NOMEM",
        3091 => "SQLITE_CONSTRAINT_DATATYPE",
        3338 => "SQLITE_IOERR_ACCESS",
        3594 => "SQLITE_IOERR_CHECKRESERVEDLOCK",
        3850 => "SQLITE_IOERR_LOCK",
        4106 => "SQLITE_IOERR_CLOSE",
        4362 => "SQLITE_IOERR_DIR_CLOSE",
        4618 => "SQLITE_IOERR_SHMOPEN",
        4874 => "SQLITE_IOERR_SHMSIZE",
        5130 => "SQLITE_IOERR_SHMLOCK",
        5386 => "SQLITE_IOERR_SHMMAP",
        5642 => "SQLITE_IOERR_SEEK",
        5898 => "SQLITE_IOERR_DELETE_NOENT",
        6154 => "SQLITE_IOERR_MMAP",
        6410 => "SQLITE_IOERR_GETTEMPPATH",
        6666 => "SQLITE_IOERR_CONVPATH",
        6922 => "SQLITE_IOERR_VNODE",
        7178 => "SQLITE_IOERR_AUTH",
        7434 => "SQLITE_IOERR_BEGIN_ATOMIC",
        7690 => "SQLITE_IOERR_COMMIT_ATOMIC",
        7946 => "SQLITE_IOERR_ROLLBACK_ATOMIC",
        8202 => "SQLITE_IOERR_DATA",
        8458 => "SQLITE_IOERR_CORRUPTFS",
        8714 => "SQLITE_IOERR_IN_PAGE",
        8970 => "SQLITE_IOERR_BADKEY",
        9226 => "SQLITE_IOERR_CODEC",
        _ => return None,
    })
}
