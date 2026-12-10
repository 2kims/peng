//! Rendering. The single entry point is [`draw`]; everything else is
//! private and composes into the three-pane layout (+ optional help
//! overlay).

use ratatui::{
    layout::{Constraint, Direction, Layout, Rect},
    style::{Color, Modifier, Style},
    text::{Line, Span},
    widgets::{
        Block, BorderType, Borders, Clear, List, ListItem, ListState, Paragraph, Tabs, Wrap,
    },
    Frame,
};

// Aliases View to avoid colliding with the app::state::View enum.
use crate::wire::{Enum, ForeignKey, Function, Schema, Table, View as WireView};

use super::state::{App, Focus, Mode, View};
use super::tree::{NodeKind, TreeNode};
use crate::diagram;

pub fn draw(f: &mut Frame, app: &mut App) {
    // chunks[0] = 1-row tab bar at the very top
    // chunks[1] = main content area
    // chunks[2] = 1-row status / search bar at the bottom
    let chunks = Layout::default()
        .direction(Direction::Vertical)
        .constraints([
            Constraint::Length(1),
            Constraint::Min(1),
            Constraint::Length(1),
        ])
        .split(f.area());

    render_tab_bar(f, chunks[0], app);

    match app.view {
        View::Explorer => {
            // When the right panel is open, split 50:50 between the
            // schema half (tree + workspace) and the right panel.
            // Within the schema half, tree stays a fixed 32 cols.
            let (tree_area, workspace_area, right_panel_area) = if app.right_panel_visible {
                let halves = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([Constraint::Percentage(50), Constraint::Percentage(50)])
                    .split(chunks[1]);
                let schema_inner = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([Constraint::Length(32), Constraint::Min(10)])
                    .split(halves[0]);
                (schema_inner[0], schema_inner[1], Some(halves[1]))
            } else {
                let cols = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([Constraint::Length(32), Constraint::Min(20)])
                    .split(chunks[1]);
                (cols[0], cols[1], None)
            };

            // Workspace stack: Detail is always shown. Editor +
            // Results are toggleable (Shift+E / Shift+R). Build the
            // constraint list dynamically so hidden panes give their
            // height to visible neighbors. The schema-diff preview
            // lives as a centered modal overlay rather than a stacked
            // pane — it only appears while the migration pane is open.
            let mut stack: Vec<Constraint> = vec![Constraint::Min(5)]; // detail
            if app.pane_editor_visible {
                stack.push(Constraint::Length(10)); // editor
            }
            if app.pane_results_visible {
                stack.push(Constraint::Min(5)); // results
            }
            let workspace = Layout::default()
                .direction(Direction::Vertical)
                .constraints(stack)
                .split(workspace_area);

            render_tree(f, tree_area, app);
            let mut idx = 0;
            render_detail(f, workspace[idx], app);
            idx += 1;
            if app.pane_editor_visible {
                render_editor(f, workspace[idx], app);
                idx += 1;
            }
            if app.pane_results_visible {
                render_results(f, workspace[idx], app);
            }

            if let Some(area) = right_panel_area {
                render_right_panel(f, area, app);
            }
        }
        View::Diagram => {
            // Split the diagram pane when the detail drawer is open.
            // Drawer takes 40% of the width (capped at ~50 cols so on
            // wide terminals it doesn't dwarf the diagram). When
            // closed: full pane is the diagram.
            let (diagram_area, drawer_area) = if app.diagram_drawer_open {
                let drawer_w = (chunks[1].width / 5 * 2).clamp(28, 50);
                let split = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([Constraint::Min(20), Constraint::Length(drawer_w)])
                    .split(chunks[1]);
                (split[0], Some(split[1]))
            } else {
                (chunks[1], None)
            };

            // Stash the rect so the click handler can translate mouse
            // coords back into canvas cells later.
            app.diagram_area = Some(diagram_area);
            // Auto-fit: pick the densest detail level that fits the
            // inner pane (no-op if the user already cycled levels with
            // +/-). Runs each frame so a terminal resize re-fits.
            let inner_w = diagram_area.width.saturating_sub(2);
            let inner_h = diagram_area.height.saturating_sub(2);
            app.diagram_autofit(inner_w, inner_h);
            // Focus indication: when drawer is open + focused, the
            // diagram pane goes dim and the drawer gets the cyan
            // border. Without the drawer, the diagram is always focused.
            let diagram_focused = !app.diagram_drawer_open || !app.diagram_drawer_focused;
            diagram::render::draw_layout(f, diagram_area, app, diagram_focused);

            if let Some(area) = drawer_area {
                render_diagram_drawer(f, area, app, app.diagram_drawer_focused);
            }
        }
    }

    match app.mode {
        Mode::Search => render_search_bar(f, chunks[2], app),
        Mode::CreateMigration => render_create_migration_bar(f, chunks[2], app),
        Mode::ConfirmDeleteMigration => render_confirm_delete_bar(f, chunks[2], app),
        _ => render_status(f, chunks[2], app.view),
    }

    if app.mode == Mode::Help {
        render_help_overlay(f, f.area());
    }

    // Schema-diff modal sits on top of the workspace + migration pane.
    // Only relevant in Explorer view; rendered last so it overlays
    // every other pane. Help wins over the modal (mode-driven), since
    // a confused user pressing ? still gets help.
    if app.view == View::Explorer && app.diff_modal_open && app.mode != Mode::Help {
        render_diff_modal(f, f.area(), app);
    }
}

fn render_tab_bar(f: &mut Frame, area: Rect, app: &App) {
    let mut spans: Vec<Span> = Vec::new();
    for (i, tab) in app.tabs.iter().enumerate() {
        if i > 0 {
            spans.push(Span::styled("│", Style::default().fg(Color::DarkGray)));
        }
        let label = format!(" {} ", tab.name);
        if i == app.active_tab {
            spans.push(Span::styled(
                label,
                Style::default()
                    .fg(Color::Cyan)
                    .add_modifier(Modifier::BOLD),
            ));
        } else {
            spans.push(Span::styled(label, Style::default().fg(Color::DarkGray)));
        }
    }
    let hint = "^T new  ^W close  { } / F2 F3 switch ";
    let content_len: usize = spans.iter().map(|s| s.content.len()).sum();
    let pad = (area.width as usize).saturating_sub(content_len + hint.len());
    spans.push(Span::raw(" ".repeat(pad)));
    spans.push(Span::styled(hint, Style::default().fg(Color::DarkGray)));
    f.render_widget(Paragraph::new(Line::from(spans)), area);
}

fn render_tree(f: &mut Frame, area: Rect, app: &mut App) {
    // Highlight matched substrings while a search is active — works
    // both during Search mode (live typing) and afterward (n/N cycle).
    let query = if app.search_query.is_empty() {
        ""
    } else {
        app.search_query.as_str()
    };
    let items: Vec<ListItem> = app
        .visible
        .iter()
        .map(|&id| ListItem::new(tree_line(&app.nodes[id], &app.schema, query)))
        .collect();

    let border_style = if app.focus == Focus::Tree {
        Style::default().fg(Color::Cyan)
    } else {
        Style::default().fg(Color::DarkGray)
    };

    let block = Block::default()
        .title(" Schema ")
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(border_style);

    let list = List::new(items)
        .block(block)
        .highlight_style(
            Style::default()
                .bg(Color::DarkGray)
                .fg(Color::White)
                .add_modifier(Modifier::BOLD),
        )
        .highlight_symbol("");

    let mut state = ListState::default();
    state.select(Some(app.cursor));
    f.render_stateful_widget(list, area, &mut state);
}

fn tree_line(node: &TreeNode, schema: &Schema, query: &str) -> Line<'static> {
    let indent = "  ".repeat(node.depth as usize);
    let bold_cyan = Style::default()
        .fg(Color::Cyan)
        .add_modifier(Modifier::BOLD);
    let yellow = Style::default().fg(Color::Yellow);

    match &node.kind {
        NodeKind::SchemaGroup { name } => {
            let mut spans = vec![
                Span::raw(indent),
                Span::styled(if node.expanded { "▼ " } else { "▶ " }, bold_cyan),
            ];
            spans.extend(highlight_spans(name, query, bold_cyan));
            Line::from(spans)
        }
        NodeKind::Category { label, count } => {
            // Categories aren't search targets so the count suffix isn't
            // highlight-eligible — render the whole thing as one span.
            Line::from(vec![
                Span::raw(indent),
                Span::styled(if node.expanded { "▼ " } else { "▶ " }, yellow),
                Span::styled(format!("{label} ({count})"), yellow),
            ])
        }
        NodeKind::Table { idx } => leaf_line(indent, "• ", &schema.tables[*idx].name, query),
        NodeKind::View { idx } => leaf_line(indent, "▦ ", &schema.views[*idx].name, query),
        NodeKind::Function { idx } => {
            leaf_line(indent, "ƒ ", &schema.functions[*idx].label(), query)
        }
        NodeKind::Enum { idx } => leaf_line(indent, "⊞ ", &schema.enums[*idx].name, query),
    }
}

fn leaf_line(indent: String, glyph: &str, label: &str, query: &str) -> Line<'static> {
    let dim = Style::default().fg(Color::DarkGray);
    let mut spans = vec![Span::raw(indent), Span::styled(glyph.to_string(), dim)];
    spans.extend(highlight_spans(label, query, Style::default()));
    Line::from(spans)
}

/// Split `label` into spans, highlighting the first case-insensitive
/// substring match for `query` with a yellow background.
///
/// Returns a single span when `query` is empty or doesn't match — keeps
/// the hot-path cheap during normal navigation (no search active).
fn highlight_spans(label: &str, query: &str, base: Style) -> Vec<Span<'static>> {
    if query.is_empty() {
        return vec![Span::styled(label.to_string(), base)];
    }
    let needle = query.to_lowercase();
    let hay = label.to_lowercase();
    let Some(pos) = hay.find(&needle) else {
        return vec![Span::styled(label.to_string(), base)];
    };
    // Only valid when label is ASCII (Postgres identifiers usually are).
    // For non-ASCII labels the byte slice could split a multi-byte char;
    // we fall back to "no highlight" in that case to avoid a panic.
    let end = pos + needle.len();
    if !label.is_char_boundary(pos) || !label.is_char_boundary(end) {
        return vec![Span::styled(label.to_string(), base)];
    }
    let hit_style = Style::default()
        .bg(Color::Yellow)
        .fg(Color::Black)
        .add_modifier(Modifier::BOLD);
    vec![
        Span::styled(label[..pos].to_string(), base),
        Span::styled(label[pos..end].to_string(), hit_style),
        Span::styled(label[end..].to_string(), base),
    ]
}

// ─── Detail pane ───────────────────────────────────────────────────────────

fn render_detail(f: &mut Frame, area: Rect, app: &App) {
    let border_style = if app.focus == Focus::Detail {
        Style::default().fg(Color::Cyan)
    } else {
        Style::default().fg(Color::DarkGray)
    };

    let (title, lines) = match app.selected_node() {
        Some(node) => match &node.kind {
            NodeKind::Table { idx } => {
                let t = &app.schema.tables[*idx];
                (
                    format!(" {} ", t.qualified()),
                    render_table_detail(&app.schema, t),
                )
            }
            NodeKind::View { idx } => {
                let v = &app.schema.views[*idx];
                let title = if v.schema.is_empty() {
                    format!(" {} (view) ", v.name)
                } else {
                    format!(" {}.{} (view) ", v.schema, v.name)
                };
                (title, render_view_detail(v))
            }
            NodeKind::Function { idx } => {
                let fn_ = &app.schema.functions[*idx];
                let title = if fn_.schema.is_empty() {
                    format!(" {} (function) ", fn_.label())
                } else {
                    format!(" {}.{} (function) ", fn_.schema, fn_.label())
                };
                (title, render_function_detail(fn_))
            }
            NodeKind::Enum { idx } => {
                let e = &app.schema.enums[*idx];
                let title = if e.schema.is_empty() {
                    format!(" {} (enum) ", e.name)
                } else {
                    format!(" {}.{} (enum) ", e.schema, e.name)
                };
                (title, render_enum_detail(e))
            }
            NodeKind::SchemaGroup { name } => (
                format!(" schema: {name} "),
                render_schema_group_detail(&app.schema, name),
            ),
            NodeKind::Category { label, count } => (
                format!(" {label} "),
                vec![Line::from(format!("{count} item(s)"))],
            ),
        },
        None => (
            " Detail ".into(),
            vec![Line::from(Span::styled(
                "No selection",
                Style::default().fg(Color::DarkGray),
            ))],
        ),
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(border_style);

    let paragraph = Paragraph::new(lines)
        .block(block)
        .scroll((app.detail_scroll, 0))
        .wrap(Wrap { trim: false });

    f.render_widget(paragraph, area);
}

fn render_table_detail(schema: &Schema, table: &Table) -> Vec<Line<'static>> {
    let mut out: Vec<Line<'static>> = Vec::new();

    if !table.comment.is_empty() {
        out.push(Line::from(Span::styled(
            table.comment.clone(),
            Style::default()
                .fg(Color::DarkGray)
                .add_modifier(Modifier::ITALIC),
        )));
        out.push(Line::from(""));
    }

    // Columns
    out.push(section_header("Columns"));
    let name_w = table
        .columns
        .iter()
        .map(|c| c.name.len())
        .max()
        .unwrap_or(0)
        .max(4);
    let type_w = table
        .columns
        .iter()
        .map(|c| c.typ.len())
        .max()
        .unwrap_or(0)
        .max(4);
    for col in &table.columns {
        let mut spans = vec![
            Span::raw(format!("  {:<name_w$}  ", col.name, name_w = name_w)),
            Span::styled(
                format!("{:<type_w$}  ", col.typ, type_w = type_w),
                Style::default().fg(Color::DarkGray),
            ),
        ];
        if !col.nullable {
            spans.push(Span::styled(
                "NOT NULL ",
                Style::default().fg(Color::Yellow),
            ));
        }
        if col.is_pk {
            spans.push(Span::styled(
                "PK ",
                Style::default()
                    .fg(Color::LightGreen)
                    .add_modifier(Modifier::BOLD),
            ));
        }
        if !col.default.is_empty() {
            spans.push(Span::styled(
                format!("DEFAULT {}", col.default),
                Style::default().fg(Color::DarkGray),
            ));
        }
        out.push(Line::from(spans));
    }
    out.push(Line::from(""));

    // Primary key
    if !table.primary_key.is_empty() {
        out.push(section_header("Primary key"));
        out.push(Line::from(format!("  ({})", table.primary_key.join(", "))));
        out.push(Line::from(""));
    }

    // Indexes
    if !table.indexes.is_empty() {
        out.push(section_header("Indexes"));
        for idx in &table.indexes {
            let mut s = format!("  {}", idx.name);
            if idx.unique {
                s.push_str(" UNIQUE");
            }
            if !idx.method.is_empty() {
                s.push_str(&format!(" USING {}", idx.method));
            }
            s.push_str(&format!(" ({})", idx.columns.join(", ")));
            out.push(Line::from(s));
        }
        out.push(Line::from(""));
    }

    // Foreign keys OUT (this table → others)
    let qual = table.qualified();
    let out_fks: Vec<&ForeignKey> = schema
        .foreign_keys
        .iter()
        .filter(|fk| fk.from_table == qual)
        .collect();
    if !out_fks.is_empty() {
        out.push(section_header("Foreign keys (out)"));
        for fk in out_fks {
            out.extend(fk_lines(fk));
        }
        out.push(Line::from(""));
    }

    // Foreign keys IN (others → this table)
    let in_fks: Vec<&ForeignKey> = schema
        .foreign_keys
        .iter()
        .filter(|fk| fk.to_table == qual)
        .collect();
    if !in_fks.is_empty() {
        out.push(section_header("Foreign keys (in)"));
        for fk in in_fks {
            out.extend(fk_lines(fk));
        }
    }

    out
}

fn fk_lines(fk: &ForeignKey) -> Vec<Line<'static>> {
    let mut lines = vec![Line::from(vec![
        Span::raw("  "),
        Span::styled(
            format!("{}({})", fk.from_table, fk.from_columns.join(", ")),
            Style::default().fg(Color::White),
        ),
        Span::raw("  →  "),
        Span::styled(
            format!("{}({})", fk.to_table, fk.to_columns.join(", ")),
            Style::default().fg(Color::White),
        ),
    ])];
    if !fk.on_delete.is_empty() || !fk.on_update.is_empty() {
        let mut s = String::from("    ");
        if !fk.on_delete.is_empty() {
            s.push_str(&format!("ON DELETE {} ", fk.on_delete));
        }
        if !fk.on_update.is_empty() {
            s.push_str(&format!("ON UPDATE {} ", fk.on_update));
        }
        lines.push(Line::from(Span::styled(
            s,
            Style::default().fg(Color::DarkGray),
        )));
    }
    lines
}

fn render_schema_group_detail(schema: &Schema, name: &str) -> Vec<Line<'static>> {
    // Entities with an empty schema field are listed under the
    // document's default namespace (see TreeBuilder), so count them
    // there too.
    let default_ns = schema.default_namespace();
    let matches = |s: &str| s == name || (s.is_empty() && name == default_ns);
    let tables = schema.tables.iter().filter(|t| matches(&t.schema)).count();
    let views = schema.views.iter().filter(|v| matches(&v.schema)).count();
    let functions = schema
        .functions
        .iter()
        .filter(|f| matches(&f.schema))
        .count();
    let enums = schema.enums.iter().filter(|e| matches(&e.schema)).count();
    vec![
        section_header("Summary"),
        Line::from(format!("  {tables} table(s)")),
        Line::from(format!("  {views} view(s)")),
        Line::from(format!("  {functions} function(s)")),
        Line::from(format!("  {enums} enum(s)")),
    ]
}

fn render_view_detail(v: &WireView) -> Vec<Line<'static>> {
    let mut out = vec![section_header("Definition")];
    if v.definition.is_empty() {
        out.push(Line::from(Span::styled(
            "  (no definition available)",
            Style::default().fg(Color::DarkGray),
        )));
    } else {
        for line in v.definition.lines() {
            out.push(Line::from(format!("  {line}")));
        }
    }
    out
}

fn render_function_detail(fn_: &Function) -> Vec<Line<'static>> {
    let mut out = vec![
        section_header("Signature"),
        Line::from(vec![
            Span::raw("  "),
            Span::styled(
                fn_.label(),
                Style::default()
                    .fg(Color::White)
                    .add_modifier(Modifier::BOLD),
            ),
        ]),
    ];
    if !fn_.returns.is_empty() {
        out.push(Line::from(""));
        out.push(section_header("Returns"));
        out.push(Line::from(format!("  {}", fn_.returns)));
    }
    if !fn_.body.is_empty() {
        out.push(Line::from(""));
        out.push(section_header("Body"));
        for line in fn_.body.lines() {
            out.push(Line::from(format!("  {line}")));
        }
    }
    out
}

fn render_enum_detail(e: &Enum) -> Vec<Line<'static>> {
    let mut out = vec![section_header("Values")];
    for (i, v) in e.values.iter().enumerate() {
        out.push(Line::from(vec![
            Span::styled(
                format!("  {:>3}.  ", i + 1),
                Style::default().fg(Color::DarkGray),
            ),
            Span::raw(v.clone()),
        ]));
    }
    out
}

fn section_header(label: &str) -> Line<'static> {
    Line::from(Span::styled(
        label.to_string(),
        Style::default()
            .fg(Color::Cyan)
            .add_modifier(Modifier::BOLD | Modifier::UNDERLINED),
    ))
}

// ─── Editor + Results panes ────────────────────────────────────────────────

fn render_editor(f: &mut Frame, area: Rect, app: &mut App) {
    let focused = app.focus == Focus::Editor;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };
    let title = if focused {
        " Query Editor · Shift+Enter to run "
    } else {
        " Query Editor "
    };
    app.editor.set_block(
        Block::default()
            .title(title)
            .borders(Borders::ALL)
            .border_type(BorderType::Rounded)
            .border_style(Style::default().fg(border_color)),
    );
    // tui-textarea draws its own cursor; only show it when focused so
    // the cursor doesn't ghost over an unfocused pane.
    if focused {
        app.editor.set_cursor_style(
            Style::default()
                .bg(Color::White)
                .fg(Color::Black)
                .add_modifier(Modifier::REVERSED),
        );
    } else {
        app.editor.set_cursor_style(Style::default());
    }
    f.render_widget(&app.editor, area);
}

fn render_results(f: &mut Frame, area: Rect, app: &App) {
    use crate::app::state::QueryState;
    use ratatui::widgets::{Cell, Row, Table};

    let focused = app.focus == Focus::Results;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };

    let (title, body): (String, Either) = match &app.query_state {
        QueryState::Idle => (
            " Results · idle ".into(),
            Either::Text(vec![Line::from(Span::styled(
                "  Run a query (Shift+Enter; Ctrl+R or F5 on older terminals) to see results.\n  Once results appear: ←/→ pan columns, ↑/↓ scroll rows.",
                Style::default().fg(Color::DarkGray),
            ))]),
        ),
        QueryState::Running => (
            " Results · running… ".into(),
            Either::Text(vec![Line::from(Span::styled(
                "  Query in flight.",
                Style::default().fg(Color::Yellow),
            ))]),
        ),
        QueryState::Error(msg) => (
            " Results · error ".into(),
            Either::Text(vec![
                Line::from(Span::styled("  Error:", Style::default().fg(Color::Red))),
                Line::from(""),
                Line::from(format!("  {msg}")),
            ]),
        ),
        QueryState::Done(rs) => {
            // Compute column widths + which subset fits given the
            // current horizontal scroll. Title shows the visible range
            // when the result is wider than the pane.
            let widths = compute_column_widths(rs);
            // Block reserves 1 col on each side for the border.
            let inner_width = area.width.saturating_sub(2);
            let (start, end) =
                visible_column_range(&widths, app.results_col_offset, inner_width);
            let total = rs.columns.len();
            let range_hint = if end - start < total {
                format!(" · cols {}-{} of {}", start + 1, end, total)
            } else {
                String::new()
            };
            let title = format!(
                " Results · {} row(s) · {:?}{} ",
                rs.rows.len(),
                rs.duration,
                range_hint
            );
            (title, Either::Table(rs, widths, start, end))
        }
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));

    match body {
        Either::Text(lines) => {
            let para = Paragraph::new(lines)
                .block(block)
                .scroll((app.results_scroll, 0))
                .wrap(Wrap { trim: false });
            f.render_widget(para, area);
        }
        Either::Table(rs, widths, start, end) => {
            use ratatui::widgets::TableState;

            // Per-column Constraint::Length from the computed widths;
            // only the visible-range slice gets passed to the Table
            // widget so columns past the right edge don't bleed into
            // the next row.
            let visible_widths: Vec<u16> = widths[start..end].to_vec();
            let constraints: Vec<Constraint> = visible_widths
                .iter()
                .map(|&w| Constraint::Length(w))
                .collect();

            let header = Row::new(rs.columns[start..end].iter().enumerate().map(|(i, c)| {
                Cell::from(Span::styled(
                    truncate_with_ellipsis(c, visible_widths[i] as usize),
                    Style::default()
                        .fg(Color::Cyan)
                        .add_modifier(Modifier::BOLD),
                ))
            }));

            // Pass ALL rows; ratatui's stateful Table handles the
            // vertical scroll window to keep the selected row visible.
            let rows: Vec<Row> = rs
                .rows
                .iter()
                .map(|r| {
                    Row::new(r[start..end].iter().enumerate().map(|(i, cell)| {
                        Cell::from(truncate_with_ellipsis(cell, visible_widths[i] as usize))
                    }))
                })
                .collect();

            // Highlight only paints while the pane is focused so a
            // dim row doesn't compete for attention from another pane.
            let highlight = if focused {
                Style::default()
                    .bg(Color::DarkGray)
                    .fg(Color::White)
                    .add_modifier(Modifier::BOLD)
            } else {
                Style::default()
            };

            let table = Table::new(rows, constraints)
                .block(block)
                .row_highlight_style(highlight)
                .header(header)
                .column_spacing(1);

            let selected = app.results_row_cursor.min(rs.rows.len().saturating_sub(1));
            let mut state = TableState::default().with_selected(Some(selected));
            f.render_stateful_widget(table, area, &mut state);
        }
    }
}

/// Hard cap on any single column's allocated width. Long UUIDs / JSON
/// blobs are common and otherwise eat the whole pane. User can still
/// see the full value via horizontal scroll (and ultimately a future
/// row-inspector overlay).
const MAX_COL_WIDTH: u16 = 32;
/// Floor for a column's allocated width — wide enough to show "NULL"
/// or a short header without aggressive truncation.
const MIN_COL_WIDTH: u16 = 5;

/// Measure each column's natural display width (max of header + all
/// cells), clamped to [MIN, MAX]. Length is in characters, not bytes.
fn compute_column_widths(rs: &crate::app::state::QueryResultSet) -> Vec<u16> {
    rs.columns
        .iter()
        .enumerate()
        .map(|(i, header)| {
            let mut max = header.chars().count();
            for row in &rs.rows {
                if let Some(cell) = row.get(i) {
                    let n = cell.chars().count();
                    if n > max {
                        max = n;
                    }
                }
            }
            (max as u16).clamp(MIN_COL_WIDTH, MAX_COL_WIDTH)
        })
        .collect()
}

/// Given per-column widths and a starting column index, return the
/// `[start, end)` range of columns that fit within `pane_width`.
/// Guarantees at least one column is returned (so panning to the last
/// column doesn't render an empty body).
fn visible_column_range(widths: &[u16], start: usize, pane_width: u16) -> (usize, usize) {
    if widths.is_empty() {
        return (0, 0);
    }
    let start = start.min(widths.len() - 1);
    let mut used: u16 = 0;
    let mut end = start;
    while end < widths.len() {
        // +1 for the column_spacing(1) separator between columns.
        let need = widths[end].saturating_add(if end == start { 0 } else { 1 });
        if used.saturating_add(need) > pane_width {
            break;
        }
        used = used.saturating_add(need);
        end += 1;
    }
    if end == start {
        end = start + 1; // always show one column even if it overflows
    }
    (start, end)
}

/// Truncate `s` to at most `max` characters, appending '…' if cut.
/// Character-aware (won't slice through multi-byte chars). Empty
/// `max` returns empty string.
fn truncate_with_ellipsis(s: &str, max: usize) -> String {
    if max == 0 {
        return String::new();
    }
    let count = s.chars().count();
    if count <= max {
        return s.to_string();
    }
    if max == 1 {
        return "…".into();
    }
    let mut out: String = s.chars().take(max - 1).collect();
    out.push('…');
    out
}

/// Tiny local helper so render_results can branch its body type without
/// reaching for trait objects or duplicating the block-render boilerplate.
/// Table variant carries pre-computed widths + visible column range so
/// the renderer doesn't have to re-do that work.
enum Either<'a> {
    Text(Vec<Line<'static>>),
    Table(
        &'a crate::app::state::QueryResultSet,
        Vec<u16>, // widths
        usize,    // start col (inclusive)
        usize,    // end col (exclusive)
    ),
}

// ─── Diff Preview modal ─────────────────────────────────────────────────────

/// Centered modal overlay showing the schema-diff result. Side-by-side
/// layout (live schema on the left, projected schema on the right) with
/// line-level color highlights. Sized to ~85% of the screen, capped so
/// it stays readable on very wide terminals.
fn render_diff_modal(f: &mut Frame, area: Rect, app: &mut App) {
    use crate::app::state::DiffState;

    let modal_area = centered_rect(85, 85, area);
    // Clear underlying cells so the modal isn't seen-through.
    f.render_widget(Clear, modal_area);

    let (title, body): (String, ModalBody) = match &app.diff_state {
        DiffState::Idle => (
            " Schema Diff · Esc to close ".into(),
            ModalBody::Message("Press Ctrl+P to compute the diff.".into(), Color::DarkGray),
        ),
        DiffState::Running => (
            " Schema Diff · running… · Esc to close ".into(),
            ModalBody::Message(
                "Spawning scratch DB + dumping schemas…".into(),
                Color::Yellow,
            ),
        ),
        DiffState::Done(payload) if payload.text.trim().is_empty() => (
            " Schema Diff · no changes · Esc to close ".into(),
            ModalBody::Message(
                "No pending migrations would change the schema.".into(),
                Color::LightGreen,
            ),
        ),
        DiffState::Done(payload) => {
            let mode_hint = match app.diff_modal_mode {
                crate::app::state::DiffModalMode::Text => "text",
                crate::app::state::DiffModalMode::Diagram => "diagram",
            };
            match app.diff_modal_mode {
                crate::app::state::DiffModalMode::Text => {
                    let rows = parse_unified_diff(&payload.text);
                    let title = format!(
                        " Schema Diff · {} change(s) · {mode_hint} · t to toggle · Esc to close ",
                        rows.iter()
                            .filter(|r| !matches!(r, DiffRow::Context(_) | DiffRow::Hunk(_)))
                            .count()
                    );
                    (title, ModalBody::SideBySide(rows))
                }
                crate::app::state::DiffModalMode::Diagram => {
                    let n = payload
                        .computed
                        .as_ref()
                        .map(|d| d.tables.len())
                        .unwrap_or(0);
                    let pin_label = if app.diff_diagram_pin_changes {
                        "pinned"
                    } else {
                        "all"
                    };
                    let title = format!(
                        " Schema Diff · {n} change(s) · {mode_hint} · nav: {pin_label} · t mode · p pin · +/- zoom · Esc close ",
                    );
                    (title, ModalBody::Diagram)
                }
            }
        }
        DiffState::Error(msg) => (
            " Schema Diff · error · Esc to close ".into(),
            ModalBody::Message(format!("Error: {msg}"), Color::Red),
        ),
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(Color::Cyan));
    let inner = block.inner(modal_area);
    f.render_widget(block, modal_area);

    match body {
        ModalBody::Message(msg, color) => {
            let para = Paragraph::new(Line::from(Span::styled(msg, Style::default().fg(color))))
                .wrap(Wrap { trim: false });
            f.render_widget(para, inner);
        }
        ModalBody::SideBySide(rows) => {
            // Header row: "Live (before)" | "Projected (after)".
            let header_area = Rect {
                x: inner.x,
                y: inner.y,
                width: inner.width,
                height: 1.min(inner.height),
            };
            if header_area.height > 0 {
                let cols = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([
                        Constraint::Percentage(50),
                        Constraint::Length(1),
                        Constraint::Min(1),
                    ])
                    .split(header_area);
                let hdr_style = Style::default()
                    .fg(Color::Cyan)
                    .add_modifier(Modifier::BOLD);
                f.render_widget(
                    Paragraph::new(Line::from(Span::styled(" Live (before)", hdr_style))),
                    cols[0],
                );
                f.render_widget(Paragraph::new(Span::raw("│")), cols[1]);
                f.render_widget(
                    Paragraph::new(Line::from(Span::styled(" Projected (after)", hdr_style))),
                    cols[2],
                );
            }

            let body_area = Rect {
                x: inner.x,
                y: inner.y.saturating_add(1),
                width: inner.width,
                height: inner.height.saturating_sub(1),
            };
            if body_area.height == 0 {
                return;
            }
            let cols = Layout::default()
                .direction(Direction::Horizontal)
                .constraints([
                    Constraint::Percentage(50),
                    Constraint::Length(1),
                    Constraint::Min(1),
                ])
                .split(body_area);

            let (left_lines, right_lines) = build_side_by_side_lines(&rows);
            let scroll = (app.diff_scroll, 0);
            f.render_widget(
                Paragraph::new(left_lines)
                    .scroll(scroll)
                    .wrap(Wrap { trim: false }),
                cols[0],
            );
            // Vertical divider — repeat │ for the height of the body.
            let divider: Vec<Line<'static>> = (0..cols[1].height)
                .map(|_| Line::from(Span::styled("│", Style::default().fg(Color::DarkGray))))
                .collect();
            f.render_widget(Paragraph::new(divider), cols[1]);
            f.render_widget(
                Paragraph::new(right_lines)
                    .scroll(scroll)
                    .wrap(Wrap { trim: false }),
                cols[2],
            );
        }
        ModalBody::Diagram => {
            // Split inner into [diagram | drawer] when the drawer is open.
            if app.diff_diagram_drawer_open {
                let cols = Layout::default()
                    .direction(Direction::Horizontal)
                    .constraints([Constraint::Min(20), Constraint::Length(32)])
                    .split(inner);
                render_diff_diagram(f, cols[0], app);
                render_diff_drawer(f, cols[1], app);
            } else {
                render_diff_diagram(f, inner, app);
            }
        }
    }
}

/// Per-table delta drawer that opens inside the modal when the user
/// hits Enter on a changed table in Diagram mode. Shows the
/// schema-level breakdown that the diagram itself can't fit:
/// added/removed/retyped columns, added/dropped indexes, PK changes.
fn render_diff_drawer(f: &mut Frame, area: Rect, app: &crate::app::state::App) {
    use crate::app::state::DiffState;
    use crate::schema_diff::{ChangeKind, TableChange};

    let block = Block::default()
        .title(" Table delta · Esc to close ")
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(Color::Cyan));
    let inner = block.inner(area);
    f.render_widget(block, area);

    let DiffState::Done(payload) = &app.diff_state else {
        return;
    };
    let (Some(after), Some(diff)) = (payload.after.as_ref(), payload.computed.as_ref()) else {
        return;
    };
    let Some(q) = app.diff_diagram_cursor.clone() else {
        return;
    };
    let Some(_table) = after.tables.iter().find(|t| t.qualified() == q) else {
        return;
    };
    let Some(kind) = diff.table_kind(&q) else {
        return;
    };

    let mut lines: Vec<Line<'static>> = Vec::new();
    let head_style = Style::default().add_modifier(Modifier::BOLD);
    let kind_style = match kind {
        ChangeKind::Added => Style::default().fg(Color::LightGreen),
        ChangeKind::Removed => Style::default().fg(Color::LightRed),
        ChangeKind::Modified => Style::default().fg(Color::LightYellow),
    };
    let kind_label = match kind {
        ChangeKind::Added => "added",
        ChangeKind::Removed => "removed",
        ChangeKind::Modified => "modified",
    };
    lines.push(Line::from(vec![
        Span::styled(q.clone(), head_style),
        Span::raw("  ·  "),
        Span::styled(kind_label.to_string(), kind_style),
    ]));
    lines.push(Line::from(""));

    match diff.tables.iter().find(|c| c.qualified() == q) {
        Some(TableChange::Added(t)) | Some(TableChange::Removed(t)) => {
            lines.push(Line::from(Span::styled(
                format!("{} column(s)", t.columns.len()),
                Style::default().fg(Color::DarkGray),
            )));
            for c in &t.columns {
                let prefix = match kind {
                    ChangeKind::Added => "+ ",
                    ChangeKind::Removed => "- ",
                    _ => "  ",
                };
                lines.push(Line::from(Span::styled(
                    format!("{prefix}{} : {}", c.name, c.typ),
                    kind_style,
                )));
            }
        }
        Some(TableChange::Modified(m)) => {
            if !m.added_columns.is_empty() {
                lines.push(Line::from(Span::styled(
                    "Added columns".to_string(),
                    head_style,
                )));
                for c in &m.added_columns {
                    lines.push(Line::from(Span::styled(
                        format!("  + {} : {}", c.name, c.typ),
                        Style::default().fg(Color::LightGreen),
                    )));
                }
                lines.push(Line::from(""));
            }
            if !m.removed_columns.is_empty() {
                lines.push(Line::from(Span::styled(
                    "Removed columns".to_string(),
                    head_style,
                )));
                for c in &m.removed_columns {
                    lines.push(Line::from(Span::styled(
                        format!("  - {} : {}", c.name, c.typ),
                        Style::default().fg(Color::LightRed),
                    )));
                }
                lines.push(Line::from(""));
            }
            if !m.retyped_columns.is_empty() {
                lines.push(Line::from(Span::styled(
                    "Retyped columns".to_string(),
                    head_style,
                )));
                for (before, after) in &m.retyped_columns {
                    lines.push(Line::from(Span::styled(
                        format!("  ~ {} : {} → {}", before.name, before.typ, after.typ),
                        Style::default().fg(Color::LightYellow),
                    )));
                }
                lines.push(Line::from(""));
            }
            if !m.added_indexes.is_empty() {
                lines.push(Line::from(Span::styled(
                    "Added indexes".to_string(),
                    head_style,
                )));
                for i in &m.added_indexes {
                    lines.push(Line::from(Span::styled(
                        format!("  + {} ({})", i.name, i.columns.join(", ")),
                        Style::default().fg(Color::LightGreen),
                    )));
                }
                lines.push(Line::from(""));
            }
            if !m.removed_indexes.is_empty() {
                lines.push(Line::from(Span::styled(
                    "Removed indexes".to_string(),
                    head_style,
                )));
                for i in &m.removed_indexes {
                    lines.push(Line::from(Span::styled(
                        format!("  - {} ({})", i.name, i.columns.join(", ")),
                        Style::default().fg(Color::LightRed),
                    )));
                }
                lines.push(Line::from(""));
            }
            if m.pk_changed {
                lines.push(Line::from(Span::styled(
                    "Primary key changed".to_string(),
                    Style::default()
                        .fg(Color::LightYellow)
                        .add_modifier(Modifier::BOLD),
                )));
                lines.push(Line::from(Span::styled(
                    format!("  before: {}", m.before.primary_key.join(", ")),
                    Style::default().fg(Color::DarkGray),
                )));
                lines.push(Line::from(Span::styled(
                    format!("  after:  {}", m.after.primary_key.join(", ")),
                    Style::default().fg(Color::DarkGray),
                )));
            }
        }
        None => {}
    }

    f.render_widget(Paragraph::new(lines).wrap(Wrap { trim: false }), inner);
}

/// Paint the colored "after" diagram inside the modal. Reuses the
/// main diagram's [`SchemaDiagram`] widget with a diff overlay so all
/// three detail levels (Pill / Medium / Full) work via `+` / `-` and
/// the cursor highlight matches the muscle memory from Diagram view.
///
/// Color coding driven by [`crate::schema_diff::SchemaDiff`]:
///   - green: tables added by pending migrations
///   - yellow: tables with column / index / PK changes
///   - red: tables removed (drawn in-place when present in the after-
///     layout; otherwise listed in a footer)
///   - cyan: unchanged tables (default)
fn render_diff_diagram(f: &mut Frame, area: Rect, app: &mut crate::app::state::App) {
    use crate::app::state::DiffState;

    let DiffState::Done(payload) = &app.diff_state else {
        return;
    };
    let (Some(after), Some(diff)) = (payload.after.as_ref(), payload.computed.as_ref()) else {
        let msg = "Server didn't return typed schemas — Diagram mode unavailable.\nPress `t` to return to text view.";
        f.render_widget(
            Paragraph::new(msg).style(Style::default().fg(Color::DarkGray)),
            area,
        );
        return;
    };

    let layout = match app.current_diff_layout() {
        None => {
            f.render_widget(
                Paragraph::new("Computing layout…").style(Style::default().fg(Color::Yellow)),
                area,
            );
            return;
        }
        Some(Err(e)) => {
            f.render_widget(
                Paragraph::new(format!("Layout failed: {e}"))
                    .style(Style::default().fg(Color::Red)),
                area,
            );
            return;
        }
        Some(Ok(l)) => l,
    };

    // Reserve a bottom line for the "Removed: …" footer when there are
    // removed tables in the diff (since they don't appear in `after`).
    let removed: Vec<&crate::schema_diff::TableChange> = diff
        .tables
        .iter()
        .filter(|c| matches!(c, crate::schema_diff::TableChange::Removed(_)))
        .collect();
    let (canvas_area, footer_area) = if !removed.is_empty() && area.height > 2 {
        (
            Rect {
                x: area.x,
                y: area.y,
                width: area.width,
                height: area.height - 1,
            },
            Some(Rect {
                x: area.x,
                y: area.y + area.height - 1,
                width: area.width,
                height: 1,
            }),
        )
    } else {
        (area, None)
    };

    // Resolve the qualified-name cursor into a layout-nodes index for
    // the widget (which is index-based to match the main diagram).
    let selected_idx = app
        .diff_diagram_cursor
        .as_deref()
        .and_then(|q| layout.nodes.iter().position(|n| n.name == q));

    // Pan so the selected node sits at the center of the canvas area.
    // Without this, large schemas (e.g. 73 tables) have their layout
    // extending well past the modal window; centering the canvas
    // itself can leave the cursor permanently offscreen.
    let cx = crate::diagram::CELLS_PER_INCH_X;
    let cy = crate::diagram::CELLS_PER_INCH_Y;
    let canvas_w = (layout.width * cx).round() as i32;
    let canvas_h = (layout.height * cy).round() as i32;
    let (pan_x, pan_y) = if let Some(idx) = selected_idx {
        let n = &layout.nodes[idx];
        // Convert selected node center from graphviz coords to canvas
        // cells. Graphviz Y grows up; canvas Y grows down.
        let node_canvas_x = (n.x * cx).round() as i32;
        let node_canvas_y = ((layout.height - n.y) * cy).round() as i32;
        // Pan such that node_canvas → middle of canvas_area.
        let pan_x = node_canvas_x - (canvas_area.width as i32 / 2);
        let pan_y = node_canvas_y - (canvas_area.height as i32 / 2);
        (pan_x, pan_y)
    } else {
        // No selection — center the whole canvas. Negative pan when
        // the canvas is smaller than the area (visual centering).
        (
            -((canvas_area.width as i32 - canvas_w) / 2),
            -((canvas_area.height as i32 - canvas_h) / 2),
        )
    };
    // Apply the user's manual pan delta (Cmd/Shift+arrow). Cleared on
    // any selection move so the next nav re-anchors automatically.
    let pan_x = pan_x + app.diff_diagram_pan_delta.0;
    let pan_y = pan_y + app.diff_diagram_pan_delta.1;

    // Tentative pan-cursor for the modal — same model as the main
    // Diagram view: when the user has manually panned, find the node
    // nearest the viewport center and offer it as a candidate. The
    // next Enter commits it as the real selection.
    let tentative = if app.diff_diagram_pan_delta == (0, 0) {
        None
    } else {
        crate::diagram::render::node_near_viewport_center(layout, (pan_x, pan_y), canvas_area)
    };
    // Stash the qualified name so the input handler can commit
    // without re-deriving viewport geometry. None when not panning,
    // or when the tentative is already the active selection.
    let tentative_name = tentative.and_then(|i| {
        let q = layout.nodes[i].name.clone();
        if app.diff_diagram_cursor.as_deref() == Some(q.as_str()) {
            None
        } else {
            Some(q)
        }
    });

    let widget = crate::diagram::render::SchemaDiagram {
        layout,
        schema: after,
        pan: (pan_x, pan_y),
        level: app.diff_diagram_level,
        selected: selected_idx,
        tentative,
        diff: Some(diff),
    };
    ratatui::widgets::Widget::render(widget, canvas_area, f.buffer_mut());
    // Set on app AFTER render so the borrow of layout ends first.
    app.diff_diagram_tentative_cursor = tentative_name;

    // Footer: list removed tables since they aren't in the after-layout.
    if let Some(footer) = footer_area {
        let removed_names: Vec<String> = removed.iter().map(|c| c.qualified()).collect();
        let text = format!("Removed: {}", removed_names.join(", "));
        f.render_widget(
            Paragraph::new(text).style(
                Style::default()
                    .fg(Color::LightRed)
                    .add_modifier(Modifier::DIM),
            ),
            footer,
        );
    }
}

enum ModalBody {
    Message(String, Color),
    SideBySide(Vec<DiffRow>),
    /// Diagram mode — renderer pulls schemas + diff from the DiffPayload
    /// off `app` directly. Keeps this enum free of large clones.
    Diagram,
}

/// One row in the side-by-side diff. `Changed` pairs a removal with the
/// addition that replaced it so both render on the same visual row.
enum DiffRow {
    /// `@@ -a,b +c,d @@` hunk header — render centered across both
    /// columns (we draw it on the left only and leave right blank).
    Hunk(String),
    /// Identical line in both versions.
    Context(String),
    /// Only present in the live schema (gets deleted).
    Removed(String),
    /// Only present in the projected schema (gets added).
    Added(String),
    /// A removal immediately followed by an addition — visually paired.
    Changed(String, String),
}

/// Parse a unified-diff blob into side-by-side rows.
///
/// We pair consecutive `-`/`+` runs greedily: the first `+` after a
/// run of `-`s consumes the first buffered `-` as its visual partner.
/// Leftover removals (more `-` than `+` in a hunk) become standalone
/// `Removed` rows.
fn parse_unified_diff(text: &str) -> Vec<DiffRow> {
    let mut rows: Vec<DiffRow> = Vec::new();
    let mut pending_removed: std::collections::VecDeque<String> = std::collections::VecDeque::new();

    let flush_removed = |rows: &mut Vec<DiffRow>, buf: &mut std::collections::VecDeque<String>| {
        while let Some(r) = buf.pop_front() {
            rows.push(DiffRow::Removed(r));
        }
    };

    for raw in text.lines() {
        // File headers and the "diff --git" line are noise in a
        // side-by-side view — peng's diff doesn't emit them, but
        // pg_dump's might leak through. Skip defensively.
        if raw.starts_with("---") || raw.starts_with("+++") || raw.starts_with("diff ") {
            flush_removed(&mut rows, &mut pending_removed);
            continue;
        }
        if raw.starts_with("@@") {
            flush_removed(&mut rows, &mut pending_removed);
            rows.push(DiffRow::Hunk(raw.to_string()));
            continue;
        }
        if let Some(rest) = raw.strip_prefix('-') {
            pending_removed.push_back(rest.to_string());
        } else if let Some(rest) = raw.strip_prefix('+') {
            if let Some(removed) = pending_removed.pop_front() {
                rows.push(DiffRow::Changed(removed, rest.to_string()));
            } else {
                rows.push(DiffRow::Added(rest.to_string()));
            }
        } else {
            flush_removed(&mut rows, &mut pending_removed);
            let body = raw.strip_prefix(' ').unwrap_or(raw).to_string();
            rows.push(DiffRow::Context(body));
        }
    }
    flush_removed(&mut rows, &mut pending_removed);
    rows
}

/// Build the two parallel Paragraph contents from the row list. Same
/// length on both sides so vertical alignment stays in sync.
fn build_side_by_side_lines(rows: &[DiffRow]) -> (Vec<Line<'static>>, Vec<Line<'static>>) {
    let mut left: Vec<Line<'static>> = Vec::with_capacity(rows.len());
    let mut right: Vec<Line<'static>> = Vec::with_capacity(rows.len());
    let removed_style = Style::default().fg(Color::White).bg(Color::Rgb(60, 20, 20));
    let added_style = Style::default().fg(Color::White).bg(Color::Rgb(20, 50, 20));
    let context_style = Style::default().fg(Color::Gray);
    let hunk_style = Style::default()
        .fg(Color::Cyan)
        .add_modifier(Modifier::BOLD);

    for row in rows {
        match row {
            DiffRow::Hunk(s) => {
                left.push(Line::from(Span::styled(format!(" {s}"), hunk_style)));
                right.push(Line::from(Span::raw("")));
            }
            DiffRow::Context(s) => {
                left.push(Line::from(Span::styled(format!("  {s}"), context_style)));
                right.push(Line::from(Span::styled(format!("  {s}"), context_style)));
            }
            DiffRow::Removed(s) => {
                left.push(Line::from(Span::styled(format!("- {s}"), removed_style)));
                right.push(Line::from(Span::raw("")));
            }
            DiffRow::Added(s) => {
                left.push(Line::from(Span::raw("")));
                right.push(Line::from(Span::styled(format!("+ {s}"), added_style)));
            }
            DiffRow::Changed(l, r) => {
                left.push(Line::from(Span::styled(format!("- {l}"), removed_style)));
                right.push(Line::from(Span::styled(format!("+ {r}"), added_style)));
            }
        }
    }
    (left, right)
}

// ─── Right panel (tabbed: Migrations | Queries) ─────────────────────────────

fn render_right_panel(f: &mut Frame, area: Rect, app: &mut App) {
    use crate::app::state::RightPanelTab;

    // Reserve 1 row for the tab bar, give the rest to the active panel.
    let split = Layout::default()
        .direction(Direction::Vertical)
        .constraints([Constraint::Length(1), Constraint::Min(0)])
        .split(area);

    // Tab bar.
    let tab_titles = vec!["  Migrations  ", "  Queries  "];
    let selected = match app.right_panel_tab {
        RightPanelTab::Migrations => 0,
        RightPanelTab::Queries => 1,
    };
    let tabs = Tabs::new(tab_titles)
        .select(selected)
        .style(Style::default().fg(Color::DarkGray))
        .highlight_style(
            Style::default()
                .fg(Color::Cyan)
                .add_modifier(Modifier::BOLD),
        )
        .divider(Span::styled("│", Style::default().fg(Color::DarkGray)));
    f.render_widget(tabs, split[0]);

    // Active panel content.
    match app.right_panel_tab {
        RightPanelTab::Migrations => render_migration_panel(f, split[1], app),
        RightPanelTab::Queries => render_query_panel(f, split[1], app),
    }
}

// ─── Migration panel ────────────────────────────────────────────────────────

/// Right-side migration panel: file tree (top) + selected file's SQL
/// (bottom). Both halves get a Block + focus-aware border. The tree is
/// a List with cursor highlight; the content is a Paragraph with
/// scroll. Read-only in this commit (edit + save in the follow-up).
fn render_migration_panel(f: &mut Frame, area: Rect, app: &mut App) {
    let split = Layout::default()
        .direction(Direction::Horizontal)
        .constraints([Constraint::Min(10), Constraint::Length(36)])
        .split(area);

    render_migration_content(f, split[0], app);
    render_migration_tree(f, split[1], app);
}

fn render_migration_tree(f: &mut Frame, area: Rect, app: &App) {
    let focused = app.focus == Focus::MigrationTree;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };

    let (title, items): (String, Vec<ListItem<'static>>) = match app.migrations.as_ref() {
        None => (
            " Migrations · loading… ".to_string(),
            vec![ListItem::new("(scanning)")],
        ),
        Some(list) if list.is_empty() => {
            // Two empty-state reasons: no dir set vs dir set but empty.
            let msg = if app.migrations_dir.is_some() {
                "(no .up.sql files in migrations dir)"
            } else {
                "(PENG_MIGRATIONS_DIR not set — launch via `peng tui`)"
            };
            (
                " Migrations ".to_string(),
                vec![ListItem::new(Line::from(Span::styled(
                    msg.to_string(),
                    Style::default().fg(Color::DarkGray),
                )))],
            )
        }
        Some(list) => {
            let applied = list.iter().filter(|m| m.applied).count();
            // DB status hint — distinguishes "DB says nothing applied"
            // (which is fine for a fresh project) from "we couldn't
            // even ask the DB" (which is why everything shows pending).
            let db_hint = match app.migrations_db_status.as_ref() {
                Some(crate::app::state::MigrationsDbStatus::Ok { .. }) | None => String::new(),
                Some(crate::app::state::MigrationsDbStatus::ConnectFailed(e)) => {
                    format!(" · DB unreachable ({})", short(e, 32))
                }
                Some(crate::app::state::MigrationsDbStatus::QueryFailed(e)) => {
                    if e.contains("does not exist") || e.contains("peng_migrations") {
                        " · peng_migrations table not yet created".into()
                    } else {
                        format!(" · DB query failed ({})", short(e, 32))
                    }
                }
            };
            let title = format!(
                " Migrations · {}/{} applied{} · `r` refresh ",
                applied,
                list.len(),
                db_hint,
            );
            let items = list
                .iter()
                .map(|m| {
                    let (glyph, glyph_style) = if m.applied {
                        ("● ", Style::default().fg(Color::LightGreen))
                    } else {
                        ("○ ", Style::default().fg(Color::DarkGray))
                    };
                    let name_style = if m.applied {
                        Style::default()
                    } else {
                        Style::default().fg(Color::DarkGray)
                    };
                    ListItem::new(Line::from(vec![
                        Span::styled(glyph.to_string(), glyph_style),
                        Span::styled(m.label(), name_style),
                    ]))
                })
                .collect();
            (title, items)
        }
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));

    let list = List::new(items).block(block).highlight_style(
        Style::default()
            .bg(Color::DarkGray)
            .fg(Color::White)
            .add_modifier(Modifier::BOLD),
    );
    let mut state = ListState::default();
    if let Some(migs) = app.migrations.as_ref() {
        if !migs.is_empty() {
            state.select(Some(app.migration_cursor.min(migs.len() - 1)));
        }
    }
    f.render_stateful_widget(list, area, &mut state);
}

fn render_migration_content(f: &mut Frame, area: Rect, app: &mut App) {
    let focused = app.focus == Focus::MigrationContent;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };

    let title: String = match app
        .migrations
        .as_ref()
        .and_then(|l| l.get(app.migration_cursor))
    {
        Some(m) => {
            // Mode hint sits up front so users know whether typing is
            // going to do anything before they start.
            let mode_hint = if m.applied {
                " · READ-ONLY · applied".to_string()
            } else {
                " · Ctrl+S to save".to_string()
            };
            let status_hint = if app.migration_status.is_empty() {
                String::new()
            } else {
                format!(" · {}", app.migration_status)
            };
            format!(" {}.up.sql{}{} ", m.label(), mode_hint, status_hint)
        }
        None => {
            if app.migration_status.is_empty() {
                " Migration content ".to_string()
            } else {
                format!(" Migration content · {} ", app.migration_status)
            }
        }
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));

    // Editor-or-error: when the last load failed, show an inline
    // message Paragraph instead of an empty textarea (less confusing
    // than "your migration is now blank").
    if let Some(err) = app.migration_load_error.as_ref() {
        let p = Paragraph::new(Line::from(Span::styled(
            format!("  {err}"),
            Style::default().fg(Color::DarkGray),
        )))
        .block(block)
        .wrap(Wrap { trim: false });
        f.render_widget(p, area);
        return;
    }

    // The textarea owns its cursor + handles its own block rendering.
    // We have to attach the block to it (otherwise the border doesn't
    // show), and toggle the visible cursor so it doesn't ghost when
    // the pane isn't focused.
    app.migration_editor.set_block(block);
    if focused {
        app.migration_editor.set_cursor_style(
            Style::default()
                .bg(Color::White)
                .fg(Color::Black)
                .add_modifier(Modifier::REVERSED),
        );
    } else {
        app.migration_editor.set_cursor_style(Style::default());
    }
    f.render_widget(&app.migration_editor, area);
}

/// Truncate `s` to at most `max` characters with a trailing `…`.
/// Used for status-line snippets where DB error messages can be long.
fn short(s: &str, max: usize) -> String {
    let count = s.chars().count();
    if count <= max {
        return s.to_string();
    }
    let mut out: String = s.chars().take(max.saturating_sub(1)).collect();
    out.push('…');
    out
}

// ─── Migration bottom-bar prompts ───────────────────────────────────────────

fn render_create_migration_bar(f: &mut Frame, area: Rect, app: &App) {
    let prompt = Span::styled(
        " New migration name ",
        Style::default()
            .bg(Color::Cyan)
            .fg(Color::Black)
            .add_modifier(Modifier::BOLD),
    );
    let input = Span::styled(
        format!(" {} ", app.new_migration_name),
        Style::default().fg(Color::Cyan),
    );
    let cursor = Span::styled("▏", Style::default().fg(Color::Cyan));
    let hint = Span::styled(
        "  (a-z 0-9 _ only · Enter create · Esc cancel)",
        Style::default().fg(Color::DarkGray),
    );
    f.render_widget(
        Paragraph::new(Line::from(vec![prompt, input, cursor, hint])),
        area,
    );
}

fn render_confirm_delete_bar(f: &mut Frame, area: Rect, app: &App) {
    let label = app
        .migrations
        .as_ref()
        .and_then(|l| l.get(app.migration_cursor))
        .map(|m| m.label())
        .unwrap_or_else(|| "?".into());
    let prompt = Span::styled(
        " Delete migration ",
        Style::default()
            .bg(Color::Red)
            .fg(Color::White)
            .add_modifier(Modifier::BOLD),
    );
    let name = Span::styled(
        format!(" {label}.{{up,down}}.sql "),
        Style::default().fg(Color::Red),
    );
    let hint = Span::styled(
        "  (y to confirm · any other key cancels)",
        Style::default().fg(Color::DarkGray),
    );
    f.render_widget(Paragraph::new(Line::from(vec![prompt, name, hint])), area);
}

// ─── Diagram drawer ─────────────────────────────────────────────────────────

/// Detail drawer that opens on the right side of the Diagram pane when
/// the user presses Enter on a selected node. Renders the same shape
/// as the Explorer's detail pane (columns + PK + indexes + FKs) so
/// styling is consistent — just sourced from the diagram's selection
/// instead of the tree's.
fn render_diagram_drawer(f: &mut Frame, area: Rect, app: &App, focused: bool) {
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };
    let title = if app.diagram_drawer_scroll > 0 {
        format!(
            " Table detail · scrolled +{} · ↑↓/PgUp/PgDn / Home / End ",
            app.diagram_drawer_scroll
        )
    } else if focused {
        " Table detail · ↑↓ scroll · Tab → diagram · Esc close ".to_string()
    } else {
        " Table detail · Tab to focus and scroll ".to_string()
    };
    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));

    // Look up the selected node's table by qualified name. If we can't
    // find it (e.g., a name mismatch), render a friendly note rather
    // than crash.
    let lines: Vec<Line<'static>> = (|| -> Option<Vec<Line<'static>>> {
        let layout = app.current_diagram_layout()?.as_ref().ok()?;
        let sel = app.diagram_selected?;
        let node = layout.nodes.get(sel)?;
        let table = app
            .schema
            .tables
            .iter()
            .find(|t| t.qualified() == node.name)?;
        let mut out = vec![Line::from(Span::styled(
            format!(" {} ", table.qualified()),
            Style::default()
                .fg(Color::Cyan)
                .add_modifier(Modifier::BOLD),
        ))];
        out.push(Line::from(""));
        out.extend(render_table_detail(&app.schema, table));
        Some(out)
    })()
    .unwrap_or_else(|| {
        vec![Line::from(Span::styled(
            "  (no table selected)",
            Style::default().fg(Color::DarkGray),
        ))]
    });

    let p = Paragraph::new(lines)
        .block(block)
        .scroll((app.diagram_drawer_scroll, 0))
        .wrap(Wrap { trim: false });
    f.render_widget(p, area);
}

// ─── Status bar + help overlay ─────────────────────────────────────────────

fn render_status(f: &mut Frame, area: Rect, view: View) {
    // Per-view keymap reminders. The shared keys (q, /, ?, d) come
    // first; view-specific ones follow.
    let mut keys: Vec<(&str, &str)> = vec![
        ("q", "quit"),
        (
            "d",
            if view == View::Diagram {
                "explorer"
            } else {
                "diagram"
            },
        ),
    ];
    match view {
        View::Explorer => {
            keys.extend([
                ("↑↓/jk", "nav"),
                ("Tab", "focus"),
                ("Shift+Enter", "run"),
                ("/", "search"),
                ("m", "migrations"),
            ]);
        }
        View::Diagram => {
            keys.extend([
                ("↑↓←→", "select"),
                ("Enter", "detail"),
                ("Tab", "focus pane"),
                ("+/-", "zoom"),
            ]);
        }
    }
    keys.push(("?", "help"));

    let mut spans: Vec<Span> = Vec::new();
    for (k, label) in keys {
        spans.push(Span::styled(
            format!(" {k} "),
            Style::default().bg(Color::Gray).fg(Color::Black),
        ));
        spans.push(Span::raw(format!(" {label}  ")));
    }
    f.render_widget(Paragraph::new(Line::from(spans)), area);
}

fn render_search_bar(f: &mut Frame, area: Rect, app: &App) {
    let prompt = Span::styled(
        " /",
        Style::default()
            .fg(Color::Black)
            .bg(Color::Yellow)
            .add_modifier(Modifier::BOLD),
    );
    let query = Span::styled(
        format!("{} ", app.search_query),
        Style::default().fg(Color::Yellow),
    );
    let cursor = Span::styled(
        "▏",
        Style::default()
            .fg(Color::Yellow)
            .add_modifier(Modifier::SLOW_BLINK),
    );
    let hint = Span::styled(
        "  (Enter: keep · Esc: cancel)",
        Style::default().fg(Color::DarkGray),
    );
    f.render_widget(
        Paragraph::new(Line::from(vec![
            prompt,
            Span::raw(" "),
            query,
            cursor,
            hint,
        ])),
        area,
    );
}

fn render_help_overlay(f: &mut Frame, area: Rect) {
    let lines: Vec<Line> = [
        Line::from(Span::styled(
            "peng-tui keymap",
            Style::default()
                .fg(Color::Cyan)
                .add_modifier(Modifier::BOLD | Modifier::UNDERLINED),
        )),
        Line::from(""),
        Line::from("  ↑ k       move cursor up"),
        Line::from("  ↓ j       move cursor down"),
        Line::from("  → l       expand / enter"),
        Line::from("  ← h       collapse / go to parent"),
        Line::from("  Enter     expand (or focus detail on leaf)"),
        Line::from("  PgUp/PgDn jump 10 rows"),
        Line::from("  Home/End  jump to start / end"),
        Line::from("  Tab       cycle focus (Tree → Detail → Editor → Results)"),
        Line::from("  Shift+Tab cycle focus backward"),
        Line::from("  Run the query in the editor — primary + fallbacks:"),
        Line::from("    Shift+Enter   PRIMARY · requires kitty keyboard protocol"),
        Line::from("                  (modern terminals: Kitty/Ghostty/WezTerm/"),
        Line::from("                   Foot/iTerm2 3.5+/Win Terminal/Warp)"),
        Line::from("    Ctrl+R        works on every terminal"),
        Line::from("    F5            works on every terminal"),
        Line::from("    Alt/Opt+Enter terminal-config-dependent"),
        Line::from("    Ctrl+Enter    terminal-config-dependent"),
        Line::from("  d         toggle Explorer ↔ Diagram"),
        Line::from("  m         open right panel → Migrations tab (close if already there)"),
        Line::from("  Shift+Q   open right panel → Queries tab (close if already there)"),
        Line::from("  [ / ]     cycle tabs in the right panel"),
        Line::from("  Shift+E   toggle editor pane visibility"),
        Line::from("  Shift+R   toggle results pane visibility"),
        Line::from("  Ctrl+P    open schema diff modal (Migrations tab)"),
        Line::from("  Esc       close diff modal"),
        Line::from("  r         refresh active right-panel tab"),
        Line::from("  Ctrl+N    (migration tree focused) create new migration"),
        Line::from("  Delete    (migration tree focused) delete selected (refuses if applied)"),
        Line::from(""),
        Line::from(Span::styled(
            "Queries tab",
            Style::default()
                .fg(Color::Cyan)
                .add_modifier(Modifier::BOLD),
        )),
        Line::from("  j/k / arrows   navigate query list"),
        Line::from("  Enter          select query → fill params (or run if no params)"),
        Line::from("  Ctrl+R / F5    run selected query"),
        Line::from("  Tab            cycle focus: list → params → …"),
        Line::from("  Esc            back to query list (from params)"),
        Line::from("  r              refresh query list from disk"),
        Line::from("  /         search (Enter: keep · Esc: cancel)"),
        Line::from("  n / N     next / previous search match"),
        Line::from(""),
        Line::from(Span::styled(
            "Diagram view",
            Style::default()
                .fg(Color::Cyan)
                .add_modifier(Modifier::BOLD),
        )),
        Line::from("  arrows / hjkl  move selection (spatial nearest)"),
        Line::from("  Enter          open / close the detail drawer"),
        Line::from("  Tab            (when drawer open) switch focus diagram ↔ drawer"),
        Line::from("    while drawer is focused:"),
        Line::from("    ↑↓ / PgUp / PgDn / Home / End  scroll drawer body"),
        Line::from("  + / -          zoom in / out  (overview ↔ medium ↔ detail)"),
        Line::from("  0              reset (auto-fit + recenter on selection)"),
        Line::from("  click          jump to Explorer with table selected"),
        Line::from(""),
        Line::from("  ?         toggle this help"),
        Line::from("  q / Esc   quit  (Ctrl-C and Ctrl-D also work)"),
        Line::from(""),
        Line::from(Span::styled(
            "(press any key to close)",
            Style::default().fg(Color::DarkGray),
        )),
    ]
    .to_vec();

    let block = Block::default()
        .title(" Help ")
        .borders(Borders::ALL)
        .border_type(BorderType::Double)
        .border_style(Style::default().fg(Color::Cyan));

    let inner = centered_rect(60, 60, area);
    f.render_widget(Clear, inner);
    f.render_widget(Paragraph::new(lines).block(block), inner);
}

// ─── Named-query panel ──────────────────────────────────────────────────────

fn render_query_panel(f: &mut Frame, area: Rect, app: &App) {
    let split = Layout::default()
        .direction(Direction::Horizontal)
        .constraints([Constraint::Min(10), Constraint::Length(36)])
        .split(area);

    render_query_params(f, split[0], app);
    render_query_list(f, split[1], app);
}

fn render_query_list(f: &mut Frame, area: Rect, app: &App) {
    use crate::app::state::Focus;
    let focused = app.focus == Focus::QueryList;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };

    let (title, items): (String, Vec<ListItem<'static>>) = match app.named_queries.as_ref() {
        None => (
            " Queries · loading… ".to_string(),
            vec![ListItem::new("(scanning)")],
        ),
        Some(list) if list.is_empty() => {
            let msg = if app.named_query_status.is_empty() {
                "(no .sql files in .peng/queries/)".to_string()
            } else {
                app.named_query_status.clone()
            };
            (
                " Queries ".to_string(),
                vec![ListItem::new(Line::from(Span::styled(
                    msg,
                    Style::default().fg(Color::DarkGray),
                )))],
            )
        }
        Some(list) => {
            let title = format!(" Queries · {} · `r` refresh ", list.len());
            let items = list
                .iter()
                .map(|q| {
                    let param_hint = if q.params.is_empty() {
                        String::new()
                    } else {
                        format!(" ({})", q.params.len())
                    };
                    let desc = if q.description.is_empty() {
                        String::new()
                    } else {
                        format!("  {}", q.description)
                    };
                    ListItem::new(Line::from(vec![
                        Span::styled(q.name.clone(), Style::default().fg(Color::White)),
                        Span::styled(param_hint, Style::default().fg(Color::DarkGray)),
                        Span::styled(desc, Style::default().fg(Color::DarkGray)),
                    ]))
                })
                .collect();
            (title, items)
        }
    };

    let block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));

    let list = List::new(items).block(block).highlight_style(
        Style::default()
            .bg(Color::DarkGray)
            .fg(Color::White)
            .add_modifier(Modifier::BOLD),
    );
    let mut state = ListState::default();
    if let Some(queries) = app.named_queries.as_ref() {
        if !queries.is_empty() {
            state.select(Some(app.query_list_cursor.min(queries.len() - 1)));
        }
    }
    f.render_stateful_widget(list, area, &mut state);
}

fn render_query_params(f: &mut Frame, area: Rect, app: &App) {
    use crate::app::state::Focus;
    let focused = app.focus == Focus::QueryParams;
    let border_color = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };

    let selected_query = app
        .named_queries
        .as_ref()
        .and_then(|l| l.get(app.query_list_cursor));

    let selected_name = selected_query.map(|q| q.name.as_str()).unwrap_or("");
    let selected_sql = selected_query.map(|q| q.sql.as_str()).unwrap_or("");

    let status_hint = if app.named_query_status.is_empty() {
        String::new()
    } else {
        format!(" · {}", app.named_query_status)
    };
    let run_hint = if focused && selected_name.is_empty() {
        String::new()
    } else if focused {
        " · Ctrl+R to run".to_string()
    } else {
        String::new()
    };
    let title = if selected_name.is_empty() {
        format!(" Query{status_hint}{run_hint} ")
    } else {
        format!(" {selected_name}{status_hint}{run_hint} ")
    };

    // Nothing selected yet — single block with placeholder.
    if selected_name.is_empty() {
        let block = Block::default()
            .title(title)
            .borders(Borders::ALL)
            .border_type(BorderType::Rounded)
            .border_style(Style::default().fg(border_color));
        let p = Paragraph::new(Line::from(Span::styled(
            "(select a query from the list →)",
            Style::default().fg(Color::DarkGray),
        )))
        .block(block)
        .wrap(Wrap { trim: false });
        f.render_widget(p, area);
        return;
    }

    // Split vertically: SQL preview on top, param form on bottom.
    // Param form height: 2 border lines + 1 per param (min 4, max 40% of area).
    let param_rows = app.query_param_inputs.len() as u16;
    let form_height = (param_rows + 2).clamp(3, area.height * 2 / 5);
    let split = Layout::default()
        .direction(Direction::Vertical)
        .constraints([Constraint::Min(4), Constraint::Length(form_height)])
        .split(area);

    // ── SQL preview pane ──────────────────────────────────────────
    let sql_block = Block::default()
        .title(title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border_color));
    let sql_lines: Vec<Line<'static>> = selected_sql
        .lines()
        .map(|l| {
            let trimmed = l.to_string();
            // Highlight @param references in the SQL.
            let mut spans: Vec<Span<'static>> = Vec::new();
            let mut rest = trimmed.as_str();
            while let Some(at) = rest.find('@') {
                if at > 0 {
                    spans.push(Span::raw(rest[..at].to_string()));
                }
                let word_end = rest[at + 1..]
                    .find(|c: char| !c.is_alphanumeric() && c != '_')
                    .map(|i| at + 1 + i)
                    .unwrap_or(rest.len());
                spans.push(Span::styled(
                    rest[at..word_end].to_string(),
                    Style::default().fg(Color::Yellow),
                ));
                rest = &rest[word_end..];
            }
            if !rest.is_empty() {
                spans.push(Span::raw(rest.to_string()));
            }
            Line::from(spans)
        })
        .collect();
    let sql_para = Paragraph::new(sql_lines)
        .block(sql_block)
        .wrap(Wrap { trim: false });
    f.render_widget(sql_para, split[0]);

    // ── Param form pane ───────────────────────────────────────────
    let form_focused = focused;
    let form_border = if form_focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };
    let form_title = if app.query_param_inputs.is_empty() {
        " (no params) ".to_string()
    } else {
        " Params ".to_string()
    };
    let form_block = Block::default()
        .title(form_title)
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(form_border));

    if app.query_param_inputs.is_empty() {
        let p = Paragraph::new(Line::from(Span::styled(
            "press Enter or Ctrl+R to run",
            Style::default().fg(Color::DarkGray),
        )))
        .block(form_block)
        .wrap(Wrap { trim: false });
        f.render_widget(p, split[1]);
        return;
    }

    let form_inner = form_block.inner(split[1]);
    f.render_widget(form_block, split[1]);

    let rows: Vec<Line<'static>> = app
        .query_param_inputs
        .iter()
        .enumerate()
        .map(|(i, p)| {
            let is_active = form_focused && i == app.query_params_cursor;
            let label_style = if is_active {
                Style::default()
                    .fg(Color::Cyan)
                    .add_modifier(Modifier::BOLD)
            } else {
                Style::default().fg(Color::White)
            };
            let hint_style = Style::default().fg(Color::DarkGray);
            let value_style = if is_active {
                Style::default().fg(Color::Yellow)
            } else {
                Style::default().fg(Color::White)
            };
            let cursor = if is_active { "▌" } else { " " };
            let type_hint = if p.type_hint.is_empty() {
                String::new()
            } else {
                format!("({})", p.type_hint)
            };
            Line::from(vec![
                Span::styled(format!("{} ", cursor), Style::default().fg(Color::Cyan)),
                Span::styled(format!("@{} ", p.name), label_style),
                Span::styled(type_hint, hint_style),
                Span::styled(": ".to_string(), hint_style),
                Span::styled(p.value.clone(), value_style),
                if is_active {
                    Span::styled("█", Style::default().fg(Color::Cyan))
                } else {
                    Span::styled("", Style::default())
                },
            ])
        })
        .collect();

    f.render_widget(Paragraph::new(rows), form_inner);
}

fn centered_rect(percent_x: u16, percent_y: u16, area: Rect) -> Rect {
    let popup_layout = Layout::default()
        .direction(Direction::Vertical)
        .constraints([
            Constraint::Percentage((100 - percent_y) / 2),
            Constraint::Percentage(percent_y),
            Constraint::Percentage((100 - percent_y) / 2),
        ])
        .split(area);
    Layout::default()
        .direction(Direction::Horizontal)
        .constraints([
            Constraint::Percentage((100 - percent_x) / 2),
            Constraint::Percentage(percent_x),
            Constraint::Percentage((100 - percent_x) / 2),
        ])
        .split(popup_layout[1])[1]
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::wire::fixtures::sqlite_schema;
    use ratatui::{backend::TestBackend, Terminal};

    fn text(lines: &[Line<'_>]) -> Vec<String> {
        lines
            .iter()
            .map(|l| l.spans.iter().map(|s| s.content.as_ref()).collect())
            .collect()
    }

    /// Index of the first line equal to `header`, and the lines after
    /// it up to the next blank line.
    fn section<'a>(lines: &'a [String], header: &str) -> &'a [String] {
        let start = lines
            .iter()
            .position(|l| l == header)
            .unwrap_or_else(|| panic!("missing section {header:?} in {lines:#?}"));
        let rest = &lines[start + 1..];
        let end = rest.iter().position(|l| l.is_empty()).unwrap_or(rest.len());
        &rest[..end]
    }

    #[test]
    fn sqlite_schema_detail_renders_columns_pk_and_fks() {
        let schema = sqlite_schema();
        let books = schema.tables.iter().find(|t| t.name == "books").unwrap();
        let lines = text(&render_table_detail(&schema, books));

        let cols = section(&lines, "Columns");
        assert_eq!(cols.len(), 3, "{cols:#?}");
        assert!(cols[0].contains("id") && cols[0].contains("INTEGER"));
        assert!(cols[0].contains("NOT NULL") && cols[0].contains("PK"));
        assert!(cols[1].contains("author_id") && cols[1].contains("NOT NULL"));
        assert!(!cols[1].contains("PK"));
        assert!(cols[2].contains("title") && cols[2].contains("TEXT"));
        assert!(cols[2].contains("DEFAULT 'untitled'"));
        assert!(!cols[2].contains("NOT NULL"));

        assert_eq!(section(&lines, "Primary key"), ["  (id)"]);
        assert_eq!(
            section(&lines, "Indexes"),
            ["  idx_books_author_id (author_id)"]
        );

        let out = section(&lines, "Foreign keys (out)");
        assert_eq!(out[0], "  main.books(author_id)  →  main.authors(id)");
        assert!(out[1].contains("ON DELETE CASCADE"));
        assert!(!lines.iter().any(|l| l == "Foreign keys (in)"));

        // The referenced table sees the same FK as incoming.
        let authors = schema.tables.iter().find(|t| t.name == "authors").unwrap();
        let lines = text(&render_table_detail(&schema, authors));
        assert_eq!(section(&lines, "Primary key"), ["  (id)"]);
        assert_eq!(
            section(&lines, "Foreign keys (in)")[0],
            "  main.books(author_id)  →  main.authors(id)"
        );
        assert!(!lines.iter().any(|l| l == "Foreign keys (out)"));
    }

    #[test]
    fn sqlite_schema_group_detail_counts_objects_in_main() {
        let mut schema = sqlite_schema();
        let lines = text(&render_schema_group_detail(&schema, "main"));
        assert_eq!(
            lines[1..],
            [
                "  2 table(s)",
                "  1 view(s)",
                "  0 function(s)",
                "  0 enum(s)"
            ]
        );
        // A blank schema field counts toward the document default
        // ("main"), not toward a "public" group that doesn't exist.
        schema.views[0].schema.clear();
        let lines = text(&render_schema_group_detail(&schema, "main"));
        assert_eq!(lines[2], "  1 view(s)");
        let lines = text(&render_schema_group_detail(&schema, "public"));
        assert_eq!(lines[2], "  0 view(s)");
    }

    fn screen(term: &Terminal<TestBackend>) -> String {
        let buf = term.backend().buffer();
        let area = buf.area;
        let mut s = String::new();
        for y in 0..area.height {
            for x in 0..area.width {
                s.push_str(buf.cell((x, y)).map(|c| c.symbol()).unwrap_or(" "));
            }
            s.push('\n');
        }
        s
    }

    #[test]
    fn sqlite_schema_explorer_renders_every_row() {
        let mut app = App::with_env(sqlite_schema(), None, None);
        // Expand everything so every node kind is reachable.
        for id in 0..app.nodes.len() {
            app.nodes[id].expanded = true;
        }
        app.recompute_visible();
        // main, Tables, authors, books, Views, book_titles.
        assert_eq!(app.visible.len(), 6);

        let mut term = Terminal::new(TestBackend::new(140, 80)).unwrap();
        let mut seen = Vec::new();
        for row in 0..app.visible.len() {
            app.cursor = row;
            term.draw(|f| draw(f, &mut app)).unwrap();
            seen.push(screen(&term));
        }
        // Cursor past the end must not panic either.
        app.move_cursor(10);
        term.draw(|f| draw(f, &mut app)).unwrap();

        let tree = &seen[0];
        assert!(tree.contains("▼ main"));
        assert!(!tree.contains("public"));
        assert!(tree.contains("Tables (2)"));
        assert!(tree.contains("Views (1)"));
        assert!(!tree.contains("Functions"));
        assert!(!tree.contains("Enums"));
        assert!(seen[0].contains("schema: main"));
        assert!(seen[2].contains(" main.authors "));
        assert!(seen[3].contains(" main.books "));
        assert!(
            seen[3].contains("main.books(author_id)  →  main.authors(id)"),
            "{}",
            seen[3]
        );
        assert!(seen[5].contains("main.book_titles (view)"));
    }
}
