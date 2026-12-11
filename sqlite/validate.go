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
// migration. defer_foreign_keys works in a transaction and is checked
// separately: only turning it on is allowed.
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
	// Unicode case mapping (commıt is a COMMIT), unlike SQLite: it only
	// rejects more, since a word that is a keyword only under Unicode
	// mapping is an identifier to SQLite, and a statement starting with
	// it cannot be transaction control.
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
		name, nameTok, idx := pragmaName(st)
		if why, bad := rejectedPragmas[name]; bad {
			return fail(nameTok, "PRAGMA "+name, why)
		}
		if name == "defer_foreign_keys" {
			v, ok := pragmaValue(st, idx)
			if !ok || !onValues[v] {
				return fail(nameTok, "PRAGMA defer_foreign_keys "+pragmaValueText(st, idx), "only `PRAGMA defer_foreign_keys = ON` is allowed (it lasts until the migration's transaction ends)")
			}
		}
	}
	return nil
}

// onValues are the spellings of a true boolean PRAGMA value, lower-cased
// and unquoted.
var onValues = map[string]bool{"on": true, "1": true, "true": true, "yes": true}

// pragmaName returns the lower-cased, unquoted PRAGMA name of a PRAGMA
// statement, its token and its index, skipping an optional schema
// qualifier (PRAGMA main.foreign_keys). Names may be bare or quoted in
// any of SQLite's styles ('x', "x", [x], `x`).
func pragmaName(st []sqlToken) (string, sqlToken, int) {
	if len(st) < 2 {
		return "", st[0], 0
	}
	i := 1
	if len(st) >= 4 && st[2].isPunct(".") {
		i = 3
	}
	t := st[i]
	if !t.isName() {
		return "", t, i
	}
	return strings.ToLower(t.value()), t, i
}

// pragmaValue returns the lower-cased, unquoted value of a PRAGMA
// statement whose name is at st[idx]: the v of `= v` or `(v)`. ok is
// false for any other shape, including no value at all.
func pragmaValue(st []sqlToken, idx int) (string, bool) {
	rest := st[idx+1:]
	var v sqlToken
	switch {
	case len(rest) == 2 && rest[0].isPunct("="):
		v = rest[1]
	case len(rest) == 3 && rest[0].isPunct("(") && rest[2].isPunct(")"):
		v = rest[1]
	default:
		return "", false
	}
	if !v.isName() && v.kind != tokOther {
		return "", false
	}
	return strings.ToLower(v.value()), true
}

// pragmaValueText is the source text after a PRAGMA's name, for error
// messages.
func pragmaValueText(st []sqlToken, idx int) string {
	parts := make([]string, 0, len(st)-idx-1)
	for _, t := range st[idx+1:] {
		parts = append(parts, t.text)
	}
	return strings.Join(parts, "")
}

// ── statement splitting ──────────────────────────────────────────

// splitStatements splits tokens at top-level semicolons. Inside a
// CREATE TRIGGER statement, semicolons between the body's BEGIN and
// its matching END belong to the body.
//
// The words that decide structure (CREATE [TEMP|TEMPORARY] TRIGGER,
// CASE, BEGIN, END) are compared with ASCII-only case folding, as
// SQLite's tokenizer recognises keywords: to SQLite "caſe" (U+017F) is
// an identifier, and taking it for CASE would let the body's END close
// only that CASE and hide every later statement, COMMIT included, in
// the body. checkStatement keeps Unicode folding, which there can only
// reject more.
func splitStatements(toks []sqlToken) [][]sqlToken {
	var (
		out       [][]sqlToken
		cur       []sqlToken
		trigger   bool // current statement is CREATE [TEMP] TRIGGER
		inBody    bool // between the trigger body's BEGIN and END
		stmtStart bool // in the body, the next token starts a statement
		depth     int  // open CASE expressions (in a trigger statement)
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
		}
		cur, trigger, inBody, stmtStart, depth = nil, false, false, false, 0
	}
	for i, t := range toks {
		semi := t.isPunct(";")
		if semi && (!trigger || !inBody) {
			flush()
			continue
		}
		cur = append(cur, t)
		if len(cur) <= 4 && !trigger && isCreateTrigger(cur) {
			trigger = true
		}
		if !trigger {
			continue
		}
		if semi {
			// A ";" inside the body ends one of its statements.
			stmtStart = true
			continue
		}
		atStart := stmtStart
		stmtStart = false
		if !isKeyword(toks, i) {
			continue
		}
		switch upperASCII(t.text) {
		case "CASE":
			depth++
		case "BEGIN":
			if !inBody && depth == 0 {
				inBody = true
				stmtStart = true
			}
		case "END":
			switch {
			case inBody && atStart && depth == 0:
				// The body's END stands where a statement would start;
				// an END anywhere else in the body is a CASE's END or a
				// column named "end" (SELECT end;).
				inBody = false
			case depth > 0:
				depth--
			}
		}
	}
	flush()
	return out
}

// isCreateTrigger reports whether a statement's leading tokens are
// CREATE [TEMP|TEMPORARY] TRIGGER.
func isCreateTrigger(st []sqlToken) bool {
	var words []string
	for _, t := range st {
		if t.kind != tokWord {
			return false
		}
		words = append(words, upperASCII(t.text))
	}
	if len(words) < 2 || words[0] != "CREATE" {
		return false
	}
	if words[1] == "TRIGGER" {
		return true
	}
	return len(words) >= 3 && (words[1] == "TEMP" || words[1] == "TEMPORARY") && words[2] == "TRIGGER"
}

// upperASCII upper-cases the ASCII letters of s and keeps every other
// byte, as SQLite does when it looks a word up as a keyword.
func upperASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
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

func (t sqlToken) isPunct(p string) bool { return t.kind == tokPunct && t.text == p }

// isName reports whether t can be a name: a bare word, a quoted
// identifier or (SQLite accepts it in many places) a string literal.
func (t sqlToken) isName() bool {
	return t.kind == tokWord || t.kind == tokQuotedIdent || t.kind == tokString
}

// value returns a quoted identifier or string literal without its
// quotes.
func (t sqlToken) value() string {
	if (t.kind != tokQuotedIdent && t.kind != tokString) || len(t.text) < 2 {
		return t.text
	}
	inner := t.text[1 : len(t.text)-1]
	switch t.text[0] {
	case '"':
		return strings.ReplaceAll(inner, `""`, `"`)
	case '`':
		return strings.ReplaceAll(inner, "``", "`")
	case '\'':
		return strings.ReplaceAll(inner, "''", "'")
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
		case strings.HasPrefix(sql[i:], byteOrderMark):
			// A UTF-8 byte order mark is whitespace (SQLite skips it),
			// never part of a word: "\uFEFFCOMMIT" is a COMMIT.
			i += len(byteOrderMark)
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

// byteOrderMark is U+FEFF in UTF-8.
const byteOrderMark = "\uFEFF"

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
