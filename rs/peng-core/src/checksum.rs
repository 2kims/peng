//! The migration checksum (contract 3), owned by task R-a1: Go's `hashSQL`,
//! `hex.EncodeToString(sha256.Sum256([]byte(s)))`.

use sha2::{Digest, Sha256};

use crate::faults::{self, Fault};

/// Lower-case hex SHA-256 (sha2 crate). Planted fault: `ChecksumTrimmed`
/// hashes the ASCII-whitespace-trimmed body instead.
pub(crate) fn sha256_hex(bytes: &[u8]) -> String {
    let mut bytes = bytes;
    if faults::active(Fault::ChecksumTrimmed) {
        bytes = bytes.trim_ascii();
    }
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let sum = Sha256::digest(bytes);
    let mut out = String::with_capacity(sum.len() * 2);
    for b in sum.iter() {
        out.push(char::from(HEX[usize::from(b >> 4)]));
        out.push(char::from(HEX[usize::from(b & 0x0f)]));
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    // Expected values from Go's hashSQL (sha256.Sum256 + hex.EncodeToString).
    #[test]
    fn known_digests() {
        let cases: &[(&[u8], &str)] = &[
            (
                b"",
                "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
            ),
            (
                b"abc",
                "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
            ),
            (
                b"CREATE TABLE t(x);\x0a",
                "39e1fa79bb6b043808bf1441729a97295d59efecef487693a0e6db34ebe1ae5e",
            ),
            (
                b" x ",
                "fc191eafd9c50bef4eed244d249529de9980ffa2404607c0f98eac44c8da7728",
            ),
            (
                b"\xef\xbb\xbfSELECT 1;\x0d\x0a",
                "1ffc3c6acdbb610bcc942c606c787270e7c9d149c473e9d9aaa4fe597d5e402d",
            ),
            (
                b"\xff\xfe\x00",
                "ba778c0261008c8f71ae4061ad0162ffcbe63b52c91f89f236738131d1217ec7",
            ),
            (
                b"SELECT 1;",
                "17db4fd369edb9244b9f91d9aeed145c3d04ad8ba6e95d06247f07a63527d11a",
            ),
            (
                b"SELECT 1;\x0a",
                "b4e0497804e46e0a0b0b8c31975b062152d551bac49c3c2e80932567b4085dcd",
            ),
            (
                b" SELECT 1;",
                "3f3c8650a9887567bc20b2365199ccb02e76f89ad73902ee5853a2ea4f31bf16",
            ),
            (
                b"peng",
                "ef72e8cef6e3cbf2be92e845b736a5859a001082f02c87362acbdce59a3f0b7e",
            ),
        ];
        for &(input, want) in cases {
            assert_eq!(sha256_hex(input), want, "{input:?}");
        }
    }

    #[test]
    fn whitespace_changes_the_digest() {
        assert_ne!(sha256_hex(b"SELECT 1;"), sha256_hex(b"SELECT 1;\n"));
        assert_ne!(sha256_hex(b"SELECT 1;"), sha256_hex(b" SELECT 1;"));
    }

    #[test]
    fn digest_is_lower_case_hex() {
        let d = sha256_hex(b"peng");
        assert_eq!(d.len(), 64);
        assert!(d.bytes().all(|b| matches!(b, b'0'..=b'9' | b'a'..=b'f')));
    }
}
