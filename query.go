package gindog

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// QueryParam is one @name entry documented in a query file's header.
type QueryParam struct {
	Name        string
	Type        string // optional type hint (e.g. "uuid", "text")
	Description string
}

// QueryDef is a parsed .gindog/queries/<name>.sql file.
type QueryDef struct {
	Name        string
	Description string
	Params      []QueryParam
	SQL         string // raw SQL with @param references
}

// QueryResult holds the output rows from RunQuery.
type QueryResult struct {
	Columns []string
	Rows    [][]string
}

var (
	queryDescRe  = regexp.MustCompile(`^--\s+description:\s*(.+)$`)
	queryParamRe = regexp.MustCompile(`^--\s+@(\w+)(?:\s+(\S+)(?:\s+(.+))?)?$`)
	atParamRe    = regexp.MustCompile(`@(\w+)`)
)

// ParseQueryFile reads a .gindog/queries/<name>.sql file and returns
// the parsed QueryDef.
//
// File format:
//
//	-- description: one-line summary
//	-- @param_name  type  Human-readable description
//	-- @other_param text  Another param
//
//	SELECT ... WHERE col = @param_name AND other = @other_param;
//
// The header block is any leading run of comment lines. The first
// blank line ends the header; everything after it is the SQL body.
func ParseQueryFile(path string) (*QueryDef, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open query file %s: %w", path, err)
	}
	defer f.Close()

	name := strings.TrimSuffix(filepath.Base(path), ".sql")
	qd := &QueryDef{Name: name}

	scanner := bufio.NewScanner(f)
	var sqlLines []string
	inHeader := true

	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if inHeader {
			if trimmed == "" {
				inHeader = false
				continue
			}
			if strings.HasPrefix(trimmed, "--") {
				if m := queryDescRe.FindStringSubmatch(trimmed); m != nil {
					qd.Description = strings.TrimSpace(m[1])
					continue
				}
				if m := queryParamRe.FindStringSubmatch(trimmed); m != nil {
					qd.Params = append(qd.Params, QueryParam{
						Name:        m[1],
						Type:        strings.TrimSpace(m[2]),
						Description: strings.TrimSpace(m[3]),
					})
					continue
				}
				continue
			}
			// Non-comment, non-blank line: header is over, treat as SQL.
			inHeader = false
		}
		sqlLines = append(sqlLines, line)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read query file %s: %w", path, err)
	}

	qd.SQL = strings.TrimSpace(strings.Join(sqlLines, "\n"))
	return qd, nil
}

// DiscoverQueries walks dir for *.sql files and parses each one.
// Returns them sorted alphabetically by name. A non-existent dir
// returns an empty slice with no error.
func DiscoverQueries(dir string) ([]*QueryDef, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read queries dir %s: %w", dir, err)
	}

	var out []*QueryDef
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		qd, err := ParseQueryFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out = append(out, qd)
	}
	return out, nil
}

// BuildSQL substitutes @param_name references in the SQL with $1, $2,
// ... positional parameters in the order they appear in Params, and
// returns the substituted SQL and the corresponding argument slice.
// Returns an error if a required param is missing from values.
func (qd *QueryDef) BuildSQL(values map[string]string) (sql string, args []any, err error) {
	pos := make(map[string]int, len(qd.Params))
	args = make([]any, len(qd.Params))
	for i, p := range qd.Params {
		v, ok := values[p.Name]
		if !ok {
			return "", nil, fmt.Errorf("missing value for @%s", p.Name)
		}
		pos[p.Name] = i + 1
		args[i] = v
	}

	sql = atParamRe.ReplaceAllStringFunc(qd.SQL, func(m string) string {
		name := m[1:] // strip leading @
		if n, ok := pos[name]; ok {
			return fmt.Sprintf("$%d", n)
		}
		return m
	})
	return sql, args, nil
}
