//! App state. Owns the parsed schema, the materialized tree view,
//! and the current selection / focus / mode.

use crate::db::{self, QueryThreadResult};
use crate::diagram::{self, DetailLevel, Layout, LayoutError};
use crate::diff;
use crate::migrations::{self, Migration};
use crate::wire::Schema;
use ratatui::layout::Rect;
use std::path::PathBuf;
use std::sync::mpsc::{Receiver, TryRecvError};
use std::time::Duration;
use tui_textarea::TextArea;

use super::tree::{NodeKind, TreeBuilder, TreeNode};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum View {
    Explorer,
    Diagram,
}

/// Which tab is active in the right panel.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RightPanelTab {
    Migrations,
    Queries,
}

/// Which pane has focus in the Explorer view. Tab cycles through
/// VISIBLE panes only:
///   Tree → Detail → Editor → Results → MigrationTree → MigrationContent
///   → QueryList → QueryParams → Tree
/// (skipping any that the user has toggled off via `E`/`R`/`m`/`Q`).
/// The focused pane gets a cyan border; others go dim gray.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Focus {
    Tree,
    Detail,
    Editor,
    Results,
    MigrationTree,
    MigrationContent,
    QueryList,
    QueryParams,
}

/// One named-query parameter slot in the interactive form.
#[derive(Debug, Clone)]
pub struct QueryParamInput {
    pub name: String,
    pub type_hint: String,
    #[allow(dead_code)]
    // Kept for the query drawer UI; the current render path does not read it yet.
    pub description: String,
    pub value: String,
}

/// One row in the results pane. Columns are aligned in a header above.
#[derive(Debug, Clone)]
pub struct QueryResultSet {
    pub columns: Vec<String>,
    pub rows: Vec<Vec<String>>,
    pub duration: Duration,
}

/// The lifecycle of the last query the user submitted.
#[derive(Debug, Clone)]
pub enum QueryState {
    /// Editor's empty / nothing run yet.
    Idle,
    /// Run was triggered; result not back yet. Worker thread is alive
    /// in db::execute; main loop polls `query_receiver` each tick.
    Running,
    /// Last run completed.
    Done(QueryResultSet),
    /// Last run errored.
    Error(String),
}

/// Lifecycle of the Diff Preview computation. Mirrors QueryState's
/// shape — Idle / Running (worker thread alive) / Done / Error.
/// `large_enum_variant`: Done dominates because it holds two full
/// Schemas + the computed diff. The enum is held in `App` (one
/// instance) and constructed at most once per diff run, so boxing
/// would add an allocation without saving anything practical.
#[allow(clippy::large_enum_variant)]
#[derive(Debug, Clone)]
pub enum DiffState {
    Idle,
    Running,
    /// Successful diff. The text being empty means "no pending
    /// migrations would change the schema" — rendered as a clearer
    /// message. `before` and `after` are populated when the server
    /// returned typed models (Phase 4a+); the Diagram mode falls back
    /// to a banner when they're None.
    Done(DiffPayload),
    Error(String),
}

#[allow(dead_code)] // `before` is held for the future drawer's
// "old → new column" rendering in Phase 4c.
#[derive(Debug, Clone)]
pub struct DiffPayload {
    pub text: String,
    pub before: Option<crate::wire::Schema>,
    pub after: Option<crate::wire::Schema>,
    /// Cached structural diff. Computed when [`DiffPayload`] is
    /// constructed so the renderer doesn't recompute every frame.
    pub computed: Option<crate::schema_diff::SchemaDiff>,
}

/// Which mode the diff modal is currently rendering. `t` cycles
/// between them when the modal is open.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DiffModalMode {
    Text,
    Diagram,
}

/// Outcome of the last `fetch_applied_migrations` call. Mirrors
/// `crate::db::AppliedFetch` but carries the count for display
/// convenience. Surfaced in the migration tree title bar so the user
/// can immediately diagnose why migrations appear as pending.
#[derive(Debug, Clone)]
pub enum MigrationsDbStatus {
    /// Connect + query succeeded. The count is already reflected in
    /// the per-migration `applied` flags + tree title; this variant
    /// is mostly here so the render match is exhaustive without an
    /// "else / unknown" branch.
    Ok {
        #[allow(dead_code)]
        applied_count: usize,
    },
    ConnectFailed(String),
    QueryFailed(String),
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Mode {
    /// Normal navigation.
    Normal,
    /// `?` help overlay is up.
    Help,
    /// `/` search bar is active — typed chars build the query, each
    /// keystroke re-jumps the cursor to the first match.
    Search,
    /// `Ctrl+N` in the migration panel — bottom bar prompts for a new
    /// migration name; Enter creates the files, Esc cancels.
    CreateMigration,
    /// `Delete` on a pending migration — bottom bar asks "Delete X?
    /// (y/N)"; y deletes both .up.sql + .down.sql, anything else cancels.
    ConfirmDeleteMigration,
}

/// Per-tab workspace state snapshot. Captured when switching away from a
/// tab; restored when switching back. DB connection, schema, migrations
/// list, and named queries are shared across all tabs.
#[derive(Clone)]
pub struct WorkspaceTab {
    pub name: String,
    // ── Tree ──────────────────────────────────────────────────────────
    pub cursor: usize,
    pub node_expanded: Vec<bool>,
    pub detail_scroll: u16,
    // ── Search ────────────────────────────────────────────────────────
    pub search_query: String,
    pub search_matches: Vec<usize>,
    pub search_saved_cursor: usize,
    // ── Editor & results ──────────────────────────────────────────────
    pub editor_lines: Vec<String>,
    pub results_scroll: u16,
    pub results_col_offset: usize,
    pub results_row_cursor: usize,
    pub query_state: QueryState,
    // ── Focus / mode / view ───────────────────────────────────────────
    pub focus: Focus,
    pub mode: Mode,
    pub view: View,
    // ── Pane visibility ───────────────────────────────────────────────
    pub pane_editor_visible: bool,
    pub pane_results_visible: bool,
    pub right_panel_visible: bool,
    pub right_panel_tab: RightPanelTab,
    // ── Migration panel ───────────────────────────────────────────────
    pub migrations_db_status: Option<MigrationsDbStatus>,
    pub migration_cursor: usize,
    pub migration_editor_lines: Vec<String>,
    pub migration_editor_path: Option<PathBuf>,
    pub migration_load_error: Option<String>,
    pub migration_content_scroll: u16,
    pub new_migration_name: String,
    pub migration_status: String,
    // ── Query panel ───────────────────────────────────────────────────
    pub named_query_status: String,
    pub query_list_cursor: usize,
    pub query_param_inputs: Vec<QueryParamInput>,
    pub query_params_cursor: usize,
    // ── Diagram ───────────────────────────────────────────────────────
    pub diagram_level: DetailLevel,
    pub diagram_level_auto: bool,
    pub diagram_selected: Option<usize>,
    pub diagram_drawer_open: bool,
    pub diagram_drawer_scroll: u16,
    pub diagram_drawer_focused: bool,
    pub diagram_pan: (i32, i32),
    pub diagram_auto_center: bool,
    pub diagram_tentative_selected: Option<usize>,
}

pub struct App {
    pub schema: Schema,
    /// All nodes in the tree, indexed by id.
    pub nodes: Vec<TreeNode>,
    /// The currently-visible nodes (depth-first walk that honors
    /// per-group expansion). Recomputed whenever expansion changes.
    pub visible: Vec<usize>,
    /// Index into `visible` of the currently-highlighted row.
    pub cursor: usize,
    pub focus: Focus,
    pub mode: Mode,
    /// Which top-level view is showing — the three-pane Explorer or
    /// the boxes-and-arrows Diagram.
    pub view: View,
    /// Lazy-computed diagram layouts, one per detail level. Cached
    /// because Graphviz layout is the slow step (~50-200ms for big
    /// schemas); switching levels with `+`/`-` should feel instant.
    /// Indexed by `DetailLevel as usize` via `Self::diagram_layout`.
    pub diagram_layouts: [Option<Result<Layout, LayoutError>>; 3],
    /// Which detail level is currently being rendered. Defaults to
    /// Full; auto-fit on first render may drop to Medium or Pill if
    /// the canvas overflows the pane.
    pub diagram_level: DetailLevel,
    /// `true` until the first user `+`/`-`. Lets render auto-fit to
    /// the densest level that doesn't overflow the pane.
    pub diagram_level_auto: bool,
    /// Index of the currently-selected node in the current layout.
    /// None until the first switch to Diagram view (then auto-set to
    /// node 0 if there are any). Arrows in Diagram view move this;
    /// the renderer highlights it; auto-pan keeps it on-screen.
    pub diagram_selected: Option<usize>,
    /// Detail drawer is open on the right side of the Diagram pane.
    /// Toggled by Enter; reuses Explorer table-detail rendering for
    /// the body. Esc closes.
    pub diagram_drawer_open: bool,
    /// Vertical scroll offset (in lines) for the drawer body. Long
    /// tables (many columns, lots of FKs) overflow the drawer height;
    /// arrow keys / PgUp / PgDn / Home / End scroll (when drawer is
    /// focused). Reset to 0 on selection change or drawer-toggle so
    /// each new table starts from the top.
    pub diagram_drawer_scroll: u16,
    /// `true` when Tab has shifted focus from the diagram pane to the
    /// drawer pane. Determines whether arrow keys move selection (false)
    /// or scroll the drawer body (true). Always false when the drawer
    /// isn't open. Cleared when drawer closes.
    pub diagram_drawer_focused: bool,
    /// Pan offset for the Diagram viewport, in terminal cells. (0, 0)
    /// means the viewport's top-left is at the canvas's top-left.
    /// Negative values are allowed (useful when the canvas is smaller
    /// than the pane — we center it by setting pan negative).
    /// Cards have FIXED cell sizes (we don't scale on zoom — terminal
    /// cells are atomic, magnification doesn't help readability), so
    /// the pan offset directly controls what part of the canvas shows.
    pub diagram_pan: (i32, i32),
    /// `true` when the user hasn't panned yet — render will recenter
    /// the canvas in the pane on each frame. Cleared on the first
    /// manual pan input.
    pub diagram_auto_center: bool,
    /// Tentative pan-cursor recorded during render — index of the
    /// layout node nearest the viewport center while the user is
    /// panning. Enter commits this as the real selection. None when
    /// auto_center is on (no pan in progress).
    pub diagram_tentative_selected: Option<usize>,
    /// The Rect the Diagram was last painted into. Recorded by the
    /// render layer; consumed by the click handler to translate mouse
    /// coords back into graphviz space. None until the first render.
    pub diagram_area: Option<Rect>,
    /// Vertical scroll offset for the detail pane.
    pub detail_scroll: u16,
    /// The active search query. Persists after Search mode exits so
    /// that `n` / `N` can cycle through matches; cleared on Esc cancel
    /// and when a fresh `/` starts a new search.
    pub search_query: String,
    /// All node ids whose label matches the current query, in node-id
    /// order (roughly depth-first tree order).
    pub search_matches: Vec<usize>,
    /// Cursor position to restore if the user cancels search with Esc.
    pub search_saved_cursor: usize,
    /// Editor pane state: a multi-line text buffer with its own cursor,
    /// undo history, etc. (See tui_textarea crate.) `'static` lifetime
    /// because we don't borrow from anything else.
    pub editor: TextArea<'static>,
    /// Vertical scroll offset for the results pane (when its row count
    /// exceeds the pane height).
    pub results_scroll: u16,
    /// Horizontal column offset for the results pane. 0 means "show
    /// from column 0 left-to-right until pane is full"; larger values
    /// scroll right (hides leading columns). Reset to 0 on each new
    /// query result.
    pub results_col_offset: usize,
    /// Selected row index in the results pane. ratatui's stateful
    /// Table widget auto-scrolls to keep this row visible. Reset to 0
    /// on each new query.
    pub results_row_cursor: usize,
    /// What the results pane is showing.
    pub query_state: QueryState,
    /// Postgres connection string. None when peng-tui was invoked
    /// without a DB context (e.g. manual `peng-tui --schema PATH`
    /// without PENG_DATABASE_URL set) — query execution then errors
    /// politely instead of crashing.
    pub db_url: Option<String>,
    /// Receiver for the in-flight query's worker thread. Polled by
    /// `poll_query_result()` each tick. Cleared once the result is
    /// consumed.
    pub query_receiver: Option<Receiver<QueryThreadResult>>,
    // ── Pane visibility toggles ────────────────────────────────────
    /// Show the query editor pane in the right-side workspace stack.
    /// Toggled by Shift+E. Default true.
    pub pane_editor_visible: bool,
    /// Show the results pane in the right-side workspace stack.
    /// Toggled by Shift+R. Default true.
    pub pane_results_visible: bool,
    /// Whether the right panel is open. `m` / `Q` toggle it; `[`/`]`
    /// switch tabs while it is open.
    pub right_panel_visible: bool,
    /// Which tab is active inside the right panel.
    pub right_panel_tab: RightPanelTab,
    // ── Named-query panel state ────────────────────────────────────
    /// Named queries fetched from the server. None until the panel is
    /// first opened (lazy); reloaded with `r`.
    pub named_queries: Option<Vec<crate::queries::NamedQuery>>,
    /// Cursor row in the query list pane.
    pub query_list_cursor: usize,
    /// Editable parameter slots for the currently-selected query.
    /// Rebuilt when the cursor moves in the query list.
    pub query_param_inputs: Vec<QueryParamInput>,
    /// Which param slot (by index) is focused in the param form.
    pub query_params_cursor: usize,
    /// Last feedback line from the named-query panel
    /// ("Running…", "3 rows", "Error: …").
    pub named_query_status: String,
    /// True when the schema-diff modal overlay is open. Triggered by
    /// Ctrl+P (only while the migration pane is open); Esc closes.
    /// Side-by-side before/after rendering of pending migrations'
    /// effect on the live schema.
    pub diff_modal_open: bool,
    /// Active rendering mode inside the diff modal. `t` cycles
    /// Text ↔ Diagram while the modal is open.
    pub diff_modal_mode: DiffModalMode,
    /// Saved text-mode scroll position. When the user toggles to
    /// Diagram and back, we restore the text scroll to where they
    /// left off instead of snapping to 0.
    pub diff_text_scroll_saved: u16,
    /// Qualified name (`schema.name`) of the currently-selected table
    /// in Diagram mode. Stored as a string (not an index) because the
    /// after-schema's table order and the graphviz layout's node order
    /// don't necessarily match, and resolving by name keeps both render
    /// and navigation correct.
    pub diff_diagram_cursor: Option<String>,
    /// Active detail level for the diff diagram (Pill / Medium / Full).
    /// `+` / `-` cycle while the modal is in Diagram mode. Layouts at
    /// each level are cached separately in `diff_after_layouts`.
    pub diff_diagram_level: DetailLevel,
    /// "Pin to changes" mode for diagram navigation. When true (the
    /// default), `h/j/k/l` only step between changed tables — the
    /// quick-tour mode for reviewing what a migration affects. When
    /// false, nav steps to any table so the user can explore the
    /// projected schema for context. Toggled with `p` in Diagram mode.
    pub diff_diagram_pin_changes: bool,
    /// Whether the per-table delta drawer is open inside the modal
    /// (Phase 4c). Esc closes the drawer first, then the modal.
    pub diff_diagram_drawer_open: bool,
    /// Lazy-computed graphviz layouts for the projected (after) schema,
    /// one per detail level. Mirrors `diagram_layouts` for the main
    /// view. Populated when [`DiffState`] transitions to `Done` with
    /// an `after` model (Pill is computed eagerly so the first `t`
    /// keystroke is instant; Medium/Full are lazy on first `+` press).
    pub diff_after_layouts: [Option<Result<Layout, LayoutError>>; 3],
    /// Manual pan delta added on top of the selection-centered auto-pan
    /// in Diagram mode. Cmd+arrow / Shift+arrow accumulates into this;
    /// gets reset to (0,0) on every selection move so the next nav
    /// re-anchors on the new selection.
    pub diff_diagram_pan_delta: (i32, i32),
    /// Tentative pan-cursor recorded during render — qualified name of
    /// the layout node nearest the viewport center while the user is
    /// panning. Enter commits this as the real selection. None when
    /// the user isn't actively panning.
    pub diff_diagram_tentative_cursor: Option<String>,
    // ── Migration panel state ──────────────────────────────────────
    /// Absolute path to the migrations directory; populated from
    /// PENG_MIGRATIONS_DIR at startup. None when peng-tui was
    /// launched without the env var (e.g. manual peng-tui --schema
    /// invocation outside of `peng tui`).
    pub migrations_dir: Option<PathBuf>,
    /// Migrations loaded from disk + cross-referenced against the DB.
    /// None until the first time the panel is opened (lazy); reloaded
    /// when the user presses `r` in the panel.
    pub migrations: Option<Vec<Migration>>,
    /// Diagnostic about the LAST applied-migrations DB fetch. Surfaced
    /// in the migration tree title so the user can tell "everything is
    /// pending because the DB says so" apart from "everything is
    /// pending because the DB query failed." None = no fetch yet.
    pub migrations_db_status: Option<MigrationsDbStatus>,
    /// Cursor row in the migration tree pane.
    pub migration_cursor: usize,
    /// Editable buffer for the selected migration's SQL. Same widget
    /// the query editor uses (tui_textarea); replaced wholesale on
    /// selection change.
    pub migration_editor: TextArea<'static>,
    /// Filesystem path that `migration_editor`'s contents originated
    /// from. None when nothing's loaded; consulted by Ctrl+S to know
    /// where to write back.
    pub migration_editor_path: Option<PathBuf>,
    /// Set when the last selection-change load FAILED (file disappeared,
    /// permissions, etc). Render shows it as a friendly inline message
    /// instead of opening an empty editor over the corrupt state.
    pub migration_load_error: Option<String>,
    /// Vertical scroll offset for the migration content pane.
    pub migration_content_scroll: u16,
    /// Name buffer for the CreateMigration mode prompt.
    pub new_migration_name: String,
    /// Last user-action feedback in the migration panel
    /// ("Created X", "Deleted Y", "Refused: Z is applied", etc.).
    /// Shown at the bottom of the migration content pane.
    pub migration_status: String,
    // ── Diff modal ─────────────────────────────────────────────────
    /// Latest diff outcome. Drives what the modal renders.
    pub diff_state: DiffState,
    /// Receiver for the in-flight diff worker thread (None when idle).
    /// Polled each tick by `poll_diff_result()`.
    pub diff_receiver: Option<Receiver<diff::DiffResult>>,
    /// Vertical scroll offset for the diff modal body.
    pub diff_scroll: u16,
    // ── Workspace tabs ─────────────────────────────────────────────
    /// All open workspace tabs. Always has at least 1 entry. Each tab
    /// owns its own editor, results, tree cursor, and right-panel state.
    /// The schema, DB connection, migrations list, and named queries are
    /// shared. Switching tabs calls save_current_tab + restore_from_tab.
    pub tabs: Vec<WorkspaceTab>,
    /// Index into `tabs` of the currently-active workspace.
    pub active_tab: usize,
}

/// Format `value` as a Postgres SQL literal, quoting when the type hint
/// indicates a text-like type. Numeric/boolean hints are left bare.
/// Single quotes inside the value are escaped by doubling them (`''`).
fn sql_literal(value: &str, type_hint: &str) -> String {
    let hint = type_hint.to_lowercase();
    let is_numeric = hint.starts_with("int")
        || hint.starts_with("bigint")
        || hint.starts_with("smallint")
        || hint.starts_with("serial")
        || hint.starts_with("float")
        || hint.starts_with("numeric")
        || hint.starts_with("double")
        || hint.starts_with("real")
        || hint == "bool"
        || hint == "boolean";
    if is_numeric {
        value.to_string()
    } else {
        // Escape embedded single quotes and wrap in single quotes.
        format!("'{}'", value.replace('\'', "''"))
    }
}

impl App {
    pub fn new(schema: Schema) -> Self {
        Self::with_env(
            schema,
            std::env::var("PENG_DATABASE_URL").ok(),
            std::env::var("PENG_MIGRATIONS_DIR").ok().map(PathBuf::from),
        )
    }

    pub fn with_env(
        schema: Schema,
        db_url: Option<String>,
        migrations_dir: Option<PathBuf>,
    ) -> Self {
        Self::with_db_url_inner(schema, db_url, migrations_dir)
    }

    /// Back-compat for the existing `with_db_url` callers (just tests
    /// today). Delegates to the inner builder with no migrations dir.
    #[allow(dead_code)]
    pub fn with_db_url(schema: Schema, db_url: Option<String>) -> Self {
        Self::with_db_url_inner(schema, db_url, None)
    }

    fn with_db_url_inner(
        schema: Schema,
        db_url: Option<String>,
        migrations_dir: Option<PathBuf>,
    ) -> Self {
        let nodes = TreeBuilder::build(&schema);
        // Capture the initial (default) expansion state so new tabs can
        // reset the tree without re-running TreeBuilder every time.
        let initial_expanded: Vec<bool> = nodes.iter().map(|n| n.expanded).collect();
        let mut editor = TextArea::default();
        editor.set_line_number_style(
            ratatui::style::Style::default().fg(ratatui::style::Color::DarkGray),
        );
        let initial_tab = WorkspaceTab {
            name: "Tab 1".into(),
            cursor: 0,
            node_expanded: initial_expanded,
            detail_scroll: 0,
            search_query: String::new(),
            search_matches: Vec::new(),
            search_saved_cursor: 0,
            editor_lines: Vec::new(),
            results_scroll: 0,
            results_col_offset: 0,
            results_row_cursor: 0,
            query_state: QueryState::Idle,
            focus: Focus::Tree,
            mode: Mode::Normal,
            view: View::Explorer,
            pane_editor_visible: true,
            pane_results_visible: true,
            right_panel_visible: false,
            right_panel_tab: RightPanelTab::Migrations,
            migrations_db_status: None,
            migration_cursor: 0,
            migration_editor_lines: Vec::new(),
            migration_editor_path: None,
            migration_load_error: None,
            migration_content_scroll: 0,
            new_migration_name: String::new(),
            migration_status: String::new(),
            named_query_status: String::new(),
            query_list_cursor: 0,
            query_param_inputs: Vec::new(),
            query_params_cursor: 0,
            diagram_level: DetailLevel::Full,
            diagram_level_auto: true,
            diagram_selected: None,
            diagram_drawer_open: false,
            diagram_drawer_scroll: 0,
            diagram_drawer_focused: false,
            diagram_pan: (0, 0),
            diagram_auto_center: true,
            diagram_tentative_selected: None,
        };
        let mut app = Self {
            schema,
            nodes,
            visible: Vec::new(),
            cursor: 0,
            focus: Focus::Tree,
            mode: Mode::Normal,
            view: View::Explorer,
            diagram_layouts: [None, None, None],
            diagram_level: DetailLevel::Full,
            diagram_level_auto: true,
            diagram_selected: None,
            diagram_drawer_open: false,
            diagram_drawer_scroll: 0,
            diagram_drawer_focused: false,
            diagram_pan: (0, 0),
            diagram_auto_center: true,
            diagram_tentative_selected: None,
            diagram_area: None,
            detail_scroll: 0,
            search_query: String::new(),
            search_matches: Vec::new(),
            search_saved_cursor: 0,
            editor,
            results_scroll: 0,
            results_col_offset: 0,
            results_row_cursor: 0,
            query_state: QueryState::Idle,
            db_url,
            query_receiver: None,
            pane_editor_visible: true,
            pane_results_visible: true,
            right_panel_visible: false,
            right_panel_tab: RightPanelTab::Migrations,
            named_queries: None,
            query_list_cursor: 0,
            query_param_inputs: Vec::new(),
            query_params_cursor: 0,
            named_query_status: String::new(),
            diff_modal_open: false,
            diff_modal_mode: DiffModalMode::Text,
            diff_text_scroll_saved: 0,
            diff_diagram_cursor: None,
            diff_diagram_level: DetailLevel::Pill,
            diff_diagram_pin_changes: true,
            diff_diagram_drawer_open: false,
            diff_after_layouts: [None, None, None],
            diff_diagram_pan_delta: (0, 0),
            diff_diagram_tentative_cursor: None,
            migrations_dir,
            migrations: None,
            migrations_db_status: None,
            migration_cursor: 0,
            migration_editor: blank_migration_editor(),
            migration_editor_path: None,
            migration_load_error: None,
            migration_content_scroll: 0,
            new_migration_name: String::new(),
            migration_status: String::new(),
            diff_state: DiffState::Idle,
            diff_receiver: None,
            diff_scroll: 0,
            tabs: vec![initial_tab],
            active_tab: 0,
        };
        app.recompute_visible();
        app
    }

    /// Snapshot the editor's text and submit it for execution on a
    /// worker thread. Returns immediately — the result arrives later
    /// via `poll_query_result()`. While in flight the state is
    /// `Running`; the UI shows "Results · running…".
    pub fn run_query(&mut self) {
        // Drop any prior in-flight receiver so the old query's result
        // (if it lands later) is discarded rather than overwriting a
        // newer one.
        self.query_receiver = None;

        let lines: Vec<String> = self.editor.lines().iter().map(|s| s.to_string()).collect();
        let query = lines.join("\n").trim().to_string();
        if query.is_empty() {
            self.query_state = QueryState::Error("empty query".into());
            return;
        }
        if self.db_url.is_none() {
            self.query_state = QueryState::Error(
                "PENG_DATABASE_URL not set — peng-tui can't execute queries when launched \
                 without a database context. Run via `peng tui` to get one."
                    .into(),
            );
            return;
        }

        let (tx, rx) = std::sync::mpsc::channel();
        self.query_receiver = Some(rx);
        self.query_state = QueryState::Running;
        self.results_scroll = 0;
        self.results_col_offset = 0;
        self.results_row_cursor = 0;

        std::thread::spawn(move || {
            // 0/0 = server defaults (1000 row cap, 30s timeout).
            let _ = tx.send(db::execute(&query, 0, 0));
        });
    }

    /// Move the row cursor in the results pane. `delta` can be negative.
    /// Clamps to [0, rows.len()-1]. No-op when not in Done state.
    pub fn results_move_row_cursor(&mut self, delta: i32) {
        if let QueryState::Done(rs) = &self.query_state {
            if rs.rows.is_empty() {
                return;
            }
            let max = rs.rows.len() - 1;
            let new = (self.results_row_cursor as i64 + delta as i64).clamp(0, max as i64);
            self.results_row_cursor = new as usize;
        }
    }

    /// Pan the results pane left by one column. No-op at column 0.
    pub fn results_scroll_cols_left(&mut self) {
        self.results_col_offset = self.results_col_offset.saturating_sub(1);
    }

    /// Pan right by one column. Clamped so the last column is always
    /// visible (no overshooting into a blank pane).
    pub fn results_scroll_cols_right(&mut self) {
        if let QueryState::Done(rs) = &self.query_state {
            let last = rs.columns.len().saturating_sub(1);
            if self.results_col_offset < last {
                self.results_col_offset += 1;
            }
        }
    }

    /// Non-blocking check: did the worker thread finish? If yes, fold
    /// the result into query_state. Called every tick from the event
    /// loop. Returns true if state changed (useful for triggering a
    /// redraw on the same tick).
    pub fn poll_query_result(&mut self) -> bool {
        let Some(rx) = &self.query_receiver else {
            return false;
        };
        match rx.try_recv() {
            Ok(QueryThreadResult::Ok(rows)) => {
                let row_count = rows.rows.len();
                let duration = rows.duration;
                self.query_state = QueryState::Done(QueryResultSet {
                    columns: rows.columns,
                    rows: rows.rows,
                    duration,
                });
                self.query_receiver = None;
                // Update named-query panel status if we submitted from there.
                if !self.named_query_status.is_empty() {
                    self.named_query_status =
                        format!("{row_count} rows ({:.0}ms)", duration.as_millis());
                }
                true
            }
            Ok(QueryThreadResult::Err(msg)) => {
                self.query_state = QueryState::Error(msg.clone());
                self.query_receiver = None;
                if !self.named_query_status.is_empty() {
                    self.named_query_status = format!("Error: {msg}");
                }
                true
            }
            Err(TryRecvError::Empty) => false,
            Err(TryRecvError::Disconnected) => {
                // Worker thread died without sending — shouldn't
                // happen, but surface it instead of silently hanging.
                let msg = "query worker thread exited unexpectedly";
                self.query_state = QueryState::Error(msg.into());
                self.query_receiver = None;
                if !self.named_query_status.is_empty() {
                    self.named_query_status = format!("Error: {msg}");
                }
                true
            }
        }
    }

    /// Flip between Explorer and Diagram views. Diagram layouts are
    /// computed lazily on the first switch (one per detail level).
    /// Also initializes the diagram selection on the first switch.
    pub fn toggle_view(&mut self) {
        self.view = match self.view {
            View::Explorer => {
                self.ensure_diagram_layouts();
                if self.diagram_selected.is_none() {
                    if let Some(Ok(layout)) = self.current_diagram_layout() {
                        if !layout.nodes.is_empty() {
                            self.diagram_selected = Some(0);
                        }
                    }
                }
                View::Diagram
            }
            View::Diagram => View::Explorer,
        };
    }

    /// Pre-compute the layout for every detail level. Cheap-to-medium
    /// (3 Graphviz subprocess calls, ~150-600ms total); done once at
    /// the first diagram open so subsequent +/- level switches feel
    /// instant.
    fn ensure_diagram_layouts(&mut self) {
        for level in DetailLevel::ALL {
            let idx = level as usize;
            if self.diagram_layouts[idx].is_none() {
                let dot = diagram::dot::build_dot_at_level(&self.schema, level);
                self.diagram_layouts[idx] = Some(diagram::compute_layout(&dot));
            }
        }
    }

    /// Read the layout for the current detail level, if any.
    pub fn current_diagram_layout(&self) -> Option<&Result<Layout, LayoutError>> {
        self.diagram_layouts[self.diagram_level as usize].as_ref()
    }

    /// Step one level more zoomed in. No-op at Full.
    pub fn diagram_zoom_in(&mut self) {
        if let Some(next) = self.diagram_level.zoom_in() {
            self.diagram_level = next;
            self.diagram_level_auto = false;
            // Re-enable auto-center on level change — the canvas
            // dimensions change so a stale pan would put the user
            // somewhere weird.
            self.diagram_pan = (0, 0);
            self.diagram_auto_center = true;
        }
    }

    /// Step one level more zoomed out. No-op at Pill.
    pub fn diagram_zoom_out(&mut self) {
        if let Some(prev) = self.diagram_level.zoom_out() {
            self.diagram_level = prev;
            self.diagram_level_auto = false;
            self.diagram_pan = (0, 0);
            self.diagram_auto_center = true;
        }
    }

    /// Pick the most-detailed level whose canvas fits the given pane
    /// dimensions. Falls back to Pill if even pills don't fit. No-op
    /// if the user has manually set a level (diagram_level_auto = false).
    pub fn diagram_autofit(&mut self, inner_w: u16, inner_h: u16) {
        if !self.diagram_level_auto {
            return;
        }
        for level in [DetailLevel::Full, DetailLevel::Medium, DetailLevel::Pill] {
            let Some(Ok(layout)) = self.diagram_layouts[level as usize].as_ref() else {
                continue;
            };
            let (w, h) = diagram::canvas_size_cells(layout);
            if w <= inner_w && h <= inner_h {
                self.diagram_level = level;
                return;
            }
        }
        // Even pills don't fit — stick with pills and pan.
        self.diagram_level = DetailLevel::Pill;
    }

    /// Pan the diagram viewport by (dx, dy) terminal cells. Bound to
    /// Cmd+arrow and Shift+arrow in Diagram view — lets the user move
    /// the camera without changing selection. The next plain arrow
    /// (selection move) re-enables auto-center and re-anchors on the
    /// new selection.
    pub fn diagram_pan_by(&mut self, dx_cells: i32, dy_cells: i32) {
        if self.diagram_auto_center {
            if let (Some(Ok(layout)), Some(area)) =
                (self.current_diagram_layout(), self.diagram_area)
            {
                self.diagram_pan = effective_diagram_pan(
                    self,
                    layout,
                    area.width.saturating_sub(2),
                    area.height.saturating_sub(2),
                );
            }
        }
        self.diagram_pan.0 += dx_cells;
        self.diagram_pan.1 += dy_cells;
        self.diagram_auto_center = false;
    }

    /// Reset the diagram view: re-enable auto-fit + auto-centering,
    /// clear pan. `0` key binding.
    pub fn diagram_reset_view(&mut self) {
        self.diagram_pan = (0, 0);
        self.diagram_auto_center = true;
        self.diagram_level_auto = true;
        self.diagram_tentative_selected = None;
    }

    /// Commit the tentative pan-cursor as the real selection in the
    /// main Diagram view. Resets pan + re-enables auto_center so the
    /// view re-anchors on the newly-selected card. Returns true when
    /// something was committed (i.e., a different tentative existed).
    pub fn commit_diagram_tentative(&mut self) -> bool {
        let Some(idx) = self.diagram_tentative_selected else {
            return false;
        };
        if self.diagram_selected == Some(idx) {
            return false;
        }
        self.diagram_selected = Some(idx);
        self.diagram_pan = (0, 0);
        self.diagram_auto_center = true;
        self.diagram_tentative_selected = None;
        true
    }
}

// Helpers for the migration editor — kept free-standing so they can
// run before App is fully built.

fn blank_migration_editor() -> TextArea<'static> {
    let mut ta = TextArea::default();
    style_migration_editor(&mut ta);
    ta
}

fn style_migration_editor(ta: &mut TextArea<'static>) {
    ta.set_line_number_style(ratatui::style::Style::default().fg(ratatui::style::Color::DarkGray));
}

impl App {
    /// Toggle the detail drawer in Diagram view. No-op if there's no
    /// selection (since there'd be nothing to show). Always resets
    /// scroll + focus so each open starts at the top, on the diagram
    /// pane (Tab then moves focus to the drawer for scrolling).
    pub fn diagram_toggle_drawer(&mut self) {
        if self.diagram_selected.is_some() {
            self.diagram_drawer_open = !self.diagram_drawer_open;
            self.diagram_drawer_scroll = 0;
            self.diagram_drawer_focused = false;
        }
    }

    /// Tab between the diagram pane and the drawer pane. No-op when
    /// the drawer isn't open. Determines whether arrow keys move
    /// selection or scroll the drawer body.
    pub fn diagram_toggle_focus(&mut self) {
        if self.diagram_drawer_open {
            self.diagram_drawer_focused = !self.diagram_drawer_focused;
        }
    }

    /// Scroll the drawer body down by `n` lines (clamped at u16::MAX).
    /// No clamp against content height — Paragraph just renders blank
    /// when over-scrolled, and the user can scroll back up. Keeping
    /// the clamp simple beats threading content-line counts back to
    /// state.
    pub fn drawer_scroll_down(&mut self, n: u16) {
        self.diagram_drawer_scroll = self.diagram_drawer_scroll.saturating_add(n);
    }

    pub fn drawer_scroll_up(&mut self, n: u16) {
        self.diagram_drawer_scroll = self.diagram_drawer_scroll.saturating_sub(n);
    }

    pub fn drawer_scroll_reset(&mut self) {
        self.diagram_drawer_scroll = 0;
    }

    /// Cycle selection forward through the current layout's node order.
    /// Currently unbound — Tab now switches focus between panes instead.
    /// Kept for a possible future "cycle through unselected" keybind.
    #[allow(dead_code)]
    pub fn diagram_select_cycle(&mut self, forward: bool) {
        let Some(Ok(layout)) = self.current_diagram_layout() else {
            return;
        };
        if layout.nodes.is_empty() {
            return;
        }
        let n = layout.nodes.len();
        let current = self.diagram_selected.unwrap_or(0);
        let next = if forward {
            (current + 1) % n
        } else {
            (current + n - 1) % n
        };
        self.diagram_selected = Some(next);
        // Selection-driven nav supersedes manual pan: re-enable
        // auto-center logic so the renderer can pan-to-selected.
        self.diagram_auto_center = true;
        // Different table → drawer (if open) starts fresh at top.
        self.diagram_drawer_scroll = 0;
    }

    /// Move selection spatially in the given direction. Picks the
    /// nearest node whose center sits within a 90° cone toward the
    /// requested direction. No-op if no such node exists.
    pub fn diagram_select_direction(&mut self, dir: SpatialDirection) {
        let Some(Ok(layout)) = self.current_diagram_layout() else {
            return;
        };
        let Some(current) = self.diagram_selected else {
            // No selection yet — just pick the first node.
            if !layout.nodes.is_empty() {
                self.diagram_selected = Some(0);
            }
            return;
        };
        let from = &layout.nodes[current];

        let mut best: Option<(usize, f64)> = None;
        for (i, n) in layout.nodes.iter().enumerate() {
            if i == current {
                continue;
            }
            let dx = n.x - from.x;
            // Graphviz Y grows up; SpatialDirection::Up == "visually up
            // on screen" == "smaller buffer Y" == "larger graphviz Y".
            let dy = n.y - from.y;
            let in_cone = match dir {
                SpatialDirection::Right => dx > 0.0 && dx.abs() >= dy.abs(),
                SpatialDirection::Left => dx < 0.0 && dx.abs() >= dy.abs(),
                SpatialDirection::Up => dy > 0.0 && dy.abs() >= dx.abs(),
                SpatialDirection::Down => dy < 0.0 && dy.abs() >= dx.abs(),
            };
            if !in_cone {
                continue;
            }
            let dist = dx * dx + dy * dy;
            if best.is_none_or(|(_, b)| dist < b) {
                best = Some((i, dist));
            }
        }
        if let Some((i, _)) = best {
            self.diagram_selected = Some(i);
            self.diagram_auto_center = true;
            self.diagram_drawer_scroll = 0;
        }
    }
}

/// Direction for spatial selection navigation. Up/Down/Left/Right map
/// to arrow keys + hjkl.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SpatialDirection {
    Up,
    Down,
    Left,
    Right,
}

/// Compute the effective pan offset (in cells) the renderer uses.
/// Priority:
///   1. If the user has manually panned (auto_center off): use stored pan.
///   2. If there's a selected node + auto_center on: center on it.
///      This is the "auto-pan to keep selection visible" behavior the
///      arrow keys rely on.
///   3. Else center the entire canvas in the pane (or top-left if it
///      doesn't fit).
pub fn effective_diagram_pan(
    app: &App,
    layout: &diagram::Layout,
    inner_w: u16,
    inner_h: u16,
) -> (i32, i32) {
    if !app.diagram_auto_center {
        return app.diagram_pan;
    }
    if let Some(sel) = app.diagram_selected {
        if let Some(node) = layout.nodes.get(sel) {
            let (cx, cy) = diagram::world_to_canvas_cell(layout, node.x, node.y);
            return (cx - (inner_w as i32) / 2, cy - (inner_h as i32) / 2);
        }
    }
    let (canvas_w, canvas_h) = diagram::canvas_size_cells(layout);
    let cx = if canvas_w < inner_w {
        -((inner_w as i32 - canvas_w as i32) / 2)
    } else {
        0
    };
    let cy = if canvas_h < inner_h {
        -((inner_h as i32 - canvas_h as i32) / 2)
    } else {
        0
    };
    (cx, cy)
}

impl App {
    /// Handle a mouse click at terminal (col, row). In Diagram view,
    /// translates to graphviz coords, hit-tests node bounding boxes,
    /// and (on a hit) switches to Explorer with the matching table
    /// selected. No-op everywhere else.
    pub fn handle_click(&mut self, col: u16, row: u16) {
        // Row 0 is the tab bar — clicking a tab switches to it.
        if row == 0 {
            let mut x: usize = 0;
            for (i, tab) in self.tabs.iter().enumerate() {
                if i > 0 {
                    x += 1; // "│" separator
                }
                let label_len = tab.name.len() + 2; // " Name "
                if (col as usize) < x + label_len {
                    self.switch_tab(i);
                    return;
                }
                x += label_len;
            }
            return;
        }
        if self.view != View::Diagram {
            return;
        }
        let Some(area) = self.diagram_area else {
            return;
        };
        let Some(Ok(layout)) = self.current_diagram_layout() else {
            return;
        };

        // Block-bordered widgets reserve 1 cell on every side; the
        // canvas paints into the interior. Use saturating ops to
        // avoid underflow when area sits at the screen edge.
        let inner_x = area.x.saturating_add(1);
        let inner_y = area.y.saturating_add(1);
        let inner_w = area.width.saturating_sub(2);
        let inner_h = area.height.saturating_sub(2);
        if inner_w == 0 || inner_h == 0 {
            return;
        }
        if col < inner_x || row < inner_y || col >= inner_x + inner_w || row >= inner_y + inner_h {
            return; // clicked the border or outside
        }

        // Pane-cell where the user clicked, relative to the inner area's
        // top-left. Then add the effective pan offset to reach the
        // canvas cell (the global, pre-pan coord space the cards live in).
        let pane_x = (col - inner_x) as i32;
        let pane_y = (row - inner_y) as i32;
        let (effective_pan_x, effective_pan_y) =
            effective_diagram_pan(self, layout, inner_w, inner_h);
        let canvas_cx = pane_x + effective_pan_x;
        let canvas_cy = pane_y + effective_pan_y;

        // First-match wins; node order is Graphviz's emission order,
        // which is typically alphabetical. Overlapping nodes shouldn't
        // happen with a proper layout, so first-match is fine.
        let hit = layout.nodes.iter().find(|n| {
            let (center_x, center_y) = diagram::world_to_canvas_cell(layout, n.x, n.y);
            let (w, h) = diagram::world_size_to_canvas_cells(n.w, n.h);
            let half_w = (w / 2) as i32;
            let half_h = (h / 2) as i32;
            canvas_cx >= center_x - half_w
                && canvas_cx <= center_x + half_w
                && canvas_cy >= center_y - half_h
                && canvas_cy <= center_y + half_h
        });

        if let Some(node) = hit {
            // Diagram-node name is the qualified "schema.name" string
            // we wrote into DOT — match against Table.qualified().
            let target_name = node.name.clone();
            self.jump_to_table_by_qualified(&target_name);
        }
    }

    /// Switch to Explorer view and move the cursor to the tree node
    /// for the table with this qualified name. No-op if no such table.
    fn jump_to_table_by_qualified(&mut self, qualified: &str) {
        let table_idx = self
            .schema
            .tables
            .iter()
            .position(|t| t.qualified() == qualified);
        let Some(table_idx) = table_idx else {
            return;
        };
        let node_id = self
            .nodes
            .iter()
            .position(|n| matches!(n.kind, NodeKind::Table { idx } if idx == table_idx));
        if let Some(node_id) = node_id {
            self.view = View::Explorer;
            self.focus = Focus::Tree;
            self.jump_to_node(node_id);
        }
    }

    /// Walk the tree depth-first, skipping children of collapsed nodes.
    pub fn recompute_visible(&mut self) {
        self.visible.clear();
        let roots: Vec<usize> = self
            .nodes
            .iter()
            .enumerate()
            .filter_map(|(i, n)| (n.depth == 0).then_some(i))
            .collect();
        for id in roots {
            self.push_visible(id);
        }
        // Clamp cursor to the new visible length.
        if self.cursor >= self.visible.len() {
            self.cursor = self.visible.len().saturating_sub(1);
        }
    }

    fn push_visible(&mut self, id: usize) {
        self.visible.push(id);
        if !self.nodes[id].expanded {
            return;
        }
        // Clone the small children Vec to release the immutable borrow
        // on self.nodes before recursing (which mutably borrows self).
        let children = self.nodes[id].children.clone();
        for child in children {
            self.push_visible(child);
        }
    }

    pub fn selected_node(&self) -> Option<&TreeNode> {
        self.visible.get(self.cursor).map(|&id| &self.nodes[id])
    }

    pub fn move_cursor(&mut self, delta: i32) {
        let len = self.visible.len() as i32;
        if len == 0 {
            return;
        }
        let mut next = self.cursor as i32 + delta;
        if next < 0 {
            next = 0;
        }
        if next >= len {
            next = len - 1;
        }
        if next as usize != self.cursor {
            self.cursor = next as usize;
            // New selection → reset detail scroll. Otherwise scrolling
            // through a long table leaves you halfway down the next
            // table's detail pane, which is disorienting.
            self.detail_scroll = 0;
        }
    }

    pub fn expand_selected(&mut self) -> bool {
        let Some(&id) = self.visible.get(self.cursor) else {
            return false;
        };
        let node = &mut self.nodes[id];
        if node.children.is_empty() || node.expanded {
            return false;
        }
        node.expanded = true;
        true
    }

    /// Collapse the node under the cursor — or, if it's already a leaf
    /// (or collapsed), jump the cursor to its parent and collapse THAT.
    /// Matches the muscle memory of nav in tree UIs like nvim-tree.
    pub fn collapse_selected(&mut self) -> bool {
        let Some(&id) = self.visible.get(self.cursor) else {
            return false;
        };
        let node = &self.nodes[id];
        if !node.children.is_empty() && node.expanded {
            self.nodes[id].expanded = false;
            return true;
        }
        // Walk up to find the parent; we only need to scan earlier
        // visible rows of a lesser depth.
        if let Some(parent_vis_idx) = self
            .visible
            .iter()
            .take(self.cursor)
            .rposition(|&pid| self.nodes[pid].depth < self.nodes[id].depth)
        {
            self.cursor = parent_vis_idx;
            self.detail_scroll = 0;
        }
        false
    }

    /// Tab cycles forward through the visible panes only. Hidden panes
    /// (editor/results/migration toggled off) are skipped so Tab can't
    /// strand the user on a pane they can't see.
    pub fn cycle_focus(&mut self) {
        let order = self.visible_focus_order();
        if order.is_empty() {
            return;
        }
        let idx = order.iter().position(|&f| f == self.focus).unwrap_or(0);
        self.focus = order[(idx + 1) % order.len()];
    }

    /// Shift-Tab cycles backward through visible panes.
    pub fn cycle_focus_back(&mut self) {
        let order = self.visible_focus_order();
        if order.is_empty() {
            return;
        }
        let idx = order.iter().position(|&f| f == self.focus).unwrap_or(0);
        self.focus = order[(idx + order.len() - 1) % order.len()];
    }

    /// Focus cycle in display order, filtered to currently-visible
    /// panes. Tree + Detail are always visible.
    fn visible_focus_order(&self) -> Vec<Focus> {
        let mut order = vec![Focus::Tree, Focus::Detail];
        if self.pane_editor_visible {
            order.push(Focus::Editor);
        }
        if self.pane_results_visible {
            order.push(Focus::Results);
        }
        if self.right_panel_visible {
            match self.right_panel_tab {
                RightPanelTab::Migrations => {
                    order.push(Focus::MigrationTree);
                    order.push(Focus::MigrationContent);
                }
                RightPanelTab::Queries => {
                    order.push(Focus::QueryList);
                    order.push(Focus::QueryParams);
                }
            }
        }
        order
    }

    /// Toggle the editor pane in the workspace stack. If the editor
    /// currently has focus and we're hiding it, move focus elsewhere.
    pub fn toggle_pane_editor(&mut self) {
        self.pane_editor_visible = !self.pane_editor_visible;
        if !self.pane_editor_visible && self.focus == Focus::Editor {
            self.focus = Focus::Detail;
        }
    }

    /// Toggle the results pane.
    pub fn toggle_pane_results(&mut self) {
        self.pane_results_visible = !self.pane_results_visible;
        if !self.pane_results_visible && self.focus == Focus::Results {
            self.focus = Focus::Detail;
        }
    }

    /// Open the schema-diff modal. Lazily kicks off a diff run if
    /// nothing's been computed yet. Caller is expected to gate on
    /// `right_panel_visible` (the modal is only meaningful when
    /// migrations are visible).
    pub fn open_diff_modal(&mut self) {
        self.diff_modal_open = true;
        if matches!(self.diff_state, DiffState::Idle) {
            self.run_diff();
        }
    }

    pub fn close_diff_modal(&mut self) {
        self.diff_modal_open = false;
        self.diff_diagram_drawer_open = false;
    }

    /// Cycle the diff modal's rendering mode (Text ↔ Diagram). No-op
    /// when the modal is closed. Preserves per-mode scroll state so
    /// users can flip back and forth without losing position.
    pub fn cycle_diff_modal_mode(&mut self) {
        if !self.diff_modal_open {
            return;
        }
        match self.diff_modal_mode {
            DiffModalMode::Text => {
                self.diff_text_scroll_saved = self.diff_scroll;
                self.diff_modal_mode = DiffModalMode::Diagram;
                // Drop cursor on the first changed table so the user
                // lands somewhere meaningful when entering Diagram mode.
                if self.diff_diagram_cursor.is_none() {
                    self.diff_diagram_cursor = self.first_changed_qualified();
                }
            }
            DiffModalMode::Diagram => {
                self.diff_modal_mode = DiffModalMode::Text;
                self.diff_diagram_drawer_open = false;
                self.diff_scroll = self.diff_text_scroll_saved;
            }
        }
    }

    /// Qualified name of the first changed table in the projected
    /// (after) schema, walking the current layout's node order. None
    /// when no diff is loaded or nothing changed.
    fn first_changed_qualified(&self) -> Option<String> {
        let layout = self.current_diff_layout()?.as_ref().ok()?;
        let diff = self.current_diff()?;
        for node in &layout.nodes {
            if diff.table_kind(&node.name).is_some() {
                return Some(node.name.clone());
            }
        }
        None
    }

    /// Move the diff-diagram cursor spatially. Walks the after-schema
    /// layout for the nearest changed node in the requested direction
    /// (a 90° cone), with the same metric the main diagram uses for
    /// h/j/k/l. Unchanged tables are skipped — they're not drawer-
    /// openable anyway.
    pub fn diff_diagram_select_direction(&mut self, dir: SpatialDirection) {
        let Some(layout) = self.current_diff_layout().and_then(|r| r.as_ref().ok()) else {
            return;
        };
        let Some(diff) = self.current_diff() else {
            return;
        };

        // Find the currently selected node (by qualified name) or
        // fall back to the first changed one.
        let current_idx = self
            .diff_diagram_cursor
            .as_deref()
            .and_then(|q| layout.nodes.iter().position(|n| n.name == q));
        let Some(current) = current_idx else {
            self.diff_diagram_cursor = self.first_changed_qualified();
            return;
        };
        let from = &layout.nodes[current];

        // Two-pass: prefer the 45° wedge for "clearly in that direction";
        // fall back to the full half-plane when nothing matches (common
        // with diagonal layouts where a strict wedge misses neighbors).
        // Graphviz Y grows up; SpatialDirection::Up == larger Y.
        let in_wedge = |dx: f64, dy: f64| match dir {
            SpatialDirection::Right => dx > 0.0 && dx.abs() >= dy.abs(),
            SpatialDirection::Left => dx < 0.0 && dx.abs() >= dy.abs(),
            SpatialDirection::Up => dy > 0.0 && dy.abs() >= dx.abs(),
            SpatialDirection::Down => dy < 0.0 && dy.abs() >= dx.abs(),
        };
        let in_half = |dx: f64, dy: f64| match dir {
            SpatialDirection::Right => dx > 0.0,
            SpatialDirection::Left => dx < 0.0,
            SpatialDirection::Up => dy > 0.0,
            SpatialDirection::Down => dy < 0.0,
        };

        // When pinned to changes, nav skips unchanged tables (the
        // quick-tour mode for reviewing migrations). When unpinned,
        // any table is reachable for free exploration.
        let pinned = self.diff_diagram_pin_changes;
        let pick = |strict: bool| -> Option<usize> {
            let mut best: Option<(usize, f64)> = None;
            for (i, n) in layout.nodes.iter().enumerate() {
                if i == current {
                    continue;
                }
                if pinned && diff.table_kind(&n.name).is_none() {
                    continue;
                }
                let dx = n.x - from.x;
                let dy = n.y - from.y;
                let ok = if strict {
                    in_wedge(dx, dy)
                } else {
                    in_half(dx, dy)
                };
                if !ok {
                    continue;
                }
                let dist = dx * dx + dy * dy;
                if best.is_none_or(|(_, b)| dist < b) {
                    best = Some((i, dist));
                }
            }
            best.map(|(i, _)| i)
        };
        let picked = pick(true).or_else(|| pick(false));
        if let Some(i) = picked {
            self.diff_diagram_cursor = Some(layout.nodes[i].name.clone());
            // Re-anchor the view on the new selection — any manual
            // pan accumulated via Cmd/Shift+arrow gets cleared.
            self.diff_diagram_pan_delta = (0, 0);
        }
    }

    /// Pan the diff diagram viewport by (dx, dy) cells without moving
    /// the selection. Cmd+arrow / Shift+arrow in Diagram mode bind to
    /// this; the next selection move zeroes the delta.
    pub fn diff_diagram_pan_by(&mut self, dx_cells: i32, dy_cells: i32) {
        self.diff_diagram_pan_delta.0 += dx_cells;
        self.diff_diagram_pan_delta.1 += dy_cells;
    }

    /// Commit the tentative pan-cursor as the real selection in the
    /// diff modal's Diagram mode. Resets the manual pan delta so the
    /// view re-centers on the newly-selected card. Returns true when
    /// something was committed.
    pub fn commit_diff_diagram_tentative(&mut self) -> bool {
        let Some(q) = self.diff_diagram_tentative_cursor.clone() else {
            return false;
        };
        // Only commit when the tentative actually differs from the
        // current selection — otherwise Enter falls through to its
        // existing "open drawer" behavior.
        if self.diff_diagram_cursor.as_deref() == Some(q.as_str()) {
            return false;
        }
        self.diff_diagram_cursor = Some(q);
        self.diff_diagram_pan_delta = (0, 0);
        self.diff_diagram_tentative_cursor = None;
        true
    }

    /// Toggle pin-to-changes navigation mode. On every toggle, also
    /// snap the cursor to the nearest changed table when the current
    /// selection is on an unchanged one — keeps the cursor on
    /// something meaningful regardless of which direction we toggled.
    pub fn diff_diagram_toggle_pin(&mut self) {
        if !matches!(self.diff_modal_mode, DiffModalMode::Diagram) {
            return;
        }
        self.diff_diagram_pin_changes = !self.diff_diagram_pin_changes;
        self.diff_diagram_snap_to_change();
    }

    /// If the current cursor isn't on a changed table, move it to the
    /// first changed table in layout order. Used after a pin-toggle so
    /// the selection is always pointed at a diff entry.
    fn diff_diagram_snap_to_change(&mut self) {
        let Some(diff) = self.current_diff() else {
            return;
        };
        let already_on_change = self
            .diff_diagram_cursor
            .as_deref()
            .map(|q| diff.table_kind(q).is_some())
            .unwrap_or(false);
        if !already_on_change {
            self.diff_diagram_cursor = self.first_changed_qualified();
        }
    }

    /// Cycle the diff diagram's detail level (Pill → Medium → Full →
    /// Pill). Triggers a lazy compute of the new level's layout if
    /// it hasn't been built yet.
    pub fn diff_diagram_zoom(&mut self, in_dir: bool) {
        if !matches!(self.diff_modal_mode, DiffModalMode::Diagram) {
            return;
        }
        let cur = self.diff_diagram_level as usize;
        let next = if in_dir {
            // Zoom in: more detail (Pill → Medium → Full).
            (cur + 1).min(2)
        } else {
            // Zoom out: less detail (Full → Medium → Pill).
            cur.saturating_sub(1)
        };
        if next == cur {
            return;
        }
        let level = match next {
            0 => DetailLevel::Pill,
            1 => DetailLevel::Medium,
            _ => DetailLevel::Full,
        };
        self.diff_diagram_level = level;
        self.ensure_diff_after_layout(level);
    }

    fn ensure_diff_after_layout(&mut self, level: DetailLevel) {
        let idx = level as usize;
        if self.diff_after_layouts[idx].is_some() {
            return;
        }
        let DiffState::Done(payload) = &self.diff_state else {
            return;
        };
        let Some(after) = payload.after.as_ref() else {
            return;
        };
        let dot = diagram::dot::build_dot_at_level(after, level);
        self.diff_after_layouts[idx] = Some(diagram::compute_layout(&dot));
    }

    /// Current layout (at the active level) for the diff diagram.
    pub fn current_diff_layout(&self) -> Option<&Result<Layout, LayoutError>> {
        self.diff_after_layouts[self.diff_diagram_level as usize].as_ref()
    }

    fn current_diff(&self) -> Option<&crate::schema_diff::SchemaDiff> {
        let DiffState::Done(payload) = &self.diff_state else {
            return None;
        };
        payload.computed.as_ref()
    }

    /// Open the per-table delta drawer for the currently selected
    /// table. No-op when the selection is unchanged or absent.
    pub fn diff_diagram_open_drawer(&mut self) {
        if !self.diff_modal_open {
            return;
        }
        let Some(q) = self.diff_diagram_cursor.clone() else {
            return;
        };
        let Some(diff) = self.current_diff() else {
            return;
        };
        if diff.table_kind(&q).is_none() {
            return;
        }
        self.diff_diagram_drawer_open = true;
    }

    /// Spawn a background thread that shells out to `peng schema
    /// preview` and sends the result back via a channel. Drops any
    /// prior in-flight receiver so a slow stale run doesn't overwrite
    /// a newer one.
    pub fn run_diff(&mut self) {
        self.diff_receiver = None;
        self.diff_state = DiffState::Running;
        self.diff_scroll = 0;

        let (tx, rx) = std::sync::mpsc::channel();
        self.diff_receiver = Some(rx);
        // Working dir matters: peng resolves peng.yaml relative to
        // wherever it runs. peng-tui inherits its parent's cwd, which
        // is wherever the user ran `peng tui` from — exactly
        // the dir peng cares about.
        std::thread::spawn(move || {
            let _ = tx.send(diff::run_peng_schema_preview());
        });
    }

    /// Non-blocking check on the diff worker — same shape as
    /// poll_query_result. Returns true if state changed.
    pub fn poll_diff_result(&mut self) -> bool {
        let Some(rx) = &self.diff_receiver else {
            return false;
        };
        match rx.try_recv() {
            Ok(diff::DiffResult::Ok {
                diff: text,
                before,
                after,
            }) => {
                let computed = match (before.as_ref(), after.as_ref()) {
                    (Some(b), Some(a)) => Some(crate::schema_diff::compute(b, a)),
                    _ => None,
                };
                // Pre-compute the after-schema's Pill-level layout so
                // the first `t` keystroke doesn't pay the dot-subprocess
                // latency. Medium/Full layouts get computed lazily on
                // first `+` press. Synchronous for simplicity; the diff
                // worker thread already paid the much bigger pg_dump cost.
                self.diff_after_layouts = [None, None, None];
                if let Some(s) = after.as_ref() {
                    let dot = diagram::dot::build_dot_at_level(s, DetailLevel::Pill);
                    self.diff_after_layouts[DetailLevel::Pill as usize] =
                        Some(diagram::compute_layout(&dot));
                }
                self.diff_diagram_level = DetailLevel::Pill;
                self.diff_diagram_cursor = None;
                // Each fresh diff starts pinned to changes — the
                // first action a user takes is usually "what changed?"
                self.diff_diagram_pin_changes = true;
                self.diff_state = DiffState::Done(DiffPayload {
                    text,
                    before,
                    after,
                    computed,
                });
                self.diff_receiver = None;
                true
            }
            Ok(diff::DiffResult::Err(msg)) => {
                self.diff_state = DiffState::Error(msg);
                self.diff_receiver = None;
                true
            }
            Err(std::sync::mpsc::TryRecvError::Empty) => false,
            Err(std::sync::mpsc::TryRecvError::Disconnected) => {
                self.diff_state = DiffState::Error("diff worker exited unexpectedly".into());
                self.diff_receiver = None;
                true
            }
        }
    }

    /// Open the right panel on the Migrations tab, or close it if
    /// it is already open on that tab.
    pub fn toggle_pane_migration(&mut self) {
        if self.right_panel_visible && self.right_panel_tab == RightPanelTab::Migrations {
            self.right_panel_visible = false;
            if matches!(self.focus, Focus::MigrationTree | Focus::MigrationContent) {
                self.focus = Focus::Detail;
            }
        } else {
            self.right_panel_visible = true;
            self.right_panel_tab = RightPanelTab::Migrations;
            if self.migrations.is_none() {
                self.reload_migrations();
            }
            self.focus = Focus::MigrationTree;
        }
    }

    /// Open the right panel on the Queries tab, or close it if it is
    /// already open on that tab.
    pub fn toggle_pane_query_panel(&mut self) {
        if self.right_panel_visible && self.right_panel_tab == RightPanelTab::Queries {
            self.right_panel_visible = false;
            if matches!(self.focus, Focus::QueryList | Focus::QueryParams) {
                self.focus = Focus::Detail;
            }
        } else {
            self.right_panel_visible = true;
            self.right_panel_tab = RightPanelTab::Queries;
            if self.named_queries.is_none() {
                self.reload_named_queries();
            }
            self.focus = Focus::QueryList;
        }
    }

    /// Switch to the next tab in the right panel. No-op when the panel
    /// is closed. Lazy-loads the target tab's data on first visit.
    pub fn cycle_right_panel_tab(&mut self) {
        if !self.right_panel_visible {
            return;
        }
        match self.right_panel_tab {
            RightPanelTab::Migrations => {
                self.right_panel_tab = RightPanelTab::Queries;
                if self.named_queries.is_none() {
                    self.reload_named_queries();
                }
                self.focus = Focus::QueryList;
            }
            RightPanelTab::Queries => {
                self.right_panel_tab = RightPanelTab::Migrations;
                if self.migrations.is_none() {
                    self.reload_migrations();
                }
                self.focus = Focus::MigrationTree;
            }
        }
    }

    /// Switch to the previous tab (same as next when there are two tabs).
    pub fn cycle_right_panel_tab_back(&mut self) {
        self.cycle_right_panel_tab();
    }

    /// (Re-)fetch the named query list via IPC. Called on first open
    /// and on `r` refresh while the query panel is open.
    pub fn reload_named_queries(&mut self) {
        let client = match crate::client::client() {
            Ok(c) => c,
            Err(e) => {
                self.named_queries = Some(Vec::new());
                self.named_query_status = format!("Connect failed: {e:#}");
                return;
            }
        };
        match crate::queries::discover_queries(&client) {
            Ok(list) => {
                if self.query_list_cursor >= list.len() && !list.is_empty() {
                    self.query_list_cursor = list.len() - 1;
                }
                self.load_selected_query_params(&list);
                self.named_queries = Some(list);
                self.named_query_status = String::new();
            }
            Err(e) => {
                self.named_queries = Some(Vec::new());
                self.named_query_status = format!("Load failed: {e}");
            }
        }
    }

    /// Populate `query_param_inputs` from the currently-selected query.
    /// Call after cursor moves in the query list. Resets existing values
    /// so the form is clean for a new query.
    fn load_selected_query_params(&mut self, list: &[crate::queries::NamedQuery]) {
        let Some(q) = list.get(self.query_list_cursor) else {
            self.query_param_inputs = Vec::new();
            return;
        };
        self.query_param_inputs = q
            .params
            .iter()
            .map(|p| QueryParamInput {
                name: p.name.clone(),
                type_hint: p.type_hint.clone(),
                description: p.description.clone(),
                value: String::new(),
            })
            .collect();
        self.query_params_cursor = 0;
    }

    /// Run the currently-selected named query by substituting @param
    /// placeholders with the user-supplied values, then submitting the
    /// resulting SQL to the existing query execution pipeline.
    pub fn run_named_query(&mut self) {
        let queries = match self.named_queries.as_ref() {
            Some(q) => q.clone(),
            None => return,
        };
        let Some(query) = queries.get(self.query_list_cursor) else {
            return;
        };
        // Substitute @name → SQL literal, quoting text-like types so the
        // user never has to type quotes themselves.
        let mut sql = query.sql.clone();
        for input in &self.query_param_inputs {
            let placeholder = format!("@{}", input.name);
            let literal = sql_literal(&input.value, &input.type_hint);
            sql = sql.replace(&placeholder, &literal);
        }
        self.named_query_status = "Running…".into();
        self.submit_sql(&sql);
    }

    /// Submit arbitrary SQL to the query execution thread. Mirrors
    /// `run_query()` but takes the SQL directly instead of reading from
    /// the editor. Resets the results pane scroll / cursor.
    pub fn submit_sql(&mut self, sql: &str) {
        self.query_receiver = None;
        let sql = sql.trim().to_string();
        if sql.is_empty() {
            self.query_state = QueryState::Error("empty query".into());
            return;
        }
        if self.db_url.is_none() {
            self.query_state = QueryState::Error(
                "PENG_DATABASE_URL not set — run via `peng tui` to get one.".into(),
            );
            return;
        }
        let (tx, rx) = std::sync::mpsc::channel();
        self.query_receiver = Some(rx);
        self.query_state = QueryState::Running;
        self.results_scroll = 0;
        self.results_col_offset = 0;
        self.results_row_cursor = 0;
        std::thread::spawn(move || {
            let _ = tx.send(crate::db::execute(&sql, 0, 0));
        });
    }

    /// Move the query list cursor by delta rows; clamps to valid range.
    pub fn query_list_cursor_move(&mut self, delta: i32) {
        let Some(list) = self.named_queries.as_ref() else {
            return;
        };
        if list.is_empty() {
            return;
        }
        let max = list.len() - 1;
        let new = (self.query_list_cursor as i64 + delta as i64).clamp(0, max as i64);
        let new = new as usize;
        if new != self.query_list_cursor {
            self.query_list_cursor = new;
            let list = list.clone();
            self.load_selected_query_params(&list);
        }
    }

    /// Move the param-form cursor by delta rows; clamps to valid range.
    pub fn query_params_cursor_move(&mut self, delta: i32) {
        if self.query_param_inputs.is_empty() {
            return;
        }
        let max = self.query_param_inputs.len() - 1;
        let new = (self.query_params_cursor as i64 + delta as i64).clamp(0, max as i64);
        self.query_params_cursor = new as usize;
    }

    /// Append a character to the focused param's value.
    pub fn query_param_type_char(&mut self, c: char) {
        if let Some(p) = self.query_param_inputs.get_mut(self.query_params_cursor) {
            p.value.push(c);
        }
    }

    /// Delete the last character of the focused param's value.
    pub fn query_param_backspace(&mut self) {
        if let Some(p) = self.query_param_inputs.get_mut(self.query_params_cursor) {
            p.value.pop();
        }
    }

    /// (Re-)fetch the migration list + applied state via IPC. Called
    /// from toggle_pane_migration's first-open path and from the user's
    /// `r` refresh. Records the IPC outcome in `migrations_db_status`
    /// so the title bar can explain failures.
    pub fn reload_migrations(&mut self) {
        let client = match crate::client::client() {
            Ok(c) => c,
            Err(e) => {
                self.migrations = Some(Vec::new());
                self.migrations_db_status =
                    Some(MigrationsDbStatus::ConnectFailed(format!("{e:#}")));
                return;
            }
        };
        let list = match migrations::discover_migrations(&client) {
            Ok(l) => l,
            Err(e) => {
                self.migrations = Some(Vec::new());
                self.migrations_db_status = Some(MigrationsDbStatus::QueryFailed(e));
                return;
            }
        };
        let applied_count = list.iter().filter(|m| m.applied).count();
        self.migrations_db_status = Some(MigrationsDbStatus::Ok { applied_count });
        // Reset cursor + content if list shrank past the old cursor.
        if list.is_empty() {
            self.migration_cursor = 0;
            self.migration_editor = blank_migration_editor();
            self.migration_editor_path = None;
            self.migration_load_error = Some("(no migrations in dir)".into());
        } else {
            if self.migration_cursor >= list.len() {
                self.migration_cursor = list.len() - 1;
            }
            self.load_selected_migration_content(&list);
        }
        self.migrations = Some(list);
        self.migration_content_scroll = 0;
    }

    /// Read the currently-cursor-pointed-at migration's SQL into the
    /// editor. Caller passes the list to avoid the borrow-checker
    /// dance of accessing `self.migrations` inline. Replaces the
    /// editor's contents wholesale — unsaved edits in the previous
    /// file are discarded (status surfaces this).
    fn load_selected_migration_content(&mut self, list: &[Migration]) {
        let Some(m) = list.get(self.migration_cursor) else {
            return;
        };
        let client = match crate::client::client() {
            Ok(c) => c,
            Err(e) => {
                self.migration_editor = blank_migration_editor();
                self.migration_editor_path = None;
                self.migration_load_error = Some(format!("{e:#}"));
                return;
            }
        };
        match migrations::read_migration_sql(&client, &m.version) {
            Ok(text) => {
                let lines: Vec<String> = text.lines().map(|s| s.to_string()).collect();
                let mut editor = TextArea::new(lines);
                style_migration_editor(&mut editor);
                self.migration_editor = editor;
                self.migration_editor_path = Some(m.path.clone());
                self.migration_load_error = None;
            }
            Err(e) => {
                self.migration_editor = blank_migration_editor();
                self.migration_editor_path = None;
                self.migration_load_error = Some(e);
            }
        }
        self.migration_content_scroll = 0;
    }

    /// Write the editor's lines back to the file it was loaded from.
    /// `Ctrl+S` in MigrationContent focus. Refuses if nothing's loaded
    /// or the migration is applied (defense-in-depth — UI hides this
    /// too).
    pub fn save_migration_content(&mut self) -> Result<(), String> {
        let Some(path) = self.migration_editor_path.clone() else {
            return Err("no migration loaded".into());
        };
        // Pull the selected migration's version + applied flag before
        // mutably borrowing self.migration_editor.
        let (version, applied, label) = match self
            .migrations
            .as_ref()
            .and_then(|l| l.get(self.migration_cursor))
        {
            Some(m) => (m.version.clone(), m.applied, m.label()),
            None => return Err("no migration selected".into()),
        };
        if applied {
            return Err(format!(
                "{label} is applied — edits would diverge from the recorded history",
            ));
        }
        let client = crate::client::client().map_err(|e| format!("{e:#}"))?;
        let body = self.migration_editor.lines().join("\n");
        migrations::write_migration_sql(&client, &version, &body)?;
        self.migration_status = format!(
            "Saved {}",
            path.file_name()
                .map(|s| s.to_string_lossy().into_owned())
                .unwrap_or_default()
        );
        Ok(())
    }

    /// Is the currently-selected migration already applied? Drives
    /// read-only enforcement in the MigrationContent pane (input
    /// handler + title bar both check this).
    pub fn selected_migration_is_applied(&self) -> bool {
        self.migrations
            .as_ref()
            .and_then(|l| l.get(self.migration_cursor))
            .map(|m| m.applied)
            .unwrap_or(false)
    }

    /// Move the migration tree cursor by `delta`, clamping to bounds.
    /// Triggers a re-read of the newly-selected file's SQL.
    pub fn migration_cursor_move(&mut self, delta: i32) {
        let Some(list) = self.migrations.as_ref() else {
            return;
        };
        if list.is_empty() {
            return;
        }
        let len = list.len() as i32;
        let new = (self.migration_cursor as i32 + delta).clamp(0, len - 1);
        if new as usize != self.migration_cursor {
            self.migration_cursor = new as usize;
            // Re-clone the list and load — sidestep the borrow issue.
            let list_clone = list.clone();
            self.load_selected_migration_content(&list_clone);
        }
    }

    /// Scroll the migration content pane vertically.
    pub fn migration_content_scroll_by(&mut self, delta: i32) {
        let cur = self.migration_content_scroll as i32 + delta;
        self.migration_content_scroll = cur.max(0) as u16;
    }

    // ── Create migration ───────────────────────────────────────────

    pub fn enter_create_migration(&mut self) {
        self.mode = Mode::CreateMigration;
        self.new_migration_name.clear();
    }

    pub fn exit_create_migration(&mut self) {
        self.mode = Mode::Normal;
        self.new_migration_name.clear();
    }

    pub fn create_migration_push(&mut self, c: char) {
        // Only allow alphanumeric + underscore — matches peng's
        // filename regex so we don't generate something invalid.
        if c.is_ascii_alphanumeric() || c == '_' {
            self.new_migration_name.push(c);
        }
    }

    pub fn create_migration_pop(&mut self) {
        self.new_migration_name.pop();
    }

    /// Commit the create-migration prompt: write `.up.sql` + `.down.sql`
    /// files with a starter template, reload the list, position cursor
    /// on the new one. Returns Err with a human-readable reason on
    /// failure (rendered in migration_status).
    pub fn create_migration_commit(&mut self) -> Result<(), String> {
        let name = self.new_migration_name.trim().to_string();
        if name.is_empty() {
            return Err("name is empty".into());
        }
        let client = crate::client::client().map_err(|e| format!("{e:#}"))?;
        let created = migrations::create_migration(&client, &name)?;
        let version = created.version.clone();
        let up_label = created.label();
        self.reload_migrations();
        if let Some(list) = self.migrations.as_ref() {
            if let Some(pos) = list.iter().position(|m| m.version == version) {
                self.migration_cursor = pos;
                let list_clone = list.clone();
                self.load_selected_migration_content(&list_clone);
            }
        }
        self.migration_status = format!("Created {up_label}");
        Ok(())
    }

    // ── Delete migration ───────────────────────────────────────────

    pub fn enter_confirm_delete_migration(&mut self) {
        // Sanity-gate at this layer too (not just the input handler):
        // refuse to even prompt if the selection is applied or absent.
        let Some(list) = self.migrations.as_ref() else {
            return;
        };
        let Some(m) = list.get(self.migration_cursor) else {
            return;
        };
        if m.applied {
            self.migration_status = format!("Refused: {} is applied — won't delete", m.label());
            return;
        }
        self.mode = Mode::ConfirmDeleteMigration;
    }

    pub fn exit_confirm_delete_migration(&mut self) {
        self.mode = Mode::Normal;
    }

    /// Commit the delete-confirm: removes both .up.sql + .down.sql for
    /// the selected migration, reloads the list. Refuses if the
    /// migration is applied (defense in depth — input layer also blocks).
    pub fn delete_migration_commit(&mut self) -> Result<(), String> {
        let Some(list) = self.migrations.clone() else {
            return Err("no migrations loaded".into());
        };
        let Some(m) = list.get(self.migration_cursor) else {
            return Err("nothing selected".into());
        };
        if m.applied {
            return Err(format!("{} is applied — refuse to delete", m.label()));
        }
        let label = m.label();
        let version = m.version.clone();
        let client = crate::client::client().map_err(|e| format!("{e:#}"))?;
        migrations::delete_migration(&client, &version)?;
        self.reload_migrations();
        // Keep cursor in bounds.
        if let Some(list) = self.migrations.as_ref() {
            if !list.is_empty() && self.migration_cursor >= list.len() {
                self.migration_cursor = list.len() - 1;
                let list_clone = list.clone();
                self.load_selected_migration_content(&list_clone);
            }
        }
        self.migration_status = format!("Deleted {label}");
        Ok(())
    }

    pub fn toggle_help(&mut self) {
        self.mode = match self.mode {
            Mode::Help => Mode::Normal,
            _ => Mode::Help,
        };
    }

    pub fn enter_search(&mut self) {
        self.mode = Mode::Search;
        self.search_query.clear();
        self.search_matches.clear();
        self.search_saved_cursor = self.cursor;
    }

    /// Exit search mode. If `commit` is false (Esc), restore the
    /// cursor to where it was before search started and clear matches
    /// (no `n`/`N` cycling after a cancel — feels more "undo"-y).
    pub fn exit_search(&mut self, commit: bool) {
        if !commit {
            let saved = self.search_saved_cursor;
            if saved < self.visible.len() {
                self.cursor = saved;
                self.detail_scroll = 0;
            }
            self.search_query.clear();
            self.search_matches.clear();
        }
        self.mode = Mode::Normal;
    }

    /// Append a character to the search query and jump-to-match.
    pub fn search_push(&mut self, c: char) {
        self.search_query.push(c);
        self.apply_search();
    }

    /// Pop the last character from the search query and re-jump.
    pub fn search_pop(&mut self) {
        self.search_query.pop();
        self.apply_search();
    }

    /// Re-collect matches for the current query and jump to the first.
    /// Empty query clears matches but doesn't move the cursor (so
    /// holding backspace doesn't feel like the cursor's running away).
    fn apply_search(&mut self) {
        if self.search_query.is_empty() {
            self.search_matches.clear();
            return;
        }
        let needle = self.search_query.to_lowercase();
        let schema_ref = &self.schema;
        self.search_matches = self
            .nodes
            .iter()
            .enumerate()
            .filter_map(|(id, n)| {
                n.search_label(schema_ref)
                    .filter(|lbl| lbl.to_lowercase().contains(&needle))
                    .map(|_| id)
            })
            .collect();
        if let Some(&first) = self.search_matches.first() {
            self.jump_to_node(first);
        }
    }

    /// Auto-expand the ancestor chain of `target`, refresh `visible`,
    /// then move the cursor to point at `target` (if found).
    fn jump_to_node(&mut self, target: usize) {
        let mut cur = self.nodes[target].parent;
        while let Some(pid) = cur {
            self.nodes[pid].expanded = true;
            cur = self.nodes[pid].parent;
        }
        self.recompute_visible();
        if let Some(vis_idx) = self.visible.iter().position(|&id| id == target) {
            self.cursor = vis_idx;
            self.detail_scroll = 0;
        }
    }

    /// Jump to the next search match strictly after the cursor's node
    /// (or wrap to the first match). No-op if there are no matches.
    pub fn next_match(&mut self) {
        self.cycle_match(true);
    }

    /// Jump to the previous search match before the cursor's node.
    pub fn prev_match(&mut self) {
        self.cycle_match(false);
    }

    // ── Workspace tab management ───────────────────────────────────

    /// Snapshot the current live App fields into `tabs[active_tab]`.
    /// In-flight queries are downgraded to Idle so a stale "Running"
    /// status doesn't mislead when the tab is restored later.
    fn save_current_tab(&mut self) {
        let name = self.tabs[self.active_tab].name.clone();
        let query_state = match &self.query_state {
            QueryState::Running => QueryState::Idle,
            other => other.clone(),
        };
        self.tabs[self.active_tab] = WorkspaceTab {
            name,
            cursor: self.cursor,
            node_expanded: self.nodes.iter().map(|n| n.expanded).collect(),
            detail_scroll: self.detail_scroll,
            search_query: self.search_query.clone(),
            search_matches: self.search_matches.clone(),
            search_saved_cursor: self.search_saved_cursor,
            editor_lines: self.editor.lines().iter().map(|s| s.to_string()).collect(),
            results_scroll: self.results_scroll,
            results_col_offset: self.results_col_offset,
            results_row_cursor: self.results_row_cursor,
            query_state,
            focus: self.focus,
            mode: self.mode,
            view: self.view,
            pane_editor_visible: self.pane_editor_visible,
            pane_results_visible: self.pane_results_visible,
            right_panel_visible: self.right_panel_visible,
            right_panel_tab: self.right_panel_tab,
            migrations_db_status: self.migrations_db_status.clone(),
            migration_cursor: self.migration_cursor,
            migration_editor_lines: self
                .migration_editor
                .lines()
                .iter()
                .map(|s| s.to_string())
                .collect(),
            migration_editor_path: self.migration_editor_path.clone(),
            migration_load_error: self.migration_load_error.clone(),
            migration_content_scroll: self.migration_content_scroll,
            new_migration_name: self.new_migration_name.clone(),
            migration_status: self.migration_status.clone(),
            named_query_status: self.named_query_status.clone(),
            query_list_cursor: self.query_list_cursor,
            query_param_inputs: self.query_param_inputs.clone(),
            query_params_cursor: self.query_params_cursor,
            diagram_level: self.diagram_level,
            diagram_level_auto: self.diagram_level_auto,
            diagram_selected: self.diagram_selected,
            diagram_drawer_open: self.diagram_drawer_open,
            diagram_drawer_scroll: self.diagram_drawer_scroll,
            diagram_drawer_focused: self.diagram_drawer_focused,
            diagram_pan: self.diagram_pan,
            diagram_auto_center: self.diagram_auto_center,
            diagram_tentative_selected: self.diagram_tentative_selected,
        };
    }

    /// Restore live App fields from a tab snapshot. Drops any in-flight
    /// query receiver (the worker result would race with the restored
    /// state). Diagram layouts are shared across tabs and are not reset.
    fn restore_from_tab(&mut self, tab: WorkspaceTab) {
        // Tree — apply saved expansion state, then rebuild visible.
        for (i, expanded) in tab.node_expanded.into_iter().enumerate() {
            if let Some(n) = self.nodes.get_mut(i) {
                n.expanded = expanded;
            }
        }
        self.recompute_visible();
        self.cursor = tab.cursor.min(self.visible.len().saturating_sub(1));
        self.detail_scroll = tab.detail_scroll;
        // Search
        self.search_query = tab.search_query;
        self.search_matches = tab.search_matches;
        self.search_saved_cursor = tab.search_saved_cursor;
        // Editor
        let mut editor = TextArea::new(tab.editor_lines);
        editor.set_line_number_style(
            ratatui::style::Style::default().fg(ratatui::style::Color::DarkGray),
        );
        self.editor = editor;
        // Results
        self.results_scroll = tab.results_scroll;
        self.results_col_offset = tab.results_col_offset;
        self.results_row_cursor = tab.results_row_cursor;
        self.query_state = tab.query_state;
        self.query_receiver = None; // cancel any in-flight query
                                    // Focus / mode / view
        self.focus = tab.focus;
        self.mode = tab.mode;
        self.view = tab.view;
        // Pane visibility
        self.pane_editor_visible = tab.pane_editor_visible;
        self.pane_results_visible = tab.pane_results_visible;
        self.right_panel_visible = tab.right_panel_visible;
        self.right_panel_tab = tab.right_panel_tab;
        // Migration panel
        self.migrations_db_status = tab.migrations_db_status;
        self.migration_cursor = tab.migration_cursor;
        let mut migration_editor = TextArea::new(tab.migration_editor_lines);
        style_migration_editor(&mut migration_editor);
        self.migration_editor = migration_editor;
        self.migration_editor_path = tab.migration_editor_path;
        self.migration_load_error = tab.migration_load_error;
        self.migration_content_scroll = tab.migration_content_scroll;
        self.new_migration_name = tab.new_migration_name;
        self.migration_status = tab.migration_status;
        // Query panel
        self.named_query_status = tab.named_query_status;
        self.query_list_cursor = tab.query_list_cursor;
        self.query_param_inputs = tab.query_param_inputs;
        self.query_params_cursor = tab.query_params_cursor;
        // Diagram (layouts are shared/cached — not reset on tab switch)
        self.diagram_level = tab.diagram_level;
        self.diagram_level_auto = tab.diagram_level_auto;
        self.diagram_selected = tab.diagram_selected;
        self.diagram_drawer_open = tab.diagram_drawer_open;
        self.diagram_drawer_scroll = tab.diagram_drawer_scroll;
        self.diagram_drawer_focused = tab.diagram_drawer_focused;
        self.diagram_pan = tab.diagram_pan;
        self.diagram_auto_center = tab.diagram_auto_center;
        self.diagram_tentative_selected = tab.diagram_tentative_selected;
    }

    /// Build a fresh (default-state) tab snapshot. Rebuilds the tree
    /// from the schema to get the correct initial expansion state.
    fn fresh_tab(&self, name: String) -> WorkspaceTab {
        let fresh_nodes = TreeBuilder::build(&self.schema);
        WorkspaceTab {
            name,
            cursor: 0,
            node_expanded: fresh_nodes.iter().map(|n| n.expanded).collect(),
            detail_scroll: 0,
            search_query: String::new(),
            search_matches: Vec::new(),
            search_saved_cursor: 0,
            editor_lines: Vec::new(),
            results_scroll: 0,
            results_col_offset: 0,
            results_row_cursor: 0,
            query_state: QueryState::Idle,
            focus: Focus::Tree,
            mode: Mode::Normal,
            view: View::Explorer,
            pane_editor_visible: true,
            pane_results_visible: true,
            right_panel_visible: false,
            right_panel_tab: RightPanelTab::Migrations,
            migrations_db_status: None,
            migration_cursor: 0,
            migration_editor_lines: Vec::new(),
            migration_editor_path: None,
            migration_load_error: None,
            migration_content_scroll: 0,
            new_migration_name: String::new(),
            migration_status: String::new(),
            named_query_status: String::new(),
            query_list_cursor: 0,
            query_param_inputs: Vec::new(),
            query_params_cursor: 0,
            diagram_level: DetailLevel::Full,
            diagram_level_auto: true,
            diagram_selected: None,
            diagram_drawer_open: false,
            diagram_drawer_scroll: 0,
            diagram_drawer_focused: false,
            diagram_pan: (0, 0),
            diagram_auto_center: true,
            diagram_tentative_selected: None,
        }
    }

    /// Open a new blank workspace tab. Saves the current tab's state
    /// first so switching back restores exactly where you left off.
    pub fn new_tab(&mut self) {
        self.save_current_tab();
        let n = self.tabs.len() + 1;
        let tab = self.fresh_tab(format!("Tab {n}"));
        self.tabs.push(tab);
        self.active_tab = self.tabs.len() - 1;
        self.query_receiver = None;
        self.diff_receiver = None;
        let fresh = self.tabs[self.active_tab].clone();
        self.restore_from_tab(fresh);
    }

    /// Close the current tab. No-op when only one tab is open.
    /// The adjacent tab (preferring left) becomes active.
    pub fn close_tab(&mut self) {
        if self.tabs.len() <= 1 {
            return;
        }
        self.tabs.remove(self.active_tab);
        if self.active_tab >= self.tabs.len() {
            self.active_tab = self.tabs.len() - 1;
        }
        let tab = self.tabs[self.active_tab].clone();
        self.restore_from_tab(tab);
    }

    /// Switch to the tab at `idx`. No-op when `idx` is out of range or
    /// equals the current tab. Saves current state before switching.
    pub fn switch_tab(&mut self, idx: usize) {
        if idx >= self.tabs.len() || idx == self.active_tab {
            return;
        }
        self.save_current_tab();
        self.active_tab = idx;
        let tab = self.tabs[idx].clone();
        self.restore_from_tab(tab);
    }

    /// Cycle to the next tab (wraps around).
    pub fn next_tab(&mut self) {
        let next = (self.active_tab + 1) % self.tabs.len();
        self.switch_tab(next);
    }

    /// Cycle to the previous tab (wraps around).
    pub fn prev_tab(&mut self) {
        let prev = if self.active_tab == 0 {
            self.tabs.len() - 1
        } else {
            self.active_tab - 1
        };
        self.switch_tab(prev);
    }

    fn cycle_match(&mut self, forward: bool) {
        if self.search_matches.is_empty() {
            return;
        }
        let cur_id = self.visible.get(self.cursor).copied().unwrap_or(0);
        let pos = self
            .search_matches
            .iter()
            .position(|&m| m == cur_id)
            .or_else(|| {
                // Cursor isn't on a match — find the closest one in the
                // requested direction.
                if forward {
                    self.search_matches.iter().position(|&m| m > cur_id)
                } else {
                    self.search_matches.iter().rposition(|&m| m < cur_id)
                }
            });
        let next = match pos {
            Some(i) if forward => (i + 1) % self.search_matches.len(),
            Some(i) => (i + self.search_matches.len() - 1) % self.search_matches.len(),
            None => {
                // No "next" past the end / "prev" before the start —
                // wrap to the opposite extreme.
                if forward {
                    0
                } else {
                    self.search_matches.len() - 1
                }
            }
        };
        let target = self.search_matches[next];
        self.jump_to_node(target);
    }
}
