//! File name parsing (contract 5.2) against Go's `migrationFilePattern`.
//!
//! Expected values come from Go 1.26 `regexp.FindStringSubmatch` with the
//! pattern of `collect.go`.

use peng_core::{Direction, parse_filename};

type Want = Option<(&'static str, &'static str, &'static str)>;

const GO_CASES: &[(&str, Want)] = &[
    ("1_a.up.sql", Some(("1", "a", "up"))),
    ("1_a.down.sql", Some(("1", "a", "down"))),
    ("0_0.up.sql", Some(("0", "0", "up"))),
    ("00_x.down.sql", Some(("00", "x", "down"))),
    ("1_2_a.up.sql", Some(("1", "2_a", "up"))),
    ("123_456.up.sql", Some(("123", "456", "up"))),
    ("1__.up.sql", Some(("1", "_", "up"))),
    ("1_a__b_.down.sql", Some(("1", "a__b_", "down"))),
    (
        "18446744073709551616_big.up.sql",
        Some(("18446744073709551616", "big", "up")),
    ),
    ("1_A.up.sql", Some(("1", "A", "up"))),
    ("1_z9.down.sql", Some(("1", "z9", "down"))),
    ("", None),
    ("1_a.up.sql\u{a}", None),
    ("\u{a}1_a.up.sql", None),
    ("1_a.up.sql\u{d}", None),
    ("1_a.up.sq", None),
    ("1_a.up.sql.sql", None),
    ("1_a.Up.sql", None),
    ("1_a.up.Sql", None),
    ("1_a-b.up.sql", None),
    ("1_a.b.up.sql", None),
    ("1_.up.sql", None),
    ("_1_a.up.sql", None),
    ("a1_a.up.sql", None),
    ("1a_a.up.sql", None),
    ("1 _a.up.sql", None),
    ("1_a .up.sql", None),
    ("1_\u{e9}.up.sql", None),
    ("1_a\u{e9}.up.sql", None),
    ("\u{661}_a.up.sql", None),
    ("\u{ff11}_a.up.sql", None),
    ("1_a.up.sql\u{0}", None),
    ("1_a.down.up.sql", None),
    ("1_a.up.down.sql", None),
    ("1_a..up.sql", None),
    ("1_a.up..sql", None),
    ("1_a.upsql", None),
    ("1_aup.sql", None),
    ("1_a.sql", None),
    ("1_a.down", None),
    ("1.up.sql", None),
    ("1_a/b.up.sql", None),
    ("1_a\\b.up.sql", None),
    ("1_ab.down.sql", Some(("1", "ab", "down"))),
    ("999_last_one.down.sql", Some(("999", "last_one", "down"))),
];

#[test]
fn filename_matches_go_regexp() {
    for &(input, want) in GO_CASES {
        let got = parse_filename(input).map(|m| {
            let direction = match m.direction {
                Direction::Up => "up",
                Direction::Down => "down",
            };
            (m.version, m.name, direction)
        });
        let want = want.map(|(v, n, d)| (v.to_owned(), n.to_owned(), d));
        assert_eq!(got, want, "{input:?}");
    }
}

#[test]
fn filename_direction_as_str() {
    let up = parse_filename("1_a.up.sql").map(|m| m.direction.as_str());
    let down = parse_filename("1_a.down.sql").map(|m| m.direction.as_str());
    assert_eq!(up, Some("up"));
    assert_eq!(down, Some("down"));
}
