package sqlite

import (
	"strings"
	"testing"
)

// PRAGMA foreign_key_check reports main tables only, so the snapshot
// reads their foreign keys and primary keys from main as well. A TEMP
// table of the same name, created by an FK-off migration, must not take
// their place (an unqualified pragma_foreign_key_list or pragma_table_info
// looks in TEMP first).
func TestUp_ForeignKeysOffTempTableDoesNotShadowMain(t *testing.T) {
	for _, tc := range []struct{ name, schema, orphan, temp, newOrphan, want string }{
		{
			name:      "rowid child",
			schema:    "CREATE TABLE par (id INTEGER PRIMARY KEY);\nCREATE TABLE c (p REFERENCES par (id));\n",
			orphan:    "INSERT INTO c (p) VALUES (777)",
			temp:      "CREATE TEMP TABLE c (z);\n",
			newOrphan: "INSERT INTO main.c (p) VALUES (888);\n",
			want:      "c(p) = (888) → par;",
		},
		{
			name:      "WITHOUT ROWID child of an implicit primary key",
			schema:    "CREATE TABLE pp (id INTEGER PRIMARY KEY);\nCREATE TABLE w (k INTEGER PRIMARY KEY, p REFERENCES pp) WITHOUT ROWID;\n",
			orphan:    "INSERT INTO w (k, p) VALUES (1, 777)",
			temp:      "CREATE TEMP TABLE pp (z TEXT PRIMARY KEY);\n",
			newOrphan: "INSERT INTO main.w (k, p) VALUES (2, 888);\n",
			want:      "w(p) = (888) → pp;",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeMigration(v1, "schema", tc.schema, "SELECT 1;\n")
			p := e.provider()
			if _, err := p.Up(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			e.insertOrphans(tc.orphan)

			e.writeMigration(v2, "temp",
				ForeignKeysOffDirective+"\n"+tc.temp+"CREATE TABLE marker (id INTEGER);\n",
				"SELECT 1;\n")
			if _, err := p.Up(testCtx(t)); err != nil {
				t.Fatalf("FK-off migration creating a TEMP table named like a main table: %v", err)
			}

			e.writeMigration(v3, "new_orphan",
				ForeignKeysOffDirective+"\n"+strings.Replace(tc.temp, "TEMP TABLE", "TEMP TABLE IF NOT EXISTS", 1)+tc.newOrphan,
				"SELECT 1;\n")
			_, err := p.Up(testCtx(t))
			if err == nil || !strings.Contains(err.Error(), "new foreign key violation(s): "+tc.want) {
				t.Fatalf("new orphan beside a shadowing TEMP table: err = %v", err)
			}
		})
	}
}
