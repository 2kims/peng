// AbortSignal cancellation, lock waits against another process, and the
// JavaScript thread staying free while an operation runs.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const { spawn } = require('node:child_process')
const fs = require('node:fs')
const path = require('node:path')

const {
  peng, tmpdir, ok, failed, simple, ENDLESS_INSERT, delay, versions
} = require('./helpers')

test('an already aborted signal cancels before anything is touched', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const signal = AbortSignal.abort()
  const up = failed(await peng.up({ dsn, migrations: [simple('1')] }, signal), 'lock')
  assert.equal(up.error.cancelled, true)
  assert.deepEqual(up.applied, [])
  assert.equal(fs.existsSync(dsn), false, 'the database must not be created')
  const down = failed(await peng.down({ dsn, migrations: [simple('1')] }, signal), 'lock')
  assert.equal(down.error.cancelled, true)
  assert.equal(down.reverted, null)
  // A signal that never aborts changes nothing.
  const r = ok(await peng.up({ dsn, migrations: [simple('1')] }, new AbortController().signal))
  assert.deepEqual(versions(r.applied), ['1'])
  assert.deepEqual(ok(await peng.down({ dsn, migrations: [simple('1')] }, new AbortController().signal)).reverted,
    { version: '1', name: 'm' })
})

// Starts test/hold-lock.js on `dsn` and waits until it holds the lock: a
// probe `up` with no migrations and a 1 ms lock timeout fails with `lock`
// (a zero timeout fails without trying, like an expired Go context).
async function holdLock (t, dsn) {
  const child = spawn(process.execPath, [path.join(__dirname, 'hold-lock.js'), dsn], {
    stdio: ['ignore', 'pipe', 'inherit']
  })
  const exited = new Promise(resolve => child.once('exit', resolve))
  t.after(async () => {
    child.kill('SIGKILL')
    await exited
  })
  const deadline = Date.now() + 20000
  for (;;) {
    const probe = await peng.up({ dsn, migrations: [], lockTimeoutMs: 1 })
    if (!probe.ok && probe.error.category === 'lock') return child
    assert.ok(probe.ok, JSON.stringify(probe))
    assert.equal(child.exitCode, null, 'the lock holder exited early')
    assert.ok(Date.now() < deadline, 'the lock holder never took the lock')
    await delay(25)
  }
}

test('aborting a lock wait held by another process', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  await holdLock(t, dsn)

  // A bounded wait times out without `cancelled`.
  const timedOut = failed(await peng.up({ dsn, migrations: [simple('1')], lockTimeoutMs: 100 }), 'lock')
  assert.notEqual(timedOut.error.cancelled, true)

  // An unbounded wait ends when the signal aborts.
  const ac = new AbortController()
  const started = Date.now()
  const pending = peng.up({ dsn, migrations: [simple('1')] }, ac.signal)
  await delay(200)
  ac.abort()
  const r = failed(await pending, 'lock')
  assert.equal(r.error.cancelled, true)
  assert.deepEqual(r.applied, [])
  assert.ok(Date.now() - started < 5000, 'the wait did not stop promptly')

  const d = new AbortController()
  setTimeout(() => d.abort(), 100)
  const down = failed(await peng.down({ dsn, migrations: [simple('1')] }, d.signal), 'lock')
  assert.equal(down.error.cancelled, true)

  // Status and drift never wait for the lock.
  ok(await peng.status({ dsn, migrations: [simple('1')] }))
  ok(await peng.drift({ dsn, migrations: [simple('1')] }))
})

// Runs `up` with a body that never ends, aborts it mid-statement and
// checks that nothing of it stayed.
async function abortMidStatement (t, firstLine) {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const slow = { version: '2', name: 'slow', up: firstLine + ENDLESS_INSERT, down: 'DROP TABLE slow;\n' }
  const ac = new AbortController()
  let ticks = 0
  const timer = setInterval(() => { ticks++ }, 10)
  let r
  try {
    const pending = peng.up({ dsn, migrations: [simple('1'), slow] }, ac.signal)
    await delay(400)
    ac.abort()
    r = await pending
  } finally {
    // Even when up rejects: a live interval would keep the run alive.
    clearInterval(timer)
  }
  // The JavaScript thread kept running while SQLite worked.
  assert.ok(ticks >= 10, `only ${ticks} timer ticks while up ran`)
  failed(r, 'cancelled')
  assert.deepEqual(versions(r.applied), ['1'])

  // No partial migration: version 2 is pending and its table is gone, so a
  // body creating the same table applies.
  const st = ok(await peng.status({ dsn, migrations: [simple('1'), slow] }))
  assert.deepEqual(st.migrations.map(m => m.applied), [true, false])
  const fast = { ...slow, up: 'CREATE TABLE slow (x INTEGER);\n' }
  assert.deepEqual(versions(ok(await peng.up({ dsn, migrations: [simple('1'), fast] })).applied), ['2'])
  return dsn
}

test('aborting mid-statement rolls the migration back', async t => {
  await abortMidStatement(t, '')
})

test('aborting an FK-off migration mid-statement leaves foreign keys on', async t => {
  const dsn = await abortMidStatement(t, '-- peng:foreign_keys off\n')
  // Foreign keys are enforced on the next connection.
  const fk = {
    version: '3',
    name: 'fk',
    up: 'CREATE TABLE parent (id INTEGER PRIMARY KEY);\n' +
      'CREATE TABLE child (p INTEGER REFERENCES parent (id));\n' +
      'INSERT INTO child VALUES (42);\n',
    down: 'DROP TABLE child; DROP TABLE parent;\n'
  }
  const fast = { version: '2', name: 'slow', up: 'CREATE TABLE slow (x INTEGER);\n', down: 'DROP TABLE slow;\n' }
  const r = failed(await peng.up({ dsn, migrations: [simple('1'), fast, fk] }), 'sql')
  assert.equal(r.error.sqlite_code, 'SQLITE_CONSTRAINT_FOREIGNKEY')
})

test('aborting after completion changes nothing', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const ac = new AbortController()
  const r = ok(await peng.up({ dsn, migrations: [simple('1')] }, ac.signal))
  ac.abort()
  assert.deepEqual(versions(r.applied), ['1'])
  assert.deepEqual(ok(await peng.status({ dsn, migrations: [simple('1')] })).migrations.map(m => m.applied), [true])
})
