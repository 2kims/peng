// Sections 5.3 (up), 5.4 (down), 5.5 (running one body), 6 (wrapping).
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, expectFail, expectFields, msg, WHY } from './lib/peng.mjs';

// ------------------------------------------------------------------ 5.3 Up

ptest('5.3 up applies every pending migration in version order and records each', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x); INSERT INTO b VALUES (1), (2);', 'DROP TABLE b;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied.map((m) => m.version), ['1', '2']);
  assert.deepEqual(c.rows().map((r) => [r.version, r.name]), [['1', 'a'], ['2', 'b']]);
  assert.deepEqual(c.query('SELECT count(*) n FROM b'), [{ n: 2 }]);
});

ptest('5.3 a second up applies only what is new', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [{ version: '2', name: 'b' }]);
});

ptest('5.3 out-of-order pending migration is rejected before anything runs (exact message, head, migrations)', (t) => {
  const c = setup(t);
  c.mig('5', 'e', 'CREATE TABLE e(x);', 'DROP TABLE e;');
  expectOk(c.up(), 'up');
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('3', 'c', 'CREATE TABLE c(x);', 'DROP TABLE c;');
  c.mig('7', 'g', 'CREATE TABLE g(x);', 'DROP TABLE g;');
  const r = c.up();
  const e = expectFail(r, 'up', 'out_of_order');
  assert.equal(e.message, msg.outOfOrder('5', ['1_a', '3_c']));
  expectFields(e, { head: '5', migrations: ['1_a', '3_c'] });
  assert.deepEqual(r.json.applied, []);
  assert.deepEqual(c.rows().map((x) => x.version), ['5']);
  const tables = c.tables();
  for (const name of ['a', 'c', 'g']) assert.ok(!tables.includes(name), `${name} was not created`);
});

ptest('5.3 --out-of-order error behaves like the default', (t) => {
  const c = setup(t);
  c.mig('5', 'e');
  expectOk(c.up(), 'up');
  c.mig('4', 'd');
  const e = expectFail(c.up('--out-of-order', 'error'), 'up', 'out_of_order');
  assert.equal(e.message, msg.outOfOrder('5', ['4_d']));
});

ptest('5.3 --out-of-order warn applies out-of-order migrations in version order with the others', (t) => {
  const c = setup(t);
  c.mig('5', 'e', 'CREATE TABLE e(x);', 'DROP TABLE e;');
  expectOk(c.up(), 'up');
  c.mig('7', 'g', 'CREATE TABLE g(x);', 'DROP TABLE g;');
  c.mig('3', 'c', 'CREATE TABLE c(x);', 'DROP TABLE c;');
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  const j = expectOk(c.up('--out-of-order', 'warn'), 'up');
  assert.deepEqual(j.applied.map((m) => m.version), ['1', '3', '7']);
  assert.deepEqual(c.rows().map((x) => x.version), ['1', '3', '5', '7']);
  const s = expectOk(c.status(), 'status');
  assert.ok(s.migrations.every((m) => m.applied && m.out_of_order === undefined));
});

ptest('5.3 a pending migration above head in byte order is not out of order ("3" > "20240101")', (t) => {
  const c = setup(t);
  c.mig('20240101', 'a');
  expectOk(c.up(), 'up');
  c.mig('20240102', 'b');
  c.mig('3', 'c'); // "3" > "20240101" byte-wise
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied.map((m) => m.version), ['20240102', '3']);
});

ptest('5.3 a failing migration stops up; later migrations are not applied', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'bad', 'CREATE TABLE b(x);\nINSERT INTO nope VALUES (1);', 'DROP TABLE b;');
  c.mig('3', 'c', 'CREATE TABLE c(x);', 'DROP TABLE c;');
  const r = c.up();
  const e = expectFail(r, 'up', 'sql');
  expectFields(e, { version: '2', name: 'bad', direction: 'up' });
  assert.deepEqual(r.json.applied, [{ version: '1', name: 'a' }]);
  assert.deepEqual(c.tables().filter((x) => !x.startsWith('peng_')), ['a']);
});

ptest('5.3 a collection error happens after the database file and tables exist', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'SELECT 1;', null);
  const r = c.up();
  expectFail(r, 'up', 'migration_pair');
  assert.ok(c.exists('test.db'), 'database file created');
  assert.deepEqual(c.tables(), ['peng_migrations', 'peng_seeds']);
});

ptest('5.3 up creates missing database directories (0755) and the file', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.run(['up', '--dsn', 'data/nested/app.db', '--dir', 'mig']), 'up');
  assert.ok(fs.statSync(c.p('data/nested/app.db')).isFile());
  assert.equal(fs.statSync(c.p('data')).mode & 0o777, 0o755);
  assert.equal(fs.statSync(c.p('data/nested')).mode & 0o777, 0o755);
});

ptest('5.3 a relative DSN resolves against --base-dir while --dir stays relative to the working directory', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  fs.mkdirSync(c.p('base'));
  const j = expectOk(c.run(['up', '--dsn', 'app.db', '--dir', 'mig', '--base-dir', c.p('base')]), 'up');
  assert.deepEqual(j.applied, [{ version: '1', name: 'a' }]);
  assert.ok(c.exists('base/app.db'), 'database under --base-dir');
  assert.ok(!c.exists('app.db'), 'not under the working directory');
  const s = expectOk(c.run(['status', '--dsn', 'app.db', '--dir', 'mig', '--base-dir', c.p('base')]), 'status');
  assert.equal(s.migrations[0].applied, true);
});

ptest('5.3 a validation error in the second migration keeps the first applied and wraps "apply <v>_<n>: "', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);\nCOMMIT;\n', 'DROP TABLE b;');
  const r = c.up();
  const e = expectFail(r, 'up', 'validation');
  assert.equal(e.message, `apply 2_b: ${msg.validation('mig/2_b.up.sql', 2, 'COMMIT', WHY.tx)}`);
  expectFields(e, { file: 'mig/2_b.up.sql', line: 2, what: 'COMMIT' });
  assert.deepEqual(r.json.applied, [{ version: '1', name: 'a' }]);
  assert.ok(!c.tables().includes('b'));
});

// ------------------------------------------------------------------ 5.4 Down

ptest('5.4 down reverts only the last applied migration', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '2', name: 'b' });
  assert.deepEqual(c.tables().filter((x) => !x.startsWith('peng_')), ['a']);
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
  const k = expectOk(c.down(), 'down');
  assert.deepEqual(k.reverted, { version: '1', name: 'a' });
  const n = expectOk(c.down(), 'down');
  assert.equal(n.reverted, null);
});

ptest('5.4 down picks the last applied version by byte order ("9" after "10")', (t) => {
  const c = setup(t);
  c.mig('9', 'nine', 'CREATE TABLE nine(x);', 'DROP TABLE nine;');
  c.mig('10', 'ten', 'CREATE TABLE ten(x);', 'DROP TABLE ten;');
  expectOk(c.up(), 'up');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '9', name: 'nine' });
});

ptest('5.4 down with nothing applied: ok, reverted null, database and tables created', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE nope_never_runs;');
  const j = expectOk(c.down(), 'down');
  assert.equal(j.reverted, null);
  assert.deepEqual(c.tables(), ['peng_migrations', 'peng_seeds']);
});

ptest('5.4 down with nothing applied does not even collect migrations (a broken directory is fine)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', null, 'SELECT 1;');
  const j = expectOk(c.down(), 'down');
  assert.equal(j.reverted, null);
});

ptest('5.4 last applied migration without files: missing_files with exact message, version, name', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  c.rm('mig/2_b.up.sql');
  c.rm('mig/2_b.down.sql');
  const e = expectFail(c.down(), 'down', 'missing_files');
  assert.equal(e.message, msg.missingFiles('2', 'b', 'mig'));
  expectFields(e, { version: '2', name: 'b' });
  assert.deepEqual(c.rows().map((r) => r.version), ['1', '2']);
});

ptest('5.4 missing files of an earlier migration do not matter to down', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', 'CREATE TABLE b(x);', 'DROP TABLE b;');
  expectOk(c.up(), 'up');
  c.rm('mig/1_a.up.sql');
  c.rm('mig/1_a.down.sql');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '2', name: 'b' });
});

ptest('5.4 a failing down body rolls back everything and keeps the row', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;\nINSERT INTO nope VALUES (1);');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'sql');
  expectFields(e, { version: '1', name: 'a', direction: 'down', sqlite_message: 'no such table: nope' });
  assert.ok(c.tables().includes('a'), 'DROP TABLE a was rolled back');
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('5.4 a down body validation error is wrapped "revert <v>_<n>: " with the .down.sql label', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;\nVACUUM;');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'validation');
  assert.equal(e.message, `revert 1_a: ${msg.validation('mig/1_a.down.sql', 2, 'VACUUM', WHY.vacuum)}`);
  expectFields(e, { file: 'mig/1_a.down.sql', line: 2, what: 'VACUUM' });
  assert.ok(c.tables().includes('a'));
});

ptest('5.4 an empty down body is empty_migration wrapped "revert <v>_<n>: "', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', '-- nothing to undo\n');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'empty_migration');
  assert.equal(e.message, `revert 1_a: ${msg.empty('mig/1_a.down.sql')}`);
  assert.equal(e.file, 'mig/1_a.down.sql');
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('5.4 a down directive error is wrapped "revert <v>_<n>: "', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', '-- peng:foreign_keys sometimes\nDROP TABLE a;');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'directive');
  assert.equal(e.message, `revert 1_a: ${msg.directiveValue('mig/1_a.down.sql', 1, 'sometimes')}`);
  expectFields(e, { file: 'mig/1_a.down.sql', line: 1 });
});

// ------------------------------------------------------------------ 5.5 One body

const emptyBodies = [
  ['zero bytes', ''],
  ['only newlines', '\n\n\n'],
  ['only a line comment', '-- just a comment'],
  ['comments and blank lines with tabs', '  -- one\n\t\n   -- two\n'],
  ['CRLF comment lines', '\r\n-- x\r\n\r\n'],
];
for (const [label, body] of emptyBodies) {
  ptest(`5.5 an up body with ${label} is empty_migration (exact message, file)`, (t) => {
    const c = setup(t);
    c.mig('1', 'a', body, 'SELECT 1;');
    const r = c.up();
    const e = expectFail(r, 'up', 'empty_migration');
    assert.equal(e.message, `apply 1_a: ${msg.empty('mig/1_a.up.sql')}`);
    assert.equal(e.file, 'mig/1_a.up.sql');
    assert.deepEqual(r.json.applied, []);
    assert.deepEqual(c.rows(), []);
  });
}

ptest('5.5 an up body with only a block comment is not empty', (t) => {
  const c = setup(t);
  c.mig('1', 'a', '/* intentionally nothing */\n', 'SELECT 1;');
  const r = c.up();
  if (!r.json.ok) assert.notEqual(r.json.error.category, 'empty_migration', r.where);
  else assert.deepEqual(r.json.applied, [{ version: '1', name: 'a' }]);
});

ptest('5.5 an up body with only a BOM is not empty', (t) => {
  const c = setup(t);
  c.mig('1', 'a', Buffer.from([0xef, 0xbb, 0xbf]), 'SELECT 1;');
  const r = c.up();
  if (!r.json.ok) assert.notEqual(r.json.error.category, 'empty_migration', r.where);
});

ptest('5.5 "SELECT 1;" is a valid deliberate no-op', (t) => {
  const c = setup(t);
  c.mig('1', 'noop', '-- nothing yet\nSELECT 1;\n', 'SELECT 1;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [{ version: '1', name: 'noop' }]);
});

ptest('5.5 a failing statement leaves nothing of that migration applied', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);\nINSERT INTO a VALUES (1);\nCREATE INDEX a_x ON a(x);\nINSERT INTO nope VALUES (1);', 'DROP TABLE a;');
  expectFail(c.up(), 'up', 'sql');
  assert.deepEqual(c.tables(), ['peng_migrations', 'peng_seeds']);
  assert.deepEqual(c.query("SELECT name FROM main.sqlite_schema WHERE type = 'index' AND name = 'a_x'"), []);
  assert.deepEqual(c.rows(), []);
});

ptest('5.5 the whole body runs as one multi-statement exec (several statements per line)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x); INSERT INTO a VALUES (1); INSERT INTO a VALUES (2);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  assert.deepEqual(c.query('SELECT x FROM a ORDER BY x'), [{ x: 1 }, { x: 2 }]);
});

ptest('5.5 data written by an earlier migration in the same run is visible to the next', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x); INSERT INTO a VALUES (41);', 'DROP TABLE a;');
  c.mig('2', 'b', 'UPDATE a SET x = x + 1;', 'UPDATE a SET x = x - 1;');
  expectOk(c.up(), 'up');
  assert.deepEqual(c.query('SELECT x FROM a'), [{ x: 42 }]);
});

ptest('5.5 the validator runs before the directive check', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'SELECT 1;\n-- peng:foreign_keys bogus\nCOMMIT;', 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'validation');
  expectFields(e, { file: 'mig/1_a.up.sql', line: 3, what: 'COMMIT' });
});

ptest('5.5 the empty check runs before the directive check', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'SELECT 1;', '-- peng:foreign_keys bogus\n');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'empty_migration');
  assert.equal(e.file, 'mig/1_a.down.sql');
});

ptest('5.5 a pre-flight failure of a later migration does not undo earlier ones', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('2', 'b', '-- todo\n', 'SELECT 1;');
  const r = c.up();
  expectFail(r, 'up', 'empty_migration');
  assert.deepEqual(r.json.applied, [{ version: '1', name: 'a' }]);
  assert.deepEqual(c.rows().map((x) => x.version), ['1']);
});
