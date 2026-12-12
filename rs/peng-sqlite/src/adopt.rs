//! Adopt (contract 5.11), as `sqlite/adopt_counter.go` does it: record the
//! migrations a database built by another runner already has, from
//! `PRAGMA user_version` or an explicit version, without running them.
//!
//! Planted fault: `AdoptCrashBeforeCommit` aborts the process after the
//! rows are inserted, before COMMIT.

use std::collections::BTreeMap;

use peng_core::faults::{self, Fault};
use peng_core::{Category, Error, Migration};

use crate::conn::{self, sqlite_error};
use crate::{Adopt, AdoptOutcome, Migrator, engine, lock, store};

pub(crate) fn adopt(m: &Migrator, how: Adopt) -> AdoptOutcome {
    let mut adopted = Vec::new();
    let result = run(m, how, &mut adopted);
    AdoptOutcome {
        adopted,
        error: result.err().map(|e| engine::settle(m, e)),
    }
}

fn usage(msg: String) -> Error {
    Error::new(Category::Usage, format!("peng/sqlite: adopt: {msg}"))
}

/// A file with at least one byte; a path that cannot be examined counts
/// as present, so opening it reports the error.
fn non_empty_file(m: &Migrator) -> bool {
    match std::fs::metadata(&m.db.path) {
        Ok(md) => md.is_dir() || md.len() > 0,
        Err(e) => e.kind() != std::io::ErrorKind::NotFound,
    }
}

fn run(m: &Migrator, how: Adopt, adopted: &mut Vec<peng_core::MigrationId>) -> Result<(), Error> {
    // A missing or empty file: nothing to adopt, and nothing is created.
    if !non_empty_file(m) {
        return Ok(());
    }
    let _lock = lock::acquire(
        &m.db.path,
        m.options.lock_timeout,
        m.options.cancel.as_ref(),
    )
    .map_err(|e| e.wrap("acquire lock"))?;
    if !non_empty_file(m) {
        return Ok(());
    }
    let Some(conn) = conn::open(m, false)? else {
        return Ok(());
    };
    let mut selected = Vec::new();
    let result = conn.in_tx(|c| {
        if store::migrations_table_exists(&c.db).map_err(|e| e.wrap("list applied"))?
            && !store::list(&c.db)
                .map_err(|e| e.wrap("list applied"))?
                .is_empty()
        {
            return Ok(());
        }
        let n = match how {
            Adopt::Through(v) => i64::from(v),
            Adopt::FromUserVersion => {
                let v: i64 = c
                    .db
                    .query_row("PRAGMA main.user_version", [], |r| r.get(0))
                    .map_err(|e| sqlite_error(Category::Bookkeeping, "read user_version", &e))?;
                if v < 0 {
                    return Err(usage(format!(
                        "PRAGMA user_version is {v}; adopt needs a version of 0 or more"
                    )));
                }
                v
            }
        };
        if n == 0 {
            return Ok(());
        }
        let all = m.source.load()?;
        let sel = select(&all, n)?;
        store::ensure_tables(&c.db).map_err(|e| e.wrap("ensure tables"))?;
        for x in &sel {
            store::insert(&c.db, &x.version, &x.name, 0, &x.up_checksum())
                .map_err(|e| e.wrap(format!("record {}_{} as applied", x.version, x.name)))?;
        }
        if faults::active(Fault::AdoptCrashBeforeCommit) {
            std::process::abort();
        }
        selected = sel.iter().map(|x| x.id()).collect();
        Ok(())
    });
    result.map_err(|mut e| {
        // BEGIN and COMMIT of the bookkeeping transaction (Go classifies
        // them outside apply/revert as bookkeeping).
        if e.category == Category::Sql {
            e.category = Category::Bookkeeping;
        }
        e
    })?;
    *adopted = selected;
    Ok(())
}

/// The migrations, in version order, whose counter is at most `n`, after
/// checking that every version is a counter and those up to `n` are
/// exactly 1..n, and that their byte order (the order up applies them in) is
/// their numeric order (Go `adoptSelect`).
fn select(all: &[Migration], n: i64) -> Result<Vec<&Migration>, Error> {
    let mut counters = Vec::with_capacity(all.len());
    let mut highest: Option<usize> = None;
    for (i, x) in all.iter().enumerate() {
        let digits = x.version.trim_start_matches('0');
        let c = if digits.is_empty() {
            0
        } else {
            digits.parse::<i32>().map(i64::from).map_err(|_| {
                usage(format!(
                    "migration {v}_{name} has version {v}, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …",
                    v = x.version,
                    name = x.name
                ))
            })?
        };
        // Up applies migrations in byte order (contract 5.2): it must be
        // the numeric order, or up would run them out of counter order.
        if let Some(&prev) = counters.last()
            && c < prev
        {
            let p = &all[i - 1];
            return Err(usage(format!(
                "migrations {}_{} and {}_{} are out of numeric order: up applies them in byte order ({} sorts before {}), so counter versions must be zero-padded to one width",
                p.version, p.name, x.version, x.name, p.version, x.version
            )));
        }
        counters.push(c);
        if highest.is_none_or(|h| c > counters[h]) {
            highest = Some(i);
        }
    }
    let Some(h) = highest else {
        return Err(usage(format!(
            "version {n} is beyond the highest migration: there are no migrations"
        )));
    };
    if n > counters[h] {
        return Err(usage(format!(
            "version {n} is beyond the highest migration, {}_{}",
            all[h].version, all[h].name
        )));
    }
    let mut seen: BTreeMap<i64, &Migration> = BTreeMap::new();
    let mut sel = Vec::new();
    for (x, &c) in all.iter().zip(&counters) {
        if c > n {
            continue;
        }
        if c == 0 {
            return Err(usage(format!(
                "migration {}_{} has version 0; adopt needs counter versions starting at 1",
                x.version, x.name
            )));
        }
        if let Some(o) = seen.get(&c) {
            return Err(usage(format!(
                "migrations {}_{} and {}_{} are both version {c}; adopt needs one migration per counter value",
                o.version, o.name, x.version, x.name
            )));
        }
        seen.insert(c, x);
        sel.push(x);
    }
    if let Some(k) = (1..=n).find(|k| !seen.contains_key(k)) {
        return Err(usage(format!(
            "no migration has version {k}; adopt needs migrations 1 to {n} without gaps"
        )));
    }
    Ok(sel)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::borrow::Cow;

    fn m(version: &str, name: &str) -> Migration {
        Migration {
            version: version.to_owned(),
            name: name.to_owned(),
            up: Cow::Borrowed(b"SELECT 1;"),
            down: Cow::Borrowed(b"SELECT 1;"),
            up_label: String::new(),
            down_label: String::new(),
        }
    }

    // Two versions with one counter (01, 1): the highest is the first in
    // version order, as Go's adoptSelect (`c > counters[highest]`).
    #[test]
    fn the_highest_of_equal_counters_is_the_first() {
        let all = [m("01", "a"), m("1", "b")];
        let e = select(&all, 5).unwrap_err();
        assert_eq!(e.category, Category::Usage);
        assert!(
            e.message
                .ends_with("version 5 is beyond the highest migration, 01_a"),
            "{}",
            e.message
        );
    }
}
