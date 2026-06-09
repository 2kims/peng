//! LSP-style framed JSON I/O for the gindog IPC client.
//!
//! Each frame is one or more `Header: Value\r\n` lines (only
//! `Content-Length` is interpreted), a blank `\r\n`, then exactly
//! Content-Length bytes of JSON payload. Mirrors
//! `internal/transport/ipc/frame.go` on the Go side.
//!
//! Both sides agree to escape multi-line strings inside the JSON
//! (serde does this automatically), so the byte count is the only
//! framing signal needed.

use std::io::{self, BufRead, Write};

/// 64 MiB max payload — generous for SQL bodies + schema dumps;
/// matches the Go side's `maxFrameBytes`.
const MAX_FRAME_BYTES: usize = 64 << 20;

/// Read one frame from `r`. Returns the raw JSON bytes (no headers).
/// On clean EOF before any header byte arrives, returns Ok(None) so
/// the caller can detect graceful shutdown without treating it as an
/// error.
pub fn read_frame<R: BufRead>(r: &mut R) -> io::Result<Option<Vec<u8>>> {
    let mut content_length: Option<usize> = None;
    let mut saw_byte = false;

    loop {
        let mut line = String::new();
        let n = r.read_line(&mut line)?;
        if n == 0 {
            if saw_byte {
                return Err(io::Error::new(
                    io::ErrorKind::UnexpectedEof,
                    "EOF mid-header",
                ));
            }
            return Ok(None);
        }
        saw_byte = true;
        let trimmed = line.trim_end_matches(['\r', '\n']);
        if trimmed.is_empty() {
            break;
        }
        // Header names are case-insensitive per HTTP/LSP convention.
        if let Some((k, v)) = trimmed.split_once(':') {
            if k.trim().eq_ignore_ascii_case("Content-Length") {
                let v = v.trim();
                let n = v.parse::<usize>().map_err(|e| {
                    io::Error::new(
                        io::ErrorKind::InvalidData,
                        format!("Content-Length {v:?}: {e}"),
                    )
                })?;
                content_length = Some(n);
            }
            // Other headers reserved; ignored.
        } else {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                format!("header missing colon: {trimmed:?}"),
            ));
        }
    }

    let n = content_length
        .ok_or_else(|| io::Error::new(io::ErrorKind::InvalidData, "missing Content-Length"))?;
    if n > MAX_FRAME_BYTES {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            format!("frame {n} exceeds limit {MAX_FRAME_BYTES}"),
        ));
    }
    let mut buf = vec![0u8; n];
    r.read_exact(&mut buf)?;
    Ok(Some(buf))
}

/// Write one frame to `w` with the appropriate header. Caller-side
/// synchronization (e.g. a mutex around the underlying writer) is the
/// caller's responsibility — this function calls `write_all` once for
/// the header and once for the body; concurrent unguarded writers
/// would interleave.
pub fn write_frame<W: Write>(w: &mut W, body: &[u8]) -> io::Result<()> {
    write!(w, "Content-Length: {}\r\n\r\n", body.len())?;
    w.write_all(body)?;
    w.flush()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Cursor;

    #[test]
    fn round_trip() {
        let mut buf: Vec<u8> = Vec::new();
        for payload in [
            br#"{"id":"1","type":"request"}"#.as_slice(),
            br#"{"id":"2","body":"multi\nline"}"#.as_slice(),
            br#"{}"#.as_slice(),
        ] {
            write_frame(&mut buf, payload).unwrap();
        }
        let mut r = std::io::BufReader::new(Cursor::new(buf));
        for want in [
            br#"{"id":"1","type":"request"}"#.as_slice(),
            br#"{"id":"2","body":"multi\nline"}"#.as_slice(),
            br#"{}"#.as_slice(),
        ] {
            let got = read_frame(&mut r).unwrap().expect("Some");
            assert_eq!(got, want);
        }
        assert!(read_frame(&mut r).unwrap().is_none());
    }

    #[test]
    fn missing_content_length_errors() {
        let mut r = std::io::BufReader::new(Cursor::new(b"X-Foo: 1\r\n\r\n".to_vec()));
        let err = read_frame(&mut r).unwrap_err();
        assert_eq!(err.kind(), io::ErrorKind::InvalidData);
    }

    #[test]
    fn empty_stream_returns_none() {
        let mut r = std::io::BufReader::new(Cursor::new(Vec::<u8>::new()));
        assert!(read_frame(&mut r).unwrap().is_none());
    }
}
