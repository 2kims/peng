//! Up, Down, Status and Drift with a migration order file (contract 5.12):
//! the rules of Go's `internal/order.Set`.

use std::collections::{HashMap, HashSet};

use peng_core::{Category, Error, Migration, OrderEntry, OrderFile, OrderMismatch};

use crate::Migrator;
use crate::store::Record;

/// The migrations of a source, with its order file if it has one.
pub(crate) struct Set {
    /// Those with a line in file order, then the others by version;
    /// without an order file, all by version.
    pub(crate) migrations: Vec<Migration>,
    pub(crate) order: Option<Order>,
}

pub(crate) struct Order {
    file: OrderFile,
    entries: Vec<OrderEntry>,
    /// How many of `Set::migrations` have a line (they come first).
    ordered: usize,
}

/// The order file and its lines; `None` without one, which is an error
/// with `require_order`.
pub(crate) fn entries(m: &Migrator) -> Result<Option<(OrderFile, Vec<OrderEntry>)>, Error> {
    let Some(file) = m.source.order()? else {
        if m.options.require_order {
            let what = match m.source.dir() {
                Some(d) => format!(
                    "file {} is missing",
                    peng_core::join_label(d, peng_core::ORDER_FILE_NAME)
                ),
                None => format!("of the {} is missing", m.source.describe()),
            };
            return Err(Error::new(
                Category::MigrationOrder,
                format!(
                    "the migration order {what}, and require_order is set: ship it with the migrations, or run `peng order init` if the project never had one"
                ),
            ));
        }
        return Ok(None);
    };
    let entries = peng_core::parse_order(&file.label, &file.content)?;
    Ok(Some((file, entries)))
}

pub(crate) fn load(m: &Migrator) -> Result<Set, Error> {
    let mut all = m.source.load()?;
    let Some((file, entries)) = entries(m)? else {
        return Ok(Set {
            migrations: all,
            order: None,
        });
    };
    let place: HashMap<(&str, &str), usize> = entries
        .iter()
        .enumerate()
        .map(|(i, e)| ((e.version.as_str(), e.name.as_str()), i))
        .collect();
    let at = |x: &Migration| {
        place
            .get(&(x.version.as_str(), x.name.as_str()))
            .copied()
            .unwrap_or(usize::MAX)
    };
    // Stable: the ones without a line stay in version order.
    all.sort_by_key(at);
    let ordered = all.iter().filter(|x| at(x) != usize::MAX).count();
    Ok(Set {
        migrations: all,
        order: Some(Order {
            file,
            entries,
            ordered,
        }),
    })
}

fn id(x: &Migration) -> String {
    format!("{}_{}", x.version, x.name)
}

fn ids<'a>(xs: impl IntoIterator<Item = &'a Migration>) -> Vec<String> {
    xs.into_iter().map(id).collect()
}

fn versions(rows: &[Record]) -> HashSet<&str> {
    rows.iter().map(|r| r.version.as_str()).collect()
}

/// Whether `a` is before `b`; both as [`peng_core::parse_applied_at`]
/// writes them, where a fraction has no trailing zeros. A zone can move the
/// year to 10000 or -1, so it is compared as a number.
fn before(a: &Record, b: &Record) -> bool {
    fn key(s: &str) -> (i64, &str, &str) {
        let s = s.trim_end_matches('Z');
        let (s, fraction) = s.split_once('.').unwrap_or((s, ""));
        let (year, rest) = s
            .len()
            .checked_sub("-01-02T15:04:05".len())
            .and_then(|i| s.split_at_checked(i))
            .unwrap_or(("", s));
        (year.parse().unwrap_or(0), rest, fraction)
    }
    key(&a.applied_at) < key(&b.applied_at)
}

impl Set {
    /// Whether the migration at `i` has no line.
    pub(crate) fn unordered(&self, i: usize) -> bool {
        self.order.as_ref().is_some_and(|o| i >= o.ordered)
    }

    /// The lines that do not match the migrations.
    pub(crate) fn mismatches(&self) -> Vec<OrderMismatch> {
        self.order.as_ref().map_or_else(Vec::new, |o| {
            peng_core::order_mismatches(&o.entries, &self.migrations)
        })
    }

    /// The versions with a line that are not applied although a migration
    /// after them is.
    pub(crate) fn late(&self, rows: &[Record]) -> HashSet<&str> {
        let applied = versions(rows);
        let mut later_applied = false;
        let mut late = HashSet::new();
        for (i, x) in self.migrations.iter().enumerate().rev() {
            let v = x.version.as_str();
            if applied.contains(v) {
                later_applied = true;
            } else if later_applied && !self.unordered(i) {
                late.insert(v);
            }
        }
        late
    }
}

impl Order {
    /// Fails when Up may not run: a line does not match its files, a
    /// migration has no line (unless `dev`), or the applied migrations are
    /// not the first lines (unless `dev` or `allow_late`).
    pub(crate) fn check_up(
        &self,
        set: &Set,
        rows: &[Record],
        dev: bool,
        allow_late: bool,
    ) -> Result<(), Error> {
        let label = &self.file.label;
        let fail = |message: String, migrations: Vec<String>| {
            Err(Error::new(Category::MigrationOrder, message)
                .with(|f| f.migrations = migrations)
                .wrap("peng/sqlite"))
        };
        if let Some(e) = peng_core::order_mismatch_error(label, &set.mismatches()) {
            return Err(e.wrap("peng/sqlite"));
        }
        if dev {
            return Ok(());
        }
        let unordered = ids(&set.migrations[self.ordered..]);
        if !unordered.is_empty() {
            return fail(
                format!(
                    "migration(s) not in {label} yet: {} — CI adds them when they reach main; on a development database, run `peng up --dev`",
                    unordered.join(", ")
                ),
                unordered,
            );
        }
        let late = set.late(rows);
        let late = ids(set
            .migrations
            .iter()
            .filter(|x| late.contains(x.version.as_str())));
        if !late.is_empty() && !allow_late {
            return fail(
                format!(
                    "this database did not follow {label}: not applied, although later migrations are: {} — bring a shared database back to that order by hand; rebuild a development database, or run `peng up --dev`",
                    late.join(", ")
                ),
                late,
            );
        }
        Ok(())
    }

    /// The migration Down reverts: the one without a line applied last,
    /// else the last applied line. `rows` is not empty.
    pub(crate) fn down_target<'s>(
        &self,
        set: &'s Set,
        rows: &[Record],
    ) -> Result<Option<&'s Migration>, Error> {
        let missing = |shown: String, version: &str, name: &str| {
            Error::new(
                Category::MissingFiles,
                format!(
                    "peng/sqlite: migration {shown} is recorded as applied but its files are missing from {}",
                    self.file.dir
                ),
            )
            .with(|f| {
                f.version = Some(version.to_owned());
                f.name = Some(name.to_owned());
            })
        };
        let records: HashMap<&str, &Record> =
            rows.iter().map(|r| (r.version.as_str(), r)).collect();
        for e in &self.entries {
            let on_disk = |x: &Migration| x.version == e.version && x.name == e.name;
            if records.contains_key(e.version.as_str()) && !set.migrations.iter().any(on_disk) {
                return Err(missing(e.id(), &e.version, &e.name));
            }
        }
        let mut target: Option<(usize, &Record)> = None;
        for (i, x) in set.migrations.iter().enumerate() {
            let Some(&r) = records.get(x.version.as_str()) else {
                continue;
            };
            // Those without a line come last, by version, so on equal
            // times the higher version wins.
            let replaces = target
                .is_none_or(|(t, rec)| !set.unordered(i) || !set.unordered(t) || !before(r, rec));
            if replaces {
                target = Some((i, r));
            }
        }
        let known: HashSet<&str> = set.migrations.iter().map(|x| x.version.as_str()).collect();
        for r in rows {
            if !known.contains(r.version.as_str()) && target.is_none_or(|(_, rec)| !before(r, rec))
            {
                return Err(missing(
                    format!("{} ({})", r.version, r.name),
                    &r.version,
                    &r.name,
                ));
            }
        }
        Ok(target.map(|(i, _)| &set.migrations[i]))
    }

    /// The applied migration that shows a newer build used the database:
    /// the one applied last, when the source does not have it.
    pub(crate) fn newer<'r>(&self, set: &Set, rows: &'r [Record]) -> Option<&'r Record> {
        let on_disk: HashSet<&str> = set.migrations.iter().map(|x| x.version.as_str()).collect();
        let (mut known, mut unknown): (Option<&Record>, Option<&Record>) = (None, None);
        for r in rows {
            let last = if on_disk.contains(r.version.as_str()) {
                &mut known
            } else {
                &mut unknown
            };
            if last.is_none_or(|l| !before(r, l)) {
                *last = Some(r);
            }
        }
        unknown.filter(|u| known.is_none_or(|k| !before(u, k)))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn times_compare_by_value() {
        let r = |at: &str| Record {
            version: "1".into(),
            name: "a".into(),
            applied_at: at.into(),
            duration_ms: 0,
            checksum: String::new(),
        };
        let sorted = [
            "0000-12-31T23:00:00Z",
            "2026-01-01T00:00:05Z",
            "2026-01-01T00:00:05.05Z",
            "2026-01-01T00:00:05.1Z",
            "2026-01-01T00:00:05.12Z",
            "2026-01-01T00:00:06Z",
            "9999-06-01T00:00:00Z",
            "10000-01-01T00:59:59Z",
        ];
        for (i, a) in sorted.iter().enumerate() {
            for (j, b) in sorted.iter().enumerate() {
                assert_eq!(before(&r(a), &r(b)), i < j, "{a} {b}");
            }
        }
    }
}
