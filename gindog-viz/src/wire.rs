//! Wire-protocol types that mirror `gindog.Schema` on the Go side.
//!
//! gindog-viz reads a JSON document from stdin matching this shape.
//! When gindog adds a field, add it here as `#[serde(default)]` so old
//! gindog-viz binaries don't break against newer gindog outputs.
//! When the shape changes in a breaking way, bump `SUPPORTED_VERSION`
//! AND `gindog.SchemaWireVersion` in the Go side.

// Many wire fields aren't consumed yet — Phase 0 only displays counts.
// Phase 1 will use them all; suppress the noise until then.
#![allow(dead_code)]

use serde::Deserialize;

/// The maximum wire-protocol version this gindog-viz understands.
/// gindog-viz refuses to render a schema with `version > SUPPORTED_VERSION`
/// and asks the user to upgrade.
pub const SUPPORTED_VERSION: i32 = 1;

#[derive(Debug, Clone, Deserialize)]
pub struct Schema {
    pub version: i32,
    pub dialect: String,
    #[serde(default)]
    pub tables: Vec<Table>,
    #[serde(default)]
    pub views: Vec<View>,
    #[serde(default)]
    pub functions: Vec<Function>,
    #[serde(default)]
    pub enums: Vec<Enum>,
    #[serde(default)]
    pub foreign_keys: Vec<ForeignKey>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Table {
    pub schema: String,
    pub name: String,
    pub columns: Vec<Column>,
    #[serde(default)]
    pub primary_key: Vec<String>,
    #[serde(default)]
    pub indexes: Vec<Index>,
    #[serde(default)]
    pub comment: String,
}

impl Table {
    /// `schema.name` — used for FK references and display labels.
    pub fn qualified(&self) -> String {
        if self.schema.is_empty() {
            self.name.clone()
        } else {
            format!("{}.{}", self.schema, self.name)
        }
    }
}

#[derive(Debug, Clone, Deserialize)]
pub struct Column {
    pub name: String,
    #[serde(rename = "type")]
    pub typ: String,
    pub nullable: bool,
    #[serde(default)]
    pub default: String,
    #[serde(default)]
    pub is_pk: bool,
    #[serde(default)]
    pub comment: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Index {
    pub name: String,
    pub columns: Vec<String>,
    #[serde(default)]
    pub unique: bool,
    #[serde(default)]
    pub method: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct View {
    pub schema: String,
    pub name: String,
    pub definition: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Function {
    pub schema: String,
    pub name: String,
    #[serde(default)]
    pub args: Vec<FnArg>,
    /// Raw argument list as the engine prints it (e.g. "n integer").
    /// Populated when `args` isn't parsed structurally.
    #[serde(default)]
    pub signature: String,
    #[serde(default)]
    pub returns: String,
    #[serde(default)]
    pub body: String,
}

impl Function {
    /// `name(args)` — what to show as the leaf label and detail title.
    pub fn label(&self) -> String {
        format!("{}({})", self.name, self.signature)
    }
}

#[derive(Debug, Clone, Deserialize)]
pub struct FnArg {
    #[serde(default)]
    pub name: String,
    #[serde(rename = "type")]
    pub typ: String,
}

#[derive(Debug, Clone, Deserialize)]
pub struct Enum {
    pub schema: String,
    pub name: String,
    pub values: Vec<String>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct ForeignKey {
    pub name: String,
    pub from_table: String,
    pub from_columns: Vec<String>,
    pub to_table: String,
    pub to_columns: Vec<String>,
    #[serde(default)]
    pub on_delete: String,
    #[serde(default)]
    pub on_update: String,
}
