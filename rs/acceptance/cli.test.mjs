// Section 1: command line.
import assert from 'node:assert/strict';
import { ptest, setup, expectOk, expectUsage, expectFail, DEFAULT_PARAMS } from './lib/peng.mjs';

ptest('1 version prints one JSON line with engine, engine_version, sqlite_version, compile_options', (t) => {
  const c = setup(t);
  const j = expectOk(c.run(['version']), 'version');
  assert.ok(['go', 'rust'].includes(j.engine), `engine is go or rust: ${j.engine}`);
  assert.equal(typeof j.engine_version, 'string');
  assert.ok(j.engine_version.length > 0);
  assert.match(j.sqlite_version, /^3\.\d+\.\d+/);
  assert.ok(Array.isArray(j.compile_options) && j.compile_options.length > 0, 'compile_options is a non-empty array');
  for (const o of j.compile_options) {
    // PRAGMA compile_options returns names without the SQLITE_ prefix.
    assert.match(o, /^[A-Z0-9_]+(=.*)?$/, `compile option ${o}`);
    assert.ok(!o.startsWith('SQLITE_'), `compile option ${o} has no SQLITE_ prefix (as PRAGMA compile_options returns them)`);
  }
});

ptest('1 --flag=value and --flag value forms are equivalent', (t) => {
  const c = setup(t);
  const a = expectOk(c.run(['normalize-dsn', '--dsn', 'app.db', '--base-dir', c.dir]), 'normalize-dsn');
  const b = expectOk(c.run(['normalize-dsn', `--dsn=app.db`, `--base-dir=${c.dir}`]), 'normalize-dsn');
  const m = expectOk(c.run(['normalize-dsn', `--dsn=app.db`, '--base-dir', c.dir]), 'normalize-dsn');
  assert.equal(a.dsn, `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
  assert.equal(b.dsn, a.dsn);
  assert.equal(m.dsn, a.dsn);
});

ptest('1 --flag=value splits at the first "=" only', (t) => {
  const c = setup(t);
  const j = expectOk(c.run(['normalize-dsn', '--dsn=a=b.db', `--base-dir=${c.dir}`]), 'normalize-dsn');
  assert.equal(j.dsn, `file:${c.dir}/a=b.db?${DEFAULT_PARAMS}`);
});

ptest('1 flags may appear in any order after the command', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  const j = expectOk(c.run(['up', '--dir', 'mig', '--lock-timeout-ms', '5000', '--dsn', 'test.db']), 'up');
  assert.deepEqual(j.applied, [{ version: '1', name: 'a' }]);
  const s = expectOk(c.run(['status', '--dir=mig', '--dsn=test.db']), 'status');
  assert.equal(s.migrations.length, 1);
  assert.equal(s.migrations[0].applied, true);
});

ptest('1 a flag value given as the next argument may begin with "-"', (t) => {
  const c = setup(t);
  c.write('-mig/1_a.up.sql', 'CREATE TABLE a(x);');
  c.write('-mig/1_a.down.sql', 'DROP TABLE a;');
  const j = expectOk(c.run(['status', '--dsn', 'test.db', '--dir', '-mig']), 'status');
  assert.deepEqual(j.migrations.map((m) => m.version), ['1']);
});

ptest('1 unknown command exits 2 with usage JSON', (t) => {
  const c = setup(t);
  expectUsage(c.run(['frobnicate', '--dsn', 'x.db']), ['frobnicate', '']);
});

ptest('1 no command at all exits 2 with usage JSON and command ""', (t) => {
  const c = setup(t);
  expectUsage(c.run([]), ['']);
});

const unknownFlagCases = [
  ['up', ['--dsn', 'test.db', '--dir', 'mig', '--bogus', '1']],
  ['down', ['--dsn', 'test.db', '--dir', 'mig', '--bogus', '1']],
  ['status', ['--dsn', 'test.db', '--dir', 'mig', '--bogus', '1']],
  ['drift', ['--dsn', 'test.db', '--dir', 'mig', '--bogus=1']],
  ['validate', ['--label', 'x', '--file', 'x.sql', '--bogus', '1']],
  ['normalize-dsn', ['--dsn', 'x.db', '--bogus', '1']],
  ['version', ['--bogus', '1']],
];
for (const [cmd, rest] of unknownFlagCases) {
  ptest(`1 unknown flag on ${cmd} exits 2 with usage JSON naming the command`, (t) => {
    const c = setup(t);
    const r = c.run([cmd, ...rest]);
    expectUsage(r, [cmd]);
    assert.ok(!c.exists('test.db'), 'a usage error creates no database');
  });
}

const missingFlagCases = [
  ['up', ['--dsn', 'test.db'], '--dir'],
  ['up', ['--dir', 'mig'], '--dsn'],
  ['down', ['--dsn', 'test.db'], '--dir'],
  ['down', ['--dir', 'mig'], '--dsn'],
  ['status', ['--dir', 'mig'], '--dsn'],
  ['status', ['--dsn', 'test.db'], '--dir'],
  ['drift', ['--dsn', 'test.db'], '--dir'],
  ['validate', ['--file', 'x.sql'], '--label'],
  ['validate', ['--label', 'x'], '--file'],
  ['normalize-dsn', ['--base-dir', '/'], '--dsn'],
];
for (const [cmd, rest, missing] of missingFlagCases) {
  ptest(`1 ${cmd} without required ${missing} exits 2 with usage JSON`, (t) => {
    const c = setup(t);
    c.mig('1', 'a');
    c.write('x.sql', 'SELECT 1;');
    expectUsage(c.run([cmd, ...rest]), [cmd]);
    assert.ok(!c.exists('test.db'), 'a usage error creates no database');
    assert.ok(!c.exists('test.db.peng-lock'), 'a usage error takes no lock');
  });
}

ptest('1 a flag at the end with no value exits 2', (t) => {
  const c = setup(t);
  expectUsage(c.run(['normalize-dsn', '--dsn']), ['normalize-dsn']);
});

ptest('1 a flag of another command is a usage error (--out-of-order on down)', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectUsage(c.run(['down', '--dsn', 'test.db', '--dir', 'mig', '--out-of-order', 'warn']), ['down']);
  assert.ok(!c.exists('test.db'));
});

ptest('1 a flag of another command is a usage error (--lock-timeout-ms on status)', (t) => {
  const c = setup(t);
  expectUsage(c.run(['status', '--dsn', 'test.db', '--dir', 'mig', '--lock-timeout-ms', '10']), ['status']);
});

ptest('1 --out-of-order accepts only error|warn', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectUsage(c.run(['up', '--dsn', 'test.db', '--dir', 'mig', '--out-of-order', 'sometimes']), ['up']);
  assert.ok(!c.exists('test.db'));
});

ptest('1 --lock-timeout-ms must be an integer', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  expectUsage(c.run(['up', '--dsn', 'test.db', '--dir', 'mig', '--lock-timeout-ms', 'soon']), ['up']);
  assert.ok(!c.exists('test.db'));
});

ptest('1 a failed operation exits 1 with ok:false (not 2)', (t) => {
  const c = setup(t);
  const r = c.validate('COMMIT;');
  expectFail(r, 'validate', 'validation');
});

ptest('1 the same flags work with every value form for a writing command (--dsn= --dir= --lock-timeout-ms=)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  const j = expectOk(c.run(['up', '--dsn=test.db', '--dir=mig', '--lock-timeout-ms=2000', '--out-of-order=error']), 'up');
  assert.deepEqual(j.applied, [{ version: '1', name: 'a' }]);
  const d = expectOk(c.run(['down', '--lock-timeout-ms=2000', '--dir=mig', '--dsn=test.db']), 'down');
  assert.deepEqual(d.reverted, { version: '1', name: 'a' });
});
