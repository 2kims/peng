package peng

import (
	"strings"
	"testing"
)

func TestDialectFromDSN(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@localhost:5432/db?sslmode=disable": DialectPostgres,
		"postgresql://localhost/db":                        DialectPostgres,
		"host=localhost dbname=app user=me":                DialectPostgres,
		"user=app application_name=client.db":              DialectPostgres,
		"sqlite:dev.db":                                    DialectSQLite,
		"sqlite:///abs/dev.db":                             DialectSQLite,
		"sqlite3:dev.db":                                   DialectSQLite,
		"file:dev.db?_pragma=foreign_keys(1)":              DialectSQLite,
		"./data/app.sqlite":                                DialectSQLite,
		"/abs/app.sqlite3":                                 DialectSQLite,
		"dev.db?cache=shared":                              DialectSQLite,
	}
	for dsn, want := range cases {
		got, err := DialectFromDSN(dsn)
		if err != nil || got != want {
			t.Errorf("DialectFromDSN(%q) = %q, %v; want %q", dsn, got, err, want)
		}
	}
	for _, bad := range []string{"", "mysql://x", "app"} {
		if got, err := DialectFromDSN(bad); err == nil {
			t.Errorf("DialectFromDSN(%q) = %q, want error", bad, got)
		}
	}
	_, err := DialectFromDSN("mysql://user:secret@host/db")
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("error must not leak the password: %v", err)
	}
}

func TestConfigValidate_SQLite(t *testing.T) {
	if err := (Config{Dialect: DialectSQLite}).Validate(); err != nil {
		t.Errorf("sqlite should validate: %v", err)
	}
	if err := (Config{Dialect: "mysql"}).Validate(); err == nil {
		t.Error("unknown dialect should fail")
	}
}
