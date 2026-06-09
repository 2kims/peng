//! gindog-viz — terminal UI companion for gindog.
//!
//! Reads a `gindog.Schema` JSON document from stdin, then opens an
//! interactive TUI rendered with ratatui. gindog invokes this binary
//! when the user runs `gindog schema viz` and gindog-viz is found on
//! PATH (or next to the gindog binary). See gindog's docs for the
//! wire-protocol contract.

mod app;
mod client;
mod db;
mod diagram;
mod diff;
mod migrations;
mod schema_diff;
mod wire;

use anyhow::{Context, Result};
use crossterm::{
    event::{
        self, DisableMouseCapture, EnableMouseCapture, Event, KeyEventKind,
        KeyboardEnhancementFlags, MouseButton, MouseEventKind, PopKeyboardEnhancementFlags,
        PushKeyboardEnhancementFlags,
    },
    execute,
    terminal::{disable_raw_mode, enable_raw_mode, EnterAlternateScreen, LeaveAlternateScreen},
};
use ratatui::{backend::CrosstermBackend, Terminal};
use std::{
    fs::File,
    io::{self, BufReader, IsTerminal},
    process,
};

fn load_schema() -> Result<wire::Schema> {
    // Parse args ourselves — no clap dep, two recognized forms:
    //   gindog-viz --schema PATH      read JSON from PATH
    //   gindog-viz                    read JSON from stdin (must not be a TTY)
    let mut args = std::env::args().skip(1);
    if let Some(a) = args.next() {
        match a.as_str() {
            "--schema" => {
                let path = args
                    .next()
                    .ok_or_else(|| anyhow::anyhow!("--schema needs a path argument"))?;
                let f = File::open(&path).with_context(|| format!("open schema file {path}"))?;
                let schema: wire::Schema = serde_json::from_reader(BufReader::new(f))
                    .with_context(|| format!("decode gindog.Schema JSON from {path}"))?;
                check_version(&schema)?;
                return Ok(schema);
            }
            "-h" | "--help" => {
                println!(
                    "gindog-viz — terminal schema explorer (companion to `gindog`)\n\n\
                     Usage:\n  \
                     gindog-viz --schema PATH    read schema JSON from PATH\n  \
                     gindog-viz                  read schema JSON from stdin (must be piped)\n\n\
                     Normally invoked indirectly via `gindog schema viz`."
                );
                process::exit(0);
            }
            other => {
                eprintln!("gindog-viz: unknown argument {other}");
                process::exit(2);
            }
        }
    }

    let stdin = io::stdin();
    if stdin.is_terminal() {
        eprintln!(
            "gindog-viz expects a gindog.Schema JSON document on stdin,\n\
             or a path via `--schema PATH`.\n\
             Usage: gindog schema viz   (which sets up the schema for you)"
        );
        process::exit(2);
    }
    let schema: wire::Schema =
        serde_json::from_reader(stdin.lock()).context("decode gindog.Schema JSON from stdin")?;
    check_version(&schema)?;
    Ok(schema)
}

fn check_version(schema: &wire::Schema) -> Result<()> {
    if schema.version > wire::SUPPORTED_VERSION {
        anyhow::bail!(
            "schema wire version {} is newer than supported version {}; \
             upgrade gindog-viz to match your gindog installation",
            schema.version,
            wire::SUPPORTED_VERSION
        );
    }
    Ok(())
}

fn main() {
    if let Err(err) = run() {
        eprintln!("gindog-viz: {err:#}");
        process::exit(1);
    }
}

fn run() -> Result<()> {
    // Schema source: prefer --schema PATH so stdin stays free as a TTY.
    // Piping stdin works on most terminals but crossterm's /dev/tty
    // fallback misfires on some setups ("Failed to initialize input
    // reader"), so the launcher (gindog) staged the JSON to a temp
    // file. Stdin reading is kept for back-compat with manual invocations.
    let schema = load_schema()?;

    let mut app = app::App::new(schema);
    let mut terminal = enter_tui()?;
    let result = event_loop(&mut terminal, &mut app);
    leave_tui(&mut terminal)?;
    result
}

fn enter_tui() -> Result<Terminal<CrosstermBackend<io::Stdout>>> {
    enable_raw_mode().context("enable raw mode")?;
    let mut stdout = io::stdout();
    // EnableMouseCapture lets us click nodes in Diagram view to jump
    // back to Explorer with that table selected. Side-effect: most
    // terminals stop letting you mouse-select text for copy while
    // gindog-viz is running — hold Shift to bypass capture and select.
    execute!(stdout, EnterAlternateScreen, EnableMouseCapture).context("enter alternate screen")?;
    // Opt into the kitty keyboard protocol so we can distinguish
    // Shift+Enter (run query) from plain Enter (newline in editor).
    // Terminals that don't support it silently ignore the escape
    // sequence — the fallback run bindings (Ctrl+R / F5 / etc.) still
    // work there. Supported as of: Kitty, Ghostty, WezTerm, Foot, iTerm2 3.5+,
    // Windows Terminal, Alacritty (with config), Warp.
    let _ = execute!(
        stdout,
        PushKeyboardEnhancementFlags(
            KeyboardEnhancementFlags::DISAMBIGUATE_ESCAPE_CODES
                | KeyboardEnhancementFlags::REPORT_ALTERNATE_KEYS
        ),
    );
    Terminal::new(CrosstermBackend::new(stdout)).context("create terminal")
}

fn leave_tui(terminal: &mut Terminal<CrosstermBackend<io::Stdout>>) -> Result<()> {
    disable_raw_mode().ok();
    // Pop kitty keyboard flags before mouse/screen so the terminal
    // unwinds the same way it was set up. Ignore errors — terminals
    // that didn't accept the push will reject the pop too.
    let _ = execute!(terminal.backend_mut(), PopKeyboardEnhancementFlags);
    execute!(
        terminal.backend_mut(),
        DisableMouseCapture,
        LeaveAlternateScreen
    )
    .ok();
    terminal.show_cursor().ok();
    Ok(())
}

fn event_loop(
    terminal: &mut Terminal<CrosstermBackend<io::Stdout>>,
    app: &mut app::App,
) -> Result<()> {
    // 50ms poll = 20fps redraw ceiling. Low enough that "Running…"
    // shows up promptly when a query is in flight; high enough that
    // idle CPU is negligible.
    let tick = std::time::Duration::from_millis(50);
    loop {
        terminal.draw(|f| app::draw(f, app))?;

        if event::poll(tick)? {
            match event::read()? {
                Event::Key(key) => {
                    // Crossterm fires KeyEventKind::Release on some terminals;
                    // only handle Press to avoid double-acting on one keystroke.
                    if key.kind != KeyEventKind::Press {
                        continue;
                    }
                    if matches!(app::handle_key(app, key), app::Action::Quit) {
                        return Ok(());
                    }
                }
                Event::Mouse(me) => {
                    if let MouseEventKind::Down(MouseButton::Left) = me.kind {
                        app.handle_click(me.column, me.row);
                    }
                }
                _ => {}
            }
        }
        // Drain any completed query thread results. Cheap when no
        // query is in flight (early-return on receiver=None).
        app.poll_query_result();
        // Same for the diff worker.
        app.poll_diff_result();
    }
}
