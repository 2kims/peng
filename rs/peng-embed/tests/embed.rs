//! `embed_migrations!` against fixture directories (task R-e).

use std::path::{Path, PathBuf};

use peng_core::{EmbeddedMigration, MigrationSource, StaticSource};
use peng_embed::embed_migrations;

/// Usable in a `static`: the expansion is a constant expression.
static ORDERED: StaticSource = embed_migrations!("tests/fixtures/ordered");

fn fixture(dir: &str) -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("tests/fixtures")
        .join(dir)
}

fn ids(ms: &[EmbeddedMigration]) -> Vec<(&str, &str)> {
    ms.iter().map(|m| (m.version, m.name)).collect()
}

#[test]
fn embedded_checksum_equals_file_checksum() {
    let dir = fixture("ordered");
    assert_eq!(ORDERED.0.len(), 4);
    for m in ORDERED.0 {
        let up = std::fs::read(dir.join(format!("{}_{}.up.sql", m.version, m.name))).unwrap();
        let down = std::fs::read(dir.join(format!("{}_{}.down.sql", m.version, m.name))).unwrap();
        assert_eq!(m.up, up.as_slice(), "{}_{} up bytes", m.version, m.name);
        assert_eq!(
            m.down,
            down.as_slice(),
            "{}_{} down bytes",
            m.version,
            m.name
        );
        assert_eq!(peng_core::checksum(m.up), peng_core::checksum(&up));
    }

    // Exactly what a directory source reads: bodies and checksums, with the
    // BOM, CRLF, missing final newline and non-UTF-8 byte of 2_seed intact.
    let from_dir = peng_core::collect(&dir).unwrap();
    let embedded = ORDERED.load().unwrap();
    assert_eq!(embedded.len(), from_dir.len());
    for (e, d) in embedded.iter().zip(&from_dir) {
        assert_eq!(e.id(), d.id());
        assert_eq!(e.up, d.up);
        assert_eq!(e.down, d.down);
        assert_eq!(e.up_checksum(), d.up_checksum());
        assert_eq!(
            e.up_checksum(),
            peng_core::checksum(&std::fs::read(&d.up_label).unwrap())
        );
    }
    let seed = embedded.iter().find(|m| m.version == "2").unwrap();
    assert!(seed.up.starts_with(b"\xef\xbb\xbfINSERT"));
    assert!(seed.up.windows(2).any(|w| w == b"\r\n"));
    assert!(seed.up.contains(&0xe9));
    assert!(seed.up.ends_with(b"(2);"));
}

#[test]
fn embedded_order_and_labels() {
    // Byte-wise version order ("10" < "2" < "9"); README.md, a name without
    // a direction and the subdirectory are ignored.
    let expected = [
        ("1", "create_users"),
        ("10", "add_index"),
        ("2", "seed"),
        ("9", "add_email"),
    ];
    assert_eq!(ids(ORDERED.0), expected);

    let loaded = ORDERED.load().unwrap();
    let got: Vec<_> = loaded
        .iter()
        .map(|m| {
            (
                m.version.as_str(),
                m.name.as_str(),
                m.up_label.as_str(),
                m.down_label.as_str(),
            )
        })
        .collect();
    let want: Vec<_> = expected
        .iter()
        .map(|&(v, n)| (v, n, format!("{v}_{n}.up.sql"), format!("{v}_{n}.down.sql")))
        .collect();
    let want: Vec<_> = want
        .iter()
        .map(|(v, n, u, d)| (*v, *n, u.as_str(), d.as_str()))
        .collect();
    assert_eq!(got, want);
    assert_eq!(ORDERED.describe(), "embedded migrations");
}

#[test]
fn argument_forms_resolve_to_the_same_directory() {
    let plain = embed_migrations!("tests/fixtures/ordered");
    let raw = embed_migrations!(r#"tests/fixtures/ordered"#);
    let escaped = embed_migrations!("tests/fixtures/\x6frdered");
    let unicode = embed_migrations!(
        "tests/fixtures/\u{6f}rd\
                                     ered"
    );
    let dotted = embed_migrations!("tests/../tests/fixtures/ordered");
    macro_rules! through_macro_rules {
        ($dir:expr) => {
            embed_migrations!($dir)
        };
    }
    let forwarded = through_macro_rules!("tests/fixtures/ordered");
    for s in [raw, escaped, unicode, dotted, forwarded] {
        assert_eq!(s, plain);
    }
    assert_eq!(plain, ORDERED);
}

#[test]
fn directory_without_migrations_is_empty() {
    // README.md only: the directory exists, so this is an empty source, not
    // the missing-directory compile error.
    let none = embed_migrations!("tests/fixtures/no_migrations");
    assert!(none.0.is_empty());
    assert!(none.load().unwrap().is_empty());
    assert!(
        peng_core::collect(&fixture("no_migrations"))
            .unwrap()
            .is_empty()
    );
}

#[test]
fn the_order_file_is_embedded() {
    static WITH_ORDER: StaticSource = embed_migrations!("tests/fixtures/with_order");
    let file = std::fs::read(fixture("with_order").join("order")).unwrap();
    assert_eq!(WITH_ORDER.1, Some(file.as_slice()));
    let order = WITH_ORDER.order().unwrap().unwrap();
    assert_eq!(order.content, file);
    assert_eq!(order.dir, "embedded migrations");
    assert_eq!(ORDERED.1, None);
    assert_eq!(ORDERED.order().unwrap(), None);
}
