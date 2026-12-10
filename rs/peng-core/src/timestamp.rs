//! `applied_at` parsing (contract 5.1), owned by task R-a1.
//!
//! Go's `ParseAppliedAt` trims with `strings.TrimSpace`, tries seven layouts
//! with `time.Parse` and formats the result as `time.RFC3339Nano` in UTC.
//! Only the parts of `time.Parse` those seven layouts reach are written out
//! here, step for step:
//!
//! - `2006` takes exactly four bytes, the first an ASCII digit, all digits.
//! - `01`, `02`, `04`, `05` take exactly two ASCII digits; month 1–12,
//!   minute and second 0–59 (a leap second is an error); the day is checked
//!   against the month after parsing (`Feb 30` is an error).
//! - `15` takes one or two digits, 0–23.
//! - A space in the layout matches one or more spaces (U+0020 only); other
//!   layout bytes match themselves exactly (`T` is case-sensitive).
//! - `.999999999` is optional: `.` or `,` followed by at least one digit,
//!   then every following digit; nanoseconds come from the first nine
//!   (the rest are dropped, not rounded).
//! - `Z07:00` is `Z`, or a sign, two digits, `:`, two digits, hours at
//!   most 24 and minutes at most 60 (Go's range test uses `>`).
//! - Nothing may follow the last element.
//!
//! The fast path `time.Parse` takes for `RFC3339Nano` accepts a subset of
//! what the general parser accepts for that layout and yields the same
//! instant, so it needs no separate code. The location Go attaches is
//! irrelevant: the value is converted to UTC.

use crate::{Category, Error};

/// What separates the date from the time in a layout.
#[derive(Clone, Copy)]
enum Sep {
    T,
    Space,
}

/// One of the seven layouts. `seconds` implies the optional fraction.
#[derive(Clone, Copy)]
struct Layout {
    time: Option<(Sep, bool)>,
    zone: bool,
}

const fn with_time(sep: Sep, seconds: bool, zone: bool) -> Layout {
    Layout {
        time: Some((sep, seconds)),
        zone,
    }
}

/// In Go's order: `RFC3339Nano`, `2006-01-02 15:04:05.999999999Z07:00`,
/// `2006-01-02T15:04:05.999999999`, `2006-01-02 15:04:05.999999999`,
/// `2006-01-02T15:04`, `2006-01-02 15:04`, `2006-01-02`.
const LAYOUTS: [Layout; 7] = [
    with_time(Sep::T, true, true),
    with_time(Sep::Space, true, true),
    with_time(Sep::T, true, false),
    with_time(Sep::Space, true, false),
    with_time(Sep::T, false, false),
    with_time(Sep::Space, false, false),
    Layout {
        time: None,
        zone: false,
    },
];

/// The fields of a parsed value; `offset` is in seconds east of UTC.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
struct Fields {
    year: i64,
    month: i64,
    day: i64,
    hour: i64,
    min: i64,
    sec: i64,
    nsec: u32,
    offset: i64,
}

/// Contract 5.1: Go `time.Parse` with seven layouts, result formatted as
/// `time.RFC3339Nano` in UTC.
pub(crate) fn parse_applied_at(s: &str) -> Result<String, Error> {
    let v = s.trim_matches(go_is_space).as_bytes();
    LAYOUTS
        .iter()
        .find_map(|layout| parse_layout(v, *layout))
        .map(format_utc)
        .ok_or_else(|| {
            Error::new(
                Category::Bookkeeping,
                format!(
                    "unrecognized applied_at timestamp {}",
                    crate::go_quote(s.as_bytes())
                ),
            )
        })
}

/// Go's `unicode.IsSpace`, which `strings.TrimSpace` uses: the Latin-1
/// spaces plus Unicode `White_Space`.
fn go_is_space(c: char) -> bool {
    matches!(
        c,
        '\t' | '\n'
            | '\u{0B}'
            | '\u{0C}'
            | '\r'
            | ' '
            | '\u{85}'
            | '\u{A0}'
            | '\u{1680}'
            | '\u{2000}'
            ..='\u{200A}' | '\u{2028}' | '\u{2029}' | '\u{202F}' | '\u{205F}' | '\u{3000}'
    )
}

/// A cursor over the value, consuming it like Go's `parse` does.
struct Cursor<'a>(&'a [u8]);

impl Cursor<'_> {
    fn digit(&self, i: usize) -> Option<i64> {
        self.0
            .get(i)
            .filter(|b| b.is_ascii_digit())
            .map(|b| i64::from(b - b'0'))
    }

    /// Go `skip` for one literal, non-space byte.
    fn lit(&mut self, c: u8) -> Option<()> {
        let (&first, rest) = self.0.split_first()?;
        if first != c {
            return None;
        }
        self.0 = rest;
        Some(())
    }

    /// Go `skip` for a layout space: the value must not start with another
    /// byte, then every leading space is dropped.
    fn spaces(&mut self) -> Option<()> {
        if self.0.first().is_some_and(|&b| b != b' ') {
            return None;
        }
        let n = self.0.iter().take_while(|&&b| b == b' ').count();
        self.0 = &self.0[n..];
        Some(())
    }

    /// Go `getnum(s, true)`: exactly two digits.
    fn two(&mut self) -> Option<i64> {
        let v = self.digit(0)? * 10 + self.digit(1)?;
        self.0 = &self.0[2..];
        Some(v)
    }

    /// Go `getnum(s, false)`: one or two digits.
    fn one_or_two(&mut self) -> Option<i64> {
        let first = self.digit(0)?;
        match self.digit(1) {
            Some(second) => {
                self.0 = &self.0[2..];
                Some(first * 10 + second)
            }
            None => {
                self.0 = &self.0[1..];
                Some(first)
            }
        }
    }

    /// `stdLongYear`: four bytes, the first a digit, `atoi` on all four.
    fn year(&mut self) -> Option<i64> {
        let mut y = 0;
        for i in 0..4 {
            y = y * 10 + self.digit(i)?;
        }
        self.0 = &self.0[4..];
        Some(y)
    }

    /// `stdFracSecond9`: optional; `parseNanoseconds` keeps nine digits.
    fn fraction(&mut self) -> u32 {
        let v = self.0;
        if v.len() < 2 || !matches!(v[0], b'.' | b',') || !v[1].is_ascii_digit() {
            return 0;
        }
        let n = v[1..].iter().take_while(|b| b.is_ascii_digit()).count();
        let mut ns = 0u32;
        for i in 0..9 {
            ns = ns * 10
                + v.get(1 + i)
                    .filter(|_| i < n)
                    .map_or(0, |b| u32::from(b - b'0'));
        }
        self.0 = &v[1 + n..];
        ns
    }

    /// `stdISO8601ColonTZ`: `Z` or `±hh:mm`; returns seconds east of UTC.
    fn zone(&mut self) -> Option<i64> {
        let v = self.0;
        if v.first() == Some(&b'Z') {
            self.0 = &v[1..];
            return Some(0);
        }
        if v.len() < 6 || v[3] != b':' {
            return None;
        }
        let hr = Cursor(&v[1..3]).two()?;
        let mm = Cursor(&v[4..6]).two()?;
        if hr > 24 || mm > 60 {
            return None;
        }
        let offset = (hr * 60 + mm) * 60;
        let offset = match v[0] {
            b'+' => offset,
            b'-' => -offset,
            _ => return None,
        };
        self.0 = &v[6..];
        Some(offset)
    }
}

fn parse_layout(value: &[u8], layout: Layout) -> Option<Fields> {
    let mut c = Cursor(value);
    let mut f = Fields {
        year: c.year()?,
        ..Fields::default()
    };
    c.lit(b'-')?;
    f.month = c.two()?;
    if !(1..=12).contains(&f.month) {
        return None;
    }
    c.lit(b'-')?;
    f.day = c.two()?;
    if let Some((sep, seconds)) = layout.time {
        match sep {
            Sep::T => c.lit(b'T')?,
            Sep::Space => c.spaces()?,
        }
        f.hour = c.one_or_two()?;
        if f.hour >= 24 {
            return None;
        }
        c.lit(b':')?;
        f.min = c.two()?;
        if f.min >= 60 {
            return None;
        }
        if seconds {
            c.lit(b':')?;
            f.sec = c.two()?;
            if f.sec >= 60 {
                return None;
            }
            f.nsec = c.fraction();
        }
    }
    if layout.zone {
        f.offset = c.zone()?;
    }
    if !c.0.is_empty() || f.day < 1 || f.day > days_in(f.month, f.year) {
        return None;
    }
    Some(f)
}

fn is_leap(year: i64) -> bool {
    year % 4 == 0 && (year % 100 != 0 || year % 400 == 0)
}

fn days_in(month: i64, year: i64) -> i64 {
    match month {
        2 if is_leap(year) => 29,
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    }
}

/// Days since 1970-01-01 of a proleptic Gregorian date (H. Hinnant).
fn days_from_civil(year: i64, month: i64, day: i64) -> i64 {
    let y = if month <= 2 { year - 1 } else { year };
    let era = y.div_euclid(400);
    let yoe = y.rem_euclid(400);
    let mp = (month + 9) % 12;
    let doy = (153 * mp + 2) / 5 + day - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    era * 146_097 + doe - 719_468
}

/// The inverse of [`days_from_civil`].
fn civil_from_days(days: i64) -> (i64, i64, i64) {
    let z = days + 719_468;
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let day = doy - (153 * mp + 2) / 5 + 1;
    let month = if mp < 10 { mp + 3 } else { mp - 9 };
    let year = yoe + era * 400 + i64::from(month <= 2);
    (year, month, day)
}

/// `t.UTC().Format(time.RFC3339Nano)`. Go writes the year with
/// `appendInt(year, 4)`: zero-padded to four digits, a `-` before a
/// negative year, more digits past 9999.
fn format_utc(f: Fields) -> String {
    let secs =
        days_from_civil(f.year, f.month, f.day) * 86_400 + f.hour * 3600 + f.min * 60 + f.sec
            - f.offset;
    let (year, month, day) = civil_from_days(secs.div_euclid(86_400));
    let tod = secs.rem_euclid(86_400);
    let sign = if year < 0 { "-" } else { "" };
    let mut out = format!(
        "{sign}{:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}",
        year.abs(),
        tod / 3600,
        tod / 60 % 60,
        tod % 60
    );
    if f.nsec != 0 {
        let frac = format!("{:09}", f.nsec);
        out.push('.');
        out.push_str(frac.trim_end_matches('0'));
    }
    out.push('Z');
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn civil_round_trip() {
        for days in (-800_000..3_000_000).step_by(997) {
            let (y, m, d) = civil_from_days(days);
            assert_eq!(days_from_civil(y, m, d), days);
        }
        assert_eq!(days_from_civil(1970, 1, 1), 0);
        assert_eq!(days_from_civil(2000, 3, 1), 11_017);
        assert_eq!(civil_from_days(-719_529), (-1, 12, 31));
    }

    #[test]
    fn leap_years() {
        assert!(is_leap(2000));
        assert!(is_leap(2024));
        assert!(is_leap(0));
        assert!(!is_leap(1900));
        assert!(!is_leap(2023));
        assert_eq!(days_in(2, 2024), 29);
        assert_eq!(days_in(2, 2100), 28);
        assert_eq!(days_in(4, 2024), 30);
        assert_eq!(days_in(12, 2024), 31);
    }

    #[test]
    fn go_space_set() {
        for c in [
            '\t', '\n', '\u{0B}', '\u{0C}', '\r', ' ', '\u{85}', '\u{A0}', '\u{1680}', '\u{2000}',
            '\u{2005}', '\u{200A}', '\u{2028}', '\u{2029}', '\u{202F}', '\u{205F}', '\u{3000}',
        ] {
            assert!(go_is_space(c), "{c:?}");
        }
        for c in [
            '\u{0}', '\u{1C}', '\u{1F}', '\u{180E}', '\u{200B}', '\u{FEFF}', 'a', '\u{7F}',
        ] {
            assert!(!go_is_space(c), "{c:?}");
        }
    }
}
