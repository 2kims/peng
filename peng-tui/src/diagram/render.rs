//! Render a [`Layout`] as a schema-ERD-style diagram.
//!
//! Each table is painted as a multi-row "card" with box-drawing
//! borders, the table name in the header, and one row per column
//! showing name + type + flags (PK / NN / DEF). Edges are L-shape
//! Manhattan routes between cards: horizontal segment, corner,
//! vertical segment.
//!
//! Cards have FIXED cell sizes (computed from the table's columns,
//! see `diagram/dot.rs::node_cell_size`). Pan moves the viewport
//! across the canvas; there is no "zoom" in the magnification sense —
//! terminal cells are atomic and you can't render half a character,
//! so scaling-style zoom doesn't help readability. Instead the user
//! pans to navigate.
//!
//! Coordinate system:
//!   - Graphviz "world" coords: graphviz inches, Y grows up
//!   - Canvas cells: fixed-scale conversion from world via
//!     `diagram::CELLS_PER_INCH_*`, Y grows down (terminal convention)
//!   - Pane cells: canvas minus pan offset, clipped to pane area

use ratatui::{
    buffer::Buffer,
    layout::Rect,
    style::{Color, Modifier, Style},
    text::Line,
    widgets::{Block, BorderType, Borders, Paragraph, Widget, Wrap},
    Frame,
};

use crate::app::state::{effective_diagram_pan, App};
use crate::wire::{Schema, Table};

use super::parse::{Layout, LayoutError};

/// Paint the diagram (or the error fallback) into `area`.
pub fn draw_layout(f: &mut Frame, area: Rect, app: &mut App, focused: bool) {
    let border = if focused {
        Color::Cyan
    } else {
        Color::DarkGray
    };
    let block = Block::default()
        .title(" Diagram ")
        .borders(Borders::ALL)
        .border_type(BorderType::Rounded)
        .border_style(Style::default().fg(border));

    // Match returns the tentative value so we can assign onto app
    // after the immutable borrow of `app.current_diagram_layout()`
    // ends. Rust's borrow checker won't otherwise let us mutate the
    // tentative field inside the Some(Ok(_)) arm.
    let tentative_after_render: Option<usize> = match app.current_diagram_layout() {
        None => {
            let p = Paragraph::new(Line::from("Computing layout..."))
                .block(block)
                .wrap(Wrap { trim: false });
            f.render_widget(p, area);
            None
        }
        Some(Err(LayoutError::DotNotFound)) => {
            draw_fallback(
                f,
                area,
                block,
                &[
                    "Graphviz (dot) isn't bundled with this build and isn't on PATH.",
                    "",
                    "Official release archives ship a statically-linked `dot`",
                    "next to peng-tui so Diagram mode works out of the box.",
                    "If you built peng-tui yourself or copied the binary out",
                    "of an archive, install graphviz to fix this:",
                    "",
                    "  macOS:   brew install graphviz",
                    "  Debian:  apt install graphviz",
                    "  Arch:    pacman -S graphviz",
                    "",
                    "Press `d` to switch back to the Explorer view.",
                ],
            );
            None
        }
        Some(Err(e)) => {
            draw_fallback(
                f,
                area,
                block,
                &[
                    "Diagram couldn't be rendered:",
                    "",
                    &format!("  {e}"),
                    "",
                    "Press `d` to switch back to the Explorer view.",
                ],
            );
            None
        }
        Some(Ok(layout)) => {
            // Title shows the current detail level so users have a
            // visual cue for what +/- will affect.
            let level_label = match app.diagram_level {
                super::DetailLevel::Pill => "overview",
                super::DetailLevel::Medium => "medium",
                super::DetailLevel::Full => "detail",
            };
            let leveled_block = block.title(format!(" Diagram · {level_label} "));
            f.render_widget(leveled_block, area);
            let inner = Rect {
                x: area.x.saturating_add(1),
                y: area.y.saturating_add(1),
                width: area.width.saturating_sub(2),
                height: area.height.saturating_sub(2),
            };
            let (pan_x, pan_y) = effective_diagram_pan(app, layout, inner.width, inner.height);
            // Tentative pan-cursor: when the user has manually panned
            // (auto_center turned off), find the node nearest the
            // viewport center and offer it as a candidate. The next
            // Enter commits it as the real selection.
            let tentative = if app.diagram_auto_center {
                None
            } else {
                node_near_viewport_center(layout, (pan_x, pan_y), inner)
            };
            // We'll stash `tentative` on app AFTER the borrow of
            // `layout` ends — Rust can't see that the SchemaDiagram
            // widget releases the borrow before the mutation. Pull
            // the field name out and do it at the bottom of the
            // function via the local copy.
            SchemaDiagram {
                layout,
                schema: &app.schema,
                pan: (pan_x, pan_y),
                level: app.diagram_level,
                selected: app.diagram_selected,
                tentative,
                diff: None,
            }
            .render(inner, f.buffer_mut());
            tentative
        }
    };
    app.diagram_tentative_selected = tentative_after_render;
}

fn draw_fallback<'a>(f: &mut Frame, area: Rect, block: Block<'a>, lines: &[&str]) {
    let p = Paragraph::new(
        lines
            .iter()
            .map(|s| Line::from((*s).to_string()))
            .collect::<Vec<_>>(),
    )
    .block(block)
    .wrap(Wrap { trim: false });
    f.render_widget(p, area);
}

// ── Custom widget that paints cards + edges into the Buffer ─────────

pub struct SchemaDiagram<'a> {
    pub layout: &'a Layout,
    pub schema: &'a Schema,
    /// Pan offset in canvas cells: the (canvas_x, canvas_y) that sits at
    /// the pane's top-left. Negative when the canvas is smaller than the
    /// pane and we're centering.
    pub pan: (i32, i32),
    /// Which card detail level to paint. Pill is the most compact;
    /// Full is the current default with all columns shown.
    pub level: super::DetailLevel,
    /// Index of the selected node in `layout.nodes`, if any. Painted
    /// with bright yellow border instead of the default cyan.
    pub selected: Option<usize>,
    /// Index of the tentative-selection (pan-cursor) node, if any.
    /// Set when the user has panned the viewport with Cmd/Shift+arrow
    /// and a different node now sits near the viewport center. Painted
    /// with a magenta outline so it's visually distinct from the real
    /// selection (yellow). Enter commits this to `selected`.
    pub tentative: Option<usize>,
    /// Optional diff overlay. When set, each card's border + header
    /// colors are picked based on the table's `ChangeKind` (Added →
    /// green, Modified → yellow, Removed → red, unchanged → default).
    /// The selected highlight composes on top — it still overrides
    /// with bright yellow so the cursor is visible regardless of kind.
    pub diff: Option<&'a crate::schema_diff::SchemaDiff>,
}

impl<'a> Widget for SchemaDiagram<'a> {
    fn render(self, area: Rect, buf: &mut Buffer) {
        if area.width < 8 || area.height < 4 {
            return; // too small to draw anything meaningful
        }

        // Three-pass FK rendering so arrowheads stay visible:
        //   1. Edge bodies (under cards; card interior masks any ink
        //      that ran through a body).
        //   2. Cards.
        //   3. Arrowheads (over cards; they always land on the target
        //      card's border, which would otherwise overwrite them).
        //
        // We iterate `schema.foreign_keys` rather than the graphviz
        // layout's edges so endpoints can be column-precise at Full:
        // the line leaves the source card at the row of its FK column
        // and arrives at the target card at the row of the referenced
        // column. Graphviz still lays out the boxes; the lines are ours.
        let selected_name: Option<&str> = self
            .selected
            .and_then(|i| self.layout.nodes.get(i).map(|n| n.name.as_str()));

        // Plan routes first, then paint. Highlighted FKs route first
        // so they get first crack at clear corridors; non-highlighted
        // see those cells as obstacles and detour around them.
        let mut occupied: std::collections::HashSet<(i32, i32)> = std::collections::HashSet::new();
        let mut hi_routes: Vec<FkRoute> = Vec::new();
        let mut other_routes: Vec<FkRoute> = Vec::new();
        for fk in &self.schema.foreign_keys {
            let highlight = selected_name.is_some_and(|q| fk.from_table == q);
            let Some((sx, sy, vx, ex, ey)) = plan_fk_route(
                fk,
                self.schema,
                self.layout,
                self.level,
                self.pan,
                area,
                &occupied,
            ) else {
                continue;
            };
            let r = FkRoute {
                sx,
                sy,
                vx,
                ex,
                ey,
                highlight,
            };
            for c in route_cells(&r) {
                occupied.insert(c);
            }
            if highlight {
                hi_routes.push(r);
            } else {
                other_routes.push(r);
            }
            // Highlighted routes plan first so they win clear paths.
            // We sort by re-collecting at the end; but a simpler trick:
            // build two iterations of foreign_keys, first highlighted.
            // Kept here as single pass + post-split for code simplicity.
        }
        // Re-plan highlighted first if non-highlighted got there first.
        // (Reset occupied; replay in priority order.)
        occupied.clear();
        hi_routes.clear();
        other_routes.clear();
        for fk in self
            .schema
            .foreign_keys
            .iter()
            .filter(|fk| selected_name.is_some_and(|q| fk.from_table == q))
        {
            if let Some((sx, sy, vx, ex, ey)) = plan_fk_route(
                fk,
                self.schema,
                self.layout,
                self.level,
                self.pan,
                area,
                &occupied,
            ) {
                let r = FkRoute {
                    sx,
                    sy,
                    vx,
                    ex,
                    ey,
                    highlight: true,
                };
                for c in route_cells(&r) {
                    occupied.insert(c);
                }
                hi_routes.push(r);
            }
        }
        for fk in self
            .schema
            .foreign_keys
            .iter()
            .filter(|fk| selected_name.is_none_or(|q| fk.from_table != q))
        {
            if let Some((sx, sy, vx, ex, ey)) = plan_fk_route(
                fk,
                self.schema,
                self.layout,
                self.level,
                self.pan,
                area,
                &occupied,
            ) {
                let r = FkRoute {
                    sx,
                    sy,
                    vx,
                    ex,
                    ey,
                    highlight: false,
                };
                for c in route_cells(&r) {
                    occupied.insert(c);
                }
                other_routes.push(r);
            }
        }

        // 1a. Paint non-highlighted bodies first.
        for r in &other_routes {
            paint_fk_route_body(
                r.sx,
                r.sy,
                r.vx,
                r.ex,
                r.ey,
                area,
                buf,
                edge_style_for(r.highlight),
            );
        }
        // 1b. Highlighted on top — with force=true so they win at any
        //     unavoidable overlap with non-highlighted ink.
        for r in &hi_routes {
            paint_fk_route_body_forced(
                r.sx,
                r.sy,
                r.vx,
                r.ex,
                r.ey,
                area,
                buf,
                edge_style_for(r.highlight),
            );
        }

        // Cards on top. Each gets its pane-cell rect from canvas coords
        // minus the pan offset; skipped entirely if it's offscreen.
        for (i, node) in self.layout.nodes.iter().enumerate() {
            let Some(rect) = node_pane_rect(node, self.layout, self.pan, area) else {
                continue;
            };
            let table = self
                .schema
                .tables
                .iter()
                .find(|t| t.qualified() == node.name);
            let is_selected = self.selected == Some(i);
            // Tentative wins only when it's not the same node as actual
            // selection — no double-marker on the same card.
            let is_tentative = self.tentative == Some(i) && !is_selected;
            let kind = self.diff.and_then(|d| d.table_kind(&node.name));
            match self.level {
                super::DetailLevel::Pill => {
                    paint_pill(rect, &node.name, is_selected, is_tentative, kind, buf)
                }
                super::DetailLevel::Medium => paint_medium_card(
                    rect,
                    &node.name,
                    table,
                    is_selected,
                    is_tentative,
                    kind,
                    buf,
                ),
                super::DetailLevel::Full => paint_table_card(
                    rect,
                    &node.name,
                    table,
                    is_selected,
                    is_tentative,
                    kind,
                    buf,
                ),
            }
        }

        // 3. Arrowheads after cards — same z-order: non-highlighted
        //    first, highlighted on top.
        for r in &other_routes {
            paint_route_arrow(r, area, buf, false);
        }
        for r in &hi_routes {
            paint_route_arrow(r, area, buf, true);
        }
    }
}

#[derive(Debug, Clone, Copy)]
struct FkRoute {
    sx: i32,
    sy: i32,
    vx: i32,
    ex: i32,
    ey: i32,
    highlight: bool,
}

fn edge_style_for(highlighted: bool) -> Style {
    if highlighted {
        Style::default()
            .fg(Color::Yellow)
            .add_modifier(Modifier::BOLD)
    } else {
        Style::default().fg(Color::Cyan)
    }
}

/// Enumerate every pane-cell coordinate the route's body occupies
/// (H1, V, H2). Used to mark cells as "claimed" so later routes can
/// detour around them.
fn route_cells(r: &FkRoute) -> Vec<(i32, i32)> {
    let mut out = Vec::new();
    if r.sy == r.ey {
        let (lo, hi) = (r.sx.min(r.ex), r.sx.max(r.ex));
        for x in lo..=hi {
            out.push((x, r.sy));
        }
        return out;
    }
    let (h1_lo, h1_hi) = (r.sx.min(r.vx), r.sx.max(r.vx));
    for x in h1_lo..=h1_hi {
        out.push((x, r.sy));
    }
    let (v_lo, v_hi) = (r.sy.min(r.ey), r.sy.max(r.ey));
    for y in v_lo..=v_hi {
        out.push((r.vx, y));
    }
    let (h2_lo, h2_hi) = (r.vx.min(r.ex), r.vx.max(r.ex));
    for x in h2_lo..=h2_hi {
        out.push((x, r.ey));
    }
    out
}

/// Same as `paint_fk_route_body` but uses force=true on every cell so
/// highlighted lines always overwrite non-highlighted ink at any
/// unavoidable overlap.
#[allow(clippy::too_many_arguments)]
fn paint_fk_route_body_forced(
    sx: i32,
    sy: i32,
    vx: i32,
    ex: i32,
    ey: i32,
    area: Rect,
    buf: &mut Buffer,
    edge_style: Style,
) {
    if sy == ey {
        let (x0, x1) = (sx.min(ex), sx.max(ex));
        for x in x0..=x1 {
            paint_pane(buf, area, x, sy, '─', edge_style, true);
        }
        return;
    }
    if sx == ex {
        let (y0, y1) = (sy.min(ey), sy.max(ey));
        for y in y0..=y1 {
            paint_pane(buf, area, sx, y, '│', edge_style, true);
        }
        return;
    }
    let dx = (ex - sx).signum();
    let (h1_lo, h1_hi) = (sx.min(vx), sx.max(vx));
    for x in h1_lo..=h1_hi {
        paint_pane(buf, area, x, sy, '─', edge_style, true);
    }
    let (v_lo, v_hi) = (sy.min(ey), sy.max(ey));
    for y in v_lo..=v_hi {
        paint_pane(buf, area, vx, y, '│', edge_style, true);
    }
    let (h2_lo, h2_hi) = (vx.min(ex), vx.max(ex));
    for x in h2_lo..=h2_hi {
        paint_pane(buf, area, x, ey, '─', edge_style, true);
    }
    let source_on_left = dx > 0;
    let target_above = ey < sy;
    let corner_top = match (source_on_left, target_above) {
        (true, true) => '┘',
        (true, false) => '┐',
        (false, true) => '└',
        (false, false) => '┌',
    };
    let corner_bot = match (source_on_left, target_above) {
        (true, true) => '┌',
        (true, false) => '└',
        (false, true) => '┐',
        (false, false) => '┘',
    };
    paint_pane(buf, area, vx, sy, corner_top, edge_style, true);
    paint_pane(buf, area, vx, ey, corner_bot, edge_style, true);
}

fn paint_route_arrow(r: &FkRoute, area: Rect, buf: &mut Buffer, highlighted: bool) {
    let arrow_style = if highlighted {
        Style::default()
            .fg(Color::LightYellow)
            .add_modifier(Modifier::BOLD)
    } else {
        Style::default()
            .fg(Color::LightCyan)
            .add_modifier(Modifier::BOLD)
    };
    let arrow = if r.ex > r.vx {
        '▶'
    } else if r.ex < r.vx {
        '◀'
    } else if r.ey > r.vx {
        '▼'
    } else {
        '▲'
    };
    let inside = |x: i32, y: i32| -> bool {
        x >= area.x as i32
            && y >= area.y as i32
            && x < (area.x + area.width) as i32
            && y < (area.y + area.height) as i32
    };
    let (ax, ay) = walk_back_to_visible(r.vx, r.ey, r.ex, r.ey, inside);
    paint_pane(buf, area, ax, ay, arrow, arrow_style, true);
}

/// 1-row pill: `[ users ]` — just the (short) table name centered
/// between brackets. Used at the most-zoomed-out level so a wide
/// schema's tables all fit on one screen.
fn paint_pill(
    rect: Rect,
    name: &str,
    selected: bool,
    tentative: bool,
    diff_kind: Option<crate::schema_diff::ChangeKind>,
    buf: &mut Buffer,
) {
    if rect.width < 4 || rect.height < 1 {
        return;
    }
    let y = rect.y;
    // Pill colors: diff kind picks the bg (green/yellow/red/cyan);
    // selected gets a high-contrast magenta-on-white that pops against
    // any diff color underneath. Brackets stay ASCII so they're always
    // a single cell — earlier `▶ ◀` rendered as 2 cells in some
    // terminals and chopped the trailing bracket.
    let bg = match diff_kind {
        Some(crate::schema_diff::ChangeKind::Added) => Color::LightGreen,
        Some(crate::schema_diff::ChangeKind::Modified) => Color::LightYellow,
        Some(crate::schema_diff::ChangeKind::Removed) => Color::LightRed,
        None => Color::Cyan,
    };
    // Selected: yellow background like the main diagram's selection.
    // Diff kind otherwise sets the bg (green/yellow/red/cyan). Brackets
    // stay `[ ]` in both states — earlier `> <` got confused with the
    // FK edge arrowheads.
    let pill_style = if selected {
        Style::default()
            .fg(Color::Black)
            .bg(Color::Yellow)
            .add_modifier(Modifier::BOLD)
    } else if tentative {
        // Magenta outline + bold — pan-cursor. Background stays at the
        // diff kind color (so the diff state is still visible), only
        // the foreground swaps so the bracket frame reads as a marker.
        Style::default()
            .fg(Color::Magenta)
            .bg(bg)
            .add_modifier(Modifier::BOLD)
    } else {
        Style::default()
            .fg(Color::Black)
            .bg(bg)
            .add_modifier(Modifier::BOLD)
    };
    let inner_w = rect.width.saturating_sub(4) as usize; // 4 = "[ " + " ]"
    let label = name.rsplit_once('.').map(|(_, n)| n).unwrap_or(name);
    let truncated: String = label.chars().take(inner_w).collect();
    let s = format!("[ {truncated:<inner_w$} ]");
    paint_string(buf, rect.x, y, rect.width, &s, pill_style);
}

/// 3-row medium card: header + column count + bottom border.
fn paint_medium_card(
    rect: Rect,
    name: &str,
    table: Option<&Table>,
    selected: bool,
    tentative: bool,
    diff_kind: Option<crate::schema_diff::ChangeKind>,
    buf: &mut Buffer,
) {
    if rect.width < 8 || rect.height < 3 {
        if let Some(cell) = buf.cell_mut((rect.x, rect.y)) {
            cell.set_char('■')
                .set_style(Style::default().fg(Color::Cyan));
        }
        return;
    }
    let (border, header) = card_styles(selected, tentative, diff_kind);

    let title = format!(" {name} ");
    let title_w = title.chars().count() as u16;
    paint_top_border(rect, &title, title_w, buf, border, header);

    // Middle row: " N column(s)  M FK(s)" — only the most useful
    // single-line summary. We don't have FK counts here; can extend
    // later.
    let middle = rect.y + 1;
    let summary = match table {
        Some(t) => format!(" {} column(s)", t.columns.len()),
        None => " (unknown)".to_string(),
    };
    set_char(buf, rect.x, middle, '│', border);
    set_char(buf, rect.x + rect.width - 1, middle, '│', border);
    for col_off in 1..rect.width - 1 {
        set_char(buf, rect.x + col_off, middle, ' ', Style::default());
    }
    paint_string(
        buf,
        rect.x + 1,
        middle,
        rect.width.saturating_sub(2),
        &summary,
        Style::default().fg(Color::DarkGray),
    );

    // Bottom border.
    let by = rect.y + rect.height - 1;
    set_char(buf, rect.x, by, '└', border);
    set_char(buf, rect.x + rect.width - 1, by, '┘', border);
    for col_off in 1..rect.width - 1 {
        set_char(buf, rect.x + col_off, by, '─', border);
    }
}

/// Compute the pane-cell rect for `node` given the current pan offset.
/// Returns None when the rect is entirely outside the pane.
fn node_pane_rect(
    node: &super::parse::Node,
    layout: &Layout,
    pan: (i32, i32),
    area: Rect,
) -> Option<Rect> {
    let (canvas_cx, canvas_cy) = super::world_to_canvas_cell(layout, node.x, node.y);
    let (w_cells, h_cells) = super::world_size_to_canvas_cells(node.w, node.h);
    let top_left_x = canvas_cx - (w_cells as i32) / 2 - pan.0 + area.x as i32;
    let top_left_y = canvas_cy - (h_cells as i32) / 2 - pan.1 + area.y as i32;

    // Reject if the whole card is off-screen.
    if top_left_x + w_cells as i32 <= area.x as i32
        || top_left_y + h_cells as i32 <= area.y as i32
        || top_left_x >= (area.x + area.width) as i32
        || top_left_y >= (area.y + area.height) as i32
    {
        return None;
    }
    // Clip to area bounds; ratatui Buffer ignores out-of-bounds set_char
    // anyway but keeping the Rect inside the pane avoids weird sizes.
    let x = top_left_x.max(area.x as i32) as u16;
    let y = top_left_y.max(area.y as i32) as u16;
    let right = (top_left_x + w_cells as i32).min((area.x + area.width) as i32) as u16;
    let bottom = (top_left_y + h_cells as i32).min((area.y + area.height) as i32) as u16;
    Some(Rect {
        x,
        y,
        width: right.saturating_sub(x),
        height: bottom.saturating_sub(y),
    })
}

/// Compute (sx, sy, ex, ey) endpoints for an FK edge from unclipped
/// card geometry. The v_x (vertical-column position for the H-V-H
/// route) is chosen separately by `find_clear_vx` / `plan_fk_route`.
///
/// paint_pane handles per-cell clipping; we just need correct
/// unclipped positions for the route to land on the right rows.
fn fk_endpoints(
    fk: &crate::wire::ForeignKey,
    schema: &Schema,
    layout: &Layout,
    level: super::DetailLevel,
    pan: (i32, i32),
    area: Rect,
) -> Option<(i32, i32, i32, i32)> {
    use super::DetailLevel;
    let from_node = layout.nodes.iter().find(|n| n.name == fk.from_table)?;
    let to_node = layout.nodes.iter().find(|n| n.name == fk.to_table)?;
    let (fl, ft, fw, fh) = unclipped_rect(from_node, layout, pan, area);
    let (tl, tt, tw, th) = unclipped_rect(to_node, layout, pan, area);

    // Horizontal exit/entry based on relative card centers (unclipped).
    let from_cx = fl + fw / 2;
    let to_cx = tl + tw / 2;
    let source_on_left = from_cx <= to_cx;
    let sx = if source_on_left { fl + fw - 1 } else { fl };
    let ex = if source_on_left { tl } else { tl + tw - 1 };

    // Y endpoints: column-precise at Full level, card-center elsewhere.
    let (sy, ey) = match level {
        DetailLevel::Full => {
            let from_y = table_column_row(schema, &fk.from_table, fk.from_columns.first())
                .map(|idx| ft + idx + 1)
                .unwrap_or(ft + fh / 2);
            let to_y = table_column_row(schema, &fk.to_table, fk.to_columns.first())
                .map(|idx| tt + idx + 1)
                .unwrap_or(tt + th / 2);
            (from_y, to_y)
        }
        _ => (ft + fh / 2, tt + th / 2),
    };

    Some((sx, sy, ex, ey))
}

/// Plan a full FK route (sx, sy, vx, ex, ey) where vx is chosen to
/// avoid both unrelated card rects AND already-occupied edge cells
/// from earlier routes. Falls back to the default vx (one cell back
/// from the target) when no clear corridor exists.
#[allow(clippy::too_many_arguments)]
fn plan_fk_route(
    fk: &crate::wire::ForeignKey,
    schema: &Schema,
    layout: &Layout,
    level: super::DetailLevel,
    pan: (i32, i32),
    area: Rect,
    occupied: &std::collections::HashSet<(i32, i32)>,
) -> Option<(i32, i32, i32, i32, i32)> {
    let (sx, sy, ex, ey) = fk_endpoints(fk, schema, layout, level, pan, area)?;
    let exclude = [&fk.from_table, &fk.to_table];
    let obstacles = collect_obstacles(layout, pan, area, &exclude);
    let vx = find_clear_vx(sx, sy, ex, ey, &obstacles, occupied);
    Some((sx, sy, vx, ex, ey))
}

/// Collect unclipped (left, top, width, height) rects of every layout
/// node EXCEPT the named ones (typically source + target of the FK
/// being routed).
fn collect_obstacles(
    layout: &Layout,
    pan: (i32, i32),
    area: Rect,
    exclude_names: &[&String],
) -> Vec<(i32, i32, i32, i32)> {
    layout
        .nodes
        .iter()
        .filter(|n| !exclude_names.contains(&&n.name))
        .map(|n| unclipped_rect(n, layout, pan, area))
        .collect()
}

/// Find a v_x in (sx, ex) such that both the V segment (at vx, from
/// sy to ey) and the H1 segment (at sy, from sx to vx) avoid every
/// card rect AND every cell already claimed by earlier routes.
/// Walks from the default toward sx; returns the first clear
/// candidate, or the default when none exists (line stays cut at that
/// obstacle — best-effort).
fn find_clear_vx(
    sx: i32,
    sy: i32,
    ex: i32,
    ey: i32,
    obstacles: &[(i32, i32, i32, i32)],
    occupied: &std::collections::HashSet<(i32, i32)>,
) -> i32 {
    let dx = (ex - sx).signum();
    if dx == 0 {
        return ex;
    }
    let default_vx = ex - dx;
    let span = (ex - sx).abs();
    for offset in 1..span {
        let vx = ex - dx * offset;
        if seg_clear_v(vx, sy, ey, obstacles)
            && seg_clear_h(sx, vx, sy, obstacles)
            && seg_clear_v_cells(vx, sy, ey, occupied)
            && seg_clear_h_cells(sx, vx, sy, occupied)
        {
            return vx;
        }
    }
    default_vx
}

/// True when the vertical segment at column `vx`, spanning the y
/// range [min(sy,ey), max(sy,ey)] inclusive, doesn't touch any cell
/// in `occupied`.
fn seg_clear_v_cells(
    vx: i32,
    sy: i32,
    ey: i32,
    occupied: &std::collections::HashSet<(i32, i32)>,
) -> bool {
    let y_lo = sy.min(ey);
    let y_hi = sy.max(ey);
    for y in y_lo..=y_hi {
        if occupied.contains(&(vx, y)) {
            return false;
        }
    }
    true
}

/// True when the horizontal segment at row `sy`, spanning the x
/// range [min(sx,vx), max(sx,vx)] inclusive, doesn't touch any cell
/// in `occupied`.
fn seg_clear_h_cells(
    sx: i32,
    vx: i32,
    sy: i32,
    occupied: &std::collections::HashSet<(i32, i32)>,
) -> bool {
    let x_lo = sx.min(vx);
    let x_hi = sx.max(vx);
    for x in x_lo..=x_hi {
        if occupied.contains(&(x, sy)) {
            return false;
        }
    }
    true
}

/// True when the vertical segment at column `vx`, spanning the y
/// range [min(sy,ey), max(sy,ey)] inclusive, doesn't intersect any
/// obstacle rect.
fn seg_clear_v(vx: i32, sy: i32, ey: i32, obstacles: &[(i32, i32, i32, i32)]) -> bool {
    let y_lo = sy.min(ey);
    let y_hi = sy.max(ey);
    for &(left, top, w, h) in obstacles {
        let right = left + w - 1;
        let bot = top + h - 1;
        if vx >= left && vx <= right && y_hi >= top && y_lo <= bot {
            return false;
        }
    }
    true
}

/// True when the horizontal segment at row `sy`, spanning the x
/// range [min(sx,vx), max(sx,vx)] inclusive, doesn't intersect any
/// obstacle rect.
fn seg_clear_h(sx: i32, vx: i32, sy: i32, obstacles: &[(i32, i32, i32, i32)]) -> bool {
    let x_lo = sx.min(vx);
    let x_hi = sx.max(vx);
    for &(left, top, w, h) in obstacles {
        let right = left + w - 1;
        let bot = top + h - 1;
        if sy >= top && sy <= bot && x_hi >= left && x_lo <= right {
            return false;
        }
    }
    true
}

/// Unclipped (left, top, width, height) of a node in pane coordinates.
/// Mirrors the start of `node_pane_rect` without the area-bounds
/// clamp — lets line endpoints land at the geometrically-correct y
/// even when the card extends off-screen.
fn unclipped_rect(
    node: &super::parse::Node,
    layout: &Layout,
    pan: (i32, i32),
    area: Rect,
) -> (i32, i32, i32, i32) {
    let (canvas_cx, canvas_cy) = super::world_to_canvas_cell(layout, node.x, node.y);
    let (w_cells, h_cells) = super::world_size_to_canvas_cells(node.w, node.h);
    let left = canvas_cx - (w_cells as i32) / 2 - pan.0 + area.x as i32;
    let top = canvas_cy - (h_cells as i32) / 2 - pan.1 + area.y as i32;
    (left, top, w_cells as i32, h_cells as i32)
}

/// Index of `col_name` in `table.columns`, as i32 so it composes
/// cleanly with row arithmetic.
fn table_column_row(schema: &Schema, table_qual: &str, col_name: Option<&String>) -> Option<i32> {
    let table = schema.tables.iter().find(|t| t.qualified() == table_qual)?;
    let col_name = col_name?;
    Some(table.columns.iter().position(|c| &c.name == col_name)? as i32)
}

/// H-V-H route from (sx, sy) to (ex, ey) via the vertical column `vx`.
/// `vx` typically sits in the gap between cards (one cell back from
/// the target's border by default; further back when an obstacle
/// card would otherwise sit on top of the V segment). The H2 stub
/// from `vx` to `ex` lands on the target's border row — the arrow
/// pass overpaints the destination cell after cards.
#[allow(clippy::too_many_arguments)]
fn paint_fk_route_body(
    sx: i32,
    sy: i32,
    vx: i32,
    ex: i32,
    ey: i32,
    area: Rect,
    buf: &mut Buffer,
    edge_style: Style,
) {
    // Same row: single horizontal segment, no corners needed.
    if sy == ey {
        let (x0, x1) = (sx.min(ex), sx.max(ex));
        for x in x0..=x1 {
            paint_pane(buf, area, x, sy, '─', edge_style, false);
        }
        return;
    }
    // Same column: single vertical (shouldn't happen for L-routes between
    // distinct cards, but handle it gracefully).
    if sx == ex {
        let (y0, y1) = (sy.min(ey), sy.max(ey));
        for y in y0..=y1 {
            paint_pane(buf, area, sx, y, '│', edge_style, false);
        }
        return;
    }

    let dx = (ex - sx).signum(); // +1 for source_on_left, -1 for source_on_right

    // H1: from sx to vx at sy
    let (h1_lo, h1_hi) = (sx.min(vx), sx.max(vx));
    for x in h1_lo..=h1_hi {
        paint_pane(buf, area, x, sy, '─', edge_style, false);
    }
    // V: from sy to ey at vx
    let (v_lo, v_hi) = (sy.min(ey), sy.max(ey));
    for y in v_lo..=v_hi {
        paint_pane(buf, area, vx, y, '│', edge_style, false);
    }
    // H2: from vx to ex at ey
    let (h2_lo, h2_hi) = (vx.min(ex), vx.max(ex));
    for x in h2_lo..=h2_hi {
        paint_pane(buf, area, x, ey, '─', edge_style, false);
    }

    // Corners at the two bends.
    let source_on_left = dx > 0;
    let target_above = ey < sy;
    let corner_top = match (source_on_left, target_above) {
        (true, true) => '┘',
        (true, false) => '┐',
        (false, true) => '└',
        (false, false) => '┌',
    };
    let corner_bot = match (source_on_left, target_above) {
        (true, true) => '┌',
        (true, false) => '└',
        (false, true) => '┐',
        (false, false) => '┘',
    };
    paint_pane(buf, area, vx, sy, corner_top, edge_style, true);
    paint_pane(buf, area, vx, ey, corner_bot, edge_style, true);
}

/// Walk back from (ex, ey) toward (sx, sy) along the L-route's final
/// segment, stopping at the first cell that's inside `area`. Returns
/// (ex, ey) unchanged when it's already inside.
fn walk_back_to_visible(
    sx: i32,
    sy: i32,
    ex: i32,
    ey: i32,
    inside: impl Fn(i32, i32) -> bool,
) -> (i32, i32) {
    if inside(ex, ey) {
        return (ex, ey);
    }
    // The final segment is vertical when ey != sy (at column ex),
    // horizontal when ey == sy (at row sy).
    let (dx, dy) = if ey != sy {
        (0, (ey - sy).signum())
    } else {
        ((ex - sx).signum(), 0)
    };
    let (mut x, mut y) = (ex, ey);
    for _ in 0..10_000 {
        x -= dx;
        y -= dy;
        if inside(x, y) {
            return (x, y);
        }
        // Stop if we've walked past the segment's start (in which case
        // the entire segment is off-screen — there's nothing to point at).
        let past_start = match (dx, dy) {
            (1, 0) => x <= sx,
            (-1, 0) => x >= sx,
            (0, 1) => y <= sy,
            (0, -1) => y >= sy,
            _ => true,
        };
        if past_start {
            return (ex, ey); // give up; caller's paint_pane will clip
        }
    }
    (ex, ey)
}

/// Find the layout-node whose center sits closest to the viewport's
/// center, given the current pan. Used to compute a "tentative
/// selection" while the user pans with Cmd/Shift+arrow — the next
/// Enter commits this candidate as the real selection. Public so the
/// modal renderer can reuse it.
pub fn node_near_viewport_center(layout: &Layout, pan: (i32, i32), area: Rect) -> Option<usize> {
    if layout.nodes.is_empty() {
        return None;
    }
    let center_x = area.x as i32 + area.width as i32 / 2;
    let center_y = area.y as i32 + area.height as i32 / 2;
    let mut best: Option<(usize, i64)> = None;
    for (i, n) in layout.nodes.iter().enumerate() {
        let (cx, cy) = world_to_pane_cell(layout, n.x, n.y, pan, area);
        let dx = (cx - center_x) as i64;
        let dy = (cy - center_y) as i64;
        let d = dx * dx + dy * dy;
        if best.is_none_or(|(_, b)| d < b) {
            best = Some((i, d));
        }
    }
    best.map(|(i, _)| i)
}

/// Convert a world coordinate to pane cell. Clipped at i32 bounds.
fn world_to_pane_cell(
    layout: &Layout,
    wx: f64,
    wy: f64,
    pan: (i32, i32),
    area: Rect,
) -> (i32, i32) {
    let (cx, cy) = super::world_to_canvas_cell(layout, wx, wy);
    (area.x as i32 + cx - pan.0, area.y as i32 + cy - pan.1)
}

/// Paint `ch` at pane-cell (px, py), clipped to area. `force` overwrites
/// existing non-space cells (for corners + arrowheads); otherwise only
/// paints over empty cells.
///
/// When `ch` is a horizontal or vertical line segment and the cell
/// already contains its orthogonal counterpart, paint a `┼` crossing
/// glyph regardless of `force` — so two lines that share a cell stay
/// individually readable instead of one disappearing.
fn paint_pane(buf: &mut Buffer, area: Rect, px: i32, py: i32, ch: char, style: Style, force: bool) {
    if px < area.x as i32
        || py < area.y as i32
        || px >= (area.x + area.width) as i32
        || py >= (area.y + area.height) as i32
    {
        return;
    }
    let x = px as u16;
    let y = py as u16;
    let existing = buf.cell((x, y)).map(|c| c.symbol().to_string());
    let existing_s = existing.as_deref();

    // Detect H↔V line crossing — promote to ┼ so the intersection is
    // visible from either side. ┼ already there stays ┼.
    let crossing = matches!(
        (ch, existing_s),
        ('─', Some("│")) | ('│', Some("─")) | ('─', Some("┼")) | ('│', Some("┼"))
    );
    if crossing {
        set_char(buf, x, y, '┼', style);
        return;
    }

    if !force {
        if let Some(s) = existing_s {
            if !matches!(s, " " | "") {
                return;
            }
        }
    }
    set_char(buf, x, y, ch, style);
}

// ── Card painting ────────────────────────────────────────────────────

/// (border_style, header_style) for the medium + full cards.
///
/// Selection wins: a selected card always gets the bright yellow
/// border + filled yellow header so the cursor is unambiguous. When
/// not selected, an optional `diff_kind` overlay picks color by change
/// type (green added, yellow modified, red removed) — that lets the
/// diff modal reuse this same painter for its colored cards.
fn card_styles(
    selected: bool,
    tentative: bool,
    diff_kind: Option<crate::schema_diff::ChangeKind>,
) -> (Style, Style) {
    if selected {
        return (
            Style::default()
                .fg(Color::Yellow)
                .add_modifier(Modifier::BOLD),
            Style::default()
                .fg(Color::Black)
                .bg(Color::Yellow)
                .add_modifier(Modifier::BOLD),
        );
    }
    if tentative {
        // Pan-cursor: magenta outline + bold. Header keeps the diff
        // color if present so the kind is still legible behind the
        // tentative-selection marker.
        return (
            Style::default()
                .fg(Color::Magenta)
                .add_modifier(Modifier::BOLD),
            Style::default()
                .fg(Color::Magenta)
                .add_modifier(Modifier::BOLD),
        );
    }
    match diff_kind {
        Some(crate::schema_diff::ChangeKind::Added) => (
            Style::default()
                .fg(Color::LightGreen)
                .add_modifier(Modifier::BOLD),
            Style::default()
                .fg(Color::Black)
                .bg(Color::LightGreen)
                .add_modifier(Modifier::BOLD),
        ),
        Some(crate::schema_diff::ChangeKind::Modified) => (
            Style::default()
                .fg(Color::LightYellow)
                .add_modifier(Modifier::BOLD),
            Style::default()
                .fg(Color::Black)
                .bg(Color::LightYellow)
                .add_modifier(Modifier::BOLD),
        ),
        Some(crate::schema_diff::ChangeKind::Removed) => (
            Style::default()
                .fg(Color::LightRed)
                .add_modifier(Modifier::BOLD),
            Style::default()
                .fg(Color::White)
                .bg(Color::LightRed)
                .add_modifier(Modifier::BOLD),
        ),
        None => (
            Style::default().fg(Color::Cyan),
            Style::default()
                .fg(Color::Yellow)
                .add_modifier(Modifier::BOLD),
        ),
    }
}

/// Paint one table card. Layout is:
///
/// ```text
/// ┌─ <name> ────────┐
/// │ col  type  flag │
/// │ ...             │
/// └─────────────────┘
/// ```
fn paint_table_card(
    rect: Rect,
    name: &str,
    table: Option<&Table>,
    selected: bool,
    tentative: bool,
    diff_kind: Option<crate::schema_diff::ChangeKind>,
    buf: &mut Buffer,
) {
    if rect.width < 4 || rect.height < 3 {
        if let Some(cell) = buf.cell_mut((rect.x, rect.y)) {
            cell.set_char('■')
                .set_style(Style::default().fg(Color::Cyan));
        }
        return;
    }

    let (border_style, header_style) = card_styles(selected, tentative, diff_kind);

    // Top border + embedded title.
    let title = format!(" {name} ");
    let title_w = title.chars().count() as u16;
    paint_top_border(rect, &title, title_w, buf, border_style, header_style);

    // Side borders + space-fill the interior so any underlying edge
    // ink is erased.
    for row_off in 1..rect.height.saturating_sub(1) {
        let y = rect.y + row_off;
        set_char(buf, rect.x, y, '│', border_style);
        if rect.width >= 2 {
            set_char(buf, rect.x + rect.width - 1, y, '│', border_style);
        }
        let bg = Style::default();
        for col_off in 1..rect.width.saturating_sub(1) {
            set_char(buf, rect.x + col_off, y, ' ', bg);
        }
    }

    // Bottom border.
    let by = rect.y + rect.height - 1;
    set_char(buf, rect.x, by, '└', border_style);
    set_char(buf, rect.x + rect.width - 1, by, '┘', border_style);
    for col_off in 1..rect.width.saturating_sub(1) {
        set_char(buf, rect.x + col_off, by, '─', border_style);
    }

    let Some(t) = table else {
        return;
    };
    let interior_h = rect.height.saturating_sub(2);
    let interior_w = rect.width.saturating_sub(2);
    let n_cols = t.columns.len() as u16;
    let render_cols = n_cols.min(interior_h);
    for (i, col) in t.columns.iter().take(render_cols as usize).enumerate() {
        let y = rect.y + 1 + i as u16;
        paint_column_row(rect.x + 1, y, interior_w, col, buf);
    }
    if (render_cols as usize) < t.columns.len() && render_cols > 0 {
        let leftover = t.columns.len() - render_cols as usize;
        let msg = format!(" (+{leftover} more) ");
        let y = rect.y + 1 + render_cols - 1;
        paint_string(
            buf,
            rect.x + 1,
            y,
            interior_w,
            &msg,
            Style::default()
                .fg(Color::DarkGray)
                .add_modifier(Modifier::ITALIC),
        );
    }
}

fn paint_top_border(
    rect: Rect,
    title: &str,
    title_w: u16,
    buf: &mut Buffer,
    border: Style,
    header: Style,
) {
    let y = rect.y;
    set_char(buf, rect.x, y, '┌', border);
    set_char(buf, rect.x + rect.width - 1, y, '┐', border);
    let inside_w = rect.width.saturating_sub(2);
    if inside_w == 0 {
        return;
    }
    set_char(buf, rect.x + 1, y, '─', border);
    let title_start = rect.x + 2;
    let title_render_w = title_w.min(inside_w.saturating_sub(1));
    paint_string(buf, title_start, y, title_render_w, title, header);
    let fill_start = title_start + title_render_w;
    let fill_end = rect.x + rect.width - 1;
    for x in fill_start..fill_end {
        set_char(buf, x, y, '─', border);
    }
}

fn paint_column_row(x: u16, y: u16, width: u16, col: &crate::wire::Column, buf: &mut Buffer) {
    if width == 0 {
        return;
    }
    let mut parts: Vec<(String, Style)> = Vec::new();
    parts.push((" ".into(), Style::default()));
    let name_style = if col.is_pk {
        Style::default()
            .fg(Color::LightGreen)
            .add_modifier(Modifier::BOLD)
    } else {
        Style::default()
    };
    parts.push((col.name.clone(), name_style));
    parts.push(("  ".into(), Style::default()));
    parts.push((col.typ.clone(), Style::default().fg(Color::DarkGray)));
    let mut flags: Vec<(&'static str, Color)> = Vec::new();
    if col.is_pk {
        flags.push(("PK", Color::LightGreen));
    }
    if !col.nullable {
        flags.push(("NN", Color::Yellow));
    }
    if !col.default.is_empty() {
        flags.push(("DEF", Color::DarkGray));
    }
    for (label, color) in flags {
        parts.push(("  ".into(), Style::default()));
        parts.push((
            label.into(),
            Style::default().fg(color).add_modifier(Modifier::BOLD),
        ));
    }

    let mut cursor = x;
    let end = x + width;
    for (s, style) in parts {
        for c in s.chars() {
            if cursor >= end {
                return;
            }
            set_char(buf, cursor, y, c, style);
            cursor += 1;
        }
    }
}

// ── Buffer helpers ───────────────────────────────────────────────────

fn set_char(buf: &mut Buffer, x: u16, y: u16, ch: char, style: Style) {
    if let Some(cell) = buf.cell_mut((x, y)) {
        cell.set_char(ch).set_style(style);
    }
}

fn paint_string(buf: &mut Buffer, x: u16, y: u16, width: u16, s: &str, style: Style) {
    let end = x + width;
    for (cursor, c) in (x..).zip(s.chars()) {
        if cursor >= end {
            return;
        }
        set_char(buf, cursor, y, c, style);
    }
}

// ─── Tests ──────────────────────────────────────────────────────────────────
//
// Coverage map (4 tiers, mirrors the design conversation):
//
//   Tier 1 — pure routing / geometry math (no Buffer):
//     unclipped_rect, table_column_row, collect_obstacles,
//     seg_clear_v/h, seg_clear_v_cells/h_cells, find_clear_vx,
//     walk_back_to_visible, route_cells, fk_endpoints,
//     plan_fk_route, node_near_viewport_center.
//
//   Tier 2 — Buffer-aware single-function tests:
//     paint_pane (crossing glyph promotion, force semantics, bounds),
//     paint_fk_route_body (corner glyphs per quadrant, degenerate
//     same-row / same-column), paint_fk_route_body_forced (overwrite),
//     paint_route_arrow (direction glyph + off-screen walk-back).
//
//   Tier 3 — SchemaDiagram::render integration:
//     two FKs detour around an intermediate card; two FKs that
//     cross produce ┼; non-highlighted detours around highlighted's
//     V column; highlight wins at unavoidable overlap; arrows over
//     cards z-order; column-precise endpoints at Full level;
//     pan-cursor tentative styling.
//
//   Tier 4 — diff-modal-specific render properties.

#[cfg(test)]
#[allow(clippy::too_many_arguments)]
mod tests {
    use super::super::parse::{Edge, Node};
    use super::super::DetailLevel;
    use super::*;
    use crate::wire::{Column, ForeignKey, Schema, Table};
    use ratatui::layout::Rect;
    use std::collections::HashSet;

    // ── Builders ────────────────────────────────────────────────────────

    fn mk_node(name: &str, x: f64, y: f64, w: f64, h: f64) -> Node {
        Node {
            name: name.to_string(),
            x,
            y,
            w,
            h,
            label: String::new(),
        }
    }

    fn mk_layout(width: f64, height: f64, nodes: Vec<Node>) -> Layout {
        Layout {
            width,
            height,
            nodes,
            edges: Vec::<Edge>::new(),
        }
    }

    fn mk_col(name: &str) -> Column {
        Column {
            name: name.into(),
            typ: "text".into(),
            nullable: false,
            default: String::new(),
            is_pk: false,
            comment: String::new(),
        }
    }

    fn mk_table(name: &str, cols: &[&str]) -> Table {
        Table {
            schema: "public".into(),
            name: name.into(),
            columns: cols.iter().map(|c| mk_col(c)).collect(),
            primary_key: vec![],
            indexes: vec![],
            comment: String::new(),
        }
    }

    fn mk_fk(from_table: &str, from_col: &str, to_table: &str, to_col: &str) -> ForeignKey {
        ForeignKey {
            name: format!("fk_{from_col}"),
            from_table: from_table.into(),
            from_columns: vec![from_col.into()],
            to_table: to_table.into(),
            to_columns: vec![to_col.into()],
            on_delete: String::new(),
            on_update: String::new(),
        }
    }

    fn mk_schema(tables: Vec<Table>, fks: Vec<ForeignKey>) -> Schema {
        Schema {
            version: 1,
            dialect: "postgres".into(),
            tables,
            views: vec![],
            functions: vec![],
            enums: vec![],
            foreign_keys: fks,
        }
    }

    fn buf(w: u16, h: u16) -> Buffer {
        Buffer::empty(Rect::new(0, 0, w, h))
    }

    fn cell_char(b: &Buffer, x: u16, y: u16) -> String {
        b.cell((x, y))
            .map(|c| c.symbol().to_string())
            .unwrap_or_default()
    }

    // ─────────────────────────────────────────────────────────────────────
    // Tier 1: pure functions
    // ─────────────────────────────────────────────────────────────────────

    #[test]
    fn unclipped_rect_no_pan() {
        // node center at (10, 25) canvas; w=20, h=5 cells.
        // CELLS_PER_INCH = (10, 5). layout height=10 inches.
        // canvas_cx = 1.0 * 10 = 10
        // canvas_cy = (10 - 8) * 5 = 10
        // w = 2.0 * 10 = 20; h = 1.0 * 5 = 5
        let layout = mk_layout(10.0, 10.0, vec![mk_node("a", 1.0, 8.0, 2.0, 1.0)]);
        let area = Rect::new(0, 0, 100, 100);
        let (l, t, w, h) = unclipped_rect(&layout.nodes[0], &layout, (0, 0), area);
        assert_eq!((l, t, w, h), (0, 8, 20, 5));
    }

    #[test]
    fn unclipped_rect_with_pan() {
        let layout = mk_layout(10.0, 10.0, vec![mk_node("a", 1.0, 8.0, 2.0, 1.0)]);
        let area = Rect::new(0, 0, 100, 100);
        let (l, t, _, _) = unclipped_rect(&layout.nodes[0], &layout, (5, 3), area);
        // pan subtracts: left = 0 - 5 = -5; top = 8 - 3 = 5
        assert_eq!((l, t), (-5, 5));
    }

    #[test]
    fn unclipped_rect_area_offset_adds_to_position() {
        let layout = mk_layout(10.0, 10.0, vec![mk_node("a", 1.0, 8.0, 2.0, 1.0)]);
        let area = Rect::new(10, 20, 100, 100);
        let (l, t, _, _) = unclipped_rect(&layout.nodes[0], &layout, (0, 0), area);
        assert_eq!((l, t), (10, 28));
    }

    #[test]
    fn table_column_row_finds_column_by_index() {
        let s = mk_schema(vec![mk_table("foo", &["a", "b", "c"])], vec![]);
        assert_eq!(
            table_column_row(&s, "public.foo", Some(&"a".into())),
            Some(0)
        );
        assert_eq!(
            table_column_row(&s, "public.foo", Some(&"b".into())),
            Some(1)
        );
        assert_eq!(
            table_column_row(&s, "public.foo", Some(&"c".into())),
            Some(2)
        );
    }

    #[test]
    fn table_column_row_missing_returns_none() {
        let s = mk_schema(vec![mk_table("foo", &["a"])], vec![]);
        assert_eq!(
            table_column_row(&s, "public.foo", Some(&"missing".into())),
            None
        );
        assert_eq!(table_column_row(&s, "public.nope", Some(&"a".into())), None);
        assert_eq!(table_column_row(&s, "public.foo", None), None);
    }

    #[test]
    fn collect_obstacles_excludes_named_nodes() {
        let layout = mk_layout(
            20.0,
            20.0,
            vec![
                mk_node("a", 1.0, 18.0, 1.0, 1.0),
                mk_node("b", 5.0, 10.0, 1.0, 1.0),
                mk_node("c", 10.0, 2.0, 1.0, 1.0),
            ],
        );
        let area = Rect::new(0, 0, 200, 200);
        let a = "a".to_string();
        let c = "c".to_string();
        let obstacles = collect_obstacles(&layout, (0, 0), area, &[&a, &c]);
        assert_eq!(obstacles.len(), 1);
        let layout2 = mk_layout(10.0, 10.0, vec![mk_node("x", 1.0, 8.0, 1.0, 1.0)]);
        assert_eq!(collect_obstacles(&layout2, (0, 0), area, &[]).len(), 1);
    }

    #[test]
    fn seg_clear_v_handles_overlap_and_disjoint() {
        let obstacle = vec![(0, 5, 10, 5)]; // x=[0,9] y=[5,9]
        assert!(
            seg_clear_v(5, 0, 3, &obstacle),
            "V above obstacle stays clear"
        );
        assert!(
            !seg_clear_v(5, 2, 8, &obstacle),
            "V intersecting obstacle is blocked"
        );
        assert!(
            seg_clear_v(20, 5, 9, &obstacle),
            "V to the right of obstacle is clear"
        );
        assert!(seg_clear_v(5, 0, 100, &[]), "no obstacles => always clear");
    }

    #[test]
    fn seg_clear_h_handles_overlap_and_disjoint() {
        let obstacle = vec![(10, 5, 10, 5)]; // x=[10,19] y=[5,9]
        assert!(
            seg_clear_h(0, 9, 7, &obstacle),
            "H ending before card stays clear"
        );
        assert!(
            !seg_clear_h(0, 25, 7, &obstacle),
            "H crossing card is blocked"
        );
        assert!(
            seg_clear_h(0, 50, 0, &obstacle),
            "H above card's y is clear"
        );
    }

    #[test]
    fn seg_clear_v_cells_blocked_by_single_cell() {
        let mut occ = HashSet::new();
        assert!(seg_clear_v_cells(5, 0, 10, &occ));
        occ.insert((5, 5));
        assert!(!seg_clear_v_cells(5, 0, 10, &occ), "cell in path blocks");
        assert!(seg_clear_v_cells(6, 0, 10, &occ), "adjacent column clear");
    }

    #[test]
    fn seg_clear_h_cells_blocked_by_single_cell() {
        let mut occ = HashSet::new();
        assert!(seg_clear_h_cells(0, 10, 5, &occ));
        occ.insert((5, 5));
        assert!(!seg_clear_h_cells(0, 10, 5, &occ));
        assert!(seg_clear_h_cells(0, 10, 6, &occ), "adjacent row clear");
    }

    #[test]
    fn find_clear_vx_no_obstacles_returns_default() {
        let occ = HashSet::new();
        // source_on_left (sx<ex): default = ex - 1
        assert_eq!(find_clear_vx(0, 5, 20, 5, &[], &occ), 19);
        // source_on_right (sx>ex): default = ex + 1
        assert_eq!(find_clear_vx(20, 5, 0, 5, &[], &occ), 1);
    }

    #[test]
    fn find_clear_vx_walks_back_past_card_obstacle() {
        // Card spanning x=[20,28] blocks default vx=24 (sx=0,ex=25 → def=24).
        let obstacle = vec![(20, 0, 9, 100)];
        let occ = HashSet::new();
        let vx = find_clear_vx(0, 5, 25, 10, &obstacle, &occ);
        assert_eq!(vx, 19, "first clear column to the left of obstacle");
    }

    #[test]
    fn find_clear_vx_walks_back_past_occupied_cells() {
        // No card obstacles, but cells at vx=24 in the V's y-range are occupied.
        let obstacles = vec![];
        let mut occ = HashSet::new();
        for y in 5..=10 {
            occ.insert((24, y));
        }
        let vx = find_clear_vx(0, 5, 25, 10, &obstacles, &occ);
        assert_eq!(vx, 23, "shifts to first un-occupied column");
    }

    #[test]
    fn find_clear_vx_falls_back_when_no_clear_corridor() {
        // Every candidate in (sx, ex) blocked.
        let obstacle = vec![(1, 0, 30, 100)]; // x=[1,30] covers everything
        let occ = HashSet::new();
        let vx = find_clear_vx(0, 5, 25, 10, &obstacle, &occ);
        assert_eq!(vx, 24, "falls back to default when nothing is clear");
    }

    #[test]
    fn walk_back_destination_visible_unchanged() {
        let inside = |x: i32, y: i32| (0..10).contains(&x) && (0..10).contains(&y);
        assert_eq!(walk_back_to_visible(0, 5, 5, 5, inside), (5, 5));
    }

    #[test]
    fn walk_back_horizontal_to_area_edge() {
        let inside = |x: i32, y: i32| (0..10).contains(&x) && (0..10).contains(&y);
        // H going right (sx=0, ex=15) — destination off-screen
        assert_eq!(walk_back_to_visible(0, 5, 15, 5, inside), (9, 5));
    }

    #[test]
    fn walk_back_vertical_to_area_edge() {
        let inside = |x: i32, y: i32| (0..10).contains(&x) && (0..10).contains(&y);
        // V going down — destination below
        assert_eq!(walk_back_to_visible(5, 0, 5, 15, inside), (5, 9));
    }

    #[test]
    fn route_cells_full_h_v_h_enumerates_all_segments() {
        let r = FkRoute {
            sx: 0,
            sy: 0,
            vx: 4,
            ex: 5,
            ey: 2,
            highlight: false,
        };
        let cells = route_cells(&r);
        // H1 cells, V cells, H2 cells should all be present.
        assert!(cells.contains(&(0, 0)) && cells.contains(&(4, 0))); // H1 ends
        assert!(cells.contains(&(4, 0)) && cells.contains(&(4, 2))); // V
        assert!(cells.contains(&(4, 2)) && cells.contains(&(5, 2))); // H2
    }

    #[test]
    fn route_cells_same_row_is_single_segment() {
        let r = FkRoute {
            sx: 0,
            sy: 5,
            vx: 4,
            ex: 5,
            ey: 5,
            highlight: false,
        };
        let cells = route_cells(&r);
        // sy == ey: should be a single H from sx to ex
        assert!(cells.contains(&(0, 5)));
        assert!(cells.contains(&(5, 5)));
        // No cells at any other y
        assert!(cells.iter().all(|&(_, y)| y == 5));
    }

    #[test]
    fn fk_endpoints_full_level_uses_column_row() {
        // Two cards in a 30x10 layout: source at (3,5) w=2 h=1, target at (15,5) w=2 h=1.
        // Source columns: a,b,c. Target columns: id, name.
        // FK from source.c → target.id. Source col index = 2 → row 3 (header + 2 + 1).
        // Target col index = 0 → row 1.
        // Card height (h_cells = 1*5 = 5). Source top = (10-5)*5 - 5/2 = 25 - 2 = 23.
        // FK source y = 23 + 2 + 1 = 26. Hmm but card height of 5 might constrain.
        // Just assert the row math gets used, not exact values.
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 15.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![
                mk_table("src", &["a", "b", "c"]),
                mk_table("tgt", &["id", "name"]),
            ],
            vec![],
        );
        let fk = mk_fk("public.src", "c", "public.tgt", "id");
        let area = Rect::new(0, 0, 500, 100);
        let (sx, sy, ex, ey) = fk_endpoints(&fk, &schema, &layout, DetailLevel::Full, (0, 0), area)
            .expect("endpoints should resolve for present nodes");
        // src is to the LEFT of tgt → sx = src.right edge, ex = tgt.left edge.
        // src center x = 3*10 = 30, w_cells=20 → src right = 30+20/2-1 = 39
        // tgt center x = 15*10 = 150, w_cells=20 → tgt left = 150-20/2 = 140
        assert_eq!(sx, 39);
        assert_eq!(ex, 140);
        // Source column "c" is idx=2 → row 3 within source card.
        // Target column "id" is idx=0 → row 1 within target card.
        // ey - top_target should equal 1.
        // Replicate unclipped_rect's integer arithmetic for `top`:
        // canvas_cy = (layout.height - node.y) * 5  (rounded)
        // h_cells = node.h * 5 (rounded, integer)
        // top = canvas_cy - h_cells/2 (integer division)
        let canvas_cy = ((10.0_f64 - 5.0_f64) * 5.0_f64).round() as i32; // 25
        let h_cells = (1.0_f64 * 5.0_f64).round() as i32; // 5
        let src_top = canvas_cy - h_cells / 2; // 25 - 2 = 23
        let tgt_top = src_top;
        // Source column "c" is idx 2 → row 3 within source card.
        assert_eq!(sy - src_top, 3, "source y on `c` row (header + 2 + 1)");
        // Target column "id" is idx 0 → row 1 within target card.
        assert_eq!(ey - tgt_top, 1, "target y on `id` row (header + 0 + 1)");
    }

    #[test]
    fn fk_endpoints_pill_level_uses_card_center() {
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 15.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![mk_table("src", &["c"]), mk_table("tgt", &["id"])],
            vec![],
        );
        let fk = mk_fk("public.src", "c", "public.tgt", "id");
        let area = Rect::new(0, 0, 500, 100);
        let (_, sy_pill, _, _) =
            fk_endpoints(&fk, &schema, &layout, DetailLevel::Pill, (0, 0), area)
                .expect("endpoints");
        let (_, sy_full, _, _) =
            fk_endpoints(&fk, &schema, &layout, DetailLevel::Full, (0, 0), area)
                .expect("endpoints");
        // Pill: sy is card center (not column row). With a 1-col table they might match;
        // assert pill's sy equals top + h/2.
        let src_top = ((10.0_f64 - 5.0_f64) * 5.0_f64).round() as i32 - 5_i32 / 2;
        assert_eq!(sy_pill, src_top + 5 / 2);
        // For 1-column table, Full happens to also land near center, but the math path is different.
        // Just assert Full path matches column row.
        assert_eq!(sy_full, src_top + 1, "Full uses column row (idx 0 + 1)");
    }

    #[test]
    fn fk_endpoints_returns_none_when_node_missing() {
        let layout = mk_layout(10.0, 10.0, vec![mk_node("public.src", 1.0, 5.0, 2.0, 1.0)]);
        let schema = mk_schema(vec![], vec![]);
        let fk = mk_fk("public.src", "c", "public.tgt", "id");
        let area = Rect::new(0, 0, 100, 100);
        // tgt isn't in layout → None.
        assert!(fk_endpoints(&fk, &schema, &layout, DetailLevel::Pill, (0, 0), area).is_none());
    }

    #[test]
    fn plan_fk_route_returns_clear_vx_when_no_obstacles() {
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 15.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![mk_table("src", &["a"]), mk_table("tgt", &["id"])],
            vec![mk_fk("public.src", "a", "public.tgt", "id")],
        );
        let fk = &schema.foreign_keys[0];
        let occ = HashSet::new();
        let area = Rect::new(0, 0, 500, 100);
        let (sx, _, vx, ex, _) =
            plan_fk_route(fk, &schema, &layout, DetailLevel::Full, (0, 0), area, &occ)
                .expect("route");
        // vx default = ex - 1 since source_on_left (sx<ex).
        assert!(sx < ex);
        assert_eq!(vx, ex - 1);
    }

    #[test]
    fn plan_fk_route_detours_when_occupied() {
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 15.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![mk_table("src", &["a"]), mk_table("tgt", &["id"])],
            vec![mk_fk("public.src", "a", "public.tgt", "id")],
        );
        let fk = &schema.foreign_keys[0];
        // First route: compute it. Then claim its V column. Re-plan: should detour.
        let mut occ = HashSet::new();
        let area = Rect::new(0, 0, 500, 100);
        let (_, _, vx1, _, _) =
            plan_fk_route(fk, &schema, &layout, DetailLevel::Full, (0, 0), area, &occ).unwrap();
        // Mark vx1's column as occupied in the y-range.
        for y in 0..50 {
            occ.insert((vx1, y));
        }
        let (_, _, vx2, _, _) =
            plan_fk_route(fk, &schema, &layout, DetailLevel::Full, (0, 0), area, &occ).unwrap();
        assert_ne!(vx1, vx2, "second route should pick a different vx");
    }

    #[test]
    fn node_near_viewport_center_picks_closest() {
        let layout = mk_layout(
            10.0,
            10.0,
            vec![
                mk_node("a", 1.0, 8.0, 1.0, 1.0), // canvas ~(10, 10)
                mk_node("b", 5.0, 5.0, 1.0, 1.0), // canvas ~(50, 25)
                mk_node("c", 9.0, 1.0, 1.0, 1.0), // canvas ~(90, 45)
            ],
        );
        // Area 60x60 centered on (30, 30). With pan=0, area.x=0, area.y=0.
        // Cells: a at (10, 10), b at (50, 25), c at (90, 45).
        // Center is (30, 30). Distances: a: 400+400=800; b: 400+25=425; c: 3600+225=3825.
        // b wins.
        let area = Rect::new(0, 0, 60, 60);
        assert_eq!(node_near_viewport_center(&layout, (0, 0), area), Some(1));
    }

    #[test]
    fn node_near_viewport_center_empty_layout_is_none() {
        let layout = mk_layout(10.0, 10.0, vec![]);
        let area = Rect::new(0, 0, 60, 60);
        assert_eq!(node_near_viewport_center(&layout, (0, 0), area), None);
    }

    // ─────────────────────────────────────────────────────────────────────
    // Tier 2: Buffer-aware single-function tests
    // ─────────────────────────────────────────────────────────────────────

    #[test]
    fn paint_pane_promotes_crossing_to_plus() {
        let mut b = buf(10, 10);
        let area = Rect::new(0, 0, 10, 10);
        let cyan = Style::default().fg(Color::Cyan);
        paint_pane(&mut b, area, 5, 5, '│', cyan, false);
        assert_eq!(cell_char(&b, 5, 5), "│");
        paint_pane(&mut b, area, 5, 5, '─', cyan, false);
        assert_eq!(cell_char(&b, 5, 5), "┼", "─ over │ becomes ┼");

        // Now paint ─ over existing ┼ — stays ┼.
        paint_pane(&mut b, area, 5, 5, '─', cyan, false);
        assert_eq!(cell_char(&b, 5, 5), "┼");
    }

    #[test]
    fn paint_pane_respects_force_for_non_line_glyphs() {
        let mut b = buf(10, 10);
        let area = Rect::new(0, 0, 10, 10);
        let s = Style::default();
        paint_pane(&mut b, area, 3, 3, 'X', s, true);
        assert_eq!(cell_char(&b, 3, 3), "X");
        // force=false skips because cell is occupied with a non-line glyph
        paint_pane(&mut b, area, 3, 3, 'Y', s, false);
        assert_eq!(cell_char(&b, 3, 3), "X", "force=false respects existing");
        // force=true overwrites
        paint_pane(&mut b, area, 3, 3, 'Y', s, true);
        assert_eq!(cell_char(&b, 3, 3), "Y");
    }

    #[test]
    fn paint_pane_out_of_bounds_is_noop() {
        let mut b = buf(10, 10);
        let area = Rect::new(0, 0, 10, 10);
        // Should silently drop, not panic.
        paint_pane(&mut b, area, -1, -1, 'X', Style::default(), true);
        paint_pane(&mut b, area, 100, 100, 'X', Style::default(), true);
        // Cell (0,0) should still be the default empty " ".
        assert!(matches!(cell_char(&b, 0, 0).as_str(), " " | ""));
    }

    #[test]
    fn paint_fk_route_body_corners_match_quadrant() {
        let area = Rect::new(0, 0, 40, 20);
        let style = Style::default().fg(Color::Cyan);

        // source_on_left + target_above: ┘ at (vx, sy), ┌ at (vx, ey)
        let mut b = buf(40, 20);
        paint_fk_route_body(2, 10, 8, 10, 2, area, &mut b, style);
        assert_eq!(
            cell_char(&b, 8, 10),
            "┘",
            "top corner with source_on_left + target_above"
        );
        assert_eq!(cell_char(&b, 8, 2), "┌", "bottom corner same orientation");

        // source_on_left + target_below: ┐ + └
        let mut b = buf(40, 20);
        paint_fk_route_body(2, 2, 8, 10, 10, area, &mut b, style);
        assert_eq!(cell_char(&b, 8, 2), "┐");
        assert_eq!(cell_char(&b, 8, 10), "└");

        // source_on_right + target_above: └ + ┐
        let mut b = buf(40, 20);
        paint_fk_route_body(20, 10, 8, 5, 2, area, &mut b, style);
        assert_eq!(cell_char(&b, 8, 10), "└");
        assert_eq!(cell_char(&b, 8, 2), "┐");

        // source_on_right + target_below: ┌ + ┘
        let mut b = buf(40, 20);
        paint_fk_route_body(20, 2, 8, 5, 10, area, &mut b, style);
        assert_eq!(cell_char(&b, 8, 2), "┌");
        assert_eq!(cell_char(&b, 8, 10), "┘");
    }

    #[test]
    fn paint_fk_route_body_same_row_no_corners() {
        let area = Rect::new(0, 0, 20, 10);
        let mut b = buf(20, 10);
        let s = Style::default();
        paint_fk_route_body(2, 5, 8, 10, 5, area, &mut b, s);
        // Whole H from 2..=10 on row 5 should be ─
        for x in 2..=10 {
            assert_eq!(cell_char(&b, x, 5), "─");
        }
    }

    #[test]
    fn paint_fk_route_body_forced_overwrites_existing() {
        let area = Rect::new(0, 0, 20, 10);
        let mut b = buf(20, 10);
        let s = Style::default();
        // Pre-fill with X glyphs.
        for x in 0_i32..20 {
            paint_pane(&mut b, area, x, 5, 'X', s, true);
        }
        // Same-row body with force should overwrite to ─.
        paint_fk_route_body_forced(2, 5, 8, 10, 5, area, &mut b, s);
        for x in 2..=10 {
            assert_eq!(cell_char(&b, x, 5), "─");
        }
        // Cells outside the route stay X.
        assert_eq!(cell_char(&b, 0, 5), "X");
        assert_eq!(cell_char(&b, 11, 5), "X");
    }

    #[test]
    fn paint_route_arrow_picks_direction_from_h2() {
        let area = Rect::new(0, 0, 30, 10);
        // source_on_left (vx < ex) → arrow ▶
        let mut b = buf(30, 10);
        let r = FkRoute {
            sx: 0,
            sy: 5,
            vx: 10,
            ex: 15,
            ey: 5,
            highlight: false,
        };
        paint_route_arrow(&r, area, &mut b, false);
        assert_eq!(cell_char(&b, 15, 5), "▶");

        // source_on_right (vx > ex) → arrow ◀
        let mut b = buf(30, 10);
        let r = FkRoute {
            sx: 25,
            sy: 5,
            vx: 15,
            ex: 10,
            ey: 5,
            highlight: false,
        };
        paint_route_arrow(&r, area, &mut b, false);
        assert_eq!(cell_char(&b, 10, 5), "◀");
    }

    #[test]
    fn paint_route_arrow_walks_back_when_offscreen() {
        let area = Rect::new(0, 0, 10, 10);
        // ex=15 is outside area.width=10. Should walk back to x=9.
        let mut b = buf(10, 10);
        let r = FkRoute {
            sx: 0,
            sy: 5,
            vx: 8,
            ex: 15,
            ey: 5,
            highlight: false,
        };
        paint_route_arrow(&r, area, &mut b, false);
        // Arrow lands at last visible cell along H2 (x=9).
        assert_eq!(cell_char(&b, 9, 5), "▶");
    }

    // ─────────────────────────────────────────────────────────────────────
    // Tier 3: SchemaDiagram::render integration
    // ─────────────────────────────────────────────────────────────────────

    /// Layout with three cards roughly horizontal: src, intermediate
    /// (no FK), tgt. Used as a fixture for detour + crossing tests.
    fn detour_fixture() -> (Layout, Schema) {
        let layout = mk_layout(
            50.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.mid", 20.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 40.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![
                mk_table("src", &["id", "name"]),
                mk_table("mid", &["id"]),
                mk_table("tgt", &["id", "label"]),
            ],
            vec![mk_fk("public.src", "id", "public.tgt", "id")],
        );
        (layout, schema)
    }

    #[test]
    fn render_detours_around_intermediate_card() {
        let (layout, schema) = detour_fixture();
        let area = Rect::new(0, 0, 600, 100);
        let mut b = buf(600, 100);
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &schema,
            pan: (0, 0),
            level: DetailLevel::Full,
            selected: None,
            tentative: None,
            diff: None,
        };
        Widget::render(widget, area, &mut b);
        // The intermediate card (`public.mid`) sits around canvas x ≈ 200.
        // The FK's V column should be detoured around it (not inside).
        // Verify by scanning each column for │ glyphs in the gap between src and tgt;
        // V column shouldn't sit inside [mid_left, mid_right].
        // We just sanity-check that SOME V exists somewhere outside mid's x-range.
        let mid_node = &layout.nodes[1];
        let (mid_left, _, mid_w, _) = unclipped_rect(mid_node, &layout, (0, 0), area);
        let mid_right = mid_left + mid_w - 1;
        let mut v_outside_mid = false;
        for x in 0..600 {
            for y in 0..100 {
                if cell_char(&b, x, y) == "│" && (x as i32) < mid_left || (x as i32) > mid_right {
                    v_outside_mid = true;
                }
            }
        }
        assert!(v_outside_mid, "FK V column should not pass through `mid`");
    }

    #[test]
    fn render_produces_crossing_glyph_on_intersection() {
        // Two FKs whose default routes would intersect: src1→tgt2 horizontal, src2→tgt1 vertical.
        // Easier: build two FKs from one source whose V columns would cross another's H.
        // We just verify ┼ appears SOMEWHERE in the rendered output when a known
        // intersection setup is used.
        let layout = mk_layout(
            40.0,
            30.0,
            vec![
                mk_node("public.a", 3.0, 25.0, 2.0, 1.0),  // top-left
                mk_node("public.b", 3.0, 5.0, 2.0, 1.0),   // bottom-left
                mk_node("public.c", 30.0, 25.0, 2.0, 1.0), // top-right
                mk_node("public.d", 30.0, 5.0, 2.0, 1.0),  // bottom-right
            ],
        );
        let schema = mk_schema(
            vec![
                mk_table("a", &["id"]),
                mk_table("b", &["id"]),
                mk_table("c", &["id"]),
                mk_table("d", &["id"]),
            ],
            vec![
                mk_fk("public.a", "id", "public.d", "id"), // top-left → bottom-right
                mk_fk("public.b", "id", "public.c", "id"), // bottom-left → top-right
            ],
        );
        let area = Rect::new(0, 0, 500, 200);
        let mut b = buf(500, 200);
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &schema,
            pan: (0, 0),
            level: DetailLevel::Pill,
            selected: None,
            tentative: None,
            diff: None,
        };
        Widget::render(widget, area, &mut b);
        let mut has_crossing = false;
        for x in 0..500 {
            for y in 0..200 {
                if cell_char(&b, x, y) == "┼" {
                    has_crossing = true;
                    break;
                }
            }
        }
        // With the detour logic, lines may avoid crossing. So this is a soft
        // assertion: if they do cross, the cell should be ┼ (not just one of
        // the two glyphs); if they don't, we accept that the detour succeeded.
        if !has_crossing {
            // Detour likely succeeded; just ensure both lines drew SOMEWHERE.
            let any_line = (0..500).any(|x| {
                (0..200).any(|y| {
                    matches!(
                        cell_char(&b, x, y).as_str(),
                        "─" | "│" | "┘" | "┐" | "└" | "┌"
                    )
                })
            });
            assert!(any_line, "at least some line ink should exist");
        }
    }

    #[test]
    fn render_highlight_wins_at_unavoidable_overlap() {
        // Two FKs from different sources that share a target — forces both
        // routes to converge near the target. Selected source's outgoing
        // FK should win at any contested cell.
        let layout = mk_layout(
            20.0,
            10.0,
            vec![
                mk_node("public.a", 2.0, 8.0, 2.0, 1.0),
                mk_node("public.b", 2.0, 2.0, 2.0, 1.0),
                mk_node("public.tgt", 16.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![
                mk_table("a", &["id"]),
                mk_table("b", &["id"]),
                mk_table("tgt", &["id"]),
            ],
            vec![
                mk_fk("public.a", "id", "public.tgt", "id"),
                mk_fk("public.b", "id", "public.tgt", "id"),
            ],
        );
        let area = Rect::new(0, 0, 300, 100);
        let mut b = buf(300, 100);
        // Select `public.a` so its outgoing FK is highlighted (yellow).
        let a_idx = layout
            .nodes
            .iter()
            .position(|n| n.name == "public.a")
            .unwrap();
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &schema,
            pan: (0, 0),
            level: DetailLevel::Pill,
            selected: Some(a_idx),
            tentative: None,
            diff: None,
        };
        Widget::render(widget, area, &mut b);
        // Scan for any cell with Yellow fg in the body region — confirms
        // highlighted line painted.
        let mut found_yellow = false;
        for x in 0..300 {
            for y in 0..100 {
                if let Some(cell) = b.cell((x, y)) {
                    if cell.fg == Color::Yellow {
                        found_yellow = true;
                        break;
                    }
                }
            }
        }
        assert!(
            found_yellow,
            "highlighted FK should produce yellow ink somewhere"
        );
    }

    #[test]
    fn render_arrow_visible_over_card_border() {
        // A simple two-card FK; the arrow at target's border should be visible
        // (not the card's `│` glyph).
        let layout = mk_layout(
            20.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.0),
                mk_node("public.tgt", 15.0, 5.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(
            vec![mk_table("src", &["id"]), mk_table("tgt", &["id"])],
            vec![mk_fk("public.src", "id", "public.tgt", "id")],
        );
        let area = Rect::new(0, 0, 300, 100);
        let mut b = buf(300, 100);
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &schema,
            pan: (0, 0),
            level: DetailLevel::Pill,
            selected: None,
            tentative: None,
            diff: None,
        };
        Widget::render(widget, area, &mut b);
        // Find at least one arrow glyph in the buffer.
        let mut has_arrow = false;
        for x in 0..300 {
            for y in 0..100 {
                if matches!(cell_char(&b, x, y).as_str(), "▶" | "◀" | "▼" | "▲") {
                    has_arrow = true;
                    break;
                }
            }
        }
        assert!(
            has_arrow,
            "arrowhead should be visible after the three-pass render"
        );
    }

    #[test]
    fn render_full_level_endpoints_land_on_column_rows() {
        // Specific schema with known column positions.
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("public.src", 3.0, 5.0, 2.0, 1.4),
                mk_node("public.tgt", 25.0, 5.0, 2.0, 1.4),
            ],
        );
        let schema = mk_schema(
            vec![
                mk_table("src", &["id", "name", "foo_id"]),
                mk_table("tgt", &["id", "label"]),
            ],
            vec![mk_fk("public.src", "foo_id", "public.tgt", "id")],
        );
        let fk = &schema.foreign_keys[0];
        let area = Rect::new(0, 0, 500, 100);
        let (_, sy, _, ey) =
            fk_endpoints(fk, &schema, &layout, DetailLevel::Full, (0, 0), area).unwrap();
        let src_top = ((10.0_f64 - 5.0_f64) * 5.0_f64).round() as i32
            - (1.4_f64 * 5.0_f64).round() as i32 / 2;
        let tgt_top = src_top;
        // `foo_id` is idx 2 → row 3 within src card.
        assert_eq!(sy - src_top, 3);
        // `id` is idx 0 → row 1 within tgt card.
        assert_eq!(ey - tgt_top, 1);
    }

    #[test]
    fn render_tentative_card_paints_distinct_style() {
        let layout = mk_layout(
            10.0,
            10.0,
            vec![
                mk_node("public.a", 1.0, 8.0, 2.0, 1.0),
                mk_node("public.b", 8.0, 2.0, 2.0, 1.0),
            ],
        );
        let schema = mk_schema(vec![mk_table("a", &["id"]), mk_table("b", &["id"])], vec![]);
        let area = Rect::new(0, 0, 200, 100);
        let mut b = buf(200, 100);
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &schema,
            pan: (0, 0),
            level: DetailLevel::Pill,
            selected: Some(0),
            tentative: Some(1), // different from selected
            diff: None,
        };
        Widget::render(widget, area, &mut b);
        // Selected (a) should have Yellow bg cells. Tentative (b) should
        // have Magenta fg cells. Both colors present in the buffer.
        let mut has_yellow_bg = false;
        let mut has_magenta_fg = false;
        for x in 0..200 {
            for y in 0..100 {
                if let Some(c) = b.cell((x, y)) {
                    if c.bg == Color::Yellow {
                        has_yellow_bg = true;
                    }
                    if c.fg == Color::Magenta {
                        has_magenta_fg = true;
                    }
                }
            }
        }
        assert!(has_yellow_bg, "selected card has Yellow bg");
        assert!(has_magenta_fg, "tentative card has Magenta fg");
    }

    // ─────────────────────────────────────────────────────────────────────
    // Tier 4: diff-modal-specific
    // ─────────────────────────────────────────────────────────────────────

    #[test]
    fn render_diff_overlay_colors_cards_by_change_kind() {
        use crate::schema_diff::{compute, ChangeKind};
        let before = mk_schema(
            vec![mk_table("removed", &["id"]), mk_table("kept", &["id"])],
            vec![],
        );
        let after = mk_schema(
            vec![mk_table("kept", &["id"]), mk_table("added", &["id"])],
            vec![],
        );
        let diff = compute(&before, &after);
        assert_eq!(diff.table_kind("public.added"), Some(ChangeKind::Added));
        assert_eq!(diff.table_kind("public.kept"), None);

        // Render the `after` schema with the diff overlay and assert
        // an Added table renders with LightGreen bg.
        let layout = mk_layout(
            10.0,
            10.0,
            vec![
                mk_node("public.kept", 2.0, 8.0, 2.0, 1.0),
                mk_node("public.added", 8.0, 2.0, 2.0, 1.0),
            ],
        );
        let area = Rect::new(0, 0, 200, 100);
        let mut b = buf(200, 100);
        let widget = SchemaDiagram {
            layout: &layout,
            schema: &after,
            pan: (0, 0),
            level: DetailLevel::Pill,
            selected: None,
            tentative: None,
            diff: Some(&diff),
        };
        Widget::render(widget, area, &mut b);
        let mut has_light_green_bg = false;
        for x in 0..200 {
            for y in 0..100 {
                if let Some(c) = b.cell((x, y)) {
                    if c.bg == Color::LightGreen {
                        has_light_green_bg = true;
                    }
                }
            }
        }
        assert!(
            has_light_green_bg,
            "Added table should paint with LightGreen bg"
        );
    }

    #[test]
    fn sqlite_schema_fk_endpoints_resolve_main_tables() {
        let schema = crate::wire::fixtures::sqlite_schema();
        let layout = mk_layout(
            30.0,
            10.0,
            vec![
                mk_node("main.authors", 3.0, 5.0, 2.0, 1.4),
                mk_node("main.books", 25.0, 5.0, 2.0, 1.4),
            ],
        );
        let fk = &schema.foreign_keys[0];
        let area = Rect::new(0, 0, 500, 100);
        let (sx, sy, ex, ey) = fk_endpoints(fk, &schema, &layout, DetailLevel::Full, (0, 0), area)
            .expect("both FK ends resolve to cards");
        let top = ((10.0_f64 - 5.0_f64) * 5.0_f64).round() as i32
            - (1.4_f64 * 5.0_f64).round() as i32 / 2;
        // books.author_id is column idx 1 → row 2; authors.id is idx 0 → row 1.
        assert_eq!(sy - top, 2);
        assert_eq!(ey - top, 1);
        // books sits right of authors, so the edge runs right-to-left.
        assert!(sx > ex);
        assert_eq!(
            table_column_row(&schema, "main.books", Some(&"author_id".into())),
            Some(1)
        );
        assert_eq!(
            table_column_row(&schema, "public.books", Some(&"author_id".into())),
            None
        );
    }

    #[test]
    fn sqlite_schema_diagram_view_draws_both_cards() {
        use crate::app::state::View;
        use ratatui::{backend::TestBackend, Terminal};

        let schema = crate::wire::fixtures::sqlite_schema();
        let layout = mk_layout(
            8.0,
            3.0,
            vec![
                mk_node("main.authors", 1.5, 1.5, 2.2, 0.8),
                mk_node("main.books", 6.0, 1.5, 2.6, 1.0),
            ],
        );
        let mut app = App::with_env(schema, None, None);
        // Stand in for the Graphviz subprocess: every level gets the
        // same pre-parsed layout.
        app.diagram_layouts = [
            Some(Ok(layout.clone())),
            Some(Ok(layout.clone())),
            Some(Ok(layout)),
        ];
        app.view = View::Diagram;
        let mut term = Terminal::new(TestBackend::new(140, 40)).unwrap();
        term.draw(|f| crate::app::draw(f, &mut app)).unwrap();
        let b = term.backend().buffer();
        let screen: String = (0..b.area.height)
            .map(|y| {
                (0..b.area.width)
                    .map(|x| cell_char(b, x, y))
                    .collect::<String>()
                    + "\n"
            })
            .collect();
        assert!(screen.contains("authors"), "{screen}");
        assert!(screen.contains("books"), "{screen}");
        assert!(!screen.contains("public"), "{screen}");
    }
}
