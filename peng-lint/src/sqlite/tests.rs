use super::*;

fn settings() -> Settings {
    Settings {
        replay: true,
        ..Settings::default()
    }
}

fn run(files: &[(&str, &str)], s: &Settings) -> Vec<Vec<Finding>> {
    let inputs: Vec<Input<'_>> = files
        .iter()
        .map(|(name, source)| Input {
            name,
            source,
            lint: true,
        })
        .collect();
    lint(&inputs, s, &mut |w| panic!("unexpected warning: {w}"))
}

fn rules_of(src: &str, s: &Settings) -> Vec<String> {
    run(&[("m.sql", src)], s)
        .remove(0)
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
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT);\n";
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
        Input {
            name: "001.sql",
            source: "INSERT INTO missing VALUES (1);",
            lint: false,
        },
        Input {
            name: "002.sql",
            source: "INSERT INTO also_missing VALUES (1);",
            lint: true,
        },
    ];
    let mut warnings = Vec::new();
    let f = lint(&inputs, &settings(), &mut |w| warnings.push(w));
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
            "CREATE TABLE b (id INTEGER PRIMARY KEY, a_id INTEGER REFERENCES a (id));",
        ),
    ];
    let f = run(&files, &settings());
    // The down replays after its up (no "no such table"), and is rolled
    // back, so 2_b still finds table a. Its DROP is still a finding.
    let r: Vec<&str> = f[0].iter().map(|f| f.rule.as_str()).collect();
    assert_eq!(r, ["ban-drop-table"]);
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
    // Down sections are linted (ban-drop-table) but do not change the schema.
    assert_eq!(
        f[0].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        ["ban-drop-table"]
    );
    assert_eq!(
        f[1].iter().map(|f| f.rule.as_str()).collect::<Vec<_>>(),
        ["ban-drop-table"]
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
    let base = "CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT) STRICT;\n";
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
    .map(|n| Input {
        name: n,
        source: "",
        lint: true,
    })
    .collect();
    assert_eq!(replay_order(&inputs), [1, 0, 3, 2, 4, 5]);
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
    let lock = include_str!("../../Cargo.lock");
    let engine_lock = include_str!("../../../rs/Cargo.lock");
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
