//! Spike (plan PR 1): lint one Postgres file with squawk-linter and print
//! each violation as `path:line:col rule message`. Not the real CLI.

use std::process::ExitCode;

use squawk_linter::Linter;
use squawk_syntax::SourceFile;

fn main() -> ExitCode {
    let mut assume_tx = false;
    let mut pg_version = None;
    let mut paths = Vec::new();
    let mut args = std::env::args().skip(1);
    while let Some(a) = args.next() {
        match a.as_str() {
            "--assume-in-transaction" => assume_tx = true,
            "--pg-version" => pg_version = args.next(),
            _ => paths.push(a),
        }
    }
    let mut found = 0usize;
    for path in &paths {
        let sql = match std::fs::read_to_string(path) {
            Ok(s) => s,
            Err(e) => {
                eprintln!("peng-lint: {path}: {e}");
                return ExitCode::from(2);
            }
        };
        let sql = sql.strip_prefix('\u{feff}').unwrap_or(&sql);
        let mut linter = Linter::with_default_rules();
        linter.settings.assume_in_transaction = assume_tx;
        if let Some(v) = &pg_version {
            match v.parse() {
                Ok(v) => linter.settings.pg_version = v,
                Err(_) => {
                    eprintln!("peng-lint: bad --pg-version {v}");
                    return ExitCode::from(2);
                }
            }
        }
        let parse = SourceFile::parse(sql);
        for e in parse.errors() {
            found += 1;
            let (l, c) = line_col(sql, e.range().start().into());
            println!("{path}:{l}:{c} syntax-error {}", e.message());
        }
        for v in linter.lint(&parse, sql) {
            found += 1;
            let (l, c) = line_col(sql, v.text_range.start().into());
            let help = v.help.as_deref().map(|h| format!(" (help: {h})")).unwrap_or_default();
            println!("{path}:{l}:{c} {} {}{help}", v.code, v.message);
        }
    }
    if found == 0 { ExitCode::SUCCESS } else { ExitCode::FAILURE }
}

fn line_col(text: &str, offset: usize) -> (usize, usize) {
    let before = &text[..offset];
    let line = before.matches('\n').count() + 1;
    let col = before.rsplit('\n').next().map_or(0, |s| s.chars().count()) + 1;
    (line, col)
}
