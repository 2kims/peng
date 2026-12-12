//! Properties of the validator, the directive and the empty check that need
//! no oracle (contract 5.5-5.7). `fuzz_smoke` runs this file with
//! `PROPTEST_CASES=20000 PROPTEST_RNG_SEED=24301`.

use peng_core::{Category, foreign_keys_directive, is_effectively_empty, validate_migration_sql};
use proptest::prelude::*;
use proptest::sample::select;

const LABEL: &str = "m.sql";
const BOM: &str = "\u{FEFF}";

/// Complete tokens over the dangerous alphabet. Each lexes as exactly one
/// token whatever bytes surround it, as long as a separator does.
const TOKENS: &[&str] = &[
    "BEGIN",
    "begin",
    "begın",
    "COMMIT",
    "commit",
    "commıt",
    "END",
    "end",
    "ROLLBACK",
    "SAVEPOINT",
    "ſavepoint",
    "RELEASE",
    "VACUUM",
    "ATTACH",
    "DETACH",
    "PRAGMA",
    "pragma",
    "CASE",
    "caſe",
    "WHEN",
    "THEN",
    "CREATE",
    "TEMP",
    "TEMPORARY",
    "TRIGGER",
    "trıgger",
    "SELECT",
    "INSERT",
    "foreign_keys",
    "FOREİGN_KEYS",
    "foreign_\u{212A}eys",
    "defer_foreign_keys",
    "journal_mode",
    "main",
    "t",
    "x",
    "X",
    "on",
    "off",
    "yes",
    "BEGİN",
    "ü",
    "_a$1",
    ";",
    ";",
    ";",
    ".",
    ".",
    "(",
    ")",
    "=",
    ",",
    "*",
    "+",
    "-",
    "/",
    "1",
    "0",
    "1.5",
    "2e3",
    "?",
    "?1",
    ":a",
    "@b",
    "$c",
    "x'00'",
    "X''",
    "'a''b'",
    "''",
    "'COMMIT;'",
    "'on'",
    "'foreign_keys'",
    "\"x\"\"y\"",
    "\"COMMIT\"",
    "\"foreign_keys\"",
    "[a]",
    "[defer_foreign_keys]",
    "[END]",
    "`b`",
    "`x``y`",
    "'\n'",
    "\"a\nb\"",
];

/// Optional last token: unterminated literals and comments.
const TAILS: &[&str] = &[
    "", "", "", "'abc", "\"abc", "`abc", "[abc", "x'ab", "/* abc", "-- abc",
];

/// Whitespace and comments that may separate tokens. Each starts with a
/// byte that ends any token and every BOM in them follows whitespace or a
/// comment, so they never change the tokens.
const SEPARATORS: &[&str] = &[
    " ",
    "\n",
    "\t",
    "\r",
    "\x0c",
    "\x0b",
    "\r\n",
    " \u{FEFF}",
    " \u{FEFF}\u{FEFF}\n",
    " /* c\n */ ",
    " -- c;\n",
    " /* COMMIT; */\u{FEFF}",
    "\n\n",
];

/// A verdict without line numbers.
#[derive(Debug, PartialEq, Eq)]
enum Verdict {
    Ok,
    Err {
        category: Category,
        what: Option<String>,
        message: String,
    },
}

/// Validates and drops the `:<line>:` from the message.
fn verdict(sql: &[u8]) -> Verdict {
    match validate_migration_sql(LABEL, sql) {
        Ok(()) => Verdict::Ok,
        Err(e) => {
            let rest = e
                .message
                .strip_prefix(LABEL)
                .and_then(|m| m.strip_prefix(':'))
                .expect("message starts with the label");
            let digits = rest.chars().take_while(char::is_ascii_digit).count();
            assert_eq!(
                rest[..digits].parse::<u32>().ok(),
                e.fields.line,
                "{}",
                e.message
            );
            Verdict::Err {
                category: e.category,
                what: e.fields.what,
                message: rest[digits..].to_owned(),
            }
        }
    }
}

fn line(sql: &[u8]) -> Option<u32> {
    validate_migration_sql(LABEL, sql)
        .err()
        .and_then(|e| e.fields.line)
}

/// Whether a BOM right after `tok` would join it (it ends in a word byte).
/// Parameters (`?`, `:a`, `@b`, `$c`) also continue over word bytes.
fn ends_in_word(tok: &str) -> bool {
    tok.starts_with(['?', ':', '@', '$'])
        || tok
            .bytes()
            .last()
            .is_some_and(|b| b == b'_' || b == b'$' || b.is_ascii_alphanumeric() || b >= 0x80)
}

fn tokens() -> impl Strategy<Value = (Vec<&'static str>, &'static str)> {
    (prop::collection::vec(select(TOKENS), 0..24), select(TAILS))
}

/// Statements accepted on their own, each complete (no open literal,
/// comment or trigger body), without blob literals (whose newlines Go does
/// not count).
const ACCEPTED: &[&str] = &[
    "SELECT 1",
    "CREATE TABLE t (a, \"end\", [begin], `commit`)",
    "INSERT INTO t VALUES ('COMMIT;', 'it''s')",
    "PRAGMA user_version = 3",
    "PRAGMA defer_foreign_keys = ON",
    "PRAGMA main.defer_foreign_keys('yes')",
    "PRAGMA main.foreign_key_check",
    "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT CASE WHEN 1 THEN 2 END; SELECT end; END",
    "create temp trigger tr before delete on t when case when old.id then 1 end begin select raise(abort, 'x'); end",
    "CREATE TEMPORARY TRIGGER tr AFTER UPDATE ON t BEGIN UPDATE t SET \"end\" = new.begin WHERE t.end IS NULL; END",
    "-- COMMIT;\nSELECT 2",
    "/* BEGIN; END; */ SELECT 3",
    "SELECT '\n'",
    "\u{FEFF}SELECT 4",
    "WITH c AS (SELECT 1) SELECT * FROM c",
];

/// Statements rejected on their own (by a rule or by the lexer).
const REJECTED: &[&str] = &[
    "COMMIT",
    "BEGIN IMMEDIATE",
    "end transaction",
    "ROLLBACK TO a",
    "SAVEPOINT s",
    "RELEASE s",
    "VACUUM INTO 'x'",
    "ATTACH 'a' AS b",
    "DETACH b",
    "PRAGMA foreign_keys = OFF",
    "PRAGMA main.journal_mode = WAL",
    "PRAGMA \"synchronous\" = 0",
    "PRAGMA [main].[temp_store] = 2",
    "PRAGMA defer_foreign_keys = OFF",
    "PRAGMA defer_foreign_keys",
    "\u{FEFF}COMMIT",
    "commıt",
    "PRAGMA FOREİGN_KEYS = 0",
    "SELECT 'unterminated",
    "SELECT [unterminated",
    "SELECT x'0",
];

proptest! {
    #![proptest_config(ProptestConfig {
        failure_persistence: None,
        // prop_assume rejects about 0.5% of cases (a random trailer can make
        // a rejected statement acceptable). The default limit, a fixed 1024,
        // is hit near 200,000 cases (PROPTEST_CASES in the nightly run), so
        // allow up to 10% of the case count.
        max_global_rejects: (ProptestConfig::default().cases / 10).max(1024),
        ..ProptestConfig::default()
    })]

    /// Never panics on arbitrary bytes; a rejection's fields agree with its
    /// message.
    #[test]
    fn never_panics_on_bytes(sql in prop::collection::vec(any::<u8>(), 0..256)) {
        let _ = verdict(&sql);
        let _ = foreign_keys_directive(LABEL, &sql);
        let _ = is_effectively_empty(&sql);
    }

    /// Never panics on fragments of the dangerous alphabet glued together
    /// without separators; the reported line exists.
    #[test]
    fn never_panics_on_glued_fragments(parts in prop::collection::vec(
        select(&[
            "'", "\"", "`", "[", "]", "x'", "X'", "--", "/*", "*/", BOM, "\x0c", "\x0b",
            ";", ".", "CASE", "END", "BEGIN", "CREATE TEMP TRIGGER ", "PRAGMA ", "main.",
            "defer_foreign_keys", "=", "(", ")", "on", "\n", " ", "ü", "\u{212A}", "ſ", "ı",
            "-- peng:foreign_keys", " off", "\u{A0}",
        ][..]),
        0..32,
    )) {
        let sql = parts.concat();
        let lines = sql.bytes().filter(|&b| b == b'\n').count() as u32 + 1;
        if let Verdict::Err { category, .. } = verdict(sql.as_bytes()) {
            prop_assert_eq!(category, Category::Validation);
            prop_assert!(line(sql.as_bytes()).unwrap() <= lines);
        }
        if let Err(e) = foreign_keys_directive(LABEL, sql.as_bytes()) {
            prop_assert_eq!(e.category, Category::Directive);
            prop_assert!(e.fields.line.unwrap() <= lines);
        }
        let _ = is_effectively_empty(sql.as_bytes());
    }

    /// Whitespace and comments between tokens never change the verdict,
    /// only line numbers.
    #[test]
    fn separators_do_not_change_the_verdict(
        (toks, tail) in tokens(),
        seps in prop::collection::vec(select(SEPARATORS), 25),
    ) {
        let mut plain = String::new();
        let mut spaced = String::new();
        for (i, tok) in toks.iter().chain([&tail]).enumerate() {
            if i > 0 {
                plain.push(' ');
                spaced.push_str(seps[i]);
            }
            plain.push_str(tok);
            spaced.push_str(tok);
        }
        prop_assert_eq!(verdict(plain.as_bytes()), verdict(spaced.as_bytes()), "{:?} vs {:?}", plain, spaced);
    }

    /// A BOM at a token boundary is whitespace: replacing the spaces that
    /// follow non-word tokens (and the start of the input) with BOMs keeps
    /// the verdict, line numbers included.
    #[test]
    fn bom_at_token_boundary_is_whitespace(
        (toks, tail) in tokens(),
        boms in prop::collection::vec(1usize..3, 25),
    ) {
        let mut plain = String::from(" ");
        let mut with_bom = BOM.repeat(boms[0]);
        for (i, tok) in toks.iter().chain([&tail]).enumerate() {
            if i > 0 {
                plain.push(' ');
                let prev = toks.get(i - 1).copied().unwrap_or("");
                if ends_in_word(prev) {
                    with_bom.push(' ');
                } else {
                    with_bom.push_str(&BOM.repeat(boms[i]));
                }
            }
            plain.push_str(tok);
            with_bom.push_str(tok);
        }
        prop_assert_eq!(verdict(plain.as_bytes()), verdict(with_bom.as_bytes()));
        prop_assert_eq!(line(plain.as_bytes()), line(with_bom.as_bytes()));
    }

    /// A rejected statement stays rejected, with the same message shifted by
    /// the prefix's lines, after any accepted statements.
    #[test]
    fn rejected_stays_rejected_after_accepted_prefix(
        prefix in prop::collection::vec(select(ACCEPTED), 0..5),
        joiners in prop::collection::vec(select(&[";", "; ", ";\n", ";\u{FEFF}", "\n;\x0c", " ;\r\n"][..]), 5),
        rejected in select(REJECTED),
        trailer in prop::collection::vec(select(TOKENS), 0..6),
    ) {
        prop_assert!(verdict(rejected.as_bytes()) != Verdict::Ok, "{:?} accepted", rejected);
        // Random trailing tokens can make a statement acceptable (a quote
        // closing an unterminated literal, "= on" after defer_foreign_keys):
        // the property is about statements that are rejected.
        let stmt = format!("{rejected} {}", trailer.join(" "));
        let alone = verdict(stmt.as_bytes());
        prop_assume!(alone != Verdict::Ok);
        let mut sql = String::new();
        for (p, j) in prefix.iter().zip(&joiners) {
            prop_assert_eq!(verdict(p.as_bytes()), Verdict::Ok);
            sql.push_str(p);
            sql.push_str(j);
        }
        let shift = sql.bytes().filter(|&b| b == b'\n').count() as u32;
        sql.push_str(&stmt);
        prop_assert_eq!(verdict(sql.as_bytes()), alone);
        prop_assert_eq!(line(sql.as_bytes()), line(stmt.as_bytes()).map(|l| l + shift));
    }

    /// A blank line before a body (one not starting with a BOM) shifts the
    /// directive's line numbers by one and changes nothing else.
    #[test]
    fn blank_line_before_directive_shifts_lines(parts in prop::collection::vec(
        select(&[
            "-- peng:foreign_keys", " off", " on", " of", "\n", " ", "\t", "SELECT 1;", "\u{A0}",
            "\x0b", "PENG:FOREIGN_KEYS", "--", BOM, "ſ", "\u{212A}",
        ][..]),
        0..12,
    )) {
        let body = parts.concat();
        // The blank line goes after the one leading BOM that is stripped.
        let (bom, rest) = body.strip_prefix(BOM).map_or(("", body.as_str()), |r| (BOM, r));
        let shifted = format!("{bom}\n{rest}");
        let a = foreign_keys_directive(LABEL, body.as_bytes());
        let b = foreign_keys_directive(LABEL, shifted.as_bytes());
        match (a, b) {
            (Ok(x), Ok(y)) => prop_assert_eq!(x, y),
            (Err(x), Err(y)) => {
                prop_assert_eq!(x.fields.line.map(|l| l + 1), y.fields.line);
                prop_assert_eq!(x.category, y.category);
            }
            (x, y) => prop_assert!(false, "{:?} vs {:?}", x, y),
        }
    }

    /// A directive after any other non-blank line is an error on its line,
    /// whatever its value.
    #[test]
    fn directive_after_another_line_is_rejected(
        first in select(&["SELECT 1;", "-- x", "/* c */", "--", "-- peng:foreign_keys off please", "\u{FEFF}\u{FEFF}"][..]),
        blanks in prop::collection::vec(select(&["", " ", "\t", "\u{A0}", "\r"][..]), 0..3),
        value in select(&["off", "on", "OFF", "x", ""][..]),
    ) {
        let mut body = format!("{first}\n");
        for b in &blanks {
            body.push_str(b);
            body.push('\n');
        }
        body.push_str("-- peng:foreign_keys ");
        body.push_str(value);
        let e = foreign_keys_directive(LABEL, body.as_bytes()).unwrap_err();
        let line = blanks.len() + 2;
        prop_assert_eq!(e.fields.line, Some(line as u32));
        prop_assert_eq!(
            e.message,
            format!("{LABEL}:{line}: the \"-- peng:foreign_keys off\" directive must be the first line of the file")
        );
    }

    /// The empty check is per line: a body is empty exactly when both halves
    /// around a newline are.
    #[test]
    fn empty_check_is_per_line(
        a in prop::collection::vec(any::<u8>(), 0..32),
        b in prop::collection::vec(any::<u8>(), 0..32),
    ) {
        let mut joined = a.clone();
        joined.push(b'\n');
        joined.extend_from_slice(&b);
        prop_assert_eq!(
            is_effectively_empty(&joined),
            is_effectively_empty(&a) && is_effectively_empty(&b)
        );
    }
}

#[test]
fn bom_at_token_boundary_examples() {
    // Sanity checks of the generators' assumptions.
    assert!(
        ends_in_word("x")
            && ends_in_word("?")
            && ends_in_word("1.5")
            && ends_in_word("?1")
            && ends_in_word("ü")
    );
    assert!(
        !ends_in_word("'a'") && !ends_in_word(";") && !ends_in_word("[a]") && !ends_in_word("")
    );
    assert_eq!(
        verdict(" COMMIT".as_bytes()),
        verdict("\u{FEFF}COMMIT".as_bytes())
    );
    assert_ne!(verdict(b"COMMIT"), Verdict::Ok);
    assert_eq!(verdict("COMMIT\u{FEFF}".as_bytes()), Verdict::Ok);
    for s in ACCEPTED {
        assert_eq!(verdict(s.as_bytes()), Verdict::Ok, "{s:?}");
    }
    for s in REJECTED {
        assert_ne!(verdict(s.as_bytes()), Verdict::Ok, "{s:?}");
    }
}
