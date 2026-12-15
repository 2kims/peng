//! What a lint run produces, independent of the engine and the reporter.

use crate::lines::Pos;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Level {
    /// A rule's finding.
    Warning,
    /// The file could not be parsed; no rules ran on it.
    Error,
}

impl Level {
    pub fn as_str(self) -> &'static str {
        match self {
            Level::Warning => "warning",
            Level::Error => "error",
        }
    }
}

#[derive(Debug, Clone)]
pub struct Edit {
    /// Byte offsets into the linted text.
    pub start: usize,
    pub end: usize,
    pub text: String,
}

#[derive(Debug, Clone)]
pub struct Fix {
    pub title: String,
    pub edits: Vec<Edit>,
    /// Mechanical and true to the code's intent: `--fix` applies it. An
    /// unsafe fix changes behavior or is a judgement call; it is shown, not
    /// applied.
    pub safe: bool,
}

#[derive(Debug, Clone)]
pub struct Finding {
    pub rule: String,
    pub level: Level,
    pub message: String,
    pub help: Option<String>,
    /// Byte offsets into the linted text (after a leading BOM is removed).
    pub start: usize,
    pub end: usize,
    pub start_pos: Pos,
    /// The position just past the end, as in SARIF.
    pub end_pos: Pos,
    pub fix: Option<Fix>,
    pub docs_url: String,
}

#[derive(Debug)]
pub struct FileReport {
    /// The path as the user gave or discovered it, or the stdin name.
    pub path: String,
    /// The file on disk (none for stdin).
    pub file: Option<std::path::PathBuf>,
    /// `--fix` may edit it: added in the change (`--since`), or named on
    /// the command line.
    pub fixable: bool,
    /// The path GitHub matches annotations and SARIF results by: from the
    /// repository root in GitHub Actions, else `path`.
    pub repo_path: String,
    /// The linted text (without a leading BOM).
    pub source: String,
    /// Bytes of BOM removed from the start of the file (0 or 3). Finding
    /// offsets are into `source`; reporters that print byte offsets add
    /// this so they point into the file as it is on disk.
    pub bom_len: usize,
    pub findings: Vec<Finding>,
}

#[derive(Debug)]
pub struct Run {
    pub files: Vec<FileReport>,
}

impl Run {
    pub fn total_findings(&self) -> usize {
        self.files.iter().map(|f| f.findings.len()).sum()
    }

    pub fn files_with_findings(&self) -> usize {
        self.files.iter().filter(|f| !f.findings.is_empty()).count()
    }
}
