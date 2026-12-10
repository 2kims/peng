//! Owned by task R-a1. R-0 stub: every function returns an `internal` error
//! or a placeholder until R-a1 implements it. Keep the signatures.

/// Lower-case hex SHA-256 (sha2 crate). Planted fault: `ChecksumTrimmed`
/// hashes the ASCII-whitespace-trimmed body instead.
pub(crate) fn sha256_hex(_bytes: &[u8]) -> String {
    String::new()
}
