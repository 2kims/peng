//! The one place in the engine where unsafe code is allowed (owned by R-b,
//! reviewed by Codex): executing migration bodies as raw bytes through
//! `libsqlite3-sys`, because rusqlite only prepares `&str` and the Go
//! driver passes bodies to SQLite unchanged (contract 5.5); and a busy
//! handler that a cancel ends early, because rusqlite's takes no context
//! and SQLite's own ignores `sqlite3_interrupt`. Keep it small:
//! safe wrappers out, every `unsafe` block with a `// SAFETY:` comment.
#![allow(unsafe_code)]

use std::ffi::{CStr, c_char, c_int, c_void};
use std::ptr;
use std::time::Duration;

use libsqlite3_sys as sys;
use rusqlite::Connection;

use crate::CancelToken;

/// Why a body failed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum ExecFailure {
    /// SQLite failed: the extended result code and `sqlite3_errmsg`.
    Sqlite { code: i32, message: String },
    /// The driver refused before SQLite ran the statement (an unbound
    /// parameter), with modernc's text.
    Driver(String),
}

/// Executes `body` on `db` as modernc.org/sqlite's `conn.exec` does
/// (`stmt.go`, the multi-statement path): the bytes up to the first NUL
/// (the Go driver passes a C string) are prepared one statement at a time
/// with `sqlite3_prepare_v2`; an empty statement (whitespace, comments, a
/// lone `;`) is skipped; a statement with a parameter fails with the
/// driver's "missing argument" text, since no arguments are bound; every
/// other statement is stepped until `SQLITE_DONE` (rows are drained) and
/// finalized. The first error stops the body.
///
/// `stop` is checked before each statement runs: an interrupt that
/// arrives while no statement is active would be cleared by the next one
/// starting, so a cancellation between statements is caught here and
/// reported as `SQLITE_INTERRUPT`.
pub(crate) fn exec_bytes(
    db: &Connection,
    body: &[u8],
    stop: &dyn Fn() -> bool,
) -> Result<(), ExecFailure> {
    let end = body.iter().position(|&b| b == 0).unwrap_or(body.len());
    let mut sql = Vec::with_capacity(end + 1);
    sql.extend_from_slice(&body[..end]);
    sql.push(0);

    // SAFETY: the handle is the open connection `db` owns; it stays valid
    // for this call because `db` is borrowed for its whole duration, and
    // it is used only on this thread (rusqlite's `Connection` is not
    // `Sync`), with no rusqlite statement active on it in between.
    let h = unsafe { db.handle() };
    let base = sql.as_ptr().cast::<c_char>();
    let mut off = 0usize;
    // `off` always indexes into `sql`, whose last byte is the NUL.
    while sql[off] != 0 {
        let mut stmt: *mut sys::sqlite3_stmt = ptr::null_mut();
        let mut tail: *const c_char = ptr::null();
        // SAFETY: `base.add(off)` points into `sql`, a NUL-terminated
        // buffer that outlives the call; nByte -1 makes SQLite read up to
        // that NUL. `stmt` and `tail` are valid out-pointers.
        let rc = unsafe { sys::sqlite3_prepare_v2(h, base.add(off), -1, &mut stmt, &mut tail) };
        if rc != sys::SQLITE_OK {
            let err = last_error(h, rc);
            // On failure SQLite sets *ppStmt to NULL; the guard finalizes
            // it anyway in case it did not (finalizing NULL is a no-op).
            drop(Stmt(stmt));
            return Err(err);
        }
        let next = if tail.is_null() {
            sql.len() - 1
        } else {
            // SAFETY: SQLite sets the tail to a position inside the input
            // buffer `sql`, at or after `base.add(off)`.
            let d = unsafe { tail.offset_from(base) };
            usize::try_from(d)
                .unwrap_or(sql.len() - 1)
                .min(sql.len() - 1)
        };
        let stmt = Stmt(stmt);
        if stmt.0.is_null() {
            if next <= off {
                break;
            }
            off = next;
            continue;
        }
        if stop() {
            return Err(ExecFailure::Sqlite {
                code: sys::SQLITE_INTERRUPT,
                message: "interrupted".to_owned(),
            });
        }
        stmt.run(h)?;
        drop(stmt);
        if next <= off {
            break;
        }
        off = next;
    }
    Ok(())
}

/// A prepared statement, finalized on drop.
struct Stmt(*mut sys::sqlite3_stmt);

impl Stmt {
    /// Fails on a parameter (modernc binds none), else steps to DONE.
    fn run(&self, h: *mut sys::sqlite3) -> Result<(), ExecFailure> {
        // SAFETY: `self.0` is a live statement prepared on `h`.
        let n = unsafe { sys::sqlite3_bind_parameter_count(self.0) };
        if n > 0 {
            // SAFETY: index 1 is in range; the returned name (or NULL) is
            // owned by the statement and copied before it is finalized.
            let name = unsafe { opt_str(sys::sqlite3_bind_parameter_name(self.0, 1)) };
            return Err(ExecFailure::Driver(missing_argument(name.as_deref())));
        }
        loop {
            // SAFETY: `self.0` is a live statement prepared on `h`.
            let rc = unsafe { sys::sqlite3_step(self.0) };
            match rc & 0xff {
                sys::SQLITE_ROW => {}
                sys::SQLITE_DONE => return Ok(()),
                _ => return Err(last_error(h, rc)),
            }
        }
    }
}

impl Drop for Stmt {
    fn drop(&mut self) {
        // SAFETY: `self.0` is NULL or a statement prepared on a connection
        // that is still open (the borrow of `db` in `exec_bytes` outlives
        // every `Stmt`); it is finalized exactly once, here.
        unsafe { sys::sqlite3_finalize(self.0) };
    }
}

/// A parameter of [`query_bytes`].
#[derive(Debug, Clone, Copy)]
pub(crate) enum Param<'a> {
    /// Bound as TEXT, bytes as they are (not necessarily UTF-8).
    Text(&'a [u8]),
    Integer(i64),
}

/// A column value [`query_bytes`] returns, with TEXT kept as bytes.
#[derive(Debug, Clone, PartialEq)]
pub(crate) enum Column {
    Null,
    Integer(i64),
    Real(f64),
    Text(Vec<u8>),
    Blob(Vec<u8>),
}

/// Runs one statement given as bytes (rusqlite only prepares `&str`, and
/// identifiers SQLite returns need not be UTF-8, contract 5.7), with
/// `params` bound in order, and returns every row. Text after the first
/// statement is ignored. Errors are SQLite's code and message.
pub(crate) fn query_bytes(
    db: &Connection,
    sql: &[u8],
    params: &[Param<'_>],
) -> Result<Vec<Vec<Column>>, ExecFailure> {
    let len = c_int::try_from(sql.len()).map_err(|_| ExecFailure::Sqlite {
        code: sys::SQLITE_TOOBIG,
        message: "string or blob too big".to_owned(),
    })?;
    // SAFETY: as in `exec_bytes`: the handle of the open connection `db`,
    // borrowed for the whole call and used on this thread only.
    let h = unsafe { db.handle() };
    let mut raw: *mut sys::sqlite3_stmt = ptr::null_mut();
    // SAFETY: `sql` is valid for `len` bytes for the whole call (SQLite
    // reads no further, so no NUL is needed); `raw` is a valid out-pointer
    // and the tail is not wanted.
    let rc = unsafe {
        sys::sqlite3_prepare_v2(
            h,
            sql.as_ptr().cast::<c_char>(),
            len,
            &mut raw,
            ptr::null_mut(),
        )
    };
    // The guard finalizes the statement on every path (NULL is a no-op).
    let stmt = Stmt(raw);
    if rc != sys::SQLITE_OK {
        return Err(last_error(h, rc));
    }
    if stmt.0.is_null() {
        return Ok(Vec::new());
    }
    for (i, p) in params.iter().enumerate() {
        let idx = c_int::try_from(i + 1).unwrap_or(c_int::MAX);
        let rc = match *p {
            Param::Text(b) => {
                let n = c_int::try_from(b.len()).unwrap_or(c_int::MAX);
                // SAFETY: `stmt.0` is a live statement; `b` is valid for
                // `n` bytes (`n` is its length, which fits) and
                // SQLITE_TRANSIENT makes SQLite copy it before returning.
                unsafe {
                    sys::sqlite3_bind_text(
                        stmt.0,
                        idx,
                        b.as_ptr().cast::<c_char>(),
                        n,
                        sys::SQLITE_TRANSIENT(),
                    )
                }
            }
            // SAFETY: `stmt.0` is a live statement.
            Param::Integer(v) => unsafe { sys::sqlite3_bind_int64(stmt.0, idx, v) },
        };
        if rc != sys::SQLITE_OK {
            return Err(last_error(h, rc));
        }
    }
    // SAFETY: `stmt.0` is a live statement.
    let ncols = unsafe { sys::sqlite3_column_count(stmt.0) };
    let mut rows = Vec::new();
    loop {
        // SAFETY: `stmt.0` is a live statement prepared on `h`.
        let rc = unsafe { sys::sqlite3_step(stmt.0) };
        match rc & 0xff {
            sys::SQLITE_ROW => rows.push((0..ncols).map(|i| column(&stmt, i)).collect()),
            sys::SQLITE_DONE => return Ok(rows),
            _ => return Err(last_error(h, rc)),
        }
    }
}

/// Column `i` of the current row of `stmt`, copied.
fn column(stmt: &Stmt, i: c_int) -> Column {
    // SAFETY: `stmt.0` is a live statement positioned on a row (the last
    // step returned SQLITE_ROW) and `i` is below its column count. The
    // pointer `sqlite3_column_text`/`_blob` returns stays valid until the
    // next step or finalize, and is read for `sqlite3_column_bytes` bytes
    // (called after it, as SQLite requires) and copied at once; it may be
    // NULL only when that length is 0.
    unsafe {
        match sys::sqlite3_column_type(stmt.0, i) {
            sys::SQLITE_INTEGER => Column::Integer(sys::sqlite3_column_int64(stmt.0, i)),
            sys::SQLITE_FLOAT => Column::Real(sys::sqlite3_column_double(stmt.0, i)),
            sys::SQLITE_TEXT => {
                let p = sys::sqlite3_column_text(stmt.0, i);
                Column::Text(copy_bytes(
                    p.cast::<u8>(),
                    sys::sqlite3_column_bytes(stmt.0, i),
                ))
            }
            sys::SQLITE_BLOB => {
                let p = sys::sqlite3_column_blob(stmt.0, i);
                Column::Blob(copy_bytes(
                    p.cast::<u8>(),
                    sys::sqlite3_column_bytes(stmt.0, i),
                ))
            }
            _ => Column::Null,
        }
    }
}

/// Copies `n` bytes at `p`; empty when `p` is NULL or `n` is not positive.
///
/// # Safety
///
/// `p` is NULL or valid for reads of `n` bytes.
unsafe fn copy_bytes(p: *const u8, n: c_int) -> Vec<u8> {
    match usize::try_from(n) {
        Ok(n) if n > 0 && !p.is_null() => {
            // SAFETY: the caller guarantees `p` is valid for `n` bytes.
            unsafe { std::slice::from_raw_parts(p, n) }.to_vec()
        }
        _ => Vec::new(),
    }
}

/// modernc's error for an unbound parameter (`conn.go`, `bind`).
fn missing_argument(name: Option<&str>) -> String {
    match name {
        Some(n) if !n.is_empty() => {
            let bare = n.get(1..).unwrap_or("");
            format!(
                "missing named argument {}",
                peng_core::go_quote(bare.as_bytes())
            )
        }
        _ => "missing argument with index 1".to_owned(),
    }
}

/// The failure `rc` with the connection's current error message.
fn last_error(h: *mut sys::sqlite3, rc: i32) -> ExecFailure {
    // SAFETY: `h` is an open connection; `sqlite3_errmsg` returns a
    // NUL-terminated string owned by SQLite, copied before any further call
    // on `h`.
    let message = unsafe { opt_str(sys::sqlite3_errmsg(h)) }.unwrap_or_default();
    ExecFailure::Sqlite { code: rc, message }
}

/// Copies a C string (invalid UTF-8 as Go writes it, contract 2); `None`
/// for NULL.
///
/// # Safety
///
/// `p` is NULL or a valid NUL-terminated string.
unsafe fn opt_str(p: *const c_char) -> Option<String> {
    if p.is_null() {
        return None;
    }
    // SAFETY: the caller guarantees `p` is a valid NUL-terminated string.
    Some(peng_core::go_lossy_utf8(
        unsafe { CStr::from_ptr(p) }.to_bytes(),
    ))
}

/// The context of [`busy_handler`]: the connection's busy timeout (from
/// the DSN's `busy_timeout` pragma) and the token that ends a wait early.
/// It must stay at one address, and alive, for as long as the connection
/// may call the handler: [`install_busy_handler`] boxes it and the caller
/// keeps the box until the connection is closed.
#[derive(Debug)]
pub(crate) struct BusyWait {
    timeout_ms: i64,
    cancel: CancelToken,
}

/// Replaces SQLite's busy-timeout handler on `db` with one that waits the
/// same way (SQLite's `sqliteDefaultBusyCallback` schedule, up to
/// `timeout_ms`) but sleeps in short steps and gives up as soon as
/// `cancel` fires, so a cancel is not held up by a lock wait (`BEGIN
/// IMMEDIATE` or `COMMIT` behind another connection). The returned box is
/// the handler's context: keep it until `db` is closed.
pub(crate) fn install_busy_handler(
    db: &Connection,
    timeout_ms: i64,
    cancel: CancelToken,
) -> Box<BusyWait> {
    let wait = Box::new(BusyWait { timeout_ms, cancel });
    let ctx = ptr::from_ref::<BusyWait>(&wait).cast_mut().cast::<c_void>();
    // SAFETY: `db.handle()` is the open connection, used on this thread
    // only. `ctx` points into the box, whose heap address does not change
    // when the box moves; the caller keeps the box alive until the
    // connection is closed, so SQLite never calls `busy_handler` with a
    // dangling `ctx`. `busy_handler` only reads through it.
    unsafe {
        sys::sqlite3_busy_handler(db.handle(), Some(busy_handler), ctx);
    }
    wait
}

/// SQLite's busy callback; `ctx` is the [`BusyWait`] it was installed
/// with. Returns 1 to retry, 0 to give up (`SQLITE_BUSY`).
extern "C" fn busy_handler(ctx: *mut c_void, count: c_int) -> c_int {
    // SAFETY: `install_busy_handler` registered `ctx` as a pointer to a
    // live `BusyWait` that outlives the connection's use of it; it is only
    // read.
    let wait = unsafe { &*ctx.cast_const().cast::<BusyWait>() };
    c_int::from(busy_wait(wait, i64::from(count)))
}

/// One busy-handler step: SQLite's default schedule (sleep 1, 2, 5, 10, 15,
/// 20, 25, 25, 25, 50, 50 then 100 ms, never past `timeout_ms` in total),
/// sleeping at most 5 ms between checks of the token. `true` to retry.
fn busy_wait(wait: &BusyWait, count: i64) -> bool {
    const DELAYS: [i64; 12] = [1, 2, 5, 10, 15, 20, 25, 25, 25, 50, 50, 100];
    const TOTALS: [i64; 12] = [0, 1, 3, 8, 18, 33, 53, 78, 103, 128, 178, 228];
    if wait.cancel.is_cancelled() {
        return false;
    }
    let (mut delay, prior) = match usize::try_from(count) {
        Ok(i) if i < DELAYS.len() => (DELAYS[i], TOTALS[i]),
        _ => (100, TOTALS[11] + 100 * (count - 11)),
    };
    if prior + delay > wait.timeout_ms {
        delay = wait.timeout_ms - prior;
        if delay <= 0 {
            return false;
        }
    }
    while delay > 0 {
        let step = delay.min(5);
        std::thread::sleep(Duration::from_millis(step.unsigned_abs()));
        delay -= step;
        if wait.cancel.is_cancelled() {
            return false;
        }
    }
    true
}

#[cfg(test)]
mod busy_tests {
    use super::*;

    #[test]
    fn busy_wait_follows_sqlites_schedule_and_stops_on_cancel() {
        let wait = BusyWait {
            timeout_ms: 30,
            cancel: CancelToken::new(),
        };
        // 1 + 2 + 5 + 10 = 18 ms, then 12 of the next 15, then nothing.
        assert!(busy_wait(&wait, 0));
        assert!(busy_wait(&wait, 3));
        let t = std::time::Instant::now();
        assert!(busy_wait(&wait, 4));
        assert!(t.elapsed() >= Duration::from_millis(12));
        assert!(!busy_wait(&wait, 5));
        assert!(!busy_wait(&wait, 400));
        let zero = BusyWait {
            timeout_ms: 0,
            cancel: CancelToken::new(),
        };
        assert!(!busy_wait(&zero, 0));
        let long = BusyWait {
            timeout_ms: 10_000_000,
            cancel: CancelToken::new(),
        };
        assert!(busy_wait(&long, 12));
        long.cancel.cancel();
        assert!(!busy_wait(&long, 0));
    }

    // sqliteDefaultBusyCallback past the table: prior is 228 + 100 *
    // (count - 11), and the handler retries only while prior is below the
    // timeout.
    #[test]
    fn busy_wait_past_the_table_follows_sqlite() {
        let wait = |timeout_ms| BusyWait {
            timeout_ms,
            cancel: CancelToken::new(),
        };
        assert!(busy_wait(&wait(329), 12));
        assert!(!busy_wait(&wait(328), 12));
        assert!(busy_wait(&wait(429), 13));
        assert!(!busy_wait(&wait(428), 13));
    }

    // The C callback returns 1 to retry and 0 to give up.
    #[test]
    fn busy_handler_reports_the_decision() {
        let mut retry = BusyWait {
            timeout_ms: 1_000,
            cancel: CancelToken::new(),
        };
        let ctx = ptr::from_mut(&mut retry).cast::<c_void>();
        assert_eq!(busy_handler(ctx, 0), 1);
        retry.cancel.cancel();
        let ctx = ptr::from_mut(&mut retry).cast::<c_void>();
        assert_eq!(busy_handler(ctx, 0), 0);
    }

    // modernc reports an unnamed parameter (an empty name) by index.
    #[test]
    fn missing_argument_matches_modernc() {
        assert_eq!(missing_argument(None), "missing argument with index 1");
        assert_eq!(missing_argument(Some("")), "missing argument with index 1");
        assert_eq!(
            missing_argument(Some(":who")),
            "missing named argument \"who\""
        );
    }
}

#[cfg(test)]
mod query_tests {
    use super::*;

    // A non-UTF-8 identifier in the SQL text, text parameters bound as
    // their bytes, every column type returned as stored.
    #[test]
    fn query_bytes_keeps_bytes() {
        let db = Connection::open_in_memory().unwrap();
        exec_bytes(
            &db,
            b"CREATE TABLE \"t\xff\" (\"c\xfe\" TEXT, n, r, b);\n\
              INSERT INTO \"t\xff\" VALUES (CAST(x'61ff' AS TEXT), 7, 0.5, x'00ff');\n\
              INSERT INTO \"t\xff\" VALUES ('', NULL, NULL, x'');",
            &|| false,
        )
        .unwrap();
        let rows = query_bytes(
            &db,
            b"SELECT \"c\xfe\", n, r, b FROM main.\"t\xff\" WHERE rowid = ?",
            &[Param::Integer(1)],
        )
        .unwrap();
        assert_eq!(
            rows,
            [vec![
                Column::Text(b"a\xff".to_vec()),
                Column::Integer(7),
                Column::Real(0.5),
                Column::Blob(vec![0, 0xff]),
            ]]
        );
        let rows = query_bytes(
            &db,
            b"SELECT \"c\xfe\", n, b FROM main.\"t\xff\" WHERE rowid = 2",
            &[],
        )
        .unwrap();
        assert_eq!(
            rows,
            [vec![
                Column::Text(Vec::new()),
                Column::Null,
                Column::Blob(Vec::new())
            ]]
        );
        let rows = query_bytes(
            &db,
            b"SELECT name, ? FROM pragma_table_info(?)",
            &[Param::Text(b"x\xfd"), Param::Text(b"t\xff")],
        )
        .unwrap();
        assert_eq!(
            rows,
            [
                vec![
                    Column::Text(b"c\xfe".to_vec()),
                    Column::Text(b"x\xfd".to_vec())
                ],
                vec![Column::Text(b"n".to_vec()), Column::Text(b"x\xfd".to_vec())],
                vec![Column::Text(b"r".to_vec()), Column::Text(b"x\xfd".to_vec())],
                vec![Column::Text(b"b".to_vec()), Column::Text(b"x\xfd".to_vec())],
            ]
        );
    }

    // Prepare and step failures report SQLite's code and message; an
    // empty statement returns no rows.
    #[test]
    fn query_bytes_errors_are_sqlites() {
        let db = Connection::open_in_memory().unwrap();
        assert_eq!(
            query_bytes(&db, b"SELECT * FROM \"nope\xff\"", &[]),
            Err(ExecFailure::Sqlite {
                code: sys::SQLITE_ERROR,
                message: "no such table: nope\u{FFFD}".to_owned(),
            })
        );
        assert_eq!(
            query_bytes(&db, b"SELECT abs(-9223372036854775808)", &[]),
            Err(ExecFailure::Sqlite {
                code: sys::SQLITE_ERROR,
                message: "integer overflow".to_owned(),
            })
        );
        assert_eq!(query_bytes(&db, b"  -- nothing", &[]), Ok(Vec::new()));
    }
}
