//go:build pengoracle

package difftest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/2kims/peng/sqlite"
)

// Snapshot is the state of a case root at one point: everything the
// harness compares besides the engines' JSON and process endings.
type Snapshot struct {
	// DSNError is set when the case's DSN does not normalize; the
	// database surfaces are then empty.
	DSNError string
	// DBPath is where the database lives (not compared: it contains the
	// root).
	DBPath string
	Exists bool
	// ReadError is set when the database exists but cannot be read.
	ReadError string

	// Bookkeeping is peng_migrations, keyed by version; nil when the
	// table does not exist.
	Bookkeeping map[string]map[string]string
	// Schema is every sqlite_schema row keyed by "<type> <name>".
	Schema map[string]map[string]string
	// Header holds journal_mode, page_size, auto_vacuum, encoding,
	// user_version and integrity_check.
	Header map[string]string
	// Data is every other table's rows, each row rendered with typeof()
	// and quote() of every column, sorted.
	Data map[string][]string
	// Files is the listing of the case root: relative path to
	// "<kind> <perm>" (symlinks: "symlink -> <target>").
	Files map[string]string
}

// excludedFromData are tables compared on another surface.
func excludedFromData(name string) bool {
	return name == "peng_migrations" || strings.HasPrefix(name, "difftest_probe")
}

// dbLocation resolves the database path the engines use for a case.
func dbLocation(dsn, root string) (string, error) {
	normalized, err := sqlite.NormalizeDSN(dsn, root)
	if err != nil {
		return "", err
	}
	return sqlite.Path(normalized)
}

// TakeSnapshot reads the state of root for a case whose DSN is dsn.
// skipDir (relative to root) is left out of the file listing. It never
// writes to the database: the connection is read-only.
func TakeSnapshot(ctx context.Context, root, dsn string, w Window, skip ...string) *Snapshot {
	s := &Snapshot{}
	s.Files = listFiles(root, skip)
	path, err := dbLocation(dsn, root)
	if err != nil {
		s.DSNError = err.Error()
		return s
	}
	s.DBPath = path
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return s
	}
	s.Exists = true
	if err := s.readDB(ctx, path, w); err != nil {
		s.ReadError = err.Error()
	}
	return s
}

// readOnlyDSN opens path read-only through the Go engine's driver.
func readOnlyDSN(path string) string {
	p := filepath.ToSlash(path)
	p = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(p)
	return "file:" + p + "?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
}

func openReadOnly(ctx context.Context, path string) (*sql.DB, error) {
	db, err := sql.Open(sqlite.DriverName, readOnlyDSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func (s *Snapshot) readDB(ctx context.Context, path string, w Window) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := openReadOnly(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	s.Header = map[string]string{}
	for _, p := range []string{"journal_mode", "page_size", "auto_vacuum", "encoding", "user_version"} {
		var v string
		if err := db.QueryRowContext(ctx, "PRAGMA "+p).Scan(&v); err != nil {
			return fmt.Errorf("PRAGMA %s: %w", p, err)
		}
		s.Header[p] = v
	}
	ic, err := queryStrings(ctx, db, "PRAGMA integrity_check")
	if err != nil {
		return err
	}
	s.Header["integrity_check"] = strings.Join(ic, "\n")

	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, coalesce(sql, '<NULL>') FROM main.sqlite_schema`)
	if err != nil {
		return err
	}
	s.Schema = map[string]map[string]string{}
	var tables []string
	for rows.Next() {
		var typ, name, tbl, text string
		if err := rows.Scan(&typ, &name, &tbl, &text); err != nil {
			_ = rows.Close()
			return err
		}
		s.Schema[typ+" "+name] = map[string]string{"tbl_name": tbl, "sql": text}
		if typ == "table" {
			tables = append(tables, name)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	sort.Strings(tables)

	if _, ok := s.Schema["table peng_migrations"]; ok {
		s.Bookkeeping = map[string]map[string]string{}
		rows, err := db.QueryContext(ctx, `SELECT version, name, checksum, applied_at, typeof(applied_at), typeof(duration_ms), duration_ms >= 0 FROM main.peng_migrations`)
		if err != nil {
			return fmt.Errorf("read peng_migrations: %w", err)
		}
		for rows.Next() {
			var version, name, checksum, appliedAt, atType, durType string
			var durOK bool
			if err := rows.Scan(&version, &name, &checksum, &appliedAt, &atType, &durType, &durOK); err != nil {
				_ = rows.Close()
				return err
			}
			s.Bookkeeping[version] = map[string]string{
				"name":        name,
				"checksum":    checksum,
				"applied_at":  atType + ":" + ProjectAppliedAtColumn(appliedAt, w),
				"duration_ms": fmt.Sprintf("%s nonnegative=%t", durType, durOK),
			}
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}

	s.Data = map[string][]string{}
	for _, t := range tables {
		if excludedFromData(t) {
			continue
		}
		dump, err := dumpTable(ctx, db, t)
		if err != nil {
			s.Data[t] = []string{"<unreadable: " + err.Error() + ">"}
			continue
		}
		s.Data[t] = dump
	}
	return nil
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// dumpTable renders every row of t as "typeof:quote|typeof:quote|...",
// sorted so physical order does not matter.
func dumpTable(ctx context.Context, db *sql.DB, t string) ([]string, error) {
	cols, err := queryStrings(ctx, db, `SELECT name FROM pragma_table_xinfo(?) ORDER BY cid`, t)
	if err != nil {
		return nil, err
	}
	if len(cols) == 0 {
		return nil, errors.New("no columns")
	}
	parts := make([]string, len(cols))
	for i, c := range cols {
		q := quoteIdent(c)
		parts[i] = fmt.Sprintf("typeof(%s) || ':' || coalesce(quote(%s), 'NULL')", q, q)
	}
	rows, err := queryStrings(ctx, db, "SELECT "+strings.Join(parts, " || '|' || ")+" FROM main."+quoteIdent(t))
	if err != nil {
		return nil, err
	}
	sort.Strings(rows)
	return rows, nil
}

func queryStrings(ctx context.Context, db *sql.DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		if v.Valid {
			out = append(out, v.String)
		} else {
			out = append(out, "<NULL>")
		}
	}
	return out, rows.Err()
}

// listFiles lists everything under root except the skipped relative
// paths.
func listFiles(root string, skip []string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			rel, _ := filepath.Rel(root, p)
			out[filepath.ToSlash(rel)] = "unreadable"
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		for _, s := range skip {
			if rel == s || strings.HasPrefix(rel, s+"/") {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		info, err := os.Lstat(p)
		if err != nil {
			out[rel] = "unreadable"
			return nil
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out[rel] = "symlink -> " + target
		case info.IsDir():
			out[rel] = fmt.Sprintf("dir %04o", info.Mode().Perm())
		default:
			out[rel] = fmt.Sprintf("file %04o", info.Mode().Perm())
		}
		return nil
	})
	return out
}
