// Node.name and Edge.from/to are part of the parsed wire shape but
// the diagram renderer only consumes positions + polylines. Tests
// exercise the named fields. Suppress the noise so we can ship the
// full shape without dropping fields the renderer doesn't (yet) use.
#![allow(dead_code)]

//! Shell out to `dot -Tplain` and parse the layout.
//!
//! The plain format is documented at
//! <https://graphviz.org/docs/outputs/plain/>. Roughly:
//!
//! ```text
//! graph SCALE WIDTH HEIGHT
//! node NAME X Y W H LABEL STYLE SHAPE COLOR FILLCOLOR
//! edge TAIL HEAD N X1 Y1 ... XN YN [LABEL XL YL] STYLE COLOR
//! stop
//! ```
//!
//! All quoted tokens use double-quotes, with backslash escapes. We
//! split lines into tokens ourselves rather than using a CSV crate
//! because the format is small and dropping a dep is cheap.
//!
//! Graphviz coordinates: Y grows UPWARD, origin bottom-left. The
//! render layer flips Y when projecting onto ratatui's canvas (which
//! conveniently uses the same convention by default, so no flip is
//! actually needed at render time — included here as a reminder).

use std::io::Write;
use std::path::PathBuf;
use std::process::{Command, Stdio};

/// Find the `dot` binary to run. Prefers a `dot` (or `dot.exe`) sitting
/// in the same directory as the peng-tui executable — that's where
/// release archives bundle a statically-linked Graphviz so users don't
/// need to install one separately. Falls back to bare `"dot"`, which
/// `Command::new` will resolve via PATH (and turn into DotNotFound if
/// nothing's there).
fn locate_dot() -> PathBuf {
    if let Some(candidate) = dot_from_peng_dot(std::env::var_os("PENG_DOT")) {
        return candidate;
    }
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            let candidate = dir.join(if cfg!(windows) { "dot.exe" } else { "dot" });
            if candidate.is_file() {
                return candidate;
            }
        }
    }
    PathBuf::from("dot")
}

fn dot_from_peng_dot(path: Option<std::ffi::OsString>) -> Option<PathBuf> {
    let candidate = PathBuf::from(path?);
    if candidate.is_file() {
        Some(candidate)
    } else {
        None
    }
}

#[derive(Debug, Clone)]
pub struct Layout {
    pub width: f64,
    pub height: f64,
    pub nodes: Vec<Node>,
    pub edges: Vec<Edge>,
}

#[derive(Debug, Clone)]
pub struct Node {
    pub name: String,
    /// Center coordinates (Graphviz convention).
    pub x: f64,
    pub y: f64,
    pub w: f64,
    pub h: f64,
    pub label: String,
}

#[derive(Debug, Clone)]
pub struct Edge {
    pub from: String,
    pub to: String,
    /// Polyline points along the edge, head -> tail in Graphviz order.
    pub points: Vec<(f64, f64)>,
}

#[derive(Debug)]
pub enum LayoutError {
    /// `dot` not found on PATH. Surface this as a "install graphviz"
    /// hint rather than a generic error.
    DotNotFound,
    /// `dot` ran but failed (non-zero exit). Captured stderr inside.
    DotFailed(String),
    /// I/O error talking to the dot subprocess.
    Io(String),
    /// The plain-format output couldn't be parsed.
    Parse(String),
}

impl std::fmt::Display for LayoutError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::DotNotFound => write!(f, "graphviz (dot) not found on PATH"),
            Self::DotFailed(s) => write!(f, "dot failed: {s}"),
            Self::Io(s) => write!(f, "dot i/o error: {s}"),
            Self::Parse(s) => write!(f, "dot output parse error: {s}"),
        }
    }
}

/// Run `dot -Tplain` against `dot_source` and parse the result.
pub fn compute_layout(dot_source: &str) -> Result<Layout, LayoutError> {
    let dot_path = locate_dot();
    let mut child = Command::new(&dot_path)
        .arg("-Tplain")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .map_err(|e| {
            if e.kind() == std::io::ErrorKind::NotFound {
                LayoutError::DotNotFound
            } else {
                LayoutError::Io(e.to_string())
            }
        })?;
    {
        let stdin = child
            .stdin
            .as_mut()
            .ok_or_else(|| LayoutError::Io("dot stdin not piped".into()))?;
        stdin
            .write_all(dot_source.as_bytes())
            .map_err(|e| LayoutError::Io(e.to_string()))?;
    }
    let output = child
        .wait_with_output()
        .map_err(|e| LayoutError::Io(e.to_string()))?;
    if !output.status.success() {
        return Err(LayoutError::DotFailed(
            String::from_utf8_lossy(&output.stderr).into_owned(),
        ));
    }
    parse_plain(&String::from_utf8_lossy(&output.stdout))
}

fn parse_plain(input: &str) -> Result<Layout, LayoutError> {
    let mut layout = Layout {
        width: 0.0,
        height: 0.0,
        nodes: Vec::new(),
        edges: Vec::new(),
    };
    for line in input.lines() {
        let line = line.trim();
        if line.is_empty() {
            continue;
        }
        let tokens = split_tokens(line);
        let head = tokens.first().map(String::as_str);
        match head {
            Some("graph") => {
                // graph SCALE WIDTH HEIGHT
                let scale: f64 = parse_at(&tokens, 1, line)?;
                let w: f64 = parse_at(&tokens, 2, line)?;
                let h: f64 = parse_at(&tokens, 3, line)?;
                // Multiply by scale to get layout coords in DPI-aware units
                // matching node positions (which are already in scaled space).
                layout.width = w * scale;
                layout.height = h * scale;
            }
            Some("node") => {
                // node NAME X Y W H LABEL STYLE SHAPE COLOR FILLCOLOR
                if tokens.len() < 7 {
                    return Err(LayoutError::Parse(format!("short node line: {line}")));
                }
                layout.nodes.push(Node {
                    name: tokens[1].clone(),
                    x: parse_at::<f64>(&tokens, 2, line)?,
                    y: parse_at::<f64>(&tokens, 3, line)?,
                    w: parse_at::<f64>(&tokens, 4, line)?,
                    h: parse_at::<f64>(&tokens, 5, line)?,
                    label: tokens[6].clone(),
                });
            }
            Some("edge") => {
                // edge TAIL HEAD N X1 Y1 ... XN YN [LABEL XL YL] STYLE COLOR
                if tokens.len() < 4 {
                    return Err(LayoutError::Parse(format!("short edge line: {line}")));
                }
                let n: usize = parse_at(&tokens, 3, line)?;
                let mut points = Vec::with_capacity(n);
                let start = 4;
                if tokens.len() < start + 2 * n {
                    return Err(LayoutError::Parse(format!(
                        "edge claims {n} points but line is too short: {line}"
                    )));
                }
                for i in 0..n {
                    let x: f64 = parse_at(&tokens, start + 2 * i, line)?;
                    let y: f64 = parse_at(&tokens, start + 2 * i + 1, line)?;
                    points.push((x, y));
                }
                layout.edges.push(Edge {
                    from: tokens[1].clone(),
                    to: tokens[2].clone(),
                    points,
                });
            }
            Some("stop") | Some(_) | None => {}
        }
    }
    Ok(layout)
}

fn parse_at<T: std::str::FromStr>(toks: &[String], i: usize, line: &str) -> Result<T, LayoutError> {
    toks.get(i)
        .ok_or_else(|| LayoutError::Parse(format!("token {i} missing in: {line}")))?
        .parse::<T>()
        .map_err(|_| LayoutError::Parse(format!("can't parse token {i} in: {line}")))
}

/// Split a plain-format line into tokens. Whitespace-separated, with
/// double-quoted strings treated as single tokens. Backslash escapes
/// inside quotes: \\, \", \n.
fn split_tokens(line: &str) -> Vec<String> {
    let mut out: Vec<String> = Vec::new();
    let mut cur = String::new();
    let mut in_quotes = false;
    let mut chars = line.chars().peekable();
    while let Some(c) = chars.next() {
        match c {
            '"' if !in_quotes => {
                in_quotes = true;
            }
            '"' if in_quotes => {
                in_quotes = false;
                out.push(std::mem::take(&mut cur));
            }
            '\\' if in_quotes => {
                if let Some(&next) = chars.peek() {
                    chars.next();
                    cur.push(match next {
                        'n' => '\n',
                        't' => '\t',
                        other => other,
                    });
                }
            }
            c if c.is_whitespace() && !in_quotes => {
                if !cur.is_empty() {
                    out.push(std::mem::take(&mut cur));
                }
            }
            c => cur.push(c),
        }
    }
    if !cur.is_empty() {
        out.push(cur);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    // Canonical sample copied from a real `dot -Tplain` run of a simple
    // two-table-one-FK schema. Whitespace canonicalized.
    const FIXTURE: &str = r#"graph 1 6 3
node "public.orders" 1.5 0.5 1.5 0.5 "public.orders" solid box black lightgrey
node "public.users" 4.5 0.5 1.5 0.5 "public.users" solid box black lightgrey
edge "public.orders" "public.users" 4 2.25 0.7 2.6 0.65 3.35 0.55 3.75 0.5 solid black
stop
"#;

    #[test]
    fn parses_canonical_fixture() {
        let layout = parse_plain(FIXTURE).expect("parse");
        assert_eq!(layout.width, 6.0);
        assert_eq!(layout.height, 3.0);
        assert_eq!(layout.nodes.len(), 2);
        assert_eq!(layout.edges.len(), 1);

        let orders = &layout.nodes[0];
        assert_eq!(orders.name, "public.orders");
        assert!((orders.x - 1.5).abs() < 0.001);
        assert_eq!(orders.label, "public.orders");

        let edge = &layout.edges[0];
        assert_eq!(edge.from, "public.orders");
        assert_eq!(edge.to, "public.users");
        assert_eq!(edge.points.len(), 4);
        assert_eq!(edge.points[3], (3.75, 0.5));
    }

    #[test]
    fn tokenizer_handles_quoted_strings_with_spaces() {
        let toks = split_tokens(r#"node "with space" 1 2 3 4 "label with spaces" solid box"#);
        assert_eq!(toks[1], "with space");
        assert_eq!(toks[6], "label with spaces");
    }

    #[test]
    fn tokenizer_handles_embedded_quotes() {
        // Graphviz emits \" for literal quotes inside labels.
        let toks = split_tokens(r#"node "a\"b" 0 0 0 0 "a\"b" solid box"#);
        assert_eq!(toks[1], r#"a"b"#);
        assert_eq!(toks[6], r#"a"b"#);
    }

    #[test]
    fn unknown_lines_are_ignored() {
        let input = "graph 1 1 1\nfoo bar baz\nstop\n";
        let layout = parse_plain(input).expect("should not error on unknown rows");
        assert_eq!(layout.nodes.len(), 0);
    }

    #[test]
    fn locate_dot_prefers_peng_dot_env() {
        let dir = std::env::temp_dir().join(format!("peng-dot-test-{}", std::process::id()));
        std::fs::create_dir_all(&dir).expect("create temp dir");
        let dot = dir.join("dot");
        std::fs::write(&dot, b"#!/bin/sh\n").expect("write dot");

        assert_eq!(
            dot_from_peng_dot(Some(dot.clone().into_os_string())),
            Some(dot)
        );
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn sqlite_schema_plain_layout_maps_back_to_tables_and_fk() {
        // `dot -Tplain` output for the SQLite fixture's DOT source: node
        // ids are the tables' qualified "main.*" names.
        const PLAIN: &str = r#"graph 1 6.2 2.1
node main.authors 1.1 1.05 2 0.8 "" solid box black lightgrey
node main.books 4.7 1.05 2.2 1 "" solid box black lightgrey
edge main.books main.authors 4 3.6 1.05 3.3 1.05 2.8 1.05 2.1 1.05 solid black
stop
"#;
        let schema = crate::wire::fixtures::sqlite_schema();
        let layout = parse_plain(PLAIN).expect("parse");

        let mut names: Vec<&str> = layout.nodes.iter().map(|n| n.name.as_str()).collect();
        names.sort_unstable();
        let mut tables: Vec<String> = schema.tables.iter().map(|t| t.qualified()).collect();
        tables.sort_unstable();
        assert_eq!(names, tables);

        assert_eq!(layout.edges.len(), 1);
        let fk = &schema.foreign_keys[0];
        assert_eq!(layout.edges[0].from, fk.from_table);
        assert_eq!(layout.edges[0].to, fk.to_table);
        assert_eq!(layout.edges[0].points.len(), 4);
    }
}
