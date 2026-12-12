//! Prints the bundled SQLite version and compile options as JSON, in the
//! same shape as internal/tools/sqliteinfo (Go).
fn main() {
    let c = rusqlite::Connection::open_in_memory().expect("open");
    let v: String = c.query_row("SELECT sqlite_version()", [], |r| r.get(0)).expect("version");
    let mut st = c.prepare("PRAGMA compile_options").expect("prepare");
    let opts: Vec<String> = st.query_map([], |r| r.get(0)).expect("query").map(|r| r.expect("row")).collect();
    print!("{{\n  \"sqlite_version\": \"{v}\",\n  \"compile_options\": [\n");
    for (i, o) in opts.iter().enumerate() {
        let comma = if i + 1 < opts.len() { "," } else { "" };
        println!("    \"{o}\"{comma}");
    }
    println!("  ]\n}}");
}
