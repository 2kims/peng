//! Wire-protocol types that mirror `peng.Schema` on the Go side.
//!
//! peng-tui reads a JSON document from stdin matching this shape.
//! When peng adds a field, add it here as `#[serde(default)]` so old
//! peng-tui binaries don't break against newer peng outputs.
//! When the shape changes in a breaking way, bump `SUPPORTED_VERSION`
//! AND `peng.SchemaWireVersion` in the Go side.

// Many wire fields aren't consumed yet — Phase 0 only displays counts.
// Phase 1 will use them all; suppress the noise until then.
#![allow(dead_code)]

use serde::{Deserialize, Deserializer};

/// The maximum wire-protocol version this peng-tui understands.
/// peng-tui refuses to render a schema with `version > SUPPORTED_VERSION`
/// and asks the user to upgrade.
pub const SUPPORTED_VERSION: i32 = 1;

#[derive(Debug, Clone, Deserialize)]
pub struct Schema {
    pub version: i32,
    pub dialect: String,
    // Collections may be missing (omitempty on the Go side) or `null`
    // (a nil Go slice without omitempty, e.g. an empty SQLite database
    // with no tables or foreign keys). Both decode as empty.
    #[serde(default, deserialize_with = "null_as_empty")]
    pub tables: Vec<Table>,
    #[serde(default, deserialize_with = "null_as_empty")]
    pub views: Vec<View>,
    #[serde(default, deserialize_with = "null_as_empty")]
    pub functions: Vec<Function>,
    #[serde(default, deserialize_with = "null_as_empty")]
    pub enums: Vec<Enum>,
    #[serde(default, deserialize_with = "null_as_empty")]
    pub foreign_keys: Vec<ForeignKey>,
}

/// Decode a JSON array that may also be `null` into a Vec.
fn null_as_empty<'de, D, T>(d: D) -> Result<Vec<T>, D::Error>
where
    D: Deserializer<'de>,
    T: Deserialize<'de>,
{
    Ok(Option::<Vec<T>>::deserialize(d)?.unwrap_or_default())
}

/// Namespace preferred as the default when the document contains it.
/// Postgres puts user objects in `public` unless told otherwise.
const PREFERRED_NAMESPACE: &str = "public";

impl Schema {
    /// Distinct, non-empty schema namespaces in wire order (tables,
    /// then views, functions, enums).
    pub fn namespaces(&self) -> Vec<&str> {
        let mut out: Vec<&str> = Vec::new();
        let all = self
            .tables
            .iter()
            .map(|t| t.schema.as_str())
            .chain(self.views.iter().map(|v| v.schema.as_str()))
            .chain(self.functions.iter().map(|f| f.schema.as_str()))
            .chain(self.enums.iter().map(|e| e.schema.as_str()));
        for ns in all {
            if !ns.is_empty() && !out.contains(&ns) {
                out.push(ns);
            }
        }
        out
    }

    /// The namespace objects with an empty `schema` field are shown
    /// under, picked from the document itself:
    ///   1. `public` when the document contains it;
    ///   2. otherwise the first namespace in wire order (the only one,
    ///      for a SQLite document: `main`);
    ///   3. with no named namespace at all, the dialect's own default
    ///      (`main` for SQLite, `public` for Postgres).
    pub fn default_namespace(&self) -> String {
        let names = self.namespaces();
        if names.contains(&PREFERRED_NAMESPACE) {
            return PREFERRED_NAMESPACE.to_string();
        }
        if let Some(first) = names.first() {
            return (*first).to_string();
        }
        match self.dialect.as_str() {
            "sqlite" => "main".to_string(),
            _ => PREFERRED_NAMESPACE.to_string(),
        }
    }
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

#[cfg(test)]
pub(crate) mod fixtures {
    use super::Schema;

    /// A schema document shaped like the SQLite introspector's output:
    /// everything in `main`, two tables joined by a foreign key, one
    /// index, one view, and no `functions` / `enums` keys at all.
    pub(crate) const SQLITE_SCHEMA_JSON: &str =
        include_str!("../tests/fixtures/sqlite_schema.json");

    pub(crate) fn sqlite_schema() -> Schema {
        serde_json::from_str(SQLITE_SCHEMA_JSON).expect("sqlite fixture parses")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sqlite_schema_fixture_decodes_without_functions_or_enums() {
        assert!(!fixtures::SQLITE_SCHEMA_JSON.contains("\"functions\""));
        assert!(!fixtures::SQLITE_SCHEMA_JSON.contains("\"enums\""));
        let s = fixtures::sqlite_schema();
        assert_eq!(s.dialect, "sqlite");
        assert_eq!(s.tables.len(), 2);
        assert_eq!(s.views.len(), 1);
        assert!(s.functions.is_empty());
        assert!(s.enums.is_empty());
        assert_eq!(s.namespaces(), vec!["main"]);
        assert_eq!(s.default_namespace(), "main");
    }

    #[test]
    fn null_collections_decode_as_empty() {
        let s: Schema = serde_json::from_str(
            r#"{"version":1,"dialect":"sqlite","tables":null,"views":null,
                "functions":null,"enums":null,"foreign_keys":null}"#,
        )
        .expect("null collections decode");
        assert!(s.tables.is_empty());
        assert!(s.views.is_empty());
        assert!(s.functions.is_empty());
        assert!(s.enums.is_empty());
        assert!(s.foreign_keys.is_empty());
    }

    fn doc(dialect: &str, table_schemas: &[&str]) -> Schema {
        let tables: Vec<String> = table_schemas
            .iter()
            .enumerate()
            .map(|(i, ns)| format!(r#"{{"schema":"{ns}","name":"t{i}","columns":[]}}"#))
            .collect();
        serde_json::from_str(&format!(
            r#"{{"version":1,"dialect":"{dialect}","tables":[{}]}}"#,
            tables.join(",")
        ))
        .unwrap()
    }

    #[test]
    fn default_namespace_prefers_public_when_present() {
        assert_eq!(
            doc("postgres", &["audit", "public"]).default_namespace(),
            "public"
        );
    }

    #[test]
    fn default_namespace_uses_the_only_namespace() {
        assert_eq!(doc("sqlite", &["main", "main"]).default_namespace(), "main");
        assert_eq!(doc("postgres", &["app"]).default_namespace(), "app");
    }

    #[test]
    fn default_namespace_without_names_falls_back_to_dialect() {
        assert_eq!(doc("sqlite", &[""]).default_namespace(), "main");
        assert_eq!(doc("postgres", &[""]).default_namespace(), "public");
        assert_eq!(doc("sqlite", &[]).default_namespace(), "main");
    }
}
