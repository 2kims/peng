//! The migration order file (contract 5.12) with sources that are not a
//! directory. The rules themselves are corpus scenarios (`order_*`).

use peng_sqlite::{
    Adopt, Category, MemorySource, Migration, Migrator, Options, OrderedSource, UpOutcome,
};

fn migration(version: &str, name: &str) -> Migration {
    Migration {
        version: version.into(),
        name: name.into(),
        up: format!("CREATE TABLE {name} (id INTEGER);")
            .into_bytes()
            .into(),
        down: format!("DROP TABLE {name};").into_bytes().into(),
        up_label: format!("{version}_{name}.up.sql"),
        down_label: format!("{version}_{name}.down.sql"),
    }
}

fn line(m: &Migration) -> String {
    format!("{}_{} sha256:{}\n", m.version, m.name, m.up_checksum())
}

fn up(
    db: &std::path::Path,
    list: &[&Migration],
    order: Option<&str>,
    options: Options,
) -> UpOutcome {
    let dsn = format!("sqlite:{}", db.display());
    let source = MemorySource(list.iter().map(|m| (*m).clone()).collect());
    match order {
        None => Migrator::new(&dsn, source, options),
        Some(o) => {
            let order = o.as_bytes().to_vec();
            Migrator::new(&dsn, OrderedSource { source, order }, options)
        }
    }
    .unwrap()
    .up()
}

fn applied(o: &UpOutcome) -> Vec<&str> {
    assert_eq!(o.error, None);
    o.applied.iter().map(|m| m.version.as_str()).collect()
}

#[test]
fn in_memory_migrations_follow_their_order() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("app.db");
    let (a, b) = (migration("1000", "a"), migration("1005", "b"));
    let first = line(&b);
    let both = format!("{first}{}", line(&a));

    let o = up(&db, &[&a, &b], Some(&first), Options::default());
    let e = o.error.unwrap();
    assert_eq!(e.category, Category::MigrationOrder);
    assert_eq!(
        e.message,
        "peng/sqlite: migration(s) not in the migration order yet: 1000_a — CI adds them when they reach main; on a development database, run `peng up --dev`"
    );
    assert_eq!(
        applied(&up(&db, &[&b], Some(&first), Options::default())),
        ["1005"]
    );
    assert_eq!(
        applied(&up(&db, &[&a, &b], Some(&both), Options::default())),
        ["1000"]
    );
}

#[test]
fn require_order_refuses_a_source_without_one() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("app.db");
    let options = Options {
        require_order: true,
        ..Options::default()
    };
    let e = up(&db, &[&migration("1", "a")], None, options)
        .error
        .unwrap();
    assert_eq!(e.category, Category::MigrationOrder);
    assert!(
        e.message.starts_with(
            "the migration order of the in-memory migrations is missing, and require_order is set"
        ),
        "{}",
        e.message
    );
}

#[test]
fn adopt_honours_require_order() {
    let tmp = tempfile::tempdir().unwrap();
    let db = tmp.path().join("app.db");
    rusqlite::Connection::open(&db)
        .unwrap()
        .execute_batch("CREATE TABLE a (id INTEGER)")
        .unwrap();
    let options = Options {
        require_order: true,
        ..Options::default()
    };
    let source = MemorySource(vec![migration("1", "a")]);
    let m = Migrator::new(&format!("sqlite:{}", db.display()), source, options).unwrap();
    let e = m.adopt(Adopt::Through("1".into())).error.unwrap();
    assert_eq!(e.category, Category::MigrationOrder);
}
