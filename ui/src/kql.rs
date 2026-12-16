//! KQL text helpers: highlighting, the statement at the cursor, and the
//! trailing render operator.

use eframe::egui::text::{LayoutJob, TextFormat};
use eframe::egui::{Color32, FontId};

pub struct Palette {
    pub text: Color32,
    pub keyword: Color32,
    pub string: Color32,
    pub number: Color32,
    pub comment: Color32,
    pub function: Color32,
}

const KEYWORDS: &[&str] = &[
    "where", "project", "extend", "summarize", "by", "take", "limit", "top", "order", "sort", "asc", "desc", "join", "kind", "on",
    "union", "distinct", "count", "render", "with", "let", "datatable", "mv-expand", "mv-apply", "parse", "evaluate", "make-series",
    "make-graph", "graph-match", "graph-shortest-paths", "graph-to-table", "lookup", "as", "serialize", "sample", "getschema",
    "search", "find", "invoke", "fork", "facet", "range", "print", "project-away", "project-keep", "project-rename",
    "project-reorder", "partition", "scan", "step", "to", "from", "in", "and", "or", "not", "between", "has", "contains",
    "startswith", "endswith", "matches", "regex", "typeof", "dynamic", "datetime", "timespan", "true", "false", "null", "string",
    "long", "int", "real", "bool", "decimal", "guid", "inner", "leftouter", "rightouter", "fullouter", "leftanti", "rightanti",
    "innerunique", "nodes", "edges", "materialize", "toscalar",
];

pub fn highlight(src: &str, font: FontId, p: &Palette) -> LayoutJob {
    let mut job = LayoutJob::default();
    let mut push = |text: &str, color: Color32| {
        job.append(text, 0.0, TextFormat { font_id: font.clone(), color, ..Default::default() });
    };
    let b = src.as_bytes();
    let mut i = 0;
    while i < b.len() {
        let start = i;
        let c = b[i];
        if c == b'/' && b.get(i + 1) == Some(&b'/') {
            while i < b.len() && b[i] != b'\n' {
                i += 1;
            }
            push(&src[start..i], p.comment);
        } else if c == b'"' || c == b'\'' {
            i += 1;
            while i < b.len() && b[i] != c && b[i] != b'\n' {
                i += if b[i] == b'\\' { 2 } else { 1 };
            }
            i = (i + 1).min(b.len());
            push(&src[start..i], p.string);
        } else if c.is_ascii_digit() {
            while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'.') {
                i += 1;
            }
            push(&src[start..i], p.number);
        } else if c.is_ascii_alphabetic() || c == b'_' {
            while i < b.len() && (b[i].is_ascii_alphanumeric() || b[i] == b'_' || b[i] == b'-') {
                i += 1;
            }
            let word = &src[start..i];
            let mut j = i;
            while j < b.len() && b[j] == b' ' {
                j += 1;
            }
            let call = b.get(j) == Some(&b'(');
            let color = if KEYWORDS.contains(&word.to_ascii_lowercase().as_str()) && !call {
                p.keyword
            } else if call {
                p.function
            } else {
                p.text
            };
            push(word, color);
        } else {
            // one whole character, which may be several bytes
            i += 1;
            while i < b.len() && !src.is_char_boundary(i) {
                i += 1;
            }
            push(&src[start..i], if c == b'|' { p.comment } else { p.text });
        }
    }
    job
}

/// The block of lines around a cursor position (a character index);
/// blank lines separate blocks.
pub fn statement_at(src: &str, cursor_char: usize) -> String {
    let lines: Vec<&str> = src.split('\n').collect();
    let mut at = lines.len().saturating_sub(1);
    let mut pos = 0;
    for (i, l) in lines.iter().enumerate() {
        let len = l.chars().count();
        if cursor_char <= pos + len {
            at = i;
            break;
        }
        pos += len + 1;
    }
    let blank = |i: usize| lines[i].trim().is_empty();
    while at > 0 && blank(at) {
        at -= 1;
    }
    let (mut s, mut e) = (at, at);
    while s > 0 && !blank(s - 1) {
        s -= 1;
    }
    while e + 1 < lines.len() && !blank(e + 1) {
        e += 1;
    }
    lines[s..=e].join("\n")
}

/// Puts `word` into the query text and returns the new text with the
/// cursor (a character index) placed after it.
///
/// As a statement, the word must not join the statement the cursor is
/// in: it goes at the cursor when the cursor is on a blank line between
/// statements, and otherwise after the last statement, a blank line
/// apart.
pub fn insert(text: &str, cursor: usize, word: &str, statement: bool) -> (String, usize) {
    let chars = text.chars().count();
    let cursor = cursor.min(chars);
    let byte = |c: usize| text.char_indices().nth(c).map(|(i, _)| i).unwrap_or(text.len());
    let at_cursor = || {
        let b = byte(cursor);
        (format!("{}{}{}", &text[..b], word, &text[b..]), cursor + word.chars().count())
    };
    if !statement {
        return at_cursor();
    }
    if text.trim().is_empty() {
        return (word.to_string(), word.chars().count());
    }
    // The line the cursor is on, and its neighbours
    let lines: Vec<&str> = text.split('\n').collect();
    let mut line = lines.len() - 1;
    let mut pos = 0;
    for (i, l) in lines.iter().enumerate() {
        let len = l.chars().count();
        if cursor <= pos + len {
            line = i;
            break;
        }
        pos += len + 1;
    }
    let blank = |i: usize| lines.get(i).is_none_or(|l| l.trim().is_empty());
    if blank(line) && (line == 0 || blank(line - 1)) && blank(line + 1) {
        return at_cursor();
    }
    let kept = text.trim_end();
    let out = format!("{kept}\n\n{word}");
    let end = out.chars().count();
    (out, end)
}

/// The character range of the statement at the cursor: the unbroken
/// block of lines around it. None when the cursor's block is blank.
pub fn statement_range(src: &str, cursor_char: usize) -> Option<(usize, usize)> {
    let lines: Vec<&str> = src.split('\n').collect();
    let mut starts = vec![];
    let mut pos = 0;
    for l in &lines {
        starts.push(pos);
        pos += l.chars().count() + 1;
    }
    let mut at = lines.len().saturating_sub(1);
    for (i, l) in lines.iter().enumerate() {
        if cursor_char <= starts[i] + l.chars().count() {
            at = i;
            break;
        }
    }
    let blank = |i: usize| lines[i].trim().is_empty();
    while at > 0 && blank(at) {
        at -= 1;
    }
    if blank(at) {
        return None;
    }
    let (mut s, mut e) = (at, at);
    while s > 0 && !blank(s - 1) {
        s -= 1;
    }
    while e + 1 < lines.len() && !blank(e + 1) {
        e += 1;
    }
    Some((starts[s], starts[e] + lines[e].chars().count()))
}

/// Every place `needle` occurs in `text`, ignoring case, as character
/// ranges.
pub fn find_all(text: &str, needle: &str) -> Vec<(usize, usize)> {
    let hay: Vec<char> = text.chars().flat_map(|c| c.to_lowercase().next()).collect();
    let pat: Vec<char> = needle.chars().flat_map(|c| c.to_lowercase().next()).collect();
    let mut out = vec![];
    if pat.is_empty() || pat.len() > hay.len() {
        return out;
    }
    let mut i = 0;
    while i + pat.len() <= hay.len() {
        if hay[i..i + pat.len()] == pat[..] {
            out.push((i, i + pat.len()));
            i += pat.len();
        } else {
            i += 1;
        }
    }
    out
}

/// Replaces one match of `needle` (by its position among the matches)
/// or, with None, all of them.
pub fn replace_matches(text: &str, needle: &str, with: &str, only: Option<usize>) -> String {
    let matches = find_all(text, needle);
    let chars: Vec<char> = text.chars().collect();
    let mut out = String::new();
    let mut pos = 0;
    for (i, &(a, b)) in matches.iter().enumerate() {
        if only.is_some_and(|o| o != i) {
            continue;
        }
        out.extend(&chars[pos..a]);
        out.push_str(with);
        pos = b;
    }
    out.extend(&chars[pos..]);
    out
}

/// A name as KQL accepts it: bare when it can be, bracketed otherwise.
pub fn ident(name: &str) -> String {
    let plain = !name.is_empty() && name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_') && !name.starts_with(|c: char| c.is_ascii_digit());
    if plain { name.to_string() } else { format!("['{}']", name.replace('\'', "\\'")) }
}

/// The first line of a statement that is not blank or a comment.
pub fn first_code_line(csl: &str) -> &str {
    csl.lines().map(str::trim).find(|l| !l.is_empty() && !l.starts_with("//")).unwrap_or("")
}

/// True for a management command (`.show`, `.set-or-append`, ...), even
/// under leading comments.
pub fn is_command(csl: &str) -> bool {
    first_code_line(csl).starts_with('.')
}

/// Why a command needs a second look before it runs, if it does: it
/// removes or replaces something.
pub fn destructive(csl: &str) -> Option<&'static str> {
    let first: String = csl.lines().map(str::trim).find(|l| !l.is_empty() && !l.starts_with("//")).unwrap_or("").to_ascii_lowercase();
    let starts = |p: &str| first.starts_with(p) && first[p.len()..].starts_with(|c: char| !c.is_ascii_alphanumeric() && c != '-');
    if starts(".drop") {
        Some("This removes it and cannot be undone here.")
    } else if starts(".delete") || starts(".purge") || starts(".clear") {
        Some("This removes rows.")
    } else if starts(".set-or-replace") || starts(".replace") {
        Some("This replaces the table's current rows.")
    } else if starts(".rename") {
        Some("Queries and functions that use the old name will stop working.")
    } else if starts(".gc") {
        Some("This permanently removes superseded files, and with them the earlier history.")
    } else {
        None
    }
}

/// Comments or uncomments the lines a selection touches. Positions are
/// character indexes; returns the new text and selection.
pub fn toggle_comment(text: &str, a: usize, b: usize) -> (String, usize, usize) {
    let (lo, hi) = (a.min(b), a.max(b));
    let lines: Vec<&str> = text.split('\n').collect();
    // (start, indent, has text and is touched by the selection) per line
    let mut info = vec![];
    let mut start = 0usize;
    for line in &lines {
        let len = line.chars().count();
        let indent = line.chars().take_while(|c| c.is_whitespace()).count();
        info.push((start, indent, start <= hi && lo <= start + len && !line.trim().is_empty()));
        start += len + 1;
    }
    let uncomment = info.iter().zip(&lines).filter(|(i, _)| i.2).all(|(_, l)| l.trim_start().starts_with("//"));
    let mut out: Vec<String> = vec![];
    let mut shifts: Vec<(usize, isize)> = vec![]; // (position of the change, characters added)
    for (line, &(start, indent, touched)) in lines.iter().zip(&info) {
        if !touched {
            out.push(line.to_string());
            continue;
        }
        let head: String = line.chars().take(indent).collect();
        let rest: String = line.chars().skip(indent).collect();
        if uncomment {
            let cut = if rest.starts_with("// ") { 3 } else { 2 };
            out.push(format!("{head}{}", rest.chars().skip(cut).collect::<String>()));
            shifts.push((start + indent, -(cut as isize)));
        } else {
            out.push(format!("{head}// {rest}"));
            shifts.push((start + indent, 3));
        }
    }
    let fix = |p: usize| {
        let mut q = p as isize;
        for &(at, delta) in &shifts {
            if p > at {
                q += delta.max(at as isize - p as isize);
            }
        }
        q.max(0) as usize
    };
    (out.join("\n"), fix(a), fix(b))
}

/// A value as a KQL literal, for a `where` line; None for dynamic values.
pub fn literal(value: &serde_json::Value, kind: &str) -> Option<String> {
    use serde_json::Value;
    Some(match (value, kind) {
        (Value::Null, _) => return None,
        (Value::String(s), "datetime") => format!("datetime({s})"),
        (Value::String(s), "timespan") => format!("timespan({s})"),
        (Value::String(s), "guid") => format!("guid({s})"),
        (Value::String(s), "decimal") => format!("decimal({s})"),
        (Value::String(s), _) => format!("\"{}\"", s.replace('\\', "\\\\").replace('"', "\\\"")),
        (Value::Bool(b), _) => b.to_string(),
        (Value::Number(n), _) => n.to_string(),
        _ => return None,
    })
}

/// Adds an operator line to a query, ahead of a final render.
pub fn with_operator(csl: &str, line: &str) -> String {
    let body = csl.trim_end().trim_end_matches(';').trim_end();
    if render_of(body).is_some() {
        if let Some(at) = body.to_ascii_lowercase().rfind("render").and_then(|r| body[..r].rfind('|')) {
            return format!("{}\n{line}\n{}", body[..at].trim_end(), &body[at..]);
        }
    }
    format!("{body}\n{line}")
}

pub const OPERATORS: &[&str] = &[
    "where", "project", "extend", "summarize", "take", "top", "order by", "sort by", "join", "union", "distinct", "count", "render", "mv-expand", "parse", "evaluate", "make-series", "make-graph", "graph-match", "graph-to-table", "lookup", "getschema", "sample", "project-away", "project-rename", "project-keep", "serialize", "limit", "as", "invoke",
];

/// What could finish the word being typed.
///
/// `before` is the text up to the cursor. After a pipe only operators
/// fit; elsewhere tables, the columns of the tables the statement
/// mentions, and functions.
pub fn completions(before: &str, tables: &[(String, Vec<String>)], functions: &[String]) -> (usize, Vec<String>) {
    let prefix: String = before.chars().rev().take_while(|c| c.is_alphanumeric() || *c == '_' || *c == '-').collect::<Vec<_>>().into_iter().rev().collect();
    let n = prefix.chars().count();
    if n == 0 {
        return (0, vec![]);
    }
    let head = &before[..before.len() - prefix.len()];
    let lower = prefix.to_ascii_lowercase();
    let matches = |s: &str| s.to_ascii_lowercase().starts_with(&lower) && s != prefix;
    let mut out: Vec<String> = vec![];
    if head.trim_end().ends_with('|') {
        out.extend(OPERATORS.iter().filter(|o| matches(o)).map(|o| o.to_string()));
    } else {
        // The statement so far: columns of the tables it names come first.
        let statement = head.rsplit("\n\n").next().unwrap_or(head);
        let words: Vec<&str> = statement.split(|c: char| !(c.is_alphanumeric() || c == '_')).collect();
        let named: Vec<&(String, Vec<String>)> = tables.iter().filter(|(t, _)| words.contains(&t.as_str())).collect();
        for (_, cols) in &named {
            out.extend(cols.iter().filter(|c| matches(c)).cloned());
        }
        out.extend(tables.iter().map(|(t, _)| t).filter(|t| matches(t)).cloned());
        out.extend(functions.iter().filter(|f| matches(f)).map(|f| format!("{f}()")));
        if named.is_empty() {
            for (_, cols) in tables {
                out.extend(cols.iter().filter(|c| matches(c)).cloned());
            }
        }
    }
    let mut seen = std::collections::HashSet::new();
    out.retain(|o| seen.insert(o.clone()));
    out.truncate(8);
    (n, out)
}

#[derive(Clone, Debug, PartialEq)]
pub struct Render {
    pub kind: String,
    pub title: Option<String>,
    pub stacked: bool,
}

/// The query's final `| render kind [with (...)]`, if it has one.
pub fn render_of(csl: &str) -> Option<Render> {
    let lower = csl.to_ascii_lowercase();
    let at = lower.rfind("render")?;
    if !lower[..at].trim_end().ends_with('|') {
        return None;
    }
    let rest = csl[at + 6..].trim();
    let kind: String = rest.chars().take_while(|c| c.is_ascii_alphabetic()).collect();
    if kind.is_empty() {
        return None;
    }
    let props = &rest[kind.len()..];
    let title = props.find("title").and_then(|i| {
        let after = props[i + 5..].trim_start().strip_prefix('=')?.trim_start();
        let quote = after.chars().next().filter(|c| *c == '"' || *c == '\'')?;
        let body = &after[1..];
        Some(body[..body.find(quote)?].to_string())
    });
    Some(Render { kind: kind.to_ascii_lowercase(), title, stacked: props.to_ascii_lowercase().contains("stacked") })
}

/// Seconds since 1970 for an ISO 8601 UTC timestamp such as
/// 2026-10-01T08:00:00Z.
pub fn epoch_seconds(s: &str) -> Option<f64> {
    let n = |r: std::ops::Range<usize>| s.get(r)?.parse::<i64>().ok();
    let (y, m, d) = (n(0..4)?, n(5..7)?, n(8..10)?);
    let (hh, mm, ss) = (n(11..13).unwrap_or(0), n(14..16).unwrap_or(0), n(17..19).unwrap_or(0));
    let y2 = if m <= 2 { y - 1 } else { y };
    let era = y2.div_euclid(400);
    let yoe = y2 - era * 400;
    let doy = (153 * (m + if m > 2 { -3 } else { 9 }) + 2) / 5 + d - 1;
    let doe = yoe * 365 + yoe / 4 - yoe / 100 + doy;
    let days = era * 146097 + doe - 719468;
    Some((days * 86400 + hh * 3600 + mm * 60 + ss) as f64)
}

/// The date (and time, when the range is short) for an axis tick.
pub fn format_epoch(t: f64, span: f64) -> String {
    let days = (t / 86400.0).floor() as i64;
    let secs = (t - days as f64 * 86400.0) as i64;
    let z = days + 719468;
    let era = z.div_euclid(146097);
    let doe = z - era * 146097;
    let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + if m <= 2 { 1 } else { 0 };
    if span < 2.0 * 86400.0 {
        format!("{:02}:{:02}", secs / 3600, secs % 3600 / 60)
    } else if span < 400.0 * 86400.0 {
        format!("{m:02}-{d:02}")
    } else {
        format!("{y}-{m:02}")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn statement_is_the_block_at_the_cursor() {
        let src = "A\n| take 1\n\nB\n| count";
        assert_eq!(statement_at(src, 0), "A\n| take 1");
        assert_eq!(statement_at(src, 12), "B\n| count");
        assert_eq!(statement_at(src, 10), "A\n| take 1");
    }

    #[test]
    fn inserting_a_statement_never_joins_another() {
        assert_eq!(insert("", 0, "T\n| take 1", true), ("T\n| take 1".to_string(), 10));
        // cursor inside a statement: the new one goes after the last
        assert_eq!(insert("A\n| count", 3, "T", true), ("A\n| count\n\nT".to_string(), 12));
        // cursor on a blank line with blank lines around it: in place
        assert_eq!(insert("A\n\n\n\nB", 3, "T", true), ("A\n\nT\n\nB".to_string(), 4));
        // a column name at the cursor
        assert_eq!(insert("T | project ", 12, "User", false), ("T | project User".to_string(), 16));
    }

    #[test]
    fn commands_are_recognised_under_comments() {
        assert!(is_command("// load it\n\n.set-or-append T <| U"));
        assert!(!is_command("// .show tables\nT | take 1"));
        assert!(!is_command(""));
    }

    #[test]
    fn destructive_commands_are_recognised() {
        assert!(destructive(".drop table T").is_some());
        assert!(destructive("// note\n  .set-or-replace T <| U").is_some());
        assert!(destructive(".set-or-append T <| U").is_none());
        assert!(destructive("T | where x == \".drop\"").is_none());
        assert!(destructive(".dropper").is_none());
    }

    #[test]
    fn comments_toggle_on_the_selected_lines() {
        let (text, a, b) = toggle_comment("A\n| take 1\nB", 3, 3);
        assert_eq!((text.as_str(), a, b), ("A\n// | take 1\nB", 6, 6));
        let (text, _, _) = toggle_comment(&text, 3, 3);
        assert_eq!(text, "A\n| take 1\nB");
        let (text, _, _) = toggle_comment("// A\n//B", 0, 8);
        assert_eq!(text, "A\nB");
    }

    #[test]
    fn literals_and_added_operators() {
        assert_eq!(literal(&serde_json::json!("a\"b"), "string").unwrap(), "\"a\\\"b\"");
        assert_eq!(literal(&serde_json::json!("2026-10-01T00:00:00Z"), "datetime").unwrap(), "datetime(2026-10-01T00:00:00Z)");
        assert_eq!(literal(&serde_json::json!(5), "long").unwrap(), "5");
        assert!(literal(&serde_json::json!({"a": 1}), "dynamic").is_none());
        assert_eq!(with_operator("T | take 5", "| where a == 1"), "T | take 5\n| where a == 1");
        assert_eq!(with_operator("T\n| summarize count() by a\n| render barchart", "| where a == 1"), "T\n| summarize count() by a\n| where a == 1\n| render barchart");
    }

    #[test]
    fn completion_offers_what_fits() {
        let tables = vec![("Events".to_string(), vec!["User".to_string(), "Bytes".to_string()]), ("Edges".to_string(), vec!["Src".to_string()])];
        let functions = vec!["Downloads".to_string()];
        assert_eq!(completions("E", &tables, &functions), (1, vec!["Events".to_string(), "Edges".to_string()]));
        assert_eq!(completions("Events | wh", &tables, &functions), (2, vec!["where".to_string()]));
        assert_eq!(completions("Events | where U", &tables, &functions), (1, vec!["User".to_string()]));
        assert_eq!(completions("Do", &tables, &functions), (2, vec!["Downloads()".to_string()]));
        assert_eq!(completions("Events | where ", &tables, &functions).1.len(), 0);
    }

    #[test]
    fn find_ignores_case_and_counts_characters() {
        assert_eq!(find_all("Events | where Événement == \"events\"", "events"), vec![(0, 6), (29, 35)]);
        assert_eq!(find_all("aaa", "aa"), vec![(0, 2)]);
        assert!(find_all("abc", "").is_empty());
    }

    #[test]
    fn replace_one_or_all() {
        assert_eq!(replace_matches("Events | join Events", "events", "Logs", None), "Logs | join Logs");
        assert_eq!(replace_matches("Events | join Events", "events", "Logs", Some(1)), "Events | join Logs");
        assert_eq!(replace_matches("abc", "x", "y", None), "abc");
    }

    #[test]
    fn the_statement_range_matches_the_statement() {
        let src = "A\n| take 1\n\nB\n| count";
        assert_eq!(statement_range(src, 0), Some((0, 10)));
        assert_eq!(statement_range(src, 13), Some((12, 21)));
        assert_eq!(statement_range(src, 11), Some((0, 10)));
        assert_eq!(statement_range("\n\n", 1), None);
        let chars: Vec<char> = src.chars().collect();
        let (a, b) = statement_range(src, 13).unwrap();
        assert_eq!(chars[a..b].iter().collect::<String>(), statement_at(src, 13));
    }

    #[test]
    fn render_is_read_from_the_end() {
        let r = render_of("T | summarize count() by bin(t, 1d) | render timechart with (title=\"Per day\")").unwrap();
        assert_eq!(r.kind, "timechart");
        assert_eq!(r.title.as_deref(), Some("Per day"));
        assert!(render_of("T | where s == \"render\"").is_none());
        assert!(render_of("T | render columnchart with (kind=stacked)").unwrap().stacked);
    }

    #[test]
    fn dates_round_trip() {
        assert_eq!(epoch_seconds("1970-01-02T00:00:00Z"), Some(86400.0));
        let t = epoch_seconds("2026-10-21T08:30:00Z").unwrap();
        assert_eq!(format_epoch(t, 10.0 * 86400.0), "10-21");
        assert_eq!(format_epoch(t, 3600.0), "08:30");
        assert_eq!(format_utc(t), "2026-10-21 08:30:00");
    }
}

/// "2026-11-30 19:54:45" for seconds since 1970, in UTC.
pub fn format_utc(t: f64) -> String {
    let days = (t / 86400.0).floor() as i64;
    let secs = (t - days as f64 * 86400.0) as i64;
    let z = days + 719468;
    let era = z.div_euclid(146097);
    let doe = z - era * 146097;
    let yoe = (doe - doe / 1460 + doe / 36524 - doe / 146096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + if m <= 2 { 1 } else { 0 };
    format!("{y}-{m:02}-{d:02} {:02}:{:02}:{:02}", secs / 3600, secs % 3600 / 60, secs % 60)
}
