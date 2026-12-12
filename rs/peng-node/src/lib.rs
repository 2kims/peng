//! Node-API add-on (task R-n). The JavaScript surface is frozen in
//! `rs/peng-node/index.d.ts`; `index.js` wraps this module and turns an
//! `AbortSignal` into a [`CancelHandle`]. The native exports have the same
//! names and shapes (the conformance shim loads the `.node` file directly),
//! except that `up` and `down` take an optional `CancelHandle` where the
//! wrapper takes a signal.
//!
//! - `up`, `down` and `adopt` run on a thread of their own (they can wait for the
//!   lock indefinitely); `status` and `drift` run on the libuv pool. All
//!   four resolve with the JSON object `peng-migrate` prints (contract
//!   section 2); operation failures resolve with `ok: false`.
//! - `validate`, `normalizeDsn`, `engineInfo` and `vector` are synchronous.
//! - Results reach JavaScript as JSON text read by `JSON.parse`, exactly
//!   as a consumer of the CLI reads them (see `json.rs`).
//! - Misuse (wrong argument types, both or neither of `dir` and
//!   `migrations`) throws a `TypeError`.
//! - A panic becomes a JavaScript error (a rejection for the async
//!   functions); it never unwinds into Node.

mod args;
mod json;
mod ops;
mod progress;
mod vectors;

use napi::bindgen_prelude::{AsyncTask, Buffer, Either, Function, Object, Unknown};
use napi::{Env, ValueType};
use napi_derive::napi;
use peng_sqlite::CancelToken;

use ops::Command;
pub use ops::Operation;

/// Engine and SQLite build information.
#[napi(object)]
#[derive(Debug)]
pub struct EngineInfo {
    pub version: String,
    pub sqlite_version: String,
    pub compile_options: Vec<String>,
}

/// Engine and SQLite build information.
#[napi(js_name = "engineInfo", catch_unwind)]
pub fn engine_info() -> napi::Result<EngineInfo> {
    let i = peng_sqlite::engine_info().map_err(|e| napi::Error::from_reason(e.message))?;
    Ok(EngineInfo {
        version: i.engine_version,
        sqlite_version: i.sqlite_version,
        compile_options: i.compile_options,
    })
}

/// Cancels a running `up` or `down`: a lock wait stops and a running SQL
/// statement is interrupted. `index.js` cancels it when the signal aborts.
#[napi]
#[derive(Debug, Default)]
pub struct CancelHandle {
    token: CancelToken,
}

#[napi]
impl CancelHandle {
    /// A handle that is not cancelled.
    #[napi(constructor)]
    pub fn new() -> CancelHandle {
        CancelHandle::default()
    }

    /// Cancels the operations using this handle. Idempotent.
    #[napi(catch_unwind)]
    pub fn cancel(&self) {
        self.token.cancel();
    }

    /// Whether `cancel` was called.
    #[napi(getter)]
    pub fn cancelled(&self) -> bool {
        self.token.is_cancelled()
    }
}

/// The checked inputs of one operation.
fn input(
    env: &Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<args::Parsed> {
    let o = args::object(env, o, "options must be an object")?;
    let mut input = args::options(env, &o)?;
    input.options.cancel = cancel.map(|c| c.token.clone());
    Ok(input)
}

/// Applies pending migrations. `on_progress`, if given, is called on the
/// JavaScript thread with the JSON text of each progress event (contract
/// 1.1), all before the promise settles; it must not throw (`index.js`
/// wraps the user's `onProgress`).
#[napi(ts_return_type = "Promise<UpResult>")]
pub fn up<'e>(
    env: &'e Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
    on_progress: Option<Function<'_, String, Unknown<'static>>>,
) -> napi::Result<Object<'e>> {
    let input = input(env, o, cancel)?;
    let sink = on_progress.as_ref().map(progress::Sink::new).transpose()?;
    ops::spawn_with(env, Command::Up, input, sink)
}

/// Reverts the most recently applied migration.
#[napi(ts_return_type = "Promise<DownResult>")]
pub fn down<'e>(
    env: &'e Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<Object<'e>> {
    let input = input(env, o, cancel)?;
    ops::spawn(env, Command::Down, input)
}

/// Records the migrations a database built by another runner already has
/// (contract 5.11): `fromUserVersion: true` or `through: <version>` in the
/// options. Runs on a thread of its own, as `up`: it takes the lock.
#[napi(ts_return_type = "Promise<AdoptResult>")]
pub fn adopt<'e>(
    env: &'e Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<Object<'e>> {
    let o = args::object(env, o, "options must be an object")?;
    let how = args::adopt_how(env, &o)?;
    let input = input(env, Either::A(o), cancel)?;
    ops::spawn(env, Command::Adopt(how), input)
}

/// Every migration with its applied state. Never creates the database and
/// never takes the lock.
#[napi(ts_return_type = "Promise<StatusResult>")]
pub fn status(env: Env, o: Either<Object, Unknown>) -> napi::Result<AsyncTask<Operation>> {
    let input = input(&env, o, None)?;
    Ok(AsyncTask::new(Operation::new(Command::Status, input)))
}

/// Drift between the database and the migrations.
#[napi(ts_return_type = "Promise<DriftResult>")]
pub fn drift(env: Env, o: Either<Object, Unknown>) -> napi::Result<AsyncTask<Operation>> {
    let input = input(&env, o, None)?;
    Ok(AsyncTask::new(Operation::new(Command::Drift, input)))
}

/// Validates one migration body (contract 5.6), as `peng-migrate validate`.
#[napi(catch_unwind)]
pub fn validate(
    env: Env,
    label: Either<String, Unknown>,
    sql: Either<Either<String, Buffer>, Unknown>,
) -> napi::Result<Unknown<'static>> {
    let Either::A(label) = label else {
        return Err(args::type_error(&env, "label must be a string"));
    };
    let Either::A(sql) = sql else {
        return Err(args::type_error(&env, "sql must be a Buffer or a string"));
    };
    json::to_js(
        &env,
        &peng_report::validate(&peng_core::validate_migration_sql(&label, &args::body(sql))),
    )
}

/// Normalizes a DSN (contract 5.9), as `peng-migrate normalize-dsn`.
/// `baseDir` may be absent (`undefined`); `null` is misuse.
#[napi(js_name = "normalizeDsn", catch_unwind)]
pub fn normalize_dsn(
    env: Env,
    dsn: Either<String, Unknown>,
    base_dir: Either<String, Unknown>,
) -> napi::Result<Unknown<'static>> {
    let Either::A(dsn) = dsn else {
        return Err(args::type_error(&env, "dsn must be a string"));
    };
    let base = match base_dir {
        Either::A(b) => Some(std::path::PathBuf::from(b)),
        Either::B(u) if u.get_type()? == ValueType::Undefined => None,
        Either::B(_) => return Err(args::type_error(&env, "baseDir must be a string")),
    };
    json::to_js(
        &env,
        &peng_report::normalize_dsn(&peng_core::normalize_dsn(&dsn, base.as_deref())),
    )
}

/// One request of the vectors protocol (contract section 7), answered in
/// process exactly as `peng-migrate vectors --stdio` answers it. Any JSON
/// value is a request (a scalar gets a usage response, as on stdin, and so
/// does a value with no JSON text, such as a function); only a missing
/// argument is misuse.
#[napi(catch_unwind)]
pub fn vector(env: Env, request: Unknown) -> napi::Result<Unknown<'static>> {
    if request.get_type()? == ValueType::Undefined {
        return Err(args::type_error(&env, "vector needs a request"));
    }
    let resp = match json::from_js(&env, request)? {
        Some(req) => vectors::respond(&req),
        None => vectors::usage(None, "bad request: the value has no JSON text"),
    };
    json::to_js(&env, &resp)
}
