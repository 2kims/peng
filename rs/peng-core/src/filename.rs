//! Migration file names (contract 5.2), owned by task R-a1.
//!
//! Go matches `^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$` with RE2, where
//! `\d` is ASCII only and `$` (without `(?m)`) is the end of the text. No
//! character of the pattern is outside ASCII, so a name with any other
//! byte never matches. The match is written out by hand:
//!
//! - the version is the run of leading ASCII digits (at least one); it is
//!   greedy and can never give a digit back, because the next pattern
//!   character is `_`;
//! - the name runs up to the first `.` (the class excludes `.`) and must be
//!   non-empty and made only of `[a-zA-Z0-9_]`;
//! - what follows is exactly `.up.sql` or `.down.sql`.

use crate::{Direction, FileNameMatch};

/// Contract 5.2, pattern `^(\d+)_([a-zA-Z0-9_]+)\.(up|down)\.sql$` (ASCII digits).
pub(crate) fn parse(file_name: &str) -> Option<FileNameMatch> {
    let bytes = file_name.as_bytes();
    let digits = bytes.iter().take_while(|b| b.is_ascii_digit()).count();
    if digits == 0 || bytes.get(digits) != Some(&b'_') {
        return None;
    }
    let rest = &file_name[digits + 1..];
    let name_len = rest
        .bytes()
        .take_while(|&b| b.is_ascii_alphanumeric() || b == b'_')
        .count();
    if name_len == 0 {
        return None;
    }
    let direction = match &rest[name_len..] {
        ".up.sql" => Direction::Up,
        ".down.sql" => Direction::Down,
        _ => return None,
    };
    Some(FileNameMatch {
        version: file_name[..digits].to_owned(),
        name: rest[..name_len].to_owned(),
        direction,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn m(version: &str, name: &str, direction: Direction) -> Option<FileNameMatch> {
        Some(FileNameMatch {
            version: version.to_owned(),
            name: name.to_owned(),
            direction,
        })
    }

    #[test]
    fn matches_up_and_down() {
        assert_eq!(parse("1_a.up.sql"), m("1", "a", Direction::Up));
        assert_eq!(parse("1_a.down.sql"), m("1", "a", Direction::Down));
        assert_eq!(
            parse("20261210093000_create_users.up.sql"),
            m("20261210093000", "create_users", Direction::Up)
        );
    }

    #[test]
    fn version_is_greedy() {
        assert_eq!(parse("1_2_a.up.sql"), m("1", "2_a", Direction::Up));
        assert_eq!(parse("12_3.up.sql"), m("12", "3", Direction::Up));
        assert_eq!(parse("007_x.down.sql"), m("007", "x", Direction::Down));
        assert_eq!(parse("1__.up.sql"), m("1", "_", Direction::Up));
        assert_eq!(parse("1_a_.up.sql"), m("1", "a_", Direction::Up));
    }

    #[test]
    fn name_class_is_ascii_word() {
        assert_eq!(parse("1_AbZ09_.up.sql"), m("1", "AbZ09_", Direction::Up));
        assert_eq!(parse("1_a-b.up.sql"), None);
        assert_eq!(parse("1_a b.up.sql"), None);
        assert_eq!(parse("1_a.b.up.sql"), None);
        assert_eq!(parse("1_é.up.sql"), None);
        assert_eq!(parse("1_.up.sql"), None);
    }

    #[test]
    fn rejects_other_shapes() {
        for name in [
            "",
            "_a.up.sql",
            "a_1.up.sql",
            "1a.up.sql",
            "1.up.sql",
            "1_a.up.sql\n",
            "1_a.up.sql ",
            " 1_a.up.sql",
            "1_a.UP.sql",
            "1_a.up.SQL",
            "1_a.up.sqlx",
            "1_a.up.sq",
            "1_a.sql",
            "1_a.up",
            "1_a..up.sql",
            "1_a.upp.sql",
            "1_a.dow.sql",
            "1_a.up.down.sql",
            "1_a.up.sql.bak",
            "1_a.up.sql~",
            "١_a.up.sql",
            "1_a\u{0}.up.sql",
        ] {
            assert_eq!(parse(name), None, "{name:?}");
        }
    }

    #[test]
    fn non_ascii_digits_are_not_digits() {
        // Arabic-Indic and full-width digits are \d in Unicode, not in RE2.
        assert_eq!(parse("١٢_a.up.sql"), None);
        assert_eq!(parse("１_a.up.sql"), None);
        assert_eq!(parse("1_a\u{ff10}.up.sql"), None);
    }
}
