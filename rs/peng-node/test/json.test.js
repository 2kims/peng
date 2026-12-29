// Results reach JavaScript as the CLI's JSON text would (JSON.parse), both
// from the package and from the conformance shim; options are read by
// property access; the declared argument types match what is accepted.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const { execFile } = require('node:child_process')
const fs = require('node:fs')
const path = require('node:path')
const { promisify } = require('node:util')

const { peng, tmpdir, writeMigrations, ok, failed, simple, versions } = require('./helpers')

// node:sqlite sets user_version for adopt (Node 22.5 and later).
let DatabaseSync
try {
  ({ DatabaseSync } = require('node:sqlite'))
} catch {}

const SHIM = path.join(__dirname, '..', '..', 'node-shim', 'cli.js')

// Runs the conformance shim on this package; resolves with the exit code
// and stdout.
function shim (args, input) {
  return new Promise((resolve, reject) => {
    const child = execFile(process.execPath, [SHIM, ...args], {
      env: { ...process.env, PENG_NODE_ADDON: path.join(__dirname, '..') },
      timeout: 60000
    }, (err, stdout, stderr) => {
      if (err && typeof err.code !== 'number') return reject(err)
      resolve({ code: err ? err.code : 0, stdout, stderr })
    })
    child.stdin.end(input || '')
  })
}

test('a duration past 2^53 is a number, as JSON.parse of the CLI output gives', async t => {
  const base = tmpdir(t)
  const dir = path.join(base, 'm')
  writeMigrations(dir, [
    simple('1'),
    {
      version: '2',
      name: 'big',
      up: "UPDATE main.peng_migrations SET duration_ms = 9007199254740993 WHERE version = '1';\n",
      down: 'SELECT 1;\n'
    }
  ])
  const o = { dsn: path.join(base, 'db'), dir }
  assert.deepEqual(versions(ok(await peng.up(o)).applied), ['1', '2'])
  const st = ok(await peng.status(o))
  const d = st.migrations[0].duration_ms
  assert.equal(typeof d, 'number')
  assert.equal(d, JSON.parse('9007199254740993'))
  assert.doesNotThrow(() => JSON.stringify(st))

  const r = await shim(['status', '--dsn', o.dsn, '--dir', dir])
  assert.equal(r.code, 0, r.stderr)
  const printed = JSON.parse(r.stdout)
  assert.equal(printed.ok, true)
  assert.equal(printed.migrations[0].duration_ms, d)
})

test('a __proto__ key is an own property, in vector and through the shim', async () => {
  const req = JSON.parse('{"kind":"filename","input":"x","id":{"__proto__":{"value":7}}}')
  const r = peng.vector(req)
  assert.ok(Object.hasOwn(r.id, '__proto__'))
  assert.equal(JSON.stringify(r.id), '{"__proto__":{"value":7}}')
  assert.equal(Object.getPrototypeOf(r.id), Object.prototype)

  const out = await shim(['vectors', '--stdio'],
    '{"kind":"filename","input":"y","id":1}\n' +
    '{"kind":"filename","input":"x","id":{"__proto__":{"value":7}}}\n')
  assert.equal(out.code, 0, out.stderr)
  const lines = out.stdout.trim().split('\n').map(l => JSON.parse(l))
  assert.equal(lines.length, 2)
  assert.equal(lines[0].id, 1)
  assert.equal(JSON.stringify(lines[1].id), '{"__proto__":{"value":7}}')
})

test('options are read by property access, inherited getters included', async t => {
  const base = tmpdir(t)
  class Opt {
    get dsn () { return 'app.db' }
    get baseDir () { return base }
    get migrations () { return [simple('1')] }
    get lockTimeoutMs () { return 5000 }
  }
  const r = ok(await peng.up(new Opt()))
  assert.deepEqual(versions(r.applied), ['1'])
  assert.ok(fs.existsSync(path.join(base, 'app.db')), 'baseDir from a getter was used')
  assert.deepEqual(ok(await peng.status(new Opt())).migrations.map(m => m.applied), [true])
  assert.equal(ok(await peng.drift(new Opt())).count, 0)
  assert.deepEqual(ok(await peng.down(new Opt())).reverted, { version: '1', name: 'm' })
})

test('argument checks match index.d.ts', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  // Optional arguments may be absent, never null.
  assert.throws(() => peng.normalizeDsn('x.db', null), TypeError)
  ok(peng.normalizeDsn('x.db', undefined))
  ok(peng.normalizeDsn('x.db'))
  await assert.rejects(peng.up({ dsn, migrations: [] }, null), TypeError)
  await assert.rejects(peng.down({ dsn, migrations: [] }, null), TypeError)
  await assert.rejects(peng.up({ dsn, migrations: [], baseDir: null }), TypeError)
  await assert.rejects(peng.up({ dsn, migrations: [], lockTimeoutMs: null }), TypeError)
  assert.equal(fs.existsSync(dsn), false)

  // vector takes any value: only a missing argument is misuse.
  assert.throws(() => peng.vector(), TypeError)
  assert.throws(() => peng.vector(undefined), TypeError)
  for (const v of [null, 1, 'x', [], () => 1]) {
    const r = peng.vector(v)
    assert.equal(r.ok, false)
    assert.equal(r.error.category, 'usage')
  }

  // Bytes: every ArrayBufferView is taken byte-exact.
  // A short Buffer is a view into Node's shared pool, so each slice starts
  // at the Buffer's own byteOffset.
  const text = Buffer.from('CREATE TABLE v (x);\n')
  const select = Buffer.from('SELECT 1;\n\n')
  const views = [
    new Uint8Array(text),
    new DataView(text.buffer.slice(text.byteOffset, text.byteOffset + text.length)),
    new Uint16Array(select.buffer.slice(select.byteOffset, select.byteOffset + 10))
  ]
  for (const v of views) ok(peng.validate('v', v))
  const st = ok(await peng.up({
    dsn,
    migrations: [{ version: '1', name: 'v', up: views[1], down: new Uint8Array(Buffer.from('DROP TABLE v;\n')) }]
  }))
  assert.deepEqual(versions(st.applied), ['1'])
  failed(peng.validate('v', new Uint8Array(Buffer.from('BEGIN;'))), 'validation')
})

test('a migration id a directory could not hold is refused before any migration runs', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  const up = Buffer.from('CREATE TABLE t (x);\n')
  const down = Buffer.from('DROP TABLE t;\n')
  for (const [version, name] of [['v2', 'm'], ['1', 'add-col'], ['1_2', 'm']]) {
    const r = failed(await peng.up({ dsn, migrations: [{ version: '1', name: 'ok', up, down }, { version, name, up, down }] }), 'migration_pair')
    assert.equal(r.error.version, version)
    assert.equal(r.error.name, name)
    assert.deepEqual(r.applied, [])
  }
})

test('the shim treats an empty --dir or --file as missing, as peng-migrate does', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const dirMissing = 'missing required flag: one of --dir or --stdin'
  for (const [args, want] of [
    [['up', '--dsn', dsn, '--dir', ''], dirMissing],
    [['up', '--dsn', dsn, '--dir='], dirMissing],
    [['down', '--dsn', dsn, '--dir', ''], dirMissing],
    [['status', '--dsn', dsn, '--dir', ''], dirMissing],
    [['drift', '--dsn', dsn, '--dir', ''], dirMissing],
    [['adopt', '--dsn', dsn, '--dir', '', '--from-user-version'], dirMissing],
    [['validate', '--label', 'l', '--file', ''], 'missing required flag --file'],
    [['validate', '--label', 'l', '--file='], 'missing required flag --file']
  ]) {
    const u = await shim(args)
    assert.equal(u.code, 2, `${args.join(' ')}: ${u.stdout}`)
    const out = JSON.parse(u.stdout)
    assert.equal(out.error.category, 'usage')
    assert.equal(out.error.message, want)
  }
  // Which error wins, as peng-migrate.
  for (const [args, want] of [
    [['up', '--dsn', dsn, '--dir', '', '--stdin'], 'flags --dir and --stdin are exclusive: give exactly one'],
    [['up', '--dir', ''], 'missing required flag --dsn'],
    [['up', '--dsn', dsn, '--dir', base, '--newer', '', '--lock-timeout-ms', ''], '--lock-timeout-ms must be a non-negative integer']
  ]) {
    const u = await shim(args, '{')
    assert.equal(u.code, 2, `${args.join(' ')}: ${u.stdout}`)
    assert.equal(JSON.parse(u.stdout).error.message, want)
  }
  // Nothing was created: the refusal comes before the engine runs.
  assert.equal(fs.existsSync(dsn), false)
  assert.equal(fs.existsSync(dsn + '.peng-lock'), false)

  // An empty --label is a label, and an empty --dsn reaches the engine.
  const file = path.join(base, 'x.sql')
  fs.writeFileSync(file, 'SELECT 1;\n')
  assert.equal((await shim(['validate', '--label', '', '--file', file])).code, 0)
  const e = await shim(['status', '--dsn', '', '--dir', base])
  assert.equal(e.code, 1, e.stdout)
  assert.equal(JSON.parse(e.stdout).error.category, 'dsn_invalid')
})

test('the shim reports an unreadable validate --file as Go does', async t => {
  const missing = path.join(tmpdir(t), 'missing.sql')
  const r = await shim(['validate', '--label', 'l', '--file', missing])
  assert.equal(r.code, 1, r.stdout)
  const out = JSON.parse(r.stdout)
  assert.equal(out.ok, false)
  assert.equal(out.error.category, 'migrations_dir')
  assert.equal(out.error.path, missing)
})

test('the shim reads migrations from --stdin as peng-migrate does', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const dir = path.join(base, 'm')
  const up = Buffer.from('﻿CREATE TABLE t (x);\r\n-- café\n')
  const down = 'DROP TABLE t;\n'
  writeMigrations(dir, [{ version: '1', name: 'a', up, down }])
  const input = JSON.stringify([{ version: '1', name: 'a', up_b64: up.toString('base64'), down }])
  const r = await shim(['up', '--dsn', dsn, '--stdin'], input)
  assert.equal(r.code, 0, r.stdout + r.stderr)
  assert.deepEqual(JSON.parse(r.stdout).applied, [{ version: '1', name: 'a' }])
  const drift = JSON.parse((await shim(['drift', '--dsn', dsn, '--dir', dir])).stdout)
  assert.equal(drift.count, 0, JSON.stringify(drift))

  for (const args of [['--dir', dir, '--stdin'], ['--stdin=x'], ['--stdin', '--stdin']]) {
    const u = await shim(['status', '--dsn', dsn, ...args], '[]')
    assert.equal(u.code, 2, u.stdout)
    assert.equal(JSON.parse(u.stdout).error.category, 'usage')
  }

  for (const args of [['up'], ['down'], ['status'], ['drift'], ['adopt', '--from-user-version']]) {
    const u = await shim([...args, '--dsn', dsn])
    assert.equal(u.code, 2, u.stdout)
    assert.equal(JSON.parse(u.stdout).error.message, 'missing required flag: one of --dir or --stdin')
  }

  const fresh = path.join(base, 'fresh', 'db')
  for (const [bad, want] of [
    ['{', 'parse migrations from stdin: '],
    [Buffer.from('["\xff"]', 'latin1'), 'parse migrations from stdin: '],
    ['{}', 'migrations on stdin must be a JSON array'],
    ['[1]', 'migrations on stdin: [0] must be an object'],
    ['[{"version":"1","name":"a","up":"x"}]', 'migrations on stdin: [0]: give exactly one of "down" and "down_b64"'],
    ['[{"version":"1","name":"a","up":"x","down_b64":"!"}]', 'migrations on stdin: [0]: "down_b64" is not valid base64 (standard alphabet, padded)'],
    ['[{"version":"1","name":"a","up":"x","down":"y","z":1}]', 'migrations on stdin: [0]: unknown field "z"'],
    // As serde_json: a leading BOM and a lone surrogate escape are refused.
    [Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from('[{"version":"1","name":"a","up":"x","down":"y"}]')]), 'parse migrations from stdin: '],
    ['[{"version":"1","name":"a","up":"SELECT 1; -- \\ud800","down":"y"}]', 'parse migrations from stdin: lone surrogate']
  ]) {
    const f = await shim(['up', '--dsn', fresh, '--stdin'], bad)
    assert.equal(f.code, 1, f.stdout)
    const out = JSON.parse(f.stdout)
    assert.equal(out.error.category, 'migrations_dir')
    assert.ok(out.error.message.startsWith(want), out.error.message)
    assert.deepEqual(out.applied, [])
    assert.equal(fs.existsSync(fresh), false)
  }
})

test('the shim adopts migrations from --stdin as peng-migrate does', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const dir = path.join(base, 'm')
  const migs = [
    { version: '1', name: 'a', up: 'CREATE TABLE a (x);\n', down: 'DROP TABLE a;\n' },
    { version: '2', name: 'b', up: 'CREATE TABLE b (x);\n', down: 'DROP TABLE b;\n' }
  ]
  writeMigrations(dir, migs)
  const input = JSON.stringify(migs)
  // An existing database with nothing recorded: up with no migrations creates it.
  assert.equal((await shim(['up', '--dsn', dsn, '--stdin'], '[]')).code, 0)

  const r = await shim(['adopt', '--dsn', dsn, '--stdin', '--through', '1'], input)
  assert.equal(r.code, 0, r.stdout + r.stderr)
  assert.deepEqual(JSON.parse(r.stdout).adopted, [{ version: '1', name: 'a' }])
  const status = JSON.parse((await shim(['status', '--dsn', dsn, '--dir', dir])).stdout)
  assert.deepEqual(status.migrations.map(m => [m.version, m.applied]), [['1', true], ['2', false]], JSON.stringify(status))

  // Bad input fails the operation before the database is opened.
  const fresh = path.join(base, 'fresh', 'db')
  const f = await shim(['adopt', '--dsn', fresh, '--stdin', '--through', '1'], '{')
  assert.equal(f.code, 1, f.stdout)
  const out = JSON.parse(f.stdout)
  assert.equal(out.error.category, 'migrations_dir')
  assert.deepEqual(out.adopted, [])
  assert.equal(fs.existsSync(fresh), false)

  // As peng-migrate: adopt refuses an order on stdin as it does an order
  // file, rather than dropping it and going by version order.
  // It gets that far only with something to adopt: with user_version 0,
  // --from-user-version succeeds without looking at the order.
  const ordered = path.join(base, 'ordered')
  assert.equal((await shim(['up', '--dsn', ordered, '--stdin'], '[]')).code, 0)
  const noop = await shim(['adopt', '--dsn', ordered, '--stdin', '--from-user-version'], JSON.stringify({ migrations: migs, order: 'x\n' }))
  assert.equal(noop.code, 0, noop.stdout + noop.stderr)
  assert.deepEqual(JSON.parse(noop.stdout).adopted, [])
  const hows = [['--through', '1']]
  if (DatabaseSync) {
    const db = new DatabaseSync(ordered)
    db.exec('PRAGMA user_version = 1;')
    db.close()
    hows.push(['--from-user-version'])
  }
  for (const how of hows) {
    for (const order of ['', `1_a sha256:${'0'.repeat(64)}\n`]) {
      const o = await shim(['adopt', '--dsn', ordered, '--stdin', ...how], JSON.stringify({ migrations: migs, order }))
      assert.equal(o.code, 2, o.stdout + o.stderr)
      const e = JSON.parse(o.stdout)
      assert.equal(e.error.category, 'usage')
      assert.ok(e.error.message.includes('a migration order file is not supported yet'), e.error.message)
      assert.deepEqual(e.adopted, [])
    }
    const bad = await shim(['adopt', '--dsn', ordered, '--stdin', ...how], JSON.stringify({ migrations: migs, order: 'x\n' }))
    assert.equal(bad.code, 1, bad.stdout)
    assert.equal(JSON.parse(bad.stdout).error.category, 'migration_order')
    assert.deepEqual(JSON.parse(bad.stdout).adopted, [])
  }
  const after = JSON.parse((await shim(['status', '--dsn', ordered, '--dir', dir])).stdout)
  assert.deepEqual(after.migrations.map(m => m.applied), [false, false], JSON.stringify(after))

  // As peng-migrate: a bad command line is a usage error, checked before
  // stdin is read, so bad stdin does not change it.
  for (const [args, want] of [
    [[], 'adopt: give --from-user-version or --through <version>'],
    [['--through', '1', '--from-user-version'], 'adopt: --from-user-version and --through cannot be used together'],
    [['--through', 'abc'], 'adopt: --through must be a migration version (one or more ASCII digits), not "abc"'],
    [['--through', '1', '--lock-timeout-ms', '99999999999999999999'], '--lock-timeout-ms must be a non-negative integer']
  ]) {
    const u = await shim(['adopt', '--dsn', fresh, '--stdin', ...args], '{')
    assert.equal(u.code, 2, u.stdout)
    const e = JSON.parse(u.stdout)
    assert.equal(e.error.category, 'usage')
    assert.equal(e.error.message, want)
    assert.equal(e.adopted, undefined)
  }
})
