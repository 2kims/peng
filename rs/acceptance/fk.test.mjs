// Section 5.7: the foreign-key directive and FK-off runs.
import assert from 'node:assert/strict';
import { ptest, setup, expectOk, expectFail, expectFields, msg } from './lib/peng.mjs';

const BASE_UP = 'CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (id INTEGER PRIMARY KEY, pid INTEGER REFERENCES p(id));\nINSERT INTO p VALUES (1);';
const BASE_DOWN = 'DROP TABLE c;\nDROP TABLE p;';
const OFF = '-- peng:foreign_keys off\n';

function base(t) {
  const c = setup(t);
  c.mig('1', 'schema', BASE_UP, BASE_DOWN);
  return c;
}

ptest('5.7 foreign keys are enforced in an ordinary migration (DSN default foreign_keys(1))', (t) => {
  const c = base(t);
  c.mig('2', 'orphan', 'INSERT INTO c VALUES (1, 99);', 'DELETE FROM c;');
  const r = c.up();
  const e = expectFail(r, 'up', 'sql');
  expectFields(e, { version: '2', name: 'orphan', sqlite_code: 'SQLITE_CONSTRAINT_FOREIGNKEY', sqlite_message: 'FOREIGN KEY constraint failed' });
  assert.deepEqual(r.json.applied, [{ version: '1', name: 'schema' }]);
});

ptest('5.7 an FK-off migration that leaves a new violation is rejected and rolled back (fields)', (t) => {
  const c = base(t);
  c.mig('2', 'orphan', `${OFF}CREATE TABLE side(x);\nINSERT INTO c VALUES (1, 99);`, 'DELETE FROM c;');
  const r = c.up();
  const e = expectFail(r, 'up', 'fk_violation');
  assert.equal(e.file, 'mig/2_orphan.up.sql');
  assert.deepEqual(e.violations, [{ table: 'c', columns: 'pid', values: '(99)', parent: 'p', new_rows: 1 }]);
  assert.equal(e.more, 0);
  assert.deepEqual(r.json.applied, [{ version: '1', name: 'schema' }]);
  assert.deepEqual(c.query('SELECT count(*) n FROM c'), [{ n: 0 }], 'insert rolled back');
  assert.ok(!c.tables().includes('side'), 'whole body rolled back');
  assert.deepEqual(c.rows().map((x) => x.version), ['1'], 'no bookkeeping row');
});

ptest('5.7 an FK-off migration without violations succeeds (table rebuild)', (t) => {
  const c = base(t);
  c.mig(
    '2',
    'rebuild',
    `${OFF}CREATE TABLE p_new (id INTEGER PRIMARY KEY, label TEXT);\nINSERT INTO p_new (id) SELECT id FROM p;\nDROP TABLE p;\nALTER TABLE p_new RENAME TO p;`,
    'SELECT 1;',
  );
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied.map((m) => m.version), ['1', '2']);
  assert.deepEqual(c.query('SELECT id, label FROM p'), [{ id: 1, label: null }]);
});

ptest('5.7 foreign keys are on again after an FK-off migration (next migration in the same run)', (t) => {
  const c = base(t);
  c.mig('2', 'off', `${OFF}CREATE TABLE z(x);`, 'DROP TABLE z;');
  c.mig('3', 'orphan', 'INSERT INTO c VALUES (5, 12345);', 'DELETE FROM c;');
  const r = c.up();
  const e = expectFail(r, 'up', 'sql');
  expectFields(e, { version: '3', sqlite_code: 'SQLITE_CONSTRAINT_FOREIGNKEY' });
  assert.deepEqual(r.json.applied.map((m) => m.version), ['1', '2']);
});

ptest('5.7 the FK-off body really runs with foreign keys off (deleting a referenced parent is allowed until the check)', (t) => {
  const c = base(t);
  c.mig('2', 'child', 'INSERT INTO c VALUES (1, 1);', 'DELETE FROM c;');
  c.mig('3', 'swap', `${OFF}DELETE FROM p WHERE id = 1;\nINSERT INTO p VALUES (1);`, 'SELECT 1;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied.map((m) => m.version), ['1', '2', '3']);
});

ptest('5.7 a pre-existing orphan moved to another rowid is not new', (t) => {
  const c = base(t);
  expectOk(c.up(), 'up');
  c.exec('INSERT INTO c VALUES (1, 99);');
  c.mig('2', 'move', `${OFF}UPDATE c SET id = 2 WHERE id = 1;`, 'SELECT 1;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [{ version: '2', name: 'move' }]);
  assert.deepEqual(c.query('SELECT id, pid FROM c'), [{ id: 2, pid: 99 }]);
});

ptest('5.7 a pre-existing orphan left alone is not new', (t) => {
  const c = base(t);
  expectOk(c.up(), 'up');
  c.exec('INSERT INTO c VALUES (1, 99);');
  c.mig('2', 'other', `${OFF}CREATE TABLE z(x);`, 'DROP TABLE z;');
  expectOk(c.up(), 'up');
});

ptest('5.7 a second row with the same orphan value is new; new_rows counts the extra rows', (t) => {
  const c = base(t);
  expectOk(c.up(), 'up');
  c.exec('INSERT INTO c VALUES (1, 99);');
  c.mig('2', 'more', `${OFF}INSERT INTO c VALUES (2, 99);\nINSERT INTO c VALUES (3, 99);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations, [{ table: 'c', columns: 'pid', values: '(99)', parent: 'p', new_rows: 2 }]);
  assert.equal(e.more, 0);
  assert.deepEqual(c.query('SELECT id FROM c ORDER BY id'), [{ id: 1 }]);
});

ptest('5.7 at most 5 violations are listed, sorted by encoded values; more counts the rest', (t) => {
  const c = base(t);
  c.mig('2', 'many', `${OFF}INSERT INTO c (pid) VALUES (8), (3), (7), (2), (6), (5), (4);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(
    e.violations.map((v) => v.values),
    ['(2)', '(3)', '(4)', '(5)', '(6)'],
  );
  assert.ok(e.violations.every((v) => v.table === 'c' && v.parent === 'p' && v.columns === 'pid' && v.new_rows === 1));
  assert.equal(e.more, 2);
});

ptest('5.7 violations are sorted by table first', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'schema',
    'CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE b_child (pid INTEGER REFERENCES p(id));\nCREATE TABLE a_child (pid INTEGER REFERENCES p(id));',
    'SELECT 1;',
  );
  c.mig('2', 'orphans', `${OFF}INSERT INTO b_child VALUES (1);\nINSERT INTO a_child VALUES (9);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(
    e.violations.map((v) => [v.table, v.values]),
    [['a_child', '(9)'], ['b_child', '(1)']],
  );
});

ptest('5.7 violations are sorted by FK id within a table', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'schema',
    'CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE q (id INTEGER PRIMARY KEY);\nCREATE TABLE ch (a INTEGER REFERENCES p(id), b INTEGER REFERENCES q(id));',
    'SELECT 1;',
  );
  c.mig('2', 'orphans', `${OFF}INSERT INTO ch VALUES (1, 2);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.equal(e.violations.length, 2);
  // SQLite numbers FKs in reverse declaration order; whatever the ids are, the
  // list must be ordered by them, and both FKs must be present.
  assert.deepEqual(
    e.violations.map((v) => [v.columns, v.parent, v.values]).sort(),
    [['a', 'p', '(1)'], ['b', 'q', '(2)']],
  );
  const ids = c.query('SELECT id, "from" AS col FROM pragma_foreign_key_list(\'ch\')');
  const idOf = Object.fromEntries(ids.map((r) => [r.col, r.id]));
  const listed = e.violations.map((v) => idOf[v.columns]);
  assert.deepEqual(listed, [...listed].sort((x, y) => x - y), 'sorted by FK id');
});

ptest('5.7 a multi-column FK: columns joined with ", ", values encoded as a tuple', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'schema',
    'CREATE TABLE pp (a INTEGER, b TEXT, PRIMARY KEY (a, b));\nCREATE TABLE cc (id INTEGER PRIMARY KEY, a INTEGER, b TEXT, FOREIGN KEY (a, b) REFERENCES pp (a, b));',
    'SELECT 1;',
  );
  c.mig('2', 'orphan', `${OFF}INSERT INTO cc VALUES (1, 7, 'k');`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations, [{ table: 'cc', columns: 'a, b', values: '(7, "k")', parent: 'pp', new_rows: 1 }]);
});

ptest('5.7 TEXT that prints exactly as an integer is encoded as the number ("42" → (42))', (t) => {
  const c = setup(t);
  c.mig('1', 'schema', 'CREATE TABLE p (id TEXT PRIMARY KEY);\nCREATE TABLE ct (pid TEXT REFERENCES p(id));', 'SELECT 1;');
  c.mig('2', 'orphan', `${OFF}INSERT INTO ct VALUES ('42');`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.equal(e.violations[0].values, '(42)');
});

ptest('5.7 TEXT that is not exactly an integer form is quoted ("042" → ("042"))', (t) => {
  const c = setup(t);
  c.mig('1', 'schema', 'CREATE TABLE p (id TEXT PRIMARY KEY);\nCREATE TABLE ct (pid TEXT REFERENCES p(id));', 'SELECT 1;');
  c.mig('2', 'orphan', `${OFF}INSERT INTO ct VALUES ('042');`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.equal(e.violations[0].values, '("042")');
});

ptest('5.7 REAL and BLOB child values are encoded (1e+06, x\'…\')', (t) => {
  const c = setup(t);
  c.mig('1', 'schema', 'CREATE TABLE p (id PRIMARY KEY);\nCREATE TABLE ct (k, pid REFERENCES p(id));', 'SELECT 1;');
  c.mig('2', 'orphan', `${OFF}INSERT INTO ct VALUES (1, 1000000.0);\nINSERT INTO ct VALUES (2, x'00AB');`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations.map((v) => v.values).sort(), ["(1e+06)", "(x'00ab')"].sort());
});

ptest('5.7 WITHOUT ROWID child tables: violations are found', (t) => {
  const c = base(t);
  c.mig('2', 'wr', 'CREATE TABLE wc (k TEXT PRIMARY KEY, pid INTEGER REFERENCES p(id)) WITHOUT ROWID;', 'DROP TABLE wc;');
  c.mig('3', 'orphan', `${OFF}INSERT INTO wc VALUES ('a', 77);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations, [{ table: 'wc', columns: 'pid', values: '(77)', parent: 'p', new_rows: 1 }]);
});

ptest('5.7 WITHOUT ROWID child tables: a second row with an existing orphan value is new', (t) => {
  const c = base(t);
  c.mig('2', 'wr', 'CREATE TABLE wc (k TEXT PRIMARY KEY, pid INTEGER REFERENCES p(id)) WITHOUT ROWID;', 'DROP TABLE wc;');
  expectOk(c.up(), 'up');
  c.exec("INSERT INTO wc VALUES ('a', 77);");
  c.mig('3', 'move', `${OFF}UPDATE wc SET k = 'b' WHERE k = 'a';`, 'SELECT 1;');
  expectOk(c.up(), 'up');
  c.mig('4', 'dup', `${OFF}INSERT INTO wc VALUES ('c', 77);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations, [{ table: 'wc', columns: 'pid', values: '(77)', parent: 'p', new_rows: 1 }]);
});

ptest('5.7 WITHOUT ROWID child with a missing parent table: every non-NULL row is a violation', (t) => {
  const c = setup(t);
  c.mig('1', 'orphan_table', `${OFF}CREATE TABLE wc (k TEXT PRIMARY KEY, pid INTEGER REFERENCES ghost(id)) WITHOUT ROWID;\nINSERT INTO wc VALUES ('a', 5), ('b', NULL), ('c', 6);`, 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.deepEqual(e.violations, [
    { table: 'wc', columns: 'pid', values: '(5)', parent: 'ghost', new_rows: 1 },
    { table: 'wc', columns: 'pid', values: '(6)', parent: 'ghost', new_rows: 1 },
  ]);
  assert.equal(e.more, 0);
});

ptest('5.7 WITHOUT ROWID child with a missing parent table and only NULL keys is fine', (t) => {
  const c = setup(t);
  c.mig('1', 'nulls', `${OFF}CREATE TABLE wc (k TEXT PRIMARY KEY, pid INTEGER REFERENCES ghost(id)) WITHOUT ROWID;\nINSERT INTO wc VALUES ('a', NULL);`, 'SELECT 1;');
  expectOk(c.up(), 'up');
});

ptest('5.7 up and down bodies are checked independently (directive on up only: down runs with FKs on)', (t) => {
  const c = base(t);
  c.mig('2', 'child', 'INSERT INTO c VALUES (1, 1);', 'DELETE FROM c;');
  c.mig('3', 'z', `${OFF}CREATE TABLE z(x);`, 'DROP TABLE z;\nDELETE FROM p WHERE id = 1;');
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'sql');
  expectFields(e, { version: '3', direction: 'down', sqlite_code: 'SQLITE_CONSTRAINT_FOREIGNKEY' });
  assert.ok(c.tables().includes('z'));
});

ptest('5.7 a directive on the down body only: FK-off down that leaves a violation is rejected', (t) => {
  const c = base(t);
  c.mig('2', 'child', 'INSERT INTO c VALUES (1, 1);', 'DELETE FROM c;');
  c.mig('3', 'z', 'CREATE TABLE z(x);', `${OFF}DROP TABLE z;\nDELETE FROM p WHERE id = 1;`);
  expectOk(c.up(), 'up');
  const e = expectFail(c.down(), 'down', 'fk_violation');
  assert.equal(e.file, 'mig/3_z.down.sql');
  assert.deepEqual(e.violations, [{ table: 'c', columns: 'pid', values: '(1)', parent: 'p', new_rows: 1 }]);
  assert.ok(c.tables().includes('z'), 'rolled back');
  assert.deepEqual(c.query('SELECT id FROM p'), [{ id: 1 }]);
  assert.deepEqual(c.rows().map((r) => r.version), ['1', '2', '3']);
});

ptest('5.7 a successful FK-off down deletes the row', (t) => {
  const c = base(t);
  c.mig('2', 'z', 'CREATE TABLE z(x);', `${OFF}DROP TABLE z;`);
  expectOk(c.up(), 'up');
  const j = expectOk(c.down(), 'down');
  assert.deepEqual(j.reverted, { version: '2', name: 'z' });
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('5.7 a later directive line is a directive error (exact message, file, line) through up', (t) => {
  const c = setup(t);
  c.mig('1', 'a', `CREATE TABLE a(x);\n${OFF}`, 'DROP TABLE a;');
  const r = c.up();
  const e = expectFail(r, 'up', 'directive');
  assert.equal(e.message, `apply 1_a: ${msg.directiveFirst('mig/1_a.up.sql', 2)}`);
  expectFields(e, { file: 'mig/1_a.up.sql', line: 2 });
  assert.deepEqual(c.rows(), []);
});

ptest('5.7 an unknown directive value is a directive error through up', (t) => {
  const c = setup(t);
  c.mig('1', 'a', '-- peng:foreign_keys disabled\nCREATE TABLE a(x);', 'DROP TABLE a;');
  const e = expectFail(c.up(), 'up', 'directive');
  assert.equal(e.message, `apply 1_a: ${msg.directiveValue('mig/1_a.up.sql', 1, 'disabled')}`);
  expectFields(e, { file: 'mig/1_a.up.sql', line: 1 });
});

ptest('5.7 "-- peng:foreign_keys off please" is an ordinary comment (FKs stay on)', (t) => {
  const c = base(t);
  c.mig('2', 'o', '-- peng:foreign_keys off please\nINSERT INTO c VALUES (1, 99);', 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'sql');
  assert.equal(e.sqlite_code, 'SQLITE_CONSTRAINT_FOREIGNKEY');
});

ptest('5.7 "-- peng:foreign_keys on" is a no-op (FKs stay on)', (t) => {
  const c = base(t);
  c.mig('2', 'o', '-- peng:foreign_keys on\nINSERT INTO c VALUES (1, 99);', 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'sql');
  assert.equal(e.sqlite_code, 'SQLITE_CONSTRAINT_FOREIGNKEY');
});

ptest('5.7 the directive is recognised after a BOM, with CRLF, in any case', (t) => {
  const c = base(t);
  c.mig('2', 'o', Buffer.from('﻿  --  PENG:Foreign_Keys   OFF  \r\nINSERT INTO c VALUES (1, 99);\r\n', 'utf8'), 'SELECT 1;');
  const e = expectFail(c.up(), 'up', 'fk_violation');
  assert.equal(e.violations[0].values, '(99)');
});

ptest('5.7 the directive may follow blank lines', (t) => {
  const c = base(t);
  c.mig('2', 'o', `\n\n   \n${OFF}INSERT INTO c VALUES (1, 99);`, 'SELECT 1;');
  expectFail(c.up(), 'up', 'fk_violation');
});
