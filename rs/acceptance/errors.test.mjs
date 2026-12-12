// Section 4 / 4.1: error categories and fields that the CLI can provoke
// (the ones not covered in the section-specific files).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, expectFail, expectFields, msg } from './lib/peng.mjs';

ptest('4 dsn_invalid: up with an in-memory DSN fails and creates nothing', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const r = c.run(['up', '--dsn', ':memory:', '--dir', 'mig']);
  expectFail(r, 'up', 'dsn_invalid');
  assert.deepEqual(r.json.applied, []);
  assert.deepEqual(fs.readdirSync(c.dir).sort(), ['mig']);
});

ptest('4.1 dsn_invalid: status with an empty DSN has the exact message "peng/sqlite: empty DSN"', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const e = expectFail(c.run(['status', '--dsn', '', '--dir', 'mig']), 'status', 'dsn_invalid');
  assert.equal(e.message, msg.emptyDsn);
});

ptest('4.1 dsn_invalid: drift with a DSN without a path has the exact message', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const e = expectFail(c.run(['drift', '--dsn', 'sqlite:', '--dir', 'mig']), 'drift', 'dsn_invalid');
  assert.equal(e.message, msg.noPath('sqlite:'));
});

ptest('4.1 migrations_dir: --dir naming a regular file (up) → "read migrations dir <dir>: …"', (t) => {
  const c = setup(t);
  c.write('mig', 'not a directory');
  const r = c.up();
  const e = expectFail(r, 'up', 'migrations_dir');
  assert.ok(e.message.startsWith('read migrations dir mig: '), e.message + r.where);
  if (e.path !== undefined) assert.equal(e.path, 'mig');
  assert.deepEqual(r.json.applied, []);
});

ptest('4.1 migrations_dir: --dir naming a regular file (status, drift)', (t) => {
  const c = setup(t);
  c.write('mig', 'not a directory');
  for (const cmd of ['status', 'drift']) {
    const r = c.run([cmd, '--dsn', 'test.db', '--dir', 'mig']);
    const e = expectFail(r, cmd, 'migrations_dir');
    assert.ok(e.message.startsWith('read migrations dir mig: '), e.message + r.where);
  }
  assert.ok(!c.exists('test.db'));
});

ptest('4 migrations_dir: an unreadable migration file', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  fs.chmodSync(c.p('mig/1_a.up.sql'), 0o000);
  // The sandbox cleanup removes the directory, mode-000 file included.
  if (process.getuid && process.getuid() === 0) {
    assert.fail('this test cannot run as root (file permissions are not enforced)');
  }
  const r = c.status();
  const e = expectFail(r, 'status', 'migrations_dir');
  if (e.path !== undefined) assert.ok(e.path.endsWith('1_a.up.sql'), `path names the file: ${e.path}`);
});

ptest('4 bookkeeping: an unparseable applied_at fails status, drift, up and down', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec("UPDATE peng_migrations SET applied_at = 'yesterday'");
  expectFail(c.status(), 'status', 'bookkeeping');
  expectFail(c.drift(), 'drift', 'bookkeeping');
  c.mig('2', 'b');
  const u = c.up();
  expectFail(u, 'up', 'bookkeeping');
  assert.deepEqual(u.json.applied, []);
  expectFail(c.down(), 'down', 'bookkeeping');
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('4 bookkeeping: a body that drops peng_migrations fails "record applied" and is rolled back', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);\nDROP TABLE peng_migrations;', 'SELECT 1;');
  const r = c.up();
  const e = expectFail(r, 'up', 'bookkeeping');
  assert.equal(e.sqlite_code, 'SQLITE_ERROR');
  assert.deepEqual(r.json.applied, []);
  const tables = c.tables();
  assert.ok(tables.includes('peng_migrations'), 'the drop was rolled back');
  assert.ok(!tables.includes('a'), 'the body was rolled back');
  assert.deepEqual(c.rows(), []);
});

ptest('4 bookkeeping: a down body that drops peng_migrations fails "remove applied row" and is rolled back', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;\nDROP TABLE peng_migrations;');
  expectOk(c.up(), 'up');
  const r = c.down();
  const e = expectFail(r, 'down', 'bookkeeping');
  assert.equal(e.sqlite_code, 'SQLITE_ERROR');
  assert.ok(c.tables().includes('a'));
  assert.deepEqual(c.rows().map((x) => x.version), ['1']);
});

ptest('4 sql: fields version, name, direction, sqlite_code, sqlite_message ("no such table: nope")', (t) => {
  const c = setup(t);
  c.mig('7', 'seed', 'INSERT INTO nope VALUES (1);', 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'sql');
  expectFields(e, {
    version: '7',
    name: 'seed',
    direction: 'up',
    sqlite_code: 'SQLITE_ERROR',
    sqlite_message: 'no such table: nope',
  });
});

ptest('4 sql: a UNIQUE violation reports the extended code SQLITE_CONSTRAINT_UNIQUE', (t) => {
  const c = setup(t);
  c.mig('1', 'u', 'CREATE TABLE u(x UNIQUE);\nINSERT INTO u VALUES (1);\nINSERT INTO u VALUES (1);', 'DROP TABLE u;');
  const e = expectFail(c.up(), 'up', 'sql');
  expectFields(e, {
    version: '1',
    name: 'u',
    direction: 'up',
    sqlite_code: 'SQLITE_CONSTRAINT_UNIQUE',
    sqlite_message: 'UNIQUE constraint failed: u.x',
  });
});

ptest('4 sql: a NOT NULL violation reports SQLITE_CONSTRAINT_NOTNULL', (t) => {
  const c = setup(t);
  c.mig('1', 'n', 'CREATE TABLE n(x NOT NULL);\nINSERT INTO n VALUES (NULL);', 'DROP TABLE n;');
  const e = expectFail(c.up(), 'up', 'sql');
  expectFields(e, { sqlite_code: 'SQLITE_CONSTRAINT_NOTNULL', sqlite_message: 'NOT NULL constraint failed: n.x' });
});

ptest('4 sql: a syntax error reports SQLITE_ERROR and SQLite\'s own message', (t) => {
  const c = setup(t);
  c.mig('1', 's', 'CREATE TABLE (;', 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'sql');
  expectFields(e, { sqlite_code: 'SQLITE_ERROR', sqlite_message: 'near "(": syntax error' });
});

ptest('4 sql: a failing down body reports direction "down"', (t) => {
  const c = setup(t);
  c.mig('3', 'c', 'CREATE TABLE c(x);', 'DROP TABLE nope;');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'sql');
  expectFields(e, {
    version: '3',
    name: 'c',
    direction: 'down',
    sqlite_code: 'SQLITE_ERROR',
    sqlite_message: 'no such table: nope',
  });
});

ptest('4 a RAISE(ABORT) from a trigger is a sql error with the trigger message', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'r',
    "CREATE TABLE r(x);\nCREATE TRIGGER r_guard BEFORE INSERT ON r BEGIN SELECT RAISE(ABORT, 'no rows please'); END;\nINSERT INTO r VALUES (1);",
    'DROP TABLE r;',
  );
  const e = expectFail(c.up(), 'up', 'sql');
  expectFields(e, { sqlite_code: 'SQLITE_CONSTRAINT_TRIGGER', sqlite_message: 'no rows please' });
  assert.ok(!c.tables().includes('r'));
});
