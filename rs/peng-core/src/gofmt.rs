//! Owned by task R-a2. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a2 implements it. Keep the signatures.

/// Go `strconv.Quote` (with Go's `strconv.IsPrint` tables).
pub(crate) fn quote(_bytes: &[u8]) -> String {
    String::new()
}

/// Go `strconv.FormatFloat(f, 'g', -1, 64)`.
pub(crate) fn format_float_g(_f: f64) -> String {
    String::new()
}
