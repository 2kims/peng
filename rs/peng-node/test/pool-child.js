// Not a test: run by concurrency.test.js with UV_THREADPOOL_SIZE=2 while
// another process holds the lock on <dsn>. Starts four `up` calls that wait
// for that lock, then times `status` and `drift`: lock waits must not take
// the libuv pool. Prints one JSON line. Usage: node pool-child.js <dsn>
'use strict'

const peng = require('..')

const STATUS_LIMIT_MS = 10000

async function main () {
  const dsn = process.argv[2]
  const migrations = [{ version: '1', name: 'm', up: 'CREATE TABLE t (x);\n', down: 'DROP TABLE t;\n' }]
  const ac = new AbortController()
  const waits = Array.from({ length: 4 }, () => peng.up({ dsn, migrations }, ac.signal))
  // Let the four calls reach their lock waits.
  await new Promise(resolve => setTimeout(resolve, 300))
  const started = Date.now()
  let timer
  const limit = new Promise(resolve => { timer = setTimeout(() => resolve('timeout'), STATUS_LIMIT_MS) })
  const reads = Promise.all([peng.status({ dsn, migrations }), peng.drift({ dsn, migrations })])
  const outcome = await Promise.race([reads, limit])
  clearTimeout(timer)
  const elapsedMs = Date.now() - started
  ac.abort()
  const ups = await Promise.all(waits)
  const out = {
    pool: process.env.UV_THREADPOOL_SIZE,
    elapsedMs,
    readsTimedOut: outcome === 'timeout',
    status: outcome === 'timeout' ? null : outcome[0],
    drift: outcome === 'timeout' ? null : outcome[1],
    ups: ups.map(u => ({ ok: u.ok, category: u.error && u.error.category, cancelled: u.error && u.error.cancelled }))
  }
  process.stdout.write(JSON.stringify(out) + '\n')
}

main().catch(e => {
  process.stderr.write(String(e && e.stack ? e.stack : e) + '\n')
  process.exitCode = 1
})
