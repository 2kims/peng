//! Byte offsets to 1-based line and column numbers.
//!
//! A line ends at `\r\n`, `\n` or a lone `\r`, as in squawk. Columns count
//! Unicode scalar values from 1, so a column is the same whether the editor
//! reading it uses UTF-8 or not, as long as it counts characters. SARIF
//! output declares this with `columnKind: unicodeCodePoints`.

#[derive(Debug)]
pub struct LineIndex {
    /// Byte offset where each line starts; `starts[0] == 0`.
    starts: Vec<usize>,
}

/// A 1-based position.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Pos {
    pub line: usize,
    pub column: usize,
}

impl LineIndex {
    pub fn new(text: &str) -> Self {
        let bytes = text.as_bytes();
        let mut starts = vec![0];
        let mut i = 0;
        while i < bytes.len() {
            match bytes[i] {
                b'\n' => starts.push(i + 1),
                b'\r' => {
                    if bytes.get(i + 1) == Some(&b'\n') {
                        i += 1;
                    }
                    starts.push(i + 1);
                }
                _ => {}
            }
            i += 1;
        }
        Self { starts }
    }

    /// The position of byte `offset`, which must be on a char boundary
    /// and at most `text.len()`.
    pub fn pos(&self, text: &str, offset: usize) -> Pos {
        let line = match self.starts.binary_search(&offset) {
            Ok(i) => i,
            Err(i) => i - 1,
        };
        let start = self.starts[line];
        let column = text[start..offset].chars().count() + 1;
        Pos {
            line: line + 1,
            column,
        }
    }

    /// The text of 1-based `line`, without its line ending.
    #[cfg(test)]
    pub fn line_text<'a>(&self, text: &'a str, line: usize) -> &'a str {
        let start = self.starts[line - 1];
        let end = self.starts.get(line).copied().unwrap_or(text.len());
        text[start..end].trim_end_matches(['\r', '\n'])
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn line_endings() {
        for text in ["a\nbc\nd", "a\r\nbc\r\nd", "a\rbc\rd"] {
            let idx = LineIndex::new(text);
            assert_eq!(idx.pos(text, 0), Pos { line: 1, column: 1 });
            let b = text.find('b').unwrap();
            assert_eq!(idx.pos(text, b), Pos { line: 2, column: 1 });
            assert_eq!(idx.pos(text, b + 1), Pos { line: 2, column: 2 });
            let d = text.find('d').unwrap();
            assert_eq!(idx.pos(text, d), Pos { line: 3, column: 1 });
            assert_eq!(idx.pos(text, text.len()), Pos { line: 3, column: 2 });
            assert_eq!(idx.line_text(text, 2), "bc");
        }
    }

    #[test]
    fn columns_count_chars() {
        let text = "ñé x";
        let idx = LineIndex::new(text);
        let x = text.find('x').unwrap();
        assert_eq!(x, 5);
        assert_eq!(idx.pos(text, x), Pos { line: 1, column: 4 });
    }
}
