//! `--fix`: applying the safe fixes to the files.
//!
//! A finding's fix is applied whole or not at all: when one of its edits
//! overlaps an edit already taken (two findings rewriting the same text),
//! it is skipped, and the next run reports it again. Identical edits (two
//! findings inserting the same directive line) count once.

use std::path::PathBuf;

use crate::model::{Edit, Run};
use crate::peng::Project;

#[derive(Debug, Default)]
pub struct Applied {
    pub findings: usize,
    pub files: usize,
    pub notes: Vec<String>,
}

pub fn apply(run: &Run, project: Option<&Project>) -> Result<Applied, String> {
    let mut out = Applied::default();
    let mut skipped_shipped: Vec<&str> = Vec::new();
    for file in &run.files {
        let Some(path) = &file.file else { continue };
        let fixes: Vec<&Vec<Edit>> = file
            .findings
            .iter()
            .filter_map(|f| f.fix.as_ref())
            .filter(|f| f.safe)
            .map(|f| &f.edits)
            .collect();
        if fixes.is_empty() {
            continue;
        }
        // An applied migration's checksum is recorded; editing it is drift.
        if project.is_some_and(|p| p.owns(path)) && !file.new {
            skipped_shipped.push(&file.path);
            continue;
        }
        let mut taken: Vec<&Edit> = Vec::new();
        let mut fixed = 0;
        for edits in fixes {
            let fresh: Vec<&Edit> = edits
                .iter()
                .filter(|e| {
                    !taken
                        .iter()
                        .any(|t| t.start == e.start && t.end == e.end && t.text == e.text)
                })
                .collect();
            let overlaps = fresh.iter().any(|e| {
                taken.iter().any(|t| {
                    e.start < t.end && t.start < e.end
                        || (e.start == e.end && e.start == t.start && t.start == t.end)
                })
            });
            if overlaps {
                continue;
            }
            taken.extend(fresh);
            fixed += 1;
        }
        if taken.is_empty() {
            continue;
        }
        taken.sort_by_key(|e| std::cmp::Reverse((e.start, e.end)));
        let mut text = file.source.clone();
        for e in taken {
            text.replace_range(e.start..e.end, &e.text);
        }
        if file.bom_len > 0 {
            text.insert(0, '\u{feff}');
        }
        write(path, &text)?;
        out.findings += fixed;
        out.files += 1;
    }
    if !skipped_shipped.is_empty() {
        out.notes.push(format!(
            "--fix did not edit {} migration(s) that are not new in the change (editing an applied migration changes its checksum; use --since <ref> to fix the migrations a change adds): {}",
            skipped_shipped.len(),
            skipped_shipped.join(", ")
        ));
    }
    Ok(out)
}

fn write(path: &PathBuf, text: &str) -> Result<(), String> {
    std::fs::write(path, text).map_err(|e| format!("--fix: {}: {e}", path.display()))
}
