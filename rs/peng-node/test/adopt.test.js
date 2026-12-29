// adopt (contract 5.11): a database another runner built, then up.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const { peng, tmpdir, ok, failed, simple, versions } = require('./helpers')

// node:sqlite builds the "other runner's" database (Node 22.5 and later).
let DatabaseSync
try {
  ({ DatabaseSync } = require('node:sqlite'))
} catch {}

const migrations = ['0001', '0002', '0003'].map(v => simple(v))

test('adopt from user_version, then up applies only the rest', { skip: !DatabaseSync && 'no node:sqlite' }, async t => {
  const root = tmpdir(t)
  const dsn = `sqlite:${path.join(root, 'db', 'app.db')}`

  // A missing file: a no-op that creates nothing.
  let r = ok(await peng.adopt({ dsn, migrations, fromUserVersion: true }))
  assert.equal(r.command, 'adopt')
  assert.deepEqual(r.adopted, [])
  assert.equal(fs.existsSync(path.join(root, 'db')), false)

  fs.mkdirSync(path.join(root, 'db'))
  const db = new DatabaseSync(path.join(root, 'db', 'app.db'))
  db.exec('CREATE TABLE t0001 (id INTEGER PRIMARY KEY); CREATE TABLE t0002 (id INTEGER PRIMARY KEY); PRAGMA user_version = 2;')
  db.close()

  r = ok(await peng.adopt({ dsn, migrations, fromUserVersion: true, lockTimeoutMs: 5000 }))
  assert.deepEqual(r.adopted, [{ version: '0001', name: 'm' }, { version: '0002', name: 'm' }])
  // A rerun is a no-op.
  assert.deepEqual(ok(await peng.adopt({ dsn, migrations, through: '0003' })).adopted, [])
  assert.deepEqual(versions(ok(await peng.up({ dsn, migrations })).applied), ['0003'])
})

test('adopt refusals resolve with usage', async t => {
  const root = tmpdir(t)
  const file = path.join(root, 'app.db')
  // Any non-empty database file: the version checks run before it is read.
  await peng.up({ dsn: `sqlite:${file}`, migrations: [] })
  for (const [through, message] of [
    ['4', 'peng/sqlite: adopt: no migration has version 4'],
    ['0004', 'peng/sqlite: adopt: no migration has version 0004'],
    ['x', 'peng/sqlite: adopt: through "x" is not a migration version (one or more ASCII digits)']
  ]) {
    const r = failed(await peng.adopt({ dsn: `sqlite:${file}`, migrations, through }), 'usage')
    assert.deepEqual(r.adopted, [])
    assert.equal(r.error.message, message)
  }
})

test('adopt through a timestamp version, then up applies the rest', { skip: !DatabaseSync && 'no node:sqlite' }, async t => {
  const root = tmpdir(t)
  const file = path.join(root, 'app.db')
  const dsn = `sqlite:${file}`
  const stamped = ['20260101120000', '20260102120000', '20260103120000'].map(v => simple(v))
  const db = new DatabaseSync(file)
  db.exec('CREATE TABLE t20260101120000 (id INTEGER PRIMARY KEY); CREATE TABLE t20260102120000 (id INTEGER PRIMARY KEY);')
  db.close()
  const r = ok(await peng.adopt({ dsn, migrations: stamped, through: '20260102120000' }))
  assert.deepEqual(versions(r.adopted), ['20260101120000', '20260102120000'])
  assert.deepEqual(versions(ok(await peng.up({ dsn, migrations: stamped })).applied), ['20260103120000'])
})

test('adopt refuses an order only when it has something to adopt', { skip: !DatabaseSync && 'no node:sqlite' }, async t => {
  const root = tmpdir(t)
  const line = `0001_m sha256:${'0'.repeat(64)}\n`
  // The no-op steps come first: there an order, even a malformed one, is
  // not looked at.
  const missing = path.join(root, 'missing', 'app.db')
  for (const order of ['', line, 'x\n']) {
    for (const how of [{ fromUserVersion: true }, { through: '0002' }]) {
      const r = ok(await peng.adopt({ dsn: `sqlite:${missing}`, migrations, order, ...how }))
      assert.deepEqual(r.adopted, [])
    }
  }
  assert.equal(fs.existsSync(path.dirname(missing)), false)
  const empty = path.join(root, 'empty.db')
  fs.writeFileSync(empty, '')
  assert.deepEqual(ok(await peng.adopt({ dsn: `sqlite:${empty}`, migrations, order: 'x\n', through: '0002' })).adopted, [])
  const zero = path.join(root, 'zero.db')
  let db = new DatabaseSync(zero)
  db.exec('CREATE TABLE t0001 (id INTEGER PRIMARY KEY);')
  db.close()
  assert.deepEqual(ok(await peng.adopt({ dsn: `sqlite:${zero}`, migrations, order: 'x\n', fromUserVersion: true })).adopted, [])
  const managed = path.join(root, 'managed.db')
  ok(await peng.up({ dsn: `sqlite:${managed}`, migrations }))
  assert.deepEqual(ok(await peng.adopt({ dsn: `sqlite:${managed}`, migrations, order: 'x\n', through: '0002' })).adopted, [])

  // A database with something to adopt: refused, and left as it was.
  const built = path.join(root, 'built.db')
  db = new DatabaseSync(built)
  db.exec('CREATE TABLE t0001 (id INTEGER PRIMARY KEY); CREATE TABLE t0002 (id INTEGER PRIMARY KEY); PRAGMA user_version = 2;')
  db.close()
  const before = fs.readFileSync(built)
  for (const how of [{ fromUserVersion: true }, { through: '0002' }]) {
    for (const order of ['', line]) {
      const r = failed(await peng.adopt({ dsn: `sqlite:${built}`, migrations, order, ...how }), 'usage')
      assert.equal(r.error.message, 'peng/sqlite: adopt: a migration order file is not supported yet; adopt the database before running `peng order init`')
      assert.deepEqual(r.adopted, [])
    }
    const r = failed(await peng.adopt({ dsn: `sqlite:${built}`, migrations, order: 'x\n', ...how }), 'migration_order')
    assert.deepEqual(r.adopted, [])
  }
  assert.deepEqual(fs.readFileSync(built), before)
})

test('adopt misuse rejects with a TypeError', async t => {
  const dsn = `sqlite:${path.join(tmpdir(t), 'app.db')}`
  for (const extra of [
    {},
    { fromUserVersion: true, through: '1' },
    { fromUserVersion: false },
    { fromUserVersion: 1 },
    { through: 1 },
    { through: 3 },
    { through: NaN },
    { through: {} }
  ]) {
    await assert.rejects(peng.adopt({ dsn, migrations, ...extra }), TypeError, JSON.stringify(extra))
  }
  await assert.rejects(peng.adopt({ dsn, migrations, through: '1' }, null), TypeError)
})
