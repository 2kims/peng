//! Foreign-key value encoding (task R-a2): a port of `encodeFKValues` and
//! `numericText` in `sqlite/foreign_keys_check.go` (contract 5.7, D-R7).

use std::fmt::Write as _;

use crate::FkValue;
use crate::faults::{self, Fault};
use crate::gofmt;

/// Contract 5.7, value encoding: `(v1, v2, …)`. Planted fault
/// `FkKeyQuotesNumericText` always quotes text.
pub(crate) fn encode(values: &[FkValue]) -> String {
    let mut out = String::from("(");
    for (i, v) in values.iter().enumerate() {
        if i > 0 {
            out.push_str(", ");
        }
        encode_value(&mut out, v);
    }
    out.push(')');
    out
}

fn encode_value(out: &mut String, v: &FkValue) {
    match v {
        FkValue::Null => out.push_str("NULL"),
        FkValue::Integer(n) => {
            let _ = write!(out, "{n}");
        }
        FkValue::Real(f) => out.push_str(&gofmt::format_float_g(*f)),
        FkValue::Text(t) => match numeric_text(t) {
            Some(s) if !faults::active(Fault::FkKeyQuotesNumericText) => out.push_str(s),
            _ => out.push_str(&gofmt::quote(t)),
        },
        FkValue::Blob(b) => {
            out.push_str("x'");
            for byte in b {
                let _ = write!(out, "{byte:02x}");
            }
            out.push('\'');
        }
    }
}

/// Go `numericText`: the text when it is exactly how an integer
/// (`strconv.FormatInt`) or a finite float (`strconv.FormatFloat(f, 'g',
/// -1, 64)`) prints, so text `'42'` and integer `42` encode the same.
///
/// Go parses with `ParseInt` / `ParseFloat` and compares the formatted
/// value with the text. Rust's parsers accept a different set of inputs
/// (Go accepts `0x1p-2` and `1_0` in some bases, Rust accepts `inf`), but
/// only canonical forms survive the comparison, and both languages parse
/// those exactly, so the result is the same.
fn numeric_text(t: &[u8]) -> Option<&str> {
    let s = std::str::from_utf8(t).ok()?;
    if s.parse::<i64>().is_ok_and(|n| n.to_string() == s) {
        return Some(s);
    }
    let f = s.parse::<f64>().ok().filter(|f| f.is_finite())?;
    (gofmt::format_float_g(f) == s).then_some(s)
}

#[cfg(test)]
mod tests {
    use super::*;
    use FkValue::{Blob, Integer, Null, Real, Text};

    fn text(s: &str) -> FkValue {
        Text(s.as_bytes().to_vec())
    }

    /// Every case of Go's `TestEncodeFKValues`.
    #[test]
    fn encode_matches_go_test_encode_fk_values() {
        let cases: Vec<(Vec<FkValue>, &str)> = vec![
            (vec![Integer(42)], "(42)"),
            (vec![text("42")], "(42)"),
            (vec![Real(1.5)], "(1.5)"),
            (vec![text("1.5")], "(1.5)"),
            (vec![Real(42.0)], "(42)"),
            (vec![Integer(-7), text("-7")], "(-7, -7)"),
            // Text that does not print exactly like a number stays text.
            (vec![text("042")], r#"("042")"#),
            (vec![text(" 42")], r#"(" 42")"#),
            (vec![text("42.0")], r#"("42.0")"#),
            (vec![text("1e3")], r#"("1e3")"#),
            (vec![text("-0")], "(-0)"),
            (vec![text("NaN")], r#"("NaN")"#),
            (vec![text("+Inf")], r#"("+Inf")"#),
            (vec![text("abc")], r#"("abc")"#),
            (vec![Null, Blob(vec![0x2a])], "(NULL, x'2a')"),
        ];
        for (values, want) in cases {
            assert_eq!(encode(&values), want, "{values:?}");
        }
    }

    #[test]
    fn encode_values_of_every_type() {
        assert_eq!(encode(&[]), "()");
        assert_eq!(encode(&[Null]), "(NULL)");
        assert_eq!(
            encode(&[Integer(i64::MIN), Integer(0)]),
            "(-9223372036854775808, 0)"
        );
        assert_eq!(
            encode(&[
                Real(1e6),
                Real(-0.0),
                Real(f64::INFINITY),
                Real(f64::NAN),
                Real(1e-5)
            ]),
            "(1e+06, -0, +Inf, NaN, 1e-05)"
        );
        assert_eq!(
            encode(&[Blob(vec![]), Blob(vec![0, 0xab, 0xff])]),
            "(x'', x'00abff')"
        );
        assert_eq!(encode(&[Text(b"a\"b\n\xff".to_vec())]), r#"("a\"b\n\xff")"#);
        assert_eq!(encode(&[text("")]), r#"("")"#);
        assert_eq!(encode(&[text("1e+06"), text("1e6")]), r#"(1e+06, "1e6")"#);
        assert_eq!(
            encode(&[text("9223372036854775807"), text("9223372036854775808")]),
            r#"(9223372036854775807, "9223372036854775808")"#
        );
        assert_eq!(
            encode(&[text("+42"), text("inf"), text("Infinity")]),
            r#"("+42", "inf", "Infinity")"#
        );
    }

    #[test]
    fn numeric_text_matches_go_fixture() {
        let cases = include_str!("gofmt/testdata/numeric_text.txt");
        let mut n = 0;
        for line in cases.lines() {
            let (hex, want) = line.split_once('\t').expect("fixture line has a tab");
            let input: Vec<u8> = (0..hex.len())
                .step_by(2)
                .map(|i| u8::from_str_radix(&hex[i..i + 2], 16).expect("hex"))
                .collect();
            let got = numeric_text(&input).is_some();
            assert_eq!(
                got,
                want == "1",
                "numericText({:?})",
                String::from_utf8_lossy(&input)
            );
            if got {
                assert_eq!(
                    numeric_text(&input).map(str::as_bytes),
                    Some(input.as_slice())
                );
            }
            n += 1;
        }
        assert!(n > 500, "fixture too small: {n}");
    }

    #[test]
    fn text_and_number_share_a_key() {
        for (number, text_form) in [
            (Integer(42), "42"),
            (Integer(-1), "-1"),
            (Real(0.5), "0.5"),
            (Real(1e21), "1e+21"),
            (Real(-0.0), "-0"),
        ] {
            assert_eq!(encode(&[number]), encode(&[text(text_form)]));
        }
    }
}
