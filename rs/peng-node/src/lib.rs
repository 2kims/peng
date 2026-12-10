//! Node-API add-on (task R-n). The JavaScript surface is frozen in
//! `rs/peng-node/index.d.ts`; `index.js` wraps this module and turns an
//! `AbortSignal` into a [`CancelHandle`]. The native exports have the same
//! names and shapes (the conformance shim loads the `.node` file directly),
//! except that `up` and `down` take an optional `CancelHandle` where the
//! wrapper takes a signal.
//!
//! - `up`, `down`, `status` and `drift` run on the libuv thread pool and
//!   resolve with the JSON object `peng-migrate` prints (contract section
//!   2); operation failures resolve with `ok: false`.
//! - `validate`, `normalizeDsn`, `engineInfo` and `vector` are synchronous.
//! - Misuse (wrong argument types, both or neither of `dir` and
//!   `migrations`) throws a `TypeError`.
//! - A panic becomes a JavaScript error (a rejection for the async
//!   functions); it never unwinds into Node.

mod args;
mod ops;
mod vectors;

use napi::Env;
use napi::bindgen_prelude::{AsyncTask, Buffer, Either, Object, Unknown};
use napi_derive::napi;
use peng_sqlite::CancelToken;
use serde_json::Value;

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
/// statement is interrupted. `index.js` cancels it on the signal's `abort`
/// event.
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

fn operation(
    env: &Env,
    command: Command,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<AsyncTask<Operation>> {
    let o = args::object(env, o, "options must be an object")?;
    let mut input = args::options(env, &o)?;
    input.options.cancel = cancel.map(|c| c.token.clone());
    Ok(AsyncTask::new(Operation::new(command, input)))
}

/// Applies pending migrations.
#[napi(ts_return_type = "Promise<UpResult>")]
pub fn up(
    env: Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<AsyncTask<Operation>> {
    operation(&env, Command::Up, o, cancel)
}

/// Reverts the most recently applied migration.
#[napi(ts_return_type = "Promise<DownResult>")]
pub fn down(
    env: Env,
    o: Either<Object, Unknown>,
    cancel: Option<&CancelHandle>,
) -> napi::Result<AsyncTask<Operation>> {
    operation(&env, Command::Down, o, cancel)
}

/// Every migration with its applied state. Never creates the database and
/// never takes the lock.
#[napi(ts_return_type = "Promise<StatusResult>")]
pub fn status(env: Env, o: Either<Object, Unknown>) -> napi::Result<AsyncTask<Operation>> {
    operation(&env, Command::Status, o, None)
}

/// Drift between the database and the migrations.
#[napi(ts_return_type = "Promise<DriftResult>")]
pub fn drift(env: Env, o: Either<Object, Unknown>) -> napi::Result<AsyncTask<Operation>> {
    operation(&env, Command::Drift, o, None)
}

/// Validates one migration body (contract 5.6), as `peng-migrate validate`.
#[napi(catch_unwind)]
pub fn validate(
    env: Env,
    label: Either<String, Unknown>,
    sql: Either<Either<String, Buffer>, Unknown>,
) -> napi::Result<Value> {
    let Either::A(label) = label else {
        return Err(args::type_error(&env, "label must be a string"));
    };
    let Either::A(sql) = sql else {
        return Err(args::type_error(&env, "sql must be a Buffer or a string"));
    };
    Ok(peng_report::validate(&peng_core::validate_migration_sql(
        &label,
        &args::body(sql),
    )))
}

/// Normalizes a DSN (contract 5.9), as `peng-migrate normalize-dsn`.
#[napi(js_name = "normalizeDsn", catch_unwind)]
pub fn normalize_dsn(
    env: Env,
    dsn: Either<String, Unknown>,
    base_dir: Option<Either<String, Unknown>>,
) -> napi::Result<Value> {
    let Either::A(dsn) = dsn else {
        return Err(args::type_error(&env, "dsn must be a string"));
    };
    let base = match base_dir {
        None => None,
        Some(Either::A(b)) => Some(std::path::PathBuf::from(b)),
        Some(Either::B(_)) => {
            return Err(args::type_error(&env, "baseDir must be a string"));
        }
    };
    Ok(peng_report::normalize_dsn(&peng_core::normalize_dsn(
        &dsn,
        base.as_deref(),
    )))
}

/// One request of the vectors protocol (contract section 7), answered in
/// process exactly as `peng-migrate vectors --stdio` answers it.
#[napi(catch_unwind)]
pub fn vector(request: Value) -> Value {
    vectors::respond(&request)
}
