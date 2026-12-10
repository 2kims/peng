//! The one place in the engine where unsafe code is allowed (owned by R-b,
//! reviewed by Codex): executing migration bodies as raw bytes through
//! `libsqlite3-sys`, because rusqlite only prepares `&str` and the Go
//! driver passes bodies to SQLite unchanged (contract 5.5). Keep it small:
//! safe wrappers out, every `unsafe` block with a `// SAFETY:` comment.
#![allow(unsafe_code)]

use std::ffi::{CStr, c_char};
use std::ptr;

use libsqlite3_sys as sys;
use rusqlite::Connection;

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
