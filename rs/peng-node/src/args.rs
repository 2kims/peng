//! JavaScript arguments to engine inputs. Misuse (a wrong type, a missing
//! field, both or neither of `dir` and `migrations`) is a `TypeError`;
//! everything the engine itself can judge (a bad DSN, a bad version) is
//! left to the engine, which reports it as `ok: false`.

use std::borrow::Cow;
use std::path::PathBuf;
use std::time::Duration;

use napi::bindgen_prelude::{Array, Buffer, Either, FromNapiValue, Object, Unknown};
use napi::{Env, Status};
use peng_core::Migration;
use peng_sqlite::{Adopt, Options, OutOfOrder, Policy};

/// Throws a `TypeError` with `msg` and returns the error that tells napi
/// the exception is already pending.
pub(crate) fn type_error(env: &Env, msg: impl Into<String>) -> napi::Error {
    let msg = msg.into();
    match env.throw_type_error(&msg, None) {
        Ok(()) => napi::Error::new(Status::PendingException, msg),
        // Throwing failed (the environment is going away): napi raises a
        // plain error from the message instead.
        Err(e) => e,
    }
}

/// Where the migrations come from.
#[derive(Debug)]
pub(crate) enum Source {
    Dir(PathBuf),
    Memory(Vec<Migration>),
}

/// The engine inputs one `Options` object carries.
#[derive(Debug)]
pub(crate) struct Parsed {
    pub(crate) dsn: String,
    pub(crate) source: Source,
    pub(crate) options: Options,
}

/// Reads `field` of `o` as a `T`; `Ok(None)` when it is `undefined` or
/// absent, a `TypeError` naming `what` when it has another type.
fn field<T>(env: &Env, o: &Object, field: &str, what: &str) -> napi::Result<Option<T>>
where
    T: FromNapiValue + napi::bindgen_prelude::ValidateNapiValue + napi::bindgen_prelude::TypeName,
{
    match o.get::<Either<T, Unknown>>(field) {
        Ok(None) => Ok(None),
        Ok(Some(Either::A(v))) => Ok(Some(v)),
        Ok(Some(Either::B(_))) | Err(_) => Err(type_error(env, what.to_owned())),
    }
}

/// Like [`field`] for a field that must be present.
fn required<T>(env: &Env, o: &Object, name: &str, what: &str) -> napi::Result<T>
where
    T: FromNapiValue + napi::bindgen_prelude::ValidateNapiValue + napi::bindgen_prelude::TypeName,
{
    field(env, o, name, what)?.ok_or_else(|| type_error(env, what.to_owned()))
}

/// A body: the UTF-8 bytes of a string, or a Buffer's bytes exactly.
pub(crate) fn body(v: Either<String, Buffer>) -> Vec<u8> {
    match v {
        Either::A(s) => s.into_bytes(),
        Either::B(b) => b.to_vec(),
    }
}

/// The argument checked to be an object.
pub(crate) fn object<'a>(
    env: &Env,
    v: Either<Object<'a>, Unknown<'a>>,
    what: &str,
) -> napi::Result<Object<'a>> {
    match v {
        Either::A(o) => Ok(o),
        Either::B(_) => Err(type_error(env, what.to_owned())),
    }
}

/// Parses an `Options` object (`index.d.ts`). Every field is type-checked
/// for every operation; `outOfOrder`, `newer`, `checksumChanged` and
/// `atomic` only affect `up`, `requireMigrations` `up` and `status`, and
/// `lockTimeoutMs` only `up` and `down` (status and drift take no lock).
pub(crate) fn options(env: &Env, o: &Object) -> napi::Result<Parsed> {
    let dsn: String = required(env, o, "dsn", "options.dsn must be a string")?;
    let dir: Option<String> = field(env, o, "dir", "options.dir must be a string")?;
    let migrations: Option<Array> = field(
        env,
        o,
        "migrations",
        "options.migrations must be an array of { version, name, up, down }",
    )?;
    let source = match (dir, migrations) {
        (Some(d), None) => Source::Dir(PathBuf::from(d)),
        (None, Some(list)) => Source::Memory(migration_list(env, &list)?),
        (Some(_), Some(_)) => {
            return Err(type_error(
                env,
                "options.dir and options.migrations are exclusive: give exactly one",
            ));
        }
        (None, None) => {
            return Err(type_error(
                env,
                "options needs exactly one of dir and migrations",
            ));
        }
    };
    let base_dir: Option<String> = field(env, o, "baseDir", "options.baseDir must be a string")?;
    let out_of_order = match field::<String>(
        env,
        o,
        "outOfOrder",
        "options.outOfOrder must be 'error' or 'warn'",
    )?
    .as_deref()
    {
        None | Some("error") => OutOfOrder::Error,
        Some("warn") => OutOfOrder::Warn,
        Some(_) => {
            return Err(type_error(
                env,
                "options.outOfOrder must be 'error' or 'warn'",
            ));
        }
    };
    let mut policies = [None, None];
    for (slot, (name, what)) in policies.iter_mut().zip([
        ("newer", "options.newer must be 'error' or 'warn'"),
        (
            "checksumChanged",
            "options.checksumChanged must be 'error' or 'warn'",
        ),
    ]) {
        *slot = match field::<String>(env, o, name, what)?.as_deref() {
            None => None,
            Some("error") => Some(Policy::Error),
            Some("warn") => Some(Policy::Warn),
            Some(_) => return Err(type_error(env, what)),
        };
    }
    let [newer, checksum_changed] = policies;
    let require_migrations = field::<bool>(
        env,
        o,
        "requireMigrations",
        "options.requireMigrations must be a boolean",
    )?
    .unwrap_or(false);
    let atomic =
        field::<bool>(env, o, "atomic", "options.atomic must be a boolean")?.unwrap_or(false);
    let lock_timeout = field::<f64>(env, o, "lockTimeoutMs", LOCK_TIMEOUT_MSG)?
        .map(|ms| lock_timeout(ms).ok_or_else(|| type_error(env, LOCK_TIMEOUT_MSG)))
        .transpose()?;
    Ok(Parsed {
        dsn,
        source,
        options: Options {
            out_of_order,
            lock_timeout,
            cancel: None,
            base_dir: base_dir.map(PathBuf::from),
            require_migrations,
            newer,
            checksum_changed,
            atomic,
        },
    })
}

const ADOPT_MSG: &str =
    "adopt options need exactly one of fromUserVersion: true and through: <version>";
const THROUGH_MSG: &str = "options.through must be an integer version from 0 to 2147483647";

/// What `adopt` records through (contract 5.11): exactly one of
/// `fromUserVersion: true` and `through`, an integer from 0 to 2^31 - 1.
pub(crate) fn adopt_how(env: &Env, o: &Object) -> napi::Result<Adopt> {
    let from = field::<bool>(
        env,
        o,
        "fromUserVersion",
        "options.fromUserVersion must be true",
    )?;
    let through = field::<f64>(env, o, "through", THROUGH_MSG)?;
    match (from, through) {
        (Some(true), None) => Ok(Adopt::FromUserVersion),
        (None, Some(v)) => adopt_through(v)
            .map(Adopt::Through)
            .ok_or_else(|| type_error(env, THROUGH_MSG)),
        (Some(false), _) => Err(type_error(env, "options.fromUserVersion must be true")),
        _ => Err(type_error(env, ADOPT_MSG)),
    }
}

/// An adopt version: an integer from 0 to 2^31 - 1.
pub(crate) fn adopt_through(v: f64) -> Option<u32> {
    if v.is_finite() && v >= 0.0 && v.fract() == 0.0 && v <= f64::from(i32::MAX) {
        // Exact: an integer in [0, 2^31) converts without loss.
        Some(v as u32)
    } else {
        None
    }
}

const LOCK_TIMEOUT_MSG: &str =
    "options.lockTimeoutMs must be a non-negative integer number of milliseconds";

/// The largest integer a JavaScript number holds exactly.
const MAX_SAFE_INTEGER: f64 = 9_007_199_254_740_991.0;

/// A lock timeout in milliseconds: a non-negative integer a JavaScript
/// number holds exactly.
pub(crate) fn lock_timeout(ms: f64) -> Option<Duration> {
    if ms.is_finite() && ms >= 0.0 && ms.fract() == 0.0 && ms <= MAX_SAFE_INTEGER {
        // Exact: an integer in [0, 2^53) converts without loss.
        Some(Duration::from_millis(ms as u64))
    } else {
        None
    }
}

const MIGRATION_MSG: &str = "options.migrations[i] must be { version: string, name: string, up: Buffer | string, down: Buffer | string }";

fn migration_list(env: &Env, list: &Array) -> napi::Result<Vec<Migration>> {
    let mut out = Vec::with_capacity(list.len() as usize);
    for i in 0..list.len() {
        let item = match list.get::<Either<Object, Unknown>>(i) {
            Ok(Some(Either::A(o))) => o,
            _ => return Err(type_error(env, MIGRATION_MSG)),
        };
        let version: String = required(env, &item, "version", MIGRATION_MSG)?;
        let name: String = required(env, &item, "name", MIGRATION_MSG)?;
        let up: Either<String, Buffer> = required(env, &item, "up", MIGRATION_MSG)?;
        let down: Either<String, Buffer> = required(env, &item, "down", MIGRATION_MSG)?;
        out.push(memory_migration(version, name, body(up), body(down)));
    }
    Ok(out)
}

/// A migration given in memory, labelled as the contract says for
/// embedded migrations (5.2): `<version>_<name>.up.sql` / `.down.sql`.
pub(crate) fn memory_migration(
    version: String,
    name: String,
    up: Vec<u8>,
    down: Vec<u8>,
) -> Migration {
    let stem = format!("{version}_{name}");
    Migration {
        up_label: format!("{stem}.up.sql"),
        down_label: format!("{stem}.down.sql"),
        version,
        name,
        up: Cow::Owned(up),
        down: Cow::Owned(down),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lock_timeouts_are_exact_non_negative_integers() {
        assert_eq!(lock_timeout(0.0), Some(Duration::ZERO));
        assert_eq!(lock_timeout(250.0), Some(Duration::from_millis(250)));
        assert_eq!(
            lock_timeout(MAX_SAFE_INTEGER),
            Some(Duration::from_millis(9_007_199_254_740_991))
        );
        for bad in [
            -1.0,
            1.5,
            f64::NAN,
            f64::INFINITY,
            -0.5,
            MAX_SAFE_INTEGER + 2.0,
        ] {
            assert_eq!(lock_timeout(bad), None, "{bad}");
        }
    }

    #[test]
    fn adopt_versions_are_non_negative_int32s() {
        assert_eq!(adopt_through(0.0), Some(0));
        assert_eq!(adopt_through(2_147_483_647.0), Some(2_147_483_647));
        for bad in [-1.0, 1.5, f64::NAN, f64::INFINITY, 2_147_483_648.0, -0.5] {
            assert_eq!(adopt_through(bad), None, "{bad}");
        }
    }

    #[test]
    fn memory_migrations_are_labelled_like_embedded_ones() {
        let m = memory_migration("001".into(), "init".into(), b"up".to_vec(), b"dn".to_vec());
        assert_eq!(m.up_label, "001_init.up.sql");
        assert_eq!(m.down_label, "001_init.down.sql");
        assert_eq!(&*m.up, b"up");
        assert_eq!(&*m.down, b"dn");
        assert_eq!(m.version, "001");
        assert_eq!(m.name, "init");
    }
}
