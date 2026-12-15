use super::*;

/// The engine's settings plus the per-file flags, which these tests set
/// for every file at once.
#[derive(Debug, Clone, Default)]
struct TestSettings {
    selection: Selection,
    sqlite_version: Option<Version>,
    replay: bool,
    assume_in_transaction: bool,
    peng: bool,
    foreign_keys_off_directive: Option<String>,
    foreign_keys_off: bool,
}

impl TestSettings {
    fn engine(&self) -> super::Settings {
        super::Settings {
            selection: self.selection.clone(),
            sqlite_version: self.sqlite_version,
            replay: self.replay,
            foreign_keys_off_directive: self.foreign_keys_off_directive.clone(),
            foreign_keys_off: self.foreign_keys_off,
        }
    }
}

fn settings() -> Settings {
    Settings {
        replay: true,
        ..Settings::default()
    }
}

type Settings = TestSettings;

fn input<'a>(name: &'a str, source: &'a str, lint: bool) -> Input<'a> {
    Input {
        new_in_change: false,
        name,
        source,
        lint,
        assume_in_transaction: false,
        peng: false,
    }
}

fn run(files: &[(&str, &str)], s: &Settings) -> Vec<Vec<Finding>> {
    let inputs: Vec<Input<'_>> = files
        .iter()
        .map(|(name, source)| Input {
            assume_in_transaction: s.assume_in_transaction,
            peng: s.peng,
            ..input(name, source, true)
        })
        .collect();
    lint(&inputs, &s.engine(), &mut |w| {
        panic!("unexpected warning: {w}")
    })
}

/// Marks where one file ends and the next begins in a test's SQL: a table
/// created before it is not new to the statements after it.
const NEXT_FILE: &str = "-- @next-file\n";

/// The rules reported for the last file of `src` (see [`NEXT_FILE`]).
fn rules_of(src: &str, s: &Settings) -> Vec<String> {
    let parts: Vec<&str> = src.split(NEXT_FILE).collect();
    let names: Vec<String> = (0..parts.len()).map(|i| format!("m{i}.sql")).collect();
    let files: Vec<(&str, &str)> = names
        .iter()
        .map(String::as_str)
        .zip(parts.iter().copied())
        .collect();
    run(&files, s)
        .pop()
        .unwrap()
        .into_iter()
        .map(|f| f.rule)
        .collect()
}

fn has(src: &str, s: &Settings, rule: &str) -> bool {
    rules_of(src, s).iter().any(|r| r == rule)
}

#[test]
fn clean_migration_has_no_findings() {
    let src = "CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL UNIQUE, created_at TEXT NOT NULL DEFAULT (datetime('now')));\nCREATE INDEX users_created ON users (created_at);\nINSERT INTO users (email, created_at) VALUES ('a@example.com', '2024-01-01');\n";
    assert_eq!(rules_of(src, &settings()), Vec::<String>::new());
}

#[test]
fn replay_failures_map_to_rules() {
    let s = settings();
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT);\n-- @next-file\n";
    assert!(has(
        &format!("{base}ALTER TABLE t ADD COLUMN b TEXT NOT NULL;"),
        &s,
        "sqlite-add-column-not-null-without-default"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t ADD COLUMN b TEXT UNIQUE;"),
        &s,
        "sqlite-add-column-unsupported-constraint"
    ));
    assert!(has(
        &format!("{base}CREATE INDEX t_a ON t (a);\nALTER TABLE t DROP COLUMN a;"),
        &s,
        "sqlite-drop-column-unsupported"
    ));
    assert!(has(
        &format!("{base}INSERT INTO nope VALUES (1);"),
        &s,
        "sqlite-statement-fails"
    ));
    let f = run(&[("m.sql", "CREATE TABLE t (id INTEGER,);")], &s).remove(0);
    assert_eq!(f[0].rule, "syntax-error");
    assert_eq!(f[0].level, Level::Error);
}

#[test]
fn failure_offset_points_at_the_token() {
    let src = "CREATE TABLE t (id INTEGER);\nSELECT nope FROM t;";
    let f = run(&[("m.sql", src)], &settings()).remove(0);
    assert_eq!(f.len(), 1, "{f:?}");
    assert_eq!(&src[f[0].start..f[0].end], "nope");
    assert_eq!(f[0].start_pos.line, 2);
}

#[test]
fn only_the_first_failure_per_file() {
    let src = "INSERT INTO a VALUES (1);\nINSERT INTO b VALUES (1);";
    let r = rules_of(src, &settings());
    assert_eq!(r, ["sqlite-statement-fails"]);
}

#[test]
fn replay_uses_earlier_files() {
    let files = [
        ("m/001.sql", "CREATE TABLE t (id INTEGER PRIMARY KEY);"),
        ("m/002.sql", "ALTER TABLE t ADD COLUMN n TEXT;"),
    ];
    let f = run(&files, &settings());
    assert!(f.iter().all(Vec::is_empty), "{f:?}");
}

#[test]
fn context_failure_turns_replay_off_with_a_warning() {
    let inputs = [
        input("001.sql", "INSERT INTO missing VALUES (1);", false),
        input("002.sql", "INSERT INTO also_missing VALUES (1);", true),
    ];
    let mut warnings = Vec::new();
    let f = lint(&inputs, &settings().engine(), &mut |w| warnings.push(w));
    assert!(f[0].is_empty());
    assert!(f[1].is_empty(), "{:?}", f[1]);
    assert_eq!(warnings.len(), 1);
    assert!(
        warnings[0].starts_with("001.sql:1: replay failed"),
        "{warnings:?}"
    );
}

#[test]
fn down_files_replay_after_their_up_and_roll_back() {
    let files = [
        ("m/1_a.down.sql", "DROP TABLE a;"),
        ("m/1_a.up.sql", "CREATE TABLE a (id INTEGER PRIMARY KEY);"),
        (
            "m/2_b.up.sql",
            "CREATE TABLE b (id INTEGER PRIMARY KEY, a_id INTEGER REFERENCES a (id));\nCREATE INDEX b_a ON b (a_id);",
        ),
    ];
    let f = run(&files, &settings());
    // The down replays after its up (no "no such table"), and is rolled
    // back, so 2_b still finds table a. It drops the table its own up
    // created, which is what a down is for: not a finding.
    assert!(f[0].is_empty(), "{f:?}");
    assert!(f[1].is_empty() && f[2].is_empty(), "{f:?}");
}

#[test]
fn dbmate_and_goose_sections() {
    let dbmate = "-- migrate:up\nCREATE TABLE a (id INTEGER);\n\n-- migrate:down\nDROP TABLE a;\n";
    let goose = "-- +goose Up\nCREATE TABLE b (id INTEGER);\n-- +goose Down\nDROP TABLE b;\n";
    let f = run(
        &[
            ("1.sql", dbmate),
            ("2.sql", goose),
            (
                "3.sql",
                "INSERT INTO a VALUES (1); INSERT INTO b VALUES (1);",
            ),
        ],
        &settings(),
    );
    // Down sections are linted but do not change the schema. Dropping the
    // table the up section created is what a down section is for (the
    // table is new in the file), so it is not reported.
    assert_eq!(
        f[0].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        Vec::<&str>::new()
    );
    assert_eq!(
        f[1].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        Vec::<&str>::new()
    );
    assert!(f[2].is_empty(), "{:?}", f[2]);
}

#[test]
fn table_rebuild_with_foreign_keys_on() {
    let s = settings();
    let schema = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\nCREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER REFERENCES authors (id) ON DELETE CASCADE);\n";
    let rebuild = "CREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT);\nINSERT INTO authors_new (id) SELECT id FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_new RENAME TO authors;\n";
    let f = run(&[("001.sql", schema), ("002.sql", rebuild)], &s);
    let r: Vec<&str> = f[1].iter().map(|f| f.rule.as_str()).collect();
    // A rebuild: no ban-drop-table or renaming-table, but the FK hazard.
    assert_eq!(
        r,
        ["sqlite-table-rebuild-with-foreign-keys-on"],
        "{:?}",
        f[1]
    );
    assert!(f[1][0].message.contains("`books`"), "{}", f[1][0].message);

    // Foreign keys turned off first: fine.
    let off = format!("PRAGMA foreign_keys = OFF;\n{rebuild}PRAGMA foreign_keys = ON;\n");
    let f = run(&[("001.sql", schema), ("002.sql", &off)], &s);
    assert!(f[1].is_empty(), "{:?}", f[1]);

    // A plain drop of a parent: both.
    let f = run(
        &[("001.sql", schema), ("002.sql", "DROP TABLE authors;")],
        &s,
    );
    let r: Vec<&str> = f[1].iter().map(|f| f.rule.as_str()).collect();
    assert_eq!(
        r,
        [
            "ban-drop-table",
            "sqlite-table-rebuild-with-foreign-keys-on"
        ]
    );

    // peng mode: the directive turns foreign keys off.
    let peng = Settings {
        peng: true,
        assume_in_transaction: true,
        ..s.clone()
    };
    let directive = format!("-- peng:foreign_keys off\n{rebuild}");
    let f = run(&[("001.sql", schema), ("002.sql", &directive)], &peng);
    assert!(f[1].is_empty(), "{:?}", f[1]);
}

#[test]
fn transaction_rules() {
    let tx = Settings {
        assume_in_transaction: true,
        ..settings()
    };
    let plain = settings();
    for (src, rule) in [
        (
            "BEGIN;\nCREATE TABLE a (x);\nCOMMIT;",
            "sqlite-not-allowed-in-transaction",
        ),
        (
            "PRAGMA foreign_keys = OFF;",
            "sqlite-not-allowed-in-transaction",
        ),
        (
            "PRAGMA main.journal_mode = WAL;",
            "sqlite-not-allowed-in-transaction",
        ),
        ("VACUUM;", "sqlite-not-allowed-in-transaction"),
        ("ATTACH 'x.db' AS x;", "sqlite-not-allowed-in-transaction"),
    ] {
        assert!(has(src, &tx, rule), "{src}");
        assert!(!has(src, &plain, rule), "{src}");
    }
    assert!(has("VACUUM;", &plain, "sqlite-vacuum-in-migration"));
    assert!(!has(
        "PRAGMA user_version = 3;",
        &tx,
        "sqlite-not-allowed-in-transaction"
    ));
    // The file can opt out, as with squawk.
    assert!(!has(
        "-- peng-lint-disable-assume-in-transaction\nVACUUM;",
        &tx,
        "sqlite-not-allowed-in-transaction"
    ));
}

#[test]
fn engine_validator_in_peng_mode() {
    let peng = Settings {
        peng: true,
        assume_in_transaction: true,
        ..settings()
    };
    let f = run(&[("m.sql", "CREATE TABLE a (x);\nPRAGMA writable_schema = ON;\nPRAGMA defer_foreign_keys = OFF;\nCOMMIT;")], &peng).remove(0);
    let r: Vec<&str> = f.iter().map(|f| f.rule.as_str()).collect();
    assert_eq!(
        r,
        [
            "peng-migration-rejected",
            "peng-migration-rejected",
            "sqlite-not-allowed-in-transaction"
        ],
        "{f:?}"
    );
    assert!(f[0].message.contains("writable_schema"), "{}", f[0].message);
    assert_eq!(f[1].start_pos.line, 3);
    // defer_foreign_keys = ON is allowed.
    assert!(!has(
        "PRAGMA defer_foreign_keys = ON;",
        &peng,
        "peng-migration-rejected"
    ));
}

#[test]
fn token_rules() {
    let s = Settings {
        selection: Selection::new(
            &[
                "prefer-strict-tables".into(),
                "prefer-without-autoincrement".into(),
            ],
            &[],
        ),
        ..settings()
    };
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT) STRICT;\n-- @next-file\n";
    assert!(has(
        &format!("{base}INSERT INTO t (a) VALUES (?);"),
        &s,
        "sqlite-bound-parameter"
    ));
    assert!(has(
        &format!("{base}UPDATE t SET a = :name;"),
        &s,
        "sqlite-bound-parameter"
    ));
    assert!(!has(
        &format!("{base}UPDATE t SET a = ':name';"),
        &s,
        "sqlite-bound-parameter"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t ADD COLUMN c TEXT DEFAULT CURRENT_TIMESTAMP;"),
        &s,
        "sqlite-add-column-non-constant-default"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t ADD c TEXT DEFAULT (lower('X'));"),
        &s,
        "sqlite-add-column-non-constant-default"
    ));
    assert!(!has(
        &format!("{base}ALTER TABLE t ADD COLUMN c TEXT DEFAULT 'x';"),
        &s,
        "sqlite-add-column-non-constant-default"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t RENAME COLUMN a TO b;"),
        &s,
        "renaming-column"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t RENAME TO u;"),
        &s,
        "renaming-table"
    ));
    assert!(has(
        &format!("{base}ALTER TABLE t DROP COLUMN a;"),
        &s,
        "ban-drop-column"
    ));
    assert!(has(
        "CREATE TABLE p (loc POINT, label STRING);",
        &s,
        "sqlite-type-affinity-surprise"
    ));
    assert_eq!(
        rules_of("CREATE TABLE p (loc POINT, label STRING, n BIGINT, u UNSIGNED BIG INT, v VARCHAR(10)) STRICT;", &s)
            .iter()
            .filter(|r| *r == "sqlite-type-affinity-surprise")
            .count(),
        0,
        "STRICT tables have no affinity surprises"
    );
    assert_eq!(
        rules_of("CREATE TABLE p (loc POINT, label STRING, n BIGINT, u UNSIGNED BIG INT, v VARCHAR(10));", &s)
            .iter()
            .filter(|r| *r == "sqlite-type-affinity-surprise")
            .count(),
        2
    );
    assert!(has(
        "CREATE TABLE q (id INTEGER PRIMARY KEY);",
        &s,
        "prefer-strict-tables"
    ));
    assert!(!has(
        "CREATE TEMP TABLE q (id INTEGER PRIMARY KEY);",
        &s,
        "prefer-strict-tables"
    ));
    assert!(has(
        "CREATE TABLE q (id INTEGER PRIMARY KEY AUTOINCREMENT) STRICT;",
        &s,
        "prefer-without-autoincrement"
    ));
    // Opt-in rules are off by default.
    assert!(!has(
        "CREATE TABLE q (id INTEGER PRIMARY KEY AUTOINCREMENT);",
        &settings(),
        "prefer-without-autoincrement"
    ));
    assert!(!has(
        "CREATE TABLE q (id INTEGER PRIMARY KEY);",
        &settings(),
        "prefer-strict-tables"
    ));
}

#[test]
fn requires_version() {
    let old = Settings {
        sqlite_version: Some("3.31".parse().unwrap()),
        ..settings()
    };
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT);\n";
    for src in [
        "ALTER TABLE t DROP COLUMN a;",
        "INSERT INTO t (a) VALUES ('x') RETURNING id;",
        "CREATE TABLE s (id INTEGER) STRICT;",
        "SELECT a ->> '$.x' FROM t;",
        "SELECT unixepoch();",
    ] {
        assert!(
            has(&format!("{base}{src}"), &old, "sqlite-requires-version"),
            "{src}"
        );
        assert!(
            !has(
                &format!("{base}{src}"),
                &settings(),
                "sqlite-requires-version"
            ),
            "{src}"
        );
    }
    assert!(!has(
        &format!("{base}ALTER TABLE t RENAME COLUMN a TO b;"),
        &old,
        "sqlite-requires-version"
    ));
    assert!("3".parse::<Version>().is_ok());
    assert!("4.0".parse::<Version>().is_err());
    assert!("3.x".parse::<Version>().is_err());
}

#[test]
fn ignores_and_unknown_names() {
    let s = settings();
    let src = "CREATE TABLE t (id INTEGER PRIMARY KEY);\n-- squawk-ignore ban-drop-table, not-a-rule\nDROP TABLE t;";
    let f = run(&[("m.sql", src)], &s).remove(0);
    let r: Vec<&str> = f.iter().map(|f| f.rule.as_str()).collect();
    assert_eq!(r, ["unused-ignore"]);
    let f = run(
        &[(
            "m.sql",
            "-- peng-lint-ignore-file\nINSERT INTO nope VALUES (?);",
        )],
        &s,
    )
    .remove(0);
    assert!(f.is_empty(), "{f:?}");
}

#[test]
fn exclusions_and_no_replay() {
    let s = Settings {
        selection: Selection::new(&[], &["ban-drop-table".into()]),
        ..settings()
    };
    assert!(rules_of("CREATE TABLE t (x);\nDROP TABLE t;", &s).is_empty());
    let off = Settings {
        replay: false,
        ..Settings::default()
    };
    assert!(rules_of("INSERT INTO nope VALUES (1);", &off).is_empty());
}

#[test]
fn replay_order_places_downs_after_ups() {
    let inputs: Vec<Input<'_>> = [
        "a/1_x.down.sql",
        "a/1_x.up.sql",
        "a/2_y.down.sql",
        "a/2_y.up.sql",
        "a/3.sql",
        "a/4_z.down.sql",
    ]
    .iter()
    .map(|n| input(n, "", true))
    .collect();
    assert_eq!(replay_order(&inputs), [1, 0, 3, 2, 4, 5]);
}

#[test]
fn replay_order_is_numeric_outside_peng_and_by_version_in_peng() {
    let names = [
        "m/10_b.up.sql",
        "m/1_a.up.sql",
        "m/2_c.sql",
        "m/notes.sql",
        "m/002_d.sql",
    ];
    let inputs: Vec<Input<'_>> = names.iter().map(|n| input(n, "", true)).collect();
    let order: Vec<&str> = replay_order(&inputs)
        .into_iter()
        .map(|i| names[i])
        .collect();
    assert_eq!(
        order,
        [
            "m/1_a.up.sql",
            "m/2_c.sql",
            "m/002_d.sql",
            "m/10_b.up.sql",
            "m/notes.sql"
        ]
    );
    // peng orders by version string (contract): "10" before "2".
    let names = ["m/2_a.up.sql", "m/10_b.up.sql"];
    let inputs: Vec<Input<'_>> = names
        .iter()
        .map(|n| Input {
            peng: true,
            ..input(n, "", true)
        })
        .collect();
    assert_eq!(replay_order(&inputs), [1, 0]);
    // End to end: 10_b alters the table 1_a creates.
    let f = run(
        &[
            ("m/10_b.up.sql", "ALTER TABLE a ADD COLUMN x TEXT;"),
            ("m/1_a.up.sql", "CREATE TABLE a (id INTEGER PRIMARY KEY);"),
        ],
        &settings(),
    );
    assert!(f.iter().all(Vec::is_empty), "{f:?}");
}

#[test]
fn review_fixes() {
    let s = settings();
    // dbmate markers with options.
    let dbmate = "-- migrate:up transaction:false\nCREATE TABLE a (id INTEGER);\n-- migrate:down transaction:false\nDROP TABLE a;\n";
    let f = run(
        &[
            ("1.sql", dbmate),
            ("2.sql", "ALTER TABLE a ADD COLUMN x TEXT;"),
        ],
        &s,
    );
    assert!(f[1].is_empty(), "{:?}", f[1]);

    // An excluded failure does not hide a later real one.
    let ex = Settings {
        selection: Selection::new(&[], &["sqlite-statement-fails".into()]),
        ..settings()
    };
    let src = "CREATE TABLE t (id INTEGER PRIMARY KEY);\nSELECT spatial_thing();\nALTER TABLE t ADD COLUMN c TEXT UNIQUE;";
    assert!(
        has(src, &ex, "sqlite-add-column-unsupported-constraint"),
        "{:?}",
        rules_of(src, &ex)
    );
    // And an ignored one.
    let src = "CREATE TABLE t (id INTEGER PRIMARY KEY);\n-- squawk-ignore sqlite-statement-fails\nSELECT spatial_thing();\nALTER TABLE t ADD COLUMN c TEXT UNIQUE;";
    assert!(
        has(src, &s, "sqlite-add-column-unsupported-constraint"),
        "{:?}",
        rules_of(src, &s)
    );

    // PRAGMA foreign_keys = OFF does nothing in a transaction.
    let tx = Settings {
        assume_in_transaction: true,
        ..settings()
    };
    let schema = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\nCREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER REFERENCES authors (id) ON DELETE CASCADE);\n";
    let f = run(
        &[
            ("1.sql", schema),
            ("2.sql", "PRAGMA foreign_keys = OFF;\nDROP TABLE authors;"),
        ],
        &tx,
    );
    assert!(
        f[1].iter()
            .any(|f| f.rule == "sqlite-table-rebuild-with-foreign-keys-on"),
        "{:?}",
        f[1]
    );

    // Reading a pragma is fine in a transaction, except to peng's validator.
    assert!(!has(
        "PRAGMA journal_mode;",
        &tx,
        "sqlite-not-allowed-in-transaction"
    ));
    let peng = Settings {
        peng: true,
        ..tx.clone()
    };
    assert!(has(
        "PRAGMA journal_mode;",
        &peng,
        "sqlite-not-allowed-in-transaction"
    ));

    // Integer spellings.
    assert!(!has(
        "CREATE TABLE u (n UINT32, m INT64, o INTEGER);",
        &s,
        "sqlite-type-affinity-surprise"
    ));

    // DROP COLUMN of a missing column is a plain failure.
    let r = rules_of(
        "CREATE TABLE t (a TEXT, b TEXT);\nALTER TABLE t DROP COLUMN nope;",
        &s,
    );
    assert!(r.contains(&"sqlite-statement-fails".to_owned()), "{r:?}");
    assert!(
        !r.contains(&"sqlite-drop-column-unsupported".to_owned()),
        "{r:?}"
    );
}

fn b64(s: &str) -> Vec<u8> {
    let val = |c: u8| match c {
        b'A'..=b'Z' => c - b'A',
        b'a'..=b'z' => c - b'a' + 26,
        b'0'..=b'9' => c - b'0' + 52,
        b'+' => 62,
        b'/' => 63,
        _ => panic!("bad base64 {c}"),
    };
    let bytes: Vec<u8> = s.bytes().filter(|&c| c != b'=').collect();
    let mut out = Vec::new();
    for chunk in bytes.chunks(4) {
        let n = chunk
            .iter()
            .fold(0u32, |acc, &c| (acc << 6) | u32::from(val(c)))
            << (6 * (4 - chunk.len()));
        let b = n.to_be_bytes();
        out.extend_from_slice(&b[1..chunk.len()]);
    }
    out
}

/// Every case of the engine's validator corpus (corpus/vectors/validator):
/// in peng mode the lint flags each statement the engine refuses, on the
/// engine's line, and nothing where the engine accepts the file.
#[test]
fn engine_validator_parity() {
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../corpus/vectors/validator");
    let peng = Settings {
        peng: true,
        assume_in_transaction: true,
        replay: false,
        ..Settings::default()
    };
    let tx_rules = [
        "sqlite-not-allowed-in-transaction",
        "peng-migration-rejected",
    ];
    let mut checked = 0;
    let mut entries: Vec<_> = std::fs::read_dir(&dir)
        .unwrap()
        .map(|e| e.unwrap().path())
        .collect();
    entries.sort();
    for path in entries {
        let v: serde_json::Value =
            serde_json::from_str(&std::fs::read_to_string(&path).unwrap()).unwrap();
        for case in v["cases"].as_array().unwrap() {
            let id = case["id"].as_str().unwrap();
            let bytes = b64(case["request"]["input_b64"].as_str().unwrap());
            let Ok(text) = String::from_utf8(bytes) else {
                continue;
            }; // peng-lint reads UTF-8 only
            let text = text.strip_prefix('\u{feff}').unwrap_or(&text);
            let label = case["request"]["label"].as_str().unwrap();
            let f = run(&[(label, text)], &peng).remove(0);
            let tx: Vec<&Finding> = f
                .iter()
                .filter(|f| tx_rules.contains(&f.rule.as_str()))
                .collect();
            let expect = &case["expect"];
            if expect["ok"].as_bool() == Some(true) {
                assert!(
                    tx.is_empty(),
                    "{}/{id}: engine accepts, lint flags {tx:?}",
                    path.display()
                );
            } else if expect["error"]["category"] == "validation" {
                // The engine counts lines by "\n" only; peng-lint, like
                // squawk, also breaks lines at a lone "\r". Compare where
                // the finding starts with the engine's line as bytes.
                let line = expect["error"]["line"].as_u64().unwrap() as usize;
                let line_start: usize = text
                    .split_inclusive('\n')
                    .take(line - 1)
                    .map(str::len)
                    .sum();
                let line_end = line_start
                    + text[line_start..]
                        .find('\n')
                        .unwrap_or(text.len() - line_start);
                // The engine does not count newlines inside a blob
                // literal (pinned by this corpus case); peng-lint reports
                // the true line, so only require the finding.
                let engine_line_quirk = id == "multiline-blob-does-not-count-lines";
                assert!(
                    tx.iter().any(
                        |f| engine_line_quirk || (f.start >= line_start && f.start <= line_end)
                    ) && !tx.is_empty(),
                    "{}/{id}: engine refuses line {line} ({}), lint has {tx:?}",
                    path.display(),
                    expect["error"]["message"]
                );
            }
            checked += 1;
        }
    }
    assert!(checked > 50, "only {checked} cases");
}

/// Replay must run the SQLite the engine runs: the same compile options.
#[test]
fn sqlite_flags_match_the_engine() {
    let flags = |text: &str| {
        text.lines()
            .find(|l| l.starts_with("LIBSQLITE3_FLAGS"))
            .map(str::to_owned)
            .expect("LIBSQLITE3_FLAGS")
    };
    let ours = flags(include_str!("../../.cargo/config.toml"));
    let engine = flags(include_str!("../../../rs/.cargo/config.toml"));
    assert_eq!(
        ours, engine,
        "keep peng-lint/.cargo/config.toml in step with rs/.cargo/config.toml"
    );
    // Without "\r": Windows checkouts may have CRLF line endings.
    let lock = &include_str!("../../Cargo.lock").replace("\r\n", "\n");
    let engine_lock = &include_str!("../../../rs/Cargo.lock").replace("\r\n", "\n");
    let version = |lock: &str, name: &str| {
        let at = lock
            .find(&format!("name = \"{name}\"\nversion = "))
            .expect(name);
        lock[at..].lines().nth(1).unwrap().to_owned()
    };
    for name in ["rusqlite", "libsqlite3-sys"] {
        assert_eq!(version(lock, name), version(engine_lock, name), "{name}");
    }
}

#[test]
fn project_foreign_keys_off_directive() {
    let schema = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\nCREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER REFERENCES authors (id) ON DELETE CASCADE);\n";
    let rebuild = "\n-- migrate: foreign keys off\nCREATE TABLE authors_new (id INTEGER PRIMARY KEY);\nINSERT INTO authors_new SELECT id FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_new RENAME TO authors;\n";
    let tx = Settings {
        assume_in_transaction: true,
        ..settings()
    };
    let f = run(&[("1.sql", schema), ("2.sql", rebuild)], &tx);
    assert_eq!(
        f[1].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        ["sqlite-table-rebuild-with-foreign-keys-on"]
    );
    let with = Settings {
        foreign_keys_off_directive: Some("-- migrate: foreign keys off".into()),
        ..tx.clone()
    };
    let f = run(&[("1.sql", schema), ("2.sql", rebuild)], &with);
    assert!(f[1].is_empty(), "{:?}", f[1]);
    // Only on the first line.
    let late = format!("SELECT 1;\n{rebuild}");
    let f = run(&[("1.sql", schema), ("2.sql", &late)], &with);
    assert!(!f[1].is_empty());
}

#[test]
fn queries_after_the_schema() {
    let inputs = [
        input(
            "m/1.sql",
            "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT);",
            true,
        ),
        input(
            "m/2.sql",
            "ALTER TABLE users RENAME COLUMN name TO full_name;",
            true,
        ),
    ];
    let q = [queries::QueryInput {
        source: "-- name: Names :many\nSELECT name FROM users;\n",
    }];
    let (f, qf) = lint_with_queries(&inputs, &q, &settings().engine(), &mut |w| panic!("{w}"));
    assert_eq!(
        f[1].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        ["renaming-column"]
    );
    assert_eq!(qf[0].len(), 1, "{qf:?}");
    assert!(qf[0][0].message.contains("no such column: name"));
    // Without replay, a note and no query findings.
    let mut notes = Vec::new();
    let off = Settings {
        replay: false,
        ..Settings::default()
    };
    let (_, qf) = lint_with_queries(&inputs, &q, &off.engine(), &mut |w| notes.push(w));
    assert!(qf[0].is_empty());
    assert_eq!(notes.len(), 1);
}

fn fk_rules(f: &[Finding]) -> Vec<(usize, String)> {
    f.iter()
        .filter(|f| f.rule == "sqlite-foreign-key-without-index")
        .map(|f| {
            (
                f.start_pos.line,
                f.message.split('`').nth(1).unwrap_or("").to_owned(),
            )
        })
        .collect()
}

#[test]
fn foreign_key_without_index() {
    let s = settings();
    let parent = "CREATE TABLE p (id INTEGER PRIMARY KEY);\n";
    // Unindexed: reported at the CREATE TABLE, with the index as a fix.
    let f = run(
        &[(
            "1.sql",
            &format!(
                "{parent}CREATE TABLE c (id INTEGER PRIMARY KEY, p_id INTEGER REFERENCES p (id));\n"
            ),
        )],
        &s,
    )
    .remove(0);
    assert_eq!(fk_rules(&f), [(2, "c(p_id)".to_owned())]);
    let fk = f
        .iter()
        .find(|f| f.rule == "sqlite-foreign-key-without-index")
        .unwrap();
    let fix = fk.fix.as_ref().unwrap();
    assert_eq!(
        fix.edits[0].text,
        "\nCREATE INDEX IF NOT EXISTS c_p_id_idx ON c (p_id);"
    );
    assert_eq!(
        fix.edits[0].start,
        fk.start + "CREATE TABLE c (id INTEGER PRIMARY KEY, p_id INTEGER REFERENCES p (id));".len()
    );

    // Indexed later in the file, or in a later migration: fine.
    let c = "CREATE TABLE c (id INTEGER PRIMARY KEY, p_id INTEGER REFERENCES p (id));\n";
    let f = run(
        &[(
            "1.sql",
            &format!("{parent}{c}CREATE INDEX c_p ON c (p_id);\n"),
        )],
        &s,
    );
    assert!(fk_rules(&f[0]).is_empty(), "{:?}", f[0]);
    let f = run(
        &[
            ("1.sql", &format!("{parent}{c}")),
            ("2.sql", "CREATE INDEX c_p ON c (p_id);"),
        ],
        &s,
    );
    assert!(fk_rules(&f[0]).is_empty(), "{:?}", f[0]);

    // A partial index does not serve the parent's lookups.
    let f = run(
        &[(
            "1.sql",
            &format!("{parent}{c}CREATE INDEX c_p ON c (p_id) WHERE p_id IS NOT NULL;\n"),
        )],
        &s,
    );
    assert_eq!(fk_rules(&f[0]).len(), 1);

    // A rebuild declares the key again: reported once, at the rebuild, under
    // the table's final name.
    let rebuild = "CREATE TABLE c_new (id INTEGER PRIMARY KEY, p_id INTEGER REFERENCES p (id), n TEXT);\nINSERT INTO c_new (id, p_id) SELECT id, p_id FROM c;\nDROP TABLE c;\nALTER TABLE c_new RENAME TO c;\n";
    let f = run(
        &[("1.sql", &format!("{parent}{c}")), ("2.sql", rebuild)],
        &s,
    );
    assert!(fk_rules(&f[0]).is_empty(), "{:?}", f[0]);
    assert_eq!(fk_rules(&f[1]), [(1, "c(p_id)".to_owned())]);

    // ADD COLUMN … REFERENCES: at the ADD COLUMN, for that column only.
    let f = run(
        &[
            (
                "1.sql",
                &format!(
                    "{parent}CREATE TABLE c (id INTEGER PRIMARY KEY, q_id INTEGER REFERENCES p (id));\n"
                ),
            ),
            (
                "2.sql",
                "ALTER TABLE c ADD COLUMN p_id INTEGER REFERENCES p (id);",
            ),
        ],
        &s,
    );
    assert_eq!(fk_rules(&f[1]), [(1, "c(p_id)".to_owned())]);
    assert_eq!(fk_rules(&f[0]), [(2, "c(q_id)".to_owned())]);

    // Context files (unchanged since --since) are not reported.
    let inputs = [
        input(
            "1.sql",
            "CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (p_id INTEGER REFERENCES p (id));",
            false,
        ),
        input(
            "2.sql",
            "CREATE TABLE d (p_id INTEGER REFERENCES p (id));",
            true,
        ),
    ];
    let f = lint(&inputs, &settings().engine(), &mut |w| panic!("{w}"));
    assert!(fk_rules(&f[0]).is_empty());
    assert_eq!(fk_rules(&f[1]), [(1, "d(p_id)".to_owned())]);

    // Ignored, or excluded.
    let f = run(
        &[(
            "1.sql",
            &format!("{parent}-- squawk-ignore sqlite-foreign-key-without-index\n{c}"),
        )],
        &s,
    );
    assert!(fk_rules(&f[0]).is_empty(), "{:?}", f[0]);
    let ex = Settings {
        selection: Selection::new(&[], &["sqlite-foreign-key-without-index".into()]),
        ..settings()
    };
    assert!(fk_rules(&run(&[("1.sql", &format!("{parent}{c}"))], &ex)[0]).is_empty());
    // A dropped table has nothing to report.
    let f = run(&[("1.sql", &format!("{parent}{c}DROP TABLE c;\n"))], &s);
    assert!(fk_rules(&f[0]).is_empty());
}

fn exempt_rules(f: &[Finding]) -> Vec<String> {
    let exempt = [
        "renaming-table",
        "renaming-column",
        "ban-drop-column",
        "ban-drop-table",
        "sqlite-add-column-not-null-without-default",
        "sqlite-add-column-non-constant-default",
    ];
    f.iter()
        .filter(|f| exempt.contains(&f.rule.as_str()))
        .map(|f| f.rule.clone())
        .collect()
}

const CHANGES: &str = "ALTER TABLE r RENAME COLUMN a TO b;\nALTER TABLE r DROP COLUMN c;\nALTER TABLE r ADD COLUMN x TEXT NOT NULL;\nALTER TABLE r ADD COLUMN y TEXT DEFAULT CURRENT_TIMESTAMP;\nALTER TABLE r RENAME TO r2;\nDROP TABLE r2;\n";
const CREATE_R: &str = "CREATE TABLE r (id INTEGER PRIMARY KEY, a TEXT, c TEXT);\n";

#[test]
fn new_tables_same_file() {
    let f = run(&[("1.sql", &format!("{CREATE_R}{CHANGES}"))], &settings()).remove(0);
    assert!(exempt_rules(&f).is_empty(), "{:?}", exempt_rules(&f));
    // The same changes to a table from an earlier file: all reported.
    let f = run(&[("1.sql", CREATE_R), ("2.sql", CHANGES)], &settings());
    assert_eq!(exempt_rules(&f[1]).len(), 6, "{:?}", exempt_rules(&f[1]));
}

#[test]
fn new_tables_across_files_new_in_the_change() {
    let new = |name: &'static str, source: &'static str, n: bool| Input {
        new_in_change: n,
        ..input(name, source, true)
    };
    let files = |first_new: bool| {
        let inputs = [
            new("1.sql", CREATE_R, first_new),
            new("2.sql", CHANGES, true),
        ];
        lint(&inputs, &settings().engine(), &mut |w| panic!("{w}"))
    };
    // 1.sql was added in the change: r has never shipped.
    assert!(exempt_rules(&files(true)[1]).is_empty());
    // 1.sql existed before (modified, or no --since): r may have shipped.
    assert_eq!(exempt_rules(&files(false)[1]).len(), 6);
    // A context file (unchanged) is not new either.
    let inputs = [input("1.sql", CREATE_R, false), new("2.sql", CHANGES, true)];
    assert_eq!(
        exempt_rules(&lint(&inputs, &settings().engine(), &mut |w| panic!("{w}"))[1]).len(),
        6
    );
}

#[test]
fn a_rebuilt_table_is_not_new() {
    let rebuild = "CREATE TABLE r_new (id INTEGER PRIMARY KEY, a TEXT, c TEXT, n TEXT);\nINSERT INTO r_new (id, a, c) SELECT id, a, c FROM r;\nDROP TABLE r;\nALTER TABLE r_new RENAME TO r;\nALTER TABLE r RENAME COLUMN a TO b;\n";
    let f = run(&[("1.sql", CREATE_R), ("2.sql", rebuild)], &settings());
    assert_eq!(exempt_rules(&f[1]), ["renaming-column"]);
    // Other rules still apply to new tables: SQLite rejects this anyway.
    let f = run(
        &[(
            "1.sql",
            &format!("{CREATE_R}ALTER TABLE r ADD COLUMN u TEXT UNIQUE;\n"),
        )],
        &settings(),
    )
    .remove(0);
    assert!(
        f.iter()
            .any(|f| f.rule == "sqlite-add-column-unsupported-constraint"),
        "{f:?}"
    );
}

#[test]
fn sqlc_schemas_that_describe_builtin_tables() {
    // sqlc schemas declare SQLite's own tables to type queries that read
    // them; replay skips those declarations and keeps the rest.
    let schema = "CREATE TABLE sqlite_master (type TEXT, name TEXT, tbl_name TEXT, sql TEXT);\nCREATE TABLE pragma_table_info (cid INTEGER, name TEXT, type TEXT);\nCREATE TABLE changed_rows (tbl TEXT NOT NULL, id TEXT);\n";
    let q = [queries::QueryInput {
        source: "-- name: Tables :many\nSELECT name FROM sqlite_master WHERE type = 'table';\n-- name: Columns :many\nSELECT name FROM pragma_table_info(sqlc.arg(t));\n-- name: Changed :many\nSELECT tbl, id FROM changed_rows;\n-- name: Bad :many\nSELECT nope FROM sqlite_master;\n",
    }];
    let (f, qf) = lint_with_queries(
        &[input("catalog.sql", schema, true)],
        &q,
        &settings().engine(),
        &mut |w| panic!("{w}"),
    );
    assert!(f[0].is_empty(), "{:?}", f[0]);
    assert_eq!(qf[0].len(), 1, "{:?}", qf[0]);
    assert!(
        qf[0][0].message.starts_with("query Bad"),
        "{}",
        qf[0][0].message
    );
    // A table that only looks like a pragma's is created as usual.
    let f = run(
        &[(
            "1.sql",
            "CREATE TABLE pragma_notes (x);\nINSERT INTO pragma_notes VALUES (1);",
        )],
        &settings(),
    );
    assert!(f[0].is_empty(), "{:?}", f[0]);
}

// ── Regressions found by the real-world corpus (tests/corpus) ─────────

#[test]
fn diesel_up_and_down_directories() {
    // Diesel: one directory per migration, up.sql and down.sql. down.sql
    // sorts first, but replays after its up.sql, and undoes it.
    let files = [
        ("m/2018-01-14-171611_create/down.sql", "DROP TABLE users;"),
        (
            "m/2018-01-14-171611_create/up.sql",
            "CREATE TABLE users (id INTEGER PRIMARY KEY);",
        ),
        ("m/2018-02-17-205753_more/down.sql", "DROP TABLE posts;"),
        (
            "m/2018-02-17-205753_more/up.sql",
            "CREATE TABLE posts (id INTEGER PRIMARY KEY, user_id INTEGER);\nALTER TABLE users ADD COLUMN n TEXT;",
        ),
    ];
    let f = run(&files, &settings());
    assert!(f.iter().all(Vec::is_empty), "{f:?}");
}

#[test]
fn tool_no_transaction_markers() {
    let tx = Settings {
        assume_in_transaction: true,
        ..settings()
    };
    for marked in [
        "-- no-transaction\nVACUUM;",
        "-- +goose Up\n-- +goose NO TRANSACTION\nVACUUM;",
        "-- migrate:up transaction:false\nVACUUM;\n-- migrate:down\n",
    ] {
        assert!(
            !has(marked, &tx, "sqlite-not-allowed-in-transaction"),
            "{marked}"
        );
        assert!(has(marked, &tx, "sqlite-vacuum-in-migration"), "{marked}");
    }
    // Not on the first line (sqlx), or another comment: still in a transaction.
    assert!(has(
        "VACUUM;\n-- no-transaction\n",
        &tx,
        "sqlite-not-allowed-in-transaction"
    ));
    // peng runs every migration in a transaction, markers or not.
    let peng = Settings {
        peng: true,
        ..tx.clone()
    };
    assert!(has(
        "-- no-transaction\nVACUUM;",
        &peng,
        "sqlite-not-allowed-in-transaction"
    ));
}

#[test]
fn rename_away_rebuild() {
    // RENAME x TO y, CREATE TABLE x, copy, DROP y: a rebuild.
    let base = "CREATE TABLE ciphers (id INTEGER PRIMARY KEY, name TEXT);\n-- @next-file\n";
    let rebuild = "ALTER TABLE ciphers RENAME TO old_ciphers;\nCREATE TABLE ciphers (id INTEGER PRIMARY KEY, name TEXT, notes TEXT);\nINSERT INTO ciphers (id, name) SELECT id, name FROM old_ciphers;\nDROP TABLE old_ciphers;\n";
    assert!(exempt_rules_of(&format!("{base}{rebuild}")).is_empty());
    // The recreated table holds the old rows: not new.
    let after = format!("{base}{rebuild}ALTER TABLE ciphers RENAME COLUMN notes TO body;\n");
    assert_eq!(exempt_rules_of(&after), ["renaming-column"]);
    // A rename without the recreate is a rename.
    assert_eq!(
        exempt_rules_of(&format!("{base}ALTER TABLE ciphers RENAME TO c2;\n")),
        ["renaming-table"]
    );
}

fn exempt_rules_of(src: &str) -> Vec<String> {
    let parts: Vec<&str> = src.split(NEXT_FILE).collect();
    let names: Vec<String> = (0..parts.len()).map(|i| format!("m{i}.sql")).collect();
    let files: Vec<(&str, &str)> = names
        .iter()
        .map(String::as_str)
        .zip(parts.iter().copied())
        .collect();
    exempt_rules(&run(&files, &settings()).pop().unwrap())
}

#[test]
fn dropping_a_table_that_does_not_exist() {
    let s = settings();
    assert!(!has(
        "DROP TABLE IF EXISTS archives;\nCREATE TABLE archives (id INTEGER PRIMARY KEY);",
        &s,
        "ban-drop-table"
    ));
    // One that exists is a drop.
    assert!(has(
        "CREATE TABLE a (id INTEGER);\n-- @next-file\nDROP TABLE IF EXISTS a;",
        &s,
        "ban-drop-table"
    ));
}

#[test]
fn tool_runs_migrations_with_foreign_keys_off() {
    let schema = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\nCREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER REFERENCES authors (id) ON DELETE CASCADE);\nCREATE INDEX books_a ON books (author_id);\n";
    let rebuild = "CREATE TABLE authors_new (id INTEGER PRIMARY KEY);\nINSERT INTO authors_new SELECT id FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_new RENAME TO authors;\n";
    let on = run(&[("1.sql", schema), ("2.sql", rebuild)], &settings());
    assert!(
        on[1]
            .iter()
            .any(|f| f.rule == "sqlite-table-rebuild-with-foreign-keys-on")
    );
    let off = Settings {
        foreign_keys_off: true,
        ..settings()
    };
    let f = run(&[("1.sql", schema), ("2.sql", rebuild)], &off);
    assert!(f[1].is_empty(), "{:?}", f[1]);
}

#[test]
fn attached_databases_replay_in_memory() {
    let f = run(
        &[(
            "1.sql",
            "CREATE TABLE baz.users (id INTEGER PRIMARY KEY);\nINSERT INTO baz.users VALUES (1);",
        )],
        &settings(),
    );
    assert!(f[0].is_empty(), "{:?}", f[0]);
}

#[test]
fn query_files_that_hold_schema() {
    let inputs = [input(
        "s.sql",
        "CREATE TABLE t (id INTEGER PRIMARY KEY);",
        true,
    )];
    let check = |src: &'static str| {
        let q = [queries::QueryInput { source: src }];
        let (_, qf) = lint_with_queries(&inputs, &q, &settings().engine(), &mut |w| panic!("{w}"));
        qf.into_iter().next().unwrap()
    };
    // Unnamed DDL in a query file is schema (sqlc reads such files for both).
    assert!(check("CREATE TABLE t (id INTEGER PRIMARY KEY);").is_empty());
    // Where the file names its queries, unnamed statements are not queries.
    assert!(check("-- name: One :one\nSELECT id FROM t;\nSELECT nope FROM t;").is_empty());
    // Unnamed DML in a plain query file is checked.
    assert_eq!(check("SELECT nope FROM t;").len(), 1);
}

#[test]
fn columns_that_never_shipped() {
    let base =
        "CREATE TABLE monitor (id INTEGER PRIMARY KEY, ssl TEXT, name TEXT);\n-- @next-file\n";
    // A column swap keeps the name: rename away, add back, copy, drop.
    let swap = "ALTER TABLE monitor RENAME COLUMN ssl TO ssl_old;\n\
        ALTER TABLE monitor ADD COLUMN ssl BOOLEAN;\n\
        UPDATE monitor SET ssl = ssl_old = 'true';\n\
        ALTER TABLE monitor DROP COLUMN ssl_old;\n";
    assert!(exempt_rules_of(&format!("{base}{swap}")).is_empty());
    // A goose file whose Down undoes its Up: only the Up's rename counts.
    let goose = "-- +goose Up\n\
        ALTER TABLE monitor RENAME COLUMN name TO label;\n\
        ALTER TABLE monitor ADD COLUMN handle TEXT;\n\
        -- +goose Down\n\
        ALTER TABLE monitor DROP COLUMN handle;\n\
        ALTER TABLE monitor RENAME COLUMN label TO name;\n";
    assert_eq!(
        exempt_rules_of(&format!("{base}{goose}")),
        ["renaming-column"]
    );
    // A paired down file undoes its up the same way.
    let files = [
        (
            "m/1_t.up.sql",
            "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT);",
        ),
        ("m/1_t.down.sql", "DROP TABLE t;"),
        (
            "m/2_c.up.sql",
            "ALTER TABLE t ADD COLUMN c TEXT;\nALTER TABLE t RENAME COLUMN a TO b;",
        ),
        (
            "m/2_c.down.sql",
            "ALTER TABLE t DROP COLUMN c;\nALTER TABLE t RENAME COLUMN b TO a;",
        ),
    ];
    let f = run(&files, &settings());
    assert_eq!(exempt_rules(&f[2]), ["renaming-column"]);
    assert!(exempt_rules(&f[3]).is_empty(), "{:?}", f[3]);
    // A column that shipped: dropping or renaming it is reported.
    let shipped =
        "ALTER TABLE monitor DROP COLUMN ssl;\nALTER TABLE monitor RENAME COLUMN name TO label;\n";
    assert_eq!(
        exempt_rules_of(&format!("{base}{shipped}")),
        ["ban-drop-column", "renaming-column"]
    );
}

fn only(f: &[Finding], rule: &str) -> Vec<Finding> {
    f.iter().filter(|f| f.rule == rule).cloned().collect()
}

#[test]
fn foreign_key_mismatch() {
    const R: &str = "sqlite-foreign-key-mismatch";
    let parent =
        "CREATE TABLE p (id INTEGER PRIMARY KEY, code TEXT, a INT, b INT, UNIQUE (b, a));\n";
    let last = |src: &str| {
        run(&[("1.sql", parent), ("2.sql", src)], &settings())
            .pop()
            .unwrap()
    };
    // A parent column with no unique index: every write to c fails.
    let f = last("CREATE TABLE c (id INTEGER PRIMARY KEY, pc TEXT REFERENCES p(code));");
    let m = only(&f, R);
    assert_eq!(m.len(), 1, "{f:?}");
    assert!(
        m[0].message.contains("foreign key mismatch"),
        "{}",
        m[0].message
    );
    // A broken key gets no index advice.
    assert!(
        only(&f, "sqlite-foreign-key-without-index").is_empty(),
        "{f:?}"
    );
    // Indexed later: fine in the final schema.
    let fixed = run(
        &[
            ("1.sql", parent),
            (
                "2.sql",
                "CREATE TABLE c (id INTEGER PRIMARY KEY, pc TEXT REFERENCES p(code));",
            ),
            ("3.sql", "CREATE UNIQUE INDEX p_code ON p (code);"),
        ],
        &settings(),
    );
    assert!(only(&fixed[1], R).is_empty(), "{:?}", fixed[1]);
    // A partial unique index does not count.
    let partial = run(
        &[
            ("1.sql", parent),
            (
                "2.sql",
                "CREATE UNIQUE INDEX p_code ON p (code) WHERE code IS NOT NULL;\nCREATE TABLE c (id INTEGER PRIMARY KEY, pc TEXT REFERENCES p(code));",
            ),
        ],
        &settings(),
    );
    assert_eq!(only(&partial[1], R).len(), 1, "{:?}", partial[1]);
    // A missing parent table.
    let f = last("CREATE TABLE c (id INTEGER PRIMARY KEY, x INTEGER REFERENCES nope(id));");
    let m = only(&f, R);
    assert_eq!(m.len(), 1, "{f:?}");
    assert!(
        m[0].message.contains("no migration creates"),
        "{}",
        m[0].message
    );
    // A bare REFERENCES needs an explicit primary key.
    let f = last(
        "CREATE TABLE q (x TEXT);\nCREATE TABLE c (id INTEGER PRIMARY KEY, x TEXT REFERENCES q);",
    );
    assert_eq!(only(&f, R).len(), 1, "{f:?}");
    // Keys that work: the primary key, a bare REFERENCES to it, a composite
    // unique constraint in another order. Only the broken one of two keys to
    // the same parent is reported.
    let f = last(
        "CREATE TABLE c (id INTEGER PRIMARY KEY, \
         x INTEGER REFERENCES p(id), y INTEGER REFERENCES p, a INT, b INT, \
         FOREIGN KEY (a, b) REFERENCES p (a, b));",
    );
    assert!(only(&f, R).is_empty(), "{f:?}");
    let f = last(
        "CREATE TABLE c (id INTEGER PRIMARY KEY, ok INTEGER REFERENCES p(id), bad TEXT REFERENCES p(code));",
    );
    let m = only(&f, R);
    assert_eq!(m.len(), 1, "{f:?}");
    assert!(m[0].message.contains("(bad)"), "{}", m[0].message);
}

#[test]
fn double_quoted_strings() {
    const R: &str = "sqlite-double-quoted-string";
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, s TEXT NOT NULL);\n-- @next-file\n";
    let last = |src: &str| {
        let parts: Vec<&str> = format!("{base}{src}").leak().split(NEXT_FILE).collect();
        run(&[("1.sql", parts[0]), ("2.sql", parts[1])], &settings())
            .pop()
            .unwrap()
    };
    let src = "UPDATE t SET s = \"active\" WHERE s = \"it's\";\n";
    let f = only(&last(src), R);
    assert_eq!(f.len(), 2, "{f:?}");
    assert_eq!(&src[f[0].start..f[0].end], "\"active\"");
    let fix = f[0].fix.as_ref().unwrap();
    assert!(fix.safe);
    assert_eq!(fix.edits[0].text, "'active'");
    assert_eq!(f[1].fix.as_ref().unwrap().edits[0].text, "'it''s'");
    // A double-quoted column name is an identifier, as written.
    assert!(only(&last("UPDATE t SET \"s\" = 'x' WHERE \"id\" = 1;\n"), R).is_empty());
    // In a CHECK constraint and a partial index.
    let f = only(
        &last(
            "CREATE TABLE u (k TEXT CHECK (k IN (\"a\", \"b\")));\nCREATE INDEX t_s ON t (s) WHERE s <> \"x\";\n",
        ),
        R,
    );
    assert_eq!(f.len(), 3, "{f:?}");
    // A statement that fails anyway is replay's finding, not this one.
    let f = last("UPDATE nope SET s = \"x\";\n");
    assert!(only(&f, R).is_empty(), "{f:?}");
    // Queries, through sqlc's macros: the word is found in the file.
    let inputs = [input(
        "m/1.sql",
        base.split(NEXT_FILE).next().unwrap(),
        true,
    )];
    let q = "-- name: Active :many\nSELECT id FROM t WHERE id = sqlc.arg(id) AND s = \"active\";\n";
    let (_, qf) = lint_with_queries(
        &inputs,
        &[queries::QueryInput { source: q }],
        &settings().engine(),
        &mut |w| panic!("{w}"),
    );
    let f = only(&qf[0], R);
    assert_eq!(f.len(), 1, "{qf:?}");
    assert_eq!(&q[f[0].start..f[0].end], "\"active\"");
}

#[test]
fn primary_key_allows_null() {
    const R: &str = "sqlite-primary-key-allows-null";
    // The rule reports a table exactly when SQLite stores a NULL key in it.
    let cases = [
        ("CREATE TABLE t (id TEXT PRIMARY KEY)", 1),
        ("CREATE TABLE t (id INT PRIMARY KEY)", 1),
        ("CREATE TABLE t (id INTEGER PRIMARY KEY DESC)", 1),
        ("CREATE TABLE t (a TEXT, b TEXT, PRIMARY KEY (a, b))", 2),
        (
            "CREATE TABLE t (a TEXT, b TEXT NOT NULL DEFAULT '', CONSTRAINT pk PRIMARY KEY (a, b))",
            1,
        ),
        ("CREATE TABLE t (id INTEGER PRIMARY KEY)", 0),
        ("CREATE TABLE t (id integer primary key autoincrement)", 0),
        ("CREATE TABLE t (id INTEGER, PRIMARY KEY (id DESC))", 0),
        ("CREATE TABLE t (id TEXT NOT NULL PRIMARY KEY)", 0),
        (
            "CREATE TABLE t (id TEXT PRIMARY KEY CONSTRAINT nn NOT NULL)",
            0,
        ),
        ("CREATE TABLE t (id TEXT PRIMARY KEY) STRICT", 0),
        ("CREATE TABLE t (id TEXT PRIMARY KEY) WITHOUT ROWID", 0),
    ];
    for (sql, want) in cases {
        let f = only(&run(&[("1.sql", &format!("{sql};"))], &settings())[0], R);
        assert_eq!(f.len(), want, "{sql}: {f:?}");
        let c = rusqlite::Connection::open_in_memory().unwrap();
        c.execute_batch(sql).unwrap();
        // Refused (NOT NULL), or stored.
        if let Err(e) = c.execute_batch("INSERT INTO t DEFAULT VALUES") {
            assert!(e.to_string().contains("NOT NULL"), "{sql}: {e}");
        }
        let pk: Vec<String> = c
            .prepare("SELECT name FROM pragma_table_info('t') WHERE pk > 0")
            .unwrap()
            .query_map([], |r| r.get(0))
            .unwrap()
            .map(Result::unwrap)
            .collect();
        let nulls: i64 = c
            .query_row(
                &format!(
                    "SELECT count(*) FROM t WHERE {}",
                    pk.iter()
                        .map(|p| format!("{p} IS NULL"))
                        .collect::<Vec<_>>()
                        .join(" OR ")
                ),
                [],
                |r| r.get(0),
            )
            .unwrap();
        assert_eq!(
            nulls > 0,
            want > 0,
            "{sql}: SQLite stored {nulls} NULL keys"
        );
    }
    // The fix declares the column NOT NULL; not safe in a rebuild, whose
    // copied rows may hold NULLs.
    let src = "CREATE TABLE t (id TEXT PRIMARY KEY, n INT);";
    let f = only(&run(&[("1.sql", src)], &settings())[0], R);
    let fix = f[0].fix.as_ref().unwrap();
    assert!(fix.safe);
    let mut fixed = src.to_owned();
    fixed.insert_str(fix.edits[0].start, &fix.edits[0].text);
    assert_eq!(
        fixed,
        "CREATE TABLE t (id TEXT PRIMARY KEY NOT NULL, n INT);"
    );
    let rebuild = "CREATE TABLE t_new (id TEXT PRIMARY KEY);\nINSERT INTO t_new SELECT id FROM t;\nDROP TABLE t;\nALTER TABLE t_new RENAME TO t;";
    let f = run(
        &[
            ("1.sql", "CREATE TABLE t (id TEXT NOT NULL PRIMARY KEY);"),
            ("2.sql", rebuild),
        ],
        &settings(),
    );
    assert!(!only(&f[1], R)[0].fix.as_ref().unwrap().safe);
}

#[test]
fn unique_index_on_existing_table() {
    const R: &str = "sqlite-unique-index-on-existing-table";
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT, b TEXT);\n-- @next-file\n";
    let has_r = |src: &str| has(&format!("{base}{src}"), &settings(), R);
    assert!(has_r("CREATE UNIQUE INDEX t_a ON t (a);"));
    assert!(has_r(
        "CREATE UNIQUE INDEX IF NOT EXISTS t_a ON main.t (a COLLATE NOCASE) WHERE a <> '';"
    ));
    assert!(!has_r("CREATE INDEX t_a ON t (a);"));
    // A table created in the same file has no rows yet.
    assert!(!has(
        "CREATE TABLE u (a TEXT);\nCREATE UNIQUE INDEX u_a ON u (a);",
        &settings(),
        R
    ));
    // A rebuild recreates the old table's indexes.
    assert!(!has_r(
        "CREATE TABLE t_new (id INTEGER PRIMARY KEY, a TEXT, b TEXT);\nINSERT INTO t_new SELECT * FROM t;\nDROP TABLE t;\nALTER TABLE t_new RENAME TO t;\nCREATE UNIQUE INDEX t_a ON t (a);"
    ));
    // A column added in this file with no default is NULL in every old
    // row, and NULLs never conflict; with a default, every old row shares
    // one value.
    assert!(!has_r(
        "ALTER TABLE t ADD COLUMN c TEXT;\nCREATE UNIQUE INDEX t_a_c ON t (a, c);"
    ));
    assert!(!has_r(
        "ALTER TABLE t ADD COLUMN c TEXT DEFAULT NULL;\nCREATE UNIQUE INDEX t_c ON t (c);"
    ));
    assert!(has_r(
        "ALTER TABLE t ADD COLUMN c TEXT NOT NULL DEFAULT 'x';\nCREATE UNIQUE INDEX t_c ON t (c);"
    ));
    // A column an UPDATE of every row fills in: what it writes decides.
    let filled = |set: &str| {
        has_r(&format!(
            "ALTER TABLE t ADD COLUMN n INTEGER NOT NULL DEFAULT 0;\nUPDATE t SET {set};\nCREATE UNIQUE INDEX t_a_n ON t (a, n);"
        ))
    };
    // Computed per row, or a copy of a unique column: the migration made the values.
    assert!(!filled(
        "n = (SELECT count(*) FROM t AS e WHERE e.id <= t.id)"
    ));
    assert!(!filled("n = id"));
    assert!(!filled("n = t.rowid"));
    assert!(!filled("a = a, n = abs(random())"));
    // A constant, or a copy of a column whose values can repeat: reported.
    assert!(filled("n = 7"));
    assert!(filled("n = b"));
    assert!(filled("n = NULL"));
    // Another column.
    assert!(filled("b = id"));
    // Rows a WHERE skips keep the shared default; with the index on (a, n),
    // rows whose a is NULL never conflict, so skipping only them is safe.
    assert!(!filled("n = id WHERE a IS NOT NULL"));
    assert!(filled("n = id WHERE b IS NOT NULL"));
    assert!(filled("n = id WHERE a = 'x'"));
    // Computed, yet repeating on old rows that share values: the probe rows
    // are built to collide, so these are reported.
    assert!(filled("n = length(b)"));
    assert!(filled("n = id % 2"));
    assert!(filled("n = coalesce(b, 0)"));
    assert!(filled("n = (SELECT max(id) FROM t)"));
    // Computed and distinct per row.
    assert!(!filled("n = id * 10 + 1"));
    assert!(!filled(
        "n = (SELECT count(*) FROM t AS e WHERE e.rowid < t.rowid)"
    ));
    // A partial index is probed whole: its condition may hold on old rows.
    assert!(has_r(
        "ALTER TABLE t ADD COLUMN n TEXT NOT NULL DEFAULT '';\nUPDATE t SET n = a;\nCREATE UNIQUE INDEX t_n ON t (n, b) WHERE a = 'plugin';"
    ));
    // The table's CHECKs hold on the probe rows: defaults are kept.
    assert!(!has(
        "CREATE TABLE k (id INTEGER PRIMARY KEY, status TEXT NOT NULL DEFAULT 'todo' CHECK (status IN ('todo', 'done')));\n-- @next-file\nALTER TABLE k ADD COLUMN n INTEGER NOT NULL DEFAULT 0;\nUPDATE k SET n = (SELECT count(*) FROM k AS e WHERE e.id <= k.id);\nCREATE UNIQUE INDEX k_status_n ON k (status, n);",
        &settings(),
        R
    ));
    // A copy of a column made unique by an index counts as unique.
    assert!(!has(
        "CREATE TABLE t (id INTEGER PRIMARY KEY, b TEXT);\nCREATE UNIQUE INDEX t_b ON t (b);\n-- @next-file\nALTER TABLE t ADD COLUMN n TEXT NOT NULL DEFAULT '';\nUPDATE t SET n = b;\nCREATE UNIQUE INDEX t_n ON t (n);",
        &settings(),
        R
    ));
}

#[test]
fn opt_in_index_and_backfill_rules() {
    const INDEX: &str = "sqlite-index-on-existing-table";
    const BACKFILL: &str = "sqlite-backfill-in-migration";
    let on = Settings {
        selection: Selection::new(&[INDEX.into(), BACKFILL.into()], &[]),
        replay: true,
        ..Settings::default()
    };
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT);\n-- @next-file\n";
    let rules = |src: &str, s: &Settings| rules_of(&format!("{base}{src}"), s);
    assert_eq!(rules("CREATE INDEX t_a ON t (a);", &on), [INDEX]);
    assert_eq!(rules("UPDATE t SET a = lower(a);", &on), [BACKFILL]);
    assert_eq!(
        rules("DELETE FROM main.t WHERE a IS NULL;", &on),
        [BACKFILL]
    );
    assert!(
        rules_of(
            "CREATE TABLE a (id INTEGER PRIMARY KEY AUTOINCREMENT);\n-- @next-file\nDELETE FROM sqlite_sequence WHERE name = 'a';",
            &on
        )
        .is_empty()
    );
    // Off by default.
    assert!(
        rules(
            "CREATE INDEX t_a ON t (a);\nUPDATE t SET a = '';",
            &settings()
        )
        .is_empty()
    );
    // New tables, and a rebuild's steps, are not backfills of shipped data.
    assert!(
        rules_of(
            "CREATE TABLE u (a TEXT);\nCREATE INDEX u_a ON u (a);\nUPDATE u SET a = '';",
            &on
        )
        .is_empty()
    );
    assert!(rules(
        "ALTER TABLE t RENAME TO t_old;\nCREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT '');\nINSERT INTO t SELECT id, coalesce(a, '') FROM t_old;\nDELETE FROM t_old;\nDROP TABLE t_old;\nCREATE INDEX t_a ON t (a);",
        &on
    )
    .iter()
    .all(|r| r != BACKFILL && r != INDEX));
}

#[test]
fn unique_index_probe_without_replay_and_with_checks() {
    const R: &str = "sqlite-unique-index-on-existing-table";
    let numbered = "ALTER TABLE t ADD COLUMN n INTEGER NOT NULL DEFAULT 0;\nUPDATE t SET n = (SELECT count(*) FROM t AS e WHERE e.id <= t.id);\nCREATE UNIQUE INDEX t_k_n ON t (k, n);";
    let copied = "ALTER TABLE t ADD COLUMN n TEXT NOT NULL DEFAULT '';\nUPDATE t SET n = k;\nCREATE UNIQUE INDEX t_n ON t (n);";
    let with = |table: &str, migration: &str, s: &Settings| {
        has(&format!("{table}\n-- @next-file\n{migration}"), s, R)
    };
    // Without replay, the probe runs on a schema built quietly on the side.
    let plain = "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL);";
    let off = Settings::default();
    assert!(!with(plain, numbered, &off));
    assert!(with(plain, copied, &off));
    // A CHECK the made-up value breaks: the probe takes the check's own
    // literals, for unnamed and named checks.
    for table in [
        "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL CHECK (k IN ('task', 'bug')));",
        "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL, CONSTRAINT k_kind CHECK (k = 'bug' OR k = 'task'));",
        "CREATE TABLE t (id INTEGER PRIMARY KEY, k INTEGER NOT NULL CHECK (k BETWEEN 10 AND 20));",
    ] {
        assert!(!with(table, numbered, &settings()), "{table}");
        assert!(with(table, copied, &settings()), "{table}");
    }
    // A check no literal satisfies: the probe cannot run, so it reports.
    assert!(with(
        "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL CHECK (length(k) = 12));",
        numbered,
        &settings()
    ));
}

#[test]
fn unique_index_probe_review_cases() {
    const R: &str = "sqlite-unique-index-on-existing-table";
    let seeded = "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL) STRICT;\nINSERT INTO t (id, k) VALUES (1, 'a');";
    let with = |table: &str, migration: &str, s: &Settings| {
        has(&format!("{table}\n-- @next-file\n{migration}"), s, R)
    };
    for s in [settings(), Settings::default()] {
        // A seed row that shares a key value with the probe's rows does not
        // make the probe fail to run: a constant is still reported.
        assert!(with(
            seeded,
            "ALTER TABLE t ADD COLUMN n INTEGER;\nUPDATE t SET n = 7;\nCREATE UNIQUE INDEX t_n ON t (n);",
            &s
        ));
        // An INSERT OR REPLACE is a write the probe runs too.
        assert!(with(
            seeded,
            "ALTER TABLE t ADD COLUMN n INTEGER;\nINSERT OR REPLACE INTO t (id, k, n) SELECT id, k, 7 FROM t;\nCREATE UNIQUE INDEX t_n ON t (n);",
            &s
        ));
        // Removing the duplicates first: the index cannot fail.
        assert!(!with(
            seeded,
            "DELETE FROM t WHERE rowid NOT IN (SELECT min(rowid) FROM t GROUP BY k);\nCREATE UNIQUE INDEX t_k ON t (k);",
            &s
        ));
        // A DELETE unrelated to the key leaves the duplicates.
        assert!(with(
            seeded,
            "DELETE FROM t WHERE k = 'gone';\nCREATE UNIQUE INDEX t_k ON t (k);",
            &s
        ));
        // A DELETE that empties the probe rows tells nothing.
        assert!(with(
            seeded,
            "DELETE FROM t WHERE id > 0;\nCREATE UNIQUE INDEX t_k ON t (k);",
            &s
        ));
        // A named check whose name is also a column's.
        assert!(!with(
            "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL, CONSTRAINT k CHECK (k IN ('a', 'b')));",
            "ALTER TABLE t ADD COLUMN n INTEGER NOT NULL DEFAULT 0;\nUPDATE t SET n = id;\nCREATE UNIQUE INDEX t_n ON t (n);",
            &s
        ));
    }
    // When the probe cannot run, a NULL column a write may have filled does
    // not pass: only an untouched one does.
    let unprobed =
        "CREATE TABLE t (id INTEGER PRIMARY KEY, k TEXT NOT NULL CHECK (length(k) = 12));";
    assert!(with(
        unprobed,
        "ALTER TABLE t ADD COLUMN n INTEGER;\nUPDATE t SET n = 7;\nCREATE UNIQUE INDEX t_n ON t (n);",
        &settings()
    ));
    assert!(!with(
        unprobed,
        "ALTER TABLE t ADD COLUMN n INTEGER;\nCREATE UNIQUE INDEX t_n ON t (n);",
        &settings()
    ));
}

#[test]
fn add_column_defaults_and_generated() {
    let base = "CREATE TABLE t (a INTEGER);\n-- @next-file\n";
    let s = settings();
    const NC: &str = "sqlite-add-column-non-constant-default";
    const NN: &str = "sqlite-add-column-not-null-without-default";
    for constant in [
        "(0)",
        "(-1)",
        "('x')",
        "(x'00')",
        "(NULL)",
        "((0))",
        "(CAST(1 AS TEXT))",
    ] {
        assert!(
            !has(
                &format!("{base}ALTER TABLE t ADD COLUMN c DEFAULT {constant};"),
                &s,
                NC
            ),
            "{constant}"
        );
    }
    for non_constant in ["(1 + 2)", "(abs(-1))", "(CURRENT_TIMESTAMP)"] {
        assert!(
            has(
                &format!("{base}ALTER TABLE t ADD COLUMN c DEFAULT {non_constant};"),
                &s,
                NC
            ),
            "{non_constant}"
        );
    }
    // A CAST … AS in a CHECK is not a generated column.
    assert!(has(
        &format!(
            "{base}ALTER TABLE t ADD COLUMN n INTEGER NOT NULL CHECK (CAST(n AS INTEGER) = n);"
        ),
        &s,
        NN
    ));
    assert!(!has(
        &format!("{base}ALTER TABLE t ADD COLUMN n INTEGER NOT NULL AS (a + 1);"),
        &s,
        NN
    ));
}
