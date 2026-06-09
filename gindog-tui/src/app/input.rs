//! Key dispatch. Translates a crossterm KeyEvent into an [`Action`],
//! then mutates the [`App`] to match. Keeping this in a separate
//! module makes the keymap easy to find and tweak.

use crossterm::event::{KeyCode, KeyEvent, KeyModifiers};
use tui_textarea::Input;

use super::state::{App, Focus, Mode, RightPanelTab, SpatialDirection, View};

pub enum Action {
    Quit,
    None,
}

pub fn handle_key(app: &mut App, key: KeyEvent) -> Action {
    // Ctrl-C / Ctrl-D quit regardless of mode — universal escape hatch.
    if key.modifiers.contains(KeyModifiers::CONTROL)
        && matches!(key.code, KeyCode::Char('c') | KeyCode::Char('d'))
    {
        return Action::Quit;
    }

    // ── Workspace tab management — always active, any mode/pane ──────
    let tab_ctrl = key.modifiers.contains(KeyModifiers::CONTROL);
    let tab_alt = key.modifiers.contains(KeyModifiers::ALT);
    if tab_ctrl && !tab_alt {
        match key.code {
            KeyCode::Char('t') => {
                app.new_tab();
                return Action::None;
            }
            KeyCode::Char('w') => {
                app.close_tab();
                return Action::None;
            }
            _ => {}
        }
    }
    if tab_alt && !tab_ctrl {
        match key.code {
            KeyCode::Char('[') => {
                app.prev_tab();
                return Action::None;
            }
            KeyCode::Char(']') => {
                app.next_tab();
                return Action::None;
            }
            KeyCode::Char(c) if c.is_ascii_digit() && c != '0' => {
                let idx = (c as usize).saturating_sub('1' as usize);
                app.switch_tab(idx);
                return Action::None;
            }
            _ => {}
        }
    }
    // { / } — switch tabs from any pane or mode.
    // macOS + kitty keyboard protocol may report { as Char('[') + SHIFT
    // (base key + modifier) rather than Char('{'). Match both forms.
    // F2 / F3 are reliable fallbacks that no terminal intercepts.
    if !tab_ctrl && !tab_alt {
        let shift = key.modifiers.contains(KeyModifiers::SHIFT);
        match key.code {
            KeyCode::Char('{') | KeyCode::Char('[') if shift => {
                app.prev_tab();
                return Action::None;
            }
            KeyCode::Char('}') | KeyCode::Char(']') if shift => {
                app.next_tab();
                return Action::None;
            }
            KeyCode::F(2) => {
                app.prev_tab();
                return Action::None;
            }
            KeyCode::F(3) => {
                app.next_tab();
                return Action::None;
            }
            _ => {}
        }
    }

    match app.mode {
        Mode::Help => handle_help(app, key),
        Mode::Search => handle_search(app, key),
        Mode::CreateMigration => handle_create_migration(app, key),
        Mode::ConfirmDeleteMigration => handle_confirm_delete_migration(app, key),
        Mode::Normal => handle_normal(app, key),
    }
}

fn handle_create_migration(app: &mut App, key: KeyEvent) -> Action {
    match key.code {
        KeyCode::Esc => app.exit_create_migration(),
        KeyCode::Backspace => app.create_migration_pop(),
        KeyCode::Enter => {
            if let Err(e) = app.create_migration_commit() {
                app.migration_status = format!("Create failed: {e}");
            }
            app.exit_create_migration();
        }
        KeyCode::Char(c) if !key.modifiers.contains(KeyModifiers::CONTROL) => {
            app.create_migration_push(c);
        }
        _ => {}
    }
    Action::None
}

fn handle_confirm_delete_migration(app: &mut App, key: KeyEvent) -> Action {
    match key.code {
        // y / Y confirms. Anything else (Esc, n, N, any other key)
        // cancels — least-surprise so a stray keypress doesn't delete.
        KeyCode::Char('y') | KeyCode::Char('Y') => {
            if let Err(e) = app.delete_migration_commit() {
                app.migration_status = format!("Delete failed: {e}");
            }
            app.exit_confirm_delete_migration();
        }
        _ => app.exit_confirm_delete_migration(),
    }
    Action::None
}

fn handle_help(app: &mut App, key: KeyEvent) -> Action {
    // Help is informational. Any key closes it. q still quits the app
    // (the muscle memory you'd expect after pressing ?).
    if matches!(key.code, KeyCode::Char('q')) {
        return Action::Quit;
    }
    app.toggle_help();
    Action::None
}

fn handle_search(app: &mut App, key: KeyEvent) -> Action {
    match key.code {
        KeyCode::Esc => app.exit_search(false),
        KeyCode::Enter => app.exit_search(true),
        KeyCode::Backspace => app.search_pop(),
        // Plain printable chars go into the query. Modifier-bearing
        // chars (Ctrl/Alt) are silently ignored to avoid surprises.
        KeyCode::Char(c) if !key.modifiers.contains(KeyModifiers::CONTROL) => {
            app.search_push(c);
        }
        _ => {}
    }
    Action::None
}

fn handle_normal(app: &mut App, key: KeyEvent) -> Action {
    // Global keys (work in every view + every pane). Editor focus is
    // checked SECOND so that Esc/Ctrl+C still quit even when typing.
    let ctrl = key.modifiers.contains(KeyModifiers::CONTROL);
    let alt = key.modifiers.contains(KeyModifiers::ALT);
    let meta = key.modifiers.contains(KeyModifiers::META);
    let shift = key.modifiers.contains(KeyModifiers::SHIFT);

    // ── Run-query bindings ────────────────────────────────────────
    // Primary: Shift+Enter. Cross-platform muscle memory (Discord,
    // Slack, Notion all use Shift+Enter for one thing while Enter
    // does another). Requires the terminal to forward the SHIFT
    // modifier on Enter, which needs the kitty keyboard protocol —
    // we opt into it in main.rs:enter_tui. Modern terminals
    // (Kitty / Ghostty / WezTerm / Foot / iTerm2 3.5+ / Win Terminal /
    // Warp) support it; older terminals get the fallbacks below.
    //
    // Fallbacks for terminals without kitty protocol:
    //   Ctrl+R            classic SQL-run; works in every terminal
    //   F5                always works (no terminal ever intercepts)
    //   Alt/Option+Enter  works in some terminal configs
    //   Ctrl+Enter        works in some terminal configs
    //   Cmd+Enter         only when terminal forwards META
    let is_run_key = (matches!(key.code, KeyCode::Enter) && (shift || ctrl || alt || meta))
        || matches!(key.code, KeyCode::F(5))
        || (matches!(key.code, KeyCode::Char('r')) && ctrl && !alt);
    if is_run_key {
        if app.view == View::Explorer {
            // When the query panel is focused, Ctrl+R runs the named query.
            if matches!(app.focus, Focus::QueryList | Focus::QueryParams) {
                app.run_named_query();
            } else {
                app.run_query();
            }
        }
        return Action::None;
    }

    // Ctrl+S saves the migration editor when that pane has focus.
    // Refuses (with a status hint) on applied migrations — they're
    // the historical record and shouldn't drift from what was run.
    // Bonus: when the diff modal is currently open, a successful save
    // also re-runs the diff so the modal reflects the latest file
    // content without an extra keystroke.
    if matches!(key.code, KeyCode::Char('s')) && ctrl && !alt {
        if app.view == View::Explorer && app.focus == Focus::MigrationContent {
            if app.selected_migration_is_applied() {
                app.migration_status = "Read-only — applied migrations can't be edited".into();
            } else {
                match app.save_migration_content() {
                    Err(e) => app.migration_status = format!("Save failed: {e}"),
                    Ok(()) => {
                        if app.diff_modal_open {
                            app.run_diff();
                        }
                    }
                }
            }
        }
        return Action::None;
    }

    // Ctrl+P opens the schema-diff modal. Only meaningful when the
    // migration pane is visible — the diff describes what pending
    // migrations would do to the live schema. Otherwise a no-op so
    // users don't get a confusing modal in a query workflow.
    if matches!(key.code, KeyCode::Char('p')) && ctrl && !alt {
        if app.view == View::Explorer
            && app.right_panel_visible
            && app.right_panel_tab == RightPanelTab::Migrations
        {
            app.open_diff_modal();
        }
        return Action::None;
    }
    match key.code {
        // (run-key cases handled above before this match)
        // Esc behavior is layered:
        //   In Diagram view + drawer open → close drawer (don't quit)
        //   In editor → blur to Tree (don't quit)
        //   Otherwise → quit
        KeyCode::Esc => {
            // Modal close wins over every other Esc behavior — least
            // surprise when the user just opened the diff to look at it.
            // Drawer takes one Esc before the modal does.
            if app.diff_modal_open && app.diff_diagram_drawer_open {
                app.diff_diagram_drawer_open = false;
                return Action::None;
            }
            if app.diff_modal_open {
                app.close_diff_modal();
                return Action::None;
            }
            if app.view == View::Diagram && app.diagram_drawer_open {
                app.diagram_drawer_open = false;
                return Action::None;
            }
            if app.focus == Focus::Editor {
                app.focus = Focus::Tree;
                return Action::None;
            }
            if app.focus == Focus::MigrationContent {
                app.focus = Focus::MigrationTree;
                return Action::None;
            }
            return Action::Quit;
        }
        KeyCode::Char('?') => {
            app.toggle_help();
            return Action::None;
        }
        _ => {}
    }
    // When the query editor has focus, route most keys into its
    // textarea. Tab still cycles focus AWAY (so a stuck cursor is
    // recoverable), but ordinary typing — including `q`, `d`, `/`,
    // `n` — goes into the buffer.
    if app.focus == Focus::Editor && app.view == View::Explorer {
        match key.code {
            KeyCode::Tab if !key.modifiers.contains(KeyModifiers::SHIFT) => {
                app.cycle_focus();
                return Action::None;
            }
            KeyCode::BackTab => {
                app.cycle_focus_back();
                return Action::None;
            }
            _ => {
                let input: Input = key.into();
                app.editor.input(input);
                return Action::None;
            }
        }
    }

    // Named-query param form: when QueryParams has focus, character keys
    // go into the focused param's value rather than triggering commands.
    if app.focus == Focus::QueryParams && app.view == View::Explorer {
        let ctrl = key.modifiers.contains(KeyModifiers::CONTROL);
        match key.code {
            KeyCode::Tab if !key.modifiers.contains(KeyModifiers::SHIFT) => {
                app.cycle_focus();
                return Action::None;
            }
            KeyCode::BackTab => {
                app.cycle_focus_back();
                return Action::None;
            }
            KeyCode::Esc => {
                app.focus = Focus::QueryList;
                return Action::None;
            }
            KeyCode::Up => {
                app.query_params_cursor_move(-1);
                return Action::None;
            }
            KeyCode::Down => {
                app.query_params_cursor_move(1);
                return Action::None;
            }
            KeyCode::Enter => {
                app.run_named_query();
                return Action::None;
            }
            KeyCode::Char('r') if ctrl => {
                app.run_named_query();
                return Action::None;
            }
            KeyCode::Backspace => {
                app.query_param_backspace();
                return Action::None;
            }
            KeyCode::Char(c) => {
                app.query_param_type_char(c);
                return Action::None;
            }
            _ => return Action::None,
        }
    }

    // Same routing for the migration content editor — but with
    // read-only enforcement when the selected migration is applied
    // (cursor moves still work, edits don't).
    if app.focus == Focus::MigrationContent && app.view == View::Explorer {
        let is_applied = app.selected_migration_is_applied();
        let is_nav_key = matches!(
            key.code,
            KeyCode::Up
                | KeyCode::Down
                | KeyCode::Left
                | KeyCode::Right
                | KeyCode::PageUp
                | KeyCode::PageDown
                | KeyCode::Home
                | KeyCode::End
        );
        match key.code {
            KeyCode::Tab if !key.modifiers.contains(KeyModifiers::SHIFT) => {
                app.cycle_focus();
                return Action::None;
            }
            KeyCode::BackTab => {
                app.cycle_focus_back();
                return Action::None;
            }
            _ if is_applied && !is_nav_key => {
                // Edit key on an applied migration — block + surface a
                // hint so the user understands why their typing doesn't
                // show up.
                app.migration_status = "Read-only — applied migrations can't be edited".into();
                return Action::None;
            }
            _ => {
                let input: Input = key.into();
                app.migration_editor.input(input);
                return Action::None;
            }
        }
    }
    // Non-editor panes treat single-letter keys as commands.
    match key.code {
        KeyCode::Char('q') => return Action::Quit,
        KeyCode::Char('d') => {
            app.toggle_view();
            return Action::None;
        }
        // Pane visibility toggles. `m` is global (lowercase, no shift
        // needed); `E`/`R` are uppercase so they don't conflict with
        // editor typing (which happens in a different branch above —
        // here we're already past the editor-focus check).
        KeyCode::Char('m') => {
            app.toggle_pane_migration();
            return Action::None;
        }
        KeyCode::Char('Q') => {
            app.toggle_pane_query_panel();
            return Action::None;
        }
        KeyCode::Char('E') => {
            app.toggle_pane_editor();
            return Action::None;
        }
        KeyCode::Char('R') => {
            app.toggle_pane_results();
            return Action::None;
        }
        // `{` / `}` (Shift+[/]) switch workspace tabs.
        KeyCode::Char('{') => {
            app.prev_tab();
            return Action::None;
        }
        KeyCode::Char('}') => {
            app.next_tab();
            return Action::None;
        }
        // `[` / `]` cycle tabs in the right panel.
        KeyCode::Char('[') if app.right_panel_visible => {
            app.cycle_right_panel_tab_back();
            return Action::None;
        }
        KeyCode::Char(']') if app.right_panel_visible => {
            app.cycle_right_panel_tab();
            return Action::None;
        }
        // `r` refreshes the active right-panel tab.
        KeyCode::Char('r')
            if app.right_panel_visible
                && app.right_panel_tab == RightPanelTab::Migrations =>
        {
            app.reload_migrations();
            return Action::None;
        }
        KeyCode::Char('r')
            if app.right_panel_visible
                && app.right_panel_tab == RightPanelTab::Queries =>
        {
            app.reload_named_queries();
            return Action::None;
        }
        // Migration tree actions — only fire when the tree pane is focused.
        KeyCode::Char('n')
            if ctrl
                && app.right_panel_visible
                && app.right_panel_tab == RightPanelTab::Migrations
                && app.focus == Focus::MigrationTree =>
        {
            app.enter_create_migration();
            return Action::None;
        }
        KeyCode::Delete
            if app.right_panel_visible
                && app.right_panel_tab == RightPanelTab::Migrations
                && app.focus == Focus::MigrationTree =>
        {
            app.enter_confirm_delete_migration();
            return Action::None;
        }
        _ => {}
    }
    // Diagram-only keys.
    //   Arrows / hjkl → spatial selection navigation (nearest node
    //     in that direction). Viewport auto-pans so the selected node
    //     stays centered.
    //   Tab / Shift+Tab → cycle selection through layout order
    //     (handy when spatial nav can't reach a node — e.g., diagonal).
    //   +/- → zoom (level-of-detail: pill ↔ medium ↔ detail).
    //   Enter → toggle the detail drawer for the selected table.
    //   0 → reset zoom + recenter on selection.
    if app.view == View::Diagram {
        // Tab / Shift+Tab swap focus between the diagram and the
        // drawer (when drawer is open). No-op when closed.
        match key.code {
            KeyCode::Tab | KeyCode::BackTab => {
                app.diagram_toggle_focus();
                return Action::None;
            }
            _ => {}
        }

        // When the drawer pane is focused, arrows + PgUp/PgDn + Home/End
        // scroll its body instead of moving the node selection. Enter
        // still toggles the drawer; +/- still zoom; 0 still resets.
        if app.diagram_drawer_focused {
            match key.code {
                KeyCode::Up | KeyCode::Char('k') => app.drawer_scroll_up(1),
                KeyCode::Down | KeyCode::Char('j') => app.drawer_scroll_down(1),
                KeyCode::PageUp => app.drawer_scroll_up(5),
                KeyCode::PageDown => app.drawer_scroll_down(5),
                KeyCode::Home => app.drawer_scroll_reset(),
                KeyCode::End => app.drawer_scroll_down(u16::MAX),
                KeyCode::Enter => app.diagram_toggle_drawer(),
                KeyCode::Char('+') | KeyCode::Char('=') => app.diagram_zoom_in(),
                KeyCode::Char('-') | KeyCode::Char('_') => app.diagram_zoom_out(),
                KeyCode::Char('0') => app.diagram_reset_view(),
                _ => {}
            }
            return Action::None;
        }

        // Cmd+arrow / Shift+arrow pan the viewport without moving the
        // selection. Selection moves still re-center on the next plain
        // arrow press (diagram_select_direction sets auto_center back).
        if meta || shift {
            const HSTEP: i32 = 5;
            const VSTEP: i32 = 3;
            match key.code {
                KeyCode::Left | KeyCode::Char('h') | KeyCode::Char('H') => {
                    app.diagram_pan_by(-HSTEP, 0)
                }
                KeyCode::Right | KeyCode::Char('l') | KeyCode::Char('L') => {
                    app.diagram_pan_by(HSTEP, 0)
                }
                KeyCode::Up | KeyCode::Char('k') | KeyCode::Char('K') => {
                    app.diagram_pan_by(0, -VSTEP)
                }
                KeyCode::Down | KeyCode::Char('j') | KeyCode::Char('J') => {
                    app.diagram_pan_by(0, VSTEP)
                }
                _ => {}
            }
            return Action::None;
        }
        match key.code {
            KeyCode::Left | KeyCode::Char('h') => {
                app.diagram_select_direction(SpatialDirection::Left)
            }
            KeyCode::Right | KeyCode::Char('l') => {
                app.diagram_select_direction(SpatialDirection::Right)
            }
            KeyCode::Up | KeyCode::Char('k') => app.diagram_select_direction(SpatialDirection::Up),
            KeyCode::Down | KeyCode::Char('j') => {
                app.diagram_select_direction(SpatialDirection::Down)
            }
            KeyCode::Enter => {
                // While panning, Enter commits the tentative pan-cursor
                // as the real selection (and re-centers the view).
                // When no tentative exists (no pan), fall back to the
                // existing drawer-toggle behavior.
                if !app.commit_diagram_tentative() {
                    app.diagram_toggle_drawer();
                }
            }
            KeyCode::Char('+') | KeyCode::Char('=') => app.diagram_zoom_in(),
            KeyCode::Char('-') | KeyCode::Char('_') => app.diagram_zoom_out(),
            KeyCode::Char('0') => app.diagram_reset_view(),
            _ => {}
        }
        return Action::None;
    }
    // While the diff modal is open, navigation keys scroll the diff
    // body rather than driving the underlying panes. Esc is already
    // handled above (closes the modal). Everything else falls through
    // as a no-op so the user can't accidentally edit a migration while
    // staring at the diff.
    if app.diff_modal_open {
        // Diagram mode binds Up/Down/Enter to cursor + drawer, so
        // route by mode. Common keys (t, Esc) handled above this match.
        if matches!(
            app.diff_modal_mode,
            crate::app::state::DiffModalMode::Diagram
        ) {
            // Cmd+arrow / Shift+arrow pan the modal viewport without
            // moving the selection. Same model as the main Diagram view.
            if meta || shift {
                const HSTEP: i32 = 5;
                const VSTEP: i32 = 3;
                match key.code {
                    KeyCode::Left | KeyCode::Char('h') | KeyCode::Char('H') => {
                        app.diff_diagram_pan_by(-HSTEP, 0)
                    }
                    KeyCode::Right | KeyCode::Char('l') | KeyCode::Char('L') => {
                        app.diff_diagram_pan_by(HSTEP, 0)
                    }
                    KeyCode::Up | KeyCode::Char('k') | KeyCode::Char('K') => {
                        app.diff_diagram_pan_by(0, -VSTEP)
                    }
                    KeyCode::Down | KeyCode::Char('j') | KeyCode::Char('J') => {
                        app.diff_diagram_pan_by(0, VSTEP)
                    }
                    _ => {}
                }
                return Action::None;
            }
            match key.code {
                KeyCode::Char('t') => app.cycle_diff_modal_mode(),
                KeyCode::Up | KeyCode::Char('k') => {
                    app.diff_diagram_select_direction(SpatialDirection::Up)
                }
                KeyCode::Down | KeyCode::Char('j') => {
                    app.diff_diagram_select_direction(SpatialDirection::Down)
                }
                KeyCode::Left | KeyCode::Char('h') => {
                    app.diff_diagram_select_direction(SpatialDirection::Left)
                }
                KeyCode::Right | KeyCode::Char('l') => {
                    app.diff_diagram_select_direction(SpatialDirection::Right)
                }
                KeyCode::Char('+') | KeyCode::Char('=') => app.diff_diagram_zoom(true),
                KeyCode::Char('-') | KeyCode::Char('_') => app.diff_diagram_zoom(false),
                KeyCode::Char('p') => app.diff_diagram_toggle_pin(),
                KeyCode::Enter => {
                    // Pan-cursor commit wins over drawer open: if the
                    // user has panned and a tentative is set, Enter
                    // commits it (and re-centers). Otherwise it falls
                    // back to opening the per-table delta drawer.
                    if !app.commit_diff_diagram_tentative() {
                        app.diff_diagram_open_drawer();
                    }
                }
                _ => {}
            }
            return Action::None;
        }
        match key.code {
            KeyCode::Char('t') => app.cycle_diff_modal_mode(),
            KeyCode::Up | KeyCode::Char('k') => {
                app.diff_scroll = app.diff_scroll.saturating_sub(1);
            }
            KeyCode::Down | KeyCode::Char('j') => {
                app.diff_scroll = app.diff_scroll.saturating_add(1);
            }
            KeyCode::PageUp => app.diff_scroll = app.diff_scroll.saturating_sub(10),
            KeyCode::PageDown => app.diff_scroll = app.diff_scroll.saturating_add(10),
            KeyCode::Home => app.diff_scroll = 0,
            KeyCode::End => app.diff_scroll = u16::MAX,
            _ => {}
        }
        return Action::None;
    }
    match key.code {
        KeyCode::Char('/') => app.enter_search(),
        KeyCode::Char('n') => app.next_match(),
        KeyCode::Char('N') => app.prev_match(),
        KeyCode::Tab => app.cycle_focus(),
        KeyCode::BackTab => app.cycle_focus_back(),

        KeyCode::Up | KeyCode::Char('k') => match app.focus {
            Focus::Detail => app.detail_scroll = app.detail_scroll.saturating_sub(1),
            // Results pane: row cursor moves with selection-highlight;
            // results_scroll is also bumped so the fallback Paragraph
            // (idle / running / error states) still scrolls naturally.
            Focus::Results => {
                app.results_move_row_cursor(-1);
                app.results_scroll = app.results_scroll.saturating_sub(1);
            }
            Focus::MigrationTree => app.migration_cursor_move(-1),
            Focus::MigrationContent => app.migration_content_scroll_by(-1),
            Focus::QueryList => app.query_list_cursor_move(-1),
            Focus::QueryParams => app.query_params_cursor_move(-1),
            _ => app.move_cursor(-1),
        },
        KeyCode::Down | KeyCode::Char('j') => match app.focus {
            Focus::Detail => app.detail_scroll = app.detail_scroll.saturating_add(1),
            Focus::Results => {
                app.results_move_row_cursor(1);
                app.results_scroll = app.results_scroll.saturating_add(1);
            }
            Focus::MigrationTree => app.migration_cursor_move(1),
            Focus::MigrationContent => app.migration_content_scroll_by(1),
            Focus::QueryList => app.query_list_cursor_move(1),
            Focus::QueryParams => app.query_params_cursor_move(1),
            _ => app.move_cursor(1),
        },
        KeyCode::PageUp => match app.focus {
            Focus::Detail => app.detail_scroll = app.detail_scroll.saturating_sub(10),
            Focus::Results => {
                app.results_move_row_cursor(-10);
                app.results_scroll = app.results_scroll.saturating_sub(10);
            }
            Focus::MigrationTree => app.migration_cursor_move(-10),
            Focus::MigrationContent => app.migration_content_scroll_by(-10),
            Focus::QueryList => app.query_list_cursor_move(-10),
            _ => app.move_cursor(-10),
        },
        KeyCode::PageDown => match app.focus {
            Focus::Detail => app.detail_scroll = app.detail_scroll.saturating_add(10),
            Focus::Results => {
                app.results_move_row_cursor(10);
                app.results_scroll = app.results_scroll.saturating_add(10);
            }
            Focus::MigrationTree => app.migration_cursor_move(10),
            Focus::MigrationContent => app.migration_content_scroll_by(10),
            Focus::QueryList => app.query_list_cursor_move(10),
            _ => app.move_cursor(10),
        },
        KeyCode::Home => match app.focus {
            Focus::Detail => app.detail_scroll = 0,
            Focus::Results => {
                app.results_move_row_cursor(i32::MIN / 2);
                app.results_scroll = 0;
            }
            _ => app.move_cursor(i32::MIN / 2),
        },
        KeyCode::End => match app.focus {
            Focus::Detail => app.detail_scroll = u16::MAX,
            Focus::Results => {
                app.results_move_row_cursor(i32::MAX / 2);
                app.results_scroll = u16::MAX;
            }
            _ => app.move_cursor(i32::MAX / 2),
        },

        // Horizontal pan when the Results pane is focused. h/← / l/→
        // step through columns one at a time when the result set is
        // wider than the pane. Falls through to tree expand/collapse
        // when any other pane has focus.
        KeyCode::Right | KeyCode::Char('l') if app.focus == Focus::Results => {
            app.results_scroll_cols_right();
        }
        KeyCode::Left | KeyCode::Char('h') if app.focus == Focus::Results => {
            app.results_scroll_cols_left();
        }

        // MigrationTree: Enter (and Right / l) jumps focus into the
        // content editor — the natural "dive into this file" move.
        // The migration tree is flat so there's nothing to expand.
        KeyCode::Enter | KeyCode::Right | KeyCode::Char('l')
            if app.focus == Focus::MigrationTree =>
        {
            app.focus = Focus::MigrationContent;
            return Action::None;
        }

        // QueryList: Enter jumps into the param form (or runs directly
        // if the selected query has no params).
        KeyCode::Enter | KeyCode::Right | KeyCode::Char('l')
            if app.focus == Focus::QueryList =>
        {
            if app.query_param_inputs.is_empty() {
                app.run_named_query();
            } else {
                app.focus = Focus::QueryParams;
            }
            return Action::None;
        }

        KeyCode::Right | KeyCode::Char('l') | KeyCode::Enter => {
            if app.expand_selected() {
                app.recompute_visible();
            } else if matches!(key.code, KeyCode::Enter) {
                // Pressing Enter on a leaf is harmless but should at
                // least make the detail pane the focus.
                app.focus = Focus::Detail;
            }
        }
        KeyCode::Left | KeyCode::Char('h') => {
            let _ = app.collapse_selected();
            app.recompute_visible();
        }

        _ => {}
    }
    Action::None
}
