// Section 5.6: the validator, through `validate` and through `up`.
import assert from 'node:assert/strict';
import { ptest, setup, expectOk, expectFail, expectFields, msg, WHY } from './lib/peng.mjs';

const L = 'db/0001_check.up.sql';
const BOM = '﻿';

function rejects(t, body, line, what, why) {
  const c = setup(t);
  const r = c.validate(body, L);
  const e = expectFail(r, 'validate', 'validation');
  assert.equal(e.message, msg.validation(L, line, what, why), r.where);
  expectFields(e, { file: L, line, what }, r.where);
}

function passes(t, body) {
  const c = setup(t);
  expectOk(c.validate(body, L), 'validate');
}

function lexError(t, body, line, kind) {
  const c = setup(t);
  const r = c.validate(body, L);
  const e = expectFail(r, 'validate', 'validation');
  assert.equal(e.message, `${L}:${line}: ${kind}`, r.where);
  expectFields(e, { file: L, line }, r.where);
}

// ---------------------------------------------------------------- transaction control

for (const [stmt, what] of [
  ['BEGIN;', 'BEGIN'],
  ['BEGIN IMMEDIATE TRANSACTION;', 'BEGIN'],
  ['COMMIT;', 'COMMIT'],
  ['END TRANSACTION;', 'END'],
  ['ROLLBACK;', 'ROLLBACK'],
  ['SAVEPOINT sp1;', 'SAVEPOINT'],
  ['RELEASE SAVEPOINT sp1;', 'RELEASE'],
]) {
  ptest(`5.6 ${what} is rejected as transaction control ("${stmt}")`, (t) => {
    rejects(t, `CREATE TABLE t(x);\n${stmt}\n`, 2, what, WHY.tx);
  });
}

ptest('5.6 WHAT is the upper-cased first word ("Begin Transaction")', (t) => {
  rejects(t, 'Begin Transaction;', 1, 'BEGIN', WHY.tx);
});

ptest('5.6 lower-case commit is rejected', (t) => {
  rejects(t, 'commit', 1, 'COMMIT', WHY.tx);
});

ptest('5.6 VACUUM is rejected', (t) => {
  rejects(t, 'VACUUM;', 1, 'VACUUM', WHY.vacuum);
});

ptest('5.6 ATTACH is rejected', (t) => {
  rejects(t, "ATTACH DATABASE 'other.db' AS other;", 1, 'ATTACH', WHY.attach);
});

ptest('5.6 DETACH is rejected', (t) => {
  rejects(t, 'SELECT 1;\n\nDETACH other;', 3, 'DETACH', WHY.attach);
});

// ---------------------------------------------------------------- PRAGMAs

for (const name of ['foreign_keys', 'journal_mode', 'synchronous', 'locking_mode', 'temp_store', 'legacy_alter_table', 'auto_vacuum', 'page_size', 'writable_schema']) {
  ptest(`5.6 PRAGMA ${name} is rejected with its reason`, (t) => {
    rejects(t, `PRAGMA ${name} = 1;`, 1, `PRAGMA ${name}`, WHY[name]);
  });
}

ptest('5.6 PRAGMA name is lower-cased in WHAT', (t) => {
  rejects(t, 'pragma Journal_Mode = WAL;', 1, 'PRAGMA journal_mode', WHY.journal_mode);
});

ptest('5.6 PRAGMA name in double quotes is unquoted', (t) => {
  rejects(t, 'PRAGMA "journal_mode" = WAL;', 1, 'PRAGMA journal_mode', WHY.journal_mode);
});

ptest("5.6 PRAGMA name in single quotes is unquoted", (t) => {
  rejects(t, "PRAGMA 'synchronous' = OFF;", 1, 'PRAGMA synchronous', WHY.synchronous);
});

ptest('5.6 PRAGMA name in brackets is unquoted', (t) => {
  rejects(t, 'PRAGMA [temp_store] = 2;', 1, 'PRAGMA temp_store', WHY.temp_store);
});

ptest('5.6 PRAGMA name in backticks is unquoted', (t) => {
  rejects(t, 'PRAGMA `Page_Size` = 8192;', 1, 'PRAGMA page_size', WHY.page_size);
});

ptest('5.6 PRAGMA function form "(v)" is rejected too', (t) => {
  rejects(t, 'PRAGMA foreign_keys(0);', 1, 'PRAGMA foreign_keys', WHY.foreign_keys);
});

ptest('5.6 PRAGMA without a value is rejected (the name alone decides)', (t) => {
  rejects(t, 'PRAGMA writable_schema;', 1, 'PRAGMA writable_schema', WHY.writable_schema);
});

ptest('5.6 schema-qualified PRAGMA: main.journal_mode = WAL skips the qualifier', (t) => {
  rejects(t, 'PRAGMA main.journal_mode = WAL;', 1, 'PRAGMA journal_mode', WHY.journal_mode);
});

ptest('5.6 schema-qualified PRAGMA with a quoted schema name', (t) => {
  rejects(t, 'PRAGMA "main".foreign_keys = 0;', 1, 'PRAGMA foreign_keys', WHY.foreign_keys);
});

ptest('5.6 schema-qualified PRAGMA with exactly four tokens (PRAGMA temp.synchronous)', (t) => {
  rejects(t, 'PRAGMA temp.synchronous', 1, 'PRAGMA synchronous', WHY.synchronous);
});

ptest('5.6 a rejected PRAGMA reports the line of the name token', (t) => {
  rejects(t, 'SELECT 1;\nPRAGMA\n  journal_mode\n  = WAL;', 3, 'PRAGMA journal_mode', WHY.journal_mode);
});

ptest('5.6 a schema-qualified PRAGMA reports the line of the name (after the qualifier)', (t) => {
  rejects(t, 'PRAGMA main.\n\nlocking_mode = EXCLUSIVE;', 3, 'PRAGMA locking_mode', WHY.locking_mode);
});

ptest('5.6 other PRAGMAs pass (user_version, optimize, table_info)', (t) => {
  passes(t, "PRAGMA user_version = 7;\nPRAGMA main.user_version = 8;\nPRAGMA optimize;\nPRAGMA table_info('t');\n");
});

ptest('5.6 PRAGMA foreign_key_check and foreign_key_list pass', (t) => {
  passes(t, 'PRAGMA foreign_key_check;\nPRAGMA foreign_key_list(t);\n');
});

for (const v of ['= ON', '= on', '=1', '= true', '= YES', '(ON)', '(1)', '(true)', '(yes)', '= On']) {
  ptest(`5.6 PRAGMA defer_foreign_keys ${v} is allowed`, (t) => {
    passes(t, `PRAGMA defer_foreign_keys ${v};\nCREATE TABLE t(x);`);
  });
}

for (const [v, written] of [
  // Contract 5.6: the remaining tokens concatenated without separators.
  ['= OFF', '=OFF'],
  ['= 0', '=0'],
  ['(false)', '(false)'],
  ['= no', '=no'],
]) {
  ptest(`5.6 PRAGMA defer_foreign_keys ${v} is rejected with the value as written in WHAT`, (t) => {
    rejects(t, `PRAGMA defer_foreign_keys ${v};`, 1, `PRAGMA defer_foreign_keys ${written}`, WHY.defer);
  });
}

ptest('5.6 a schema-qualified PRAGMA defer_foreign_keys = OFF is rejected', (t) => {
  rejects(t, 'PRAGMA main.defer_foreign_keys = OFF;', 1, 'PRAGMA defer_foreign_keys =OFF', WHY.defer);
});

// ---------------------------------------------------------------- lines and lexing

ptest('5.6 the line is that of the statement\'s first token (after blank lines and comments)', (t) => {
  rejects(t, 'CREATE TABLE t(x);\n\n-- a comment\n/* a block\n   comment */  ROLLBACK;', 5, 'ROLLBACK', WHY.tx);
});

ptest('5.6 a multi-line statement reports its first line', (t) => {
  rejects(t, 'SELECT 1;\nSAVEPOINT\n\n  sp;', 2, 'SAVEPOINT', WHY.tx);
});

ptest('5.6 several statements on one line: the offending one is found', (t) => {
  rejects(t, 'SELECT 1; SELECT 2; COMMIT;', 1, 'COMMIT', WHY.tx);
});

ptest('5.6 CRLF line endings count lines by \\n', (t) => {
  rejects(t, 'SELECT 1;\r\nSELECT 2;\r\nCOMMIT;\r\n', 3, 'COMMIT', WHY.tx);
});

ptest('5.6 keywords inside -- comments are ignored', (t) => {
  passes(t, '-- COMMIT;\nSELECT 1; -- BEGIN;\n');
});

ptest('5.6 keywords inside /* */ comments are ignored', (t) => {
  passes(t, '/* BEGIN; */ SELECT 1; /* ;COMMIT; */');
});

ptest('5.6 an unterminated block comment runs to the end without error', (t) => {
  passes(t, 'SELECT 1;\n/* COMMIT;\nVACUUM;\n');
});

ptest('5.6 ";" and keywords inside string literals are ignored', (t) => {
  passes(t, "SELECT 'a;COMMIT';\nSELECT 'it''s; VACUUM';\n");
});

ptest('5.6 ";" and keywords inside quoted identifiers are ignored ("", ``, [])', (t) => {
  passes(t, 'SELECT "a;BEGIN";\nSELECT `x;VACUUM`;\nSELECT [y;ATTACH];\n');
});

ptest('5.6 doubled double quotes escape inside a quoted identifier', (t) => {
  passes(t, 'SELECT "a"";COMMIT";');
});

ptest('5.6 doubled backticks escape inside a quoted identifier', (t) => {
  passes(t, 'SELECT `a``;COMMIT`;');
});

ptest('5.6 brackets have no escape: "[a]]; COMMIT" closes at the first "]"', (t) => {
  rejects(t, 'SELECT [a]]; COMMIT;', 1, 'COMMIT', WHY.tx);
});

ptest("5.6 blob literals x'…' and X'…' lex as one token", (t) => {
  passes(t, "SELECT x'3B';\nSELECT X'00';\n");
});

ptest('5.6 unterminated string literal reports the line where it starts', (t) => {
  lexError(t, "SELECT 1;\nSELECT 'abc;\nCOMMIT;\n", 2, 'unterminated string literal');
});

ptest('5.6 unterminated double-quoted identifier', (t) => {
  lexError(t, 'SELECT 1;\n\nSELECT "abc;\n', 3, 'unterminated quoted identifier');
});

ptest('5.6 unterminated backtick identifier', (t) => {
  lexError(t, 'SELECT `abc', 1, 'unterminated quoted identifier');
});

ptest('5.6 unterminated bracket identifier', (t) => {
  lexError(t, 'SELECT 1;\nSELECT [abc\n', 2, 'unterminated quoted identifier');
});

ptest('5.6 unterminated blob literal (x\')', (t) => {
  lexError(t, "SELECT 1;\nSELECT x'00ff", 2, 'unterminated blob literal');
});

ptest('5.6 unterminated blob literal (X\')', (t) => {
  lexError(t, "SELECT X'", 1, 'unterminated blob literal');
});

ptest('5.6 a BOM at the start of the file is whitespace', (t) => {
  rejects(t, `${BOM}COMMIT;`, 1, 'COMMIT', WHY.tx);
});

ptest('5.6 a BOM at a token boundary after ";" is whitespace', (t) => {
  rejects(t, `SELECT 1;${BOM}BEGIN;`, 1, 'BEGIN', WHY.tx);
});

ptest('5.6 a BOM inside a word is part of the word (COMMIT<BOM> is not COMMIT)', (t) => {
  passes(t, `SELECT 1;\nCOMMIT${BOM};`);
});

ptest('5.6 \\v (0x0B) is whitespace', (t) => {
  rejects(t, 'SELECT 1;\x0bCOMMIT;', 1, 'COMMIT', WHY.tx);
});

ptest('5.6 \\f (0x0C) is whitespace', (t) => {
  rejects(t, 'SELECT 1;\x0cVACUUM;', 1, 'VACUUM', WHY.vacuum);
});

ptest('5.6 a statement whose first token is not a bare word passes ("COMMIT", [BEGIN], (VACUUM))', (t) => {
  passes(t, '"COMMIT";\n[BEGIN];\n(VACUUM);\n');
});

ptest('5.6 a token starting with a digit is not a bare word', (t) => {
  passes(t, 'SELECT 1;\n2commit;\n');
});

ptest('5.6 a parameter token is not a bare word (:x, @x, $x, ?)', (t) => {
  passes(t, ':commit;\n@begin;\n$vacuum;\n?;\n');
});

ptest('5.6 a word containing $ continues (BEGIN$x is not BEGIN)', (t) => {
  passes(t, 'SELECT 1;\nBEGIN$x;\n');
});

ptest('5.6 bytes >= 0x80 continue a word (BEGINé is not BEGIN)', (t) => {
  passes(t, 'SELECT 1;\nBEGINé;\n');
});

ptest('5.6 an ordinary migration passes', (t) => {
  passes(
    t,
    "-- create things\nCREATE TABLE users (\n  id INTEGER PRIMARY KEY,\n  email TEXT NOT NULL UNIQUE\n);\nCREATE INDEX users_email ON users(email);\nINSERT INTO users (email) VALUES ('a@example.com');\nCREATE VIEW v AS SELECT * FROM users;\n",
  );
});

ptest('5.6 ";" alone and empty statements pass', (t) => {
  passes(t, ';;\n;\nSELECT 1;;');
});

// ---------------------------------------------------------------- triggers

ptest('5.6 a trigger body with ";" and CASE…END is one statement; a COMMIT after END is still caught', (t) => {
  rejects(
    t,
    [
      'CREATE TABLE t(x);',
      'CREATE TRIGGER tr AFTER INSERT ON t BEGIN',
      '  UPDATE t SET x = CASE WHEN new.x > 0 THEN 1 ELSE CASE WHEN new.x < 0 THEN -1 ELSE 0 END END;',
      '  INSERT INTO t VALUES (2);',
      'END;',
      'COMMIT;',
    ].join('\n'),
    6,
    'COMMIT',
    WHY.tx,
  );
});

ptest('5.6 a valid trigger passes', (t) => {
  passes(
    t,
    [
      'CREATE TABLE t(x);',
      'CREATE TABLE log(msg);',
      'CREATE TRIGGER tr AFTER INSERT ON t BEGIN',
      "  INSERT INTO log VALUES ('begin');",
      "  UPDATE t SET x = CASE new.x WHEN 1 THEN 'one' END WHERE rowid = new.rowid;",
      'END;',
      'SELECT 1;',
    ].join('\n'),
  );
});

ptest('5.6 CREATE TEMP TRIGGER bodies are recognised; ROLLBACK after END is caught', (t) => {
  rejects(t, 'CREATE TEMP TRIGGER tr AFTER INSERT ON t BEGIN\n  SELECT 1;\n  SELECT 2;\nEND;\nROLLBACK;', 5, 'ROLLBACK', WHY.tx);
});

ptest('5.6 CREATE TEMPORARY TRIGGER IF NOT EXISTS bodies are recognised', (t) => {
  rejects(t, 'CREATE TEMPORARY TRIGGER IF NOT EXISTS tr AFTER INSERT ON t BEGIN\n  SELECT 1;\nEND;\nVACUUM;', 4, 'VACUUM', WHY.vacuum);
});

ptest('5.6 a word adjacent to "." is not a keyword (t.case does not open a CASE)', (t) => {
  rejects(
    t,
    ['CREATE TRIGGER tr AFTER INSERT ON t BEGIN', '  SELECT t.case FROM t;', 'END;', 'COMMIT;'].join('\n'),
    4,
    'COMMIT',
    WHY.tx,
  );
});

ptest('5.6 a word adjacent to "." is not a keyword (end.x does not close a trigger)', (t) => {
  passes(t, ['CREATE TRIGGER tr AFTER INSERT ON t BEGIN', '  SELECT 1;', '  end.x;', '  COMMIT;', 'END;'].join('\n'));
});

ptest('5.6 inside a trigger body statement-level keywords are not checked', (t) => {
  passes(t, ['CREATE TRIGGER tr AFTER INSERT ON t BEGIN', '  SELECT 1;', 'COMMIT;', 'END;'].join('\n'));
});

ptest('5.6 an unclosed trigger body swallows the rest of the file', (t) => {
  passes(t, 'CREATE TRIGGER tr AFTER INSERT ON t BEGIN\n  SELECT 1;\nCOMMIT;\nVACUUM;\n');
});

ptest('5.6 CASE…END outside a trigger does not affect splitting', (t) => {
  rejects(t, 'SELECT CASE WHEN 1 THEN 2 END;\nCOMMIT;', 2, 'COMMIT', WHY.tx);
});

// ---------------------------------------------------------------- through up

ptest('5.6 through up: rejection is wrapped "apply <v>_<n>: " with the label, line and WHAT', (t) => {
  const c = setup(t);
  c.mig('1', 'init', 'CREATE TABLE t(x);\nPRAGMA foreign_keys = OFF;\n', 'DROP TABLE t;');
  const r = c.up();
  const e = expectFail(r, 'up', 'validation');
  assert.equal(e.message, `apply 1_init: ${msg.validation('mig/1_init.up.sql', 2, 'PRAGMA foreign_keys', WHY.foreign_keys)}`);
  expectFields(e, { file: 'mig/1_init.up.sql', line: 2, what: 'PRAGMA foreign_keys' });
  assert.deepEqual(r.json.applied, []);
  assert.deepEqual(c.rows(), []);
  assert.ok(!c.tables().includes('t'), 'nothing of the rejected body ran');
});

ptest('5.6 through up: lexing errors are wrapped too', (t) => {
  const c = setup(t);
  c.mig('1', 'init', "CREATE TABLE t(x);\nINSERT INTO t VALUES ('oops);\n", 'DROP TABLE t;');
  const e = expectFail(c.up(), 'up', 'validation');
  assert.equal(e.message, 'apply 1_init: mig/1_init.up.sql:2: unterminated string literal');
});

ptest('5.6 through up: PRAGMA defer_foreign_keys = ON is allowed and defers FK checks to commit', (t) => {
  const c = setup(t);
  c.mig('1', 'schema', 'CREATE TABLE p(id INTEGER PRIMARY KEY);\nCREATE TABLE ch(id INTEGER PRIMARY KEY, pid INTEGER REFERENCES p(id));', 'DROP TABLE ch; DROP TABLE p;');
  c.mig('2', 'data', 'PRAGMA defer_foreign_keys = ON;\nINSERT INTO ch VALUES (1, 10);\nINSERT INTO p VALUES (10);', 'DELETE FROM ch; DELETE FROM p;');
  const j = expectOk(c.up(), 'up');
  assert.equal(j.applied.length, 2);
  assert.deepEqual(c.query('SELECT pid FROM ch'), [{ pid: 10 }]);
});

ptest('5.6 through up: a valid trigger migration applies', (t) => {
  const c = setup(t);
  c.mig(
    '1',
    'trig',
    [
      'CREATE TABLE t(x);',
      'CREATE TABLE log(msg);',
      'CREATE TRIGGER tr AFTER INSERT ON t BEGIN',
      "  INSERT INTO log VALUES (CASE WHEN new.x > 0 THEN 'pos' ELSE 'neg' END);",
      'END;',
      'INSERT INTO t VALUES (5);',
    ].join('\n'),
    'DROP TABLE log; DROP TABLE t;',
  );
  expectOk(c.up(), 'up');
  assert.deepEqual(c.query('SELECT msg FROM log'), [{ msg: 'pos' }]);
});
