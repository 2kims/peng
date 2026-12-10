// Section 7: `vectors --stdio` (and the pure functions of section 3).
import assert from 'node:assert/strict';
import { ptest, setup, engine, vectors, vector, checkVectorResponse, sha256, b64, msg, DEFAULT_PARAMS, sleep } from './lib/peng.mjs';
import { spawn } from 'node:child_process';

function ok(res) {
  assert.equal(res.ok, true, res.__where);
  return res;
}

function err(res, category) {
  assert.equal(res.ok, false, res.__where);
  assert.equal(res.error.category, category, res.__where);
  return res.error;
}

// ---------------------------------------------------------------- protocol

ptest('7 empty stdin gives no output and exit 0', (t) => {
  const c = setup(t);
  assert.deepEqual(vectors([], { cwd: c.dir }), []);
});

ptest('7 one response line per request, in order, with "id" echoed (number and string)', (t) => {
  const c = setup(t);
  const res = vectors(
    [
      { id: 1, kind: 'checksum', input_b64: b64('a') },
      { id: 'two', kind: 'checksum', input_b64: b64('b') },
      { kind: 'checksum', input_b64: b64('c') },
    ],
    { cwd: c.dir },
  );
  assert.equal(res[0].id, 1);
  assert.equal(res[0].checksum, sha256('a'));
  assert.equal(res[1].id, 'two');
  assert.equal(res[1].checksum, sha256('b'));
  assert.equal(Object.prototype.hasOwnProperty.call(res[2], 'id'), false, 'no id in, no id out');
  assert.equal(res[2].checksum, sha256('c'));
});

ptest('7 the id is echoed on error responses too', (t) => {
  const c = setup(t);
  const r = vector({ id: 42, kind: 'applied_at', input: 'nope' }, { cwd: c.dir });
  err(r, 'bookkeeping');
  assert.equal(r.id, 42);
});

ptest('7 an unparseable line in the middle gets a usage error and the stream continues', (t) => {
  const c = setup(t);
  const res = vectors(
    [{ id: 1, kind: 'empty', input_b64: b64('') }, 'this is {not json', { id: 3, kind: 'empty', input_b64: b64('SELECT 1;') }],
    { cwd: c.dir },
  );
  assert.equal(ok(res[0]).empty, true);
  assert.equal(res[0].id, 1);
  err(res[1], 'usage');
  assert.equal(ok(res[2]).empty, false);
  assert.equal(res[2].id, 3);
});

ptest('7 a JSON line that is not a request object (array) gets a usage error and the stream continues', (t) => {
  const c = setup(t);
  const res = vectors(['[1,2,3]', { kind: 'checksum', input_b64: '' }], { cwd: c.dir });
  err(res[0], 'usage');
  assert.equal(ok(res[1]).checksum, sha256(''));
});

ptest('7 an unknown kind gets a usage error and the stream continues', (t) => {
  const c = setup(t);
  const res = vectors([{ id: 'x', kind: 'teleport' }, { id: 'y', kind: 'checksum', input_b64: b64('z') }], { cwd: c.dir });
  err(res[0], 'usage');
  assert.equal(ok(res[1]).checksum, sha256('z'));
  assert.equal(res[1].id, 'y');
});

ptest('7 invalid base64 in input_b64 gets a usage error and the stream continues', (t) => {
  const c = setup(t);
  const res = vectors([{ kind: 'checksum', input_b64: '***' }, { kind: 'checksum', input_b64: b64('q') }], { cwd: c.dir });
  err(res[0], 'usage');
  assert.equal(ok(res[1]).checksum, sha256('q'));
});

ptest('7 responses are flushed after each line (interactive request/response)', async (t) => {
  const c = setup(t);
  const { bin, pre } = engine();
  const child = spawn(bin, [...pre, 'vectors', '--stdio'], { cwd: c.dir, stdio: ['pipe', 'pipe', 'pipe'] });
  t.after(() => child.kill('SIGKILL'));
  let buf = '';
  child.stdout.on('data', (d) => { buf += d.toString('utf8'); });
  async function nextLine() {
    const deadline = Date.now() + 10_000;
    while (!buf.includes('\n')) {
      if (Date.now() > deadline) assert.fail(`no response within 10 s while stdin stays open (not flushed?); got ${JSON.stringify(buf)}`);
      await sleep(10);
    }
    const i = buf.indexOf('\n');
    const line = buf.slice(0, i);
    buf = buf.slice(i + 1);
    return checkVectorResponse(line, ' (interactive)');
  }
  child.stdin.write(JSON.stringify({ id: 1, kind: 'checksum', input_b64: b64('first') }) + '\n');
  const r1 = await nextLine();
  assert.equal(r1.checksum, sha256('first'));
  child.stdin.write(JSON.stringify({ id: 2, kind: 'filename', input: '1_a.up.sql' }) + '\n');
  const r2 = await nextLine();
  assert.equal(r2.id, 2);
  assert.equal(r2.match, true);
  child.stdin.end();
  const code = await new Promise((resolve) => child.on('close', resolve));
  assert.equal(code, 0);
  assert.equal(buf, '', 'nothing else on stdout');
});

// ---------------------------------------------------------------- filename

const filenameMatches = [
  ['1_init.up.sql', '1', 'init', 'up'],
  ['20240101120000_create_users.down.sql', '20240101120000', 'create_users', 'down'],
  ['1_2_a.up.sql', '1', '2_a', 'up'],
  ['001_X9_y.down.sql', '001', 'X9_y', 'down'],
  ['1__.up.sql', '1', '_', 'up'],
];
for (const [input, version, name, direction] of filenameMatches) {
  ptest(`7 filename ${input} matches (version ${version}, name ${name}, ${direction})`, (t) => {
    const c = setup(t);
    const r = ok(vector({ kind: 'filename', input }, { cwd: c.dir }));
    assert.equal(r.match, true);
    assert.equal(r.version, version);
    assert.equal(r.name, name);
    assert.equal(r.direction, direction);
  });
}

ptest('7 filename non-matches give exactly {match:false}', (t) => {
  const c = setup(t);
  const inputs = [
    '1_a.UP.sql',
    '1_a.up.SQL',
    'a_b.up.sql',
    '1_a-b.up.sql',
    '1_.up.sql',
    '1_a.up.sql.bak',
    '1_a.sql',
    '_1_a.up.sql',
    'x/1_a.up.sql',
    '1_a.up.sqlx',
    '١_a.up.sql',
    '1_é.up.sql',
    '1 _a.up.sql',
    '',
  ];
  const res = vectors(inputs.map((input) => ({ kind: 'filename', input })), { cwd: c.dir });
  res.forEach((r, i) => {
    ok(r);
    assert.equal(r.match, false, `${JSON.stringify(inputs[i])} must not match${r.__where}`);
    for (const k of ['version', 'name', 'direction']) assert.equal(r[k], undefined, `${k} absent on no match${r.__where}`);
  });
});

// ---------------------------------------------------------------- checksum

ptest('7 checksum is lower-case hex SHA-256 of exactly the bytes', (t) => {
  const c = setup(t);
  const inputs = [Buffer.alloc(0), Buffer.from('abc'), Buffer.from(Array.from({ length: 256 }, (_, i) => i)), Buffer.from('﻿SELECT 1;\r\n')];
  const res = vectors(inputs.map((buf) => ({ kind: 'checksum', input_b64: buf.toString('base64') })), { cwd: c.dir });
  assert.equal(res[0].checksum, 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
  assert.equal(res[1].checksum, 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  res.forEach((r, i) => assert.equal(ok(r).checksum, sha256(inputs[i])));
});

// ---------------------------------------------------------------- applied_at

const appliedAtOk = [
  ['2024-01-02T03:04:05Z', '2024-01-02T03:04:05Z'],
  ['2024-01-02T03:04:05.120Z', '2024-01-02T03:04:05.12Z'],
  ['2024-01-02T03:04:05.000Z', '2024-01-02T03:04:05Z'],
  ['2024-01-02T03:04:05.123456789Z', '2024-01-02T03:04:05.123456789Z'],
  ['2024-01-02T03:04:05+02:00', '2024-01-02T01:04:05Z'],
  ['2024-01-02T23:30:00-01:00', '2024-01-03T00:30:00Z'],
  ['2024-01-02T03:04:05-05:30', '2024-01-02T08:34:05Z'],
  ['2024-01-02 03:04:05.5Z', '2024-01-02T03:04:05.5Z'],
  ['2024-01-02 03:04:05+01:00', '2024-01-02T02:04:05Z'],
  ['2024-01-02T03:04:05.250', '2024-01-02T03:04:05.25Z'],
  ['2024-01-02T03:04:05', '2024-01-02T03:04:05Z'],
  ['2024-01-02 03:04:05', '2024-01-02T03:04:05Z'],
  ['2024-01-02 03:04:05.000', '2024-01-02T03:04:05Z'],
  ['2024-01-02T03:04', '2024-01-02T03:04:00Z'],
  ['2024-01-02 03:04', '2024-01-02T03:04:00Z'],
  ['2024-01-02', '2024-01-02T00:00:00Z'],
  ['2024-02-29', '2024-02-29T00:00:00Z'],
  ['  2024-01-02T03:04:05Z\n', '2024-01-02T03:04:05Z'],
  ['\t2024-01-02 03:04\r\n', '2024-01-02T03:04:00Z'],
  [' 2024-01-02 ', '2024-01-02T00:00:00Z'],
];
ptest('7 applied_at: accepted layouts are normalized to RFC3339Nano UTC', (t) => {
  const c = setup(t);
  const res = vectors(appliedAtOk.map(([input]) => ({ kind: 'applied_at', input })), { cwd: c.dir });
  res.forEach((r, i) => {
    ok(r);
    assert.equal(r.value, appliedAtOk[i][1], `applied_at ${JSON.stringify(appliedAtOk[i][0])}${r.__where}`);
  });
});

const appliedAtBad = [
  ['yesterday', '"yesterday"'],
  ['', '""'],
  [' bad ', '" bad "'],
  ['2023-02-29', '"2023-02-29"'],
  ['2024-01-02T25:00:00Z', '"2024-01-02T25:00:00Z"'],
  ['2024-1-2', '"2024-1-2"'],
  ['02/01/2024', '"02/01/2024"'],
  ['a"b', '"a\\"b"'],
  ['tab\there', '"tab\\there"'],
  ['1704164645', '"1704164645"'],
];
for (const [input, quoted] of appliedAtBad) {
  ptest(`7 applied_at ${JSON.stringify(input)} is rejected: unrecognized applied_at timestamp ${quoted} (bookkeeping)`, (t) => {
    const c = setup(t);
    const e = err(vector({ kind: 'applied_at', input }, { cwd: c.dir }), 'bookkeeping');
    assert.equal(e.message, msg.appliedAt(quoted));
  });
}

// ---------------------------------------------------------------- empty

const emptyCases = [
  ['', true],
  ['\n\n', true],
  ['-- only a comment', true],
  ['  -- indented\n\t\n-- two\n', true],
  ['\r\n-- crlf\r\n', true],
  [' \t ', true],
  ['--no space', true],
  ['/* block */', false],
  ['﻿', false],
  ['SELECT 1;', false],
  ['-- a\nSELECT 1', false],
  ['- - x', false],
  [';', false],
  ['-- a\n/* b */\n', false],
];
ptest('7 empty: blank or "--" lines only are empty; block comments and BOMs are not', (t) => {
  const c = setup(t);
  const res = vectors(emptyCases.map(([s]) => ({ kind: 'empty', input_b64: b64(s) })), { cwd: c.dir });
  res.forEach((r, i) => {
    ok(r);
    assert.equal(r.empty, emptyCases[i][1], `empty(${JSON.stringify(emptyCases[i][0])})${r.__where}`);
  });
});

// ---------------------------------------------------------------- validator

ptest('7 validator: a passing body gives ok:true and nothing else', (t) => {
  const c = setup(t);
  const r = ok(vector({ id: 1, kind: 'validator', label: 'm/1_a.up.sql', input_b64: b64('CREATE TABLE t(x);') }, { cwd: c.dir }));
  assert.deepEqual(Object.keys(r).sort(), ['id', 'ok']);
});

ptest('7 validator: a rejection carries category, message, file, line, what', (t) => {
  const c = setup(t);
  const r = vector({ kind: 'validator', label: 'm/1_a.up.sql', input_b64: b64('SELECT 1;\n  PRAGMA main.temp_store = 2;') }, { cwd: c.dir });
  const e = err(r, 'validation');
  assert.equal(e.message, 'm/1_a.up.sql:2: PRAGMA temp_store is not allowed in a migration: temp_store cannot be changed inside a transaction');
  assert.equal(e.file, 'm/1_a.up.sql');
  assert.equal(e.line, 2);
  assert.equal(e.what, 'PRAGMA temp_store');
});

ptest('7 validator: lexing error', (t) => {
  const c = setup(t);
  const e = err(vector({ kind: 'validator', label: 'L', input_b64: b64("SELECT 1;\n\nSELECT x'ab") }, { cwd: c.dir }), 'validation');
  assert.equal(e.message, 'L:3: unterminated blob literal');
  assert.equal(e.line, 3);
});

ptest('7 validator: non-UTF-8 bytes are accepted (byte-oriented lexing)', (t) => {
  const c = setup(t);
  const body = Buffer.concat([Buffer.from("SELECT '"), Buffer.from([0xff, 0xfe]), Buffer.from("';\nCOMMIT;")]);
  const e = err(vector({ kind: 'validator', label: 'L', input_b64: body.toString('base64') }, { cwd: c.dir }), 'validation');
  assert.equal(e.line, 2);
  assert.equal(e.what, 'COMMIT');
});

// ---------------------------------------------------------------- directive

const directiveOk = [
  ['SELECT 1;', false],
  ['-- peng:foreign_keys off\nSELECT 1;', true],
  ['-- PENG:Foreign_Keys OFF\n', true],
  ['--peng:foreign_keys off', true],
  ['--   peng:foreign_keys    off   \nSELECT 1;', true],
  ['   -- peng:foreign_keys off', true],
  ['\n\n  \n-- peng:foreign_keys off\nSELECT 1;', true],
  ['﻿-- peng:foreign_keys off\n', true],
  ['-- peng:foreign_keys off\r\nSELECT 1;\r\n', true],
  ['-- peng:foreign_keys\toff', true],
  ['-- peng:foreign_keys on\nSELECT 1;', false],
  ['-- peng:foreign_keys ON', false],
  ['-- peng:foreign_keys off please\nSELECT 1;', false],
  ['-- peng:foreign_keysoff\n', false],
  ['-- peng: foreign_keys off', false],
  ['- peng:foreign_keys off', false],
  ['SELECT 1; -- peng:foreign_keys off', false],
  ['/* -- peng:foreign_keys off */', false],
  // Contract 5.7: off ends the scan; a second directive is not examined.
  ['-- peng:foreign_keys off\n-- peng:foreign_keys off', true],
];
ptest('7 directive: recognised forms give fk_off true; non-matching lines are ordinary comments', (t) => {
  const c = setup(t);
  const res = vectors(directiveOk.map(([s]) => ({ kind: 'directive', label: 'L', input_b64: b64(s) })), { cwd: c.dir });
  res.forEach((r, i) => {
    ok(r);
    assert.equal(r.fk_off, directiveOk[i][1], `directive(${JSON.stringify(directiveOk[i][0])})${r.__where}`);
  });
});

const directiveBad = [
  ['-- peng:foreign_keys maybe\nSELECT 1;', 1, 'value', 'maybe'],
  ['-- peng:foreign_keys No', 1, 'value', 'No'],
  ['-- peng:foreign_keys=off', 1, 'value', '=off'],
  // Contract 5.7: an empty value is an unknown value.
  ['-- peng:foreign_keys\nSELECT 1;', 1, 'value', ''],
  ['SELECT 1;\n-- peng:foreign_keys off', 2, 'first'],
  ['-- a comment\n-- peng:foreign_keys off', 2, 'first'],
  ['-- peng:foreign_keys on\n-- peng:foreign_keys off', 2, 'first'],
  ['SELECT 1;\n\n\n-- peng:foreign_keys off', 4, 'first'],
  ['﻿SELECT 1;\r\n-- peng:foreign_keys off\r\n', 2, 'first'],
];
for (const [body, line, kind, value] of directiveBad) {
  ptest(`7 directive ${JSON.stringify(body)} is a directive error at line ${line}`, (t) => {
    const c = setup(t);
    const e = err(vector({ kind: 'directive', label: 'db/2_x.up.sql', input_b64: b64(body) }, { cwd: c.dir }), 'directive');
    const expected = kind === 'first' ? msg.directiveFirst('db/2_x.up.sql', line) : msg.directiveValue('db/2_x.up.sql', line, value);
    assert.equal(e.message, expected);
    assert.equal(e.file, 'db/2_x.up.sql');
    assert.equal(e.line, line);
  });
}

// ---------------------------------------------------------------- dsn

ptest('7 dsn: base_dir is used for relative paths; errors are dsn_invalid with exact messages', (t) => {
  const c = setup(t);
  const res = vectors(
    [
      { kind: 'dsn', input: 'app.db', base_dir: c.dir },
      { kind: 'dsn', input: '/abs/app.db' },
      { kind: 'dsn', input: '' },
      { kind: 'dsn', input: 'sqlite:' },
      { kind: 'dsn', input: ':memory:' },
    ],
    { cwd: c.dir },
  );
  assert.equal(ok(res[0]).dsn, `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
  assert.equal(ok(res[1]).dsn, `file:/abs/app.db?${DEFAULT_PARAMS}`);
  assert.equal(err(res[2], 'dsn_invalid').message, msg.emptyDsn);
  assert.equal(err(res[3], 'dsn_invalid').message, msg.noPath('sqlite:'));
  err(res[4], 'dsn_invalid');
});

ptest('7 dsn: without base_dir a relative path uses the working directory', (t) => {
  const c = setup(t);
  assert.equal(ok(vector({ kind: 'dsn', input: 'x/../app.db' }, { cwd: c.dir })).dsn, `file:${c.dir}/app.db?${DEFAULT_PARAMS}`);
});

// ---------------------------------------------------------------- fk_encode

const I = (v) => ({ type: 'integer', value: v });
const R = (v) => ({ type: 'real', value: v });
const T = (s) => ({ type: 'text', value_b64: b64(s) });
const B = (bytes) => ({ type: 'blob', value_b64: Buffer.from(bytes).toString('base64') });
const N = { type: 'null' };

const fkCases = [
  [[N], '(NULL)'],
  [[I('42')], '(42)'],
  [[I('-7')], '(-7)'],
  [[I('0')], '(0)'],
  [[I('9223372036854775807')], '(9223372036854775807)'],
  [[I('-9223372036854775808')], '(-9223372036854775808)'],
  [[R('0.5')], '(0.5)'],
  [[R('-0.5')], '(-0.5)'],
  [[R('100')], '(100)'],
  [[R('1.5')], '(1.5)'],
  [[R('1000000')], '(1e+06)'],
  [[R('123456789')], '(1.23456789e+08)'],
  [[R('0.0001')], '(0.0001)'],
  [[R('0.00001')], '(1e-05)'],
  [[R('1e21')], '(1e+21)'],
  [[R('Inf')], '(+Inf)'],
  [[R('+Inf')], '(+Inf)'],
  [[R('-Inf')], '(-Inf)'],
  [[R('NaN')], '(NaN)'],
  [[T('42')], '(42)'],
  [[T('042')], '("042")'],
  [[T(' 42')], '(" 42")'],
  [[T('42.0')], '("42.0")'],
  [[T('1e3')], '("1e3")'],
  [[T('0.5')], '(0.5)'],
  [[T('1e+06')], '(1e+06)'],
  [[T('+Inf')], '("+Inf")'],
  [[T('NaN')], '("NaN")'],
  [[T('hello')], '("hello")'],
  [[T('')], '("")'],
  [[T('a"b\\c')], '("a\\"b\\\\c")'],
  [[T('line\nbreak\ttab')], '("line\\nbreak\\ttab")'],
  [[T('café')], '("café")'],
  [[B([0x00, 0xab, 0xff])], "(x'00abff')"],
  [[B([])], "(x'')"],
  [[I('1'), T('x'), N], '(1, "x", NULL)'],
  [[T('7'), R('2.25'), B([1])], "(7, 2.25, x'01')"],
];
ptest('7 fk_encode: NULL, integers, Go-formatted reals, number-like text, quoted text, blobs, tuples', (t) => {
  const c = setup(t);
  const res = vectors(fkCases.map(([values]) => ({ kind: 'fk_encode', values })), { cwd: c.dir });
  res.forEach((r, i) => {
    ok(r);
    assert.equal(r.encoded, fkCases[i][1], `fk_encode ${JSON.stringify(fkCases[i][0])}${r.__where}`);
  });
});

ptest('7 fk_encode: text with invalid UTF-8 is Go-quoted with \\x escapes', (t) => {
  const c = setup(t);
  const r = ok(vector({ kind: 'fk_encode', values: [{ type: 'text', value_b64: Buffer.from([0x61, 0xff, 0x62]).toString('base64') }] }, { cwd: c.dir }));
  assert.equal(r.encoded, '("a\\xffb")');
});

// ---------------------------------------------------------------- collect

ptest('7 collect: migrations with labels and checksums, in version byte order', (t) => {
  const c = setup(t);
  c.mig('9', 'nine', 'SELECT 9;', 'SELECT -9;');
  c.mig('10', 'ten', 'SELECT 10;\n', 'SELECT -10;\n');
  c.write('mig/notes.txt', 'ignored');
  const r = ok(vector({ kind: 'collect', dir: 'mig' }, { cwd: c.dir }));
  assert.deepEqual(r.migrations, [
    { version: '10', name: 'ten', up_label: 'mig/10_ten.up.sql', down_label: 'mig/10_ten.down.sql', up_sha256: sha256('SELECT 10;\n'), down_sha256: sha256('SELECT -10;\n') },
    { version: '9', name: 'nine', up_label: 'mig/9_nine.up.sql', down_label: 'mig/9_nine.down.sql', up_sha256: sha256('SELECT 9;'), down_sha256: sha256('SELECT -9;') },
  ]);
});

ptest('7 collect: the label cleans the directory ("./mig/")', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  const r = ok(vector({ kind: 'collect', dir: './mig/' }, { cwd: c.dir }));
  assert.equal(r.migrations[0].up_label, 'mig/1_a.up.sql');
  assert.equal(r.migrations[0].down_label, 'mig/1_a.down.sql');
});

ptest('7 collect: a missing directory is an empty list', (t) => {
  const c = setup(t);
  const r = ok(vector({ kind: 'collect', dir: 'nope' }, { cwd: c.dir }));
  assert.deepEqual(r.migrations, []);
});

ptest('7 collect: pairing errors come back as migration_pair with fields', (t) => {
  const c = setup(t);
  c.mig('1', 'a');
  c.mig('1', 'b');
  const e = err(vector({ kind: 'collect', dir: 'mig' }, { cwd: c.dir }), 'migration_pair');
  assert.equal(e.message, msg.share('1', 'a', 'b'));
  assert.equal(e.version, '1');
  assert.equal(e.name, 'a');
  assert.equal(e.other_name, 'b');
});

ptest('7 collect: a missing down file', (t) => {
  const c = setup(t);
  c.mig('2', 'x', 'SELECT 1;', null);
  const e = err(vector({ kind: 'collect', dir: 'mig' }, { cwd: c.dir }), 'migration_pair');
  assert.equal(e.message, msg.missingDown('2', 'x'));
  assert.equal(e.missing, 'down');
});

ptest('7 collect: a directory that is a file is migrations_dir', (t) => {
  const c = setup(t);
  c.write('mig', 'file');
  const e = err(vector({ kind: 'collect', dir: 'mig' }, { cwd: c.dir }), 'migrations_dir');
  assert.ok(e.message.startsWith('read migrations dir mig: '), e.message);
});
