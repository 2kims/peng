//! A small JSON Schema (draft 2020-12) validator: exactly the keywords
//! `rs/schema/peng-migrate.schema.json` uses, and a backtracking matcher
//! for the regular-expression subset its `pattern`s use. Any other keyword
//! or regex construct is an error, so the schema cannot grow a keyword
//! this validator silently ignores.

use serde_json::{Map, Value};

/// A schema this validator does not support (as opposed to an instance
/// that does not match).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Unsupported(pub String);

/// Keywords that only annotate.
const ANNOTATIONS: &[&str] = &["$schema", "$id", "title", "description", "$defs"];

/// Validates `instance` against `root`. `Ok` holds the violations found
/// (empty when the instance is valid).
pub fn validate(root: &Value, instance: &Value) -> Result<Vec<String>, Unsupported> {
    let mut out = Vec::new();
    check(root, root, instance, "$", &mut out)?;
    Ok(out)
}

fn check(
    root: &Value,
    schema: &Value,
    inst: &Value,
    path: &str,
    out: &mut Vec<String>,
) -> Result<(), Unsupported> {
    let obj = match schema {
        Value::Bool(true) => return Ok(()),
        Value::Bool(false) => {
            out.push(format!("{path}: the false schema matches nothing"));
            return Ok(());
        }
        Value::Object(o) => o,
        other => return Err(Unsupported(format!("schema at {path} is {other}"))),
    };
    for (k, v) in obj {
        match k.as_str() {
            k if ANNOTATIONS.contains(&k) => {}
            "type" => check_type(v, inst, path, out)?,
            "enum" => {
                let list = v
                    .as_array()
                    .ok_or_else(|| Unsupported(format!("enum at {path} is not an array")))?;
                if !list.contains(inst) {
                    out.push(format!("{path}: {inst} is not one of {v}"));
                }
            }
            "const" => {
                if v != inst {
                    out.push(format!("{path}: {inst} is not {v}"));
                }
            }
            "required" => {
                let names = v
                    .as_array()
                    .ok_or_else(|| Unsupported(format!("required at {path} is not an array")))?;
                if let Some(o) = inst.as_object() {
                    for n in names {
                        let n = n.as_str().ok_or_else(|| {
                            Unsupported(format!("required at {path} lists a non-string"))
                        })?;
                        if !o.contains_key(n) {
                            out.push(format!("{path}: missing required property {n:?}"));
                        }
                    }
                }
            }
            "properties" => {
                let props = as_object(v, "properties", path)?;
                if let Some(o) = inst.as_object() {
                    for (name, sub) in props {
                        if let Some(child) = o.get(name) {
                            check(root, sub, child, &format!("{path}.{name}"), out)?;
                        }
                    }
                }
            }
            "additionalProperties" => {
                let declared = match obj.get("properties") {
                    Some(p) => Some(as_object(p, "properties", path)?),
                    None => None,
                };
                if let Some(o) = inst.as_object() {
                    for (name, child) in o {
                        if !declared.is_some_and(|d| d.contains_key(name)) {
                            check(root, v, child, &format!("{path}.{name}"), out)?;
                        }
                    }
                }
            }
            "items" => {
                if let Some(a) = inst.as_array() {
                    for (i, child) in a.iter().enumerate() {
                        check(root, v, child, &format!("{path}[{i}]"), out)?;
                    }
                }
            }
            "maxItems" => {
                let max = v
                    .as_u64()
                    .ok_or_else(|| Unsupported(format!("maxItems at {path} is {v}")))?;
                if let Some(a) = inst.as_array()
                    && a.len() as u64 > max
                {
                    out.push(format!("{path}: {} items, at most {max} allowed", a.len()));
                }
            }
            "minimum" => {
                let min = v
                    .as_f64()
                    .ok_or_else(|| Unsupported(format!("minimum at {path} is {v}")))?;
                if let Some(n) = inst.as_f64()
                    && n < min
                {
                    out.push(format!("{path}: {inst} is less than {v}"));
                }
            }
            "pattern" => {
                let p = v
                    .as_str()
                    .ok_or_else(|| Unsupported(format!("pattern at {path} is {v}")))?;
                let re = Regex::parse(p)?;
                if let Some(s) = inst.as_str()
                    && !re.is_match(s)
                {
                    out.push(format!("{path}: {s:?} does not match {p:?}"));
                }
            }
            "$ref" => {
                let r = v
                    .as_str()
                    .ok_or_else(|| Unsupported(format!("$ref at {path} is {v}")))?;
                check(root, resolve(root, r)?, inst, path, out)?;
            }
            "allOf" => {
                for sub in subschemas(v, "allOf", path)? {
                    check(root, sub, inst, path, out)?;
                }
            }
            "anyOf" => {
                let mut why = Vec::new();
                let mut matched = false;
                for (i, sub) in subschemas(v, "anyOf", path)?.iter().enumerate() {
                    let mut errs = Vec::new();
                    check(root, sub, inst, path, &mut errs)?;
                    if errs.is_empty() {
                        matched = true;
                    } else {
                        why.push(format!("[{i}] {}", errs.join("; ")));
                    }
                }
                if !matched {
                    out.push(format!(
                        "{path}: matches no anyOf branch ({})",
                        why.join(" | ")
                    ));
                }
            }
            "not" => {
                let mut errs = Vec::new();
                check(root, v, inst, path, &mut errs)?;
                if errs.is_empty() {
                    out.push(format!("{path}: matches the schema under \"not\": {v}"));
                }
            }
            "if" => {
                let mut errs = Vec::new();
                check(root, v, inst, path, &mut errs)?;
                let branch = if errs.is_empty() { "then" } else { "else" };
                if let Some(sub) = obj.get(branch) {
                    check(root, sub, inst, path, out)?;
                }
            }
            "then" | "else" => {
                if !obj.contains_key("if") {
                    return Err(Unsupported(format!("{k} without if at {path}")));
                }
            }
            other => return Err(Unsupported(format!("unknown keyword {other:?} at {path}"))),
        }
    }
    Ok(())
}

fn as_object<'a>(
    v: &'a Value,
    kw: &str,
    path: &str,
) -> Result<&'a Map<String, Value>, Unsupported> {
    v.as_object()
        .ok_or_else(|| Unsupported(format!("{kw} at {path} is not an object")))
}

fn subschemas<'a>(v: &'a Value, kw: &str, path: &str) -> Result<&'a Vec<Value>, Unsupported> {
    match v.as_array() {
        Some(a) if !a.is_empty() => Ok(a),
        _ => Err(Unsupported(format!(
            "{kw} at {path} is not a non-empty array"
        ))),
    }
}

fn check_type(
    v: &Value,
    inst: &Value,
    path: &str,
    out: &mut Vec<String>,
) -> Result<(), Unsupported> {
    let names: Vec<&str> = match v {
        Value::String(s) => vec![s.as_str()],
        Value::Array(a) => a
            .iter()
            .map(|t| {
                t.as_str()
                    .ok_or_else(|| Unsupported(format!("type at {path} is {v}")))
            })
            .collect::<Result<_, _>>()?,
        _ => return Err(Unsupported(format!("type at {path} is {v}"))),
    };
    let mut ok = false;
    for n in names {
        ok |= match n {
            "object" => inst.is_object(),
            "array" => inst.is_array(),
            "string" => inst.is_string(),
            "boolean" => inst.is_boolean(),
            "null" => inst.is_null(),
            "number" => inst.is_number(),
            "integer" => {
                inst.is_i64() || inst.is_u64() || inst.as_f64().is_some_and(|f| f.fract() == 0.0)
            }
            other => return Err(Unsupported(format!("unknown type {other:?} at {path}"))),
        };
    }
    if !ok {
        out.push(format!("{path}: {inst} is not of type {v}"));
    }
    Ok(())
}

/// Resolves a same-document JSON Pointer reference (`#/a/b`).
fn resolve<'a>(root: &'a Value, r: &str) -> Result<&'a Value, Unsupported> {
    let ptr = r
        .strip_prefix('#')
        .ok_or_else(|| Unsupported(format!("only same-document $ref is supported, not {r:?}")))?;
    let mut cur = root;
    for raw in ptr.split('/').skip(1) {
        let key = raw.replace("~1", "/").replace("~0", "~");
        cur = cur
            .get(&key)
            .ok_or_else(|| Unsupported(format!("$ref {r:?} does not resolve")))?;
    }
    Ok(cur)
}

/// A regular expression in the subset the schema uses: literals, `\d`,
/// escaped punctuation, `[...]` classes with ranges, groups `( )`, the
/// quantifiers `* + ? {n} {n,} {n,m}`, `^` at the start and `$` at the end.
#[derive(Debug, Clone)]
pub struct Regex {
    items: Vec<Item>,
    anchored_start: bool,
    anchored_end: bool,
}

#[derive(Debug, Clone)]
struct Item {
    atom: Atom,
    min: usize,
    max: usize,
}

#[derive(Debug, Clone)]
enum Atom {
    /// Inclusive character ranges.
    Class(Vec<(char, char)>),
    Group(Vec<Item>),
}

impl Regex {
    /// Parses `pattern`; constructs outside the subset are [`Unsupported`].
    pub fn parse(pattern: &str) -> Result<Regex, Unsupported> {
        let mut chars: Vec<char> = pattern.chars().collect();
        let anchored_start = chars.first() == Some(&'^');
        if anchored_start {
            chars.remove(0);
        }
        let anchored_end = chars.last() == Some(&'$') && !ends_escaped(&chars);
        if anchored_end {
            chars.pop();
        }
        let mut p = Parser {
            chars: &chars,
            pos: 0,
            pattern,
        };
        let items = p.seq()?;
        if p.pos != chars.len() {
            return Err(p.unsupported("unbalanced )"));
        }
        Ok(Regex {
            items,
            anchored_start,
            anchored_end,
        })
    }

    /// Whether the pattern matches anywhere in `s` (JSON Schema `pattern`
    /// semantics: unanchored unless the pattern says otherwise).
    pub fn is_match(&self, s: &str) -> bool {
        let s: Vec<char> = s.chars().collect();
        let starts = if self.anchored_start {
            0..=0
        } else {
            0..=s.len()
        };
        let end = self.anchored_end;
        starts
            .into_iter()
            .any(|start| match_seq(&self.items, &s, start, &mut |p| !end || p == s.len()))
    }
}

/// Whether the final character is escaped by an odd run of backslashes.
fn ends_escaped(chars: &[char]) -> bool {
    let n = chars.len().saturating_sub(1);
    chars[..n].iter().rev().take_while(|&&c| c == '\\').count() % 2 == 1
}

struct Parser<'a> {
    chars: &'a [char],
    pos: usize,
    pattern: &'a str,
}

impl Parser<'_> {
    fn unsupported(&self, what: &str) -> Unsupported {
        Unsupported(format!(
            "regex {:?}: {what} at offset {}",
            self.pattern, self.pos
        ))
    }

    fn peek(&self) -> Option<char> {
        self.chars.get(self.pos).copied()
    }

    fn next(&mut self) -> Option<char> {
        let c = self.peek();
        self.pos += 1;
        c
    }

    fn seq(&mut self) -> Result<Vec<Item>, Unsupported> {
        let mut items = Vec::new();
        while let Some(c) = self.peek() {
            if c == ')' {
                break;
            }
            let atom = self.atom()?;
            let (min, max) = self.quantifier()?;
            items.push(Item { atom, min, max });
        }
        Ok(items)
    }

    fn atom(&mut self) -> Result<Atom, Unsupported> {
        let c = self
            .next()
            .ok_or_else(|| self.unsupported("unexpected end"))?;
        Ok(match c {
            '(' => {
                if self.peek() == Some('?') {
                    return Err(self.unsupported("group flags"));
                }
                let inner = self.seq()?;
                if self.next() != Some(')') {
                    return Err(self.unsupported("unclosed ("));
                }
                Atom::Group(inner)
            }
            '[' => self.class()?,
            '\\' => Atom::Class(self.escape()?),
            '|' | '^' | '$' | '.' | '*' | '+' | '?' | '{' | '}' | ']' => {
                return Err(self.unsupported(&format!("{c:?}")));
            }
            c => Atom::Class(vec![(c, c)]),
        })
    }

    fn escape(&mut self) -> Result<Vec<(char, char)>, Unsupported> {
        match self.next() {
            Some('d') => Ok(vec![('0', '9')]),
            Some(c) if c.is_ascii_punctuation() => Ok(vec![(c, c)]),
            _ => Err(self.unsupported("escape")),
        }
    }

    fn class(&mut self) -> Result<Atom, Unsupported> {
        if self.peek() == Some('^') {
            return Err(self.unsupported("negated class"));
        }
        let mut ranges = Vec::new();
        loop {
            let lo = match self.next() {
                None => return Err(self.unsupported("unclosed [")),
                Some(']') if !ranges.is_empty() => break,
                Some('\\') => {
                    ranges.extend(self.escape()?);
                    continue;
                }
                Some('[') => return Err(self.unsupported("nested [")),
                Some(c) => c,
            };
            if self.peek() == Some('-') && self.chars.get(self.pos + 1).is_some_and(|&c| c != ']') {
                self.pos += 1;
                let hi = self.next().ok_or_else(|| self.unsupported("range end"))?;
                if hi == '\\' || hi < lo {
                    return Err(self.unsupported("range"));
                }
                ranges.push((lo, hi));
            } else {
                ranges.push((lo, lo));
            }
        }
        Ok(Atom::Class(ranges))
    }

    fn number(&mut self) -> Option<usize> {
        let start = self.pos;
        while self.peek().is_some_and(|c| c.is_ascii_digit()) {
            self.pos += 1;
        }
        self.chars[start..self.pos]
            .iter()
            .collect::<String>()
            .parse()
            .ok()
    }

    fn quantifier(&mut self) -> Result<(usize, usize), Unsupported> {
        let q = match self.peek() {
            Some('*') => (0, usize::MAX),
            Some('+') => (1, usize::MAX),
            Some('?') => (0, 1),
            Some('{') => {
                self.pos += 1;
                let min = self.number().ok_or_else(|| self.unsupported("{"))?;
                let max = if self.peek() == Some(',') {
                    self.pos += 1;
                    if self.peek() == Some('}') {
                        usize::MAX
                    } else {
                        self.number().ok_or_else(|| self.unsupported("{n,"))?
                    }
                } else {
                    min
                };
                if self.peek() != Some('}') || max < min {
                    return Err(self.unsupported("{"));
                }
                (min, max)
            }
            _ => return Ok((1, 1)),
        };
        self.pos += 1;
        if matches!(self.peek(), Some('*' | '+' | '?' | '{')) {
            return Err(self.unsupported("lazy or stacked quantifier"));
        }
        Ok(q)
    }
}

type Cont<'a> = &'a mut dyn FnMut(usize) -> bool;

fn match_seq(items: &[Item], s: &[char], pos: usize, k: Cont<'_>) -> bool {
    match items.split_first() {
        None => k(pos),
        Some((first, rest)) => match_rep(first, 0, s, pos, &mut |p| match_seq(rest, s, p, k)),
    }
}

/// Greedy repetition with backtracking; an iteration that consumes nothing
/// past the minimum is not repeated.
fn match_rep(item: &Item, count: usize, s: &[char], pos: usize, k: Cont<'_>) -> bool {
    if count < item.max
        && match_atom(&item.atom, s, pos, &mut |p| {
            (p != pos || count < item.min) && match_rep(item, count + 1, s, p, k)
        })
    {
        return true;
    }
    count >= item.min && k(pos)
}

fn match_atom(atom: &Atom, s: &[char], pos: usize, k: Cont<'_>) -> bool {
    match atom {
        Atom::Class(ranges) => match s.get(pos) {
            Some(&c) if ranges.iter().any(|&(lo, hi)| lo <= c && c <= hi) => k(pos + 1),
            _ => false,
        },
        Atom::Group(items) => match_seq(items, s, pos, k),
    }
}
