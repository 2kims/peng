//! Generate Graphviz DOT source from a [`Schema`].
//!
//! Each table becomes a fixed-size node sized to fit its column list
//! as we'll render it (table name + a row per column). Graphviz uses
//! those sizes to compute non-overlapping positions, then our renderer
//! paints the actual multi-row card at the assigned cell rect.
//!
//! Views / functions / enums are intentionally omitted from the
//! diagram — the value here is *relationships*, and bundling helper
//! objects into the layout obscures the table graph.

use crate::wire::{Schema, Table};

/// Level of detail for a diagram. Each level produces differently-sized
/// nodes, giving Graphviz different layouts to choose from. The user
/// "zooms" by switching levels via `+`/`-`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash)]
pub enum DetailLevel {
    /// Most zoomed out. One-row pill per table: `[ users ]`. Lets
    /// large schemas (20+ tables) fit on a normal terminal at once.
    Pill,
    /// Mid-zoom. Three-row card: header + column count + bottom.
    Medium,
    /// Most zoomed in. Current default: full card with every column,
    /// PK / NN / DEF flags, and types.
    Full,
}

impl DetailLevel {
    /// All levels, in zoom-out → zoom-in order.
    pub const ALL: [DetailLevel; 3] = [DetailLevel::Pill, DetailLevel::Medium, DetailLevel::Full];

    /// One level more zoomed in, if any.
    pub fn zoom_in(self) -> Option<DetailLevel> {
        match self {
            DetailLevel::Pill => Some(DetailLevel::Medium),
            DetailLevel::Medium => Some(DetailLevel::Full),
            DetailLevel::Full => None,
        }
    }

    /// One level more zoomed out, if any.
    pub fn zoom_out(self) -> Option<DetailLevel> {
        match self {
            DetailLevel::Full => Some(DetailLevel::Medium),
            DetailLevel::Medium => Some(DetailLevel::Pill),
            DetailLevel::Pill => None,
        }
    }
}

/// Build DOT source for the given schema at the requested detail level.
/// Node sizes scale by level so Graphviz lays out non-overlapping
/// rectangles of the size we'll actually paint.
pub fn build_dot_at_level(schema: &Schema, level: DetailLevel) -> String {
    let mut out = String::new();
    out.push_str("digraph schema {\n");
    // rankdir=LR matches terminal aspect ratio. nodesep + ranksep
    // give breathing room so edges aren't running through adjacent
    // boxes — important once boxes are large.
    out.push_str("  rankdir=LR;\n");
    out.push_str("  nodesep=0.6;\n");
    out.push_str("  ranksep=1.2;\n");
    out.push_str("  splines=true;\n");
    out.push_str("  node [shape=box, fixedsize=true, fontname=\"monospace\", fontsize=10];\n");
    out.push_str("  edge [fontname=\"monospace\", fontsize=8];\n");

    for t in &schema.tables {
        let id = t.qualified();
        let (w, h) = node_size_inches_at_level(t, level);
        out.push_str("  ");
        write_quoted(&mut out, &id);
        out.push_str(&format!(" [label=\"\", width={w:.2}, height={h:.2}];\n"));
    }

    for fk in &schema.foreign_keys {
        out.push_str("  ");
        write_quoted(&mut out, &fk.from_table);
        out.push_str(" -> ");
        write_quoted(&mut out, &fk.to_table);
        out.push_str(";\n");
    }

    out.push_str("}\n");
    out
}

/// Compute the box size in inches at the given detail level. The
/// renderer paints at the matching cell size (see node_cell_size_at_level)
/// so layout reservations match what gets drawn.
fn node_size_inches_at_level(t: &Table, level: DetailLevel) -> (f64, f64) {
    let cells = node_cell_size_at_level(t, level);
    (cells.0 as f64 / 10.0, cells.1 as f64 / 5.0)
}

/// Cell size of a card at the given level. Kept in sync with the
/// renderer's painting logic in diagram/render.rs — change one, change
/// the other.
fn node_cell_size_at_level(t: &Table, level: DetailLevel) -> (u16, u16) {
    match level {
        DetailLevel::Pill => {
            // `[ users ]` — 4 chars padding + name. Always 1 row tall.
            let width = (t.name.chars().count() as u16 + 4).max(8);
            (width, 1)
        }
        DetailLevel::Medium => {
            // 3 rows: header + content (column count) + bottom.
            let summary = format!("{} col(s)", t.columns.len());
            let header_w = t.name.chars().count() as u16 + 4;
            let summary_w = summary.chars().count() as u16 + 4;
            let width = header_w.max(summary_w).max(14);
            (width, 3)
        }
        DetailLevel::Full => {
            // Full card: header + per-column rows + bottom border.
            let header_w = t.name.chars().count() as u16 + 4;
            let col_w = t
                .columns
                .iter()
                .map(column_display_width)
                .max()
                .unwrap_or(8);
            let width = header_w.max(col_w + 4).max(20);
            let rows_for_cols = t.columns.len().max(1) as u16;
            let height = 2 + rows_for_cols;
            (width, height)
        }
    }
}

/// How wide a column's "name  type  flags" rendering is in cells.
fn column_display_width(c: &crate::wire::Column) -> u16 {
    let name = c.name.chars().count();
    let typ = c.typ.chars().count();
    let flags = (if !c.nullable { 3 } else { 0 }) // "NN "
              + (if c.is_pk { 3 } else { 0 }) // "PK "
              + (if !c.default.is_empty() { 4 } else { 0 }); // "DEF "
                                                             // name + 2 spaces + typ + 1 space + flags
    (name + 2 + typ + 1 + flags) as u16
}

/// Write `s` to `out` as a DOT-quoted string (wraps in "" and escapes
/// embedded quotes + backslashes). Schema identifiers in Postgres can
/// contain almost anything when delimited with double-quotes, so we
/// don't trust them to be plain word chars.
fn write_quoted(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            _ => out.push(c),
        }
    }
    out.push('"');
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::wire::Schema;

    fn sample() -> Schema {
        serde_json::from_str(
            r#"{
            "version": 1, "dialect": "postgres",
            "tables": [
                {"schema":"public","name":"users","columns":[]},
                {"schema":"public","name":"orders","columns":[]}
            ],
            "foreign_keys": [
                {"name":"fk1","from_table":"public.orders","from_columns":["user_id"],
                 "to_table":"public.users","to_columns":["id"]}
            ]
        }"#,
        )
        .unwrap()
    }

    #[test]
    fn emits_nodes_and_edges() {
        let dot = build_dot_at_level(&sample(), DetailLevel::Full);
        assert!(dot.contains("\"public.users\""));
        assert!(dot.contains("\"public.orders\""));
        assert!(dot.contains("\"public.orders\" -> \"public.users\""));
        // Each node must declare width + height for fixed-size layout.
        assert!(dot.contains("width="));
        assert!(dot.contains("height="));
    }

    #[test]
    fn handles_empty_schema() {
        let empty: Schema =
            serde_json::from_str(r#"{"version":1,"dialect":"postgres","tables":[]}"#).unwrap();
        let dot = build_dot_at_level(&empty, DetailLevel::Full);
        // Must be syntactically valid: a digraph with no nodes / edges.
        assert!(dot.contains("digraph schema {"));
        assert!(dot.contains("}"));
    }

    #[test]
    fn escapes_quotes_in_identifiers() {
        let s: Schema = serde_json::from_str(
            r#"{"version":1,"dialect":"postgres",
                "tables":[{"schema":"weird","name":"with\"quote","columns":[]}]}"#,
        )
        .unwrap();
        let dot = build_dot_at_level(&s, DetailLevel::Full);
        // The embedded quote must be backslash-escaped, NOT raw.
        assert!(dot.contains(r#""weird.with\"quote""#));
    }

    #[test]
    fn node_cell_size_scales_with_columns() {
        let small: Table = serde_json::from_str(
            r#"{"schema":"public","name":"a","columns":[{"name":"id","type":"int","nullable":false}]}"#
        ).unwrap();
        let big: Table = serde_json::from_str(
            r#"{"schema":"public","name":"a","columns":[
                {"name":"id","type":"int","nullable":false},
                {"name":"two","type":"int","nullable":false},
                {"name":"three","type":"int","nullable":false},
                {"name":"four","type":"int","nullable":false}
            ]}"#,
        )
        .unwrap();
        let (_, h_small) = node_cell_size_at_level(&small, DetailLevel::Full);
        let (_, h_big) = node_cell_size_at_level(&big, DetailLevel::Full);
        assert!(h_big > h_small);
    }

    #[test]
    fn sqlite_schema_dot_input_includes_both_tables_and_edge() {
        let schema = crate::wire::fixtures::sqlite_schema();
        for level in DetailLevel::ALL {
            let dot = build_dot_at_level(&schema, level);
            assert!(dot.contains("\"main.authors\" [label="), "{level:?}: {dot}");
            assert!(dot.contains("\"main.books\" [label="), "{level:?}: {dot}");
            assert!(
                dot.contains("\"main.books\" -> \"main.authors\";"),
                "{level:?}: {dot}"
            );
            // Views are not diagram nodes; no namespace is invented.
            assert!(!dot.contains("book_titles"));
            assert!(!dot.contains("public"));
            assert_eq!(dot.matches(" -> ").count(), 1);
        }
    }
}
