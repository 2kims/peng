// Section 5.8: the cross-process lock.
//
// Node has no portable flock(2) API, so the lock is held by the engine itself:
// a first `up` runs a deliberately slow migration (a recursive CTE sized by a
// quick calibration, or PENG_TEST_SLOW_ROWS) while the test starts other
// commands against the same database.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, expectFail, sleep, sqlite } from './lib/peng.mjs';

let calibrated;
function slowRows() {
  if (process.env.PENG_TEST_SLOW_ROWS) return Number(process.env.PENG_TEST_SLOW_ROWS);
  if (calibrated) return calibrated;
  const { DatabaseSync } = sqlite();
  const db = new DatabaseSync(':memory:');
  const n = 1_000_000;
  const t0 = performance.now();
  db.exec(`CREATE TABLE s AS WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r WHERE i < ${n}) SELECT count(*) AS n FROM r;`);
  const ms = Math.max(1, performance.now() - t0);
  db.close();
  // Aim for about 6 s in this process's SQLite.
  calibrated = Math.min(2_000_000_000, Math.max(5_000_000, Math.ceil((n * 6000) / ms)));
  return calibrated;
}

const slowSql = (n) => `CREATE TABLE slow AS WITH RECURSIVE r(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM r WHERE i < ${n}) SELECT count(*) AS n FROM r;`;

/** Starts an `up` that holds the lock for several seconds; resolves once it does. */
async function holdLock(t, c) {
  c.mig('1', 'slow', slowSql(slowRows()), 'DROP TABLE slow;');
  const a = c.start(['up', '--dsn', 'test.db', '--dir', 'mig'], { timeout: 170_000 });
  t.after(() => { if (a.running()) a.child.kill('SIGKILL'); });
  const deadline = Date.now() + 20_000;
  // The lock is taken before the database is opened (5.8), so once the
  // database file exists the lock is held.
  while (!c.exists('test.db')) {
    if (!a.running()) {
      const r = await a.done;
      assert.fail(`the lock holder finished before the database appeared${r.where}`);
    }
    if (Date.now() > deadline) assert.fail('the lock holder did not create the database within 20 s');
    await sleep(10);
  }
  await sleep(300);
  assert.ok(a.running(), 'the slow migration finished too early to test the lock; set PENG_TEST_SLOW_ROWS higher');
  return a;
}

// ---------------------------------------------------------------- sidecar file

ptest('5.8 up creates the sidecar <db>.peng-lock with mode 0600 and never deletes it', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.up(), 'up');
  const st = fs.statSync(c.p('test.db.peng-lock'));
  assert.ok(st.isFile(), 'sidecar is a regular file');
  assert.equal(st.mode & 0o777, 0o600);
  expectOk(c.up(), 'up');
  expectOk(c.down(), 'down');
  expectOk(c.down(), 'down');
  assert.ok(c.exists('test.db.peng-lock'), 'still there after more runs');
});

ptest('5.8 down creates the sidecar too', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectOk(c.down(), 'down');
  assert.ok(c.exists('test.db.peng-lock'));
});

ptest('5.8 a failing up still leaves the sidecar in place', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'INSERT INTO nope VALUES (1);', 'SELECT 1;');
  expectFail(c.up(), 'up', 'sql');
  assert.ok(c.exists('test.db.peng-lock'));
});

ptest('5.8 status and drift take no lock: no sidecar is created', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  c.exec('CREATE TABLE unrelated(x);');
  expectOk(c.status(), 'status');
  expectOk(c.drift(), 'drift');
  assert.ok(!c.exists('test.db.peng-lock'));
});

ptest('5.8 the sidecar of a symlinked database sits next to the resolved file', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  fs.mkdirSync(c.p('real'));
  c.exec('CREATE TABLE pre(x);', c.p('real/actual.db'));
  fs.symlinkSync('real/actual.db', c.p('link.db'));
  expectOk(c.run(['up', '--dsn', 'link.db', '--dir', 'mig']), 'up');
  assert.ok(c.exists('real/actual.db.peng-lock'), 'sidecar next to the resolved file');
  assert.ok(!c.exists('link.db.peng-lock'), 'no sidecar next to the link');
});

ptest('5.8 the sidecar follows a dangling symlink chain (relative targets joined to the link directory)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  fs.mkdirSync(c.p('sub'));
  fs.mkdirSync(c.p('links'));
  fs.symlinkSync('links/l2.db', c.p('l1.db'));
  fs.symlinkSync('../sub/new.db', c.p('links/l2.db'));
  expectOk(c.run(['up', '--dsn', 'l1.db', '--dir', 'mig']), 'up');
  assert.ok(c.exists('sub/new.db.peng-lock'), 'sidecar at the end of the chain');
  assert.ok(!c.exists('l1.db.peng-lock'));
  assert.ok(!c.exists('links/l2.db.peng-lock'));
});

ptest('5.8 a sidecar in a directory that does not exist yet: directories created 0755, sidecar 0600', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.run(['up', '--dsn', 'x/y/app.db', '--dir', 'mig']), 'up');
  assert.equal(fs.statSync(c.p('x/y/app.db.peng-lock')).mode & 0o777, 0o600);
  assert.equal(fs.statSync(c.p('x')).mode & 0o777, 0o755);
  assert.equal(fs.statSync(c.p('x/y')).mode & 0o777, 0o755);
});

ptest('5.8 the sidecar of a DSN with a scheme and parameters is <path>.peng-lock', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.run(['up', '--dsn', 'file:app.db?_txlock=immediate', '--dir', 'mig']), 'up');
  assert.ok(c.exists('app.db'));
  assert.ok(c.exists('app.db.peng-lock'));
});

ptest('5.3 up --require-dir with --lock-timeout-ms fails before the lock: no database directory or sidecar is created', (t) => {
  const c = setup(t);
  const r = c.run(['up', '--dsn', 'db/app.db', '--dir', 'mig', '--require-dir', '--lock-timeout-ms', '200']);
  expectFail(r, 'up', 'migrations_dir');
  assert.ok(!c.exists('db'), 'the database directory was not created');
  c.mig('1', 'a');
  c.write('db/.keep', '');
  c.rm('mig/1_a.up.sql');
  c.rm('mig/1_a.down.sql');
  expectFail(c.run(['up', '--dsn', 'db/app.db', '--dir', 'mig', '--require-dir', '--lock-timeout-ms', '200']), 'up', 'migrations_dir');
  assert.ok(!c.exists('db/app.db.peng-lock'), 'an empty directory takes no lock either');
  assert.ok(!c.exists('db/app.db'));
});

// ---------------------------------------------------------------- contention

ptest('5.8 --lock-timeout-ms: a second up fails with category lock while another up holds the lock', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  const b = await c.start(['up', '--dsn', 'test.db', '--dir', 'mig', '--lock-timeout-ms', '300']).done;
  const stillHeld = a.running();
  const e = expectFail(b, 'up', 'lock');
  assert.equal(e.path, c.p('test.db.peng-lock'), 'path is the sidecar');
  assert.ok(e.cancelled === undefined || e.cancelled === false, 'a timeout is not a cancellation');
  assert.deepEqual(b.json.applied, []);
  assert.ok(b.elapsed >= 280, `waited about the timeout before giving up (${b.elapsed} ms)`);
  assert.ok(stillHeld, 'the holder was still running when the second up gave up');
  const ra = await a.done;
  const j = expectOk(ra, 'up');
  assert.deepEqual(j.applied, [{ version: '1', name: 'slow' }]);
});

ptest('5.8 --lock-timeout-ms: down fails with category lock while up holds the lock', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  const b = await c.start(['down', '--dsn', 'test.db', '--dir', 'mig', '--lock-timeout-ms', '200']).done;
  const stillHeld = a.running();
  const e = expectFail(b, 'down', 'lock');
  assert.equal(e.path, c.p('test.db.peng-lock'));
  assert.ok(stillHeld);
  expectOk(await a.done, 'up');
});

ptest('5.8 without --lock-timeout-ms a second up waits for the lock, then succeeds with nothing to apply', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  const b = c.start(['up', '--dsn', 'test.db', '--dir', 'mig']);
  t.after(() => { if (b.running()) b.child.kill('SIGKILL'); });
  const ra = await a.done;
  const rb = await b.done;
  expectOk(ra, 'up');
  const j = expectOk(rb, 'up');
  assert.deepEqual(j.applied, [], 'the waiter saw the holder\'s work');
  assert.ok(rb.endedAt + 100 >= ra.endedAt, 'the waiter finished only after the holder');
  assert.deepEqual(c.rows().map((r) => r.version), ['1']);
});

ptest('5.8 status does not wait for a held lock', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  const r = await c.start(['status', '--dsn', 'test.db', '--dir', 'mig']).done;
  const stillHeld = a.running();
  const j = expectOk(r, 'status');
  assert.equal(j.migrations.length, 1);
  assert.equal(j.migrations[0].applied, false, 'the holder has not committed yet');
  assert.ok(stillHeld, `status returned while the lock was held (took ${r.elapsed} ms)`);
  expectOk(await a.done, 'up');
});

ptest('5.8 drift does not wait for a held lock', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  const r = await c.start(['drift', '--dsn', 'test.db', '--dir', 'mig']).done;
  const stillHeld = a.running();
  const j = expectOk(r, 'drift');
  assert.deepEqual(j.issues, []);
  assert.ok(stillHeld, `drift returned while the lock was held (took ${r.elapsed} ms)`);
  expectOk(await a.done, 'up');
});

ptest('5.8 the lock is per database: an up on another database is not blocked', async (t) => {
  const c = setup(t);
  const a = await holdLock(t, c);
  fs.mkdirSync(c.p('other_mig'));
  c.write('other_mig/1_x.up.sql', 'CREATE TABLE x(y);');
  c.write('other_mig/1_x.down.sql', 'DROP TABLE x;');
  const r = await c.start(['up', '--dsn', 'other.db', '--dir', 'other_mig', '--lock-timeout-ms', '300']).done;
  const stillHeld = a.running();
  expectOk(r, 'up');
  assert.ok(stillHeld);
  expectOk(await a.done, 'up');
});
