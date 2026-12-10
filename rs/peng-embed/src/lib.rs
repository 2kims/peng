//! `embed_migrations!("dir")`: compiles a migrations directory into the
//! binary as a `peng_core::StaticSource`. Owned by task R-e; R-0 stub.
//!
//! Contract (R-e): the path is relative to `CARGO_MANIFEST_DIR`; discovery,
//! pairing and duplicate checks are exactly `peng_core::collect`, run at
//! compile time, and a collection error is a `compile_error!` with the same
//! message; bodies are `include_bytes!` of each file (so editing a file
//! rebuilds, and bytes are exact); the expansion is
//! `::peng_core::StaticSource(&[::peng_core::EmbeddedMigration { .. }, ..])`
//! in version order. No dependencies beyond `proc_macro` and `peng-core`.

use proc_macro::TokenStream;

/// Embeds the migrations in a directory. See the crate docs.
#[proc_macro]
pub fn embed_migrations(_input: TokenStream) -> TokenStream {
    "compile_error!(\"peng-embed: not implemented (R-e)\")"
        .parse()
        .unwrap_or_default()
}
