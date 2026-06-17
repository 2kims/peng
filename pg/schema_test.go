package pg

import (
	"strings"
	"testing"
)

func TestSanitizePgDumpOutputStripsPsqlMetacommands(t *testing.T) {
	in := "\\restrict abc\nCREATE TABLE widgets (id bigint);\n\\unrestrict abc\n"
	got := sanitizePgDumpOutput(in, 170000)
	if strings.Contains(got, `\restrict`) || strings.Contains(got, `\unrestrict`) {
		t.Fatalf("psql metacommands should be stripped:\n%s", got)
	}
	if !strings.Contains(got, "CREATE TABLE widgets") {
		t.Fatalf("DDL should be preserved:\n%s", got)
	}
}

func TestSanitizePgDumpOutputStripsUnsupportedGUCs(t *testing.T) {
	in := "SET transaction_timeout = 0;\nCREATE TABLE widgets (id bigint);\n"
	got := sanitizePgDumpOutput(in, 170000)
	if strings.Contains(got, "transaction_timeout") {
		t.Fatalf("PG17 output should not include PG18-only GUC:\n%s", got)
	}
	if !strings.Contains(got, "CREATE TABLE widgets") {
		t.Fatalf("DDL should be preserved:\n%s", got)
	}
}

func TestSanitizePgDumpOutputKeepsSupportedGUCs(t *testing.T) {
	in := "SET transaction_timeout = 0;\nCREATE TABLE widgets (id bigint);\n"
	got := sanitizePgDumpOutput(in, 180000)
	if !strings.Contains(got, "transaction_timeout") {
		t.Fatalf("PG18 output should keep supported GUC:\n%s", got)
	}
}
