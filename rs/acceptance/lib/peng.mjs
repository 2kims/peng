// Shared helpers for the blind acceptance suite. Everything here comes from
// docs/rust-compat-contract.md (the spec) and peng-migrate.schema.json.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { spawn, spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { validateSchema } from './schema.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const SCHEMA_PATH = process.env.PENG_SCHEMA || path.join(here, '..', 'schema', 'peng-migrate.schema.json');
export const schema = JSON.parse(fs.readFileSync(SCHEMA_PATH, 'utf8'));

// node:sqlite is loaded lazily so a missing module fails the tests that need
// it with a clear message instead of failing the whole file at import time.
let sqliteMod;
let sqliteErr;
try {
  sqliteMod = await import('node:sqlite');
} catch (e) {
  sqliteErr = e;
}

// Section 5.8/5.9 mode checks (0600 / 0755) assume the usual umask.
process.umask(0o022);

export const CMD_TIMEOUT_MS = 30_000;

// ---------------------------------------------------------------- engine

export function engine() {
  const bin = process.env.PENG_BIN;
  if (!bin) {
    assert.fail(
      'PENG_BIN is not set. Set PENG_BIN to the engine executable implementing the contract ' +
        '(and optionally PENG_BIN_ARGS to a JSON array of leading arguments, e.g. ["/path/cli.js"] ' +
        'when PENG_BIN is node). See README.md.',
    );
  }
  let pre = [];
  if (process.env.PENG_BIN_ARGS) {
    try {
      pre = JSON.parse(process.env.PENG_BIN_ARGS);
    } catch (e) {
      assert.fail(`PENG_BIN_ARGS is not valid JSON: ${e.message}`);
    }
    if (!Array.isArray(pre) || !pre.every((a) => typeof a === 'string')) {
      assert.fail('PENG_BIN_ARGS must be a JSON array of strings');
    }
  }
  return { bin, pre };
}

/** A test that always requires PENG_BIN first (fails, never skips, when unset). */
export function ptest(name, fn, opts = {}) {
  test(name, { timeout: 180_000, ...opts }, async (t) => {
    engine();
    await fn(t);
  });
}

// ---------------------------------------------------------------- output checks

function describe(args, status, signal, stdout, stderr) {
  return (
    `\n  command: ${JSON.stringify(args)}` +
    `\n  exit: ${status} signal: ${signal}` +
    `\n  stdout: ${JSON.stringify(stdout)}` +
    `\n  stderr: ${JSON.stringify(stderr.slice(0, 3000))}`
  );
}

export function schemaErrors(obj) {
  return validateSchema(schema, obj);
}

export function assertSchema(obj, where = '') {
  const errs = validateSchema(schema, obj);
  assert.deepEqual(errs, [], `output does not validate against peng-migrate.schema.json${where}`);
}

export function assertErrorSchema(errObj, where = '') {
  const errs = validateSchema(schema, errObj, '#/$defs/error');
  assert.deepEqual(errs, [], `error object does not validate against #/$defs/error${where}`);
}

function interpret(args, status, signal, stdoutBuf, stderrBuf, elapsed) {
  const stdout = stdoutBuf.toString('utf8');
  const stderr = stderrBuf.toString('utf8');
  const where = describe(args, status, signal, stdout, stderr);
  assert.equal(signal, null, `engine was killed by a signal (timeout after ${CMD_TIMEOUT_MS} ms?)${where}`);
  // Section 1: exactly one JSON object, followed by \n, nothing else on stdout.
  assert.ok(stdout.endsWith('\n'), `stdout must end with "\\n"${where}`);
  const body = stdout.slice(0, -1);
  assert.ok(!body.includes('\n'), `stdout must hold exactly one line${where}`);
  let json;
  try {
    json = JSON.parse(body);
  } catch (e) {
    assert.fail(`stdout is not one JSON value: ${e.message}${where}`);
  }
  assert.ok(json !== null && typeof json === 'object' && !Array.isArray(json), `stdout must be a JSON object${where}`);
  assertSchema(json, where);
  assert.equal(json.schema, 1, `schema must be 1${where}`);
  // Section 4: a conforming engine never produces "internal" on the corpus.
  if (json.error) assert.notEqual(json.error.category, 'internal', `category "internal" is never expected${where}`);
  // Section 1: exit status mirrors ok / usage.
  if (status === 0) {
    assert.equal(json.ok, true, `exit 0 requires ok:true${where}`);
  } else if (status === 1) {
    assert.equal(json.ok, false, `exit 1 requires ok:false${where}`);
    assert.notEqual(json.error?.category, 'usage', `category usage requires exit 2${where}`);
  } else if (status === 2) {
    assert.equal(json.ok, false, `exit 2 requires ok:false${where}`);
    assert.equal(json.error?.category, 'usage', `exit 2 requires category usage${where}`);
    assert.deepEqual(Object.keys(json).sort(), ['command', 'error', 'ok', 'schema'], `usage JSON shape (section 1)${where}`);
    assert.deepEqual(Object.keys(json.error).sort(), ['category', 'message'], `usage error shape (section 1)${where}`);
  } else {
    assert.fail(`unexpected exit status ${status}${where}`);
  }
  return { status, json, stdout, stderr, where, elapsed, args };
}

/** Runs the engine synchronously; returns {status, json, stdout, stderr, where, elapsed}. */
export function run(args, { cwd, input, timeout = CMD_TIMEOUT_MS, env } = {}) {
  const { bin, pre } = engine();
  const t0 = Date.now();
  const r = spawnSync(bin, [...pre, ...args], {
    cwd,
    input,
    timeout,
    env: { ...process.env, ...env },
    maxBuffer: 64 << 20,
  });
  const elapsed = Date.now() - t0;
  if (r.error && r.error.code !== 'ETIMEDOUT') assert.fail(`cannot run ${bin}: ${r.error.message}`);
  return interpret(args, r.status, r.signal, r.stdout ?? Buffer.alloc(0), r.stderr ?? Buffer.alloc(0), elapsed);
}

/**
 * Starts the engine asynchronously. Returns {child, done, running(), startedAt};
 * `done` resolves to the same shape as run() plus `endedAt`.
 */
export function start(args, { cwd, timeout = 120_000, env } = {}) {
  const { bin, pre } = engine();
  const startedAt = Date.now();
  const child = spawn(bin, [...pre, ...args], { cwd, env: { ...process.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
  const out = [];
  const err = [];
  child.stdout.on('data', (d) => out.push(d));
  child.stderr.on('data', (d) => err.push(d));
  let ended = false;
  const timer = setTimeout(() => child.kill('SIGKILL'), timeout);
  const done = new Promise((resolve, reject) => {
    child.on('error', (e) => { clearTimeout(timer); ended = true; reject(e); });
    child.on('close', (code, signal) => {
      clearTimeout(timer);
      ended = true;
      const endedAt = Date.now();
      try {
        const r = interpret(args, code, signal, Buffer.concat(out), Buffer.concat(err), endedAt - startedAt);
        resolve({ ...r, endedAt });
      } catch (e) {
        reject(e);
      }
    });
  });
  done.catch(() => {}); // avoid unhandled rejections; callers still see the error when awaiting
  return { child, done, startedAt, running: () => !ended };
}

// ---------------------------------------------------------------- expectations

export function expectOk(r, command) {
  assert.equal(r.status, 0, `expected exit 0${r.where}`);
  assert.equal(r.json.ok, true, r.where);
  assert.equal(r.json.command, command, r.where);
  assert.equal(r.json.error, undefined, r.where);
  return r.json;
}

/** Expects exit 1, ok:false and the category; returns the error object. */
export function expectFail(r, command, category) {
  assert.equal(r.status, 1, `expected exit 1 (operation failed)${r.where}`);
  assert.equal(r.json.ok, false, r.where);
  assert.equal(r.json.command, command, r.where);
  assert.ok(r.json.error, `expected an error object${r.where}`);
  assert.equal(r.json.error.category, category, `expected category ${category}${r.where}`);
  return r.json.error;
}

/** Expects exit 2 with the usage JSON of section 1. `commands` = accepted values of "command". */
export function expectUsage(r, commands) {
  const allowed = Array.isArray(commands) ? commands : [commands];
  assert.equal(r.status, 2, `expected exit 2 (usage)${r.where}`);
  assert.equal(r.json.ok, false, r.where);
  assert.equal(r.json.error.category, 'usage', r.where);
  assert.equal(typeof r.json.error.message, 'string', r.where);
  assert.ok(allowed.includes(r.json.command), `command must be one of ${JSON.stringify(allowed)}${r.where}`);
}

/** Asserts that each [key, value] in `fields` is present on the error with that value. */
export function expectFields(err, fields, where = '') {
  for (const [k, v] of Object.entries(fields)) {
    assert.deepEqual(err[k], v, `error.${k}${where}`);
  }
}

// ---------------------------------------------------------------- data helpers

export const sha256 = (buf) => createHash('sha256').update(typeof buf === 'string' ? Buffer.from(buf, 'utf8') : buf).digest('hex');
export const b64 = (s) => (typeof s === 'string' ? Buffer.from(s, 'utf8') : Buffer.from(s)).toString('base64');
export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** Go time.RFC3339Nano rendering of a "YYYY-MM-DDTHH:MM:SS(.fff)Z" UTC string. */
export function rfc3339Nano(s) {
  const m = /^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})(?:\.(\d+))?Z?$/.exec(s);
  assert.ok(m, `cannot reformat ${s}`);
  const frac = (m[3] ?? '').replace(/0+$/, '');
  return `${m[1]}T${m[2]}${frac ? '.' + frac : ''}Z`;
}

// Section 5.6 reasons.
export const WHY = {
  tx: 'peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control',
  vacuum: 'VACUUM cannot run inside a transaction',
  attach: 'databases cannot be attached or detached inside a transaction',
  defer: 'only `PRAGMA defer_foreign_keys = ON` is allowed (it lasts until the migration\'s transaction ends)',
  foreign_keys: 'it is a no-op inside a transaction; put `-- peng:foreign_keys off` on the first line instead',
  journal_mode: 'the journal mode cannot be changed inside a transaction',
  synchronous: 'the safety level cannot be changed inside a transaction',
  locking_mode: 'the locking mode cannot be changed safely inside a transaction',
  temp_store: 'temp_store cannot be changed inside a transaction',
  legacy_alter_table: 'it would change ALTER TABLE semantics for the rest of the connection',
  auto_vacuum: 'it only takes effect after VACUUM, which cannot run inside a transaction',
  page_size: 'it only takes effect after VACUUM, which cannot run inside a transaction',
  writable_schema: 'editing sqlite_schema directly is not supported in migrations',
};

export const msg = {
  validation: (file, line, what, why) => `${file}:${line}: ${what} is not allowed in a migration: ${why}`,
  empty: (file) => `${file} is empty — add SQL or \`SELECT 1;\` for a deliberate no-op`,
  outOfOrder: (head, list) =>
    `peng/sqlite: out-of-order migration(s) rejected (current head: ${head}): ${list.join(', ')} — rebase them to a version > ${head}, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway`,
  share: (v, a, b) => `migrations ${v}_${a} and ${v}_${b} share version ${v} (every migration needs its own version)`,
  missingUp: (v, n) => `migration ${v}_${n} is missing its .up.sql file`,
  missingDown: (v, n) => `migration ${v}_${n} is missing its .down.sql file (every migration must have both files)`,
  missingFiles: (v, n, dir) => `migration ${v} (${n}) is recorded as applied but its files are missing from ${dir}`,
  directiveFirst: (file, line) => `${file}:${line}: the "-- peng:foreign_keys off" directive must be the first line of the file`,
  directiveValue: (file, line, v) => `${file}:${line}: unknown value "${v}" in peng:foreign_keys directive (want off or off-strict)`,
  emptyDsn: 'peng/sqlite: empty DSN',
  noPath: (dsn) => `peng/sqlite: DSN "${dsn}" has no database path`,
  appliedAt: (quoted) => `unrecognized applied_at timestamp ${quoted}`,
};

// Section 5.9 defaults, encoded like url.Values.Encode().
export const DEFAULT_PARAMS = '_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate';

// Section 5.1 bookkeeping DDL, byte for byte.
export const BOOKKEEPING_DDL = `
CREATE TABLE IF NOT EXISTS main.peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS main.peng_seeds (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL
);

`;

// ---------------------------------------------------------------- sqlite

export function sqlite() {
  if (!sqliteMod) {
    assert.fail(
      `node:sqlite is not available (${sqliteErr?.message}). Use Node 22.5+ and, before 22.13, run with --experimental-sqlite (see README.md).`,
    );
  }
  return sqliteMod;
}

export function openDb(file, { readOnly = true } = {}) {
  const { DatabaseSync } = sqlite();
  return new DatabaseSync(file, { readOnly });
}

/** sqlite_schema rows that the bookkeeping DDL produces on an empty database. */
export function referenceBookkeepingSchema() {
  const { DatabaseSync } = sqlite();
  const db = new DatabaseSync(':memory:');
  try {
    db.exec(BOOKKEEPING_DDL);
    return db.prepare('SELECT type, name, tbl_name, sql FROM main.sqlite_schema ORDER BY name').all().map((r) => ({ ...r }));
  } finally {
    db.close();
  }
}

// ---------------------------------------------------------------- per-test sandbox

export class Sandbox {
  constructor(dir) {
    this.dir = dir;
    this.dbName = 'test.db';
    this.db = path.join(dir, 'test.db');
  }

  p(...parts) {
    return path.join(this.dir, ...parts);
  }

  write(rel, content) {
    const f = this.p(rel);
    fs.mkdirSync(path.dirname(f), { recursive: true });
    fs.writeFileSync(f, content);
    return f;
  }

  /** Writes <dir>/<v>_<n>.up.sql and .down.sql; pass null to omit one. */
  mig(v, n, up = 'SELECT 1;', down = 'SELECT 1;', dir = 'mig') {
    fs.mkdirSync(this.p(dir), { recursive: true });
    if (up !== null) this.write(`${dir}/${v}_${n}.up.sql`, up);
    if (down !== null) this.write(`${dir}/${v}_${n}.down.sql`, down);
  }

  rm(rel) {
    fs.rmSync(this.p(rel), { recursive: true, force: true });
  }

  exists(rel) {
    return fs.existsSync(this.p(rel));
  }

  run(args, opts = {}) {
    return run(args, { cwd: this.dir, ...opts });
  }

  start(args, opts = {}) {
    return start(args, { cwd: this.dir, ...opts });
  }

  up(...extra) {
    return this.run(['up', '--dsn', this.dbName, '--dir', 'mig', ...extra]);
  }

  down(...extra) {
    return this.run(['down', '--dsn', this.dbName, '--dir', 'mig', ...extra]);
  }

  status(...extra) {
    return this.run(['status', '--dsn', this.dbName, '--dir', 'mig', ...extra]);
  }

  drift(...extra) {
    return this.run(['drift', '--dsn', this.dbName, '--dir', 'mig', ...extra]);
  }

  /** Runs `validate` on content written to a scratch file; label defaults to a fixed string. */
  validate(content, label = 'db/0001_check.up.sql') {
    const f = this.write(`_validate/${Math.random().toString(36).slice(2)}.sql`, content);
    return this.run(['validate', '--label', label, '--file', f]);
  }

  query(sql, ...params) {
    const db = openDb(this.db, { readOnly: true });
    try {
      return db.prepare(sql).all(...params).map((r) => ({ ...r }));
    } finally {
      db.close();
    }
  }

  /** Executes SQL with foreign keys OFF (so tests can plant orphans). */
  exec(sql, file = this.db) {
    const db = openDb(file, { readOnly: false });
    try {
      db.exec('PRAGMA foreign_keys = OFF;');
      db.exec(sql);
    } finally {
      db.close();
    }
  }

  rows() {
    return this.query('SELECT version, name, applied_at, duration_ms, checksum FROM main.peng_migrations ORDER BY version');
  }

  tables() {
    return this.query("SELECT name FROM main.sqlite_schema WHERE type = 'table' ORDER BY name").map((r) => r.name);
  }
}

export function setup(t) {
  const dir = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'peng-blind-')));
  if (t && !process.env.PENG_KEEP_TMP) {
    t.after(() => {
      try {
        fs.chmodSync(dir, 0o755);
        fs.rmSync(dir, { recursive: true, force: true });
      } catch {
        // best effort
      }
    });
  }
  return new Sandbox(dir);
}

// ---------------------------------------------------------------- vectors (section 7)

/**
 * Sends requests (objects or raw strings) to `vectors --stdio`, one per line.
 * Returns the parsed responses, one per request.
 */
export function vectors(reqs, { cwd, timeout = CMD_TIMEOUT_MS } = {}) {
  const { bin, pre } = engine();
  const lines = reqs.map((r) => (typeof r === 'string' ? r : JSON.stringify(r)));
  const input = lines.length ? lines.join('\n') + '\n' : '';
  const r = spawnSync(bin, [...pre, 'vectors', '--stdio'], { cwd, input, timeout, maxBuffer: 64 << 20 });
  if (r.error && r.error.code !== 'ETIMEDOUT') assert.fail(`cannot run ${bin}: ${r.error.message}`);
  const stdout = (r.stdout ?? Buffer.alloc(0)).toString('utf8');
  const where = describe(['vectors', '--stdio', `<${lines.length} lines>`], r.status, r.signal, stdout, (r.stderr ?? Buffer.alloc(0)).toString('utf8'));
  assert.equal(r.signal, null, `vectors was killed${where}`);
  assert.equal(r.status, 0, `vectors --stdio should exit 0 at EOF${where}`);
  if (lines.length === 0) {
    assert.equal(stdout, '', `no requests, no responses${where}`);
    return [];
  }
  assert.ok(stdout.endsWith('\n'), `every response line ends with \\n${where}`);
  const outLines = stdout.slice(0, -1).split('\n');
  assert.equal(outLines.length, lines.length, `one response line per request${where}`);
  return outLines.map((l, i) => checkVectorResponse(l, `${where}\n  request #${i}: ${lines[i]}`));
}

export function checkVectorResponse(line, where) {
  let obj;
  try {
    obj = JSON.parse(line);
  } catch (e) {
    assert.fail(`response is not JSON: ${e.message}: ${line}${where}`);
  }
  assert.ok(obj && typeof obj === 'object' && !Array.isArray(obj), `response must be an object${where}`);
  assert.equal(typeof obj.ok, 'boolean', `every response has "ok"${where}`);
  if (obj.ok) {
    assert.equal(obj.error, undefined, `ok:true responses carry no error${where}`);
  } else {
    assert.ok(obj.error, `ok:false responses carry an error${where}`);
    assertErrorSchema(obj.error, where);
    assert.notEqual(obj.error.category, 'internal', `category internal is never expected${where}`);
  }
  Object.defineProperty(obj, '__where', { value: `${where}\n  response: ${line}`, enumerable: false });
  return obj;
}

export function vector(req, opts) {
  return vectors([req], opts)[0];
}
