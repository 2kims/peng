package sqlite

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/2kims/peng"
)

func TestRunSQL_TypedValuesAndColumns(t *testing.T) {
	e := newTestEnv(t)
	e.exec(e.helperDB(), `CREATE TABLE things (
		id INTEGER PRIMARY KEY, name VARCHAR(20), price REAL, raw BLOB, txt_blob BLOB, empty TEXT)`)
	e.exec(e.helperDB(), `INSERT INTO things VALUES (1, 'a', 1.5, x'00ff10', CAST('hello' AS BLOB), NULL)`)
	p := e.provider()

	res, err := p.RunSQL(testCtx(t), "SELECT id, name, price, raw, txt_blob, empty, id + 1 AS expr FROM things", 0)
	if err != nil {
		t.Fatal(err)
	}
	wantCols := []peng.SQLColumn{
		{Name: "id", DBType: "INTEGER"}, {Name: "name", DBType: "VARCHAR(20)"}, {Name: "price", DBType: "REAL"},
		{Name: "raw", DBType: "BLOB"}, {Name: "txt_blob", DBType: "BLOB"}, {Name: "empty", DBType: "TEXT"},
		{Name: "expr", DBType: ""},
	}
	if !reflect.DeepEqual(res.Columns, wantCols) {
		t.Fatalf("columns = %+v\nwant      %+v", res.Columns, wantCols)
	}
	want := []any{int64(1), "a", 1.5, `\x00ff10`, "hello", nil, int64(2)}
	if len(res.Rows) != 1 || !reflect.DeepEqual(res.Rows[0], want) {
		t.Fatalf("rows = %#v, want [%#v]", res.Rows, want)
	}
	if res.RowsAffected != 0 || res.Truncated {
		t.Fatalf("SELECT: rows_affected %d truncated %v", res.RowsAffected, res.Truncated)
	}
}

func TestRunSQL_WriteOnMissingDatabaseFails(t *testing.T) {
	e := newTestEnv(t)
	p := e.provider()
	_, err := p.RunSQL(testCtx(t), "CREATE TABLE n (v INTEGER)", 0)
	if !errors.Is(err, ErrDatabaseNotFound) || !strings.Contains(err.Error(), "does not exist yet; run `peng up` first") {
		t.Fatalf("CREATE TABLE on a missing database: err = %v, want the database to be reported as not existing yet", err)
	}
	if _, err := os.Stat(e.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RunSQL created the database file (err %v)", err)
	}
}

func TestRunSQL_RowsAffectedOnExistingDatabase(t *testing.T) {
	e := newTestEnv(t)
	e.exec(e.helperDB(), "CREATE TABLE n (v INTEGER)")
	p := e.provider()
	ctx := testCtx(t)

	res, err := p.RunSQL(ctx, "INSERT INTO n VALUES (1), (2), (3)", 0)
	if err != nil || res.RowsAffected != 3 {
		t.Fatalf("INSERT = %+v, %v; want 3 rows affected", res, err)
	}
	// DDL after DML must not report the previous statement's count.
	res, err = p.RunSQL(ctx, "CREATE TABLE m (v INTEGER)", 0)
	if err != nil || res.RowsAffected != 0 || res.Rows == nil {
		t.Fatalf("CREATE TABLE = %+v, %v; want 0 rows affected and an empty row list", res, err)
	}
	res, err = p.RunSQL(ctx, "INSERT INTO n VALUES (4) RETURNING v", 0)
	if err != nil || len(res.Rows) != 1 || res.Rows[0][0] != int64(4) {
		t.Fatalf("INSERT RETURNING = %+v, %v", res, err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM n"); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}
}

func TestRunSQL_ErrorsAreSQLErrors(t *testing.T) {
	e := newTestEnv(t)
	e.exec(e.helperDB(), "CREATE TABLE u (id INTEGER PRIMARY KEY, v TEXT NOT NULL)")
	e.exec(e.helperDB(), "INSERT INTO u VALUES (1, 'a')")
	p := e.provider()
	cases := []struct {
		sql, code, msg string
	}{
		{"SELEC 1", "SQLITE_ERROR", "syntax error"},
		{"SELECT * FROM missing", "SQLITE_ERROR", "no such table: missing"},
		{"INSERT INTO u VALUES (1, 'b')", "SQLITE_CONSTRAINT_PRIMARYKEY", "UNIQUE constraint failed: u.id"},
		{"INSERT INTO u VALUES (2, NULL)", "SQLITE_CONSTRAINT_NOTNULL", "NOT NULL constraint failed: u.v"},
	}
	for _, c := range cases {
		res, err := p.RunSQL(testCtx(t), c.sql, 0)
		var se *peng.SQLError
		if !errors.As(err, &se) {
			t.Errorf("%s: err = %v (%T), result %+v; want *peng.SQLError", c.sql, err, err, res)
			continue
		}
		if se.Code != c.code || !strings.Contains(se.Message, c.msg) {
			t.Errorf("%s: SQLError{Code: %q, Message: %q}, want code %q and message containing %q", c.sql, se.Code, se.Message, c.code, c.msg)
		}
		if strings.HasSuffix(se.Message, ")") {
			t.Errorf("%s: message %q keeps the driver's numeric code suffix", c.sql, se.Message)
		}
	}
}

func TestResultCodeName(t *testing.T) {
	for code, want := range map[int]string{
		1:           "SQLITE_ERROR",
		5:           "SQLITE_BUSY",
		1555:        "SQLITE_CONSTRAINT_PRIMARYKEY",
		787:         "SQLITE_CONSTRAINT_FOREIGNKEY",
		19 | 200<<8: "SQLITE_CONSTRAINT(51219)",
		999:         "SQLITE(999)",
	} {
		if got := resultCodeName(code); got != want {
			t.Errorf("resultCodeName(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestProvider_CloseTwiceAndUseAfterClose(t *testing.T) {
	e := newTestEnv(t)
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	p.Close()
	p.Close()
	if _, err := p.Status(testCtx(t)); err == nil {
		t.Fatal("Status after Close succeeded")
	}
	if _, err := p.Up(testCtx(t)); err == nil {
		t.Fatal("Up after Close succeeded")
	}
}

func TestNewProvider_Validates(t *testing.T) {
	if _, err := NewProvider(peng.Config{Dialect: peng.DialectPostgres}, "app.db"); err == nil {
		t.Error("accepted a postgres config")
	}
	if _, err := NewProvider(peng.Config{Dialect: peng.DialectSQLite}, ":memory:"); err == nil {
		t.Error("accepted an in-memory DSN")
	}
	if _, err := NewProvider(peng.Config{Dialect: peng.DialectSQLite}, "app.db", WithStore(nil)); err == nil {
		t.Error("accepted a nil store")
	}
	p, err := NewProvider(peng.Config{Dialect: peng.DialectSQLite}, "app.db")
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.Dialect() != peng.DialectSQLite || p.LockKind() != "file" {
		t.Fatalf("Dialect/LockKind = %q/%q", p.Dialect(), p.LockKind())
	}
	if c := p.Config(); c.MigrationsDir != peng.DefaultMigrationsDir || c.SeedsDir != peng.DefaultSeedsDir {
		t.Fatalf("defaults not applied: %+v", c)
	}
}
