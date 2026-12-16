//! Talks to gokql by starting the binary and exchanging JSON over its
//! stdin and stdout. No sockets are involved.

use serde_json::Value;
use std::io::Write;
use std::path::Path;
use std::process::{Child, Command, Stdio};
use std::sync::{Arc, Mutex};

#[derive(Clone, Debug)]
pub struct Column {
    pub name: String,
    pub kind: String,
}

impl Column {
    pub fn numeric(&self) -> bool {
        matches!(self.kind.as_str(), "long" | "int" | "real" | "decimal" | "double")
    }
}

#[derive(Clone, Debug, Default)]
pub struct Table {
    pub name: String,
    pub columns: Vec<Column>,
    pub rows: Vec<Vec<Value>>,
    /// Each cell as the text the grid shows.
    pub text: Vec<Vec<String>>,
}

#[derive(Clone, Debug, Default)]
pub struct Outcome {
    pub csl: String,
    pub tables: Vec<Table>,
    pub error: Option<String>,
    /// Set when the row limit cut the result short.
    pub truncated: Option<usize>,
    pub engine_ms: f64,
    pub total_ms: f64,
}

pub fn cell_text(v: &Value) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

/// A handle on a running query, so it can be stopped.
#[derive(Clone, Default)]
pub struct Running {
    child: Arc<Mutex<Option<Child>>>,
    cancelled: Arc<Mutex<bool>>,
}

impl Running {
    /// Stops the gokql process if it is still running.
    pub fn cancel(&self) {
        *self.cancelled.lock().unwrap() = true;
        if let Some(child) = self.child.lock().unwrap().as_mut() {
            let _ = child.kill();
        }
    }

    fn was_cancelled(&self) -> bool {
        *self.cancelled.lock().unwrap()
    }
}

fn call(gokql: &Path, db: &Path, read_only: bool, request: &Value) -> Result<Value, String> {
    call_with(gokql, db, read_only, request, &Running::default())
}

fn call_with(gokql: &Path, db: &Path, read_only: bool, request: &Value, running: &Running) -> Result<Value, String> {
    use std::io::Read;
    let mut command = Command::new(gokql);
    command.arg("-db").arg(db);
    if read_only {
        command.arg("-readonly");
    }
    let mut child = command.stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().map_err(|e| format!("could not start {}: {e}", gokql.display()))?;
    let mut stdin = child.stdin.take().unwrap();
    let mut stdout = child.stdout.take().unwrap();
    let mut stderr = child.stderr.take().unwrap();
    *running.child.lock().unwrap() = Some(child);
    let body = request.to_string();
    // Written from its own thread, so a large request cannot block the read.
    let writer = std::thread::spawn(move || {
        let _ = stdin.write_all(body.as_bytes());
    });
    let errors = std::thread::spawn(move || {
        let mut s = String::new();
        let _ = stderr.read_to_string(&mut s);
        s
    });
    let mut out = Vec::new();
    let _ = stdout.read_to_end(&mut out);
    let _ = writer.join();
    let err = errors.join().unwrap_or_default();
    if let Some(mut child) = running.child.lock().unwrap().take() {
        let _ = child.wait();
    }
    if running.was_cancelled() {
        return Err("Cancelled.".into());
    }
    serde_json::from_slice(&out).map_err(|_| if err.trim().is_empty() { "gokql returned no reply".to_string() } else { err.trim().to_string() })
}

fn parse_table(t: &Value) -> Table {
    let columns: Vec<Column> = t["columns"]
        .as_array()
        .map(|cols| {
            cols.iter()
                .map(|c| Column {
                    name: c["name"].as_str().unwrap_or("").to_string(),
                    kind: c["type"].as_str().unwrap_or("").to_string(),
                })
                .collect()
        })
        .unwrap_or_default();
    let mut rows = Vec::new();
    let mut text = Vec::new();
    for r in t["rows"].as_array().map(Vec::as_slice).unwrap_or(&[]) {
        let row: Vec<Value> = columns.iter().map(|c| r.get(&c.name).cloned().unwrap_or(Value::Null)).collect();
        text.push(row.iter().map(cell_text).collect());
        rows.push(row);
    }
    let name = t["name"].as_str().filter(|n| !n.is_empty()).unwrap_or("Result").to_string();
    Table { name, columns, rows, text }
}

pub fn run(gokql: &Path, db: &Path, read_only: bool, csl: &str) -> Outcome {
    run_with(gokql, db, read_only, csl, 0, &Running::default())
}

/// Runs one statement. `limit` > 0 caps the rows of a query's result;
/// the outcome says when rows were left out.
pub fn run_with(gokql: &Path, db: &Path, read_only: bool, csl: &str, limit: usize, running: &Running) -> Outcome {
    let started = std::time::Instant::now();
    let mut out = Outcome { csl: csl.to_string(), ..Default::default() };
    // One row over the limit shows that there was more.
    let first = crate::kql::first_code_line(csl);
    let capped = limit > 0 && !first.is_empty() && !first.starts_with('.') && !first.to_ascii_lowercase().starts_with("set ");
    let sent = if capped { format!("set truncationmaxrecords={};\n{csl}", limit + 1) } else { csl.to_string() };
    match call_with(gokql, db, read_only, &serde_json::json!({ "csl": sent }), running) {
        Err(e) => out.error = Some(e),
        Ok(reply) => {
            out.engine_ms = reply["elapsedMs"].as_f64().unwrap_or(0.0);
            if reply["ok"].as_bool() == Some(true) {
                out.tables = reply["tables"].as_array().map(|ts| ts.iter().map(parse_table).collect()).unwrap_or_default();
                if capped {
                    for t in &mut out.tables {
                        if t.rows.len() > limit {
                            t.rows.truncate(limit);
                            t.text.truncate(limit);
                            out.truncated = Some(limit);
                        }
                    }
                }
            } else {
                out.error = Some(reply["error"].as_str().unwrap_or("the command failed").to_string());
            }
        }
    }
    out.total_ms = started.elapsed().as_secs_f64() * 1000.0;
    out
}

#[derive(Clone, Debug)]
pub struct TableInfo {
    pub name: String,
    pub rows: i64,
    pub columns: Vec<Column>,
}

#[derive(Clone, Debug)]
pub struct FunctionInfo {
    pub name: String,
    pub parameters: String,
    pub body: String,
    pub doc: String,
    pub folder: String,
}

impl FunctionInfo {
    /// The command that recreates this function.
    pub fn script(&self) -> String {
        let quote = |s: &str| s.replace('\\', "\\\\").replace('"', "\\\"");
        let mut with = vec![];
        if !self.folder.is_empty() {
            with.push(format!("folder = \"{}\"", quote(&self.folder)));
        }
        if !self.doc.is_empty() {
            with.push(format!("docstring = \"{}\"", quote(&self.doc)));
        }
        let with = if with.is_empty() { String::new() } else { format!("with ({}) ", with.join(", ")) };
        format!(".create-or-alter function {with}{}{} {}", crate::kql::ident(&self.name), self.parameters, self.body)
    }
}

#[derive(Clone, Debug, Default)]
pub struct Schema {
    pub tables: Vec<TableInfo>,
    pub functions: Vec<FunctionInfo>,
}

/// Tables with their columns and the stored functions: `.show tables`
/// and `.show functions`, then one getschema per table.
pub fn schema(gokql: &Path, db: &Path) -> Result<Schema, String> {
    let first = call(gokql, db, true, &serde_json::json!([{ "csl": ".show tables" }, { "csl": ".show functions" }]))?;
    let reply = |i: usize| -> Result<Option<Table>, String> {
        let r = &first[i];
        if r["ok"].as_bool() != Some(true) {
            return Err(r["error"].as_str().unwrap_or("the command failed").to_string());
        }
        Ok(r["tables"].as_array().and_then(|t| t.first()).map(parse_table))
    };
    let mut out = Schema::default();
    if let Ok(Some(f)) = reply(1) {
        let idx = |n: &str| f.columns.iter().position(|c| c.name == n);
        let get = |r: &Vec<Value>, n: &str| idx(n).map(|i| cell_text(&r[i])).unwrap_or_default();
        for r in &f.rows {
            out.functions.push(FunctionInfo { name: get(r, "Name"), parameters: get(r, "Parameters"), body: get(r, "Body"), doc: get(r, "DocString"), folder: get(r, "Folder") });
        }
    }
    let Some(list) = reply(0)? else { return Ok(out) };
    let idx = |n: &str| list.columns.iter().position(|c| c.name == n);
    let (Some(ni), ri) = (idx("TableName"), idx("Rows")) else { return Ok(out) };
    let names: Vec<(String, i64)> = list.rows.iter().map(|r| (cell_text(&r[ni]), ri.and_then(|i| r[i].as_i64()).unwrap_or(0))).collect();
    if names.is_empty() {
        return Ok(out);
    }
    let request: Vec<Value> = names
        .iter()
        .map(|(n, _)| serde_json::json!({ "csl": format!("['{}'] | getschema | project ColumnName, ColumnType", n.replace('\'', "\\'")) }))
        .collect();
    let reply = call(gokql, db, true, &Value::Array(request))?;
    for ((name, rows), r) in names.into_iter().zip(reply.as_array().cloned().unwrap_or_default()) {
        let columns = r["tables"][0]["rows"]
            .as_array()
            .map(|rs| {
                rs.iter()
                    .map(|c| Column { name: c["ColumnName"].as_str().unwrap_or("").to_string(), kind: c["ColumnType"].as_str().unwrap_or("").to_string() })
                    .collect()
            })
            .unwrap_or_default();
        out.tables.push(TableInfo { name, rows, columns });
    }
    Ok(out)
}

/// The first line `gokql -version` prints, such as "gokql v0.3.0".
pub fn version(gokql: &Path) -> Option<String> {
    let out = Command::new(gokql).arg("-version").output().ok()?;
    String::from_utf8_lossy(&out.stdout).lines().next().map(|l| l.trim().to_string()).filter(|l| !l.is_empty())
}
