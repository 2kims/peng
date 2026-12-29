//! Reporters. Every reporter prints 1-based lines and columns (squawk's
//! gcc, JSON and GitLab output is 0-based); columns count characters.

mod machine;
mod tty;

use std::io::{self, Write};

use crate::model::Run;

#[derive(Debug, Clone, Copy, PartialEq, Eq, clap::ValueEnum)]
pub enum Reporter {
    /// Source snippets with the finding marked (the default).
    Tty,
    /// One line per finding: `file:line:col: level: rule message`.
    Gcc,
    /// peng-lint's versioned JSON document.
    Json,
    /// GitHub Actions workflow commands, which show as PR annotations.
    Github,
    /// A GitLab Code Quality report.
    Gitlab,
    /// SARIF 2.1.0, for GitHub code scanning and other tools.
    Sarif,
}

pub struct Options {
    /// Colors and hyperlinks in the tty reporter.
    pub styled: bool,
    /// With the tty reporter, also print GitHub annotations (as squawk does
    /// when it runs in GitHub Actions).
    pub github_annotations: bool,
}

pub fn write(out: &mut dyn Write, reporter: Reporter, run: &Run, opts: &Options) -> io::Result<()> {
    match reporter {
        Reporter::Tty => {
            if opts.github_annotations {
                github(out, run)?;
            }
            tty::write(out, run, opts.styled)
        }
        Reporter::Gcc => gcc(out, run),
        Reporter::Json => machine::json(out, run),
        Reporter::Github => github(out, run),
        Reporter::Gitlab => machine::gitlab(out, run),
        Reporter::Sarif => machine::sarif(out, run),
    }
}

fn gcc(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    for file in &run.files {
        for f in &file.findings {
            writeln!(
                out,
                "{}:{}:{}: {}: {} {}",
                file.path,
                f.start_pos.line,
                f.start_pos.column,
                f.level.as_str(),
                f.rule,
                f.message
            )?;
        }
    }
    Ok(())
}

/// GitHub workflow commands. See "Workflow commands for GitHub Actions":
/// data escapes `%`, CR and LF; property values also escape `:` and `,`.
fn github(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    for file in &run.files {
        for f in &file.findings {
            let mut msg = f.message.clone();
            if let Some(h) = &f.help {
                msg.push_str("\nhelp: ");
                msg.push_str(h);
            }
            msg.push_str("\ndocs: ");
            msg.push_str(&f.docs_url);
            writeln!(
                out,
                "::{} file={},line={},col={},endLine={},endColumn={},title={}::{}",
                f.level.as_str(),
                gh_property(&file.repo_path),
                f.start_pos.line,
                f.start_pos.column,
                f.end_pos.line,
                f.end_pos.column,
                gh_property(&f.rule),
                gh_data(&msg)
            )?;
        }
    }
    Ok(())
}

fn gh_data(s: &str) -> String {
    s.replace('%', "%25")
        .replace('\r', "%0D")
        .replace('\n', "%0A")
}

fn gh_property(s: &str) -> String {
    gh_data(s).replace(':', "%3A").replace(',', "%2C")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::lines::Pos;
    use crate::model::{FileReport, Finding, Level};

    pub(crate) fn sample() -> Run {
        let source = "SELECT 1;\nCREATE INDEX i ON t (a);\n".to_owned();
        let start = source.find("CREATE").unwrap();
        Run {
            files: vec![FileReport {
                path: "db/m,1:x.sql".to_owned(),
                repo_path: "db/m,1:x.sql".to_owned(),
                file: None,
                fixable: false,
                findings: vec![Finding {
                    rule: "require-concurrent-index-creation".to_owned(),
                    level: Level::Warning,
                    message: "50% of\nwrites".to_owned(),
                    help: Some("Use `concurrently`.".to_owned()),
                    start,
                    end: start + 24,
                    start_pos: Pos { line: 2, column: 1 },
                    end_pos: Pos {
                        line: 2,
                        column: 25,
                    },
                    fix: None,
                    docs_url: "https://squawkhq.com/docs/require-concurrent-index-creation"
                        .to_owned(),
                }],
                source,
                bom_len: 0,
            }],
        }
    }

    fn render(r: Reporter) -> String {
        let mut buf = Vec::new();
        let opts = Options {
            styled: false,
            github_annotations: false,
        };
        write(&mut buf, r, &sample(), &opts).unwrap();
        String::from_utf8(buf).unwrap()
    }

    #[test]
    fn gcc_format() {
        assert_eq!(
            render(Reporter::Gcc),
            "db/m,1:x.sql:2:1: warning: require-concurrent-index-creation 50% of\nwrites\n"
        );
    }

    #[test]
    fn github_escaping() {
        assert_eq!(
            render(Reporter::Github),
            "::warning file=db/m%2C1%3Ax.sql,line=2,col=1,endLine=2,endColumn=25,\
title=require-concurrent-index-creation::50%25 of%0Awrites%0Ahelp: Use `concurrently`.\
%0Adocs: https://squawkhq.com/docs/require-concurrent-index-creation\n"
        );
    }

    #[test]
    fn tty_mentions_rule_location_and_help() {
        let s = render(Reporter::Tty);
        assert!(s.contains("require-concurrent-index-creation"), "{s}");
        assert!(s.contains("db/m,1:x.sql:2:1"), "{s}");
        assert!(s.contains("Use `concurrently`."), "{s}");
        assert!(
            s.contains("Found 1 issue in 1 file (checked 1 file)"),
            "{s}"
        );
    }
}
