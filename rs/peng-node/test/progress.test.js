// onProgress (contract 1.1, issue #11): the events `peng-migrate up
// --progress` writes, delivered on the JavaScript thread before the
// promise settles.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const path = require('node:path')

const { peng, tmpdir, ok, failed, simple, versions } = require('./helpers')

test('onProgress receives every up event in order, before the result', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  const events = []
  let settled = false
  const r = ok(await peng.up({
    dsn,
    migrations: [simple('1', 'a'), simple('2', 'b')],
    lockTimeoutMs: 2000,
    onProgress: e => {
      assert.equal(settled, false, 'an event arrived after the promise settled')
      events.push(e)
    }
  }).finally(() => { settled = true }))
  assert.deepEqual(versions(r.applied), ['1', '2'])
  assert.deepEqual(events.map(e => e.event), [
    'lock_wait', 'lock_acquired',
    'migration_started', 'migration_applied',
    'migration_started', 'migration_applied'
  ])
  assert.deepEqual(events[0], { event: 'lock_wait', timeout_ms: 2000 })
  assert.deepEqual(events[1], { event: 'lock_acquired' })
  assert.deepEqual(events[2], { event: 'migration_started', version: '1', name: 'a' })
  assert.deepEqual(events[4], { event: 'migration_started', version: '2', name: 'b' })
  for (const [i, version, name] of [[3, '1', 'a'], [5, '2', 'b']]) {
    const { duration_ms: ms, ...rest } = events[i]
    assert.deepEqual(rest, { event: 'migration_applied', version, name })
    assert.ok(Number.isInteger(ms) && ms >= 0, String(ms))
  }

  // Nothing pending: the lock events only; no timeout is null.
  const again = []
  ok(await peng.up({ dsn, migrations: [simple('1', 'a')], onProgress: e => again.push(e) }))
  assert.deepEqual(again, [{ event: 'lock_wait', timeout_ms: null }, { event: 'lock_acquired' }])
})

test('a throwing or rejecting onProgress does not change the run', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  let calls = 0
  const r = ok(await peng.up({
    dsn,
    migrations: [simple('1'), simple('2')],
    onProgress: () => { calls++; throw new Error('boom') }
  }))
  assert.deepEqual(versions(r.applied), ['1', '2'])
  assert.equal(calls, 6)
  let unhandled = 0
  const onUnhandled = () => { unhandled++ }
  process.on('unhandledRejection', onUnhandled)
  t.after(() => process.off('unhandledRejection', onUnhandled))
  const r2 = ok(await peng.up({
    dsn,
    migrations: [simple('1'), simple('2'), simple('3')],
    onProgress: async () => { throw new Error('async boom') }
  }))
  assert.deepEqual(versions(r2.applied), ['3'])
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(unhandled, 0)
})

test('a failing migration is started but not applied', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  const events = []
  const bad = { version: '2', name: 'b', up: 'CREATE TABLE t1 (x);\n', down: 'SELECT 1;\n' }
  const r = failed(await peng.up({
    dsn, migrations: [simple('1'), bad], onProgress: e => events.push(e)
  }), 'sql')
  assert.deepEqual(versions(r.applied), ['1'])
  assert.deepEqual(events.slice(-1), [{ event: 'migration_started', version: '2', name: 'b' }])
  assert.equal(events.filter(e => e.event === 'migration_applied').length, 1)
})

test('onProgress works with a signal, and must be a function', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  const events = []
  ok(await peng.up({ dsn, migrations: [simple('1')], onProgress: e => events.push(e) },
    new AbortController().signal))
  assert.equal(events.length, 4)
  for (const bad of [1, 'x', null, {}]) {
    await assert.rejects(peng.up({ dsn, migrations: [simple('1')], onProgress: bad }),
      { name: 'TypeError', message: 'options.onProgress must be a function' })
  }
  // undefined is absent.
  ok(await peng.up({ dsn, migrations: [simple('1')], onProgress: undefined }))
})

test('atomic: every migration_applied follows the one commit; a failed run emits none', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const kinds = ev => ev.filter(e => e.event.startsWith('migration_')).map(e => `${e.event} ${e.version}`)
  const boom = { version: '2', name: 'boom', up: 'SELECT * FROM missing;\n', down: 'SELECT 1;\n' }
  let ev = []
  failed(await peng.up({ dsn, migrations: [simple('1'), boom], atomic: true, onProgress: e => ev.push(e) }), 'sql')
  assert.deepEqual(kinds(ev), ['migration_started 1', 'migration_started 2'])
  ev = []
  ok(await peng.up({ dsn, migrations: [simple('1'), simple('2')], atomic: true, onProgress: e => ev.push(e) }))
  assert.deepEqual(kinds(ev), ['migration_started 1', 'migration_started 2', 'migration_applied 1', 'migration_applied 2'])
})
