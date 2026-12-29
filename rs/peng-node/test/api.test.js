// Every exported function, its results against the CLI schema, misuse
// errors, and Buffer versus string bodies.
'use strict'

const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

const {
  peng, defer, tmpdir, writeMigrations, valid, ok, failed, sha256, simple, versions
} = require('./helpers')

test('engineInfo reports the bundled SQLite', () => {
  const info = peng.engineInfo()
  assert.equal(info.sqliteVersion, '3.54.1')
  assert.match(info.version, /^\d+\.\d+\.\d+/)
  assert.ok(Array.isArray(info.compileOptions) && info.compileOptions.length > 0)
  assert.ok(info.compileOptions.every(o => typeof o === 'string'))
  assert.ok(info.compileOptions.includes('OMIT_LOAD_EXTENSION'), info.compileOptions.join(' '))
})

test('normalizeDsn resolves against baseDir and is idempotent', t => {
  const base = tmpdir(t)
  const r = ok(peng.normalizeDsn('sqlite:app.db', base))
  assert.equal(r.command, 'normalize-dsn')
  assert.equal(r.dsn,
    // As Go's filepath.ToSlash: forward slashes on Windows too.
    `file:${base.replaceAll(path.sep, '/')}/app.db?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate`)
  assert.equal(ok(peng.normalizeDsn(r.dsn)).dsn, r.dsn)
  assert.equal(ok(peng.normalizeDsn(r.dsn, undefined)).dsn, r.dsn)
})

test('normalizeDsn failures resolve as ok: false', () => {
  const r = failed(peng.normalizeDsn('   '), 'dsn_invalid')
  assert.equal(r.error.message, 'peng/sqlite: empty DSN')
  failed(peng.normalizeDsn(':memory:'), 'dsn_invalid')
})

test('validate accepts strings and Buffers alike', () => {
  for (const body of ['CREATE TABLE t (x);\n', Buffer.from('CREATE TABLE t (x);\n')]) {
    const r = ok(peng.validate('1_a.up.sql', body))
    assert.deepEqual(Object.keys(r).sort(), ['command', 'ok', 'schema'])
    assert.equal(r.command, 'validate')
  }
  for (const body of ['SELECT 1;\nBEGIN;\n', Buffer.from('SELECT 1;\nBEGIN;\n')]) {
    const r = failed(peng.validate('m/2_b.up.sql', body), 'validation')
    assert.equal(r.error.file, 'm/2_b.up.sql')
    assert.equal(r.error.line, 2)
    assert.equal(r.error.what, 'BEGIN')
    assert.equal(r.error.message,
      'm/2_b.up.sql:2: BEGIN is not allowed in a migration: peng runs every migration in its own ' +
      'transaction (with its bookkeeping row); remove the transaction control')
  }
  // A Uint8Array view is taken byte-exact too.
  ok(peng.validate('x', new Uint8Array(Buffer.from('SELECT 1;'))))
})

test('validate reads Buffer bytes exactly (a BOM inside a word is part of it)', () => {
  // EF BB BF before BEGIN is whitespace at a token boundary: rejected.
  const bom = Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from('BEGIN;')])
  failed(peng.validate('b', bom), 'validation')
  // Invalid UTF-8 inside a comment does not matter.
  ok(peng.validate('b', Buffer.concat([Buffer.from('-- '), Buffer.from([0xff, 0xfe]), Buffer.from('\nSELECT 1;')])))
})

test('vector answers the stdio protocol in process', () => {
  assert.deepEqual(peng.vector({ id: 'a1', kind: 'checksum', input_b64: 'YWJj' }), {
    id: 'a1',
    ok: true,
    checksum: 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'
  })
  assert.deepEqual(peng.vector({ kind: 'filename', input: '1_2_a.up.sql' }),
    { ok: true, match: true, version: '1', name: '2_a', direction: 'up' })
  assert.deepEqual(peng.vector({ kind: 'filename', input: 'x.sql' }), { ok: true, match: false })
  const r = peng.vector({ id: 7, kind: 'nope' })
  assert.equal(r.id, 7)
  assert.equal(r.ok, false)
  assert.equal(r.error.category, 'usage')
  // Like `peng-migrate vectors --stdio`, any JSON value is a request.
  for (const req of [42, 'x', [], null]) {
    const v = peng.vector(req)
    assert.equal(v.ok, false)
    assert.equal(v.error.category, 'usage')
  }
  const a = peng.vector({ kind: 'applied_at', input: 'nope' })
  assert.equal(a.error.category, 'bookkeeping')
  assert.equal(a.error.message, 'unrecognized applied_at timestamp "nope"')
})

test('up, status, drift and down on a migrations directory', async t => {
  const base = tmpdir(t)
  const dir = path.join(base, 'migrations')
  writeMigrations(dir, [simple('1', 'one'), simple('2', 'two')])
  const o = { dsn: 'sqlite:app.db', dir, baseDir: base }

  const before = ok(await peng.status(o))
  assert.equal(before.command, 'status')
  assert.deepEqual(before.migrations.map(m => [m.version, m.applied]), [['1', false], ['2', false]])
  assert.equal(fs.existsSync(path.join(base, 'app.db')), false, 'status must not create the database')

  const up = ok(await peng.up(o))
  assert.equal(up.command, 'up')
  assert.deepEqual(up.applied, [{ version: '1', name: 'one' }, { version: '2', name: 'two' }])
  assert.ok(fs.existsSync(path.join(base, 'app.db')))

  const st = ok(await peng.status(o))
  for (const m of st.migrations) {
    assert.equal(m.applied, true)
    assert.match(m.applied_at, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z$/)
    assert.equal(m.applied_checksum, m.current_checksum)
    assert.equal(m.current_checksum, sha256(fs.readFileSync(path.join(dir, `${m.version}_${m.name}.up.sql`))))
  }

  const dr = ok(await peng.drift(o))
  assert.equal(dr.command, 'drift')
  assert.deepEqual(dr.issues, [])
  assert.equal(dr.count, 0)

  const again = ok(await peng.up(o))
  assert.deepEqual(again.applied, [])

  const down = ok(await peng.down(o))
  assert.equal(down.command, 'down')
  assert.deepEqual(down.reverted, { version: '2', name: 'two' })
  const after = ok(await peng.status(o))
  assert.deepEqual(after.migrations.map(m => [m.version, m.applied]), [['1', true], ['2', false]])

  // Drift: a changed file and an orphaned row.
  fs.writeFileSync(path.join(dir, '1_one.up.sql'), 'CREATE TABLE t1 (id INTEGER PRIMARY KEY, x);\n')
  const changed = ok(await peng.drift(o))
  assert.deepEqual(changed.issues.map(i => i.kind), ['checksum_changed'])
  assert.equal(changed.count, 1)
})

test('directory labels appear in errors', async t => {
  const base = tmpdir(t)
  const dir = path.join(base, 'm')
  writeMigrations(dir, [simple('1'), { version: '2', name: 'bad', up: 'BEGIN;\n', down: 'SELECT 1;\n' }])
  const r = failed(await peng.up({ dsn: path.join(base, 'db.sqlite'), dir }), 'validation')
  assert.deepEqual(versions(r.applied), ['1'])
  assert.equal(r.error.file, path.join(dir, '2_bad.up.sql'))
  assert.ok(r.error.message.startsWith(`apply 2_bad: ${path.join(dir, '2_bad.up.sql')}:1: BEGIN`), r.error.message)
})

test('down with nothing applied resolves reverted: null', async t => {
  const base = tmpdir(t)
  const r = ok(await peng.down({ dsn: path.join(base, 'db'), migrations: [simple('1')] }))
  assert.equal(r.reverted, null)
})

test('status on a missing database lists every migration pending', async t => {
  const base = tmpdir(t)
  const db = path.join(base, 'nope.db')
  const r = ok(await peng.status({ dsn: db, migrations: [simple('1'), simple('2')] }))
  assert.deepEqual(r.migrations.map(m => m.applied), [false, false])
  assert.equal(r.migrations[0].applied_checksum, '')
  ok(await peng.drift({ dsn: db, migrations: [simple('1')] }))
  assert.equal(fs.existsSync(db), false)
})

test('Buffer bodies are taken byte-exact, string bodies as UTF-8', async t => {
  const base = tmpdir(t)
  const raw = Buffer.concat([
    Buffer.from('CREATE TABLE raw (x); -- '), Buffer.from([0xff, 0xfe, 0x00, 0xc3]), Buffer.from('\n')
  ])
  const text = 'CREATE TABLE txt (x); -- é ☃ \u{1F600}\n'
  const view = new Uint8Array(Buffer.from('CREATE TABLE u8 (x);\n'))
  const migrations = [
    { version: '1', name: 'raw', up: raw, down: Buffer.from('DROP TABLE raw;\n') },
    { version: '2', name: 'txt', up: text, down: 'DROP TABLE txt;\n' },
    { version: '3', name: 'u8', up: view, down: 'DROP TABLE u8;\n' }
  ]
  const o = { dsn: path.join(base, 'db'), migrations }
  ok(await peng.up(o))
  const st = ok(await peng.status(o))
  const want = [sha256(raw), sha256(Buffer.from(text, 'utf8')), sha256(Buffer.from(view))]
  assert.deepEqual(st.migrations.map(m => m.applied_checksum), want)
  assert.deepEqual(st.migrations.map(m => m.current_checksum), want)
  // The caller's objects are not changed.
  assert.equal(migrations[1].up, text)
  assert.ok(migrations[2].up instanceof Uint8Array && !Buffer.isBuffer(migrations[2].up))
  // The same text as a string or a Buffer is the same migration.
  const same = { dsn: path.join(base, 'db'), migrations: [{ ...migrations[0] }, { ...migrations[1], up: Buffer.from(text) }, migrations[2]] }
  assert.deepEqual(ok(await peng.drift(same)).issues, [])
})

test('in-memory migrations are labelled <version>_<name>.up.sql', async t => {
  const base = tmpdir(t)
  const o = {
    dsn: path.join(base, 'db'),
    migrations: [{ version: '7', name: 'noop', up: '-- nothing here\n\n', down: 'SELECT 1;\n' }]
  }
  const r = failed(await peng.up(o), 'empty_migration')
  assert.equal(r.error.file, '7_noop.up.sql')
  assert.equal(r.error.message,
    'apply 7_noop: 7_noop.up.sql is empty — add SQL or `SELECT 1;` for a deliberate no-op')
  const pair = failed(await peng.status({
    dsn: path.join(base, 'db'),
    migrations: [simple('3', 'a'), simple('3', 'b')]
  }), 'migration_pair')
  assert.equal(pair.error.other_name, 'b')
})

test('outOfOrder: error refuses, warn applies', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  ok(await peng.up({ dsn, migrations: [simple('2')] }))
  const both = [simple('1'), simple('2')]
  const refused = failed(await peng.up({ dsn, migrations: both }), 'out_of_order')
  assert.equal(refused.error.head, '2')
  assert.deepEqual(refused.error.migrations, ['1_m'])
  assert.deepEqual(refused.applied, [])
  failed(await peng.up({ dsn, migrations: both, outOfOrder: 'error' }), 'out_of_order')
  const st = ok(await peng.status({ dsn, migrations: both }))
  assert.equal(st.migrations[0].out_of_order, true)
  const warned = ok(await peng.up({ dsn, migrations: both, outOfOrder: 'warn' }))
  assert.deepEqual(versions(warned.applied), ['1'])
})

test('requireMigrations refuses an empty list and creates nothing', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  ok(await peng.up({ dsn, migrations: [] }))
  const dsn2 = path.join(base, 'db2')
  const r = failed(await peng.up({ dsn: dsn2, migrations: [], requireMigrations: true }), 'migrations_dir')
  assert.equal(r.error.message, 'peng/sqlite: in-memory migrations hold no migrations')
  assert.deepEqual(r.applied, [])
  assert.equal(fs.existsSync(dsn2), false)
  failed(await peng.status({ dsn: dsn2, migrations: [], requireMigrations: true }), 'migrations_dir')
  const missing = path.join(base, 'nope')
  const d = failed(await peng.up({ dsn: dsn2, dir: missing, requireMigrations: true }), 'migrations_dir')
  assert.equal(d.error.path, missing)
})

test('newer and checksumChanged: error refuses, warn warns', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  ok(await peng.up({ dsn, migrations: [simple('1'), simple('2')] }))
  const newer = failed(await peng.up({ dsn, migrations: [simple('1')], newer: 'error' }), 'newer_database')
  assert.equal(newer.error.head, '2')
  assert.deepEqual(newer.error.migrations, ['1_m'])
  const w = ok(await peng.up({ dsn, migrations: [simple('1')], newer: 'warn' }))
  assert.equal(w.warnings[0].category, 'newer_database')
  const edited = [{ ...simple('1'), up: simple('1').up + '-- edited\n' }, simple('2')]
  const drift = failed(await peng.up({ dsn, migrations: edited, checksumChanged: 'error' }), 'drift')
  assert.equal(drift.error.issues[0].kind, 'checksum_changed')
  assert.equal(drift.error.issues[0].version, '1')
  const cw = ok(await peng.up({ dsn, migrations: edited, checksumChanged: 'warn' }))
  assert.equal(cw.warnings[0].category, 'drift')
  assert.equal(ok(await peng.up({ dsn, migrations: [simple('1'), simple('2')] })).warnings, undefined)
})

test('atomic: a failure applies nothing; FK-off is refused', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const boom = { version: '2', name: 'boom', up: 'SELECT * FROM missing;\n', down: 'SELECT 1;\n' }
  const r = failed(await peng.up({ dsn, migrations: [simple('1'), boom], atomic: true }), 'sql')
  assert.deepEqual(r.applied, [])
  const fkOff = { version: '2', name: 'fk', up: '-- peng:foreign_keys off\nSELECT 1;\n', down: 'SELECT 1;\n' }
  const a = failed(await peng.up({ dsn, migrations: [simple('1'), fkOff], atomic: true }), 'atomic_unsupported')
  assert.equal(a.error.version, '2')
  assert.equal(a.error.name, 'fk')
  assert.deepEqual(ok(await peng.status({ dsn, migrations: [simple('1')] })).migrations.map(m => m.applied), [false])
  assert.deepEqual(versions(ok(await peng.up({ dsn, migrations: [simple('1'), simple('3')], atomic: true })).applied), ['1', '3'])
})

test('an SQL error resolves ok: false with the applied prefix', async t => {
  const base = tmpdir(t)
  const o = {
    dsn: path.join(base, 'db'),
    migrations: [simple('1'), { version: '2', name: 'boom', up: 'SELECT * FROM missing;\n', down: 'SELECT 1;\n' }]
  }
  const r = failed(await peng.up(o), 'sql')
  assert.deepEqual(versions(r.applied), ['1'])
  assert.equal(r.error.version, '2')
  assert.equal(r.error.direction, 'up')
  assert.equal(r.error.sqlite_message, 'no such table: missing')
})

test('misuse rejects with a TypeError', async t => {
  const base = tmpdir(t)
  const dsn = path.join(base, 'db')
  const m = simple('1')
  const bad = [
    [],
    [null],
    ['sqlite:x.db'],
    [{}],
    [{ dsn: 1, dir: 'm' }],
    [{ dsn }],
    [{ dsn, dir: 'm', migrations: [] }],
    [{ dsn, dir: 5 }],
    [{ dsn, migrations: 'x' }],
    [{ dsn, migrations: [null] }],
    [{ dsn, migrations: [{ ...m, up: undefined }] }],
    [{ dsn, migrations: [{ ...m, down: 3 }] }],
    [{ dsn, migrations: [{ ...m, version: 1 }] }],
    [{ dsn, migrations: [{ ...m, name: null }] }],
    [{ dsn, migrations: [m], baseDir: 1 }],
    [{ dsn, migrations: [m], outOfOrder: 'Warn' }],
    [{ dsn, migrations: [m], newer: 'off' }],
    [{ dsn, migrations: [m], checksumChanged: true }],
    [{ dsn, migrations: [m], atomic: 'yes' }],
    [{ dsn, migrations: [m], requireMigrations: 1 }],
    [{ dsn, migrations: [m], lockTimeoutMs: -1 }],
    [{ dsn, migrations: [m], lockTimeoutMs: 1.5 }],
    [{ dsn, migrations: [m], lockTimeoutMs: '5' }],
    [{ dsn, migrations: [m], lockTimeoutMs: Infinity }],
    [{ dsn, migrations: [m], lockTimeoutMs: NaN }]
  ]
  for (const fn of ['up', 'down', 'status', 'drift']) {
    for (const args of bad) {
      let p
      assert.doesNotThrow(() => { p = peng[fn](...args) }, `${fn} threw synchronously`)
      await assert.rejects(p, TypeError, `${fn}(${JSON.stringify(args)})`)
    }
  }
  for (const fn of ['up', 'down']) {
    for (const signal of [{}, 'abort', 1, { aborted: true }]) {
      await assert.rejects(peng[fn]({ dsn, migrations: [m] }, signal), TypeError)
    }
  }
  assert.equal(fs.existsSync(dsn), false, 'misuse must not touch the database')
  assert.throws(() => peng.validate(1, 'SELECT 1;'), TypeError)
  assert.throws(() => peng.validate('x'), TypeError)
  assert.throws(() => peng.validate('x', 5), TypeError)
  assert.throws(() => peng.validate('x', { length: 1 }), TypeError)
  assert.throws(() => peng.normalizeDsn(), TypeError)
  assert.throws(() => peng.normalizeDsn(5), TypeError)
  assert.throws(() => peng.normalizeDsn('x.db', 5), TypeError)
})

test('a relative dir and baseDir resolve as the CLI resolves them', async t => {
  const base = tmpdir(t)
  writeMigrations(path.join(base, 'mig'), [simple('1')])
  const cwd = process.cwd()
  process.chdir(base)
  defer(t, () => process.chdir(cwd))
  const o = { dsn: 'app.db', dir: 'mig' }
  const r = ok(await peng.up(o))
  assert.deepEqual(versions(r.applied), ['1'])
  assert.ok(fs.existsSync(path.join(base, 'app.db')))
  valid(await peng.status(o))
})

test('fk_violation carries existing_rows only under off-strict', async t => {
  const dsn = path.join(tmpdir(t), 'db.sqlite')
  const schema = {
    version: '1',
    name: 'schema',
    up: 'CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (pid INTEGER REFERENCES p(id));\n',
    down: 'SELECT 1;\n'
  }
  ok(await peng.up({ dsn, migrations: [schema] }))
  const orphan = mode => ({
    version: '2',
    name: 'orphan',
    up: `-- peng:foreign_keys ${mode}\nINSERT INTO c VALUES (7);\n`,
    down: 'SELECT 1;\n'
  })
  const plain = failed(await peng.up({ dsn, migrations: [schema, orphan('off')] }), 'fk_violation')
  assert.deepEqual(plain.error.violations,
    [{ table: 'c', columns: 'pid', values: '(7)', parent: 'p', new_rows: 1 }])
  const strict = failed(await peng.up({ dsn, migrations: [schema, orphan('off-strict')] }), 'fk_violation')
  assert.deepEqual(strict.error.violations,
    [{ table: 'c', columns: 'pid', values: '(7)', parent: 'p', new_rows: 1, existing_rows: 0 }])
  assert.match(strict.error.message,
    /ran with foreign keys off-strict and left foreign key violation\(s\): c\(pid\) = \(7\) → p \(existing rows: 0, new rows: 1\); the migration was rolled back$/)
})

test('order: in-memory migrations follow the migration order', async t => {
  const dsn = path.join(tmpdir(t), 'db')
  const sha = m => require('node:crypto').createHash('sha256').update(m.up).digest('hex')
  const line = m => `${m.version}_${m.name} sha256:${sha(m)}\n`
  const [a, b] = [simple('1'), simple('2')]
  const refused = failed(await peng.up({ dsn, migrations: [a, b], order: line(b) }), 'migration_order')
  assert.deepEqual(refused.error.migrations, ['1_m'])
  assert.deepEqual(ok(await peng.status({ dsn, migrations: [a, b], order: line(b) })).migrations.map(m => [m.version, m.unordered]), [['2', undefined], ['1', true]])
  assert.deepEqual(versions(ok(await peng.up({ dsn, migrations: [a, b], order: line(b), dev: true })).applied), ['2', '1'])
  assert.deepEqual(versions([ok(await peng.down({ dsn, migrations: [a, b], order: line(b) + line(a) })).reverted]), ['1'])
  failed(await peng.up({ dsn, migrations: [a, b], requireOrder: true }), 'migration_order')
  await assert.rejects(async () => peng.up({ dsn, dir: 'm', order: '' }), TypeError)
  await assert.rejects(async () => peng.up({ dsn, migrations: [a], order: 1 }), TypeError)
})
