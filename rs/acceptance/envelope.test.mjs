// Section 2: output envelope and per-command fields.
import assert from 'node:assert/strict';
import { ptest, setup, expectOk, expectFail, sha256, rfc3339Nano } from './lib/peng.mjs';

ptest('2 up: applied lists {version, name} in the order applied', (t) => {
  const c = setup(t);
  c.mig('2', 'second', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  c.mig('1', 'first', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('3', 'third', 'CREATE TABLE c(x);', 'DROP TABLE c;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [
    { version: '1', name: 'first' },
    { version: '2', name: 'second' },
    { version: '3', name: 'third' },
  ]);
  assert.deepEqual(Object.keys(j).sort(), ['applied', 'command', 'ok', 'schema']);
});

ptest('2 up: applied is present and empty when nothing is pending', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, []);
});

ptest('2 up: applied is present and empty when the migrations dir is empty', (t) => {
  const c = setup(t);
  c.write('mig/README.md', 'nothing here');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, []);
});

ptest('2 up: applied is present (empty) when the first migration fails', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'INSERT INTO nope VALUES (1);', 'SELECT 1;');
  const r = c.up();
  expectFail(r, 'up', 'sql');
  assert.deepEqual(r.json.applied, []);
});

ptest('2 up: on failure applied keeps the migrations applied before the failure', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  c.mig('3', 'c', 'INSERT INTO nope VALUES (1);', 'SELECT 1;');
  c.mig('4', 'd', 'CREATE TABLE d(x);', 'DROP TABLE d;');
  const r = c.up();
  expectFail(r, 'up', 'sql');
  assert.deepEqual(r.json.applied, [
    { version: '1', name: 'a' },
    { version: '2', name: 'b' },
  ]);
  assert.deepEqual(c.rows().map((x) => x.version), ['1', '2']);
  assert.ok(!c.tables().includes('d'), 'migration after the failure did not run');
});

ptest('2 up: applied is present when ok is false for a non-SQL failure (out_of_order)', (t) => {
  const c = setup(t);
  c.mig('5', 'e');
  expectOk(c.up(), 'up');
  c.mig('1', 'a');
  const r = c.up();
  expectFail(r, 'up', 'out_of_order');
  assert.deepEqual(r.json.applied, []);
});

ptest('2 down: reverted is {version, name} of the reverted migration', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '2', name: 'b' });
  assert.deepEqual(Object.keys(j).sort(), ['command', 'ok', 'reverted', 'schema']);
});

ptest('2 down: reverted is null (and present) when nothing is applied', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const j = expectOk(c.down(), 'down');
  assert.ok(Object.prototype.hasOwnProperty.call(j, 'reverted'), 'reverted is present');
  assert.equal(j.reverted, null);
});

ptest('2 status: a pending entry has exactly version, name, applied, applied_checksum, current_checksum', (t) => {
  const c = setup(t);
  const up = 'CREATE TABLE a(x);\n';
  c.mig('1', 'a', up, 'DROP TABLE a;');
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations.length, 1);
  assert.deepEqual(j.migrations[0], {
    version: '1',
    name: 'a',
    applied: false,
    applied_checksum: '',
    current_checksum: sha256(up),
  });
});

ptest('2 status: an applied entry with duration 0 and no drift omits duration_ms, checksum_changed, out_of_order', (t) => {
  const c = setup(t);
  const up = 'CREATE TABLE a(x);';
  c.mig('1', 'a', up, 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec("UPDATE peng_migrations SET duration_ms = 0, applied_at = '2024-05-06T07:08:09.000Z'");
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations[0], {
    version: '1',
    name: 'a',
    applied: true,
    applied_at: '2024-05-06T07:08:09Z',
    applied_checksum: sha256(up),
    current_checksum: sha256(up),
  });
});

ptest('2 status: duration_ms is present when applied and non-zero', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec('UPDATE peng_migrations SET duration_ms = 1234');
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations[0].duration_ms, 1234);
});

ptest('2 status: applied_at of a fresh apply is the column default in RFC3339Nano form', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  const [row] = c.rows();
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations[0].applied_at, rfc3339Nano(row.applied_at));
});

const appliedAtCases = [
  ['2024-01-02T03:04:05.120Z', '2024-01-02T03:04:05.12Z'],
  ['2024-01-02T03:04:05.000Z', '2024-01-02T03:04:05Z'],
  ['2024-01-02T03:04:05.123456789Z', '2024-01-02T03:04:05.123456789Z'],
  ['2024-01-02 03:04:05', '2024-01-02T03:04:05Z'],
  ['2024-01-02T03:04:05+02:00', '2024-01-02T01:04:05Z'],
  ['2024-01-02T03:04', '2024-01-02T03:04:00Z'],
  ['2024-01-02', '2024-01-02T00:00:00Z'],
  ['  2024-01-02 03:04:05.5  ', '2024-01-02T03:04:05.5Z'],
];
for (const [stored, shown] of appliedAtCases) {
  ptest(`2 status: applied_at stored as ${JSON.stringify(stored)} is reported as ${shown}`, (t) => {
    const c = setup(t);
    c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
    expectOk(c.up(), 'up');
    c.exec(`UPDATE peng_migrations SET applied_at = '${stored}'`);
    const j = expectOk(c.status(), 'status');
    assert.equal(j.migrations[0].applied_at, shown);
  });
}

ptest('2 drift: count equals the number of issues and drift found is still ok:true', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  c.write('mig/1_a.up.sql', 'CREATE TABLE a(x, y);');
  c.write('mig/2_b.up.sql', 'CREATE TABLE b(x, y);');
  const r = c.drift();
  const j = expectOk(r, 'drift');
  assert.equal(r.status, 0);
  assert.equal(j.issues.length, 2);
  assert.equal(j.count, 2);
});

ptest('2 drift: no drift gives issues [] and count 0', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  const j = expectOk(c.drift(), 'drift');
  assert.deepEqual(j.issues, []);
  assert.equal(j.count, 0);
});

ptest('2 validate: a passing file gives exactly {schema, command, ok:true}', (t) => {
  const c = setup(t);
  const j = expectOk(c.validate('CREATE TABLE t(x);\nINSERT INTO t VALUES (1);\n'), 'validate');
  assert.deepEqual(j, { schema: 1, command: 'validate', ok: true });
});

ptest('2 normalize-dsn: the dsn field holds the normalized DSN', (t) => {
  const c = setup(t);
  const j = expectOk(c.run(['normalize-dsn', '--dsn', '/x/y.db']), 'normalize-dsn');
  assert.deepEqual(Object.keys(j).sort(), ['command', 'dsn', 'ok', 'schema']);
  assert.ok(j.dsn.startsWith('file:/x/y.db?'));
});

ptest('2 status: ok:true and migrations [] for an empty directory', (t) => {
  const c = setup(t);
  c.write('mig/.keep', '');
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations, []);
});
