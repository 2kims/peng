//! The default, human-readable reporter. It renders each finding the way
//! squawk does, with annotate-snippets (squawk is Apache-2.0 OR MIT).

use std::io::{self, Write};

use annotate_snippets::renderer::DecorStyle;
use annotate_snippets::{AnnotationKind, Level, Patch, Renderer, Snippet};

use crate::model::{self, Run};

pub fn write(out: &mut dyn Write, run: &Run, styled: bool) -> io::Result<()> {
    let renderer = if styled {
        Renderer::styled()
    } else {
        Renderer::plain()
    }
    .decor_style(DecorStyle::Unicode);

    for file in &run.files {
        for f in &file.findings {
            let level = match f.level {
                model::Level::Warning => Level::WARNING,
                model::Level::Error => Level::ERROR,
            };
            let snippet = Snippet::source(file.source.as_str())
                .path(file.path.as_str())
                .fold(true)
                .annotation(AnnotationKind::Primary.span(f.start..f.end));
            let mut title = level.primary_title(f.message.as_str()).id(f.rule.as_str());
            // annotate-snippets emits OSC 8 hyperlinks even when plain.
            if styled {
                title = title.id_url(f.docs_url.as_str());
            }
            let mut group = title.element(snippet);
            if let Some(help) = &f.help {
                group = group.element(Level::HELP.message(help.as_str()));
            }
            if let Some(fix) = &f.fix {
                let patches = fix.edits.iter().map(|e| {
                    let text = e.text.replace("\r\n", "\n").replace('\r', "\n");
                    Patch::new(e.start..e.end, text)
                });
                group = group.element(
                    Snippet::source(file.source.as_str())
                        .path(file.path.as_str())
                        .fold(true)
                        .patches(patches),
                );
            }
            writeln!(out, "{}", renderer.render(&[group]))?;
        }
    }
    summary(out, run)
}

fn plural(n: usize, one: &str, many: &str) -> String {
    format!("{n} {}", if n == 1 { one } else { many })
}

fn summary(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    let total = run.total_findings();
    let checked = plural(run.files.len(), "file", "files");
    if total == 0 {
        writeln!(out, "No issues found (checked {checked})")
    } else {
        writeln!(
            out,
            "Found {} in {} (checked {checked})",
            plural(total, "issue", "issues"),
            plural(run.files_with_findings(), "file", "files"),
        )
    }
}
