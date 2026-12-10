//! Materialize a [`Schema`] into a flat list of [`TreeNode`]s.
//!
//! We build a parent/child graph once at startup. The visible set is
//! derived from this graph on every expansion toggle by walking from
//! depth-0 nodes downward and stopping at collapsed branches (see
//! [`App::recompute_visible`]).

use crate::wire::Schema;

#[derive(Debug, Clone)]
pub enum NodeKind {
    /// A schema namespace (`public` on Postgres, `main` on SQLite).
    /// Acts as a top-level group; one per distinct namespace in the
    /// wire data.
    SchemaGroup {
        name: String,
    },
    /// Under a SchemaGroup: a header for a collection (Tables, Views, ...).
    /// Stores its own count so the header line can render "Tables (5)".
    Category {
        label: String,
        count: usize,
    },
    /// Leaf nodes — each points back to an entry in the parsed Schema.
    Table {
        idx: usize,
    },
    View {
        idx: usize,
    },
    Function {
        idx: usize,
    },
    Enum {
        idx: usize,
    },
}

#[derive(Debug, Clone)]
pub struct TreeNode {
    pub kind: NodeKind,
    pub depth: u16,
    pub expanded: bool,
    pub children: Vec<usize>,
    /// Index of this node's parent, or None for top-level nodes.
    /// Lets search auto-expand the ancestor chain to reveal a match
    /// without an O(n²) parent lookup.
    pub parent: Option<usize>,
}

impl TreeNode {
    /// The text used for substring matching during search. Categories
    /// return None (they're structural headers, not search targets).
    pub fn search_label(&self, schema: &crate::wire::Schema) -> Option<String> {
        match &self.kind {
            NodeKind::SchemaGroup { name } => Some(name.clone()),
            NodeKind::Category { .. } => None,
            NodeKind::Table { idx } => Some(schema.tables[*idx].name.clone()),
            NodeKind::View { idx } => Some(schema.views[*idx].name.clone()),
            NodeKind::Function { idx } => Some(schema.functions[*idx].label()),
            NodeKind::Enum { idx } => Some(schema.enums[*idx].name.clone()),
        }
    }
}

pub struct TreeBuilder;

/// Index lists per schema namespace for each entity kind.
#[derive(Default)]
struct Buckets {
    tables: Vec<usize>,
    views: Vec<usize>,
    functions: Vec<usize>,
    enums: Vec<usize>,
}

/// The group an entity is listed under: its own namespace, or the
/// document's default namespace when the wire field is empty.
fn nsname<'a>(s: &'a str, default_ns: &'a str) -> &'a str {
    if s.is_empty() {
        default_ns
    } else {
        s
    }
}

impl TreeBuilder {
    pub fn build(schema: &Schema) -> Vec<TreeNode> {
        let default_ns = schema.default_namespace();
        let default_ns = default_ns.as_str();
        // Group every entity by its schema namespace. Preserves wire
        // order within each kind. We use a Vec-of-(name, Buckets) and
        // not a HashMap so iteration order matches the order the
        // engine returned (which is already alphabetical via ORDER BY).
        let mut by_schema: Vec<(String, Buckets)> = Vec::new();
        let bucket = |by: &mut Vec<(String, Buckets)>, ns: &str| -> usize {
            if let Some(pos) = by.iter().position(|(n, _)| n == ns) {
                pos
            } else {
                by.push((ns.to_string(), Buckets::default()));
                by.len() - 1
            }
        };
        for (i, t) in schema.tables.iter().enumerate() {
            let pos = bucket(&mut by_schema, nsname(&t.schema, default_ns));
            by_schema[pos].1.tables.push(i);
        }
        for (i, v) in schema.views.iter().enumerate() {
            let pos = bucket(&mut by_schema, nsname(&v.schema, default_ns));
            by_schema[pos].1.views.push(i);
        }
        for (i, f) in schema.functions.iter().enumerate() {
            let pos = bucket(&mut by_schema, nsname(&f.schema, default_ns));
            by_schema[pos].1.functions.push(i);
        }
        for (i, e) in schema.enums.iter().enumerate() {
            let pos = bucket(&mut by_schema, nsname(&e.schema, default_ns));
            by_schema[pos].1.enums.push(i);
        }

        let mut nodes: Vec<TreeNode> = Vec::new();
        for (schema_name, buckets) in by_schema {
            let group_id = nodes.len();
            nodes.push(TreeNode {
                kind: NodeKind::SchemaGroup { name: schema_name },
                depth: 0,
                // Expanded by default so small schemas just show up.
                expanded: true,
                children: Vec::new(),
                parent: None,
            });

            // One category per non-empty kind. Empty kinds are skipped
            // so a schema that only has tables doesn't show three
            // useless "(0)" rows.
            push_category(&mut nodes, group_id, "Tables", &buckets.tables, |idx| {
                NodeKind::Table { idx }
            });
            push_category(&mut nodes, group_id, "Views", &buckets.views, |idx| {
                NodeKind::View { idx }
            });
            push_category(
                &mut nodes,
                group_id,
                "Functions",
                &buckets.functions,
                |idx| NodeKind::Function { idx },
            );
            push_category(&mut nodes, group_id, "Enums", &buckets.enums, |idx| {
                NodeKind::Enum { idx }
            });
        }

        nodes
    }
}

fn push_category(
    nodes: &mut Vec<TreeNode>,
    parent: usize,
    label: &str,
    idxs: &[usize],
    make_leaf: impl Fn(usize) -> NodeKind,
) {
    if idxs.is_empty() {
        return;
    }
    let cat_id = nodes.len();
    nodes.push(TreeNode {
        kind: NodeKind::Category {
            label: label.into(),
            count: idxs.len(),
        },
        depth: 1,
        // Tables expanded by default (most-clicked); the others start
        // collapsed to keep the tree scannable on big schemas.
        expanded: label == "Tables",
        children: Vec::new(),
        parent: Some(parent),
    });
    nodes[parent].children.push(cat_id);
    for &i in idxs {
        let leaf_id = nodes.len();
        nodes.push(TreeNode {
            kind: make_leaf(i),
            depth: 2,
            expanded: false,
            children: Vec::new(),
            parent: Some(cat_id),
        });
        nodes[cat_id].children.push(leaf_id);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::wire::fixtures::sqlite_schema;

    fn group_name(n: &TreeNode) -> Option<&str> {
        match &n.kind {
            NodeKind::SchemaGroup { name } => Some(name.as_str()),
            _ => None,
        }
    }

    fn category(n: &TreeNode) -> Option<(&str, usize)> {
        match &n.kind {
            NodeKind::Category { label, count } => Some((label.as_str(), *count)),
            _ => None,
        }
    }

    #[test]
    fn sqlite_schema_tree_lists_tables_under_main() {
        let schema = sqlite_schema();
        let nodes = TreeBuilder::build(&schema);

        // Exactly one top-level group, named after the document's only
        // namespace: "main", never "public".
        let groups: Vec<usize> = (0..nodes.len()).filter(|&i| nodes[i].depth == 0).collect();
        assert_eq!(groups.len(), 1, "one schema group");
        let main = groups[0];
        assert_eq!(group_name(&nodes[main]), Some("main"));
        assert!(nodes.iter().all(|n| group_name(n) != Some("public")));

        // Categories under main: Tables (2) and Views (1). No empty
        // Functions / Enums headers.
        let cats: Vec<(&str, usize)> = nodes[main]
            .children
            .iter()
            .map(|&c| category(&nodes[c]).expect("child of group is a category"))
            .collect();
        assert_eq!(cats, vec![("Tables", 2), ("Views", 1)]);

        // The Tables category holds both tables, each pointing back at
        // a table whose schema is "main".
        let tables_cat = nodes[main].children[0];
        let table_names: Vec<String> = nodes[tables_cat]
            .children
            .iter()
            .map(|&c| match nodes[c].kind {
                NodeKind::Table { idx } => {
                    assert_eq!(schema.tables[idx].schema, "main");
                    assert_eq!(nodes[c].parent, Some(tables_cat));
                    schema.tables[idx].name.clone()
                }
                ref k => panic!("expected table leaf, got {k:?}"),
            })
            .collect();
        assert_eq!(table_names, vec!["authors", "books"]);
        assert_eq!(nodes[tables_cat].parent, Some(main));
    }

    #[test]
    fn sqlite_schema_empty_namespace_groups_under_document_default() {
        // Same SQLite document, but the introspector left one table's
        // schema blank: it must join "main", not a phantom "public".
        let mut schema = sqlite_schema();
        schema.tables[1].schema.clear();
        let nodes = TreeBuilder::build(&schema);
        let groups: Vec<&str> = nodes.iter().filter_map(group_name).collect();
        assert_eq!(groups, vec!["main"]);
        let tables_cat = nodes
            .iter()
            .find(|n| matches!(category(n), Some(("Tables", _))))
            .expect("tables category");
        assert_eq!(category(tables_cat), Some(("Tables", 2)));
    }

    #[test]
    fn postgres_empty_namespace_still_groups_under_public() {
        let schema: Schema = serde_json::from_str(
            r#"{"version":1,"dialect":"postgres","tables":[
                {"schema":"public","name":"a","columns":[]},
                {"schema":"","name":"b","columns":[]},
                {"schema":"audit","name":"c","columns":[]}]}"#,
        )
        .unwrap();
        let nodes = TreeBuilder::build(&schema);
        let groups: Vec<&str> = nodes.iter().filter_map(group_name).collect();
        assert_eq!(groups, vec!["public", "audit"]);
        let public_tables = nodes[0].children[0];
        assert_eq!(category(&nodes[public_tables]), Some(("Tables", 2)));
    }

    #[test]
    fn schema_with_no_objects_builds_empty_tree() {
        let schema: Schema =
            serde_json::from_str(r#"{"version":1,"dialect":"sqlite","tables":null}"#).unwrap();
        assert!(TreeBuilder::build(&schema).is_empty());
    }
}
