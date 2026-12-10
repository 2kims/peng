// Two operations on one database from one process serialize through the
// cross-process file lock.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const path = require('node:path')

const { peng, tmpdir, ok, simple, versions } = require('./helpers')

// Takes long enough (a bounded recursive CTE) that concurrent runs overlap.
function busy (version) {
  return {
    version,
    name: 'busy',
    up: `CREATE TABLE b${version} (x INTEGER);\n` +
      `INSERT INTO b${version} WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c LIMIT 200000) SELECT x FROM c;\n`,
    down: `DROP TABLE b${version};\n`
  }
}

test('Promise.all of two up calls applies each migration exactly once', async t => {
  const base = tmpdir(t)
  const o = { dsn: path.join(base, 'db'), migrations: [busy('1'), busy('2'), busy('3')] }
  const [a, b] = await Promise.all([peng.up(o), peng.up(o)])
  ok(a)
  ok(b)
  const all = [...versions(a.applied), ...versions(b.applied)].sort()
  assert.deepEqual(all, ['1', '2', '3'])
  // One took the lock first and applied everything; the other found
  // nothing pending.
  assert.deepEqual([a.applied.length, b.applied.length].sort(), [0, 3])
  const st = ok(await peng.status(o))
  assert.deepEqual(st.migrations.map(m => m.applied), [true, true, true])
})

test('many concurrent up and down calls stay consistent', async t => {
  const base = tmpdir(t)
  const list = [simple('1'), busy('2'), simple('3'), busy('4')]
  const o = { dsn: path.join(base, 'db'), migrations: list }
  const results = await Promise.all(Array.from({ length: 6 }, () => peng.up(o)))
  results.forEach(ok)
  const applied = results.flatMap(r => versions(r.applied)).sort()
  assert.deepEqual(applied, ['1', '2', '3', '4'])

  const downs = await Promise.all([peng.down(o), peng.down(o), peng.status(o), peng.drift(o)])
  downs.forEach(ok)
  const reverted = downs.slice(0, 2).map(r => r.reverted.version).sort()
  assert.deepEqual(reverted, ['3', '4'])
  const st = ok(await peng.status(o))
  assert.deepEqual(st.migrations.map(m => m.applied), [true, true, false, false])
})
