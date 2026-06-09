//! Top-level App module. The runtime in main.rs constructs an
//! [`App`], feeds it key events via [`input::handle_key`], and asks
//! [`render::draw`] to paint a frame each tick.

pub mod input;
pub mod render;
pub mod state;
pub mod tree;

pub use input::{handle_key, Action};
pub use render::draw;
pub use state::App;
