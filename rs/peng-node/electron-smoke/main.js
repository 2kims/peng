// Electron smoke test for peng-node (main process only, no window).
// Loads the add-on, applies the bundled migrations to a temporary database
// with `up`, checks the bundled SQLite version, runs PRAGMA integrity_check
// and quick_check through a `status` call (the DSN's `_pragma` parameters
// run on the engine's connection; an error fails the call, but the rows
// they return are ignored, as Go's driver ignores them) and checks that
// `drift` is clean. A corrupt database is therefore caught by the
// separate `sqlite3 <db> 'PRAGMA integrity_check'` step in README.md.
// Exits 0 on success, 1 on failure.
//
// Environment:
//   PENG_NODE_PACKAGE  the rs/peng-node directory (default: ..)
//   PENG_NODE_NATIVE   the native library index.js loads (optional)
//   SMOKE_DB           database path to use (default: a new temp directory)
'use strict'

const { app } = require('electron')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const PREFIX = '[peng-smoke]'

// The bundle ships exactly these migrations. Fixed here, not derived from
// the directory, so a packaging error that ships fewer (or none) fails.
const EXPECTED = ['001', '002', '003']

// The migrations ship with the app: read them into memory as
// { version, name, up, down } with Buffer bodies, as an app would bundle
// them.
function bundledMigrations () {
  const dir = path.join(__dirname, 'migrations')
  const byKey = new Map()
  for (const file of fs.readdirSync(dir).sort()) {
    const m = /^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$/.exec(file)
    if (!m) continue
    const key = `${m[1]}_${m[2]}`
    if (!byKey.has(key)) byKey.set(key, { version: m[1], name: m[2] })
    byKey.get(key)[m[3]] = fs.readFileSync(path.join(dir, file))
  }
  return [...byKey.values()]
}

function check (cond, what, detail) {
  if (!cond) throw new Error(`${what}${detail === undefined ? '' : ': ' + JSON.stringify(detail)}`)
  console.log(`${PREFIX} ok: ${what}`)
}

async function smoke () {
  const pkg = path.resolve(process.env.PENG_NODE_PACKAGE || path.join(__dirname, '..'))
  const peng = require(pkg)
  console.log(`${PREFIX} electron ${process.versions.electron}, node ${process.versions.node}, ` +
    `modules ABI ${process.versions.modules}, napi ${process.versions.napi}, ${process.platform}-${process.arch}`)

  const info = peng.engineInfo()
  console.log(`${PREFIX} engine ${info.version}, sqlite ${info.sqliteVersion}`)
  check(info.sqliteVersion === '3.54.1', 'engineInfo().sqliteVersion is 3.54.1', info.sqliteVersion)

  const db = process.env.SMOKE_DB ||
    path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'peng-electron-')), 'app.db')
  console.log(`${PREFIX} database ${db}`)
  const migrations = bundledMigrations()
  check(migrations.length === EXPECTED.length && migrations.every(m => m.up && m.down),
    `the bundle holds ${EXPECTED.length} complete migrations`, migrations.map(m => m.version))
  const o = { dsn: db, migrations }

  const up = await peng.up(o)
  console.log(`${PREFIX} up: ${JSON.stringify(up)}`)
  check(up.ok === true, 'up succeeded', up.error)
  check(up.applied.length === EXPECTED.length &&
    JSON.stringify(up.applied.map(m => m.version)) === JSON.stringify(EXPECTED),
    `up applied the ${EXPECTED.length} bundled migrations`, up.applied)

  const checked = { ...o, dsn: `file:${db}?_pragma=integrity_check(1)&_pragma=quick_check(1)` }
  const status = await peng.status(checked)
  console.log(`${PREFIX} status: ${JSON.stringify(status)}`)
  check(status.ok === true, 'status with PRAGMA integrity_check and quick_check succeeded', status.error)
  check(status.migrations.length === EXPECTED.length &&
    status.migrations.every(m => m.applied && m.applied_checksum === m.current_checksum),
    'status reports every migration applied with its checksum', status.migrations)

  const drift = await peng.drift(o)
  console.log(`${PREFIX} drift: ${JSON.stringify(drift)}`)
  check(drift.ok === true && drift.count === 0, 'drift reports no issues', drift)

  const again = await peng.up(o)
  check(again.ok === true && again.applied.length === 0, 'a second up applies nothing', again)
}

app.whenReady().then(smoke).then(() => {
  console.log(`${PREFIX} PASS`)
  app.exit(0)
}, err => {
  console.error(`${PREFIX} FAIL: ${err && err.stack ? err.stack : err}`)
  app.exit(1)
})
