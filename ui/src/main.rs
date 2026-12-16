//! gokql-ui — a desktop workbench for gokql databases.
//!
//! Draws its own window with egui (no web view) and reaches gokql by
//! running the binary and exchanging JSON over pipes (no network).
//!
//!     gokql-ui [database directory ...] [--gokql <path to gokql>]

mod browser;
mod chart;
mod config;
mod engine;
mod graph;
mod grid;
mod icons;
mod kql;
mod reports;
mod snippets;
mod theme;

use eframe::egui::{self, pos2, vec2, Align2, Color32, FontId, Rect, RichText, Sense, Stroke};
use engine::{Outcome, Schema};
use grid::GridEvent;
use icons::Icon;
use kql::ident;
use snippets::Snippet;
use serde::{Deserialize, Serialize};
use std::collections::HashSet;
use std::path::PathBuf;
use std::sync::mpsc::{channel, Receiver};
use theme::Theme;

struct Db {
    name: String,
    path: PathBuf,
    read_only: bool,
    /// The cluster it is shown under, and the gokql.yaml that listed it.
    cluster: Option<String>,
    source: Option<PathBuf>,
    schema: Result<Schema, String>,
    open: bool,
    tables_open: bool,
    functions_open: bool,
    open_tables: HashSet<String>,
}

/// Text on its way into the editor.
enum Insert {
    /// At the cursor.
    AtCursor(String),
    /// As a statement of its own: at the cursor when the cursor is on a
    /// blank line between statements, otherwise after the last one.
    Statement(String),
}

/// What a click in the database tree asks for.
enum Act {
    Select(usize),
    Refresh,
    CloseDb(usize),
    CloseCluster(String),
    Insert(usize, Insert),
    Run(usize, String),
    NewTab(usize, String),
    Copy(String),
    Column(usize, String, String),
    ToggleReadOnly(usize),
    Reveal(PathBuf),
    Import(usize),
    /// Run a maintenance command on a database.
    Maintain(usize, &'static str),
    /// Start a create form (a template, by name) on a database.
    Snippet(usize, &'static str),
    OpenRecent(String),
    ForgetRecent(String),
}

#[derive(Serialize, Deserialize, Clone)]
struct QueryTab {
    name: String,
    text: String,
    db: String,
}

#[derive(Serialize, Deserialize, Clone)]
#[serde(default)]
struct Settings {
    /// Size of the whole interface: 1.0 is normal.
    scale: f32,
    editor_font: f32,
    /// "light", "dark" or "system".
    theme: String,
    /// Most rows a query brings back; 0 means no limit.
    row_limit: usize,
    /// Where exported files are saved; empty means the Downloads folder.
    export_dir: String,
}

impl Default for Settings {
    fn default() -> Self {
        Self { scale: 1.0, editor_font: 13.5, theme: String::new(), row_limit: 10_000, export_dir: String::new() }
    }
}

/// What is kept between runs.
#[derive(Serialize, Deserialize, Default)]
struct Saved {
    gokql: String,
    dark: bool,
    databases: Vec<String>,
    #[serde(default)]
    configs: Vec<String>,
    #[serde(default)]
    side_hidden: bool,
    #[serde(default)]
    settings: Settings,
    #[serde(default)]
    read_only: Vec<String>,
    #[serde(default)]
    snippets: Vec<Snippet>,
    #[serde(default)]
    tips_dismissed: bool,
    /// Databases and gokql.yaml files opened lately, newest first.
    #[serde(default)]
    recent_dbs: Vec<String>,
    tabs: Vec<QueryTab>,
    active: usize,
    recent: Vec<String>,
    #[serde(default)]
    report_runs: std::collections::HashMap<String, reports::RunInfo>,
}

#[derive(PartialEq, Clone, Copy)]
enum View {
    Query,
    Reports,
    Snippets,
    Settings,
}

#[derive(PartialEq, Clone, Copy)]
enum ResultTab {
    Results,
    Statistics,
    Chart,
    Graph,
}

struct App {
    gokql: String,
    version: Option<String>,
    theme: Theme,
    view: View,
    dbs: Vec<Db>,
    filter: String,
    side_hidden: bool,
    collapsed: HashSet<String>,
    browser: Option<browser::Browser>,
    add_error: Option<String>,
    tabs: Vec<QueryTab>,
    active: usize,
    recent: Vec<String>,
    cursor: usize,
    selection: Option<(usize, usize)>,
    insert: Option<Insert>,
    run_inserted: bool,
    pending: Option<Receiver<Outcome>>,
    running: Option<engine::Running>,
    /// A command waiting for a yes before it runs, with the reason.
    confirm: Option<(String, &'static str)>,
    settings: Settings,
    snippets: Vec<Snippet>,
    selected_cell: Option<(usize, usize)>,
    /// The completion list under the cursor: how many typed characters it
    /// replaces, the candidates, and the one picked.
    complete: Option<(usize, Vec<String>, usize)>,
    /// Names offered by completion, cached per database and schema load.
    names: (String, u64, Vec<(String, Vec<String>)>, Vec<String>),
    schema_gen: u64,
    palette: Option<String>,
    snippets_view: snippets::SnippetsView,
    fill: Option<snippets::Fill>,
    tips_dismissed: bool,
    recent_dbs: Vec<String>,
    history_open: bool,
    history_filter: String,
    rename: Option<(usize, String)>,
    /// The find bar: what is searched for and which match is current.
    find: Option<(String, usize)>,
    find_jump: bool,
    find_focus: bool,
    /// The selection as it was before a right-click, which would clear it.
    kept_selection: Option<(usize, usize)>,
    highlight_cache: Option<((usize, u32, bool), String, egui::text::LayoutJob)>,
    replace_with: String,
    result: Option<Outcome>,
    render: Option<kql::Render>,
    graph: graph::GraphView,
    has_graph: bool,
    reports: reports::Reports,
    result_tab: ResultTab,
    table_index: usize,
    sort: Option<(usize, bool)>,
    order: Vec<usize>,
    row_filter: String,
    cell: Option<(String, String)>,
    notice: Option<String>,
    help: bool,
    about: bool,
    state_file: Option<PathBuf>,
    dirty: bool,
    shot: Option<PathBuf>,
    shot_frames: u32,
    scripted: Vec<String>,
    /// Pointer and key input replayed in a screenshot run.
    input_steps: Vec<String>,
    input_tick: u32,
    autorun_done: bool,
    input_release: Vec<egui::Event>,
}

fn state_path() -> Option<PathBuf> {
    let base = std::env::var_os("XDG_CONFIG_HOME").map(PathBuf::from).or_else(|| std::env::var_os("HOME").map(|h| PathBuf::from(h).join(".config"))).or_else(|| std::env::var_os("APPDATA").map(PathBuf::from))?;
    Some(base.join("gokql-ui").join("state.json"))
}

fn dir_name(path: &std::path::Path) -> String {
    path.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_else(|| path.display().to_string())
}

fn load_db(gokql: &str, name: String, path: PathBuf, read_only: bool, cluster: Option<String>, source: Option<PathBuf>) -> Db {
    let schema = engine::schema(gokql.as_ref(), &path);
    Db { name, path, read_only, cluster, source, schema, open: true, tables_open: true, functions_open: false, open_tables: HashSet::new() }
}

struct Launch {
    gokql: Option<String>,
    databases: Vec<PathBuf>,
    query: Option<String>,
    shot: Option<PathBuf>,
    view: View,
    theme: Option<bool>,
    /// Tree actions replayed in a screenshot run, e.g. "column:Events:User".
    acts: Vec<String>,
}

impl App {
    fn new(cc: &eframe::CreationContext<'_>, launch: Launch) -> Self {
        // Screenshot runs neither read nor write the saved state.
        let state_file = match std::env::var_os("GOKQL_UI_STATE") {
            Some(p) => Some(PathBuf::from(p)),
            None if launch.shot.is_some() => None,
            None => state_path(),
        };
        let saved: Saved = state_file.as_ref().and_then(|p| std::fs::read(p).ok()).and_then(|b| serde_json::from_slice(&b).ok()).unwrap_or_default();
        let gokql = launch.gokql.or_else(|| Some(saved.gokql.clone()).filter(|g| !g.is_empty())).or_else(|| std::env::var("GOKQL_BIN").ok()).unwrap_or_else(|| "gokql".into());
        let mut settings = saved.settings.clone();
        if settings.theme.is_empty() {
            settings.theme = if saved.dark { "dark" } else { "light" }.into();
        }
        if let Some(dark) = launch.theme {
            settings.theme = if dark { "dark" } else { "light" }.into();
        }
        let dark = match settings.theme.as_str() {
            "system" => cc.egui_ctx.system_theme() == Some(egui::Theme::Dark),
            other => other == "dark",
        };
        theme::install_fonts(&cc.egui_ctx);
        let theme = Theme::new(dark);
        theme.apply(&cc.egui_ctx);
        cc.egui_ctx.set_zoom_factor(settings.scale.clamp(0.7, 2.0));

        let mut dirs: Vec<PathBuf> = saved.databases.iter().map(PathBuf::from).collect();
        let mut configs: Vec<PathBuf> = saved.configs.iter().map(PathBuf::from).collect();
        let mut launched: Vec<PathBuf> = vec![];
        for p in launch.databases {
            let p = std::fs::canonicalize(&p).unwrap_or(p);
            launched.push(p.clone());
            let list = if p.is_file() { &mut configs } else { &mut dirs };
            if !list.contains(&p) {
                list.push(p);
            }
        }
        let mut dbs: Vec<Db> = dirs.into_iter().filter(|p| p.is_dir()).map(|p| {
            let read_only = saved.read_only.contains(&p.display().to_string());
            load_db(&gokql, dir_name(&p), p, read_only, None, None)
        }).collect();
        for file in configs {
            if let Ok(entries) = config::load(&file) {
                for e in entries {
                    dbs.push(load_db(&gokql, e.name, e.path, e.read_only, Some(e.cluster), Some(file.clone())));
                }
            }
        }
        let first = dbs.first().map(|d| d.name.clone()).unwrap_or_default();
        let mut tabs = saved.tabs;
        if tabs.is_empty() {
            tabs.push(QueryTab { name: "Query 1".into(), text: String::new(), db: first.clone() });
        }
        for t in &mut tabs {
            if !dbs.iter().any(|d| d.name == t.db) {
                t.db = first.clone();
            }
        }
        let mut app = Self {
            version: engine::version(gokql.as_ref()),
            gokql,
            theme,
            view: launch.view,
            dbs,
            filter: String::new(),
            side_hidden: saved.side_hidden,
            collapsed: HashSet::new(),
            browser: None,
            add_error: None,
            active: saved.active.min(tabs.len() - 1),
            tabs,
            recent: saved.recent,
            cursor: 0,
            selection: None,
            insert: None,
            run_inserted: false,
            pending: None,
            running: None,
            confirm: None,
            settings,
            snippets: saved.snippets,
            selected_cell: None,
            complete: None,
            names: (String::new(), u64::MAX, vec![], vec![]),
            schema_gen: 0,
            palette: None,
            snippets_view: snippets::SnippetsView::default(),
            fill: None,
            tips_dismissed: saved.tips_dismissed,
            recent_dbs: saved.recent_dbs,
            history_open: false,
            history_filter: String::new(),
            rename: None,
            find: None,
            find_jump: false,
            find_focus: false,
            kept_selection: None,
            highlight_cache: None,
            replace_with: String::new(),
            result: None,
            render: None,
            graph: graph::GraphView::default(),
            has_graph: false,
            reports: {
                let mut r = reports::Reports::default();
                r.runs = saved.report_runs;
                r
            },
            result_tab: ResultTab::Results,
            table_index: 0,
            sort: None,
            order: vec![],
            row_filter: String::new(),
            cell: None,
            notice: None,
            help: false,
            about: false,
            state_file,
            dirty: false,
            shot: launch.shot,
            shot_frames: 0,
            scripted: launch.acts,
            input_steps: std::env::var("GOKQL_UI_INPUT").map(|a| a.split(';').map(str::to_string).collect()).unwrap_or_default(),
            input_tick: 0,
            autorun_done: false,
            input_release: vec![],
        };
        for p in launched {
            app.remember(&p);
        }
        if app.shot.is_some() {
            if let Ok(dir) = std::env::var("GOKQL_UI_EXPORT_DIR") {
                app.settings.export_dir = dir;
            }
            if let Some(n) = std::env::var("GOKQL_UI_ROW_LIMIT").ok().and_then(|v| v.parse().ok()) {
                app.settings.row_limit = n;
            }
            if let Some(d) = app.dbs.first_mut() {
                d.functions_open = true;
            }
            if std::env::var("GOKQL_UI_BROWSER").is_ok() {
                app.browser = Some(browser::Browser::new(app.dbs.first().and_then(|d| d.path.parent()), browser::Mode::Open));
            }
        }
        if let Some(q) = launch.query {
            app.tabs[app.active].text = q.clone();
            if let Some(d) = app.dbs.first_mut() {
                if let Some(n) = d.schema.as_ref().ok().and_then(|s| s.tables.first()).map(|t| t.name.clone()) {
                    d.open_tables.insert(n);
                }
                d.functions_open = true;
            }
            app.execute(kql::statement_at(&q, 0), &cc.egui_ctx);
        }
        app
    }

    fn save(&mut self) {
        self.dirty = false;
        let Some(path) = &self.state_file else { return };
        let saved = Saved {
            gokql: self.gokql.clone(),
            dark: self.theme.dark,
            databases: self.dbs.iter().filter(|d| d.source.is_none()).map(|d| d.path.display().to_string()).collect(),
            configs: {
                let mut files: Vec<String> = self.dbs.iter().filter_map(|d| d.source.as_ref()).map(|p| p.display().to_string()).collect();
                files.dedup();
                files
            },
            tabs: self.tabs.clone(),
            active: self.active,
            side_hidden: self.side_hidden,
            settings: self.settings.clone(),
            read_only: self.dbs.iter().filter(|d| d.source.is_none() && d.read_only).map(|d| d.path.display().to_string()).collect(),
            snippets: self.snippets.clone(),
            tips_dismissed: self.tips_dismissed,
            recent_dbs: self.recent_dbs.clone(),
            recent: self.recent.clone(),
            report_runs: self.reports.runs.clone(),
        };
        if let Some(dir) = path.parent() {
            let _ = std::fs::create_dir_all(dir);
        }
        if let Ok(json) = serde_json::to_vec_pretty(&saved) {
            let _ = std::fs::write(path, json);
        }
    }

    fn current_db(&self) -> Option<&Db> {
        let name = &self.tabs[self.active].db;
        self.dbs.iter().find(|d| &d.name == name)
    }

    /// Runs a statement, asking first when it removes or replaces something.
    fn execute(&mut self, csl: String, ctx: &egui::Context) {
        match kql::destructive(&csl) {
            Some(reason) => self.confirm = Some((csl, reason)),
            _ => self.start(csl, ctx),
        }
    }

    fn start(&mut self, csl: String, ctx: &egui::Context) {
        if csl.trim().is_empty() || self.pending.is_some() {
            return;
        }
        let Some((db, read_only)) = self.current_db().map(|d| (d.path.clone(), d.read_only)) else {
            self.notice = Some("Open a database first.".into());
            return;
        };
        self.recent.retain(|r| r != &csl);
        self.recent.insert(0, csl.clone());
        self.recent.truncate(50);
        self.dirty = true;
        self.notice = None;
        let (tx, rx) = channel();
        let (gokql, ctx) = (self.gokql.clone(), ctx.clone());
        let running = engine::Running::default();
        self.running = Some(running.clone());
        let limit = self.settings.row_limit;
        std::thread::spawn(move || {
            let _ = tx.send(engine::run_with(gokql.as_ref(), &db, read_only, &csl, limit, &running));
            ctx.request_repaint();
        });
        self.pending = Some(rx);
    }

    fn run_current(&mut self, ctx: &egui::Context) {
        let text = &self.tabs[self.active].text;
        let csl = match self.selection {
            Some((a, b)) if a != b => text.chars().skip(a.min(b)).take(a.abs_diff(b)).collect(),
            _ => kql::statement_at(text, self.cursor),
        };
        self.execute(csl, ctx);
    }

    fn receive(&mut self) {
        let Some(rx) = &self.pending else { return };
        let Ok(outcome) = rx.try_recv() else { return };
        self.pending = None;
        self.running = None;
        self.selected_cell = None;
        self.render = kql::render_of(&outcome.csl).filter(|r| r.kind != "table" && outcome.error.is_none());
        self.has_graph = outcome.error.is_none() && graph::applies(&outcome.csl, outcome.tables.first());
        self.result_tab = if self.render.is_some() { ResultTab::Chart } else if self.has_graph { ResultTab::Graph } else { ResultTab::Results };
        self.table_index = 0;
        self.sort = None;
        self.row_filter.clear();
        if kql::is_command(&outcome.csl) {
            self.refresh_schema();
        }
        self.result = Some(outcome);
        self.reorder();
    }

    fn refresh_schema(&mut self) {
        self.schema_gen += 1;
        for d in &mut self.dbs {
            d.schema = engine::schema(self.gokql.as_ref(), &d.path);
        }
        self.version = engine::version(self.gokql.as_ref());
    }

    /// Recomputes which rows the grid shows, and in what order.
    fn reorder(&mut self) {
        self.order = match self.result.as_ref().and_then(|r| r.tables.get(self.table_index)) {
            Some(t) => grid::order_rows(t, &self.row_filter, self.sort),
            None => vec![],
        };
    }

    /// Notes a database directory or gokql.yaml as recently used.
    fn remember(&mut self, p: &std::path::Path) {
        let text = p.display().to_string();
        self.recent_dbs.retain(|r| *r != text);
        self.recent_dbs.insert(0, text);
        self.recent_dbs.truncate(12);
        self.dirty = true;
    }

    /// Opens a recent entry: a database directory or a gokql.yaml. One
    /// that is already open is made the current tab's database.
    fn open_path(&mut self, p: PathBuf) {
        if let Some(d) = self.dbs.iter().find(|d| d.path == p || d.source.as_ref() == Some(&p)) {
            self.tabs[self.active].db = d.name.clone();
            self.remember(&p);
        } else if p.is_file() {
            self.add_config(p);
        } else {
            self.add_database(p);
        }
    }

    fn add_database(&mut self, p: PathBuf) {
        let p = std::fs::canonicalize(&p).unwrap_or(p);
        if !p.is_dir() {
            self.add_error = Some(format!("{} is not a directory.", p.display()));
        } else if self.dbs.iter().any(|d| d.path == p && d.source.is_none()) {
            self.add_error = Some(format!("{} is already open.", dir_name(&p)));
        } else {
            self.remember(&p);
            let db = load_db(&self.gokql, dir_name(&p), p, false, None, None);
            self.tabs[self.active].db = db.name.clone();
            self.dbs.push(db);
            self.add_error = None;
            self.dirty = true;
        }
    }

    fn add_config(&mut self, file: PathBuf) {
        let file = std::fs::canonicalize(&file).unwrap_or(file);
        if self.dbs.iter().any(|d| d.source.as_ref() == Some(&file)) {
            self.add_error = Some(format!("{} is already open.", file.display()));
            return;
        }
        match config::load(&file) {
            Err(e) => self.add_error = Some(e),
            Ok(entries) => {
                self.remember(&file);
                if let Some(first) = entries.first() {
                    self.tabs[self.active].db = first.name.clone();
                }
                for e in entries {
                    self.dbs.push(load_db(&self.gokql, e.name, e.path, e.read_only, Some(e.cluster), Some(file.clone())));
                }
                self.add_error = None;
                self.dirty = true;
            }
        }
    }

    /// Starts putting a snippet into the editor: straight in when it has
    /// no blanks, through the fill-in form when it has.
    fn begin_insert(&mut self, name: &str, text: &str) {
        let tables = self.current_db().and_then(|d| d.schema.as_ref().ok()).map(|s| s.tables.clone()).unwrap_or_default();
        self.view = View::Query;
        match snippets::Fill::start(name, text, &tables) {
            Some(fill) => self.fill = Some(fill),
            None => self.insert = Some(Insert::Statement(text.to_string())),
        }
    }

    /// Queries worth trying on the current database, built from its own
    /// tables and columns: (what it does, the query).
    fn suggestions(&self) -> Vec<(String, String)> {
        let mut out = vec![];
        let Some(schema) = self.current_db().and_then(|d| d.schema.as_ref().ok()) else { return out };
        for t in schema.tables.iter().take(2) {
            let name = ident(&t.name);
            out.push((format!("See the first rows of {}", t.name), format!("{name}\n| take 100")));
            if let Some(c) = t.columns.iter().find(|c| c.kind == "string") {
                out.push((format!("Count {} by {}", t.name, c.name), format!("{name}\n| summarize Count = count() by {}\n| order by Count desc", ident(&c.name))));
            }
            if let Some(c) = t.columns.iter().find(|c| c.kind == "datetime") {
                out.push((format!("Chart {} over time", t.name), format!("{name}\n| summarize Count = count() by bin({}, 1d)\n| render timechart", ident(&c.name))));
            }
        }
        out.truncate(5);
        out
    }

    fn new_tab(&mut self, text: String, db: String) {
        let n = (1..).find(|n| !self.tabs.iter().any(|t| t.name == format!("Query {n}"))).unwrap_or(1);
        self.tabs.push(QueryTab { name: format!("Query {n}"), text, db });
        self.active = self.tabs.len() - 1;
        self.view = View::Query;
        self.dirty = true;
    }

    fn apply(&mut self, act: Act, ctx: &egui::Context) {
        match act {
            Act::Select(i) => {
                self.tabs[self.active].db = self.dbs[i].name.clone();
                self.dirty = true;
            }
            Act::Refresh => self.refresh_schema(),
            Act::CloseDb(i) => {
                self.dbs.remove(i);
                self.dirty = true;
            }
            Act::CloseCluster(name) => {
                self.dbs.retain(|d| d.cluster.as_deref() != Some(name.as_str()));
                self.dirty = true;
            }
            Act::Insert(i, insert) => {
                // The text is about this database, so the tab queries it.
                self.view = View::Query;
                self.tabs[self.active].db = self.dbs[i].name.clone();
                self.insert = Some(insert);
                self.dirty = true;
            }
            Act::Run(i, csl) => {
                self.view = View::Query;
                self.tabs[self.active].db = self.dbs[i].name.clone();
                self.insert = Some(Insert::Statement(csl));
                self.run_inserted = true;
            }
            Act::Maintain(i, command) => {
                self.view = View::Query;
                self.tabs[self.active].db = self.dbs[i].name.clone();
                self.execute(command.to_string(), ctx);
            }
            Act::NewTab(i, text) => self.new_tab(text, self.dbs[i].name.clone()),
            Act::Copy(text) => ctx.copy_text(text),
            Act::ToggleReadOnly(i) => {
                self.dbs[i].read_only = !self.dbs[i].read_only;
                self.dirty = true;
            }
            Act::Reveal(path) => {
                let program = if cfg!(target_os = "windows") { "explorer" } else if cfg!(target_os = "macos") { "open" } else { "xdg-open" };
                if std::process::Command::new(program).arg(&path).spawn().is_err() {
                    self.notice = Some(format!("Could not open {}", path.display()));
                }
            }
            Act::Snippet(i, name) => {
                self.tabs[self.active].db = self.dbs[i].name.clone();
                if let Some((name, text)) = snippets::TEMPLATES.iter().find(|p| p.0 == name) {
                    self.begin_insert(name, text);
                }
            }
            Act::OpenRecent(path) => self.open_path(PathBuf::from(path)),
            Act::ForgetRecent(path) => {
                self.recent_dbs.retain(|p| *p != path);
                self.dirty = true;
            }
            Act::Import(i) => {
                self.tabs[self.active].db = self.dbs[i].name.clone();
                self.browser = Some(browser::Browser::new(None, browser::Mode::Import));
            }
            Act::Column(i, table, column) => {
                // A column alone cannot run, so it arrives with its table
                // unless the statement being written already reads it.
                self.view = View::Query;
                self.tabs[self.active].db = self.dbs[i].name.clone();
                let statement = kql::statement_at(&self.tabs[self.active].text, self.cursor);
                let reads_table = statement.split(|c: char| !(c.is_alphanumeric() || c == '_')).any(|w| w == table);
                // Next to another column it needs a comma.
                let before: String = self.tabs[self.active].text.chars().take(self.cursor).collect();
                let after_name = before.trim_end().ends_with(|c: char| c.is_alphanumeric() || matches!(c, '_' | ')' | ']' | '"' | '\''));
                let last_word_is_operator = before.split_whitespace().last().is_some_and(|w| matches!(w, "project" | "by" | "where" | "extend" | "distinct" | "on" | "and" | "or" | "summarize" | "order" | "sort" | "top" | "project-away" | "project-keep"));
                let word = if after_name && !last_word_is_operator { format!(", {}", ident(&column)) } else { ident(&column) };
                self.insert = Some(if reads_table { Insert::AtCursor(word) } else { Insert::Statement(format!("{}\n| project {}", ident(&table), ident(&column))) });
            }
        }
    }

    // ---------- the icon rail ----------

    fn rail(&mut self, ui: &mut egui::Ui) {
        let t = &self.theme;
        ui.add_space(10.0);
        let (mark, mark_resp) = ui.allocate_exact_size(vec2(ui.available_width(), 30.0), Sense::click());
        let about = mark_resp.on_hover_text("About gokql-ui").clicked();
        let badge = Rect::from_center_size(mark.center(), vec2(42.0, 26.0));
        ui.painter().rect_filled(badge, 7.0, t.accent);
        ui.painter().text(badge.center() - vec2(0.0, 1.0), Align2::CENTER_CENTER, "kql", Theme::bold(15.0), Color32::WHITE);
        ui.add_space(14.0);
        for (view, icon, label) in [(View::Query, Icon::Query, "Query"), (View::Reports, Icon::Report, "Reports"), (View::Snippets, Icon::Snippet, "Snippets"), (View::Settings, Icon::Settings, "Settings")] {
            if rail_item(ui, t, icon, label, self.view == view).clicked() {
                self.view = view;
            }
            ui.add_space(4.0);
        }
        if self.side_hidden && rail_item(ui, t, Icon::Sidebar, "", false).on_hover_text("Show the database panel (Ctrl+B)").clicked() {
            self.side_hidden = false;
            self.dirty = true;
        }
        let mut toggle = false;
        ui.with_layout(egui::Layout::bottom_up(egui::Align::Center), |ui| {
            ui.add_space(8.0);
            if rail_item(ui, t, Icon::Help, "", false).on_hover_text("Keyboard shortcuts").clicked() {
                self.help = !self.help;
            }
            toggle = rail_item(ui, t, Icon::Sun, "", false).on_hover_text("Light or dark").clicked();
        });
        if about {
            self.about = true;
        }
        if toggle {
            self.theme = Theme::new(!self.theme.dark);
            self.theme.apply(ui.ctx());
            self.settings.theme = if self.theme.dark { "dark" } else { "light" }.into();
            self.dirty = true;
        }
    }

    // ---------- the database panel ----------

    fn sidebar(&mut self, ui: &mut egui::Ui) {
        ui.add_space(8.0);
        let (ink2, hover, error) = (self.theme.ink2, self.theme.hover, self.theme.error);
        let mut acts: Vec<Act> = vec![];
        ui.horizontal(|ui| {
            ui.label(RichText::new("DATABASES").font(Theme::bold(11.0)).color(ink2));
            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                if icons::button(ui, Icon::Sidebar, "Hide this panel (Ctrl+B)", ink2, hover).clicked() {
                    self.side_hidden = true;
                    self.dirty = true;
                }
                if icons::button(ui, Icon::Plus, "Open a database directory or a gokql.yaml file", ink2, hover).clicked() {
                    let start = self.current_db().and_then(|d| d.path.parent().map(|p| p.to_path_buf()));
                    self.browser = Some(browser::Browser::new(start.as_deref(), browser::Mode::Open));
                    self.add_error = None;
                }
                if icons::button(ui, Icon::Refresh, "Reload the schema", ink2, hover).clicked() {
                    acts.push(Act::Refresh);
                }
            });
        });
        if let Some(e) = &self.add_error {
            ui.colored_label(error, e);
        }
        ui.add(egui::TextEdit::singleline(&mut self.filter).hint_text("Search tables and columns").margin(egui::Margin::symmetric(8, 5)).desired_width(f32::INFINITY));
        ui.add_space(2.0);

        let needle = self.filter.to_lowercase();
        let current = self.tabs[self.active].db.clone();
        let recent_height = if self.recent_dbs.is_empty() { 0.0 } else { 150.0 };
        let t = &self.theme;
        let collapsed = &mut self.collapsed;
        egui::ScrollArea::vertical().id_salt("tree").auto_shrink([false, false]).max_height((ui.available_height() - recent_height).max(80.0)).show(ui, |ui| {
            ui.spacing_mut().item_spacing.y = 1.0;
            if self.dbs.is_empty() {
                ui.add_space(6.0);
                ui.label(RichText::new("No database is open. Use + to open a database directory or a gokql.yaml file.").color(ink2));
            }
            let mut last_cluster: Option<String> = None;
            for (di, db) in self.dbs.iter_mut().enumerate() {
                // Cluster heading, once per cluster
                if db.cluster != last_cluster {
                    last_cluster = db.cluster.clone();
                    if let Some(c) = &db.cluster {
                        let open = !collapsed.contains(c);
                        let row = tree_row(ui, t, 0.0, Some(Icon::Chevron(open)), Icon::Cluster, c, "cluster", false, true);
                        if row.clicked() && !collapsed.remove(c) {
                            collapsed.insert(c.clone());
                        }
                        row.context_menu(|ui| {
                            if ui.button("Refresh").clicked() {
                                acts.push(Act::Refresh);
                                ui.close();
                            }
                            if ui.button("Close cluster").clicked() {
                                acts.push(Act::CloseCluster(c.clone()));
                                ui.close();
                            }
                        });
                    }
                }
                if db.cluster.as_ref().is_some_and(|c| collapsed.contains(c)) {
                    continue;
                }
                let base = if db.cluster.is_some() { 16.0 } else { 0.0 };
                let row = tree_row(ui, t, base, Some(Icon::Chevron(db.open)), Icon::Database, &db.name, if db.read_only { "read-only" } else { "" }, db.name == current, true);
                if row.clicked() {
                    if db.name == current {
                        db.open = !db.open;
                    }
                    acts.push(Act::Select(di));
                }
                row.context_menu(|ui| {
                    let mut item = |ui: &mut egui::Ui, label: &str, act: Act| {
                        if ui.button(label).clicked() {
                            acts.push(act);
                            ui.close();
                        }
                    };
                    item(ui, "Use for this query tab", Act::Select(di));
                    item(ui, "New query tab", Act::NewTab(di, String::new()));
                    item(ui, "Show tables", Act::Run(di, ".show tables".into()));
                    item(ui, "Show functions", Act::Run(di, ".show functions".into()));
                    if let Ok(schema) = &db.schema {
                        item(ui, "Export schema script", Act::NewTab(di, schema_script(schema)));
                    }
                    if !db.read_only {
                        item(ui, "Import a file…", Act::Import(di));
                    }
                    if !db.read_only {
                        ui.separator();
                        item(ui, "Compact", Act::Maintain(di, ".compact database"));
                        item(ui, "Remove superseded files…", Act::Maintain(di, ".gc database"));
                    }
                    ui.separator();
                    if db.cluster.is_none() {
                        item(ui, if db.read_only { "Allow changes" } else { "Open read-only" }, Act::ToggleReadOnly(di));
                    }
                    item(ui, "Refresh", Act::Refresh);
                    item(ui, "Show in the file manager", Act::Reveal(db.path.clone()));
                    item(ui, "Copy path", Act::Copy(db.path.display().to_string()));
                    if db.cluster.is_none() {
                        item(ui, "Close database", Act::CloseDb(di));
                    }
                });
                row.on_hover_text(db.path.display().to_string());
                if !db.open {
                    continue;
                }
                let schema = match &db.schema {
                    Ok(schema) => schema,
                    Err(e) => {
                        ui.colored_label(error, e);
                        continue;
                    }
                };

                // Functions
                let folder = tree_row(ui, t, base + 16.0, Some(Icon::Chevron(db.functions_open)), Icon::Folder, "Functions", &schema.functions.len().to_string(), false, false);
                if folder.clicked() {
                    db.functions_open = !db.functions_open;
                }
                let writable = !db.read_only;
                folder.context_menu(|ui| {
                    if ui.add_enabled(writable, egui::Button::new("Create a function…")).clicked() {
                        acts.push(Act::Snippet(di, "Store a function"));
                        ui.close();
                    }
                    if ui.button("Show functions").clicked() {
                        acts.push(Act::Run(di, ".show functions".into()));
                        ui.close();
                    }
                    if ui.button("Refresh").clicked() {
                        acts.push(Act::Refresh);
                        ui.close();
                    }
                });
                if db.functions_open || !needle.is_empty() {
                    for f in schema.functions.iter().filter(|f| needle.is_empty() || f.name.to_lowercase().contains(&needle)) {
                        let call = format!("{}()", ident(&f.name));
                        let row = tree_row(ui, t, base + 48.0, None, Icon::Function, &format!("{}{}", f.name, f.parameters), "", false, false);
                        if row.double_clicked() {
                            acts.push(Act::Insert(di, Insert::AtCursor(call.clone())));
                        }
                        row.context_menu(|ui| {
                            let mut item = |ui: &mut egui::Ui, label: &str, act: Act| {
                                if ui.button(label).clicked() {
                                    acts.push(act);
                                    ui.close();
                                }
                            };
                            if f.parameters.trim() == "()" {
                                item(ui, "Run, top 100", Act::Run(di, format!("{call}\n| take 100")));
                            }
                            item(ui, "Insert call", Act::Insert(di, Insert::AtCursor(call.clone())));
                            item(ui, "Show definition", Act::NewTab(di, f.script()));
                            item(ui, "Copy name", Act::Copy(f.name.clone()));
                            ui.separator();
                            item(ui, "Drop function…", Act::NewTab(di, format!("// Run this to remove the function.\n.drop function {}", ident(&f.name))));
                        });
                        row.on_hover_text(if f.doc.is_empty() { "Double-click to insert a call; right-click for more".to_string() } else { f.doc.clone() });
                    }
                }
                // Tables
                let folder = tree_row(ui, t, base + 16.0, Some(Icon::Chevron(db.tables_open)), Icon::Folder, "Tables", &schema.tables.len().to_string(), false, false);
                if folder.clicked() {
                    db.tables_open = !db.tables_open;
                }
                let writable = !db.read_only;
                folder.context_menu(|ui| {
                    if ui.add_enabled(writable, egui::Button::new("Create a table…")).clicked() {
                        acts.push(Act::Snippet(di, "Create a table with rows"));
                        ui.close();
                    }
                    if ui.add_enabled(writable, egui::Button::new("Import a file…")).clicked() {
                        acts.push(Act::Import(di));
                        ui.close();
                    }
                    if ui.button("Show tables").clicked() {
                        acts.push(Act::Run(di, ".show tables".into()));
                        ui.close();
                    }
                    if ui.button("Refresh").clicked() {
                        acts.push(Act::Refresh);
                        ui.close();
                    }
                });
                if schema.tables.is_empty() && db.tables_open && !db.read_only {
                    ui.horizontal(|ui| {
                        ui.add_space(base + 40.0);
                        if ui.small_button("Import a file…").clicked() {
                            acts.push(Act::Import(di));
                        }
                        if ui.small_button("Create a table").clicked() {
                            acts.push(Act::Insert(di, Insert::Statement(".set-or-append NewTable <| datatable(Name:string, Value:long)\n[\n    \"first\", 1,\n    \"second\", 2\n]".into())));
                        }
                    });
                }
                if db.tables_open || !needle.is_empty() {
                    for table in &schema.tables {
                        let table_hit = table.name.to_lowercase().contains(&needle);
                        let cols: Vec<_> = table.columns.iter().filter(|c| needle.is_empty() || table_hit || c.name.to_lowercase().contains(&needle)).collect();
                        if !needle.is_empty() && cols.is_empty() {
                            continue;
                        }
                        let is_open = db.open_tables.contains(&table.name) || (!needle.is_empty() && !table_hit);
                        let row = tree_row(ui, t, base + 32.0, Some(Icon::Chevron(is_open)), Icon::Table, &table.name, &group(table.rows), false, false);
                        if row.double_clicked() {
                            acts.push(Act::Insert(di, Insert::Statement(format!("{}\n| ", ident(&table.name)))));
                        } else if row.clicked() && !db.open_tables.remove(&table.name) {
                            db.open_tables.insert(table.name.clone());
                        }
                        let name = ident(&table.name);
                        row.context_menu(|ui| {
                            let mut item = |ui: &mut egui::Ui, label: &str, act: Act| {
                                if ui.button(label).clicked() {
                                    acts.push(act);
                                    ui.close();
                                }
                            };
                            item(ui, "Query top 100", Act::Run(di, format!("{name}\n| take 100")));
                            item(ui, "Count rows", Act::Run(di, format!("{name}\n| count")));
                            item(ui, "Get schema", Act::Run(di, format!("{name}\n| getschema")));
                            ui.separator();
                            item(ui, "Insert name", Act::Insert(di, Insert::AtCursor(name.clone())));
                            item(ui, "Copy name", Act::Copy(table.name.clone()));
                            item(ui, "Create script", Act::NewTab(di, table_script(table)));
                            ui.separator();
                            item(ui, "Drop table…", Act::NewTab(di, format!("// Run this to remove the table and its data.\n.drop table {name}")));
                        });
                        row.on_hover_text("Double-click to start a query on this table; right-click for more");
                        if is_open {
                            for c in cols {
                                let row = column_row(ui, t, base + 32.0, &c.name, &c.kind);
                                if row.double_clicked() {
                                    acts.push(Act::Column(di, table.name.clone(), c.name.clone()));
                                }
                                let col = ident(&c.name);
                                row.context_menu(|ui| {
                                    let mut item = |ui: &mut egui::Ui, label: &str, act: Act| {
                                        if ui.button(label).clicked() {
                                            acts.push(act);
                                            ui.close();
                                        }
                                    };
                                    item(ui, "Insert column name", Act::Insert(di, Insert::AtCursor(col.clone())));
                                    item(ui, "Query this column", Act::Column(di, table.name.clone(), c.name.clone()));
                                    item(ui, "Distinct values", Act::Run(di, format!("{name}\n| summarize Count = count() by {col}\n| order by Count desc\n| take 100")));
                                    item(ui, "Copy name", Act::Copy(c.name.clone()));
                                });
                                row.on_hover_text("Double-click to query this column; right-click for more");
                            }
                        }
                    }
                }

            }
        });
        for act in acts {
            self.apply(act, ui.ctx());
        }

        if !self.recent_dbs.is_empty() {
            ui.separator();
            ui.label(RichText::new("RECENT").font(Theme::bold(11.0)).color(ink2));
            let mut act = None;
            egui::ScrollArea::vertical().id_salt("recent").auto_shrink([false, false]).show(ui, |ui| {
                ui.spacing_mut().item_spacing.y = 1.0;
                for path in &self.recent_dbs {
                    let p = std::path::Path::new(path);
                    let config = path.ends_with(".yaml") || path.ends_with(".yml");
                    // A gokql.yaml is known by the directory it sits in.
                    let label = if config { p.parent().map(dir_name).unwrap_or_default() } else { dir_name(p) };
                    let open = self.dbs.iter().any(|d| d.path == p || d.source.as_deref() == Some(p));
                    let row = tree_row(ui, &self.theme, 0.0, None, if config { Icon::Cluster } else { Icon::Database }, &label, if open { "open" } else { "" }, false, false);
                    if row.clicked() {
                        act = Some(Act::OpenRecent(path.clone()));
                    }
                    row.context_menu(|ui| {
                        if ui.button("Open").clicked() {
                            act = Some(Act::OpenRecent(path.clone()));
                            ui.close();
                        }
                        if ui.button("Copy path").clicked() {
                            act = Some(Act::Copy(path.clone()));
                            ui.close();
                        }
                        if ui.button("Remove from this list").clicked() {
                            act = Some(Act::ForgetRecent(path.clone()));
                            ui.close();
                        }
                    });
                    row.on_hover_text(path);
                }
            });
            if let Some(act) = act {
                self.apply(act, ui.ctx());
            }
        }
    }

    // ---------- tabs, toolbar and editor ----------

    fn tab_strip(&mut self, ui: &mut egui::Ui) {
        let t = &self.theme;
        let full = ui.max_rect();
        ui.painter().hline(full.x_range(), full.bottom() - 0.5, Stroke::new(1.0, t.line));
        let mut add = false;
        let mut tab_act: Option<(usize, &str)> = None;
        ui.horizontal(|ui| {
            ui.spacing_mut().item_spacing.x = 0.0;
            let mut close = None;
            for i in 0..self.tabs.len() {
                let on = i == self.active;
                let font = if on { Theme::bold(13.0) } else { FontId::proportional(13.0) };
                let width = ui.painter().layout_no_wrap(self.tabs[i].name.clone(), font.clone(), t.ink).size().x + 64.0;
                let (rect, resp) = ui.allocate_exact_size(vec2(width, 36.0), Sense::click());
                if on {
                    ui.painter().rect_filled(rect, 0.0, t.surface);
                    ui.painter().hline(rect.x_range(), rect.top() + 1.0, Stroke::new(2.0, t.accent));
                } else if resp.hovered() {
                    ui.painter().rect_filled(rect, 0.0, t.hover);
                }
                ui.painter().vline(rect.right(), rect.y_range(), Stroke::new(1.0, t.line));
                icons::paint(ui.painter(), Rect::from_center_size(pos2(rect.left() + 18.0, rect.center().y), vec2(16.0, 16.0)), Icon::Query, 11.0, if on { t.accent } else { t.ink3 });
                ui.painter().text(pos2(rect.left() + 32.0, rect.center().y), Align2::LEFT_CENTER, &self.tabs[i].name, font, if on { t.ink } else { t.ink2 });
                let x = Rect::from_center_size(pos2(rect.right() - 16.0, rect.center().y), vec2(18.0, 18.0));
                let x_resp = ui.interact(x, ui.id().with(("close", i)), Sense::click());
                if x_resp.hovered() {
                    ui.painter().rect_filled(x, 4.0, t.select);
                }
                if on || resp.hovered() || x_resp.hovered() {
                    icons::paint(ui.painter(), x, Icon::Close, 8.0, t.ink2);
                }
                resp.context_menu(|ui| {
                    let pick = |ui: &mut egui::Ui, label: &str| -> bool {
                        let hit = ui.button(label).clicked();
                        if hit {
                            ui.close();
                        }
                        hit
                    };
                    if pick(ui, "Rename…") {
                        self.rename = Some((i, self.tabs[i].name.clone()));
                    }
                    if pick(ui, "Duplicate") {
                        tab_act = Some((i, "duplicate"));
                    }
                    if pick(ui, "Save to a file") {
                        tab_act = Some((i, "save"));
                    }
                    if pick(ui, "Open a query file…") {
                        tab_act = Some((i, "open"));
                    }
                    ui.separator();
                    if pick(ui, "Close") {
                        tab_act = Some((i, "close"));
                    }
                    if pick(ui, "Close the others") {
                        tab_act = Some((i, "others"));
                    }
                });
                if x_resp.clicked() {
                    close = Some(i);
                } else if resp.double_clicked() {
                    self.rename = Some((i, self.tabs[i].name.clone()));
                } else if resp.clicked() {
                    self.active = i;
                    self.dirty = true;
                }
            }
            ui.add_space(6.0);
            if icons::button(ui, Icon::Plus, "New query", t.ink2, t.hover).clicked() {
                add = true;
            }
            if let Some(i) = close {
                if self.tabs.len() == 1 {
                    self.tabs[0].text.clear();
                } else {
                    self.tabs.remove(i);
                    if self.active >= i && self.active > 0 {
                        self.active -= 1;
                    }
                }
                self.dirty = true;
            }
        });
        if add {
            self.new_tab(String::new(), self.tabs[self.active].db.clone());
        }
        match tab_act {
            Some((i, "duplicate")) => {
                let copy = self.tabs[i].clone();
                self.new_tab(copy.text, copy.db);
                let last = self.tabs.len() - 1;
                self.tabs[last].name = format!("{} copy", copy.name);
            }
            Some((i, "save")) => {
                let home = std::env::var_os("HOME").or_else(|| std::env::var_os("USERPROFILE")).map(PathBuf::from).unwrap_or_default();
                let chosen = PathBuf::from(self.settings.export_dir.trim());
                let dir = if !self.settings.export_dir.trim().is_empty() && chosen.is_dir() { chosen } else if home.join("Downloads").is_dir() { home.join("Downloads") } else { home };
                let safe: String = self.tabs[i].name.chars().map(|c| if c.is_alphanumeric() || c == '-' || c == '_' { c } else { '_' }).collect();
                let mut path = dir.join(format!("{safe}.kql"));
                let mut n = 2;
                while path.exists() {
                    path = dir.join(format!("{safe}-{n}.kql"));
                    n += 1;
                }
                self.notice = Some(match std::fs::write(&path, &self.tabs[i].text) {
                    Ok(()) => format!("Saved {}", path.display()),
                    Err(e) => format!("Could not save {}: {e}", path.display()),
                });
            }
            Some((_, "open")) => self.browser = Some(browser::Browser::new(None, browser::Mode::Query)),
            Some((i, "close")) => {
                if self.tabs.len() == 1 {
                    self.tabs[0].text.clear();
                } else {
                    self.tabs.remove(i);
                    self.active = self.active.min(self.tabs.len() - 1);
                }
                self.dirty = true;
            }
            Some((i, "others")) => {
                let keep = self.tabs[i].clone();
                self.tabs = vec![keep];
                self.active = 0;
                self.dirty = true;
            }
            _ => {}
        }
    }

    fn toolbar(&mut self, ui: &mut egui::Ui, run_key: bool) {
        ui.horizontal(|ui| {
            let running = self.pending.is_some();
            let (rect, resp) = ui.allocate_exact_size(vec2(74.0, 28.0), if running { Sense::hover() } else { Sense::click() });
            let fill = if running { self.theme.ink3 } else if resp.hovered() { self.theme.accent.gamma_multiply(0.88) } else { self.theme.accent };
            ui.painter().rect_filled(rect, 6.0, fill);
            icons::paint(ui.painter(), Rect::from_center_size(pos2(rect.left() + 20.0, rect.center().y), vec2(14.0, 14.0)), Icon::Play, 10.0, Color32::WHITE);
            ui.painter().text(pos2(rect.left() + 34.0, rect.center().y - 0.5), Align2::LEFT_CENTER, "Run", Theme::bold(13.5), Color32::WHITE);
            if resp.on_hover_text("Run the selection, or the statement at the cursor (Ctrl+Enter)").clicked() || run_key {
                self.run_current(ui.ctx());
            }

            let names: Vec<String> = self.dbs.iter().map(|d| d.name.clone()).collect();
            let current = &mut self.tabs[self.active].db;
            egui::ComboBox::from_id_salt("db").selected_text(if current.is_empty() { "No database".to_string() } else { current.clone() }).width(150.0).show_ui(ui, |ui| {
                for n in names {
                    ui.selectable_value(current, n.clone(), n);
                }
            });

            let (ink2, hover) = (self.theme.ink2, self.theme.hover);
            if icons::button(ui, Icon::Copy, "Copy the query", ink2, hover).clicked() {
                ui.ctx().copy_text(self.tabs[self.active].text.clone());
                self.notice = Some("Query copied.".into());
            }
            if icons::button(ui, Icon::History, "Queries you have run (show or hide the panel)", ink2, hover).clicked() {
                self.history_open = !self.history_open;
            }
            if icons::button(ui, Icon::Snippet, "Insert a snippet (Ctrl+K)", ink2, hover).clicked() {
                self.palette = Some(String::new());
            }
            if icons::button(ui, Icon::Report, "Save the statement at the cursor as a report", ink2, hover).clicked() {
                let query = kql::statement_at(&self.tabs[self.active].text, self.cursor);
                self.reports.form = Some(reports::Form { query, ..Default::default() });
                self.view = View::Reports;
            }

            if running {
                ui.spinner();
                ui.label(RichText::new("Running…").color(ink2));
                if ui.button("Cancel").clicked() {
                    if let Some(r) = &self.running {
                        r.cancel();
                    }
                }
            } else if let Some(n) = &self.notice {
                ui.label(RichText::new(n).color(ink2));
            }
        });
    }

    /// The queries that have been run, newest first, in a panel at the right.
    fn history_panel(&mut self, ui: &mut egui::Ui) {
        let (ink2, ink3, hover, line) = (self.theme.ink2, self.theme.ink3, self.theme.hover, self.theme.line);
        let mut act: Option<(usize, &str)> = None;
        ui.horizontal(|ui| {
            ui.label(RichText::new("HISTORY").size(11.5).strong().color(ink2));
            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                if icons::button(ui, Icon::Close, "Hide this panel", ink2, hover).clicked() {
                    self.history_open = false;
                }
            });
        });
        ui.add(egui::TextEdit::singleline(&mut self.history_filter).hint_text("Search what you have run").desired_width(f32::INFINITY));
        ui.add_space(4.0);
        let needle = self.history_filter.to_lowercase();
        let shown: Vec<usize> = (0..self.recent.len()).filter(|&i| needle.is_empty() || self.recent[i].to_lowercase().contains(&needle)).collect();
        if self.recent.is_empty() {
            ui.label(RichText::new("Queries appear here as you run them.").color(ink2));
        } else if shown.is_empty() {
            ui.label(RichText::new("Nothing matches.").color(ink2));
        }
        egui::Panel::bottom("history-foot").frame(egui::Frame::NONE).show_separator_line(false).show(ui, |ui| {
            ui.add_space(4.0);
            ui.label(RichText::new("Click to put one in the editor. Right-click for more.").size(12.0).color(ink3));
        });
        egui::ScrollArea::vertical().id_salt("history").auto_shrink([false, false]).show(ui, |ui| {
            for i in shown {
                let q = &self.recent[i];
                let lines: Vec<&str> = q.lines().filter(|l| !l.trim().is_empty()).collect();
                let mut text = lines.iter().take(4).cloned().collect::<Vec<_>>().join("\n");
                if lines.len() > 4 {
                    text.push_str("\n…");
                }
                let resp = egui::Frame::NONE.inner_margin(egui::Margin::symmetric(8, 6)).corner_radius(6.0).stroke(egui::Stroke::new(1.0, line)).show(ui, |ui| {
                    ui.set_width(ui.available_width());
                    ui.spacing_mut().item_spacing.y = 1.0;
                    for line in text.lines() {
                        ui.add(egui::Label::new(RichText::new(line).font(Theme::mono(12.0))).truncate().selectable(false));
                    }
                }).response.interact(egui::Sense::click());
                if resp.hovered() {
                    ui.painter().rect_filled(resp.rect, 6.0, hover.gamma_multiply(0.35));
                }
                let resp = resp.on_hover_text(q);
                if resp.clicked() {
                    act = Some((i, "insert"));
                }
                resp.context_menu(|ui| {
                    for (label, what) in [("Put it in the editor", "insert"), ("Open in a new tab", "tab"), ("Run it again", "run"), ("Copy", "copy"), ("Remove from history", "remove")] {
                        if ui.button(label).clicked() {
                            act = Some((i, what));
                            ui.close();
                        }
                    }
                });
                ui.add_space(4.0);
            }
        });
        match act {
            Some((i, "insert")) => self.insert = Some(Insert::Statement(self.recent[i].clone())),
            Some((i, "tab")) => self.new_tab(self.recent[i].clone(), self.tabs[self.active].db.clone()),
            Some((i, "run")) => {
                let csl = self.recent[i].clone();
                self.execute(csl, ui.ctx());
            }
            Some((i, "copy")) => ui.ctx().copy_text(self.recent[i].clone()),
            Some((i, "remove")) => {
                self.recent.remove(i);
                self.dirty = true;
            }
            _ => {}
        }
    }

    fn export(&self, format: grid::Format) -> String {
        match self.result.as_ref().and_then(|r| r.tables.get(self.table_index)) {
            Some(t) => grid::save(t, &self.order, &t.name, &self.settings.export_dir, format),
            None => "There is no result to save.".into(),
        }
    }

    /// Table, column and function names of the current tab's database.
    fn refresh_names(&mut self) {
        let db = self.tabs[self.active].db.clone();
        if self.names.0 == db && self.names.1 == self.schema_gen + self.dbs.len() as u64 {
            return;
        }
        let (mut tables, mut functions) = (vec![], vec![]);
        if let Some(schema) = self.dbs.iter().find(|d| d.name == db).and_then(|d| d.schema.as_ref().ok()) {
            tables = schema.tables.iter().map(|t| (t.name.clone(), t.columns.iter().map(|c| c.name.clone()).collect())).collect();
            functions = schema.functions.iter().map(|f| f.name.clone()).collect();
        }
        self.names = (db, self.schema_gen + self.dbs.len() as u64, tables, functions);
    }

    fn editor(&mut self, ui: &mut egui::Ui) {
        enum Do {
            Run,
            Report,
            SaveSnippet,
            Palette,
        }
        self.refresh_names();
        let theme = &self.theme;
        let font = Theme::mono(self.settings.editor_font);
        // The colouring is redone only when the text, size or theme changes.
        let cache = &mut self.highlight_cache;
        let dark = theme.dark;
        let mut layouter = |ui: &egui::Ui, buf: &dyn egui::TextBuffer, _wrap: f32| {
            let key = (buf.as_str().len(), font.size.to_bits(), dark);
            let fresh = match cache {
                Some((k, text, _)) => *k != key || text != buf.as_str(),
                None => true,
            };
            if fresh {
                let mut job = kql::highlight(buf.as_str(), font.clone(), &theme.code);
                job.wrap.max_width = f32::INFINITY;
                *cache = Some((key, buf.as_str().to_string(), job));
            }
            let job = cache.as_ref().map(|c| c.2.clone()).unwrap_or_default();
            ui.fonts_mut(|f| f.layout_job(job))
        };

        // Keys the editor must not see: comment toggle, and the keys that
        // work the completion list while it is open.
        let toggle_comment = ui.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, egui::Key::Slash));
        let mut accept = false;
        if let Some((_, items, picked)) = &mut self.complete {
            ui.input_mut(|i| {
                if i.consume_key(egui::Modifiers::NONE, egui::Key::ArrowDown) {
                    *picked = (*picked + 1) % items.len();
                }
                if i.consume_key(egui::Modifiers::NONE, egui::Key::ArrowUp) {
                    *picked = (*picked + items.len() - 1) % items.len();
                }
                accept = i.consume_key(egui::Modifiers::NONE, egui::Key::Tab) || i.consume_key(egui::Modifiers::NONE, egui::Key::Enter);
            });
            if ui.input_mut(|i| i.consume_key(egui::Modifiers::NONE, egui::Key::Escape)) {
                self.complete = None;
            }
        }

        let insert = self.insert.take();
        let text = &mut self.tabs[self.active].text;
        let before = text.len();
        let mut inserted: Option<String> = None;
        let mut todo: Option<Do> = None;
        egui::ScrollArea::both().id_salt("editor-scroll").auto_shrink([false, false]).show(ui, |ui| {
            ui.horizontal_top(|ui| {
                ui.spacing_mut().item_spacing.x = 12.0;
                let lines = text.split('\n').count().max(1);
                let width = lines.to_string().len().max(2);
                let numbers: String = (1..=lines).map(|n| format!("{n:>width$}")).collect::<Vec<_>>().join("\n");
                ui.add(egui::Label::new(RichText::new(numbers).font(font.clone()).color(theme.ink3)).selectable(false));
                let out = egui::TextEdit::multiline(text)
                    .id_salt("editor")
                    .frame(egui::Frame::NONE)
                    .margin(egui::Margin::ZERO)
                    .code_editor()
                    .desired_width(f32::INFINITY)
                    .desired_rows(6)
                    .hint_text(RichText::new("Write KQL here. Ctrl+Enter runs the statement at the cursor.").font(font.clone()))
                    .layouter(&mut layouter)
                    .show(ui);
                let id = out.response.id;
                let moved = out.cursor_range.is_some_and(|r| Into::<usize>::into(r.primary.index) != self.cursor);
                if let Some(range) = out.cursor_range {
                    self.cursor = range.primary.index.into();
                    self.selection = Some((range.primary.index.into(), range.secondary.index.into()));
                }
                let set_cursor = |ctx: &egui::Context, a: usize, b: usize| {
                    if let Some(mut state) = egui::TextEdit::load_state(ctx, id) {
                        state.cursor.set_char_range(Some(egui::text::CCursorRange::two(egui::text::CCursor::new(b), egui::text::CCursor::new(a))));
                        egui::TextEdit::store_state(ctx, id, state);
                    }
                };
                // A right-click would drop the selection before the menu can
                // act on it, so it is put back.
                let right = ui.input(|i| i.pointer.secondary_down() || i.pointer.secondary_released() || i.pointer.secondary_pressed());
                let now_selected = self.selection.is_some_and(|(a, b)| a != b);
                if right && out.response.hovered() {
                    if let (false, Some((a, b))) = (now_selected, self.kept_selection) {
                        self.selection = Some((a, b));
                        self.cursor = a;
                        set_cursor(ui.ctx(), a, b);
                    }
                } else if !right && !out.response.context_menu_opened() {
                    self.kept_selection = self.selection.filter(|(a, b)| a != b);
                }

                // Completion: refreshed as the text changes, closed when the
                // cursor moves for any other reason.
                if out.response.changed() {
                    let head: String = text.chars().take(self.cursor).collect();
                    let (n, items) = kql::completions(&head, &self.names.2, &self.names.3);
                    self.complete = if items.is_empty() { None } else { Some((n, items, 0)) };
                } else if moved || out.response.clicked_elsewhere() {
                    self.complete = None;
                }
                let mut clicked_item = None;
                if let (Some((_, items, picked)), Some(range)) = (&self.complete, out.cursor_range) {
                    let at = out.galley_pos + out.galley.pos_from_cursor(range.primary).left_bottom().to_vec2() + vec2(0.0, 2.0);
                    egui::Area::new(ui.id().with("complete")).order(egui::Order::Foreground).fixed_pos(at).show(ui.ctx(), |ui| {
                        egui::Frame::popup(ui.style()).inner_margin(4).show(ui, |ui| {
                            ui.spacing_mut().item_spacing.y = 0.0;
                            for (i, item) in items.iter().enumerate() {
                                let label = RichText::new(item).font(Theme::mono(12.5)).color(theme.ink);
                                let resp = ui.add(egui::Button::new(label).frame(false).fill(if i == *picked { theme.select } else { Color32::TRANSPARENT }).min_size(vec2(200.0, 22.0)));
                                if resp.clicked() {
                                    clicked_item = Some(i);
                                }
                            }
                        });
                    });
                }
                if accept || clicked_item.is_some() {
                    if let Some((n, items, picked)) = self.complete.take() {
                        let word = &items[clicked_item.unwrap_or(picked)];
                        let start = self.cursor.saturating_sub(n);
                        let byte = |c: usize| text.char_indices().nth(c).map(|(i, _)| i).unwrap_or(text.len());
                        let (a, b) = (byte(start), byte(self.cursor));
                        text.replace_range(a..b, word);
                        self.cursor = start + word.chars().count();
                        self.selection = None;
                        set_cursor(ui.ctx(), self.cursor, self.cursor);
                        out.response.request_focus();
                    }
                }

                if toggle_comment {
                    let (a, b) = self.selection.unwrap_or((self.cursor, self.cursor));
                    let (new_text, na, nb) = kql::toggle_comment(text, a, b);
                    *text = new_text;
                    self.cursor = na;
                    self.selection = Some((na, nb));
                    set_cursor(ui.ctx(), na, nb);
                }

                // The statement the cursor is in, which is what Run will run,
                // is tinted as a block.
                if has_focus_or_text(text) {
                    if let Some((a, b)) = kql::statement_range(text, self.cursor) {
                        let top = out.galley.pos_from_cursor(egui::text::CCursor::new(a)).top();
                        let bottom = out.galley.pos_from_cursor(egui::text::CCursor::new(b)).bottom();
                        let left = out.galley_pos.x - 6.0;
                        let right = ui.clip_rect().right().max(left + 40.0);
                        let block = Rect::from_min_max(pos2(left, out.galley_pos.y + top), pos2(right, out.galley_pos.y + bottom));
                        ui.painter().rect_filled(block, 3.0, theme.accent.gamma_multiply(0.07));
                        ui.painter().vline(left - 1.0, block.y_range(), Stroke::new(2.0, theme.accent.gamma_multiply(0.55)));
                    }
                }

                // Find: every match is marked, the current one more strongly,
                // and the view moves to it when it changes.
                if let Some((needle, at)) = &self.find {
                    let matches = kql::find_all(text, needle);
                    for (i, &(a, b)) in matches.iter().enumerate().take(500) {
                        let (ra, rb) = (out.galley.pos_from_cursor(egui::text::CCursor::new(a)), out.galley.pos_from_cursor(egui::text::CCursor::new(b)));
                        if (ra.top() - rb.top()).abs() > 1.0 {
                            continue; // a match across lines is not marked
                        }
                        let rect = Rect::from_min_max(ra.left_top(), rb.right_bottom()).translate(out.galley_pos.to_vec2());
                        let current = i == (*at).min(matches.len() - 1);
                        ui.painter().rect_filled(rect, 2.0, theme.accent.gamma_multiply(if current { 0.38 } else { 0.14 }));
                        if current && self.find_jump {
                            ui.scroll_to_rect(rect.expand(40.0), None);
                        }
                    }
                    self.find_jump = false;
                }

                let has_selection = self.selection.is_some_and(|(a, b)| a != b);
                let mut comment_from_menu = false;
                out.response.context_menu(|ui| {
                    let ctx = ui.ctx().clone();
                    let item = |ui: &mut egui::Ui, label: &str, key: &str, enabled: bool| -> bool {
                        let clicked = ui.add_enabled(enabled, egui::Button::new(label).shortcut_text(key)).clicked();
                        if clicked {
                            ui.close();
                        }
                        clicked
                    };
                    if item(ui, if has_selection { "Run selection" } else { "Run statement" }, "Ctrl+Enter", true) {
                        todo = Some(Do::Run);
                    }
                    ui.separator();
                    if item(ui, "Cut", "Ctrl+X", has_selection) {
                        ctx.memory_mut(|m| m.request_focus(id));
                        ctx.send_viewport_cmd(egui::ViewportCommand::RequestCut);
                    }
                    if item(ui, "Copy", "Ctrl+C", has_selection) {
                        ctx.memory_mut(|m| m.request_focus(id));
                        ctx.send_viewport_cmd(egui::ViewportCommand::RequestCopy);
                    }
                    if item(ui, "Paste", "Ctrl+V", true) {
                        ctx.memory_mut(|m| m.request_focus(id));
                        ctx.send_viewport_cmd(egui::ViewportCommand::RequestPaste);
                    }
                    if item(ui, "Select all", "Ctrl+A", true) {
                        ctx.memory_mut(|m| m.request_focus(id));
                        set_cursor(&ctx, 0, text.chars().count());
                    }
                    ui.separator();
                    if item(ui, "Comment or uncomment", "Ctrl+/", true) {
                        comment_from_menu = true;
                    }
                    if item(ui, "Insert a snippet…", "Ctrl+K", true) {
                        todo = Some(Do::Palette);
                    }
                    if item(ui, if has_selection { "Save selection as a snippet…" } else { "Save statement as a snippet…" }, "", true) {
                        todo = Some(Do::SaveSnippet);
                    }
                    if item(ui, "Save statement as a report…", "", true) {
                        todo = Some(Do::Report);
                    }
                });
                if comment_from_menu {
                    let (a, b) = self.selection.unwrap_or((self.cursor, self.cursor));
                    let (new_text, na, nb) = kql::toggle_comment(text, a, b);
                    *text = new_text;
                    self.cursor = na;
                    self.selection = Some((na, nb));
                    set_cursor(ui.ctx(), na, nb);
                }

                if let Some(insert) = insert {
                    let (word, statement) = match insert {
                        Insert::AtCursor(w) => (w, false),
                        Insert::Statement(w) => (w, true),
                    };
                    let (new_text, cursor) = kql::insert(text, self.cursor, &word, statement);
                    *text = new_text;
                    self.cursor = cursor;
                    self.selection = None;
                    set_cursor(ui.ctx(), cursor, cursor);
                    out.response.request_focus();
                    inserted = Some(word);
                }
            });
        });
        if text.len() != before {
            self.dirty = true;
        }
        if let (true, Some(csl)) = (std::mem::take(&mut self.run_inserted), inserted) {
            self.execute(csl, ui.ctx());
        }
        let chosen = |app: &Self| -> String {
            let text = &app.tabs[app.active].text;
            match app.selection {
                Some((a, b)) if a != b => text.chars().skip(a.min(b)).take(a.abs_diff(b)).collect(),
                _ => kql::statement_at(text, app.cursor),
            }
        };
        match todo {
            Some(Do::Run) => self.run_current(ui.ctx()),
            Some(Do::Report) => {
                self.reports.form = Some(reports::Form { query: kql::statement_at(&self.tabs[self.active].text, self.cursor), ..Default::default() });
                self.view = View::Reports;
            }
            Some(Do::SaveSnippet) => {
                let text = chosen(self);
                self.snippets_view.add(&mut self.snippets, text);
                self.view = View::Snippets;
                self.dirty = true;
            }
            Some(Do::Palette) => self.palette = Some(String::new()),
            None => {}
        }
    }

    // ---------- results ----------

    fn results(&mut self, ui: &mut egui::Ui) {
        ui.set_min_size(ui.available_size());
        let t = &self.theme;
        let mut changed = false;
        let mut export_as: Option<Option<grid::Format>> = None;
        ui.horizontal(|ui| {
            ui.spacing_mut().item_spacing.x = 18.0;
            for (tab, label) in [(ResultTab::Results, "Results"), (ResultTab::Statistics, "Statistics"), (ResultTab::Chart, "Chart"), (ResultTab::Graph, "Graph")] {
                if (tab == ResultTab::Chart && self.render.is_none()) || (tab == ResultTab::Graph && !self.has_graph) {
                    continue;
                }
                if text_tab(ui, t, label, self.result_tab == tab).clicked() {
                    self.result_tab = tab;
                }
            }
            let tables = self.result.as_ref().map(|r| r.tables.len()).unwrap_or(0);
            if tables > 1 && self.result_tab == ResultTab::Results {
                let res = self.result.as_ref().unwrap();
                let before = self.table_index;
                egui::ComboBox::from_id_salt("table").selected_text(&res.tables[self.table_index].name).show_ui(ui, |ui| {
                    for (i, tb) in res.tables.iter().enumerate() {
                        ui.selectable_value(&mut self.table_index, i, format!("{} ({})", tb.name, group(tb.rows.len() as i64)));
                    }
                });
                if before != self.table_index {
                    self.sort = None;
                    changed = true;
                }
            }
            if tables > 0 {
                ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                    ui.spacing_mut().item_spacing.x = 8.0;
                    if self.result_tab == ResultTab::Results {
                        changed |= ui.add(egui::TextEdit::singleline(&mut self.row_filter).hint_text("Filter rows").margin(egui::Margin::symmetric(8, 5)).desired_width(190.0)).changed();
                    }
                    let export = icons::button(ui, Icon::Download, "Export the shown rows to a file, or copy them", self.theme.ink2, self.theme.hover);
                    egui::Popup::menu(&export).show(|ui| {
                        for format in grid::Format::ALL {
                            if ui.button(format.label()).clicked() {
                                export_as = Some(Some(format));
                                ui.close();
                            }
                        }
                        ui.separator();
                        if ui.button("Copy to the clipboard").clicked() {
                            export_as = Some(None);
                            ui.close();
                        }
                    });
                });
            }
        });
        ui.add_space(-2.0);
        ui.separator();
        if changed {
            self.reorder();
        }
        match export_as {
            Some(Some(format)) => self.notice = Some(self.export(format)),
            Some(None) => {
                if let Some(t) = self.result.as_ref().and_then(|r| r.tables.get(self.table_index)) {
                    ui.ctx().copy_text(grid::all_text(t, &self.order));
                    self.notice = Some(format!("Copied {} rows.", self.order.len()));
                }
            }
            None => {}
        }
        if self.result.is_none() {
            let suggestions = self.suggestions();
            let (ink2, ink3) = (self.theme.ink2, self.theme.ink3);
            ui.add_space(8.0);
            let mut run = None;
            if suggestions.is_empty() || !self.recent.is_empty() {
                ui.label(RichText::new("Ctrl+Enter runs the selection, or the statement at the cursor. Statements are separated by a blank line.").color(ink2));
            } else {
                ui.label(RichText::new("Try one of these on this database, or write your own above.").color(ink2));
                ui.add_space(4.0);
                for (label, query) in &suggestions {
                    ui.horizontal(|ui| {
                        if ui.button(label).on_hover_text(query).clicked() {
                            run = Some(query.clone());
                        }
                        ui.label(RichText::new(query.replace('\n', " ")).font(Theme::mono(12.0)).color(ink3));
                    });
                }
                ui.add_space(6.0);
                ui.label(RichText::new("Ctrl+Enter or F5 runs the statement the cursor is in.").color(ink3));
            }
            if let Some(q) = run {
                self.insert = Some(Insert::Statement(q));
                self.run_inserted = true;
            }
            return;
        }
        if self.result_tab == ResultTab::Graph {
            let t = &self.theme;
            if let Some(res) = self.result.as_ref().filter(|r| r.error.is_none()) {
                if let Some(table) = res.tables.first() {
                    self.graph.show(ui, t, table, &res.csl);
                }
            }
            return;
        }
        match self.result_body(ui) {
            Some(GridEvent::Sort(s)) => {
                self.sort = s;
                self.reorder();
            }
            Some(GridEvent::Cell(r, c)) => {
                if let Some(tb) = self.result.as_ref().and_then(|res| res.tables.get(self.table_index)) {
                    self.cell = Some(grid::cell_detail(tb, r, c));
                }
            }
            Some(GridEvent::Select(r, c)) => self.selected_cell = Some((r, c)),
            Some(GridEvent::Copy(text)) => {
                ui.ctx().copy_text(text);
                self.notice = Some("Copied.".into());
            }
            Some(GridEvent::Filter { row, col, keep }) => self.filter_to(row, col, keep, ui.ctx()),
            None => {}
        }
        // Ctrl+C copies the selected cell when the editor does not have the keyboard.
        if let (Some((r, c)), true) = (self.selected_cell, ui.ctx().memory(|m| m.focused().is_none())) {
            if ui.input(|i| i.events.iter().any(|e| matches!(e, egui::Event::Copy))) {
                if let Some(tb) = self.result.as_ref().and_then(|res| res.tables.get(self.table_index)) {
                    if r < tb.text.len() {
                        ui.ctx().copy_text(tb.text[r][c].clone());
                        self.notice = Some("Copied.".into());
                    }
                }
            }
        }
    }

    /// Narrows the query that produced the result to (or away from) one
    /// cell's value, and runs it.
    fn filter_to(&mut self, row: usize, col: usize, keep: bool, ctx: &egui::Context) {
        let Some(res) = &self.result else { return };
        let Some(tb) = res.tables.get(self.table_index) else { return };
        let column = ident(&tb.columns[col].name);
        let line = match (kql::literal(&tb.rows[row][col], &tb.columns[col].kind), keep) {
            (Some(lit), true) => format!("| where {column} == {lit}"),
            (Some(lit), false) => format!("| where {column} != {lit}"),
            (None, true) => format!("| where isnull({column})"),
            (None, false) => format!("| where isnotnull({column})"),
        };
        let old = res.csl.clone();
        let new = kql::with_operator(&old, &line);
        let text = &mut self.tabs[self.active].text;
        if text.contains(&old) {
            *text = text.replacen(&old, &new, 1);
        } else {
            *text = format!("{}\n\n{new}", text.trim_end());
        }
        self.dirty = true;
        self.execute(new, ctx);
    }

    /// Draws the selected result tab; returns what the grid was asked to do.
    fn result_body(&self, ui: &mut egui::Ui) -> Option<GridEvent> {
        let t = &self.theme;
        let Some(res) = &self.result else {
            ui.add_space(10.0);
            ui.label(RichText::new("Ctrl+Enter runs the selection, or the statement at the cursor. Statements are separated by a blank line.").color(t.ink2));
            return None;
        };
        if let Some(e) = &res.error {
            ui.add_space(6.0);
            ui.label(RichText::new(e).font(Theme::mono(13.0)).color(t.error));
            return None;
        }
        let table = res.tables.get(self.table_index);

        // Footer, as a strip under the grid
        egui::Panel::bottom("result-footer").frame(egui::Frame::NONE).show_separator_line(false).show(ui, |ui| {
            let rows: usize = table.map(|tb| tb.rows.len()).unwrap_or(0);
            let shown = if self.order.len() != rows && self.result_tab == ResultTab::Results { format!("{} of ", group(self.order.len() as i64)) } else { String::new() };
            ui.horizontal(|ui| {
                ui.label(RichText::new(format!("{shown}{} rows      Execution time: {}", group(rows as i64), ms(res.engine_ms))).size(12.5).color(t.ink2));
                if let Some(limit) = res.truncated {
                    ui.label(RichText::new(format!("Only the first {} rows were fetched; there are more. Narrow the query, or raise the row limit in Settings.", group(limit as i64))).size(12.5).color(t.error));
                }
            });
        });

        match self.result_tab {
            ResultTab::Chart => chart::show(ui, t, res.tables.first(), self.render.as_ref().unwrap()),
            ResultTab::Graph => {}
            ResultTab::Statistics => {
                ui.add_space(6.0);
                let cols = table.map(|tb| tb.columns.len()).unwrap_or(0);
                let rows: usize = res.tables.iter().map(|tb| tb.rows.len()).sum();
                egui::Grid::new("stats").num_columns(2).spacing([28.0, 8.0]).show(ui, |ui| {
                    for (k, v) in [
                        ("Rows returned", group(rows as i64)),
                        ("Columns", cols.to_string()),
                        ("Result tables", res.tables.len().to_string()),
                        ("Engine time", ms(res.engine_ms)),
                        ("Total time, including starting gokql", ms(res.total_ms)),
                        ("Query length", format!("{} characters", res.csl.chars().count())),
                    ] {
                        ui.label(RichText::new(k).color(t.ink2));
                        ui.label(RichText::new(v).font(Theme::mono(13.0)));
                        ui.end_row();
                    }
                });
            }
            ResultTab::Results => {
                let Some(tb) = table else { return None };
                if tb.columns.is_empty() {
                    ui.add_space(6.0);
                    ui.label(RichText::new("Done. The command returned no table.").color(t.ink2));
                    return None;
                }
                return ui.push_id((&res.csl, self.table_index), |ui| grid::show(ui, t, tb, &self.order, self.sort, self.selected_cell)).inner;
            }
        }
        None
    }

    // ---------- first run ----------

    fn welcome(&mut self, ui: &mut egui::Ui) {
        let ink2 = self.theme.ink2;
        ui.add_space(ui.available_height() * 0.14);
        ui.vertical_centered(|ui| {
            ui.set_max_width(560.0);
            ui.label(RichText::new("gokql").font(Theme::bold(26.0)));
            ui.label(RichText::new("Query the databases on this computer with KQL.").size(15.0).color(ink2));
            ui.add_space(18.0);
            if self.version.is_none() {
                egui::Frame::NONE.stroke(Stroke::new(1.0, self.theme.error)).corner_radius(8).inner_margin(12).show(ui, |ui| {
                    ui.label(RichText::new("The gokql program was not found.").font(Theme::bold(13.5)));
                    ui.label(RichText::new(format!("This window runs \"{}\" for every query. Install gokql, or set where it is.", self.gokql)).color(ink2));
                    if ui.button("Open Settings").clicked() {
                        self.view = View::Settings;
                    }
                });
                ui.add_space(12.0);
            }
            let open = egui::Button::new(RichText::new("Open a database…").font(Theme::bold(14.0)).color(Color32::WHITE)).fill(self.theme.accent).min_size(vec2(260.0, 36.0));
            if ui.add(open).on_hover_text("A database directory, or a gokql.yaml file listing several").clicked() {
                self.browser = Some(browser::Browser::new(None, browser::Mode::Open));
            }
            ui.add_space(6.0);
            if ui.add_enabled(self.version.is_some(), egui::Button::new("Create a sample database").min_size(vec2(260.0, 32.0))).on_hover_text("A small database of made-up events to try queries, charts, graphs and reports on").clicked() {
                self.create_sample();
            }
            if let Some(e) = &self.add_error {
                ui.add_space(6.0);
                ui.colored_label(self.theme.error, e);
            }
            if !self.recent_dbs.is_empty() {
                ui.add_space(18.0);
                ui.label(RichText::new("RECENT").font(Theme::bold(11.0)).color(ink2));
                let mut open = None;
                for path in self.recent_dbs.iter().take(6) {
                    if ui.add(egui::Button::new(path.as_str()).frame(false)).clicked() {
                        open = Some(path.clone());
                    }
                }
                if let Some(p) = open {
                    self.open_path(PathBuf::from(p));
                }
            }
            ui.add_space(20.0);
            ui.label(RichText::new("A database is a directory of files. Nothing here uses the network.").color(ink2));
        });
    }

    /// Writes a small demonstration database under the home directory
    /// and opens it.
    fn create_sample(&mut self) {
        let home = std::env::var_os("HOME").or_else(|| std::env::var_os("USERPROFILE")).map(PathBuf::from).unwrap_or_default();
        let dir = home.join("gokql-sample");
        if dir.exists() && std::fs::read_dir(&dir).is_ok_and(|mut d| d.next().is_some()) {
            // Already there from an earlier run: just open it.
            self.add_database(dir);
            return;
        }
        if let Err(e) = std::fs::create_dir_all(&dir) {
            self.add_error = Some(format!("Could not create {}: {e}", dir.display()));
            return;
        }
        for csl in SAMPLE {
            let out = engine::run(self.gokql.as_ref(), &dir, false, csl);
            if let Some(e) = out.error {
                self.add_error = Some(format!("Could not write the sample: {e}"));
                return;
            }
        }
        self.add_database(dir);
        let db = self.tabs[self.active].db.clone();
        self.tabs[self.active].text = "// Ctrl+Enter runs the statement the cursor is in.\nEvents\n| take 20\n\nEvents\n| summarize Events = count() by bin(Time, 1d), Action\n| render timechart with (title=\"Events per day\")\n\nLinks\n| make-graph Source --> Target\n| graph-to-table edges".into();
        self.tabs[self.active].db = db;
    }

    // ---------- settings ----------

    fn settings(&mut self, ui: &mut egui::Ui) {
        let ink2 = self.theme.ink2;
        ui.add_space(8.0);
        ui.horizontal(|ui| {
            ui.label(RichText::new("Settings").font(Theme::bold(18.0)));
            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                if ui.button("About gokql-ui").clicked() {
                    self.about = true;
                }
            });
        });
        ui.add_space(12.0);
        ui.label(RichText::new("gokql program").font(Theme::bold(13.5)));
        ui.label(RichText::new("The gokql binary this window runs for every query. A name alone is looked up on PATH.").color(ink2));
        ui.horizontal(|ui| {
            if ui.add(egui::TextEdit::singleline(&mut self.gokql).desired_width(460.0)).lost_focus() {
                self.refresh_schema();
                self.dirty = true;
            }
            match &self.version {
                Some(v) => ui.label(RichText::new(v).color(ink2)),
                None => ui.colored_label(self.theme.error, "not found"),
            };
        });
        ui.add_space(16.0);
        ui.label(RichText::new("Appearance").font(Theme::bold(13.5)));
        let before = (self.settings.theme.clone(), self.settings.scale, self.settings.editor_font);
        ui.horizontal(|ui| {
            for (value, label) in [("light", "Light"), ("dark", "Dark"), ("system", "Follow the system")] {
                ui.radio_value(&mut self.settings.theme, value.to_string(), label);
            }
        });
        egui::Grid::new("appearance").num_columns(2).spacing([20.0, 8.0]).show(ui, |ui| {
            ui.label(RichText::new("Interface size").color(ink2));
            ui.add(egui::Slider::new(&mut self.settings.scale, 0.8..=1.6).step_by(0.05).custom_formatter(|v, _| format!("{:.0}%", v * 100.0)));
            ui.end_row();
            ui.label(RichText::new("Editor text size").color(ink2));
            ui.add(egui::Slider::new(&mut self.settings.editor_font, 10.0..=22.0).step_by(0.5));
            ui.end_row();
        });
        if before.0 != self.settings.theme {
            let dark = match self.settings.theme.as_str() {
                "system" => ui.ctx().system_theme() == Some(egui::Theme::Dark),
                other => other == "dark",
            };
            self.theme = Theme::new(dark);
            self.theme.apply(ui.ctx());
        }
        // Applied when the slider is let go, so the window does not resize under the pointer.
        if (before.1, before.2) != (self.settings.scale, self.settings.editor_font) || before.0 != self.settings.theme {
            self.dirty = true;
        }
        if !ui.input(|i| i.pointer.any_down()) && (ui.ctx().zoom_factor() - self.settings.scale).abs() > 0.001 {
            ui.ctx().set_zoom_factor(self.settings.scale);
        }
        ui.add_space(16.0);
        ui.label(RichText::new("Results").font(Theme::bold(13.5)));
        egui::Grid::new("results-settings").num_columns(2).spacing([20.0, 8.0]).show(ui, |ui| {
            ui.label(RichText::new("Row limit").color(ink2));
            ui.horizontal(|ui| {
                let mut limit = self.settings.row_limit as f64;
                if ui.add(egui::DragValue::new(&mut limit).range(0.0..=5_000_000.0).speed(100.0)).changed() {
                    self.settings.row_limit = limit as usize;
                    self.dirty = true;
                }
                ui.label(RichText::new("most rows a query brings back; 0 for no limit").color(ink2));
            });
            ui.end_row();
            ui.label(RichText::new("Export folder").color(ink2));
            if ui.add(egui::TextEdit::singleline(&mut self.settings.export_dir).hint_text("your Downloads folder").desired_width(460.0)).changed() {
                self.dirty = true;
            }
            ui.end_row();
        });
        ui.add_space(16.0);
        ui.label(RichText::new("Recent queries").font(Theme::bold(13.5)));
        ui.horizontal(|ui| {
            ui.label(RichText::new(format!("{} kept on this machine.", self.recent.len())).color(ink2));
            if ui.add_enabled(!self.recent.is_empty(), egui::Button::new("Clear")).clicked() {
                self.recent.clear();
                self.dirty = true;
            }
        });
        ui.add_space(16.0);
        ui.label(RichText::new("Databases").font(Theme::bold(13.5)));
        ui.label(RichText::new("Closing a database here only removes it from this window. Nothing on disk changes.").color(ink2));
        let mut remove = None;
        egui::Grid::new("dbs").num_columns(3).spacing([20.0, 6.0]).show(ui, |ui| {
            for (i, d) in self.dbs.iter().enumerate() {
                ui.label(&d.name);
                ui.label(RichText::new(d.path.display().to_string()).font(Theme::mono(12.5)).color(ink2));
                if ui.button("Close").clicked() {
                    remove = Some(i);
                }
                ui.end_row();
            }
        });
        if let Some(i) = remove {
            self.dbs.remove(i);
            self.dirty = true;
        }
        if self.dbs.is_empty() {
            ui.label(RichText::new("None open.").color(ink2));
        }
    }
}

// ---------- shared pieces ----------

fn rail_item(ui: &mut egui::Ui, t: &Theme, icon: Icon, label: &str, on: bool) -> egui::Response {
    let height = if label.is_empty() { 34.0 } else { 50.0 };
    let (rect, resp) = ui.allocate_exact_size(vec2(ui.available_width(), height), Sense::click());
    let pad = rect.shrink2(vec2(6.0, 0.0));
    if on {
        ui.painter().rect_filled(pad, 8.0, t.select);
    } else if resp.hovered() {
        ui.painter().rect_filled(pad, 8.0, t.hover);
    }
    let color = if on { t.accent } else { t.ink2 };
    let icon_y = if label.is_empty() { rect.center().y } else { rect.top() + 18.0 };
    icons::paint(ui.painter(), Rect::from_center_size(pos2(rect.center().x, icon_y), vec2(20.0, 20.0)), icon, 17.0, color);
    if !label.is_empty() {
        ui.painter().text(pos2(rect.center().x, rect.bottom() - 11.0), Align2::CENTER_CENTER, label, FontId::proportional(11.0), if on { t.ink } else { t.ink2 });
    }
    resp
}

/// One row of the tree: optional chevron, icon, label, and a dim note
/// at the right edge.
#[allow(clippy::too_many_arguments)]
fn tree_row(ui: &mut egui::Ui, t: &Theme, indent: f32, chevron: Option<Icon>, icon: Icon, label: &str, note: &str, selected: bool, bold: bool) -> egui::Response {
    let (rect, resp) = ui.allocate_exact_size(vec2(ui.available_width(), 26.0), Sense::click());
    if selected {
        ui.painter().rect_filled(rect, 6.0, t.select);
    } else if resp.hovered() {
        ui.painter().rect_filled(rect, 6.0, t.hover);
    }
    let mut x = rect.left() + 6.0 + indent;
    if let Some(c) = chevron {
        icons::paint(ui.painter(), Rect::from_center_size(pos2(x + 5.0, rect.center().y), vec2(10.0, 10.0)), c, 8.0, t.ink3);
        x += 16.0;
    }
    // Each kind of thing in the tree has its own colour.
    let colour = match icon {
        Icon::Database => t.accent,
        Icon::Table => t.series(6),
        Icon::Function => t.series(2),
        _ => t.ink2,
    };
    icons::paint(ui.painter(), Rect::from_center_size(pos2(x + 7.0, rect.center().y), vec2(14.0, 14.0)), icon, 12.0, if selected { t.accent } else { colour });
    x += 22.0;
    let note_galley = ui.painter().layout_no_wrap(note.to_string(), FontId::proportional(11.5), t.ink3);
    let note_w = if note.is_empty() { 0.0 } else { note_galley.size().x + 10.0 };
    let font = if bold { Theme::bold(13.5) } else { FontId::proportional(13.5) };
    let clip = Rect::from_min_max(pos2(x, rect.top()), pos2(rect.right() - note_w - 4.0, rect.bottom()));
    ui.painter().with_clip_rect(clip).text(pos2(x, rect.center().y), Align2::LEFT_CENTER, label, font, t.ink);
    if !note.is_empty() {
        ui.painter().galley(pos2(rect.right() - note_galley.size().x - 6.0, rect.center().y - note_galley.size().y / 2.0), note_galley, t.ink3);
    }
    resp
}

fn column_row(ui: &mut egui::Ui, t: &Theme, indent: f32, name: &str, kind: &str) -> egui::Response {
    let (rect, resp) = ui.allocate_exact_size(vec2(ui.available_width(), 23.0), Sense::click());
    if resp.hovered() {
        ui.painter().rect_filled(rect, 6.0, t.hover);
    }
    let x = rect.left() + 46.0 + indent;
    ui.painter().circle_stroke(pos2(x, rect.center().y), 2.5, Stroke::new(1.2, t.ink3));
    let kind_galley = ui.painter().layout_no_wrap(kind.to_string(), Theme::mono(11.5), t.ink3);
    let clip = Rect::from_min_max(pos2(x + 10.0, rect.top()), pos2(rect.right() - kind_galley.size().x - 14.0, rect.bottom()));
    ui.painter().with_clip_rect(clip).text(pos2(x + 12.0, rect.center().y), Align2::LEFT_CENTER, name, Theme::mono(12.5), t.ink);
    ui.painter().galley(pos2(rect.right() - kind_galley.size().x - 6.0, rect.center().y - kind_galley.size().y / 2.0), kind_galley, t.ink3);
    resp
}

fn text_tab(ui: &mut egui::Ui, t: &Theme, label: &str, on: bool) -> egui::Response {
    let font = if on { Theme::bold(13.5) } else { FontId::proportional(13.5) };
    let galley = ui.painter().layout_no_wrap(label.to_string(), font, if on { t.ink } else { t.ink2 });
    let (rect, resp) = ui.allocate_exact_size(vec2(galley.size().x, 30.0), Sense::click());
    ui.painter().galley(pos2(rect.left(), rect.center().y - galley.size().y / 2.0), galley, t.ink);
    if on {
        ui.painter().hline(rect.x_range(), rect.bottom() + 1.0, Stroke::new(2.0, t.accent));
    }
    resp
}

/// The commands that build the sample database.
const SAMPLE: &[&str] = &[
    ".set-or-append Events <| range i from 0 to 599 step 1 | project Time = datetime(2026-01-01) + i * 2h, User = tostring(dynamic([\"ana\", \"raj\", \"mei\", \"tom\"])[i % 4]), Action = iff(i % 5 == 0, \"download\", iff(i % 7 == 0, \"upload\", \"login\")), Bytes = (i * 7919) % 100000",
    ".set-or-append Links <| datatable(Source:string, Target:string, Kind:string)[\"ana\", \"web\", \"uses\", \"raj\", \"web\", \"uses\", \"mei\", \"reports\", \"uses\", \"tom\", \"reports\", \"uses\", \"web\", \"store\", \"reads\", \"reports\", \"store\", \"reads\", \"store\", \"backup\", \"copies to\"]",
    ".create-or-alter function with (docstring = \"Download events only\") Downloads() { Events | where Action == \"download\" }",
    ".create-or-alter function with (folder = \"Reports/Usage\", docstring = \"Downloads larger than 90 kB\") LargeDownloads() { Events | where Action == \"download\" and Bytes > 90000 | project Time, User, Bytes }",
    ".create-or-alter function with (folder = \"Reports/Usage\", docstring = \"Bytes downloaded by each user\") BytesByUser() { Events | where Action == \"download\" | summarize Downloads = count(), Bytes = sum(Bytes) by User | order by Bytes desc }",
];

fn has_focus_or_text(text: &str) -> bool {
    !text.trim().is_empty()
}

fn table_script(t: &engine::TableInfo) -> String {
    let cols: Vec<String> = t.columns.iter().map(|c| format!("{}:{}", ident(&c.name), c.kind)).collect();
    format!(".create-merge table {} ({})", ident(&t.name), cols.join(", "))
}

/// Every table and function of a database as commands that recreate
/// them, one statement per block.
fn schema_script(s: &Schema) -> String {
    let mut parts: Vec<String> = s.tables.iter().map(table_script).collect();
    parts.extend(s.functions.iter().map(|f| f.script()));
    parts.join("\n\n")
}

fn group(n: i64) -> String {
    let s = n.abs().to_string();
    let mut out = String::new();
    for (i, c) in s.chars().enumerate() {
        if i > 0 && (s.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(c);
    }
    if n < 0 { format!("-{out}") } else { out }
}

fn ms(v: f64) -> String {
    if v < 1000.0 { format!("{v:.1} ms") } else { format!("{:.2} s", v / 1000.0) }
}

impl eframe::App for App {
    fn ui(&mut self, ui: &mut egui::Ui, _frame: &mut eframe::Frame) {
        self.receive();
        let (surface, side, chrome, line, ink2) = (self.theme.surface, self.theme.side, self.theme.chrome, self.theme.line, self.theme.ink2);
        ui.style_mut().visuals.widgets.noninteractive.bg_stroke = Stroke::new(1.0, line);
        let frame = |fill: Color32, x: i8, y: i8| egui::Frame::NONE.fill(fill).inner_margin(egui::Margin::symmetric(x, y));

        egui::Panel::bottom("status").frame(frame(chrome, 12, 4)).show(ui, |ui| {
            ui.horizontal(|ui| {
                let small = |s: String| RichText::new(s).size(12.0).color(ink2);
                match self.current_db() {
                    Some(d) => ui.label(small(format!("{}   {}", d.name, d.path.display()))),
                    None => ui.label(small("No database".into())),
                };
                if let (true, Some(n)) = (self.view != View::Query, &self.notice) {
                    ui.label(small(format!("·   {n}")));
                }
                ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                    ui.label(small(format!("gokql-ui {}", env!("CARGO_PKG_VERSION"))));
                    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs_f64()).unwrap_or(0.0);
                    ui.label(small(format!("UTC {}", kql::format_utc(now))));
                    ui.label(small(self.version.clone().unwrap_or_else(|| "gokql not found".into())));
                });
            });
        });
        egui::Panel::left("rail").frame(frame(chrome, 0, 0)).resizable(false).exact_size(60.0).show(ui, |ui| self.rail(ui));
        if ui.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, egui::Key::B)) {
            self.side_hidden = !self.side_hidden;
            self.dirty = true;
        }
        if !self.side_hidden {
            egui::Panel::left("side").frame(frame(side, 8, 0)).resizable(true).default_size(264.0).min_size(180.0).show(ui, |ui| self.sidebar(ui));
        }

        match self.view {
            View::Settings => {
                egui::CentralPanel::default().frame(frame(surface, 24, 12)).show(ui, |ui| self.settings(ui));
            }
            View::Snippets => {
                let mut acts = vec![];
                egui::CentralPanel::default().frame(frame(surface, 24, 12)).show(ui, |ui| acts = self.snippets_view.show(ui, &self.theme, &mut self.snippets));
                for act in acts {
                    match act {
                        snippets::SnippetAct::Insert(name, text) => self.begin_insert(&name, &text),
                        snippets::SnippetAct::Copy(text) => {
                            ui.ctx().copy_text(text);
                            self.notice = Some("Copied.".into());
                        }
                        snippets::SnippetAct::Changed => self.dirty = true,
                    }
                }
            }
            View::Reports => {
                let mut acts = vec![];
                egui::CentralPanel::default().frame(frame(self.theme.side, 24, 12)).show(ui, |ui| {
                    let name = &self.tabs[self.active].db;
                    let target = self.dbs.iter().find(|d| &d.name == name).and_then(|d| d.schema.as_ref().ok().map(|schema| reports::Target { name: &d.name, path: &d.path, read_only: d.read_only, schema }));
                    acts = self.reports.show(ui, &self.theme, &self.gokql, &self.settings.export_dir, target);
                });
                for act in acts {
                    match act {
                        reports::ReportAct::NewTab(text) => self.new_tab(text, self.tabs[self.active].db.clone()),
                        reports::ReportAct::SchemaChanged => self.refresh_schema(),
                        reports::ReportAct::Cell(name, text) => self.cell = Some((name, text)),
                        reports::ReportAct::Notice(n) => self.notice = Some(n),
                        reports::ReportAct::Dirty => self.dirty = true,
                    }
                }
            }
            View::Query if self.dbs.is_empty() => {
                egui::CentralPanel::default().frame(frame(surface, 24, 12)).show(ui, |ui| self.welcome(ui));
            }
            View::Query => {
                let run_key = ui.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, egui::Key::Enter) || i.consume_key(egui::Modifiers::SHIFT, egui::Key::Enter) || i.consume_key(egui::Modifiers::NONE, egui::Key::F5));
                egui::Panel::top("tabs").frame(frame(chrome, 0, 0)).show_separator_line(false).exact_size(36.0).show(ui, |ui| self.tab_strip(ui));
                egui::Panel::top("toolbar").frame(frame(surface, 12, 7)).show(ui, |ui| self.toolbar(ui, run_key));
                if ui.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, egui::Key::F)) {
                    self.find = if self.find.is_some() { None } else { Some((String::new(), 0)) };
                    self.find_focus = true;
                }
                if let Some((mut needle, mut at)) = self.find.take() {
                    let mut keep = true;
                    let count = kql::find_all(&self.tabs[self.active].text, &needle).len();
                    egui::Panel::top("find").frame(frame(chrome, 12, 5)).show(ui, |ui| {
                        ui.horizontal(|ui| {
                            let field = ui.add(egui::TextEdit::singleline(&mut needle).hint_text("Find in this query").desired_width(260.0).margin(egui::Margin::symmetric(8, 4)));
                            if field.changed() {
                                at = 0;
                                self.find_jump = true;
                            }
                            let enter = field.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter));
                            let back = ui.input(|i| i.modifiers.shift);
                            if std::mem::take(&mut self.find_focus) {
                                field.request_focus();
                            }
                            let next = ui.small_button("Next").clicked() || (enter && !back);
                            let previous = ui.small_button("Previous").clicked() || (enter && back);
                            if count > 0 && (next || previous) {
                                at = if next { (at + 1) % count } else { (at + count - 1) % count };
                                self.find_jump = true;
                            }
                            if enter {
                                field.request_focus();
                            }
                            ui.label(RichText::new(if needle.is_empty() { String::new() } else if count == 0 { "No matches".into() } else { format!("{} of {count}", at.min(count - 1) + 1) }).color(ink2));
                            ui.add_space(10.0);
                            ui.add(egui::TextEdit::singleline(&mut self.replace_with).hint_text("Replace with").desired_width(200.0).margin(egui::Margin::symmetric(8, 4)));
                            let one = ui.add_enabled(count > 0, egui::Button::new("Replace").small()).clicked();
                            let all = ui.add_enabled(count > 0, egui::Button::new("All").small()).on_hover_text("Replace every match").clicked();
                            if one || all {
                                let text = &mut self.tabs[self.active].text;
                                *text = kql::replace_matches(text, &needle, &self.replace_with, if all { None } else { Some(at.min(count - 1)) });
                                self.dirty = true;
                                self.find_jump = true;
                            }
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if ui.small_button("Close").clicked() || ui.input(|i| i.key_pressed(egui::Key::Escape)) {
                                    keep = false;
                                }
                            });
                        });
                    });
                    if keep {
                        self.find = Some((needle, at));
                    }
                }
                if !self.tips_dismissed {
                    egui::Panel::top("tips").frame(frame(self.theme.select, 12, 5)).show_separator_line(false).show(ui, |ui| {
                        ui.horizontal(|ui| {
                            ui.label(RichText::new("New here?").font(Theme::bold(13.0)));
                            ui.label("Double-click a table to start a query.  Ctrl+Enter runs it.  Right-click almost anything for more.  F1 lists the keys.");
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                if ui.small_button("Got it").clicked() {
                                    self.tips_dismissed = true;
                                    self.dirty = true;
                                }
                            });
                        });
                    });
                }
                if self.history_open {
                    egui::Panel::right("history").frame(frame(self.theme.side, 10, 8)).resizable(true).default_size(320.0).min_size(220.0).max_size(560.0).show(ui, |ui| self.history_panel(ui));
                }
                let height = ui.available_height();
                egui::Panel::bottom("results").frame(frame(surface, 12, 4)).resizable(true).default_size(height * 0.52).min_size(120.0).show(ui, |ui| self.results(ui));
                egui::CentralPanel::default().frame(frame(surface, 12, 8)).show(ui, |ui| self.editor(ui));
            }
        }

        if let Some((name, text)) = self.cell.clone() {
            let mut open = true;
            egui::Window::new(name).open(&mut open).default_size([520.0, 320.0]).show(ui.ctx(), |ui| {
                if ui.button("Copy").clicked() {
                    ui.ctx().copy_text(text.clone());
                }
                egui::ScrollArea::both().show(ui, |ui| ui.add(egui::Label::new(RichText::new(&text).font(Theme::mono(12.5))).selectable(true)));
            });
            if !open {
                self.cell = None;
            }
        }
        if let Some(mut b) = self.browser.take() {
            let mut open = true;
            match b.show(ui.ctx(), &self.theme, &mut open) {
                Some(browser::Choice::Database(p)) => self.add_database(p),
                Some(browser::Choice::Config(p)) => self.add_config(p),
                Some(browser::Choice::Query(p)) => match std::fs::read_to_string(&p) {
                    Ok(text) => {
                        self.new_tab(text, self.tabs[self.active].db.clone());
                        let last = self.tabs.len() - 1;
                        self.tabs[last].name = p.file_stem().map(|n| n.to_string_lossy().to_string()).unwrap_or_else(|| "Query".into());
                    }
                    Err(e) => self.notice = Some(format!("Could not read {}: {e}", p.display())),
                },
                Some(browser::Choice::Data(p)) => {
                    // The commands go into a tab for the person to check and run.
                    let function = browser::source_function(&p).unwrap_or("csv");
                    let file = p.display().to_string().replace('\\', "/").replace('"', "\\\"");
                    let stem: String = p.file_stem().map(|n| n.to_string_lossy().to_string()).unwrap_or_default().chars().map(|c| if c.is_ascii_alphanumeric() { c } else { '_' }).collect();
                    let table = if stem.is_empty() || stem.starts_with(|c: char| c.is_ascii_digit()) { format!("T_{stem}") } else { stem };
                    let text = format!("// 1. Look at the file. Run this statement first.\n{function}(\"{file}\")\n| take 100\n\n// 2. When it looks right, run this to load it into the table {table}.\n.set-or-append {table} <| {function}(\"{file}\")");
                    self.new_tab(text, self.tabs[self.active].db.clone());
                }
                None => {}
            }
            if open {
                self.browser = Some(b);
            }
        }
        if self.settings.theme == "system" {
            let dark = ui.ctx().system_theme() == Some(egui::Theme::Dark);
            if dark != self.theme.dark {
                self.theme = Theme::new(dark);
                self.theme.apply(ui.ctx());
            }
        }
        if let Some((csl, reason)) = self.confirm.clone() {
            let mut decided = None;
            egui::Window::new("Run this command?").collapsible(false).resizable(false).anchor(Align2::CENTER_CENTER, vec2(0.0, 0.0)).show(ui.ctx(), |ui| {
                ui.set_max_width(560.0);
                ui.label(reason);
                ui.add_space(4.0);
                egui::Frame::NONE.fill(self.theme.chrome).corner_radius(6).inner_margin(8).show(ui, |ui| {
                    egui::ScrollArea::vertical().max_height(160.0).show(ui, |ui| ui.label(RichText::new(&csl).font(Theme::mono(12.5))));
                });
                ui.label(RichText::new(format!("Database: {}", self.tabs[self.active].db)).color(self.theme.ink2));
                ui.add_space(4.0);
                ui.horizontal(|ui| {
                    if ui.button("Cancel").clicked() || ui.input(|i| i.key_pressed(egui::Key::Escape)) {
                        decided = Some(false);
                    }
                    if ui.add(egui::Button::new(RichText::new("Run it").color(Color32::WHITE)).fill(self.theme.error)).clicked() {
                        decided = Some(true);
                    }
                });
            });
            match decided {
                Some(true) => {
                    self.confirm = None;
                    self.start(csl, ui.ctx());
                }
                Some(false) => self.confirm = None,
                None => {}
            }
        }
        if self.view == View::Query && ui.input_mut(|i| i.consume_key(egui::Modifiers::COMMAND, egui::Key::K)) {
            self.palette = if self.palette.is_some() { None } else { Some(String::new()) };
        }
        if ui.input_mut(|i| i.consume_key(egui::Modifiers::NONE, egui::Key::F1)) {
            self.help = !self.help;
        }
        if let Some(mut search) = self.palette.take() {
            let mut open = true;
            let mut pick: Option<(String, String)> = None;
            let mut manage = false;
            egui::Window::new("Insert a snippet").open(&mut open).collapsible(false).resizable(false).anchor(Align2::CENTER_TOP, vec2(0.0, 90.0)).show(ui.ctx(), |ui| {
                ui.set_width(600.0);
                let field = ui.add(egui::TextEdit::singleline(&mut search).hint_text("Search snippets").desired_width(f32::INFINITY).margin(egui::Margin::symmetric(8, 5)));
                field.request_focus();
                let needle = search.to_lowercase();
                let (ink2, ink3) = (self.theme.ink2, self.theme.ink3);
                egui::ScrollArea::vertical().max_height(360.0).show(ui, |ui| {
                    let mut row = |ui: &mut egui::Ui, name: &str, about: &str, text: &str| {
                        if !needle.is_empty() && !name.to_lowercase().contains(&needle) && !text.to_lowercase().contains(&needle) && !about.to_lowercase().contains(&needle) {
                            return;
                        }
                        ui.horizontal(|ui| {
                            let resp = ui.add(egui::Button::new(RichText::new(name).font(Theme::bold(13.5))).frame(false)).on_hover_text(text);
                            ui.label(RichText::new(if about.is_empty() { text.lines().next().unwrap_or("") } else { about }).size(12.5).color(ink3));
                            if resp.clicked() {
                                pick = Some((name.to_string(), text.to_string()));
                            }
                        });
                    };
                    if self.snippets.is_empty() {
                        ui.label(RichText::new("You have no snippets yet. Right-click a statement in the editor and choose \"Save as a snippet\", or use Manage snippets.").color(ink2));
                    }
                    for sn in &self.snippets {
                        row(ui, &sn.name, if sn.description.is_empty() { &sn.tag } else { &sn.description }, &sn.text);
                    }
                });
                ui.separator();
                if ui.button("Manage snippets").clicked() {
                    manage = true;
                }
            });
            if manage {
                self.view = View::Snippets;
            } else if let Some((name, text)) = pick {
                self.begin_insert(&name, &text);
            } else if open && !ui.input(|i| i.key_pressed(egui::Key::Escape)) {
                self.palette = Some(search);
            }
        }
        if let Some(mut fill) = self.fill.take() {
            let tables = self.current_db().and_then(|d| d.schema.as_ref().ok()).map(|s| s.tables.clone()).unwrap_or_default();
            match fill.show(ui.ctx(), &self.theme, &tables) {
                Some(true) => self.insert = Some(Insert::Statement(fill.result())),
                Some(false) => {}
                None => self.fill = Some(fill),
            }
        }
        if let Some((i, mut name)) = self.rename.take() {
            let mut keep = true;
            egui::Window::new("Rename the tab").collapsible(false).resizable(false).anchor(Align2::CENTER_TOP, vec2(0.0, 90.0)).show(ui.ctx(), |ui| {
                let field = ui.add(egui::TextEdit::singleline(&mut name).desired_width(280.0));
                field.request_focus();
                let enter = ui.input(|i| i.key_pressed(egui::Key::Enter));
                ui.horizontal(|ui| {
                    if (ui.button("Rename").clicked() || enter) && !name.trim().is_empty() && i < self.tabs.len() {
                        self.tabs[i].name = name.trim().to_string();
                        self.dirty = true;
                        keep = false;
                    }
                    if ui.button("Cancel").clicked() || ui.input(|i| i.key_pressed(egui::Key::Escape)) {
                        keep = false;
                    }
                });
            });
            if keep {
                self.rename = Some((i, name));
            }
        }
        if self.about {
            let mut open = true;
            let link = "https://github.com/LaurieRhodes/gokql";
            let (ink2, ink3) = (self.theme.ink2, self.theme.ink3);
            egui::Window::new("About").open(&mut open).collapsible(false).resizable(false).anchor(Align2::CENTER_CENTER, vec2(0.0, 0.0)).show(ui.ctx(), |ui| {
                ui.set_width(440.0);
                ui.label(RichText::new(format!("gokql-ui {}", env!("CARGO_PKG_VERSION"))).font(Theme::bold(18.0)));
                ui.label("A desktop window for gokql databases: browse tables, write KQL, read results, draw charts and graphs, keep reports.");
                ui.add_space(6.0);
                ui.label(RichText::new("It runs the gokql program for each query and talks to it over pipes. It opens no network connection and listens on no port.").color(ink2));
                ui.add_space(10.0);
                egui::Grid::new("about").num_columns(2).spacing([16.0, 6.0]).show(ui, |ui| {
                    ui.label(RichText::new("Engine").color(ink2));
                    ui.label(match &self.version {
                        Some(v) => v.clone(),
                        None => "gokql not found (set it in Settings)".to_string(),
                    });
                    ui.end_row();
                    ui.label(RichText::new("Program").color(ink2));
                    ui.label(RichText::new(if self.gokql.trim().is_empty() { "gokql (on PATH)".to_string() } else { self.gokql.clone() }).font(Theme::mono(12.5)));
                    ui.end_row();
                    ui.label(RichText::new("Source").color(ink2));
                    ui.label(RichText::new(link).font(Theme::mono(12.5)));
                    ui.end_row();
                    ui.label(RichText::new("Licence").color(ink2));
                    ui.label("MIT");
                    ui.end_row();
                });
                ui.add_space(8.0);
                ui.horizontal(|ui| {
                    if ui.button("Open in the browser").on_hover_text("Asks your desktop to open the page; this window itself fetches nothing").clicked() {
                        let program = if cfg!(target_os = "windows") { "explorer" } else if cfg!(target_os = "macos") { "open" } else { "xdg-open" };
                        if std::process::Command::new(program).arg(link).spawn().is_err() {
                            self.notice = Some("Could not open the browser.".into());
                        }
                    }
                    if ui.button("Copy the link").clicked() {
                        ui.ctx().copy_text(link.to_string());
                    }
                    if ui.button("Keyboard and mouse (F1)").clicked() {
                        self.help = true;
                    }
                });
                ui.add_space(4.0);
                ui.label(RichText::new("Documentation, releases and issues are at the link above.").size(12.0).color(ink3));
            });
            self.about = open && !ui.input(|i| i.key_pressed(egui::Key::Escape));
        }
        if self.help {
            egui::Window::new("Keyboard and mouse").open(&mut self.help).resizable(false).show(ui.ctx(), |ui| {
                egui::Grid::new("help").num_columns(2).spacing([24.0, 8.0]).show(ui, |ui| {
                    for (k, v) in [
                        ("Ctrl+Enter, Shift+Enter or F5", "Run the selection, or the statement at the cursor"),
                        ("Blank line", "Separates statements"),
                        ("Ctrl+B", "Hide or show the database panel"),
                        ("Ctrl+/", "Comment or uncomment the selected lines"),
                        ("Ctrl+K", "Insert a snippet"),
                        ("The tinted block", "The statement Run will run: the unbroken lines around the cursor"),
                        ("Ctrl+F", "Find in the query; Enter for the next match"),
                        ("Tab or Enter", "Accept a completion; Esc dismisses the list"),
                        ("Right-click", "Menus in the editor, the results and the tree"),
                        ("Double-click a tab", "Rename it; right-click to duplicate, save or open a query file"),
                        ("Double-click a table", "Start a query on it"),
                        ("Double-click a column", "Query that column of its table"),
                        ("Double-click a function", "Insert a call"),
                        ("Right-click in the tree", "More for a database, table, column or function"),
                        ("Click a column header", "Sort the result"),
                        ("Double-click a cell", "Show the whole value"),
                    ] {
                        ui.label(RichText::new(k).font(Theme::bold(13.0)));
                        ui.label(v);
                        ui.end_row();
                    }
                });
            });
        }

        if self.dirty && ui.input(|i| i.pointer.any_released() || i.events.is_empty()) {
            self.save();
        }
        ui.ctx().request_repaint_after(std::time::Duration::from_secs(1)); // the clock

        // Screenshot mode: once the query has answered and the layout has
        // settled, save one frame and close.
        if self.shot.is_some() && self.view == View::Reports && !self.autorun_done {
            self.autorun_done = true;
            let name = self.tabs[self.active].db.clone();
            if let Some(d) = self.dbs.iter().find(|d| d.name == name) {
                if let Ok(schema) = &d.schema {
                    self.reports.run_all(ui.ctx(), &self.gokql, &reports::Target { name: &d.name, path: &d.path, read_only: d.read_only, schema }, true);
                }
            }
        }
        if let Some(path) = self.shot.clone() {
            if self.pending.is_none() && self.insert.is_none() && !self.scripted.is_empty() && self.shot_frames >= 3 {
                let act = self.scripted.remove(0);
                let p: Vec<&str> = act.split(':').collect();
                let act = match p.as_slice() {
                    ["column", t, c] => Some(Act::Column(0, t.to_string(), c.to_string())),
                    ["table", t] => Some(Act::Insert(0, Insert::Statement(format!("{}\n| ", ident(t))))),
                    ["top", t] => Some(Act::Run(0, format!("{}\n| take 100", ident(t)))),
                    _ => None,
                };
                if let Some(act) = act {
                    self.apply(act, ui.ctx());
                }
                self.shot_frames = 0;
            } else if !self.input_steps.is_empty() || !self.input_release.is_empty() {
                self.shot_frames = 3;
            } else if self.pending.is_none() && (!self.reports.busy() || self.shot_frames < 3) {
                self.shot_frames += 1;
            }
            let ctx = ui.ctx().clone();
            if self.shot_frames == 12 {
                ctx.send_viewport_cmd(egui::ViewportCommand::Screenshot(Default::default()));
            }
            let image = ctx.input(|i| {
                i.events.iter().find_map(|e| match e {
                    egui::Event::Screenshot { image, .. } => Some(image.clone()),
                    _ => None,
                })
            });
            if let Some(image) = image {
                let [w, h] = image.size;
                let _ = image::save_buffer(&path, image.as_raw(), w as u32, h as u32, image::ColorType::Rgba8);
                ctx.send_viewport_cmd(egui::ViewportCommand::Close);
            }
            ctx.request_repaint();
        }
    }

    /// Screenshot runs can replay input, so menus and typing are checked
    /// through the same path a person's mouse and keyboard take. Steps:
    /// click:x,y  rclick:x,y  dclick:x,y  move:x,y  text:abc  key:Name
    /// key:ctrl+Name  wait
    fn raw_input_hook(&mut self, _ctx: &egui::Context, raw: &mut egui::RawInput) {
        if self.shot.is_none() || (self.pending.is_some() && std::env::var("GOKQL_UI_INPUT_BUSY").is_err()) {
            return;
        }
        if !self.input_release.is_empty() {
            raw.events.append(&mut self.input_release);
            return;
        }
        self.input_tick += 1;
        if self.input_steps.is_empty() || self.input_tick % 8 != 0 {
            return;
        }
        let step = self.input_steps.remove(0);
        let (kind, arg) = step.split_once(':').unwrap_or((step.as_str(), ""));
        let point = || {
            let (x, y) = arg.split_once(',').unwrap_or(("0", "0"));
            pos2(x.trim().parse().unwrap_or(0.0), y.trim().parse().unwrap_or(0.0))
        };
        let none = egui::Modifiers::NONE;
        let press = |pos, button, pressed| egui::Event::PointerButton { pos, button, pressed, modifiers: none };
        match kind {
            "move" => raw.events.push(egui::Event::PointerMoved(point())),
            "click" | "rclick" | "dclick" => {
                let button = if kind == "rclick" { egui::PointerButton::Secondary } else { egui::PointerButton::Primary };
                raw.events.push(egui::Event::PointerMoved(point()));
                raw.events.push(press(point(), button, true));
                self.input_release.push(press(point(), button, false));
                if kind == "dclick" {
                    self.input_steps.insert(0, format!("click:{arg}"));
                    self.input_tick = 6; // the second click follows at once
                }
            }
            "text" => raw.events.push(egui::Event::Text(arg.to_string())),
            "drag" => {
                // drag:x1,y1,x2,y2 — press at the first point, let go at the second
                let p: Vec<f32> = arg.split(',').map(|v| v.trim().parse().unwrap_or(0.0)).collect();
                if p.len() == 4 {
                    let (from, to) = (pos2(p[0], p[1]), pos2(p[2], p[3]));
                    raw.events.push(egui::Event::PointerMoved(from));
                    raw.events.push(press(from, egui::PointerButton::Primary, true));
                    raw.events.push(egui::Event::PointerMoved(from + (to - from) * 0.5));
                    self.input_release.push(egui::Event::PointerMoved(to));
                    self.input_release.push(press(to, egui::PointerButton::Primary, false));
                }
            }
            "scroll" => {
                // scroll:x,y,amount — the wheel turned over a point
                let mut p = arg.split(',').map(|v| v.trim().parse::<f32>().unwrap_or(0.0));
                let (x, y, amount) = (p.next().unwrap_or(0.0), p.next().unwrap_or(0.0), p.next().unwrap_or(0.0));
                raw.events.push(egui::Event::PointerMoved(pos2(x, y)));
                raw.events.push(egui::Event::MouseWheel { unit: egui::MouseWheelUnit::Point, delta: vec2(0.0, amount), phase: egui::TouchPhase::Move, modifiers: none });
            }
            "key" => {
                let (mods, name) = match arg.rsplit_once('+') {
                    Some((m, n)) => (m, n),
                    None => ("", arg),
                };
                let modifiers = egui::Modifiers { ctrl: mods.contains("ctrl"), command: mods.contains("ctrl"), shift: mods.contains("shift"), ..Default::default() };
                if let Some(key) = egui::Key::from_name(name) {
                    raw.modifiers = modifiers;
                    raw.events.push(egui::Event::Key { key, physical_key: None, pressed: true, repeat: false, modifiers });
                    self.input_release.push(egui::Event::Key { key, physical_key: None, pressed: false, repeat: false, modifiers });
                }
            }
            _ => {}
        }
    }

    fn on_exit(&mut self, _gl: Option<&eframe::glow::Context>) {
        self.save();
    }
}

fn main() -> eframe::Result {
    let mut launch = Launch { gokql: None, databases: vec![], query: std::env::var("GOKQL_UI_QUERY").ok(), shot: std::env::var("GOKQL_UI_SHOT").ok().map(PathBuf::from), view: View::Query, theme: None, acts: std::env::var("GOKQL_UI_ACTS").map(|a| a.split(';').map(str::to_string).collect()).unwrap_or_default() };
    let args: Vec<String> = std::env::args().skip(1).collect();
    let mut it = args.iter();
    while let Some(a) = it.next() {
        match a.as_str() {
            "--gokql" => launch.gokql = it.next().cloned(),
            "-h" | "--help" => {
                println!("usage: gokql-ui [database directory ...] [--gokql <path to gokql>]");
                return Ok(());
            }
            other => launch.databases.push(PathBuf::from(other)),
        }
    }
    launch.theme = match std::env::var("GOKQL_UI_THEME").as_deref() {
        Ok("dark") => Some(true),
        Ok("light") => Some(false),
        _ => None,
    };
    match std::env::var("GOKQL_UI_VIEW").as_deref() {
        Ok("settings") => launch.view = View::Settings,
        Ok("snippets") => launch.view = View::Snippets,
        Ok("reports") => launch.view = View::Reports,
        _ => {}
    }
    let options = eframe::NativeOptions {
        viewport: egui::ViewportBuilder::default().with_inner_size([1400.0, 860.0]).with_min_inner_size([800.0, 500.0]).with_title("gokql").with_app_id("gokql-ui"),
        ..Default::default()
    };
    eframe::run_native("gokql-ui", options, Box::new(move |cc| Ok(Box::new(App::new(cc, launch)))))
}
