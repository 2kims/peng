package sqlite

import (
	"fmt"
	"strings"
)

// ValidateMigrationSQL rejects SQL that cannot run inside the
// transaction peng wraps around every migration file (design decision
// D4): top-level transaction control (BEGIN, COMMIT, END, ROLLBACK,
// SAVEPOINT, RELEASE), VACUUM, ATTACH/DETACH, and PRAGMAs that are
// no-ops or errors inside a transaction. A user COMMIT would end peng's
// transaction underneath it, so the bookkeeping row would be written
// in autocommit mode and a failure afterwards could not be rolled
// back.
//
// It understands comments (-- and /* */), string literals ('...'),
// quoted identifiers ("...", [...] and `...`) and trigger bodies:
// BEGIN ... END inside CREATE TRIGGER, including CASE ... END inside
// the body, is allowed. file names the file in error messages, which
// also give the line of the offending keyword.
func ValidateMigrationSQL(file, sql string) error {
	return validateTxSQL(file, sql, "migration")
}

// validateTxSQL is ValidateMigrationSQL for any file peng runs in its
// own transaction; what ("migration", "seed") names it in errors.
func validateTxSQL(file, sql, what string) error {
	toks, err := lexSQL(file, sql)
	if err != nil {
		return err
	}
	for _, st := range splitStatements(toks) {
		if err := checkStatement(file, what, st); err != nil {
			return err
		}
	}
	return nil
}

// rejectedPragmas are PRAGMAs that have no effect, or fail, inside a
// transaction, or whose effect would silently not apply to the
// migration. defer_foreign_keys is not listed: it works in a
// transaction.
var rejectedPragmas = map[string]string{
	"foreign_keys":       "it is a no-op inside a transaction; put `" + ForeignKeysOffDirective + "` on the first line instead",
	"journal_mode":       "the journal mode cannot be changed inside a transaction",
	"synchronous":        "the safety level cannot be changed inside a transaction",
	"locking_mode":       "the locking mode cannot be changed safely inside a transaction",
	"temp_store":         "temp_store cannot be changed inside a transaction",
	"legacy_alter_table": "it would change ALTER TABLE semantics for the rest of the connection",
	"auto_vacuum":        "it only takes effect after VACUUM, which cannot run inside a transaction",
	"page_size":          "it only takes effect after VACUUM, which cannot run inside a transaction",
	"writable_schema":    "editing sqlite_schema directly is not supported in migrations",
}

// checkStatement rejects one top-level statement if it is not allowed.
func checkStatement(file, what string, st []sqlToken) error {
	if len(st) == 0 || st[0].kind != tokWord {
		return nil
	}
	first := st[0]
	kw := strings.ToUpper(first.text)
	kind := what
	fail := func(t sqlToken, what, why string) error {
		return fmt.Errorf("%s:%d: %s is not allowed in a %s: %s", file, t.line, what, kind, why)
	}
	switch kw {
	case "BEGIN", "COMMIT", "END", "ROLLBACK", "SAVEPOINT", "RELEASE":
		return fail(first, kw, "peng runs every "+kind+" in its own transaction (with its bookkeeping row); remove the transaction control")
	case "VACUUM":
		return fail(first, kw, "VACUUM cannot run inside a transaction")
	case "ATTACH", "DETACH":
		return fail(first, kw, "databases cannot be attached or detached inside a transaction")
	case "PRAGMA":
		name, nameTok := pragmaName(st)
		if why, bad := rejectedPragmas[name]; bad {
			return fail(nameTok, "PRAGMA "+name, why)
		}
	}
	return nil
}

// pragmaName returns the lower-cased PRAGMA name of a PRAGMA
// statement, skipping an optional schema qualifier (PRAGMA
// main.foreign_keys).
func pragmaName(st []sqlToken) (string, sqlToken) {
	if len(st) < 2 {
		return "", st[0]
	}
	i := 1
	if len(st) >= 4 && st[2].kind == tokPunct && st[2].text == "." {
		i = 3
	}
	t := st[i]
	if t.kind != tokWord && t.kind != tokQuotedIdent {
		return "", t
	}
	return strings.ToLower(t.value()), t
}

// ── statement splitting ──────────────────────────────────────────

// splitStatements splits tokens at top-level semicolons. Inside a
// CREATE TRIGGER statement, semicolons between the body's BEGIN and
// its matching END belong to the body.
func splitStatements(toks []sqlToken) [][]sqlToken {
	var (
		out     [][]sqlToken
		cur     []sqlToken
		trigger bool // current statement is CREATE [TEMP] TRIGGER
		inBody  bool // between the trigger body's BEGIN and END
		depth   int  // open CASE expressions (in a trigger statement)
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
		}
		cur, trigger, inBody, depth = nil, false, false, 0
	}
	for i, t := range toks {
		if t.kind == tokPunct && t.text == ";" && (!trigger || !inBody) {
			flush()
			continue
		}
		cur = append(cur, t)
		if len(cur) <= 4 && !trigger && isCreateTrigger(cur) {
			trigger = true
		}
		if !trigger || !isKeyword(toks, i) {
			continue
		}
		switch strings.ToUpper(t.text) {
		case "CASE":
			depth++
		case "BEGIN":
			if !inBody && depth == 0 {
				inBody = true
			}
		case "END":
			switch {
			case depth > 0:
				depth--
			case inBody && endsStatement(toks, i+1):
				// The body's END is followed by the statement's ";"
				// (or the end of the file); any other END at depth 0
				// is a column named "end".
				inBody = false
			}
		}
	}
	flush()
	return out
}

// endsStatement reports whether toks[i] is a ";" or past the end.
func endsStatement(toks []sqlToken, i int) bool {
	return i >= len(toks) || (toks[i].kind == tokPunct && toks[i].text == ";")
}

// isCreateTrigger reports whether a statement's leading tokens are
// CREATE [TEMP|TEMPORARY] TRIGGER.
func isCreateTrigger(st []sqlToken) bool {
	var words []string
	for _, t := range st {
		if t.kind != tokWord {
			return false
		}
		words = append(words, strings.ToUpper(t.text))
	}
	if len(words) < 2 || words[0] != "CREATE" {
		return false
	}
	if words[1] == "TRIGGER" {
		return true
	}
	return len(words) >= 3 && (words[1] == "TEMP" || words[1] == "TEMPORARY") && words[2] == "TRIGGER"
}

// isKeyword reports whether the bare word at toks[i] is used as a
// keyword rather than an identifier: SQLite lets many keywords (BEGIN,
// END, ...) name columns, but then they are qualified (t.end) or
// qualify something (end.x).
func isKeyword(toks []sqlToken, i int) bool {
	if toks[i].kind != tokWord {
		return false
	}
	if i > 0 && toks[i-1].kind == tokPunct && toks[i-1].text == "." {
		return false
	}
	if i+1 < len(toks) && toks[i+1].kind == tokPunct && toks[i+1].text == "." {
		return false
	}
	return true
}

// ── lexer ────────────────────────────────────────────────────────

type tokKind int

const (
	tokWord        tokKind = iota // keyword or bare identifier
	tokQuotedIdent                // "x", [x] or `x`
	tokString                     // 'x'
	tokPunct                      // ; . ( ) and other operators
	tokOther                      // numbers, parameters, blobs
)

type sqlToken struct {
	kind tokKind
	text string
	line int
}

// value returns a quoted identifier without its quotes.
func (t sqlToken) value() string {
	if t.kind != tokQuotedIdent || len(t.text) < 2 {
		return t.text
	}
	inner := t.text[1 : len(t.text)-1]
	switch t.text[0] {
	case '"':
		return strings.ReplaceAll(inner, `""`, `"`)
	case '`':
		return strings.ReplaceAll(inner, "``", "`")
	}
	return inner
}

// lexSQL tokenizes sql, dropping whitespace and comments. An
// unterminated string, identifier or block comment is an error.
func lexSQL(file, sql string) ([]sqlToken, error) {
	var toks []sqlToken
	line := 1
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				// SQLite accepts a block comment that runs to the end
				// of the input.
				line += strings.Count(sql[i:], "\n")
				i = n
				continue
			}
			line += strings.Count(sql[i:i+2+end+2], "\n")
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`' || c == '[':
			closer := c
			if c == '[' {
				closer = ']'
			}
			start, startLine := i, line
			i++
			closed := false
			for i < n {
				if sql[i] == '\n' {
					line++
				}
				if sql[i] == closer {
					// A doubled quote is an escaped quote ([...] has no
					// escape).
					if closer != ']' && i+1 < n && sql[i+1] == closer {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, fmt.Errorf("%s:%d: unterminated %s", file, startLine, quoteName(c))
			}
			kind := tokQuotedIdent
			if c == '\'' {
				kind = tokString
			}
			toks = append(toks, sqlToken{kind: kind, text: sql[start:i], line: startLine})
		case isWordStart(c):
			start := i
			for i < n && isWordPart(sql[i]) {
				i++
			}
			// x'..' / X'..' is a blob literal, not a word.
			if i-start == 1 && (c == 'x' || c == 'X') && i < n && sql[i] == '\'' {
				end := strings.IndexByte(sql[i+1:], '\'')
				if end < 0 {
					return nil, fmt.Errorf("%s:%d: unterminated blob literal", file, line)
				}
				i += end + 2
				toks = append(toks, sqlToken{kind: tokOther, text: sql[start:i], line: line})
				continue
			}
			toks = append(toks, sqlToken{kind: tokWord, text: sql[start:i], line: line})
		case c >= '0' && c <= '9':
			start := i
			for i < n && (isWordPart(sql[i]) || sql[i] == '.') {
				i++
			}
			toks = append(toks, sqlToken{kind: tokOther, text: sql[start:i], line: line})
		case c == '?' || c == ':' || c == '@' || c == '$':
			start := i
			i++
			for i < n && isWordPart(sql[i]) {
				i++
			}
			toks = append(toks, sqlToken{kind: tokOther, text: sql[start:i], line: line})
		default:
			toks = append(toks, sqlToken{kind: tokPunct, text: string(c), line: line})
			i++
		}
	}
	return toks, nil
}

func quoteName(c byte) string {
	switch c {
	case '\'':
		return "string literal"
	default:
		return "quoted identifier"
	}
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordPart(c byte) bool { return isWordStart(c) || (c >= '0' && c <= '9') || c == '$' }
