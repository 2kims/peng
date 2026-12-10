// peng-node: peng's Rust SQLite migration engine for Node and Electron.
// The surface is frozen in index.d.ts. This wrapper loads the native
// add-on, turns an AbortSignal into a native cancel handle and passes
// migration bodies as Buffers (strings as their UTF-8 bytes, Buffers and
// other byte views exactly).
'use strict'

const fs = require('node:fs')
const path = require('node:path')

// In a cargo target directory, the library cargo writes comes first: a
// peng_node.node copied from it earlier (the conformance must_pass makes
// one) can be stale, while `cargo build` always refreshes its own output.
const LIB_NAMES = ['libpeng_node.dylib', 'libpeng_node.so', 'peng_node.dll', 'peng_node.node']

// Where the native library may be, most specific first: $PENG_NODE_NATIVE,
// a packaged peng_node.node next to this file, then the cargo target
// directories of a source checkout (debug first, as `cargo build` and
// `node --test` use it).
function candidates () {
  const out = []
  if (process.env.PENG_NODE_NATIVE) out.push(path.resolve(process.env.PENG_NODE_NATIVE))
  out.push(path.join(__dirname, 'peng_node.node'))
  const targets = []
  if (process.env.CARGO_TARGET_DIR) targets.push(path.resolve(process.env.CARGO_TARGET_DIR))
  targets.push(path.join(__dirname, '..', 'target'))
  for (const t of targets) {
    for (const profile of ['debug', 'release-node', 'release']) {
      for (const name of LIB_NAMES) out.push(path.join(t, profile, name))
    }
  }
  return out
}

function loadNative () {
  const tried = candidates()
  for (const file of tried) {
    if (!fs.existsSync(file)) continue
    // process.dlopen loads a Node-API library whatever its file name
    // (cargo names it lib<name>.dylib / .so / <name>.dll).
    const m = { exports: {} }
    process.dlopen(m, file)
    return m.exports
  }
  throw new Error('peng-node: native add-on not found; build it with `cargo build -p peng-node` ' +
    'or set PENG_NODE_NATIVE. Looked in:\n  ' + tried.join('\n  '))
}

const native = loadNative()

// A byte view as a Buffer sharing its memory; anything else unchanged (the
// native side rejects it with a TypeError).
function bytes (v) {
  if (typeof v === 'string') return Buffer.from(v, 'utf8')
  if (Buffer.isBuffer(v)) return v
  if (ArrayBuffer.isView(v)) return Buffer.from(v.buffer, v.byteOffset, v.byteLength)
  return v
}

// A copy of the options with every migration body as a Buffer. The
// caller's objects are not changed.
function normalizeOptions (o) {
  if (o === null || typeof o !== 'object' || !Array.isArray(o.migrations)) return o
  const migrations = o.migrations.map(m => {
    if (m === null || typeof m !== 'object') return m
    return { version: m.version, name: m.name, up: bytes(m.up), down: bytes(m.down) }
  })
  return { ...o, migrations }
}

function isAbortSignal (s) {
  return s !== null && typeof s === 'object' &&
    typeof s.aborted === 'boolean' && typeof s.addEventListener === 'function'
}

// Runs a cancellable native operation: the handle is cancelled when the
// signal aborts, or at once when it already has.
async function cancellable (fn, o, signal) {
  if (signal === undefined || signal === null) return fn(normalizeOptions(o))
  if (!isAbortSignal(signal)) throw new TypeError('signal must be an AbortSignal')
  const handle = new native.CancelHandle()
  const onAbort = () => handle.cancel()
  if (signal.aborted) {
    handle.cancel()
    return fn(normalizeOptions(o), handle)
  }
  signal.addEventListener('abort', onAbort, { once: true })
  try {
    return await fn(normalizeOptions(o), handle)
  } finally {
    signal.removeEventListener('abort', onAbort)
  }
}

/** Applies pending migrations. Aborting stops a lock wait and interrupts SQL. */
async function up (o, signal) {
  return cancellable(native.up, o, signal)
}

/** Reverts the most recently applied migration. */
async function down (o, signal) {
  return cancellable(native.down, o, signal)
}

/** Never creates the database and never takes the lock. */
async function status (o) {
  return native.status(normalizeOptions(o))
}

async function drift (o) {
  return native.drift(normalizeOptions(o))
}

function validate (label, sql) {
  return native.validate(label, bytes(sql))
}

function normalizeDsn (dsn, baseDir) {
  return native.normalizeDsn(dsn, baseDir)
}

function engineInfo () {
  return native.engineInfo()
}

function vector (request) {
  return native.vector(request)
}

module.exports = { up, down, status, drift, validate, normalizeDsn, engineInfo, vector }
