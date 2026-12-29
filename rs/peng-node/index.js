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

// The options as a plain object, each field read once by property access
// (inherited getters count, as for any object satisfying `Options`), with
// every migration body as a Buffer. The caller's objects are not changed.
// Anything that is not an object is passed on for the native TypeError.
function normalizeOptions (o) {
  if (o === null || typeof o !== 'object') return o
  const out = {
    dsn: o.dsn,
    dir: o.dir,
    migrations: o.migrations,
    order: o.order,
    baseDir: o.baseDir,
    outOfOrder: o.outOfOrder,
    lockTimeoutMs: o.lockTimeoutMs,
    onProgress: o.onProgress,
    fromUserVersion: o.fromUserVersion,
    through: o.through,
    requireMigrations: o.requireMigrations,
    newer: o.newer,
    checksumChanged: o.checksumChanged,
    atomic: o.atomic,
    dev: o.dev,
    requireOrder: o.requireOrder
  }
  if (out.onProgress !== undefined && typeof out.onProgress !== 'function') {
    throw new TypeError('options.onProgress must be a function')
  }
  if (Array.isArray(out.migrations)) {
    out.migrations = out.migrations.map(m => {
      if (m === null || typeof m !== 'object') return m
      return { version: m.version, name: m.name, up: bytes(m.up), down: bytes(m.down) }
    })
  }
  return out
}

// A signal is an AbortSignal, or an object with everything the wrapper
// uses: a boolean `aborted` and both listener methods. Checked in full
// before any native work starts. `undefined` means no signal; `null` and
// anything else are misuse.
function checkSignal (s) {
  if (s === undefined) return
  if (typeof AbortSignal === 'function' && s instanceof AbortSignal) return
  if (s !== null && typeof s === 'object' && typeof s.aborted === 'boolean' &&
      typeof s.addEventListener === 'function' && typeof s.removeEventListener === 'function') return
  throw new TypeError('signal must be an AbortSignal')
}

// Runs f and ignores what it throws: once native work has started, the
// call settles with the operation's own result, never a wrapper error.
function quietly (f) {
  try {
    f()
  } catch {}
}

// How often a pending operation re-reads `signal.aborted`, so an abort is
// seen even when another listener stops the event from reaching ours
// (stopImmediatePropagation).
const ABORT_POLL_MS = 25

// Runs a cancellable native operation: the handle is cancelled when the
// signal aborts (event or poll), or at once when it already has. Every
// misuse throws before the native call; nothing throws after it.
async function cancellable (fn, o, signal) {
  checkSignal(signal)
  const opts = normalizeOptions(o)
  if (signal === undefined) return fn(opts)
  const handle = new native.CancelHandle()
  const onAbort = () => handle.cancel()
  if (signal.aborted) {
    handle.cancel()
  } else {
    signal.addEventListener('abort', onAbort, { once: true })
  }
  let pending
  try {
    // Throws (synchronously, before any work starts) only for misuse.
    pending = fn(opts, handle)
  } catch (e) {
    quietly(() => signal.removeEventListener('abort', onAbort))
    throw e
  }
  const poll = setInterval(() => quietly(() => { if (signal.aborted) handle.cancel() }), ABORT_POLL_MS)
  try {
    return await pending
  } finally {
    clearInterval(poll)
    quietly(() => signal.removeEventListener('abort', onAbort))
  }
}

// The native progress callback for options.onProgress (contract 1.1): it
// gets each event as JSON text on the JavaScript thread and passes the
// parsed object on. Whatever onProgress throws, or a promise it returns
// rejects with, is ignored: progress never changes the run or its result.
function progressListener (onProgress) {
  if (onProgress === undefined) return undefined
  return text => {
    try {
      const r = onProgress(JSON.parse(text))
      if (r !== null && (typeof r === 'object' || typeof r === 'function') && typeof r.then === 'function') {
        quietly(() => r.then(undefined, () => {}))
      }
    } catch {}
  }
}

/** Applies pending migrations. Aborting stops a lock wait and interrupts SQL. */
async function up (o, signal) {
  return cancellable((opts, handle) => native.up(opts, handle, progressListener(opts?.onProgress)), o, signal)
}

/** Reverts the most recently applied migration. */
async function down (o, signal) {
  return cancellable(native.down, o, signal)
}

/**
 * Records the migrations a database built by another runner already has
 * (`through: '<version>'` or `fromUserVersion: true`); a no-op on a missing
 * or empty file, on a database with bookkeeping rows, and at user_version 0.
 */
async function adopt (o, signal) {
  return cancellable(native.adopt, o, signal)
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

module.exports = { up, down, adopt, status, drift, validate, normalizeDsn, engineInfo, vector }
