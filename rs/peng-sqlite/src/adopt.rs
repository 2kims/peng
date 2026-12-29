//! Adopt (contract 5.11), as `sqlite/adopt_counter.go` does it: record the
//! migrations a database built by another runner already has, through an
//! explicit version or the counter in `PRAGMA user_version`, without
//! running them.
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
    if let Adopt::Through(v) = &how
        && !is_version(v)
    {
        return Err(usage(format!(
            "through \"{v}\" is not a migration version (one or more ASCII digits)"
        )));
    }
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
        // N, for the counter shortcut only.
        let n = match &how {
            Adopt::Through(_) => 0,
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
                if v == 0 {
                    return Ok(());
                }
                v
            }
        };
        if crate::order::entries(m)?.is_some() {
            return Err(usage(
                "a migration order file is not supported yet; adopt the database before running `peng order init`"
                    .to_owned(),
            ));
        }
        let all = m.source.load()?;
        let target = match &how {
            Adopt::Through(v) => v.as_str(),
            Adopt::FromUserVersion => counter_version(&all, n)?,
        };
        let sel = through(&all, target)?;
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

/// A migration version: one or more ASCII digits, as in file names
/// (contract 5.2).
fn is_version(v: &str) -> bool {
    !v.is_empty() && v.bytes().all(|b| b.is_ascii_digit())
}

/// The migrations, in version order, whose version sorts at or below `v`
/// in byte order (the order up applies them in); `v` must be the version
/// of one of them (Go `adoptThrough`).
fn through<'a>(all: &'a [Migration], v: &str) -> Result<Vec<&'a Migration>, Error> {
    if !all.iter().any(|x| x.version == v) {
        return Err(usage(format!("no migration has version {v}")));
    }
    Ok(all.iter().filter(|x| x.version.as_str() <= v).collect())
}

/// The version of the migration whose counter is `n`, after checking that
/// the versions are counters, that their byte order (the order up applies
/// them in) is their numeric order, and that those up to `n` are exactly
/// 1..n. Versions after counter `n` that are not 32-bit counters (a
/// project that moved on to timestamps) end the list: they are above `n`
/// and never adopted (Go `counterVersion`).
fn counter_version(all: &[Migration], n: i64) -> Result<&str, Error> {
    let mut counters = Vec::with_capacity(all.len());
    let mut highest: Option<usize> = None;
    for (i, x) in all.iter().enumerate() {
        let digits = x.version.trim_start_matches('0');
        let parsed = if digits.is_empty() {
            Some(0)
        } else {
            digits.parse::<i32>().ok().map(i64::from)
        };
        if parsed.is_none() && highest.is_some_and(|h| counters[h] >= n) {
            break;
        }
        let Some(c) = parsed else {
            return Err(usage(format!(
                "migration {v}_{name} has version {v}, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …",
                v = x.version,
                name = x.name
            )));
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
    }
    if let Some(k) = (1..=n).find(|k| !seen.contains_key(k)) {
        return Err(usage(format!(
            "no migration has version {k}; adopt needs migrations 1 to {n} without gaps"
        )));
    }
    Ok(seen[&n].version.as_str())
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
        let e = counter_version(&all, 5).unwrap_err();
        assert_eq!(e.category, Category::Usage);
        assert!(
            e.message
                .ends_with("version 5 is beyond the highest migration, 01_a"),
            "{}",
            e.message
        );
    }

    // The counter shortcut finds the migration whose counter is N; the
    // selection is then the one through its version.
    #[test]
    fn the_counter_version_is_the_migration_with_counter_n() {
        let all = [m("0001", "a"), m("0002", "b"), m("0003", "c")];
        assert_eq!(counter_version(&all, 2).unwrap(), "0002");
    }

    // A version too large for a counter ends the list once counter N has
    // been read (a counter project that moved on to timestamps); before
    // that it is refused.
    #[test]
    fn a_timestamp_after_counter_n_ends_the_list() {
        let all = [m("0001", "a"), m("0002", "b"), m("20261211120000", "c")];
        assert_eq!(counter_version(&all, 2).unwrap(), "0002");
        assert_eq!(counter_version(&all, 1).unwrap(), "0001");
        let e = counter_version(&all, 3).unwrap_err();
        assert!(
            e.message.contains("20261211120000_c has version 20261211120000, which does not fit in a 32-bit signed integer"),
            "{}",
            e.message
        );
    }

    // Through compares bytes, not integers, and needs an exact version.
    #[test]
    fn through_selects_in_byte_order_and_needs_an_exact_version() {
        let all = [
            m("1", "a"),
            m("10", "j"),
            m("2", "b"),
            m("20260101120000", "t"),
        ];
        let ids = |v: &str| -> Vec<String> {
            through(&all, v)
                .unwrap()
                .iter()
                .map(|x| x.version.clone())
                .collect()
        };
        assert_eq!(ids("2"), ["1", "10", "2"]);
        assert_eq!(ids("1"), ["1"]);
        assert_eq!(ids("20260101120000"), ["1", "10", "2", "20260101120000"]);
        for missing in ["02", "3", "0"] {
            let e = through(&all, missing).unwrap_err();
            assert_eq!(e.category, Category::Usage);
            assert_eq!(
                e.message,
                format!("peng/sqlite: adopt: no migration has version {missing}")
            );
        }
    }

    #[test]
    fn versions_are_ascii_digits() {
        assert!(is_version("0") && is_version("0084") && is_version("20260101120000"));
        for bad in ["", "-1", "+1", "1a", " 1", "١"] {
            assert!(!is_version(bad), "{bad:?}");
        }
    }
}
