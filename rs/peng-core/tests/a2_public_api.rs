//! R-a2 through the public API: DSN normalization and parsing, the Go
//! strconv ports and foreign-key value encoding.

use std::path::{Path, PathBuf};

use peng_core::{Category, FkValue, TxLock};

#[test]
fn go_quote_and_format_float() {
    assert_eq!(
        peng_core::go_quote(b"a\"\\\n\x00\xff"),
        r#""a\"\\\n\x00\xff""#
    );
    assert_eq!(peng_core::go_quote("日本".as_bytes()), "\"日本\"");
    assert_eq!(peng_core::go_format_float_g(1e6), "1e+06");
    assert_eq!(peng_core::go_format_float_g(123456.0), "123456");
    assert_eq!(peng_core::go_format_float_g(1e-5), "1e-05");
    assert_eq!(peng_core::go_format_float_g(0.0001), "0.0001");
    assert_eq!(peng_core::go_format_float_g(-0.0), "-0");
    assert_eq!(peng_core::go_format_float_g(f64::NAN), "NaN");
}

#[test]
fn encode_fk_values_like_go() {
    let values = [
        FkValue::Integer(42),
        FkValue::Text(b"42".to_vec()),
        FkValue::Text(b"042".to_vec()),
        FkValue::Real(0.5),
        FkValue::Blob(vec![0xde, 0xad]),
        FkValue::Null,
    ];
    assert_eq!(
        peng_core::encode_fk_values(&values),
        r#"(42, 42, "042", 0.5, x'dead', NULL)"#
    );
}

#[test]
fn normalize_then_parse_round_trips() {
    let base: PathBuf = std::env::temp_dir().join("peng-a2-nonexistent-base");
    let dsn = peng_core::normalize_dsn(
        "sqlite:data/app.db?_pragma=journal_mode(WAL)&cache=shared",
        Some(&base),
    )
    .expect("normalize");
    assert!(dsn.starts_with("file:"), "{dsn}");
    assert!(
        dsn.ends_with(
            "?_pragma=journal_mode%28WAL%29&_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29\
             &_txlock=immediate&cache=shared"
        ),
        "{dsn}"
    );
    assert_eq!(
        peng_core::normalize_dsn(&dsn, Some(Path::new("/elsewhere"))).as_deref(),
        Ok(dsn.as_str())
    );
    let parsed = peng_core::parse_normalized_dsn(&dsn).expect("parse");
    assert_eq!(parsed.path, base.join("data").join("app.db"));
    assert_eq!(parsed.txlock, TxLock::Immediate);
    let pragmas: Vec<(&str, &str)> = parsed
        .pragmas
        .iter()
        .map(|(n, v)| (n.as_str(), v.as_str()))
        .collect();
    assert_eq!(
        pragmas,
        [
            ("busy_timeout", "busy_timeout(5000)"),
            ("foreign_keys", "foreign_keys(1)"),
            ("journal_mode", "journal_mode(WAL)")
        ]
    );
}

#[test]
fn dsn_errors_are_dsn_invalid() {
    let e = peng_core::normalize_dsn(" ", None).expect_err("empty");
    assert_eq!(
        (e.category, e.message.as_str()),
        (Category::DsnInvalid, "peng/sqlite: empty DSN")
    );
    let e = peng_core::normalize_dsn("file:x.db?vfs=memdb", None).expect_err("memdb");
    assert_eq!(e.category, Category::DsnInvalid);
    let e = peng_core::parse_normalized_dsn("file:/x.db?_journal=wal").expect_err("_journal");
    assert_eq!(
        (e.category, e.message.as_str()),
        (
            Category::DsnInvalid,
            r#"peng/sqlite: unsupported DSN parameter "_journal""#
        )
    );
}
