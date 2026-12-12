// Section 5.9: DSN normalization (normalize-dsn) and opening.
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { ptest, setup, expectOk, expectFail, msg, DEFAULT_PARAMS, vectors } from './lib/peng.mjs';

function norm(c, dsn, baseDir) {
  const args = ['normalize-dsn', '--dsn', dsn];
  if (baseDir !== undefined) args.push('--base-dir', baseDir);
  return expectOk(c.run(args), 'normalize-dsn').dsn;
}

function normErr(c, dsn, baseDir) {
  const args = ['normalize-dsn', '--dsn', dsn];
  if (baseDir !== undefined) args.push('--base-dir', baseDir);
  return expectFail(c.run(args), 'normalize-dsn', 'dsn_invalid');
}

ptest('5.9 a relative path is joined to --base-dir and the defaults are added', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'app.db', c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 without --base-dir a relative path is joined to the working directory', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'app.db'), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 an absolute path ignores --base-dir', (t) => {
  const c = setup(t);
  fs.mkdirSync(c.p('elsewhere'));
  assert.equal(norm(c, `${c.dir}/app.db`, c.p('elsewhere')), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 the joined path is cleaned (., .., //)', (t) => {
  const c = setup(t);
  fs.mkdirSync(c.p('a/b'), { recursive: true });
  assert.equal(norm(c, './x//../data/./app.db', c.p('a/b')), `file:${c.dir}/a/b/data/app.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, '../app.db', c.p('a/b')), `file:${c.dir}/a/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 a symlinked directory part is resolved', (t) => {
  const c = setup(t);
  fs.mkdirSync(c.p('realdir'));
  fs.symlinkSync('realdir', c.p('linkdir'));
  assert.equal(norm(c, 'linkdir/app.db', c.dir), `file:${c.dir}/realdir/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 a symlink as the final path element is not resolved', (t) => {
  const c = setup(t);
  c.write('real.db', '');
  fs.symlinkSync('real.db', c.p('link.db'));
  assert.equal(norm(c, 'link.db', c.dir), `file:${c.dir}/link.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 a directory that does not exist is only cleaned', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'no/such/./dir/app.db', c.dir), `file:${c.dir}/no/such/dir/app.db?${DEFAULT_PARAMS}`);
});

const schemeCases = [
  ['sqlite3://', 'app.db'],
  ['sqlite://', 'app.db'],
  ['sqlite3:', 'app.db'],
  ['sqlite:', 'app.db'],
  ['file:', 'app.db'],
  ['FILE:', 'app.db'],
  ['SQLite3:', 'app.db'],
  ['Sqlite://', 'app.db'],
];
for (const [scheme, rest] of schemeCases) {
  ptest(`5.9 scheme ${JSON.stringify(scheme)} is stripped (case-insensitive)`, (t) => {
    const c = setup(t);
    assert.equal(norm(c, `${scheme}${rest}`, c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
  });
}

ptest('5.9 absolute paths after sqlite3:// and file://', (t) => {
  const c = setup(t);
  assert.equal(norm(c, `sqlite3://${c.dir}/app.db`), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, `file://${c.dir}/app.db`), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 file: paths are percent-decoded; "#" and "?" are escaped again in the output', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'file:my%20db.db', c.dir), `file:${c.dir}/my db.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, 'file:a%23b.db', c.dir), `file:${c.dir}/a%23b.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, 'file:a%3Fb.db', c.dir), `file:${c.dir}/a%3Fb.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 non-file schemes are not percent-decoded; "%" is escaped in the output', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'sqlite:my%20db.db', c.dir), `file:${c.dir}/my%2520db.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, '50%.db', c.dir), `file:${c.dir}/50%25.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 "#" in a bare path is escaped in the output', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'a#b.db', c.dir), `file:${c.dir}/a%23b.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 a bad percent-escape in a file: path is dsn_invalid with the decode prefix', (t) => {
  const c = setup(t);
  const e = normErr(c, 'file:a%zz.db', c.dir);
  assert.ok(e.message.startsWith('peng/sqlite: decode file: URI path "a%zz.db": '), e.message);
});

ptest('5.9 the first "?" starts the parameters, even in a bare path', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'app.db?cache=shared', c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}&cache=shared`);
  assert.equal(norm(c, 'app.db?_txlock=deferred&x=1?2', c.dir), `file:${c.dir}/app.db?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=deferred&x=1%3F2`);
});

ptest('5.9 mode is dropped', (t) => {
  const c = setup(t);
  assert.equal(norm(c, 'file:app.db?mode=rwc', c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
  assert.equal(norm(c, 'app.db?mode=ro&cache=private', c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}&cache=private`);
});

ptest('5.9 an existing busy_timeout pragma (any case) suppresses that default', (t) => {
  const c = setup(t);
  assert.equal(
    norm(c, 'app.db?_pragma=BUSY_TIMEOUT(100)', c.dir),
    `file:${c.dir}/app.db?_pragma=BUSY_TIMEOUT%28100%29&_pragma=foreign_keys%281%29&_txlock=immediate`,
  );
});

ptest('5.9 an existing foreign_keys pragma suppresses that default (value kept, even 0)', (t) => {
  const c = setup(t);
  assert.equal(
    norm(c, 'app.db?_pragma=foreign_keys(0)', c.dir),
    `file:${c.dir}/app.db?_pragma=foreign_keys%280%29&_pragma=busy_timeout%285000%29&_txlock=immediate`,
  );
});

ptest('5.9 an existing _txlock is kept as written', (t) => {
  const c = setup(t);
  assert.equal(
    norm(c, 'app.db?_txlock=EXCLUSIVE', c.dir),
    `file:${c.dir}/app.db?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=EXCLUSIVE`,
  );
});

ptest('5.9 other _pragma values are kept and the defaults are appended after them', (t) => {
  const c = setup(t);
  assert.equal(
    norm(c, 'app.db?_pragma=journal_mode(WAL)', c.dir),
    `file:${c.dir}/app.db?_pragma=journal_mode%28WAL%29&_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate`,
  );
});

ptest('5.9 parameter keys are sorted, values keep their order, spaces encode as "+"', (t) => {
  const c = setup(t);
  assert.equal(
    norm(c, 'app.db?zeta=1&alpha=b%20c&alpha=a&_time_format=sqlite', c.dir),
    `file:${c.dir}/app.db?${'_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_time_format=sqlite&_txlock=immediate'}&alpha=b+c&alpha=a&zeta=1`,
  );
});

ptest('5.9 surrounding whitespace is trimmed', (t) => {
  const c = setup(t);
  assert.equal(norm(c, '  \tapp.db \n', c.dir), `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

ptest('5.9 an empty DSN is "peng/sqlite: empty DSN"', (t) => {
  const c = setup(t);
  assert.equal(normErr(c, '').message, msg.emptyDsn);
});

ptest('5.9 a whitespace-only DSN is "peng/sqlite: empty DSN"', (t) => {
  const c = setup(t);
  assert.equal(normErr(c, '   ').message, msg.emptyDsn);
});

for (const dsn of ['sqlite:', 'file:', 'sqlite3://', 'file:?cache=shared', '?_txlock=immediate']) {
  ptest(`5.9 ${JSON.stringify(dsn)} has no database path (exact message)`, (t) => {
    const c = setup(t);
    assert.equal(normErr(c, dsn, c.dir).message, msg.noPath(dsn));
  });
}

for (const dsn of [':memory:', 'file::memory:?cache=shared', 'sqlite::memory:', 'app.db?mode=memory', 'file:app.db?vfs=memdb', ':memory:x']) {
  ptest(`5.9 in-memory DSN ${JSON.stringify(dsn)} is dsn_invalid`, (t) => {
    const c = setup(t);
    const e = normErr(c, dsn, c.dir);
    assert.ok(e.message.length > 0);
  });
}

ptest('5.9 in-memory messages are fixed strings (they do not depend on the rest of the DSN)', (t) => {
  const c = setup(t);
  assert.equal(normErr(c, ':memory:', c.dir).message, normErr(c, 'sqlite::memory:', c.dir).message);
  assert.equal(normErr(c, 'x.db?mode=memory', c.dir).message, normErr(c, 'file:other.db?mode=memory&cache=shared', c.dir).message);
  assert.equal(normErr(c, 'x.db?vfs=memdb', c.dir).message, normErr(c, 'sqlite:y.db?vfs=memdb', c.dir).message);
});

ptest('5.9 normalizing a normalized DSN returns it unchanged', (t) => {
  const c = setup(t);
  fs.mkdirSync(c.p('other'));
  const inputs = [
    'app.db',
    'file:my%20db.db',
    'sqlite:50%.db',
    'a#b.db?cache=shared&_txlock=deferred',
    'app.db?_pragma=journal_mode(WAL)&alpha=b%20c',
    'app.db?_pragma=foreign_keys(0)&_pragma=busy_timeout(10)',
  ];
  for (const input of inputs) {
    const once = norm(c, input, c.dir);
    assert.equal(norm(c, once, c.p('other')), once, `idempotent for ${input}`);
  }
});

ptest('5.9 normalize-dsn does not create anything', (t) => {
  const c = setup(t);
  norm(c, 'sub/app.db', c.dir);
  assert.deepEqual(fs.readdirSync(c.dir), []);
});

ptest('5.9 up opens a sqlite: DSN with parameters and creates the file at the normalized path', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.run(['up', '--dsn', 'sqlite:data/app.db?_txlock=immediate&_pragma=busy_timeout(1000)', '--dir', 'mig']), 'up');
  assert.ok(c.exists('data/app.db'));
  const s = expectOk(c.run(['status', '--dsn', `file:${c.dir}/data/app.db`, '--dir', 'mig']), 'status');
  assert.equal(s.migrations[0].applied, true);
});

ptest('5.9 up with a file: DSN using mode=ro still creates the database (mode is dropped)', (t) => {
  const c = setup(t);
  c.mig('1', 'a', 'CREATE TABLE a(x);', 'DROP TABLE a;');
  expectOk(c.run(['up', '--dsn', 'file:app.db?mode=ro', '--dir', 'mig']), 'up');
  assert.ok(c.exists('app.db'));
});

ptest('5.9 status/drift on a missing file report every migration pending and create nothing', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('2', 'b');
  const s = expectOk(c.run(['status', '--dsn', 'sqlite:missing.db', '--dir', 'mig']), 'status');
  assert.deepEqual(s.migrations.map((m) => m.applied), [false, false]);
  const d = expectOk(c.run(['drift', '--dsn', 'file:missing.db', '--dir', 'mig']), 'drift');
  assert.deepEqual(d.issues, []);
  assert.ok(!c.exists('missing.db'));
});

ptest('5.9 dsn vectors agree with normalize-dsn', (t) => {
  const c = setup(t);
  const inputs = ['app.db', 'sqlite3://x/../y.db?cache=shared', 'file:a%23b.db?mode=rwc'];
  const res = vectors(inputs.map((input, i) => ({ id: i, kind: 'dsn', input, base_dir: c.dir })), { cwd: c.dir });
  inputs.forEach((input, i) => {
    assert.equal(res[i].ok, true, res[i].__where);
    assert.equal(res[i].dsn, norm(c, input, c.dir));
  });
});
