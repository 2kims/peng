//! The one place in the engine where unsafe code is allowed (owned by R-b,
//! reviewed by Codex): executing migration bodies as raw bytes through
//! `libsqlite3-sys`, because rusqlite only prepares `&str` and the Go
//! driver passes bodies to SQLite unchanged (contract 5.5). Keep it small:
//! safe wrappers out, every `unsafe` block with a `// SAFETY:` comment.
#![allow(unsafe_code)]
