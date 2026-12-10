// Section 5.2: discovery, pairing, labels, ordering, head.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, expectFail, expectFields, sha256, msg } from './lib/peng.mjs';

ptest('5.2 status lists migrations in byte order of version ("10" < "9")', (t) => {
  const c = setup(t);
  for (const v of ['9', '10', '2', '1', '100']) c.mig(v, `m${v}`);
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations.map((m) => m.version), ['1', '10', '100', '2', '9']);
});

ptest('5.2 up applies in byte order of version ("10" before "9")', (t) => {
  const c = setup(t);
  c.mig('9', 'nine', 'CREATE TABLE nine(x);', 'DROP TABLE nine;');
  c.mig('10', 'ten', 'CREATE TABLE ten(x);', 'DROP TABLE ten;');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [
    { version: '10', name: 'ten' },
    { version: '9', name: 'nine' },
  ]);
});

ptest('5.2 the version is greedy: 1_2_a.up.sql is version 1, name 2_a', (t) => {
  const c = setup(t);
  c.write('mig/1_2_a.up.sql', 'SELECT 1;');
  c.write('mig/1_2_a.down.sql', 'SELECT 1;');
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations.map((m) => [m.version, m.name]), [['1', '2_a']]);
});

ptest('5.2 leading zeros are part of the version string', (t) => {
  const c = setup(t);
  c.mig('001', 'a');
  c.mig('01', 'b');
  c.mig('1', 'c');
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations.map((m) => `${m.version}_${m.name}`), ['001_a', '01_b', '1_c']);
});

ptest('5.2 non-matching names and subdirectories are ignored', (t) => {
  const c = setup(t);
  c.mig('1', 'real');
  const ignored = [
    'README.md',
    '2_x.UP.sql',
    '3_x.up.SQL',
    '4_x-y.up.sql',
    '5_x.sql',
    'v6_x.up.sql',
    '7_.up.sql',
    '_8_x.up.sql',
    '9_x.up.sql.bak',
    '10_x.sideways.sql',
    ' 11_x.up.sql',
    '12_x y.up.sql',
    '13_é.up.sql',
  ];
  for (const f of ignored) c.write(`mig/${f}`, 'COMMIT;');
  fs.mkdirSync(c.p('mig/14_dir.up.sql'));
  c.write('mig/sub/15_nested.up.sql', 'SELECT 1;');
  c.write('mig/sub/15_nested.down.sql', 'SELECT 1;');
  const j = expectOk(c.status(), 'status');
  assert.deepEqual(j.migrations.map((m) => `${m.version}_${m.name}`), ['1_real']);
  const u = expectOk(c.up(), 'up');
  assert.deepEqual(u.applied, [{ version: '1', name: 'real' }]);
});

ptest('5.2 a missing migrations directory is an empty set (status)', (t) => {
  const c = setup(t);
  const j = expectOk(c.run(['status', '--dsn', 'test.db', '--dir', 'no/such/dir']), 'status');
  assert.deepEqual(j.migrations, []);
});

ptest('5.2 a missing migrations directory is an empty set (up)', (t) => {
  const c = setup(t);
  const j = expectOk(c.run(['up', '--dsn', 'test.db', '--dir', 'no/such/dir']), 'up');
  assert.deepEqual(j.applied, []);
  assert.ok(c.exists('test.db'));
});

ptest('5.2 missing up file: migration_pair with version, name, missing "up" and exact message', (t) => {
  const c = setup(t);
  c.mig('1', 'a', null, 'SELECT 1;');
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.missingUp('1', 'a'));
  expectFields(e, { version: '1', name: 'a', missing: 'up' });
});

ptest('5.2 missing down file: migration_pair with missing "down" and exact message', (t) => {
  const c = setup(t);
  c.mig('3', 'add_index', 'SELECT 1;', null);
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.missingDown('3', 'add_index'));
  expectFields(e, { version: '3', name: 'add_index', missing: 'down' });
});

ptest('5.2 two migrations sharing a version: exact message, name = smaller, other_name = larger', (t) => {
  const c = setup(t);
  c.mig('4', 'zeta');
  c.mig('4', 'alpha');
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.share('4', 'alpha', 'zeta'));
  expectFields(e, { version: '4', name: 'alpha', other_name: 'zeta' });
});

ptest('5.2 shared version compares names byte-wise ("B" < "a")', (t) => {
  const c = setup(t);
  c.mig('4', 'a');
  c.mig('4', 'B');
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.share('4', 'B', 'a'));
  expectFields(e, { version: '4', name: 'B', other_name: 'a' });
});

ptest('5.2 pairs are checked in byte order of version: 10_b is reported before 2_a', (t) => {
  const c = setup(t);
  c.mig('2', 'a', 'SELECT 1;', null);
  c.mig('10', 'b', null, 'SELECT 1;');
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.missingUp('10', 'b'));
});

ptest('5.2 a shared version is reported before a later missing file', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('1', 'b');
  c.mig('2', 'c', 'SELECT 1;', null);
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.share('1', 'a', 'b'));
});

ptest('5.2 an earlier missing file is reported before a later shared version', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'SELECT 1;', null);
  c.mig('2', 'b');
  c.mig('2', 'c');
  const e = expectFail(c.status(), 'status', 'migration_pair');
  assert.equal(e.message, msg.missingDown('1', 'a'));
});

ptest('5.2 pairing errors fail drift and up too; up has created the database first (5.3)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', null, 'SELECT 1;');
  const d = expectFail(c.drift(), 'drift', 'migration_pair');
  assert.equal(d.message, msg.missingUp('1', 'a'));
  const r = c.up();
  const u = expectFail(r, 'up', 'migration_pair');
  assert.equal(u.message, msg.missingUp('1', 'a'), 'collection errors are not wrapped (section 6)');
  assert.deepEqual(r.json.applied, []);
  assert.deepEqual(c.tables(), ['peng_migrations', 'peng_seeds']);
});

ptest('5.2 bodies are the exact bytes: checksum covers a BOM, CRLF and no trailing newline', (t) => {
  const c = setup(t);
  const up = Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from('CREATE TABLE a(x);\r\nINSERT INTO a VALUES (1);')]);
  c.mig('1', 'a', up, 'DROP TABLE a;\r\n');
  const j = expectOk(c.status(), 'status');
  assert.equal(j.migrations[0].current_checksum, sha256(up));
});

ptest('5.2 bodies are not UTF-8 validated: invalid bytes in a comment are fine', (t) => {
  const c = setup(t);
  const up = Buffer.concat([Buffer.from('-- '), Buffer.from([0xff, 0xfe, 0x80]), Buffer.from('\nCREATE TABLE a(x);\n')]);
  c.mig('1', 'a', up, 'DROP TABLE a;');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].current_checksum, sha256(up));
  expectOk(c.up(), 'up');
  assert.equal(c.rows()[0].checksum, sha256(up));
});

ptest('5.2 labels clean the directory path: "./mig//" gives "mig/<file>"', (t) => {
  const c = setup(t);
  c.mig('1', 'a', '\n-- nothing\n', 'SELECT 1;');
  const r = c.run(['up', '--dsn', 'test.db', '--dir', './mig//']);
  const e = expectFail(r, 'up', 'empty_migration');
  assert.equal(e.file, 'mig/1_a.up.sql');
  assert.equal(e.message, `apply 1_a: ${msg.empty('mig/1_a.up.sql')}`);
});

ptest('5.2 labels with an absolute directory are absolute', (t) => {
  const c = setup(t);
  c.mig('1', 'a', '', 'SELECT 1;');
  const r = c.run(['up', '--dsn', 'test.db', '--dir', `${c.dir}/mig/`]);
  const e = expectFail(r, 'up', 'empty_migration');
  assert.equal(e.file, `${c.dir}/mig/1_a.up.sql`);
});

ptest('5.2 labels with a nested relative directory containing ".."', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'COMMIT;', 'SELECT 1;', 'db/migrations');
  fs.mkdirSync(c.p('db/other'));
  const r = c.run(['up', '--dsn', 'test.db', '--dir', 'db/other/../migrations']);
  const e = expectFail(r, 'up', 'validation');
  assert.equal(e.file, 'db/migrations/1_a.up.sql');
});

ptest('5.2 head is the largest applied version by byte comparison ("9" > "10")', (t) => {
  const c = setup(t);
  c.mig('10', 'ten');
  expectOk(c.up(), 'up');
  c.mig('9', 'nine');
  const j = expectOk(c.up(), 'up');
  assert.deepEqual(j.applied, [{ version: '9', name: 'nine' }], '"9" is above head "10", so it is not out of order');
  c.mig('2', 'two');
  const r = c.up();
  const e = expectFail(r, 'up', 'out_of_order');
  assert.equal(e.head, '9');
  assert.deepEqual(e.migrations, ['2_two']);
});
