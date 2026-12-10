// Section 5.10: status and drift.
import assert from 'node:assert/strict';
import { ptest, setup, expectOk, expectFail, sha256 } from './lib/peng.mjs';

const short = (s) => s.slice(0, 8);

ptest('5.10 checksum_changed: status flags it and drift reports it with 8-character checksums', (t) => {
  const c = setup(t);
  const oldUp = 'CREATE TABLE a(x);';
  const newUp = 'CREATE TABLE a(x, y);';
  c.mig('1', 'a', oldUp, 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.write('mig/1_a.up.sql', newUp);
  const s = expectOk(c.status(), 'status');
  const m = s.migrations[0];
  assert.equal(m.checksum_changed, true);
  assert.equal(m.applied_checksum, sha256(oldUp));
  assert.equal(m.current_checksum, sha256(newUp));
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues, [
    {
      kind: 'checksum_changed',
      version: '1',
      name: 'a',
      detail: `applied checksum ${short(sha256(oldUp))}, current file ${short(sha256(newUp))}`,
    },
  ]);
  assert.equal(d.count, 1);
});

ptest('5.10 a change to the down file only is not drift', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.write('mig/1_a.down.sql', 'DROP TABLE IF EXISTS a;');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].checksum_changed, undefined);
  assert.deepEqual(expectOk(c.drift(), 'drift').issues, []);
});

ptest('5.10 an empty recorded checksum (older peng) means no drift check', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec("UPDATE peng_migrations SET checksum = ''");
  c.write('mig/1_a.up.sql', 'CREATE TABLE a(x, y, z);');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].applied_checksum, '');
  assert.equal(s.migrations[0].checksum_changed, undefined);
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues, []);
  assert.equal(d.count, 0);
});

ptest('5.10 a recorded checksum shorter than 8 characters is shown whole in the detail', (t) => {
  const c = setup(t);
  const up = 'CREATE TABLE a(x);';
  c.mig('1', 'a', up, 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.exec("UPDATE peng_migrations SET checksum = 'abc'");
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].applied_checksum, 'abc');
  assert.equal(s.migrations[0].checksum_changed, true);
  const d = expectOk(c.drift(), 'drift');
  assert.equal(d.issues[0].detail, `applied checksum abc, current file ${short(sha256(up))}`);
});

ptest('5.10 out_of_order: a pending version below head is flagged in status and drift', (t) => {
  const c = setup(t);
  c.mig('5', 'e');
  expectOk(c.up(), 'up');
  c.mig('3', 'c');
  c.mig('7', 'g');
  const s = expectOk(c.status(), 'status');
  const byV = Object.fromEntries(s.migrations.map((m) => [m.version, m]));
  assert.equal(byV['3'].out_of_order, true);
  assert.equal(byV['3'].applied, false);
  assert.equal(byV['7'].out_of_order, undefined, 'pending above head is not out of order');
  assert.equal(byV['5'].out_of_order, undefined);
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues, [{ kind: 'out_of_order', version: '3', name: 'c', detail: 'version older than current head' }]);
});

ptest('5.10 orphaned: an applied row with no files is a drift issue carrying the recorded name', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('2', 'b');
  expectOk(c.up(), 'up');
  c.rm('mig/2_b.up.sql');
  c.rm('mig/2_b.down.sql');
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues, [{ kind: 'orphaned', version: '2', name: 'b', detail: 'applied row has no matching .up.sql file on disk' }]);
  assert.equal(d.count, 1);
});

ptest('5.10 status lists only migrations found on disk (orphaned rows are not entries)', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('2', 'b');
  expectOk(c.up(), 'up');
  c.rm('mig/2_b.up.sql');
  c.rm('mig/2_b.down.sql');
  const s = expectOk(c.status(), 'status');
  assert.deepEqual(s.migrations.map((m) => m.version), ['1']);
});

ptest('5.10 orphaned uses the recorded name even if the bookkeeping name differs from any file', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectOk(c.up(), 'up');
  c.exec("INSERT INTO peng_migrations (version, name, duration_ms, checksum) VALUES ('0', 'ghost', 0, '')");
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues, [{ kind: 'orphaned', version: '0', name: 'ghost', detail: 'applied row has no matching .up.sql file on disk' }]);
});

ptest('5.10 drift issue order: per status entry (checksum_changed, out_of_order), then orphaned rows in version order', (t) => {
  const c = setup(t);
  c.mig('0', 'z');
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.mig('3', 'c');
  c.mig('5', 'e', 'CREATE TABLE e(x);', 'DROP TABLE e;');
  expectOk(c.up(), 'up');
  // 0_z and 3_c lose their files; 1_a and 5_e change; 2_b and 4_d arrive below head.
  c.rm('mig/0_z.up.sql');
  c.rm('mig/0_z.down.sql');
  c.rm('mig/3_c.up.sql');
  c.rm('mig/3_c.down.sql');
  c.write('mig/1_a.up.sql', 'CREATE TABLE a(x, y);');
  c.write('mig/5_e.up.sql', 'CREATE TABLE e(x, y);');
  c.mig('2', 'b');
  c.mig('4', 'd');
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(
    d.issues.map((i) => `${i.kind}:${i.version}_${i.name}`),
    ['checksum_changed:1_a', 'out_of_order:2_b', 'out_of_order:4_d', 'checksum_changed:5_e', 'orphaned:0_z', 'orphaned:3_c'],
  );
  assert.equal(d.count, 6);
  const s = expectOk(c.status(), 'status');
  assert.deepEqual(s.migrations.map((m) => m.version), ['1', '2', '4', '5']);
});

ptest('5.10 head counts orphaned rows: a pending version below an orphaned head is out of order', (t) => {
  const c = setup(t);
  c.mig('9', 'top');
  expectOk(c.up(), 'up');
  c.rm('mig/9_top.up.sql');
  c.rm('mig/9_top.down.sql');
  c.mig('5', 'mid');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].out_of_order, true);
  const d = expectOk(c.drift(), 'drift');
  assert.deepEqual(d.issues.map((i) => i.kind), ['out_of_order', 'orphaned']);
});

ptest('5.10 status values for applied and pending entries side by side', (t) => {
  const c = setup(t);
  const up1 = 'CREATE TABLE a(x);';
  const up2 = 'CREATE TABLE b(x);';
  c.mig('1', 'a', up1, 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  c.mig('2', 'b', up2, 'DROP TABLE b;');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].applied, true);
  assert.equal(s.migrations[0].applied_checksum, sha256(up1));
  assert.equal(s.migrations[0].current_checksum, sha256(up1));
  assert.ok(typeof s.migrations[0].applied_at === 'string');
  assert.equal(s.migrations[1].applied, false);
  assert.equal(s.migrations[1].applied_checksum, '');
  assert.equal(s.migrations[1].current_checksum, sha256(up2));
  assert.equal(s.migrations[1].applied_at, undefined);
  assert.equal(s.migrations[1].duration_ms, undefined);
});

ptest('5.10 a modified pending migration is not checksum_changed', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.write('mig/1_a.up.sql', 'SELECT 2;');
  const s = expectOk(c.status(), 'status');
  assert.equal(s.migrations[0].checksum_changed, undefined);
  assert.deepEqual(expectOk(c.drift(), 'drift').issues, []);
});

ptest('5.10 drift with a missing migrations directory reports every applied row as orphaned', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('2', 'b');
  expectOk(c.up(), 'up');
  const d = expectOk(c.run(['drift', '--dsn', 'test.db', '--dir', 'gone']), 'drift');
  assert.deepEqual(d.issues.map((i) => [i.kind, i.version, i.name]), [
    ['orphaned', '1', 'a'],
    ['orphaned', '2', 'b'],
  ]);
  assert.equal(d.count, 2);
});

ptest('5.10 status and drift fail with bookkeeping on an unparseable applied_at (whitespace-only)', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectOk(c.up(), 'up');
  c.exec("UPDATE peng_migrations SET applied_at = '   '");
  expectFail(c.status(), 'status', 'bookkeeping');
  expectFail(c.drift(), 'drift', 'bookkeeping');
});
