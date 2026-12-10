//! Results cross into JavaScript as JSON text read by the global
//! `JSON.parse`, the way a CLI consumer reads `peng-migrate`'s output, and
//! `vector` requests come out through `JSON.stringify`. A direct
//! value-by-value conversion would turn integers past 2^53 into BigInts
//! (which `JSON.stringify` then refuses) and treat a `__proto__` key as the
//! prototype setter instead of an own property.

use napi::Env;
use napi::bindgen_prelude::JsObjectValue;
use napi::bindgen_prelude::{Either, Function, Object, Undefined, Unknown};
use serde_json::Value;

/// The global `JSON` object.
fn json_object(env: &Env) -> napi::Result<Object<'static>> {
    env.get_global()?
        .get_named_property::<Object<'static>>("JSON")
}

/// `JSON.parse(text)`.
pub(crate) fn parse(env: &Env, text: String) -> napi::Result<Unknown<'static>> {
    let parse = json_object(env)?
        .get::<Function<'static, String, Unknown<'static>>>("parse")?
        .ok_or_else(|| napi::Error::from_reason("peng-node: JSON.parse is missing"))?;
    parse.call(text)
}

/// `JSON.parse` of a value's JSON text.
pub(crate) fn to_js(env: &Env, v: &Value) -> napi::Result<Unknown<'static>> {
    parse(env, v.to_string())
}

/// `JSON.stringify(value)` read back as a JSON value; `Ok(None)` when it
/// has no JSON text (`undefined`, a function, a symbol).
pub(crate) fn from_js(env: &Env, value: Unknown) -> napi::Result<Option<Value>> {
    let stringify = json_object(env)?
        .get::<Function<'static, Unknown, Either<String, Undefined>>>("stringify")?
        .ok_or_else(|| napi::Error::from_reason("peng-node: JSON.stringify is missing"))?;
    match stringify.call(value)? {
        Either::A(text) => serde_json::from_str(&text)
            .map(Some)
            .map_err(|e| napi::Error::from_reason(format!("peng-node: read request JSON: {e}"))),
        Either::B(()) => Ok(None),
    }
}
