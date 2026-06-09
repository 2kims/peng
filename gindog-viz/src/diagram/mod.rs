//! Diagram mode — boxes + arrows view of the schema.
//!
//! The pipeline is three steps:
//!   1. [`dot::build_dot`] turns a [`crate::wire::Schema`] into Graphviz
//!      DOT source: one node per table, one directed edge per FK.
//!   2. [`parse::compute_layout`] shells out to `dot -Tplain` and
//!      parses the geometric layout it returns.
//!   3. [`render::draw_layout`] paints the layout onto a ratatui
//!      Canvas widget using braille line drawing.
//!
//! Step 2 has a soft dependency on Graphviz being installed. If
//! `dot` isn't found on PATH, [`parse::LayoutError::DotNotFound`] is
//! returned and the render layer turns it into a friendly inline hint
//! ("install graphviz to enable diagram mode") instead of crashing.

pub mod dot;
pub mod parse;
pub mod render;

pub use dot::DetailLevel;
pub use parse::{compute_layout, Layout, LayoutError};

/// Number of terminal cells per Graphviz inch. We give Graphviz node
/// sizes in inches that correspond to our intended cell rendering;
/// these constants let render/click/state convert back to cells.
///
/// Chosen so a typical 4-column table card (~25 cells × 6 rows) is
/// a couple inches wide, which puts ranksep/nodesep at sensible
/// values and lays out comfortably on a 120-cell terminal.
pub const CELLS_PER_INCH_X: f64 = 10.0;
pub const CELLS_PER_INCH_Y: f64 = 5.0;

/// Total canvas size in terminal cells for a given Graphviz layout.
pub fn canvas_size_cells(layout: &Layout) -> (u16, u16) {
    let w = (layout.width * CELLS_PER_INCH_X).round().max(1.0) as u16;
    let h = (layout.height * CELLS_PER_INCH_Y).round().max(1.0) as u16;
    (w, h)
}

/// Project a Graphviz (world) coordinate to a canvas cell. Y is flipped
/// because Graphviz Y grows up; canvas Y grows down.
pub fn world_to_canvas_cell(layout: &Layout, wx: f64, wy: f64) -> (i32, i32) {
    let cx = (wx * CELLS_PER_INCH_X).round() as i32;
    let cy = ((layout.height - wy) * CELLS_PER_INCH_Y).round() as i32;
    (cx, cy)
}

/// Project a Graphviz width/height to a canvas-cell width/height.
pub fn world_size_to_canvas_cells(ww: f64, wh: f64) -> (u16, u16) {
    let w = (ww * CELLS_PER_INCH_X).round().max(1.0) as u16;
    let h = (wh * CELLS_PER_INCH_Y).round().max(1.0) as u16;
    (w, h)
}
