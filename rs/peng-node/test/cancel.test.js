// AbortSignal cancellation, lock waits against another process, and the
// JavaScript thread staying free while an operation runs.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const {
  peng, tmpdir, ok, failed, simple, ENDLESS_INSERT, delay, versions, holdLock
} = require('./helpers')

// Tests whose statement or lock wait never ends unless cancelled: a
// cancellation that is lost fails them here instead of hanging the run.
const ENDLESS_LIMIT_MS = 30000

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

test('aborting a lock wait held by another process', { timeout: ENDLESS_LIMIT_MS }, async t => {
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
    // Abort only once migration 1 has committed and the endless body is
    // running. A fixed delay raced migration 1 on slow CI runners, and
    // polling status raced too: once the endless insert spills SQLite's
    // cache, the writer holds the file exclusively and status is busy. The
    // migration_started event for version 2 comes after 1 committed.
    let started
    const bodyStarted = new Promise(resolve => { started = resolve })
    const pending = peng.up({
      dsn,
      migrations: [simple('1'), slow],
      onProgress: e => { if (e.event === 'migration_started' && e.version === '2') started() }
    }, ac.signal)
    let waitTimer
    const timeout = new Promise((resolve, reject) => {
      waitTimer = setTimeout(() => reject(new Error('migration 2 never started')), 20000)
    })
    const endedEarly = pending.then(res => { throw new Error(`up ended early: ${JSON.stringify(res)}`) })
    endedEarly.catch(() => {}) // only the race below reports it
    try {
      await Promise.race([bodyStarted, timeout, endedEarly])
    } finally {
      clearTimeout(waitTimer)
    }
    await delay(200)
    ac.abort()
    r = await pending
  } finally {
    // Even when the wait fails: an endless up would run until the job's
    // limit, and a live interval would keep the run alive.
    ac.abort()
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

test('aborting mid-statement rolls the migration back', { timeout: ENDLESS_LIMIT_MS }, async t => {
  await abortMidStatement(t, '')
})

test('aborting an FK-off migration mid-statement leaves foreign keys on', { timeout: ENDLESS_LIMIT_MS }, async t => {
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

test('a malformed signal rejects before any work starts', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  let added = 0
  const shapes = [
    null,
    { aborted: false, addEventListener () { added++ } },
    { aborted: false, removeEventListener () {} },
    { aborted: 'no', addEventListener () {}, removeEventListener () {} },
    { addEventListener () {}, removeEventListener () {} }
  ]
  for (const signal of shapes) {
    for (const fn of ['up', 'down']) {
      await assert.rejects(peng[fn]({ dsn, migrations: [simple('1')] }, signal), TypeError,
        `${fn} with ${JSON.stringify(signal)}`)
    }
  }
  assert.equal(added, 0, 'no listener may be added for a rejected signal')
  assert.equal(fs.existsSync(dsn), false, 'a rejected call must not touch the database')
  // A complete look-alike is accepted, and a listener method that throws
  // after the work started does not turn the result into a rejection.
  const lookAlike = {
    aborted: false,
    addEventListener () {},
    removeEventListener () { throw new Error('remove failed') }
  }
  const r = ok(await peng.up({ dsn, migrations: [simple('1')] }, lookAlike))
  assert.deepEqual(versions(r.applied), ['1'])
})

test('an abort hidden from listeners by stopImmediatePropagation still cancels', { timeout: ENDLESS_LIMIT_MS }, async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const ac = new AbortController()
  // Registered first, so it runs before the add-on's listener and hides it.
  ac.signal.addEventListener('abort', e => e.stopImmediatePropagation())
  const slow = { version: '1', name: 'slow', up: ENDLESS_INSERT, down: 'DROP TABLE slow;\n' }
  const pending = peng.up({ dsn, migrations: [slow] }, ac.signal)
  await delay(200)
  ac.abort()
  const r = failed(await pending, 'cancelled')
  assert.deepEqual(r.applied, [])

  // The same for a lock wait.
  const held = path.join(base, 'held')
  await holdLock(t, held)
  const ac2 = new AbortController()
  ac2.signal.addEventListener('abort', e => e.stopImmediatePropagation())
  const waiting = peng.up({ dsn: held, migrations: [simple('1')] }, ac2.signal)
  await delay(150)
  ac2.abort()
  const w = failed(await waiting, 'lock')
  assert.equal(w.error.cancelled, true)
})
