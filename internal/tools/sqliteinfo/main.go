// Command sqliteinfo prints the SQLite version and compile options of
// the driver peng's Go engine uses (modernc.org/sqlite), as JSON. The
// Rust engine's `peng-migrate version` prints the same fields, and the
// sqlite-parity check compares the two.
package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"

	_ "modernc.org/sqlite"
)

func main() {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		fail(err)
	}
	defer db.Close()
	var out struct {
		SQLiteVersion  string   `json:"sqlite_version"`
		CompileOptions []string `json:"compile_options"`
	}
	if err := db.QueryRow("SELECT sqlite_version()").Scan(&out.SQLiteVersion); err != nil {
		fail(err)
	}
	rows, err := db.Query("PRAGMA compile_options")
	if err != nil {
		fail(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			fail(err)
		}
		out.CompileOptions = append(out.CompileOptions, s)
	}
	if err := rows.Err(); err != nil {
		fail(err)
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "sqliteinfo:", err)
	os.Exit(1)
}
