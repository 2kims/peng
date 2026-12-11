//! Statement splitting (Go `splitStatements`, `sqlite/validate.go`).

use super::fold::ascii_upper_is;
use super::lex::{Kind, Tok};

/// Splits `toks` at top-level semicolons. Inside a `CREATE [TEMP|TEMPORARY]
/// TRIGGER` statement, semicolons between the body's `BEGIN` and its
/// matching `END` belong to the body; `CASE … END` nests, and only an `END`
/// where a body statement would start, outside any `CASE`, closes the body.
/// Empty statements are dropped; the splitting semicolons are not part of
/// any statement. These keywords compare ASCII-only, as SQLite's tokenizer
/// recognises them (see [`super::fold`]).
pub(super) fn split_statements<'t, 'a>(toks: &'t [Tok<'a>]) -> Vec<&'t [Tok<'a>]> {
    let mut out = Vec::new();
    let mut start = 0; // first token of the current statement
    let mut trigger = false; // the current statement is CREATE [TEMP] TRIGGER
    let mut in_body = false; // between the trigger body's BEGIN and END
    let mut stmt_start = false; // in the body, the next token starts a statement
    let mut depth = 0usize; // open CASE expressions (in a trigger statement)
    for (i, t) in toks.iter().enumerate() {
        let semi = t.is_punct(b';');
        if semi && !in_body {
            if i > start {
                out.push(&toks[start..i]);
            }
            start = i + 1;
            (trigger, in_body, stmt_start, depth) = (false, false, false, 0);
            continue;
        }
        if !trigger {
            trigger = is_create_trigger(&toks[start..=i]);
        }
        if !trigger {
            continue;
        }
        if semi {
            // A ";" inside the body ends one of its statements.
            stmt_start = true;
            continue;
        }
        let at_start = stmt_start;
        stmt_start = false;
        if !is_keyword(toks, i) {
            continue;
        }
        if ascii_upper_is(t.text, "CASE") {
            depth += 1;
        } else if ascii_upper_is(t.text, "BEGIN") {
            if !in_body && depth == 0 {
                in_body = true;
                stmt_start = true;
            }
        } else if ascii_upper_is(t.text, "END") {
            if in_body && at_start && depth == 0 {
                // The body's END stands where a statement would start; an
                // END anywhere else in the body is a CASE's END or a column
                // named "end" (SELECT end;).
                in_body = false;
            } else {
                // Closes a CASE; with none open it is a column named "end".
                depth = depth.saturating_sub(1);
            }
        }
    }
    if toks.len() > start {
        out.push(&toks[start..]);
    }
    out
}

/// Whether the statement so far is exactly `CREATE TRIGGER` or `CREATE
/// TEMP|TEMPORARY TRIGGER`, all bare words.
///
/// Go checks the first one to four tokens after each token is added
/// (`isCreateTrigger`), so it becomes true exactly when the second or
/// third token completes one of these heads; a longer prefix can only
/// match if a shorter one already did. Checking the exact heads is the same
/// and costs O(1) per token.
fn is_create_trigger(st: &[Tok<'_>]) -> bool {
    let word = |t: &Tok<'_>, kw: &str| t.kind == Kind::Word && ascii_upper_is(t.text, kw);
    match st {
        [create, trigger] => word(create, "CREATE") && word(trigger, "TRIGGER"),
        [create, temp, trigger] => {
            word(create, "CREATE")
                && (word(temp, "TEMP") || word(temp, "TEMPORARY"))
                && word(trigger, "TRIGGER")
        }
        _ => false,
    }
}

/// Whether the token at `toks[i]` is a bare word used as a keyword rather
/// than an identifier: SQLite lets many keywords (BEGIN, END, ...) name
/// columns, but then they are qualified (`t.end`) or qualify something
/// (`end.x`).
fn is_keyword(toks: &[Tok<'_>], i: usize) -> bool {
    toks[i].kind == Kind::Word
        && !(i > 0 && toks[i - 1].is_punct(b'.'))
        && !toks.get(i + 1).is_some_and(|t| t.is_punct(b'.'))
}

#[cfg(test)]
mod tests {
    use super::super::lex::lex;
    use super::*;

    /// The statements of `sql`, each as its tokens' texts joined by spaces.
    fn split(sql: &str) -> Vec<String> {
        let toks = lex("m.sql", sql.as_bytes()).unwrap();
        split_statements(&toks)
            .into_iter()
            .map(|st| {
                st.iter()
                    .map(|t| String::from_utf8_lossy(t.text).into_owned())
                    .collect::<Vec<_>>()
                    .join(" ")
            })
            .collect()
    }

    #[test]
    fn plain_semicolons() {
        assert_eq!(split("a; b c ;; d"), ["a", "b c", "d"]);
        assert_eq!(split(";;"), Vec::<String>::new());
        assert_eq!(split(""), Vec::<String>::new());
        assert_eq!(split("a"), ["a"]);
        assert_eq!(split("a;"), ["a"]);
        // A BEGIN outside a trigger does not open a body.
        assert_eq!(split("BEGIN; COMMIT"), ["BEGIN", "COMMIT"]);
        assert_eq!(
            split("CREATE TABLE t (x); BEGIN"),
            ["CREATE TABLE t ( x )", "BEGIN"]
        );
    }

    #[test]
    fn trigger_body_keeps_its_semicolons() {
        assert_eq!(
            split("CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT 1; SELECT 2; END; COMMIT"),
            [
                "CREATE TRIGGER tr AFTER INSERT ON t BEGIN SELECT 1 ; SELECT 2 ; END",
                "COMMIT"
            ]
        );
        assert_eq!(
            split("create temp trigger x begin delete from t; end; commit"),
            ["create temp trigger x begin delete from t ; end", "commit"]
        );
        assert_eq!(
            split("CREATE TEMPORARY TRIGGER x BEGIN a; END; b"),
            ["CREATE TEMPORARY TRIGGER x BEGIN a ; END", "b"]
        );
        // Unclosed body: everything after it belongs to the trigger.
        assert_eq!(
            split("CREATE TRIGGER x BEGIN a; COMMIT;"),
            ["CREATE TRIGGER x BEGIN a ; COMMIT ;"]
        );
    }

    #[test]
    fn trigger_body_case_end_nests() {
        // CASE ... END inside the body does not close it.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT CASE WHEN 1 THEN 2 END; END; COMMIT"),
            [
                "CREATE TRIGGER t BEGIN SELECT CASE WHEN 1 THEN 2 END ; END",
                "COMMIT"
            ]
        );
        // CASE before BEGIN (in WHEN): its END closes the CASE, and a BEGIN
        // inside a CASE does not open the body.
        assert_eq!(
            split("CREATE TRIGGER t WHEN CASE BEGIN END BEGIN a; END; b"),
            ["CREATE TRIGGER t WHEN CASE BEGIN END BEGIN a ; END", "b"]
        );
        // Nested CASEs.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT CASE CASE 1 END END; END; b"),
            [
                "CREATE TRIGGER t BEGIN SELECT CASE CASE 1 END END ; END",
                "b"
            ]
        );
        // An END at a statement start inside an open CASE only closes the
        // CASE.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT CASE; END; x; END; b"),
            ["CREATE TRIGGER t BEGIN SELECT CASE ; END ; x ; END", "b"]
        );
        // A stray END outside any CASE and not at a statement start is a
        // column: it neither closes the body nor underflows the depth.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT end; END; b"),
            ["CREATE TRIGGER t BEGIN SELECT end ; END", "b"]
        );
        // The first token of the body is a statement start.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN END; b"),
            ["CREATE TRIGGER t BEGIN END", "b"]
        );
        // A second BEGIN inside the body changes nothing.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN BEGIN; END; b"),
            ["CREATE TRIGGER t BEGIN BEGIN ; END", "b"]
        );
        // After the body closes, a later BEGIN opens a new one.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN END BEGIN x; END; b"),
            ["CREATE TRIGGER t BEGIN END BEGIN x ; END", "b"]
        );
    }

    #[test]
    fn qualified_keywords_are_identifiers() {
        assert_eq!(
            split("CREATE TRIGGER t BEGIN UPDATE s SET a = 1; t.end; END; b"),
            [
                "CREATE TRIGGER t BEGIN UPDATE s SET a = 1 ; t . end ; END",
                "b"
            ]
        );
        assert_eq!(
            split("CREATE TRIGGER t BEGIN x; end.y; END; b"),
            ["CREATE TRIGGER t BEGIN x ; end . y ; END", "b"]
        );
        // begin.x is not the body's BEGIN, and case.x opens no CASE.
        assert_eq!(
            split("CREATE TRIGGER t begin.x; case.y; b"),
            ["CREATE TRIGGER t begin . x", "case . y", "b"]
        );
    }

    #[test]
    fn trigger_head_detection() {
        // Not a trigger: the body never opens.
        assert_eq!(
            split("CREATE TABLE t BEGIN a; b"),
            ["CREATE TABLE t BEGIN a", "b"]
        );
        assert_eq!(
            split("CREATE TEMP TABLE t BEGIN a; b"),
            ["CREATE TEMP TABLE t BEGIN a", "b"]
        );
        assert_eq!(
            split("CREATE TEMP BEGIN a; b"),
            ["CREATE TEMP BEGIN a", "b"]
        );
        assert_eq!(
            split("CREATE \"TRIGGER\" BEGIN a; b"),
            ["CREATE \"TRIGGER\" BEGIN a", "b"]
        );
        assert_eq!(
            split("x CREATE TRIGGER BEGIN a; b"),
            ["x CREATE TRIGGER BEGIN a", "b"]
        );
        assert_eq!(
            split("CREATE; TRIGGER BEGIN a; b"),
            ["CREATE", "TRIGGER BEGIN a", "b"]
        );
        // Detected on the TRIGGER token itself, so a trigger named BEGIN
        // opens the body at its name (Go does the same).
        assert_eq!(
            split("CREATE TRIGGER BEGIN a; END; b"),
            ["CREATE TRIGGER BEGIN a ; END", "b"]
        );
        // Non-ASCII spellings Unicode case mapping upper-cases to the
        // keywords are identifiers, as in SQLite.
        assert_eq!(
            split("create trıgger t begın a; end; b"),
            ["create trıgger t begın a", "end", "b"]
        );
        assert_eq!(
            split("create trigger t begın a; end; b"),
            ["create trigger t begın a", "end", "b"]
        );
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT caſe end; END; b"),
            ["CREATE TRIGGER t BEGIN SELECT caſe end ; END", "b"]
        );
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT 1 AS caſe; END; b"),
            ["CREATE TRIGGER t BEGIN SELECT 1 AS caſe ; END", "b"]
        );
    }

    #[test]
    fn create_trigger_head() {
        let check = |sql: &str| {
            let toks = lex("m.sql", sql.as_bytes()).unwrap();
            is_create_trigger(&toks)
        };
        assert!(check("CREATE TRIGGER"));
        assert!(check("create trigger"));
        assert!(check("CREATE TEMP TRIGGER"));
        assert!(check("CREATE TEMPORARY TRIGGER"));
        assert!(check("CREATE temp trigger"));
        assert!(!check("CREATE TRıGGER"));
        assert!(!check("CREATE TEMP trıgger"));
        // Longer prefixes were already decided at the head.
        assert!(!check("CREATE TRIGGER x"));
        assert!(!check("CREATE TEMP TRIGGER x"));
        assert!(!check("CREATE"));
        assert!(!check("CREATE TEMP"));
        assert!(!check("CREATE TEMP TABLE"));
        assert!(!check("CREATE TABLE TRIGGER"));
        assert!(!check("CREATE TEMPS TRIGGER"));
        assert!(!check("CREAT TEMP TRIGGER"));
        assert!(!check("TRIGGER TRIGGER"));
        assert!(!check("CREATE 'TRIGGER'"));
        assert!(!check("'CREATE' TRIGGER"));
        assert!(!check("CREATE \"TEMP\" TRIGGER"));
        assert!(!check("'CREATE' TEMP TRIGGER"));
        assert!(!check("CREATE TEMP 'TRIGGER'"));
        assert!(!check(""));
    }

    #[test]
    fn begin_inside_the_body_is_not_a_statement_start() {
        // The inner "begin" leaves the next token mid-statement, so the END
        // after it is a column, not the body's END.
        assert_eq!(
            split("CREATE TRIGGER t BEGIN SELECT begin END; b"),
            ["CREATE TRIGGER t BEGIN SELECT begin END ; b"]
        );
    }

    #[test]
    fn keyword_neighbours() {
        let toks = lex("m.sql", b"a . b c .d e").unwrap();
        assert!(!is_keyword(&toks, 0)); // a .
        assert!(!is_keyword(&toks, 1)); // . is not a word
        assert!(!is_keyword(&toks, 2)); // . b
        assert!(!is_keyword(&toks, 3)); // c .
        assert!(!is_keyword(&toks, 5)); // . d
        assert!(is_keyword(&toks, 6)); // e, last
        let toks = lex("m.sql", b"a b ;").unwrap();
        assert!(is_keyword(&toks, 0));
        assert!(is_keyword(&toks, 1));
    }
}
