// Shared helpers for the peng-node tests.
'use strict'

const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const crypto = require('node:crypto')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const peng = require('..')
const { violations } = require('./schema')

const cleanups = new WeakMap()

/**
 * Runs fn when test t ends. Steps run in reverse order of registration
 * (t.after runs hooks in order), and every step runs even if an earlier
 * one fails: on Windows a directory cannot be removed while a lock holder
 * still has a file in it open or the process is still inside it.
 */
function defer (t, fn) {
  let stack = cleanups.get(t)
  if (!stack) {
    stack = []
    cleanups.set(t, stack)
    t.after(async () => {
      let first
      while (stack.length) {
        try {
          await stack.pop()()
        } catch (e) {
          first ??= e
        }
      }
      if (first) throw first
    })
  }
  stack.push(fn)
}

/**
 * A fresh temporary directory, resolved as DSNs resolve it: symlinks and,
 * on Windows, 8.3 short names (`RUNNER~1`), which only the native realpath
 * expands.
 */
function tmpdir (t) {
  const d = fs.realpathSync.native(fs.mkdtempSync(path.join(os.tmpdir(), 'peng-node-')))
  // Retries: Windows releases a file handle shortly after it is closed.
  if (t) defer(t, () => fs.rmSync(d, { recursive: true, force: true, maxRetries: 10, retryDelay: 100 }))
  return d
}

/** Writes `<version>_<name>.up.sql` / `.down.sql` files into `dir`. */
function writeMigrations (dir, list) {
  fs.mkdirSync(dir, { recursive: true })
  for (const m of list) {
    fs.writeFileSync(path.join(dir, `${m.version}_${m.name}.up.sql`), m.up)
    fs.writeFileSync(path.join(dir, `${m.version}_${m.name}.down.sql`), m.down)
  }
}

/** Asserts the result matches the CLI output schema and returns it. */
function valid (result) {
  assert.deepEqual(violations(result), [], JSON.stringify(result))
  return result
}

/** Asserts the result is a schema-valid success. */
function ok (result) {
  valid(result)
  assert.equal(result.ok, true, JSON.stringify(result))
  return result
}

/** Asserts the result is a schema-valid failure of `category`. */
function failed (result, category) {
  valid(result)
  assert.equal(result.ok, false, JSON.stringify(result))
  assert.equal(result.error.category, category, JSON.stringify(result))
  return result
}

function sha256 (bytes) {
  return crypto.createHash('sha256').update(bytes).digest('hex')
}

/** A plain migration creating table `t<version>`. */
function simple (version, name = 'm') {
  return {
    version,
    name,
    up: `CREATE TABLE t${version} (id INTEGER PRIMARY KEY);\n`,
    down: `DROP TABLE t${version};\n`
  }
}

/** A statement that never finishes on its own (CPU only, no disk). */
const ENDLESS_SELECT =
  'WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c;\n'

/** Creates a table, then fills it forever: a partial run leaves `slow`. */
const ENDLESS_INSERT =
  'CREATE TABLE slow (x INTEGER);\n' +
  'INSERT INTO slow WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT x FROM c;\n'

const delay = ms => new Promise(resolve => setTimeout(resolve, ms))

/** The versions in an `applied` list. */
const versions = list => list.map(m => m.version)

// Starts test/hold-lock.js on `dsn` and waits until it reports that it
// holds the lock. Probing with a short lock timeout is no proof: on a slow
// machine it expires before the first try and also fails with `lock`. The
// holder is killed when the test ends.
async function holdLock (t, dsn) {
  const child = spawn(process.execPath, [path.join(__dirname, 'hold-lock.js'), dsn], {
    stdio: ['ignore', 'pipe', 'inherit']
  })
  const exited = new Promise(resolve => child.once('exit', resolve))
  defer(t, async () => {
    child.kill('SIGKILL')
    await exited
  })
  let timer
  const out = await Promise.race([
    new Promise(resolve => child.stdout.once('data', d => resolve(String(d)))),
    exited.then(() => 'exited early'),
    new Promise(resolve => { timer = setTimeout(resolve, 20000, 'never took the lock') })
  ])
  clearTimeout(timer)
  assert.equal(out, 'held\n', 'the lock holder: ' + out)
  return child
}

module.exports = {
  peng,
  defer,
  tmpdir,
  writeMigrations,
  valid,
  ok,
  failed,
  sha256,
  simple,
  ENDLESS_SELECT,
  ENDLESS_INSERT,
  delay,
  versions,
  holdLock
}
