//! `embed_migrations!("dir")`: compiles a migrations directory into the
//! binary as a `peng_core::StaticSource`. Owned by task R-e.
//!
//! Contract (R-e): the path is relative to `CARGO_MANIFEST_DIR`; discovery,
//! pairing and duplicate checks are exactly `peng_core::collect`, run at
//! compile time, and a collection error is a `compile_error!` with the same
//! message; bodies are `include_bytes!` of each file (so editing a file
//! rebuilds, and bytes are exact); the expansion is
//! `::peng_core::StaticSource(&[::peng_core::EmbeddedMigration { .. }, ..], order)`
//! in version order, where `order` is the content of the directory's
//! migration order file (contract 5.12), or `None`. An order file that
//! cannot be read or does not match the migrations is a compile error. No dependencies beyond `proc_macro` and `peng-core`.
//!
//! The argument is one plain string literal (escapes and raw strings
//! allowed); an absolute path is used as is. Unlike `peng_core::collect`,
//! which treats a missing directory as an empty set, the macro makes a
//! directory that does not exist a compile error, so a mistyped path is not
//! silently an empty source; an existing directory with no migrations is an
//! empty `StaticSource`.
//!
//! Cargo rebuilds when an embedded file changes, but not when a migration
//! is added to or removed from the directory, or when the migration order
//! file first appears: stable Rust gives a proc-macro no way to track a
//! directory. A build that misses a new order file applies migrations in
//! version order; `Options::require_order` makes that an error. To rebuild
//! on all of these, add a
//! build script to the crate that uses the macro (the path is relative to
//! its manifest, like the macro's):
//!
//! ```text
//! // build.rs
//! fn main() {
//!     println!("cargo:rerun-if-changed=migrations");
//! }
//! ```

mod literal;

use std::fmt::Write as _;
use std::path::{Path, PathBuf};

use proc_macro::{Delimiter, Literal, TokenStream, TokenTree};

/// Embeds the migrations in a directory. See the crate docs.
#[proc_macro]
pub fn embed_migrations(input: TokenStream) -> TokenStream {
    let expansion = match expand(input) {
        Ok(code) => code,
        Err(message) => compile_error(&message),
    };
    expansion.parse().unwrap_or_else(|e| {
        compile_error(&format!("peng-embed: internal error: bad expansion: {e}"))
            .parse()
            .unwrap_or_default()
    })
}

/// The expansion as source text, or the message of the compile error.
fn expand(input: TokenStream) -> Result<String, String> {
    let arg = argument(input)?;
    let dir = directory(&arg)?;
    if let Ok(false) = dir.try_exists() {
        return Err(format!(
            "embed_migrations!: directory {arg} (resolved: {}) does not exist",
            dir.display()
        ));
    }
    let migrations = peng_core::collect(&dir).map_err(|e| e.message)?;

    let order = peng_core::read_order(&dir).map_err(|e| e.message)?;
    if let Some(o) = &order {
        let entries = peng_core::parse_order(&o.label, &o.content).map_err(|e| e.message)?;
        let mismatches = peng_core::order_mismatches(&entries, &migrations);
        if let Some(e) = peng_core::order_mismatch_error(&o.label, &mismatches) {
            return Err(e.message);
        }
    }

    let mut code = String::from("::peng_core::StaticSource(&[");
    for m in &migrations {
        let up = dir.join(format!("{}_{}.up.sql", m.version, m.name));
        let down = dir.join(format!("{}_{}.down.sql", m.version, m.name));
        // Writing to a String cannot fail.
        let _ = write!(
            code,
            "::peng_core::EmbeddedMigration {{ version: {}, name: {}, \
             up: ::core::include_bytes!({}), down: ::core::include_bytes!({}) }},",
            str_lit(&m.version),
            str_lit(&m.name),
            path_lit(&up)?,
            path_lit(&down)?,
        );
    }
    code.push_str("], ");
    if order.is_some() {
        let path = path_lit(&dir.join(peng_core::ORDER_FILE_NAME))?;
        let _ = write!(
            code,
            "::core::option::Option::Some(::core::include_bytes!({path}))"
        );
    } else {
        code.push_str("::core::option::Option::None");
    }
    code.push(')');
    Ok(code)
}

/// The directory named by the single string-literal argument.
fn argument(input: TokenStream) -> Result<String, String> {
    const USAGE: &str = "embed_migrations! takes one string literal: the migrations directory, \
                         relative to CARGO_MANIFEST_DIR";
    let mut trees: Vec<TokenTree> = input.into_iter().collect();
    // A literal passed through a `macro_rules!` fragment arrives wrapped in
    // an invisible group.
    while let [TokenTree::Group(g)] = trees.as_slice() {
        if g.delimiter() != Delimiter::None {
            break;
        }
        trees = g.stream().into_iter().collect();
    }
    match trees.as_slice() {
        [TokenTree::Literal(lit)] => {
            literal::string_value(&lit.to_string()).map_err(|e| format!("{USAGE}: {e}"))
        }
        _ => Err(USAGE.to_owned()),
    }
}

/// `arg` resolved against `CARGO_MANIFEST_DIR` (an absolute `arg` as is).
fn directory(arg: &str) -> Result<PathBuf, String> {
    let path = Path::new(arg);
    if path.is_absolute() {
        return Ok(path.to_path_buf());
    }
    let manifest_dir = std::env::var_os("CARGO_MANIFEST_DIR").ok_or_else(|| {
        format!(
            "embed_migrations!: CARGO_MANIFEST_DIR is not set, so {arg:?} cannot be resolved \
             (build with cargo, or pass an absolute path)"
        )
    })?;
    Ok(PathBuf::from(manifest_dir).join(path))
}

/// A string literal with the value `s`.
fn str_lit(s: &str) -> String {
    Literal::string(s).to_string()
}

/// A string literal naming `path` for `include_bytes!`.
fn path_lit(path: &Path) -> Result<String, String> {
    path.to_str().map(str_lit).ok_or_else(|| {
        format!(
            "embed_migrations!: path {} is not valid UTF-8, so it cannot be embedded",
            path.display()
        )
    })
}

/// `compile_error!("<message>")` as source text.
fn compile_error(message: &str) -> String {
    format!("::core::compile_error!({})", str_lit(message))
}
