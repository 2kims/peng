//! Compute a structural diff between two [`Schema`] models.
//!
//! Used by the diagram-diff mode of viz's diff modal: the renderer
//! colors table cards by [`ChangeKind`], and the per-table drawer
//! reads the per-column / per-index / per-FK breakdown.
//!
//! The comparison is name-based — tables match by `schema.name`,
//! columns by `name`, indexes by `name`, FKs by `name`. Renames look
//! like remove+add (consistent with how SQL migrations realize them);
//! that's a deliberate choice, not a TODO.
//!
//! Several fields and methods are populated unconditionally for the
//! Phase 4c drawer but aren't read by Phase 4b's diagram-only render.
//! Allow dead_code at the module level so CI's `-D warnings` doesn't
//! flag them.
#![allow(dead_code)]

use crate::wire::{Column, ForeignKey, Index, Schema, Table};
use std::collections::HashMap;

/// Whole-schema delta between two [`Schema`] models. Empty `Vec`s mean
/// no change in that category.
#[derive(Debug, Clone, Default)]
pub struct SchemaDiff {
    pub tables: Vec<TableChange>,
    pub foreign_keys: Vec<FkChange>,
}

/// One table's diff entry. `Added` and `Removed` carry the whole
/// table; `Modified` carries the per-column / per-index breakdown the
/// drawer renders.
///
/// `large_enum_variant`: the Modified case naturally dominates because
/// it carries before+after Tables plus the per-column delta lists.
/// We're not boxing because the vec is read in a tight loop by the
/// renderer and the indirection would cost more than the size delta.
#[allow(clippy::large_enum_variant)]
#[derive(Debug, Clone)]
pub enum TableChange {
    Added(Table),
    Removed(Table),
    Modified(ModifiedTable),
}

/// The change kind without the table payload. Used by the diagram
/// renderer to pick a color without cloning the full Table.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ChangeKind {
    Added,
    Removed,
    Modified,
}

#[derive(Debug, Clone)]
pub struct ModifiedTable {
    pub qualified: String,
    pub before: Table,
    pub after: Table,
    pub added_columns: Vec<Column>,
    pub removed_columns: Vec<Column>,
    /// `(before, after)` pairs where the column kept its name but its
    /// type, nullability, default, or PK status changed.
    pub retyped_columns: Vec<(Column, Column)>,
    pub added_indexes: Vec<Index>,
    pub removed_indexes: Vec<Index>,
    /// True when the primary-key column set changed.
    pub pk_changed: bool,
}

#[derive(Debug, Clone)]
pub enum FkChange {
    Added(ForeignKey),
    Removed(ForeignKey),
}

impl TableChange {
    pub fn kind(&self) -> ChangeKind {
        match self {
            TableChange::Added(_) => ChangeKind::Added,
            TableChange::Removed(_) => ChangeKind::Removed,
            TableChange::Modified(_) => ChangeKind::Modified,
        }
    }

    /// `schema.name` used to look up the table in the projected (after)
    /// schema. For `Removed` this is the before-schema's qualified name.
    pub fn qualified(&self) -> String {
        match self {
            TableChange::Added(t) | TableChange::Removed(t) => t.qualified(),
            TableChange::Modified(m) => m.qualified.clone(),
        }
    }
}

/// Compute the structural diff between two schemas.
pub fn compute(before: &Schema, after: &Schema) -> SchemaDiff {
    let mut diff = SchemaDiff::default();

    let before_tables: HashMap<String, &Table> =
        before.tables.iter().map(|t| (t.qualified(), t)).collect();
    let after_tables: HashMap<String, &Table> =
        after.tables.iter().map(|t| (t.qualified(), t)).collect();

    // Walk after first so added tables appear in the natural visual
    // order (renderer iterates after.tables; an Added there is the
    // common case and the cursor lands on it first).
    for t in &after.tables {
        let q = t.qualified();
        if let Some(b) = before_tables.get(&q) {
            if let Some(m) = compare_table(b, t) {
                diff.tables.push(TableChange::Modified(m));
            }
            // Unchanged tables produce no entry.
        } else {
            diff.tables.push(TableChange::Added(t.clone()));
        }
    }
    for t in &before.tables {
        let q = t.qualified();
        if !after_tables.contains_key(&q) {
            diff.tables.push(TableChange::Removed(t.clone()));
        }
    }

    // FKs match by name. Renamed FKs look like remove+add; we accept
    // that — same model as table renames.
    let before_fks: HashMap<&str, &ForeignKey> = before
        .foreign_keys
        .iter()
        .map(|f| (f.name.as_str(), f))
        .collect();
    let after_fks: HashMap<&str, &ForeignKey> = after
        .foreign_keys
        .iter()
        .map(|f| (f.name.as_str(), f))
        .collect();
    for f in &after.foreign_keys {
        if !before_fks.contains_key(f.name.as_str()) {
            diff.foreign_keys.push(FkChange::Added(f.clone()));
        }
    }
    for f in &before.foreign_keys {
        if !after_fks.contains_key(f.name.as_str()) {
            diff.foreign_keys.push(FkChange::Removed(f.clone()));
        }
    }

    diff
}

/// `Some(m)` if the two tables differ in columns, indexes, or PK.
/// `None` when they're structurally identical (renderer can skip).
fn compare_table(before: &Table, after: &Table) -> Option<ModifiedTable> {
    let before_cols: HashMap<&str, &Column> = before
        .columns
        .iter()
        .map(|c| (c.name.as_str(), c))
        .collect();
    let after_cols: HashMap<&str, &Column> =
        after.columns.iter().map(|c| (c.name.as_str(), c)).collect();

    let mut added_columns = Vec::new();
    let mut removed_columns = Vec::new();
    let mut retyped_columns = Vec::new();

    for c in &after.columns {
        match before_cols.get(c.name.as_str()) {
            None => added_columns.push(c.clone()),
            Some(b) if !column_equal(b, c) => retyped_columns.push(((*b).clone(), c.clone())),
            Some(_) => {}
        }
    }
    for c in &before.columns {
        if !after_cols.contains_key(c.name.as_str()) {
            removed_columns.push(c.clone());
        }
    }

    let before_idx: HashMap<&str, &Index> = before
        .indexes
        .iter()
        .map(|i| (i.name.as_str(), i))
        .collect();
    let after_idx: HashMap<&str, &Index> =
        after.indexes.iter().map(|i| (i.name.as_str(), i)).collect();
    let mut added_indexes = Vec::new();
    let mut removed_indexes = Vec::new();
    for i in &after.indexes {
        if !before_idx.contains_key(i.name.as_str()) {
            added_indexes.push(i.clone());
        }
    }
    for i in &before.indexes {
        if !after_idx.contains_key(i.name.as_str()) {
            removed_indexes.push(i.clone());
        }
    }

    let pk_changed = before.primary_key != after.primary_key;

    if added_columns.is_empty()
        && removed_columns.is_empty()
        && retyped_columns.is_empty()
        && added_indexes.is_empty()
        && removed_indexes.is_empty()
        && !pk_changed
    {
        return None;
    }

    Some(ModifiedTable {
        qualified: after.qualified(),
        before: before.clone(),
        after: after.clone(),
        added_columns,
        removed_columns,
        retyped_columns,
        added_indexes,
        removed_indexes,
        pk_changed,
    })
}

/// Column equality for diff purposes. Comments are ignored (rename-only
/// churn pollutes the diff). PK status comes from the per-table
/// `primary_key` array, but we also pick it up here so a column whose
/// PK status changes shows as retyped.
fn column_equal(a: &Column, b: &Column) -> bool {
    a.typ == b.typ && a.nullable == b.nullable && a.default == b.default && a.is_pk == b.is_pk
}

impl SchemaDiff {
    /// Returns `true` when neither tables nor FKs have any change.
    pub fn is_empty(&self) -> bool {
        self.tables.is_empty() && self.foreign_keys.is_empty()
    }

    /// Look up a table's change kind by qualified name. Used by the
    /// diagram renderer to pick a color per card. None means
    /// "unchanged."
    pub fn table_kind(&self, qualified: &str) -> Option<ChangeKind> {
        self.tables
            .iter()
            .find(|c| c.qualified() == qualified)
            .map(|c| c.kind())
    }

    /// Borrow the [`ModifiedTable`] for the given qualified name, if
    /// any. Used by the per-table drawer.
    pub fn modified_for(&self, qualified: &str) -> Option<&ModifiedTable> {
        self.tables.iter().find_map(|c| match c {
            TableChange::Modified(m) if m.qualified == qualified => Some(m),
            _ => None,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::wire::{Column, Schema, Table};

    fn mk_schema(tables: Vec<Table>) -> Schema {
        Schema {
            version: 1,
            dialect: "postgres".into(),
            tables,
            views: vec![],
            functions: vec![],
            enums: vec![],
            foreign_keys: vec![],
        }
    }

    fn mk_table(name: &str, cols: Vec<Column>) -> Table {
        Table {
            schema: "public".into(),
            name: name.into(),
            columns: cols,
            primary_key: vec![],
            indexes: vec![],
            comment: String::new(),
        }
    }

    fn mk_col(name: &str, typ: &str) -> Column {
        Column {
            name: name.into(),
            typ: typ.into(),
            nullable: true,
            default: String::new(),
            is_pk: false,
            comment: String::new(),
        }
    }

    #[test]
    fn added_table_appears_in_diff() {
        let before = mk_schema(vec![]);
        let after = mk_schema(vec![mk_table("users", vec![mk_col("id", "int")])]);
        let d = compute(&before, &after);
        assert_eq!(d.tables.len(), 1);
        assert_eq!(d.tables[0].kind(), ChangeKind::Added);
        assert_eq!(d.table_kind("public.users"), Some(ChangeKind::Added));
    }

    #[test]
    fn removed_table_appears_in_diff() {
        let before = mk_schema(vec![mk_table("users", vec![mk_col("id", "int")])]);
        let after = mk_schema(vec![]);
        let d = compute(&before, &after);
        assert_eq!(d.tables.len(), 1);
        assert_eq!(d.tables[0].kind(), ChangeKind::Removed);
    }

    #[test]
    fn modified_table_with_added_column() {
        let before = mk_schema(vec![mk_table("users", vec![mk_col("id", "int")])]);
        let after = mk_schema(vec![mk_table(
            "users",
            vec![mk_col("id", "int"), mk_col("email", "text")],
        )]);
        let d = compute(&before, &after);
        let m = d.modified_for("public.users").expect("modified");
        assert_eq!(m.added_columns.len(), 1);
        assert_eq!(m.added_columns[0].name, "email");
        assert!(m.removed_columns.is_empty());
    }

    #[test]
    fn retyped_column_is_picked_up() {
        let before = mk_schema(vec![mk_table("users", vec![mk_col("id", "int")])]);
        let after = mk_schema(vec![mk_table("users", vec![mk_col("id", "bigint")])]);
        let d = compute(&before, &after);
        let m = d.modified_for("public.users").expect("modified");
        assert_eq!(m.retyped_columns.len(), 1);
        assert_eq!(m.retyped_columns[0].0.typ, "int");
        assert_eq!(m.retyped_columns[0].1.typ, "bigint");
    }

    #[test]
    fn unchanged_table_produces_no_entry() {
        let before = mk_schema(vec![mk_table("users", vec![mk_col("id", "int")])]);
        let after = before.clone();
        let d = compute(&before, &after);
        assert!(d.tables.is_empty());
        assert!(d.is_empty());
    }
}
