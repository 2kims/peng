//go:build pengoracle

// Command a3gen writes rs/peng-core/tests/a3_go_differential.rs: inputs for
// the validator, the foreign-key directive and the empty check, with the
// Go engine's verdicts. The output is deterministic (math/rand seed 24301).
// Regenerate the fixture from the repository root with
//
//	go run -tags pengoracle ./internal/tools/a3gen > rs/peng-core/tests/a3_go_differential.rs
//	cd rs && cargo fmt
package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"strings"

	"github.com/2kims/peng/sqlite"
)

const seed = 24301

var rng = rand.New(rand.NewSource(seed))

func pick(xs []string) string { return xs[rng.Intn(len(xs))] }

// ── validator ─────────────────────────────────────────────────────

var words = []string{
	"BEGIN", "begin", "COMMIT", "commit", "commıt", "END", "end", "ROLLBACK", "SAVEPOINT", "RELEASE",
	"releaſe", "VACUUM", "ATTACH", "DETACH", "PRAGMA", "pragma", "CASE", "case", "caſe", "CREATE",
	"create", "TEMP", "TEMPORARY", "TRIGGER", "trıgger", "SELECT", "foreign_keys", "FOREİGN_KEYS",
	"foreign_Keys", "defer_foreign_keys", "journal_mode", "page_size", "main", "t", "x", "X",
	"on", "off", "yes", "ON", "ſavepoint", "begın", "BEGİN", "\xff", "COMMIT\xef\xbb\xbf", "WHEN",
	"THEN", "ü", "İ", "K", "COMM\xc4IT", "_x$1", "INSERT", "INTO", "VALUES",
}

var puncts = []string{";", ";", ";", ".", ".", "(", ")", "=", ",", "-", "/", "*", "+"}

var others = []string{
	"1", "0", "1.5", "2e3", "x'00'", "X'0\n1'", "?", "?1", ":a", "@b", "$c", "x'", "x''",
}

var quoteds = []string{
	"'", "\"", "`", "[", "]", "'a''b'", "\"x\"\"y\"", "[a]", "`b`", "'on'", "'ON'", "\"foreign_keys\"",
	"[defer_foreign_keys]", "'COMMIT'", "\"main\"", "'a;b'", "'\n'", "`journal_mode`", "'yes'",
	"\"Yes\"", "[true]", "'o''n'",
}

var comments = []string{"--", "-- c\n", "/*", "*/", "/* c */", "/*\n*/", "-- COMMIT\n", "/* ; END; */"}

var spaces = []string{
	" ", " ", " ", "\n", "\t", "\r", "\f", "\v", "\ufeff", "\ufeff\ufeff", " ", "\r\n", "\xef\xbb",
}

func piece() string {
	switch r := rng.Intn(100); {
	case r < 45:
		return pick(words)
	case r < 63:
		return pick(puncts)
	case r < 72:
		return pick(others)
	case r < 84:
		return pick(quoteds)
	case r < 90:
		return pick(comments)
	default:
		return pick(spaces)
	}
}

func soup(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		if i > 0 {
			switch r := rng.Intn(10); {
			case r < 6:
				b.WriteString(" ")
			case r < 8:
				b.WriteString(pick(spaces))
			}
		}
		b.WriteString(piece())
	}
	return b.String()
}

var accepted = []string{
	"SELECT 1", "CREATE TABLE t (a, \"end\", [begin])", "INSERT INTO t VALUES ('COMMIT;', x'00')",
	"PRAGMA user_version = 3", "PRAGMA defer_foreign_keys = ON", "PRAGMA main.foreign_key_check",
	"CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END; SELECT end; END",
	"CREATE TEMP TRIGGER tr BEFORE DELETE ON t WHEN CASE WHEN old.id THEN 1 END BEGIN SELECT RAISE(ABORT, 'x'); END",
	"UPDATE t SET \"end\" = new.begin WHERE t.end IS NULL", "-- COMMIT\nSELECT 2", "/* BEGIN; */ SELECT 3",
}

var rejected = []string{
	"COMMIT", "BEGIN IMMEDIATE", "end transaction", "ROLLBACK TO a", "SAVEPOINT s", "RELEASE s",
	"VACUUM INTO 'x'", "ATTACH 'a' AS b", "DETACH b", "PRAGMA foreign_keys = OFF",
	"PRAGMA main.journal_mode = WAL", "PRAGMA \"synchronous\" = 0", "PRAGMA [main].[temp_store] = 2",
	"PRAGMA defer_foreign_keys = OFF", "PRAGMA defer_foreign_keys", "\ufeffCOMMIT", "commıt",
	"PRAGMA FOREİGN_KEYS = 0", "PRAGMA page_size = 4096", "PRAGMA 'writable_schema' = 1",
}

var triggerHeads = []string{
	"CREATE TRIGGER tr AFTER INSERT ON t", "create temp trigger tr before update on t",
	"CREATE TEMPORARY TRIGGER IF NOT EXISTS tr INSTEAD OF DELETE ON v", "CREATE TRIGGER BEGIN",
	"CREATE \"TRIGGER\" tr", "CREATE TEMP TABLE tr", "CREATE TRIGGER t.x AFTER INSERT ON t WHEN CASE WHEN 1 THEN 2 END",
}

var bodyBits = []string{
	"SELECT 1;", "SELECT CASE WHEN 1 THEN 2 END;", "SELECT end;", "SELECT t.end;", "SELECT end.x;",
	"CASE", "END", "END;", "BEGIN", "SELECT CASE CASE 1 END END;", "COMMIT;", ";", "UPDATE t SET a = 1;",
	"SELECT 'END;';", "SELECT \"END\";", "-- END;\n", "/* END; */", "SELECT caſe when 1 then 2 end;",
}

func trigger() string {
	var b strings.Builder
	b.WriteString(pick(triggerHeads))
	b.WriteString(" BEGIN ")
	for i, n := 0, rng.Intn(5); i < n; i++ {
		b.WriteString(pick(bodyBits))
		b.WriteString(pick([]string{" ", "\n", ""}))
	}
	if rng.Intn(4) > 0 {
		b.WriteString(pick([]string{"END", "end", "END;", "end ;"}))
	}
	return b.String()
}

func structured() string {
	var parts []string
	for i, n := 0, rng.Intn(3); i < n; i++ {
		parts = append(parts, pick(accepted))
	}
	switch rng.Intn(3) {
	case 0:
		parts = append(parts, trigger())
	case 1:
		parts = append(parts, pick(rejected))
	default:
		parts = append(parts, soup(1+rng.Intn(4)))
	}
	if rng.Intn(2) == 0 {
		parts = append(parts, pick(rejected))
	}
	return strings.Join(parts, pick([]string{";\n", "; ", ";", ";\ufeff", ";\f", "\n;\n"}))
}

var handPicked = []string{
	"", "COMMIT", "SELECT 1;\nCOMMIT;", "\ufeffCOMMIT", "COMMIT\ufeff", "\ufeff\ufeffBEGIN", "a\ufeff;COMMIT",
	"'a' \ufeffCOMMIT", "(\ufeffCOMMIT", "\xef\xbbCOMMIT", "\xef\xbb\xbf\xef\xbbCOMMIT",
	"x'\n';\nCOMMIT", "x'a''b'; COMMIT", "X'", "x'abc", "\n\n'abc", "\"a\n", "[a\n", "`a",
	"/* unterminated\nCOMMIT", "-- x\nCOMMIT", "--COMMIT", "SELECT 1 /* x */;/*\n*/ VACUUM",
	"PRAGMA", "PRAGMA ;", "PRAGMA main.", "PRAGMA main.page_size", "PRAGMA page_size.",
	"PRAGMA (.page_size x", "PRAGMA 1.page_size = 1", "PRAGMA \"foreign\"\"keys\"",
	"PRAGMA [page_size]]", "PRAGMA defer_foreign_keys = 'o''n'", "PRAGMA defer_foreign_keys = (",
	"PRAGMA defer_foreign_keys (=)", "PRAGMA defer_foreign_keys = ?", "PRAGMA defer_foreign_keys = x'01'",
	"PRAGMA defer_foreign_keys /* c */ = -- x\n 'No'", "PRAGMA defer_foreign_keys = \xff\xe2\x80x",
	"PRAGMA defer_foreign_keys = İ", "PRAGMA defer_foreign_keys = yeſ", "PRAGMA defer_foreign_keys(\"On\")",
	"PRAGMA defer_foreign_keys = `yes`", "PRAGMA defer_foreign_keys = 1.0", "PRAGMA defer_foreign_keys = on on",
	"PRAGMA defer_foreign_keys = \xc3\xb6n", "PRAGMA locKing_mode", "PRAGMA \"FOREİGN_KEYS\"",
	"PRAGMA foreıgn_keys = 0", "PRAGMA ſynchronous", "BEGİN", "KEY", "ÇOMMIT", "COMMİT",
	"COMMIT́", "ＣＯＭＭＩＴ", "begın", "ſavepoint", "releaſe x", "commıt",
	"create trıgger t begın select 1; commıt; end", "create trigger t begin select caſe end; end; commit",
	"CREATE TRIGGER BEGIN a; END; COMMIT", "CREATE TRIGGER t BEGIN SELECT begin END; COMMIT",
	"CREATE TRIGGER t BEGIN SELECT CASE; END; x; END; COMMIT", "CREATE TRIGGER t BEGIN SELECT end; END; COMMIT",
	"CREATE TRIGGER t BEGIN END; COMMIT", "CREATE TRIGGER t BEGIN BEGIN; END; COMMIT",
	"CREATE TRIGGER t BEGIN END BEGIN x; END; COMMIT", "CREATE TRIGGER t begin.x; case.y; COMMIT",
	"CREATE TRIGGER t WHEN CASE BEGIN END BEGIN a; END; COMMIT", "CREATE TEMP BEGIN a; COMMIT",
	"CREATE TRIGGER t BEGIN SELECT CASE CASE 1 END END; END; COMMIT", "\r\r\rCOMMIT", "\r\n\r\nCOMMIT",
	"'a\nb\nc';\nCOMMIT", "\n\nCOMMIT\n\nTRANSACTION", "end.x", "1 COMMIT", "?COMMIT", "\"PRAGMA\" page_size",
	"PRAGMA\nmain\n.\nPAGE_SIZE", "PRAGMA\ndefer_foreign_keys\n=\noff", "COMMIT; 'a",
	"CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO dst SELECT CASE WHEN 1 THEN 2 END; END;\nCOMMIT;",
	"\v\fCOMMIT", "\x00COMMIT", "\x7fCOMMIT", "COMMIT\x00", "$COMMIT", "@COMMIT", ":COMMIT", "_COMMIT",
	"9COMMIT", "#COMMIT", "\\COMMIT", "''COMMIT", "\"\"COMMIT", "[]COMMIT", "``COMMIT",
}

// ── directive ─────────────────────────────────────────────────────

var dirPrefixes = []string{"--", "-- ", "--\t", "--  ", "--\f", "--\r", "--\v", "- -", "---", "-- -"}
var dirNames = []string{
	"peng:foreign_keys", "PENG:FOREIGN_KEYS", "Peng:Foreign_Keys", "peng:foreign_Keys",
	"peng:foreign_keyſ", "peng:foreİgn_keys", "peng:foreıgn_keys", "peng:foreign_key", "peng:foreign_keys_",
	"peng: foreign_keys", "peng:foreign-keys", "peng:fk",
}
var dirSeps = []string{" ", "", "\t", "  ", "\f", "\r", "\v", " ", " ", ":", "_", "\xff"}
var dirValues = []string{
	"off", "OFF", "Off", "on", "ON", "of", "", "offf", "o", "0", "false", "off please", "off\xff", "ſ",
	"\"x\\", "\x00", "\x7f", "\u200b", "́off", "ü", "日本", "\U0001f600", "\a\b", "offſ",
}
var dirTails = []string{"", "", "", " ", "\t", "\v", " ", "　", "\r", "\f", "\ufeff", "   "}
var otherLines = []string{
	"SELECT 1;", "-- just a comment", "", "   ", "\t", " ", "\ufeff", "/* c */", "--", "\v",
}

func directiveLine() string {
	return pick(dirPrefixes) + pick(dirNames) + pick(dirSeps) + pick(dirValues) + pick(dirTails)
}

func directiveBody() string {
	var lines []string
	for i, n := 0, rng.Intn(3); i < n; i++ {
		lines = append(lines, pick(otherLines))
	}
	lines = append(lines, directiveLine())
	for i, n := 0, rng.Intn(3); i < n; i++ {
		if rng.Intn(3) == 0 {
			lines = append(lines, directiveLine())
		} else {
			lines = append(lines, pick(otherLines))
		}
	}
	body := strings.Join(lines, pick([]string{"\n", "\r\n", "\n\n"}))
	switch rng.Intn(6) {
	case 0:
		body = "\ufeff" + body
	case 1:
		body = "\ufeff\ufeff" + body
	case 2:
		body = " " + body
	}
	return body
}

var directiveHandPicked = []string{
	"", "\n\n", "-- peng:foreign_keys off\nSELECT 1;", "\n\n  -- PENG:FOREIGN_KEYS OFF  \nSELECT 1;",
	"--peng:foreign_keys off\nSELECT 1;", "-- peng:foreign_keys on\nSELECT 1;", "SELECT 1;",
	"-- just a comment\nSELECT 1;", "SELECT 1;\n-- peng:foreign_keys off\n", "-- peng:foreign_keys of\nSELECT 1;",
	"-- peng:foreign_keyſoff", "-- peng:foreign_keyſ off", "-- peng:foreign_keyſ", "-- peng:foreign_keys",
	"-- peng:foreign_keysoff", "-- peng:foreign_Keys off", "--\vpeng:foreign_keys off",
	"-- peng:foreign_keys\voff", "-- peng:foreign_keys\xffoff", "-- peng:foreign_keys off",
	"-- peng:foreign_keys off\xff", "--peng:foreign_keys:off", "-- peng:foreign_keys\x00",
	"-- peng:foreign_keys \xc5\xbf", "-- peng:foreign_keys\xc5", "-- peng:foreign_keys on\n\n-- peng:foreign_keys off",
	"-- x\n-- peng:foreign_keys on", "SELECT 1;\n-- peng:foreign_keys maybe", "-- peng:foreign_keys off\n-- peng:foreign_keys x",
	"\ufeff-- peng:foreign_keys off", "\ufeff\ufeff-- peng:foreign_keys off", "\ufeff\ufeff\n-- peng:foreign_keys off",
	"-- peng:foreign_keys off\r\nSELECT 1;", "SELECT 1;\r-- peng:foreign_keys off", "-- peng:foreign_keys off \v",
	"-- peng:foreign_keys oﬀ", "-- peng:foreign_keys oFf", "-- peng:foreign_keys \"x\\",
	" \n\t\r\n \n-- peng:foreign_keys off", "-- peng:foreign_keys_off", "-- peng:foreign_keys9",
}

// ── empty ─────────────────────────────────────────────────────────

var emptyLines = []string{
	"", " ", "\t", "\r", "\v", "\f", "--", "-- x", "  -- y", " ", "　--", "\ufeff", "\ufeff--",
	"/* */", "x", "-", "- -", ";", "\xff", "\xc2", "\u0085", "\u200b", "\xe2\x80", " -- ",
	"\x1c", "\x00", "a\xe2\xc2\xa0", "\u180e", "--\xff", "  ",
}

func emptyBody() string {
	var lines []string
	for i, n := 0, 1+rng.Intn(4); i < n; i++ {
		l := pick(emptyLines)
		// Mostly blank or comment lines, so both verdicts occur.
		if rng.Intn(3) > 0 && !looksEmpty(l) {
			l = "--" + l
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

func looksEmpty(l string) bool {
	return sqlite.OracleIsEffectivelyEmpty(l)
}

// ── output ────────────────────────────────────────────────────────

// jsonString is what encoding/json makes of a Go string: invalid UTF-8
// becomes U+FFFD per byte. The oracle writes messages this way.
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	var out string
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

func rustBytes(s string) string {
	var b strings.Builder
	b.WriteString(`b"`)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c >= 0x20 && c < 0x7f:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	b.WriteString(`"`)
	return b.String()
}

func rustStr(s string) string {
	var b strings.Builder
	b.WriteString(`"`)
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r >= 0x20 && r < 0x7f:
			b.WriteRune(r)
		default:
			fmt.Fprintf(&b, `\u{%x}`, r)
		}
	}
	b.WriteString(`"`)
	return b.String()
}

var labels = []string{"m.up.sql", "m/1_a.up.sql", "dir with space/2_b.down.sql", "ü/ä:1.sql", "20260101000001_x.up.sql"}

func main() {
	seen := map[string]bool{}
	var vInputs []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			vInputs = append(vInputs, s)
		}
	}
	for _, s := range handPicked {
		add(s)
	}
	for len(vInputs) < 420 {
		if rng.Intn(2) == 0 {
			add(soup(1 + rng.Intn(14)))
		} else {
			add(structured())
		}
	}

	dSeen := map[string]bool{}
	var dInputs []string
	for _, s := range directiveHandPicked {
		dSeen[s] = true
		dInputs = append(dInputs, s)
	}
	for len(dInputs) < 260 {
		s := directiveBody()
		if !dSeen[s] {
			dSeen[s] = true
			dInputs = append(dInputs, s)
		}
	}

	eSeen := map[string]bool{}
	var eInputs []string
	for _, l := range emptyLines {
		eSeen[l] = true
		eInputs = append(eInputs, l)
	}
	for len(eInputs) < 160 {
		s := emptyBody()
		if !eSeen[s] {
			eSeen[s] = true
			eInputs = append(eInputs, s)
		}
	}

	w := os.Stdout
	fmt.Fprintf(w, `//! Differential cases for the validator, the foreign-key directive and the
//! empty check: inputs generated by a Go program (keyword soup over the
//! dangerous alphabet plus hand-picked corners, math/rand seed %d) and the
//! verdicts of the Go engine (sqlite.ValidateMigrationSQL and the
//! pengoracle exports of foreignKeysDirective and isEffectivelyEmpty, Go
//! 1.26). Messages are as Go's encoding/json writes them (each invalid UTF-8
//! byte as U+FFFD). Generated by internal/tools/a3gen; do not edit by hand.

use peng_core::{Category, Error};

/// (label, input, Go's error message or None when accepted).
const VALIDATOR: &[(&str, &[u8], Option<&str>)] = &[
`, seed)
	nRej := 0
	for i, s := range vInputs {
		label := labels[i%len(labels)]
		err := sqlite.ValidateMigrationSQL(label, s)
		msg := "None"
		if err != nil {
			nRej++
			msg = "Some(" + rustStr(jsonString(err.Error())) + ")"
		}
		fmt.Fprintf(w, "    (%s, %s, %s),\n", rustStr(label), rustBytes(s), msg)
	}
	fmt.Fprintf(w, "];\n\n/// (label, input, Ok(fk_off) or Err(Go's message)).\nconst DIRECTIVE: &[(&str, &[u8], Result<bool, &str>)] = &[\n")
	for i, s := range dInputs {
		label := labels[i%len(labels)]
		off, err := sqlite.OracleForeignKeysDirective(label, s)
		res := fmt.Sprintf("Ok(%v)", off)
		if err != nil {
			res = "Err(" + rustStr(jsonString(err.Error())) + ")"
		}
		fmt.Fprintf(w, "    (%s, %s, %s),\n", rustStr(label), rustBytes(s), res)
	}
	fmt.Fprintf(w, "];\n\n/// (input, Go's isEffectivelyEmpty).\nconst EMPTY: &[(&[u8], bool)] = &[\n")
	for _, s := range eInputs {
		fmt.Fprintf(w, "    (%s, %v),\n", rustBytes(s), sqlite.OracleIsEffectivelyEmpty(s))
	}
	fmt.Fprint(w, "];\n")
	fmt.Fprint(w, tail)
	fmt.Fprintf(os.Stderr, "validator %d (%d rejected), directive %d, empty %d\n", len(vInputs), nRej, len(dInputs), len(eInputs))
}

// tail is the Rust that checks the tables against peng_core.
const tail = "\n/// `<label>:<line>: ` at the start of a message: the line.\n" + `fn line_of(label: &str, message: &str) -> u32 {
    let rest = message
        .strip_prefix(label)
        .and_then(|m| m.strip_prefix(':'))
        .unwrap_or_else(|| panic!("{message:?} does not start with {label:?}:"));
    let digits: String = rest.chars().take_while(char::is_ascii_digit).collect();
    digits.parse().unwrap()
}

fn check_fields(e: &Error, category: Category, label: &str, message: &str) -> Vec<String> {
    let mut bad = Vec::new();
    if e.category != category {
        bad.push(format!("category {:?}, want {category:?}", e.category));
    }
    if e.fields.file.as_deref() != Some(label) {
        bad.push(format!("file {:?}", e.fields.file));
    }
    if e.fields.line != Some(line_of(label, message)) {
        bad.push(format!("line {:?}", e.fields.line));
    }
    bad
}

#[test]
fn validator_matches_go() {
    assert!(VALIDATOR.len() >= 300);
    let mut failures = Vec::new();
    for &(label, sql, want) in VALIDATOR {
        let got = peng_core::validate_migration_sql(label, sql);
        let mut bad = Vec::new();
        match (&got, want) {
            (Ok(()), None) => {}
            (Err(e), Some(want)) => {
                if e.message != want {
                    bad.push(format!("message {:?}", e.message));
                }
                bad.extend(check_fields(e, Category::Validation, label, want));
                // <WHAT> is the text between "<label>:<line>: " and
                // " is not allowed in a migration: ".
                let what = want
                    .split_once(": ")
                    .and_then(|(_, rest)| rest.split_once(" is not allowed in a migration: "))
                    .map(|(what, _)| what);
                if e.fields.what.as_deref() != what {
                    bad.push(format!("what {:?}, want {what:?}", e.fields.what));
                }
            }
            _ => bad.push(format!("got {:?}", got.as_ref().map_err(|e| &e.message))),
        }
        if !bad.is_empty() {
            failures.push(format!("{label:?} {sql:?}: Go {want:?}; {}", bad.join("; ")));
        }
    }
    assert!(failures.is_empty(), "{} of {} differ:\n{}", failures.len(), VALIDATOR.len(), failures.join("\n"));
}

#[test]
fn directive_matches_go() {
    assert!(DIRECTIVE.len() >= 200);
    let mut failures = Vec::new();
    for &(label, body, want) in DIRECTIVE {
        let got = peng_core::foreign_keys_directive(label, body);
        let mut bad = Vec::new();
        match (&got, want) {
            (Ok(off), Ok(want)) if *off == want => {}
            (Err(e), Err(want)) => {
                if e.message != want {
                    bad.push(format!("message {:?}", e.message));
                }
                bad.extend(check_fields(e, Category::Directive, label, want));
                if e.fields.what.is_some() {
                    bad.push(format!("what {:?}", e.fields.what));
                }
            }
            _ => bad.push(format!("got {:?}", got.as_ref().map_err(|e| &e.message))),
        }
        if !bad.is_empty() {
            failures.push(format!("{label:?} {body:?}: Go {want:?}; {}", bad.join("; ")));
        }
    }
    assert!(failures.is_empty(), "{} of {} differ:\n{}", failures.len(), DIRECTIVE.len(), failures.join("\n"));
}

#[test]
fn empty_matches_go() {
    assert!(EMPTY.len() >= 100);
    let failures: Vec<_> = EMPTY
        .iter()
        .filter(|&&(body, want)| peng_core::is_effectively_empty(body) != want)
        .map(|(body, want)| format!("{body:?}: Go {want}"))
        .collect();
    assert!(failures.is_empty(), "{} differ:\n{}", failures.len(), failures.join("\n"));
}
`
