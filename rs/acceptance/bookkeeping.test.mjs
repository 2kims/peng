// Section 5.1: bookkeeping tables, rows, read-only operations.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, sha256, referenceBookkeepingSchema, openDb } from './lib/peng.mjs';

function schemaRows(c) {
  return c.query('SELECT type, name, tbl_name, sql FROM main.sqlite_schema ORDER BY name');
}

ptest('5.1 down on a fresh database leaves exactly the bookkeeping DDL in sqlite_schema (byte for byte)', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const j = expectOk(c.down(), 'down');
  assert.equal(j.reverted, null);
  assert.deepEqual(schemaRows(c), referenceBookkeepingSchema());
});

ptest('5.1 up stores the exact peng_migrations and peng_seeds DDL text in sqlite_schema', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  const ref = referenceBookkeepingSchema();
  const got = schemaRows(c).filter((r) => r.tbl_name === 'peng_migrations' || r.tbl_name === 'peng_seeds');
  assert.deepEqual(got, ref);
  // Spot-check the text itself so a mismatch is readable.
  const pm = got.find((r) => r.name === 'peng_migrations');
  assert.ok(pm.sql.includes("applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),"), pm.sql);
  assert.ok(pm.sql.includes("checksum    TEXT NOT NULL DEFAULT ''\n)"), pm.sql);
});

ptest('5.1 up with an empty migrations directory still creates the bookkeeping tables', (t) => {
  const c = setup(t);
  fs.mkdirSync(c.p('mig'));
  expectOk(c.up(), 'up');
  assert.deepEqual(c.tables(), ['peng_migrations', 'peng_seeds']);
});

ptest('5.1 a recorded row holds version, name, checksum of the up bytes, integer duration_ms, default applied_at', (t) => {
  const c = setup(t);
  const up = 'CREATE TABLE widgets (id INTEGER PRIMARY KEY);\n-- trailing comment\n';
  c.mig('20240101', 'create_widgets', up, 'DROP TABLE widgets;');
  const before = Date.now();
  expectOk(c.up(), 'up');
  const rows = c.rows();
  assert.equal(rows.length, 1);
  const [row] = rows;
  assert.equal(row.version, '20240101');
  assert.equal(row.name, 'create_widgets');
  assert.equal(row.checksum, sha256(up));
  assert.equal(typeof row.duration_ms, 'number');
  assert.ok(Number.isInteger(row.duration_ms) && row.duration_ms >= 0);
  assert.match(row.applied_at, /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/, 'applied_at comes from the column default');
  const at = Date.parse(row.applied_at);
  assert.ok(Math.abs(at - before) < 5 * 60_000, `applied_at ${row.applied_at} is about now`);
  const types = c.query('SELECT typeof(version) v, typeof(name) n, typeof(applied_at) a, typeof(duration_ms) d, typeof(checksum) c FROM main.peng_migrations')[0];
  assert.deepEqual(types, { v: 'text', n: 'text', a: 'text', d: 'integer', c: 'text' });
});

ptest('5.1 the version column keeps leading zeros (TEXT, not a number)', (t) => {
  const c = setup(t);
  c.mig('0001', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  assert.deepEqual(c.rows().map((r) => r.version), ['0001']);
});

ptest('5.1 duration_ms measures the body (a slow body records a positive duration)', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'slow',
    'CREATE TABLE slow AS WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r WHERE i < 3000000) SELECT count(*) AS n FROM r;',
    'DROP TABLE slow;',
  );
  expectOk(c.up(), 'up');
  const [row] = c.rows();
  assert.ok(row.duration_ms >= 20, `duration_ms ${row.duration_ms} reflects a body that takes hundreds of ms`);
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].duration_ms, row.duration_ms);
});

ptest('5.1 down deletes the bookkeeping row of the reverted migration', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  expectOk(c.down(), 'down');
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('5.1 status never creates the database file or its directory', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const j = expectOk(c.run(['status', '--dsn', 'sub/dir/test.db', '--dir', 'mig']), 'status');
  assert.equal(j.migrations[0].applied, false);
  assert.ok(!c.exists('sub'), 'no directory created');
  assert.deepEqual(fs.readdirSync(c.dir).sort(), ['mig']);
});

ptest('5.1 status never creates the database file (existing directory)', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectOk(c.status(), 'status');
  assert.ok(!c.exists('test.db'));
  assert.ok(!c.exists('test.db-journal'));
});

ptest('5.1 drift never creates the database file', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const j = expectOk(c.drift(), 'drift');
  assert.deepEqual(j.issues, []);
  assert.ok(!c.exists('test.db'));
  assert.deepEqual(fs.readdirSync(c.dir).sort(), ['mig']);
});

ptest('5.1 status on an existing database without bookkeeping tables reports nothing applied and creates no tables', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.exec('CREATE TABLE unrelated(x);');
  const before = fs.readFileSync(c.db);
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations[0].applied, false);
  assert.deepEqual(c.tables(), ['unrelated']);
  assert.ok(before.equals(fs.readFileSync(c.db)), 'database file unchanged');
});

ptest('5.1 drift on an existing database without bookkeeping tables reports no issues and creates no tables', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.exec('CREATE TABLE unrelated(x);');
  const j = expectOk(c.drift(), 'drift');
  assert.deepEqual(j.issues, []);
  assert.equal(j.count, 0);
  assert.deepEqual(c.tables(), ['unrelated']);
});

ptest('5.1 status with only peng_seeds missing still reads peng_migrations', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec('DROP TABLE peng_seeds;');
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations[0].applied, true);
  assert.ok(!c.tables().includes('peng_seeds'), 'status does not recreate peng_seeds');
});

ptest('5.1 a TEMP table named peng_migrations (created by a migration) does not shadow the real one on insert', (t) => {
  const c = setup(t);
  c.mig('1', 'temp_shadow', 'CREATE TEMP TABLE peng_migrations (version TEXT, name TEXT, applied_at TEXT, duration_ms INTEGER, checksum TEXT);', 'SELECT 1;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  c.mig('3', 'c', 'CREATE TABLE c(x);', 'DROP TABLE c;');
  const j = expectOk(c.up(), 'up');
  assert.equal(j.applied.length, 3);
  assert.deepEqual(c.rows().map((r) => r.version), ['1', '2', '3']);
});

ptest('5.1 a TEMP table named peng_migrations does not shadow the real one on down', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', "CREATE TEMP TABLE peng_migrations (version TEXT, name TEXT, applied_at TEXT, duration_ms INTEGER, checksum TEXT);\nINSERT INTO temp.peng_migrations VALUES ('1', 'a', '2020-01-01', 0, '');\nDROP TABLE a;");
  expectOk(c.up(), 'up');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '1', name: 'a' });
  assert.deepEqual(c.rows(), [], 'the row was deleted from main.peng_migrations');
});

ptest('5.1 an existing peng_migrations table is reused (CREATE TABLE IF NOT EXISTS), rows preserved', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  // Simulate a database written by an older peng: same table, empty checksum.
  const db = openDb(c.db, { readOnly: false });
  db.exec(`CREATE TABLE peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);
CREATE TABLE a(x);
INSERT INTO peng_migrations (version, name, duration_ms) VALUES ('1', 'a', 3);`);
  db.close();
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [{ version: '2', name: 'b' }]);
  const rows = c.rows();
  assert.equal(rows[0].checksum, '');
  assert.equal(rows[0].duration_ms, 3);
});
