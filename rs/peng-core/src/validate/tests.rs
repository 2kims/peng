//! Validator tests: every case of Go `sqlite/validate_test.go` and the
//! validator part of `sqlite/review_test.go`, with Go's exact messages, plus
//! one test per branch.

use super::*;
use crate::Category;

const FILE: &str = "20260101000001_x.up.sql";
const TX: &str = "peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control";
const DEFER: &str = "only `PRAGMA defer_foreign_keys = ON` is allowed (it lasts until the migration's transaction ends)";

fn validate(label: &str, sql: &[u8]) -> Result<(), Error> {
    validate_migration_sql(label, sql)
}

fn message(sql: &str) -> String {
    match validate("m.up.sql", sql.as_bytes()) {
        Ok(()) => panic!("accepted: {sql:?}"),
        Err(e) => e.message,
    }
}

fn accepted(sql: &[u8]) {
    if let Err(e) = validate("m.up.sql", sql) {
        panic!("rejected {sql:?}: {}", e.message);
    }
}

/// Go `TestValidateMigrationSQL_RejectsTransactionControl`, with the full
/// message Go produces.
#[test]
fn rejects_transaction_control() {
    let cases: &[(&str, &str, u32, &str)] = &[
        (
            "BEGIN",
            "BEGIN;\nCREATE TABLE t (id INTEGER);\nCOMMIT;\n",
            1,
            "BEGIN",
        ),
        (
            "BEGIN TRANSACTION",
            "BEGIN TRANSACTION;\nCREATE TABLE t (id INTEGER);\n",
            1,
            "BEGIN",
        ),
        (
            "BEGIN IMMEDIATE",
            "BEGIN IMMEDIATE;\nSELECT 1;\n",
            1,
            "BEGIN",
        ),
        ("lowercase begin", "begin;\nselect 1;\n", 1, "BEGIN"),
        (
            "mixed case Commit",
            "CREATE TABLE t (id INTEGER);\nCommit;\n",
            2,
            "COMMIT",
        ),
        (
            "COMMIT TRANSACTION",
            "SELECT 1;\nCOMMIT TRANSACTION;\n",
            2,
            "COMMIT",
        ),
        ("END", "SELECT 1;\nEND;\n", 2, "END"),
        (
            "END TRANSACTION",
            "SELECT 1;\n\nEND TRANSACTION;\n",
            3,
            "END",
        ),
        ("ROLLBACK", "SELECT 1;\nROLLBACK;\n", 2, "ROLLBACK"),
        (
            "ROLLBACK TO",
            "SAVEPOINT a;\nSELECT 1;\nROLLBACK TO a;\n",
            1,
            "SAVEPOINT",
        ),
        (
            "ROLLBACK TO alone",
            "SELECT 1;\nROLLBACK TO SAVEPOINT a;\n",
            2,
            "ROLLBACK",
        ),
        (
            "SAVEPOINT",
            "CREATE TABLE t (id INTEGER);\nSAVEPOINT sp;\n",
            2,
            "SAVEPOINT",
        ),
        ("RELEASE", "SELECT 1;\nRELEASE sp;\n", 2, "RELEASE"),
        (
            "RELEASE SAVEPOINT",
            "SELECT 1;\nRELEASE SAVEPOINT sp;\n",
            2,
            "RELEASE",
        ),
        (
            "line comment before keyword",
            "-- set things up\nCREATE TABLE t (id INTEGER);\n-- now commit\nCOMMIT;\n",
            4,
            "COMMIT",
        ),
        (
            "block comment before keyword",
            "/* multi\n   line */ BEGIN;\nSELECT 1;\n",
            2,
            "BEGIN",
        ),
        (
            "comment on same line",
            "SELECT 1; /* c */ -- x\n  /* y */ COMMIT;",
            2,
            "COMMIT",
        ),
        ("no trailing semicolon", "SELECT 1;\nCOMMIT", 2, "COMMIT"),
        ("VACUUM", "DELETE FROM t;\nVACUUM;\n", 2, "VACUUM"),
        ("vacuum into", "vacuum into 'x.db';\n", 1, "VACUUM"),
        (
            "ATTACH",
            "ATTACH DATABASE 'other.db' AS other;\n",
            1,
            "ATTACH",
        ),
        ("DETACH", "SELECT 1;\nDETACH other;\n", 2, "DETACH"),
        (
            "PRAGMA foreign_keys",
            "PRAGMA foreign_keys = OFF;\nSELECT 1;\n",
            1,
            "PRAGMA foreign_keys",
        ),
        (
            "PRAGMA main.foreign_keys=off",
            "SELECT 1;\nPRAGMA main.foreign_keys=off;\n",
            2,
            "PRAGMA foreign_keys",
        ),
        (
            "pragma foreign_keys(0)",
            "pragma foreign_keys(0);\n",
            1,
            "PRAGMA foreign_keys",
        ),
        (
            "PRAGMA quoted name",
            "PRAGMA \"foreign_keys\" = 0;",
            1,
            "PRAGMA foreign_keys",
        ),
        (
            "PRAGMA journal_mode",
            "PRAGMA journal_mode = WAL;\n",
            1,
            "PRAGMA journal_mode",
        ),
        (
            "PRAGMA synchronous",
            "PRAGMA synchronous=NORMAL;\n",
            1,
            "PRAGMA synchronous",
        ),
        (
            "PRAGMA locking_mode",
            "PRAGMA locking_mode = EXCLUSIVE;\n",
            1,
            "PRAGMA locking_mode",
        ),
        (
            "PRAGMA temp_store",
            "PRAGMA temp_store = MEMORY;\n",
            1,
            "PRAGMA temp_store",
        ),
        (
            "PRAGMA legacy_alter_table",
            "PRAGMA legacy_alter_table = ON;\n",
            1,
            "PRAGMA legacy_alter_table",
        ),
        (
            "after a trigger",
            "CREATE TRIGGER tr AFTER INSERT ON t BEGIN\n  SELECT 1;\nEND;\nCOMMIT;\n",
            4,
            "COMMIT",
        ),
        (
            "after a string with a semicolon",
            "INSERT INTO t VALUES ('a;b');\nCOMMIT;\n",
            2,
            "COMMIT",
        ),
    ];
    for &(name, sql, line, what) in cases {
        let e = validate(FILE, sql.as_bytes()).expect_err(name);
        let why = REJECTED_FIRST_WORDS
            .iter()
            .chain(REJECTED_PRAGMAS.iter())
            .find(|(k, _)| what == *k || what.strip_prefix("PRAGMA ") == Some(*k))
            .map(|(_, why)| *why)
            .unwrap();
        assert_eq!(
            e.message,
            format!("{FILE}:{line}: {what} is not allowed in a migration: {why}"),
            "{name}"
        );
        assert_eq!(e.category, Category::Validation, "{name}");
        assert_eq!(e.fields.file.as_deref(), Some(FILE), "{name}");
        assert_eq!(e.fields.line, Some(line), "{name}");
        assert_eq!(e.fields.what.as_deref(), Some(what), "{name}");
    }
}

/// Spot checks of whole messages, written out.
#[test]
fn exact_messages() {
    assert_eq!(
        message("SELECT 1;\nCOMMIT;"),
        format!("m.up.sql:2: COMMIT is not allowed in a migration: {TX}")
    );
    assert_eq!(
        message("VACUUM"),
        "m.up.sql:1: VACUUM is not allowed in a migration: VACUUM cannot run inside a transaction"
    );
    assert_eq!(
        message("attach 'x' as y"),
        "m.up.sql:1: ATTACH is not allowed in a migration: databases cannot be attached or detached inside a transaction"
    );
    assert_eq!(
        message("detach y"),
        "m.up.sql:1: DETACH is not allowed in a migration: databases cannot be attached or detached inside a transaction"
    );
    assert_eq!(
        message("PRAGMA foreign_keys=0"),
        "m.up.sql:1: PRAGMA foreign_keys is not allowed in a migration: it is a no-op inside a transaction; put `-- peng:foreign_keys off` on the first line instead"
    );
    for (name, why) in [
        (
            "journal_mode",
            "the journal mode cannot be changed inside a transaction",
        ),
        (
            "synchronous",
            "the safety level cannot be changed inside a transaction",
        ),
        (
            "locking_mode",
            "the locking mode cannot be changed safely inside a transaction",
        ),
        (
            "temp_store",
            "temp_store cannot be changed inside a transaction",
        ),
        (
            "legacy_alter_table",
            "it would change ALTER TABLE semantics for the rest of the connection",
        ),
        (
            "auto_vacuum",
            "it only takes effect after VACUUM, which cannot run inside a transaction",
        ),
        (
            "page_size",
            "it only takes effect after VACUUM, which cannot run inside a transaction",
        ),
        (
            "writable_schema",
            "editing sqlite_schema directly is not supported in migrations",
        ),
    ] {
        assert_eq!(
            message(&format!("PRAGMA {}", name.to_uppercase())),
            format!("m.up.sql:1: PRAGMA {name} is not allowed in a migration: {why}")
        );
    }
    assert_eq!(
        message("PRAGMA defer_foreign_keys = OFF"),
        format!(
            "m.up.sql:1: PRAGMA defer_foreign_keys =OFF is not allowed in a migration: {DEFER}"
        )
    );
    // The label is used exactly as given.
    let e = validate("dir with space/ü:1.sql", b"COMMIT").unwrap_err();
    assert!(
        e.message.starts_with("dir with space/ü:1.sql:1: COMMIT "),
        "{}",
        e.message
    );
}

/// Go `TestValidateMigrationSQL_AllowsTriggerBodiesAndStrings`.
#[test]
fn allows_trigger_bodies_and_strings() {
    for sql in [
        "CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT);\nINSERT INTO t (v) VALUES ('x');\n",
        "CREATE TABLE log (msg TEXT);
CREATE TRIGGER t_ai AFTER INSERT ON t
BEGIN
  INSERT INTO log (msg) VALUES (CASE WHEN new.v IS NULL THEN 'null' ELSE 'set' END);
  UPDATE t SET v = CASE new.v WHEN 'a' THEN 'A' ELSE new.v END WHERE id = new.id;
END;
INSERT INTO t (v) VALUES ('a');
",
        "CREATE TEMP TRIGGER IF NOT EXISTS tr BEFORE DELETE ON t
WHEN CASE WHEN old.id > 0 THEN 1 ELSE 0 END
BEGIN
  SELECT RAISE(ROLLBACK, 'no deletes');
END;",
        "CREATE TRIGGER tr AFTER UPDATE ON t BEGIN SELECT 1; SELECT 2; END",
        "create trigger tr after insert on t begin\n select case when 1 then 2 end;\nend;\n",
        "CREATE TABLE spans (id INTEGER, \"begin\" INTEGER, \"end\" INTEGER);
CREATE TRIGGER spans_fix AFTER INSERT ON spans
BEGIN
  UPDATE spans SET \"end\" = new.begin WHERE spans.end IS NULL AND id = new.id;
END;",
        "INSERT INTO t (v) VALUES ('BEGIN'), ('COMMIT;'), ('it''s; ROLLBACK');\n",
        "CREATE TABLE \"COMMIT\" (\"BEGIN\" TEXT, \"x\"\"y\" TEXT);\nSELECT \"BEGIN\" FROM \"COMMIT\";\n",
        "CREATE TABLE [END] ([ROLLBACK] TEXT, `SAVEPOINT` TEXT);\n",
        "-- BEGIN;\n-- COMMIT;\nSELECT 1; -- ROLLBACK\n",
        "/* BEGIN; COMMIT; */ SELECT 1;\n/*\nEND;\nVACUUM;\n*/\n",
        "PRAGMA defer_foreign_keys = ON;\nSELECT 1;\n",
        "PRAGMA user_version = 3;\nPRAGMA main.foreign_key_check;\n",
        "-- peng:foreign_keys off\nCREATE TABLE x (id INTEGER);\n",
        ";;\nSELECT 1;;\n",
        "INSERT INTO t (b) VALUES (x'00ff');\n",
    ] {
        accepted(sql.as_bytes());
    }
}

/// Go `TestValidateMigrationSQL_UnterminatedLiteral`.
#[test]
fn unterminated_literal() {
    assert_eq!(
        message("SELECT 1;\nINSERT INTO t VALUES ('oops);\n"),
        "m.up.sql:2: unterminated string literal"
    );
    assert_eq!(
        message("SELECT \"a"),
        "m.up.sql:1: unterminated quoted identifier"
    );
    assert_eq!(
        message("SELECT [a"),
        "m.up.sql:1: unterminated quoted identifier"
    );
    assert_eq!(
        message("SELECT `a"),
        "m.up.sql:1: unterminated quoted identifier"
    );
    assert_eq!(
        message("\nSELECT x'a"),
        "m.up.sql:2: unterminated blob literal"
    );
    // Lexing fails before any statement is checked: the error is the
    // literal, not the COMMIT before it.
    assert_eq!(
        message("COMMIT; 'a"),
        "m.up.sql:1: unterminated string literal"
    );
}

/// Go `TestReview_BOMIsWhitespace` (validator part).
#[test]
fn bom_is_whitespace() {
    for sep in [
        "\u{FEFF}",
        "\x0c",
        "\x0b",
        "\u{FEFF}\u{FEFF}",
        " \u{FEFF}\x0c\x0b",
    ] {
        let sql = format!("CREATE TABLE a(id);\n{sep}COMMIT;\nCREATE TABLE b(id);");
        assert_eq!(
            message(&sql),
            format!("m.up.sql:2: COMMIT is not allowed in a migration: {TX}"),
            "{sep:?}"
        );
    }
    // The BOM separates words, it does not join them.
    accepted("\u{FEFF}CREATE\u{FEFF}TABLE x(id);".as_bytes());
    // At the start of the input and after punctuation.
    assert!(message("\u{FEFF}COMMIT").contains("COMMIT is not allowed"));
    assert!(message("SELECT 1;\u{FEFF}VACUUM").contains("VACUUM is not allowed"));
    // Inside a word it is part of the word: "COMMIT\u{FEFF}" is not COMMIT,
    // and "\u{FEFF}" right after a word joins it.
    accepted("COMMIT\u{FEFF};".as_bytes());
    accepted("CO\u{FEFF}MMIT;".as_bytes());
    // A BOM after a quoted name in a PRAGMA does not change the name.
    assert!(message("PRAGMA 'foreign_keys'\u{FEFF}= 0").contains("PRAGMA foreign_keys"));
}

/// Go `TestReview_DeferForeignKeysOnlyOn` (validator part).
#[test]
fn defer_foreign_keys_only_on() {
    for q in [
        "PRAGMA defer_foreign_keys = ON",
        "PRAGMA defer_foreign_keys=on",
        "PRAGMA defer_foreign_keys = 1",
        "PRAGMA defer_foreign_keys = TRUE",
        "PRAGMA defer_foreign_keys = yes",
        "PRAGMA defer_foreign_keys = 'on'",
        "PRAGMA defer_foreign_keys = \"Yes\"",
        "PRAGMA defer_foreign_keys = [true]",
        "PRAGMA defer_foreign_keys(ON)",
        "PRAGMA main.defer_foreign_keys = 'ON'",
        "PRAGMA \"defer_foreign_keys\" = on",
    ] {
        accepted(format!("{q};").as_bytes());
    }
    for (q, value) in [
        ("PRAGMA defer_foreign_keys = OFF", "=OFF"),
        ("PRAGMA defer_foreign_keys = 0", "=0"),
        ("PRAGMA defer_foreign_keys = false", "=false"),
        ("PRAGMA defer_foreign_keys = no", "=no"),
        ("PRAGMA defer_foreign_keys = 'off'", "='off'"),
        ("PRAGMA defer_foreign_keys(0)", "(0)"),
        ("PRAGMA defer_foreign_keys = 2", "=2"),
        ("PRAGMA defer_foreign_keys = -1", "=-1"),
        ("PRAGMA defer_foreign_keys", ""),
        ("PRAGMA main.defer_foreign_keys = off", "=off"),
        ("PRAGMA 'defer_foreign_keys' = no", "=no"),
        ("PRAGMA [defer_foreign_keys] = OFF", "=OFF"),
    ] {
        assert_eq!(
            message(&format!("{q};")),
            format!(
                "m.up.sql:1: PRAGMA defer_foreign_keys {value} is not allowed in a migration: {DEFER}"
            ),
            "{q}"
        );
    }
}

#[test]
fn defer_foreign_keys_value_shapes() {
    accepted(b"PRAGMA defer_foreign_keys = 'TRUE'");
    accepted(b"PRAGMA defer_foreign_keys = `yes`");
    accepted(b"PRAGMA defer_foreign_keys = [1]");
    let rejected = |q: &str, what: &str| {
        let e = validate("m.up.sql", q.as_bytes()).unwrap_err();
        assert_eq!(e.fields.what.as_deref(), Some(what), "{q}");
    };
    // Doubled quotes unescape: o'n and o"n are not "on".
    rejected(
        "PRAGMA defer_foreign_keys = 'o''n'",
        "PRAGMA defer_foreign_keys ='o''n'",
    );
    rejected(
        "PRAGMA defer_foreign_keys = \"o\"\"n\"",
        "PRAGMA defer_foreign_keys =\"o\"\"n\"",
    );
    // Numbers, parameters and blobs are values; punctuation is not.
    accepted(b"PRAGMA defer_foreign_keys = 1");
    rejected(
        "PRAGMA defer_foreign_keys = 1.0",
        "PRAGMA defer_foreign_keys =1.0",
    );
    rejected(
        "PRAGMA defer_foreign_keys = ?",
        "PRAGMA defer_foreign_keys =?",
    );
    rejected(
        "PRAGMA defer_foreign_keys = x'01'",
        "PRAGMA defer_foreign_keys =x'01'",
    );
    rejected(
        "PRAGMA defer_foreign_keys = (",
        "PRAGMA defer_foreign_keys =(",
    );
    rejected(
        "PRAGMA defer_foreign_keys = = on",
        "PRAGMA defer_foreign_keys ==on",
    );
    rejected(
        "PRAGMA defer_foreign_keys on",
        "PRAGMA defer_foreign_keys on",
    );
    rejected(
        "PRAGMA defer_foreign_keys = on on",
        "PRAGMA defer_foreign_keys =onon",
    );
    rejected(
        "PRAGMA defer_foreign_keys (on",
        "PRAGMA defer_foreign_keys (on",
    );
    rejected(
        "PRAGMA defer_foreign_keys (on(",
        "PRAGMA defer_foreign_keys (on(",
    );
    rejected(
        "PRAGMA defer_foreign_keys )on)",
        "PRAGMA defer_foreign_keys )on)",
    );
    rejected(
        "PRAGMA defer_foreign_keys = on)",
        "PRAGMA defer_foreign_keys =on)",
    );
    rejected(
        "PRAGMA defer_foreign_keys (on)x",
        "PRAGMA defer_foreign_keys (on)x",
    );
    rejected(
        "PRAGMA defer_foreign_keys = ()",
        "PRAGMA defer_foreign_keys =()",
    );
    // ( v ) with = in the middle position is not a value.
    rejected(
        "PRAGMA defer_foreign_keys (=)",
        "PRAGMA defer_foreign_keys (=)",
    );
    // Go's ToLower keeps ſ and ı, and maps İ to i: none of these is an "on"
    // spelling.
    rejected(
        "PRAGMA defer_foreign_keys = yeſ",
        "PRAGMA defer_foreign_keys =yeſ",
    );
    rejected(
        "PRAGMA defer_foreign_keys = İ",
        "PRAGMA defer_foreign_keys =İ",
    );
    rejected(
        "PRAGMA defer_foreign_keys = truİ",
        "PRAGMA defer_foreign_keys =truİ",
    );
    // Quoted spellings are lower-cased after unquoting.
    accepted(b"PRAGMA defer_foreign_keys = 'YES'; PRAGMA defer_foreign_keys(\"On\")");
}

/// Go `TestReview_TriggerEndOnlyAtStatementStart` (validator part).
#[test]
fn trigger_body_case_end() {
    let src = "CREATE TABLE t(\"end\" INTEGER); CREATE TABLE dst(v INTEGER); \
               CREATE TRIGGER tr AFTER INSERT ON t BEGIN INSERT INTO dst SELECT end; SELECT 1; END;";
    accepted(src.as_bytes());
    let with_case = "CREATE TRIGGER tr2 AFTER INSERT ON t BEGIN INSERT INTO dst SELECT CASE WHEN 1 THEN 2 END; END;\nCOMMIT;";
    assert_eq!(
        message(with_case),
        format!("m.up.sql:2: COMMIT is not allowed in a migration: {TX}")
    );
    // A COMMIT inside the body is part of the trigger, not a statement.
    accepted(
        b"CREATE TRIGGER t AFTER INSERT ON x BEGIN SELECT CASE WHEN 1 THEN 2 END; COMMIT; END;",
    );
    // Without the body's END, a later COMMIT stays inside the trigger.
    accepted(b"CREATE TRIGGER t AFTER INSERT ON x BEGIN SELECT 1;\nCOMMIT;");
    // The CASE in WHEN, before BEGIN.
    assert!(message(
        "CREATE TEMP TRIGGER t BEFORE DELETE ON x WHEN CASE WHEN 1 THEN 1 END BEGIN SELECT 1; END; ROLLBACK;"
    )
    .contains("ROLLBACK is not allowed"));
}

/// Go `TestReview_PragmaNamesInAnyQuoting`.
#[test]
fn pragma_names_in_any_quoting() {
    for (q, what) in [
        ("PRAGMA 'foreign_keys' = OFF", "PRAGMA foreign_keys"),
        ("PRAGMA \"journal_mode\" = WAL", "PRAGMA journal_mode"),
        ("PRAGMA [synchronous] = 0", "PRAGMA synchronous"),
        ("PRAGMA `temp_store` = 1", "PRAGMA temp_store"),
        (
            "PRAGMA main.'legacy_alter_table' = 1",
            "PRAGMA legacy_alter_table",
        ),
        (
            "PRAGMA \"main\".\"writable_schema\" = 1",
            "PRAGMA writable_schema",
        ),
        (
            "PRAGMA [main].[Locking_Mode] = EXCLUSIVE",
            "PRAGMA locking_mode",
        ),
        ("PRAGMA 'Auto_Vacuum' = FULL", "PRAGMA auto_vacuum"),
    ] {
        let e = validate("m.up.sql", format!("{q};").as_bytes()).unwrap_err();
        assert_eq!(e.fields.what.as_deref(), Some(what), "{q}");
    }
}

#[test]
fn pragma_name_corners() {
    let what = |q: &str| {
        validate("m", q.as_bytes())
            .err()
            .and_then(|e| e.fields.what)
    };
    // Doubled quotes unescape.
    assert_eq!(what("PRAGMA \"foreign\"\"keys\""), None);
    assert_eq!(what("PRAGMA 'page_size'"), Some("PRAGMA page_size".into()));
    assert_eq!(what("PRAGMA `page_size`"), Some("PRAGMA page_size".into()));
    // [x] has no escape: [page_size]] is [page_size] then "]".
    assert_eq!(what("PRAGMA [page_size]]"), Some("PRAGMA page_size".into()));
    // A schema qualifier needs at least four tokens.
    assert_eq!(
        what("PRAGMA main.page_size"),
        Some("PRAGMA page_size".into())
    );
    assert_eq!(what("PRAGMA main."), None);
    assert_eq!(what("PRAGMA page_size."), Some("PRAGMA page_size".into()));
    // Not a qualifier when token 3 is not ".".
    assert_eq!(
        what("PRAGMA page_size = 1"),
        Some("PRAGMA page_size".into())
    );
    assert_eq!(what("PRAGMA main page_size x"), None);
    // The qualifier is skipped whatever it is, even a non-name.
    assert_eq!(what("PRAGMA 1.page_size = 1"), None); // "1.page_size" is one number token
    assert_eq!(
        what("PRAGMA (.page_size x"),
        Some("PRAGMA page_size".into())
    );
    // No name, or a name that cannot be one.
    assert_eq!(what("PRAGMA"), None);
    assert_eq!(what("PRAGMA ;"), None);
    assert_eq!(what("PRAGMA 1"), None);
    assert_eq!(what("PRAGMA ?page_size"), None);
    assert_eq!(what("PRAGMA (page_size)"), None);
    // The name is the second token: a quoted PRAGMA keyword is no PRAGMA.
    assert_eq!(what("\"PRAGMA\" page_size"), None);
    // Mixed case, and the line of the name token.
    let e = validate("m", b"PRAGMA\nmain\n.\nPAGE_SIZE").unwrap_err();
    assert_eq!(e.fields.line, Some(4));
    assert_eq!(
        e.message,
        "m:4: PRAGMA page_size is not allowed in a migration: it only takes effect after VACUUM, which cannot run inside a transaction"
    );
    let e = validate("m", b"PRAGMA\ndefer_foreign_keys\n=\noff").unwrap_err();
    assert_eq!(e.fields.line, Some(2));
    // Other PRAGMAs pass.
    accepted(
        b"PRAGMA user_version = 1; PRAGMA foreign_key_check; PRAGMA table_info(t); PRAGMA optimize",
    );
    accepted(b"PRAGMA foreign_keyss = 0; PRAGMA foreign_key = 0; PRAGMA defer_foreign_key = 0");
}

#[test]
fn first_token_must_be_a_bare_word() {
    accepted(
        b"'COMMIT'; \"COMMIT\"; [COMMIT]; `COMMIT`; (COMMIT); 1 COMMIT; ?COMMIT; x'00' COMMIT",
    );
    accepted(b"SELECT 1 COMMIT; WITH x AS (SELECT 1) VACUUM");
    // Only the first word counts.
    accepted(b"CREATE TABLE commit_log (begin TEXT, end TEXT); INSERT INTO t SELECT * FROM vacuum");
    // Keywords followed by anything.
    assert!(message("COMMIT TRANSACTION foo bar").contains("COMMIT is not allowed"));
    assert!(message("end.x").contains("END is not allowed"));
    assert!(message("savepoint").contains("SAVEPOINT is not allowed"));
    assert!(message("RELEASE").contains("RELEASE is not allowed"));
    assert!(message("rollback").contains("ROLLBACK is not allowed"));
    // Words that only start like keywords pass.
    accepted(b"COMMITS; BEGINNING; ENDS; VACUUMS; ATTACHED; PRAGMAS foreign_keys");
}

#[test]
fn non_ascii_keywords_follow_go_case_mapping() {
    // strings.ToUpper maps ı (U+0131) to I and ſ (U+017F) to S.
    assert!(message("commıt").contains(":1: COMMIT is not allowed"));
    assert!(message("ſavepoint x").contains(":1: SAVEPOINT is not allowed"));
    assert!(message("releaſe x").contains(":1: RELEASE is not allowed"));
    assert!(message("begın").contains(":1: BEGIN is not allowed"));
    assert!(message("attach 'a' as b; detach b").contains("ATTACH"));
    // strings.ToLower maps İ (U+0130) to i and K (U+212A) to k, for PRAGMA
    // names.
    assert!(message("PRAGMA foreİgn_keys = 0").contains("PRAGMA foreign_keys is not allowed"));
    assert!(message("PRAGMA loc\u{212A}ing_mode").contains("PRAGMA locking_mode"));
    assert!(message("PRAGMA \"FOREİGN_\u{212A}EYS\"").contains("PRAGMA foreign_keys"));
    // The other directions keep the rune, so these pass.
    accepted("BEGİN; \u{212A}EY; PRAGMA foreıgn_keys; PRAGMA ſynchronous = 0".as_bytes());
    accepted("ÇOMMIT; COMMİT; COMMIT\u{301}; ＣＯＭＭＩＴ".as_bytes());
    // Invalid UTF-8 in a word never matches.
    accepted(b"COMMIT\xff; \xffCOMMIT; COMM\xc4IT; PRAGMA foreign_keys\xff = 0");
    // A trigger head and body keywords in non-ASCII spellings Go
    // upper-cases are identifiers, as in SQLite: no trigger, no body, no
    // CASE (structure_keywords_fold_ascii_only).
    assert!(message("create trıgger t begın select 1; commıt; end").contains(":1: COMMIT"));
    assert!(message("create trigger t begin select caſe end; end; commit").contains(":1: COMMIT"));
}

#[test]
fn defer_foreign_keys_message_keeps_raw_text() {
    // <WHAT> is the tokens after the name, concatenated without whitespace
    // or comments, as written.
    let e = validate("m", b"PRAGMA defer_foreign_keys /* c */ = -- x\n 'No'").unwrap_err();
    assert_eq!(
        e.fields.what.as_deref(),
        Some("PRAGMA defer_foreign_keys ='No'")
    );
    assert_eq!(e.fields.line, Some(1));
    // Non-ASCII stays as it is.
    let e = validate("m", "PRAGMA defer_foreign_keys = ön".as_bytes()).unwrap_err();
    assert_eq!(
        e.fields.what.as_deref(),
        Some("PRAGMA defer_foreign_keys =ön")
    );
    // Invalid UTF-8 becomes one U+FFFD per byte, as Go's encoding/json
    // writes the message.
    let e = validate("m", b"PRAGMA defer_foreign_keys = \xff\xe2\x80x").unwrap_err();
    assert_eq!(
        e.fields.what.as_deref(),
        Some("PRAGMA defer_foreign_keys =\u{FFFD}\u{FFFD}\u{FFFD}x")
    );
    assert_eq!(
        e.message,
        format!(
            "m:1: PRAGMA defer_foreign_keys =\u{FFFD}\u{FFFD}\u{FFFD}x is not allowed in a migration: {DEFER}"
        )
    );
}

#[test]
fn go_json_string_replaces_each_invalid_byte() {
    assert_eq!(go_json_string(b""), "");
    assert_eq!(go_json_string("aé€😀".as_bytes()), "aé€😀");
    assert_eq!(go_json_string(b"\xff"), "\u{FFFD}");
    // A truncated sequence is one U+FFFD per byte in Go.
    assert_eq!(go_json_string(b"\xe2\x82"), "\u{FFFD}\u{FFFD}");
    assert_eq!(go_json_string(b"\xed\xa0\x80"), "\u{FFFD}\u{FFFD}\u{FFFD}");
    assert_eq!(go_json_string(b"a\xc0\xafb"), "a\u{FFFD}\u{FFFD}b");
}

#[test]
fn value_unquotes() {
    let tok = |kind, text: &'static [u8]| Tok {
        kind,
        text,
        line: 1,
    };
    assert_eq!(&*value(&tok(Kind::Word, b"abc")), b"abc");
    assert_eq!(&*value(&tok(Kind::Other, b"x'01'")), b"x'01'");
    assert_eq!(&*value(&tok(Kind::Str, b"''")), b"");
    assert_eq!(&*value(&tok(Kind::Str, b"'a''b'''")), b"a'b'");
    assert_eq!(&*value(&tok(Kind::Str, b"'a\"\"b'")), b"a\"\"b");
    assert_eq!(
        &*value(&tok(Kind::QuotedIdent, b"\"a\"\"\"\"b\"")),
        b"a\"\"b"
    );
    assert_eq!(&*value(&tok(Kind::QuotedIdent, b"`a``b`")), b"a`b");
    assert_eq!(&*value(&tok(Kind::QuotedIdent, b"[a]]b]")), b"a]]b");
    assert_eq!(&*value(&tok(Kind::QuotedIdent, b"[a''b]")), b"a''b");
    // Three quotes in a row: the first two are one, the third stays.
    assert_eq!(&*value(&tok(Kind::Str, b"'a'''")), b"a'");
    // value() is strings.ReplaceAll(inner, qq, q) even for a lone quote,
    // which the lexer never leaves inside a token.
    assert_eq!(&*value(&tok(Kind::Str, b"'a'b'")), b"a'b");
    assert_eq!(&*value(&tok(Kind::QuotedIdent, b"\"\"a\"")), b"\"a");
}

#[test]
fn statements_after_errors_and_order() {
    // The first rejected statement wins.
    assert!(message("VACUUM; COMMIT").contains("VACUUM is not allowed"));
    assert!(message("SELECT 1; PRAGMA journal_mode; BEGIN").contains("PRAGMA journal_mode"));
    accepted(b"");
    accepted(b"   \n-- nothing\n/* nothing */");
    accepted(b"SELECT 1");
}

#[test]
fn line_numbers_count_newlines_only() {
    assert_eq!(
        message("\r\r\rCOMMIT"),
        format!("m.up.sql:1: COMMIT is not allowed in a migration: {TX}")
    );
    assert!(message("\r\n\r\nCOMMIT").starts_with("m.up.sql:3: "));
    assert!(message("'a\nb\nc';\nCOMMIT").starts_with("m.up.sql:4: "));
    assert!(message("/*\n\n*/COMMIT").starts_with("m.up.sql:3: "));
    assert!(message("-- a\n-- b\nCOMMIT").starts_with("m.up.sql:3: "));
    // Newlines inside a blob are not counted (Go).
    assert!(message("SELECT x'\n\n';\nCOMMIT").starts_with("m.up.sql:2: "));
    // Multi-line statement: the line of the first token.
    assert!(message("\n\nCOMMIT\n\nTRANSACTION").starts_with("m.up.sql:3: "));
}

/// Go `TestValidateMigrationSQL_StructureKeywordsFoldASCIIOnly`: SQLite's
/// tokenizer recognises keywords in ASCII only, so `caſe`, `begın` and
/// `trıgger` are identifiers to it and must not decide where a trigger body
/// begins or ends. Transaction control keeps Go's Unicode case mapping.
#[test]
fn structure_keywords_fold_ascii_only() {
    let rejected: &[(&str, &str)] = &[
        (
            "CREATE TABLE x(a); CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT 1 AS caſe; END; COMMIT;",
            "m.up.sql:1: COMMIT",
        ),
        (
            "CREATE TRIGGER tr AFTER INSERT ON x BEGIN\n  SELECT caſe FROM x;\nEND;\nBEGIN;\n",
            "m.up.sql:4: BEGIN",
        ),
        (
            "CREATE TRIGGER tr AFTER INSERT ON x WHEN caſe BEGIN SELECT 1; END;\nCOMMIT;",
            "m.up.sql:2: COMMIT",
        ),
        (
            "CREATE TRIGGER tr AFTER INSERT ON x begın SELECT 1;\nEND;",
            "m.up.sql:2: END",
        ),
        (
            "create trıgger t begin select 1;\ncommit;\nend;",
            "m.up.sql:2: COMMIT",
        ),
        (
            "CREATE TEMP TRıGGER t BEGIN SELECT 1;\nROLLBACK;\nEND;",
            "m.up.sql:2: ROLLBACK",
        ),
        ("SELECT 1 AS caſe;\ncommıt;", "m.up.sql:2: COMMIT"),
        ("SELECT 1;\nbegın;", "m.up.sql:2: BEGIN"),
    ];
    for (sql, want) in rejected {
        let msg = message(sql);
        assert!(
            msg.starts_with(&format!("{want} is not allowed in a migration: ")),
            "{sql:?}: {msg}"
        );
    }
    accepted(
        "CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT 1; endı; END;\nSELECT 2;".as_bytes(),
    );
    accepted(
        "CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT CASE caſe WHEN 1 THEN 2 END; END;\nSELECT 2;"
            .as_bytes(),
    );
    accepted("CREATE TRIGGER tr AFTER INSERT ON x BEGIN SELECT begın; END;\nSELECT 2;".as_bytes());
}
