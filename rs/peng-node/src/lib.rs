//! Node-API add-on (task R-n; R-0 stub). The JavaScript surface is frozen
//! in `rs/peng-node/index.d.ts`. R-n owns this crate's sources and its
//! `index.js` wrapper (AbortSignal to a native cancel handle); async
//! functions run on the libuv pool (`AsyncTask`) and resolve to the JSON
//! object the CLI would print (contract section 2).

use napi_derive::napi;

/// Engine and SQLite build information.
#[napi(object)]
#[derive(Debug)]
pub struct EngineInfo {
    pub version: String,
    pub sqlite_version: String,
    pub compile_options: Vec<String>,
}

/// Engine and SQLite build information.
#[napi(js_name = "engineInfo")]
pub fn engine_info() -> napi::Result<EngineInfo> {
    let i = peng_sqlite::engine_info().map_err(|e| napi::Error::from_reason(e.message))?;
    Ok(EngineInfo {
        version: i.engine_version,
        sqlite_version: i.sqlite_version,
        compile_options: i.compile_options,
    })
}
