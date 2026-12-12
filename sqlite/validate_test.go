package sqlite

import (
	"strconv"
	"strings"
	"testing"
)

func TestValidateMigrationSQL_RejectsTransactionControl(t *testing.T) {
	cases := []struct {
		name    string
		sql     string
		line    int
		keyword string
	}{
		{"BEGIN", "BEGIN;\nCREATE TABLE t (id INTEGER);\nCOMMIT;\n", 1, "BEGIN"},
		{"BEGIN TRANSACTION", "BEGIN TRANSACTION;\nCREATE TABLE t (id INTEGER);\n", 1, "BEGIN"},
		{"BEGIN IMMEDIATE", "BEGIN IMMEDIATE;\nSELECT 1;\n", 1, "BEGIN"},
		{"lowercase begin", "begin;\nselect 1;\n", 1, "BEGIN"},
		{"mixed case Commit", "CREATE TABLE t (id INTEGER);\nCommit;\n", 2, "COMMIT"},
		{"COMMIT TRANSACTION", "SELECT 1;\nCOMMIT TRANSACTION;\n", 2, "COMMIT"},
		{"END", "SELECT 1;\nEND;\n", 2, "END"},
		{"END TRANSACTION", "SELECT 1;\n\nEND TRANSACTION;\n", 3, "END"},
		{"ROLLBACK", "SELECT 1;\nROLLBACK;\n", 2, "ROLLBACK"},
		{"ROLLBACK TO", "SAVEPOINT a;\nSELECT 1;\nROLLBACK TO a;\n", 1, "SAVEPOINT"},
		{"ROLLBACK TO alone", "SELECT 1;\nROLLBACK TO SAVEPOINT a;\n", 2, "ROLLBACK"},
		{"SAVEPOINT", "CREATE TABLE t (id INTEGER);\nSAVEPOINT sp;\n", 2, "SAVEPOINT"},
		{"RELEASE", "SELECT 1;\nRELEASE sp;\n", 2, "RELEASE"},
		{"RELEASE SAVEPOINT", "SELECT 1;\nRELEASE SAVEPOINT sp;\n", 2, "RELEASE"},
		{"line comment before keyword", "-- set things up\nCREATE TABLE t (id INTEGER);\n-- now commit\nCOMMIT;\n", 4, "COMMIT"},
		{"block comment before keyword", "/* multi\n   line */ BEGIN;\nSELECT 1;\n", 2, "BEGIN"},
		{"comment on same line", "SELECT 1; /* c */ -- x\n  /* y */ COMMIT;", 2, "COMMIT"},
		{"no trailing semicolon", "SELECT 1;\nCOMMIT", 2, "COMMIT"},
		{"VACUUM", "DELETE FROM t;\nVACUUM;\n", 2, "VACUUM"},
		{"vacuum into", "vacuum into 'x.db';\n", 1, "VACUUM"},
		{"ATTACH", "ATTACH DATABASE 'other.db' AS other;\n", 1, "ATTACH"},
		{"DETACH", "SELECT 1;\nDETACH other;\n", 2, "DETACH"},
		{"PRAGMA foreign_keys", "PRAGMA foreign_keys = OFF;\nSELECT 1;\n", 1, "PRAGMA foreign_keys"},
		{"PRAGMA main.foreign_keys=off", "SELECT 1;\nPRAGMA main.foreign_keys=off;\n", 2, "PRAGMA foreign_keys"},
		{"pragma foreign_keys(0)", "pragma foreign_keys(0);\n", 1, "PRAGMA foreign_keys"},
		{"PRAGMA quoted name", `PRAGMA "foreign_keys" = 0;`, 1, "PRAGMA foreign_keys"},
		{"PRAGMA journal_mode", "PRAGMA journal_mode = WAL;\n", 1, "PRAGMA journal_mode"},
		{"PRAGMA synchronous", "PRAGMA synchronous=NORMAL;\n", 1, "PRAGMA synchronous"},
		{"PRAGMA locking_mode", "PRAGMA locking_mode = EXCLUSIVE;\n", 1, "PRAGMA locking_mode"},
		{"PRAGMA temp_store", "PRAGMA temp_store = MEMORY;\n", 1, "PRAGMA temp_store"},
		{"PRAGMA legacy_alter_table", "PRAGMA legacy_alter_table = ON;\n", 1, "PRAGMA legacy_alter_table"},
		{"after a trigger", "CREATE TRIGGER tr AFTER INSERT ON t BEGIN\n  SELECT 1;\nEND;\nCOMMIT;\n", 4, "COMMIT"},
		{"after a string with a semicolon", "INSERT INTO t VALUES ('a;b');\nCOMMIT;\n", 2, "COMMIT"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateMigrationSQL("20260101000001_x.up.sql", c.sql)
			if err == nil {
				t.Fatalf("accepted:\n%s", c.sql)
			}
			msg := err.Error()
			wantPrefix := "20260101000001_x.up.sql:" + strconv.Itoa(c.line) + ": "
			if !strings.HasPrefix(msg, wantPrefix) {
				t.Errorf("error %q does not start with file:line %q", msg, wantPrefix)
			}
			if !strings.Contains(msg, c.keyword) {
				t.Errorf("error %q does not name %q", msg, c.keyword)
			}
		})
	}
}

func TestValidateMigrationSQL_AllowsTriggerBodiesAndStrings(t *testing.T) {
	cases := []struct {
		name string
		sql  string
	}{
		{"plain DDL and DML", "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT);\nINSERT INTO t (v) VALUES ('x');\n"},
		{"trigger with BEGIN..CASE..END..END", `CREATE TABLE log (msg TEXT);
CREATE TRIGGER t_ai AFTER INSERT ON t
BEGIN
  INSERT INTO log (msg) VALUES (CASE WHEN new.v IS NULL THEN 'null' ELSE 'set' END);
  UPDATE t SET v = CASE new.v WHEN 'a' THEN 'A' ELSE new.v END WHERE id = new.id;
END;
INSERT INTO t (v) VALUES ('a');
`},
		{"temp trigger with WHEN CASE..END before BEGIN", `CREATE TEMP TRIGGER IF NOT EXISTS tr BEFORE DELETE ON t
WHEN CASE WHEN old.id > 0 THEN 1 ELSE 0 END
BEGIN
  SELECT RAISE(ROLLBACK, 'no deletes');
END;`},
		{"trigger body ending the file without semicolon", "CREATE TRIGGER tr AFTER UPDATE ON t BEGIN SELECT 1; SELECT 2; END"},
		{"lowercase trigger", "create trigger tr after insert on t begin\n select case when 1 then 2 end;\nend;\n"},
		{"trigger touching columns named begin and end", `CREATE TABLE spans (id INTEGER, "begin" INTEGER, "end" INTEGER);
CREATE TRIGGER spans_fix AFTER INSERT ON spans
BEGIN
  UPDATE spans SET "end" = new.begin WHERE spans.end IS NULL AND id = new.id;
END;`},
		{"keywords in single-quoted strings", "INSERT INTO t (v) VALUES ('BEGIN'), ('COMMIT;'), ('it''s; ROLLBACK');\n"},
		{"keywords in double-quoted identifiers", "CREATE TABLE \"COMMIT\" (\"BEGIN\" TEXT, \"x\"\"y\" TEXT);\nSELECT \"BEGIN\" FROM \"COMMIT\";\n"},
		{"keywords in bracket and backtick identifiers", "CREATE TABLE [END] ([ROLLBACK] TEXT, `SAVEPOINT` TEXT);\n"},
		{"keywords in line comments", "-- BEGIN;\n-- COMMIT;\nSELECT 1; -- ROLLBACK\n"},
		{"keywords in block comments", "/* BEGIN; COMMIT; */ SELECT 1;\n/*\nEND;\nVACUUM;\n*/\n"},
		{"defer_foreign_keys is allowed", "PRAGMA defer_foreign_keys = ON;\nSELECT 1;\n"},
		{"other pragmas are allowed", "PRAGMA user_version = 3;\nPRAGMA main.foreign_key_check;\n"},
		{"directive comment", ForeignKeysOffDirective + "\nCREATE TABLE x (id INTEGER);\n"},
		{"empty statements", ";;\nSELECT 1;;\n"},
		{"blob literal", "INSERT INTO t (b) VALUES (x'00ff');\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := ValidateMigrationSQL("m.up.sql", c.sql); err != nil {
				t.Fatalf("rejected: %v\n%s", err, c.sql)
			}
		})
	}
}

func TestValidateMigrationSQL_UnterminatedLiteral(t *testing.T) {
	err := ValidateMigrationSQL("m.up.sql", "SELECT 1;\nINSERT INTO t VALUES ('oops);\n")
	if err == nil || !strings.Contains(err.Error(), "m.up.sql:2: unterminated string literal") {
		t.Fatalf("err = %v", err)
	}
}

// Up refuses a migration with transaction control before running any
// of it, and records nothing.
func TestUp_RejectsTransactionControl(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "ok", "CREATE TABLE ok (id INTEGER);\n", "DROP TABLE ok;\n")
	e.writeMigration(v2, "sneaky", "CREATE TABLE sneaky (id INTEGER);\nCOMMIT;\nCREATE TABLE after (id INTEGER);\n", "SELECT 1;\n")
	p := e.provider()
	applied, err := p.Up(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "20260101000002_sneaky.up.sql:2: COMMIT") {
		t.Fatalf("Up: err = %v, want a COMMIT rejection naming file and line", err)
	}
	if len(applied) != 1 {
		t.Fatalf("applied = %+v, want v1 only", applied)
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('sneaky', 'after')"); n != 0 {
		t.Fatal("the rejected migration ran")
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM peng_migrations"); n != 1 {
		t.Fatalf("peng_migrations rows = %d, want 1", n)
	}
}

// SQLite's tokenizer recognises keywords in ASCII only: to SQLite caſe
// (U+017F) and begın (U+0131) are identifiers. The trigger-body
// splitter must agree, or a word Unicode case mapping turns into CASE
// opens a CASE SQLite does not see, the body's END closes only that,
// and every later statement hides inside the "body" unchecked.
func TestValidateMigrationSQL_StructureKeywordsFoldASCIIOnly(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want string // "" when the SQL must be accepted
	}{
		{"caſe alias in a trigger body hides a later COMMIT",
			"CREATE TABLE x(a); CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT 1 AS caſe; END; COMMIT;",
			"m.up.sql:1: COMMIT is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"caſe column in a trigger body hides a later BEGIN",
			"CREATE TRIGGER tr AFTER INSERT ON x BEGIN\n  SELECT caſe FROM x;\nEND;\nBEGIN;\n",
			"m.up.sql:4: BEGIN is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"caſe in WHEN before the body's BEGIN",
			"CREATE TRIGGER tr AFTER INSERT ON x WHEN caſe BEGIN SELECT 1; END;\nCOMMIT;",
			"m.up.sql:2: COMMIT is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"begın does not open the body",
			"CREATE TRIGGER tr AFTER INSERT ON x begın SELECT 1;\nEND;",
			"m.up.sql:2: END is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"trıgger does not make a trigger",
			"create trıgger t begin select 1;\ncommit;\nend;",
			"m.up.sql:2: COMMIT is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"temp trıgger does not make a trigger",
			"CREATE TEMP TRıGGER t BEGIN SELECT 1;\nROLLBACK;\nEND;",
			"m.up.sql:2: ROLLBACK is not allowed in a migration: peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control"},
		{"non-ASCII word at an END position does not close the body",
			"CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT 1; endı; END;\nSELECT 2;", ""},
		{"real CASE and caſe together",
			"CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT CASE caſe WHEN 1 THEN 2 END; END;\nSELECT 2;", ""},
		{"begın inside the body changes nothing",
			"CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT begın; END;\nSELECT 2;", ""},
		// Transaction control keeps Unicode case mapping: stricter only.
		{"commıt outside a trigger", "SELECT 1 AS caſe;\ncommıt;", "m.up.sql:2: COMMIT is not allowed"},
		{"begın outside a trigger", "SELECT 1;\nbegın;", "m.up.sql:2: BEGIN is not allowed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateMigrationSQL("m.up.sql", c.sql)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("rejected: %v\n%s", err, c.sql)
			case c.want != "" && err == nil:
				t.Fatalf("accepted, want %q\n%s", c.want, c.sql)
			case c.want != "" && !strings.HasPrefix(err.Error(), c.want):
				t.Fatalf("err = %q, want prefix %q", err, c.want)
			}
		})
	}
}

// The repro end to end: without the fix the body's COMMIT ended peng's
// transaction, the bookkeeping row was written in autocommit and the
// failed migration stayed recorded as applied.
func TestUp_RejectsCommitHiddenByNonASCIICase(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "hidden", "CREATE TABLE x(a); CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT 1 AS caſe; END; COMMIT;\n", "DROP TABLE x;\n")
	applied, err := e.provider().Up(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "20260101000001_hidden.up.sql:1: COMMIT is not allowed") {
		t.Fatalf("Up: err = %v, want a COMMIT rejection", err)
	}
	if len(applied) != 0 {
		t.Fatalf("applied = %+v, want none", applied)
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'x'"); n != 0 {
		t.Fatal("the rejected migration ran")
	}
}
