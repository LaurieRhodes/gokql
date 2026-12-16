//! Reports: saved queries that are run together and watched over time.
//!
//! A report is kept in the database itself, as a stored function with
//! no parameters in a folder named `Reports` or `Reports/<category>`.
//! Its docstring is its description. Agents and the gokql CLI can run
//! the same reports by calling the functions; this view adds the
//! counts, the change since the last run and the result tables.

use crate::engine::{self, FunctionInfo, Outcome, Schema};
use crate::grid::{self, GridEvent};
use crate::icons::{self, Icon};
use crate::kql;
use crate::theme::Theme;
use eframe::egui::{self, Color32, RichText, Stroke};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::mpsc::{channel, Receiver};

#[derive(Serialize, Deserialize, Clone, Default)]
pub struct RunInfo {
    pub count: usize,
    pub previous: Option<usize>,
    /// Seconds since 1970.
    pub at: f64,
}

#[derive(Default)]
pub struct Form {
    pub name: String,
    pub category: String,
    pub description: String,
    pub query: String,
    pub error: Option<String>,
}

struct Shown {
    /// Show the result as its chart, when the report has a render.
    chart: bool,
    outcome: Outcome,
    sort: Option<(usize, bool)>,
    order: Vec<usize>,
}

pub enum ReportAct {
    /// Open this text in a new query tab.
    NewTab(String),
    /// The database's functions changed.
    SchemaChanged,
    Cell(String, String),
    Notice(String),
    Dirty,
}

/// The database a report view is looking at.
pub struct Target<'a> {
    pub name: &'a str,
    pub path: &'a Path,
    pub read_only: bool,
    pub schema: &'a Schema,
}

#[derive(Default)]
pub struct Reports {
    pub runs: HashMap<String, RunInfo>,
    pub form: Option<Form>,
    shown: HashMap<String, Shown>,
    expanded: HashSet<String>,
    running: HashSet<String>,
    rx: Option<Receiver<(String, Outcome)>>,
}

/// The category of a function that is a report, or None if it is not one.
pub fn category(f: &FunctionInfo) -> Option<String> {
    let folder = f.folder.trim_matches('/');
    let rest = if folder.eq_ignore_ascii_case("reports") { "" } else { folder.get(..8).filter(|p| p.eq_ignore_ascii_case("reports/")).map(|_| &folder[8..])? };
    (f.parameters.trim() == "()").then(|| if rest.is_empty() { "General".to_string() } else { rest.to_string() })
}

fn key(path: &Path, name: &str) -> String {
    format!("{}\n{name}", path.display())
}

fn now() -> f64 {
    std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs_f64()).unwrap_or(0.0)
}

/// The command that stores a report.
pub fn create_command(form: &Form) -> Result<String, String> {
    let name = form.name.trim();
    if name.is_empty() || !name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_') || name.starts_with(|c: char| c.is_ascii_digit()) {
        return Err("The name must be letters, digits and underscores, and not start with a digit.".into());
    }
    let query = form.query.trim().trim_end_matches(';').trim();
    if query.is_empty() {
        return Err("The query is empty.".into());
    }
    if query.starts_with('.') {
        return Err("A report is a query, not a command.".into());
    }
    let quote = |s: &str| s.trim().replace('\\', "\\\\").replace('"', "\\\"");
    let category = form.category.trim().trim_matches('/');
    let folder = if category.is_empty() { "Reports".to_string() } else { format!("Reports/{category}") };
    Ok(format!(".create-or-alter function with (folder = \"{}\", docstring = \"{}\") {name}() {{\n{query}\n}}", quote(&folder), quote(&form.description)))
}

impl Reports {
    fn run(&mut self, ctx: &egui::Context, gokql: &str, path: &Path, names: Vec<String>) {
        if self.rx.is_some() || names.is_empty() {
            return;
        }
        for n in &names {
            self.running.insert(key(path, n));
        }
        let (tx, rx) = channel();
        let (gokql, path, ctx): (String, PathBuf, egui::Context) = (gokql.to_string(), path.to_path_buf(), ctx.clone());
        std::thread::spawn(move || {
            for n in names {
                let outcome = engine::run(gokql.as_ref(), &path, true, &format!("{}()", kql::ident(&n)));
                if tx.send((key(&path, &n), outcome)).is_err() {
                    break;
                }
                ctx.request_repaint();
            }
        });
        self.rx = Some(rx);
    }

    fn receive(&mut self) -> bool {
        let mut got = false;
        let Some(rx) = &self.rx else { return false };
        while let Ok((k, outcome)) = rx.try_recv() {
            got = true;
            self.running.remove(&k);
            if outcome.error.is_none() {
                let count = outcome.tables.first().map(|t| t.rows.len()).unwrap_or(0);
                let previous = self.runs.get(&k).map(|r| r.count);
                self.runs.insert(k.clone(), RunInfo { count, previous, at: now() });
            }
            let order = outcome.tables.first().map(|t| grid::order_rows(t, "", None)).unwrap_or_default();
            let chart = self.shown.get(&k).map(|s| s.chart).unwrap_or(true);
            self.shown.insert(k, Shown { chart, outcome, sort: None, order });
        }
        if self.running.is_empty() {
            self.rx = None;
        }
        got
    }

    /// Starts every report of a database; used by the screenshot run.
    pub fn run_all(&mut self, ctx: &egui::Context, gokql: &str, target: &Target<'_>, expand: bool) {
        let names: Vec<String> = target.schema.functions.iter().filter(|f| category(f).is_some()).map(|f| f.name.clone()).collect();
        if expand {
            let charted = target.schema.functions.iter().find(|f| category(f).is_some() && f.body.contains("render")).map(|f| f.name.clone());
            if let Some(n) = charted.as_ref().or(names.first()) {
                self.expanded.insert(key(target.path, n));
            }
        }
        self.run(ctx, gokql, target.path, names);
    }

    pub fn busy(&self) -> bool {
        self.rx.is_some()
    }

    pub fn show(&mut self, ui: &mut egui::Ui, t: &Theme, gokql: &str, export_dir: &str, target: Option<Target<'_>>) -> Vec<ReportAct> {
        let mut acts = vec![];
        if self.receive() {
            acts.push(ReportAct::Dirty);
        }
        let Some(target) = target else {
            ui.add_space(8.0);
            ui.label(RichText::new("Reports").font(Theme::bold(18.0)));
            ui.label(RichText::new("Open a database to see its reports.").color(t.ink2));
            return acts;
        };
        let mut groups: BTreeMap<String, Vec<&FunctionInfo>> = BTreeMap::new();
        for f in &target.schema.functions {
            if let Some(c) = category(f) {
                groups.entry(c).or_default().push(f);
            }
        }
        let all: Vec<String> = groups.values().flatten().map(|f| f.name.clone()).collect();

        ui.add_space(8.0);
        ui.horizontal(|ui| {
            ui.label(RichText::new("Reports").font(Theme::bold(18.0)));
            ui.label(RichText::new(target.name).color(t.ink2));
            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                let busy = self.rx.is_some();
                let run_all = egui::Button::new(RichText::new("Run all").font(Theme::bold(13.5)).color(Color32::WHITE)).fill(t.accent);
                if ui.add_enabled(!busy && !all.is_empty(), run_all).clicked() {
                    self.run(ui.ctx(), gokql, target.path, all.clone());
                }
                if ui.add_enabled(!target.read_only, egui::Button::new("New report")).on_disabled_hover_text("This database is open read-only").clicked() {
                    self.form = Some(Form::default());
                }
                if busy {
                    ui.spinner();
                }
            });
        });
        ui.add_space(6.0);

        egui::ScrollArea::vertical().auto_shrink([false, false]).show(ui, |ui| {
            if let Some(form) = &mut self.form {
                let mut close = false;
                card(t).show(ui, |ui| {
                    ui.label(RichText::new("New report").font(Theme::bold(14.0)));
                    egui::Grid::new("report-form").num_columns(2).spacing([14.0, 8.0]).show(ui, |ui| {
                        ui.label(RichText::new("Name").color(t.ink2));
                        ui.add(egui::TextEdit::singleline(&mut form.name).hint_text("LettersAndDigits").desired_width(320.0));
                        ui.end_row();
                        ui.label(RichText::new("Category").color(t.ink2));
                        ui.add(egui::TextEdit::singleline(&mut form.category).hint_text("optional").desired_width(320.0));
                        ui.end_row();
                        ui.label(RichText::new("Description").color(t.ink2));
                        ui.add(egui::TextEdit::singleline(&mut form.description).desired_width(640.0));
                        ui.end_row();
                        ui.label(RichText::new("Query").color(t.ink2));
                        ui.add(egui::TextEdit::multiline(&mut form.query).code_editor().desired_rows(5).desired_width(640.0));
                        ui.end_row();
                    });
                    if let Some(e) = &form.error {
                        ui.colored_label(t.error, e);
                    }
                    ui.horizontal(|ui| {
                        if ui.button("Save report").clicked() {
                            match create_command(form) {
                                Err(e) => form.error = Some(e),
                                Ok(csl) => {
                                    let out = engine::run(gokql.as_ref(), target.path, false, &csl);
                                    match out.error {
                                        Some(e) => form.error = Some(e),
                                        None => {
                                            acts.push(ReportAct::SchemaChanged);
                                            acts.push(ReportAct::Notice(format!("Saved the report {}.", form.name.trim())));
                                            close = true;
                                        }
                                    }
                                }
                            }
                        }
                        if ui.button("Cancel").clicked() {
                            close = true;
                        }
                        ui.label(RichText::new("Saved in this database as a function in the Reports folder.").color(t.ink3));
                    });
                });
                if close {
                    self.form = None;
                }
                ui.add_space(8.0);
            }

            if groups.is_empty() && self.form.is_none() {
                ui.add_space(6.0);
                ui.label(RichText::new("This database has no reports yet.").color(t.ink2));
                ui.label(RichText::new("A report is a saved query. Use New report here, or the report button above the query editor to save the statement you are working on.").color(t.ink2));
            }

            for (name, reports) in &groups {
                ui.add_space(4.0);
                ui.label(RichText::new(name.to_uppercase()).font(Theme::bold(11.0)).color(t.ink2));
                for f in reports {
                    let k = key(target.path, &f.name);
                    let open = self.expanded.contains(&k);
                    card(t).show(ui, |ui| {
                        ui.horizontal(|ui| {
                            if icons::button(ui, Icon::Chevron(open), "Show or hide the result", t.ink2, t.hover).clicked() && !self.expanded.remove(&k) {
                                self.expanded.insert(k.clone());
                            }
                            ui.label(RichText::new(&f.name).font(Theme::bold(14.0)));
                            if let Some(run) = self.runs.get(&k) {
                                badge(ui, t, &format!("{} rows", run.count));
                                let (text, colour) = match run.previous {
                                    None => ("first run".to_string(), t.ink3),
                                    Some(p) if run.count > p => (format!("▲ {} more", run.count - p), t.ink2),
                                    Some(p) if run.count < p => (format!("▼ {} fewer", p - run.count), t.ink2),
                                    Some(_) => ("no change".to_string(), t.ink3),
                                };
                                ui.label(RichText::new(text).size(12.0).color(colour));
                            }
                            ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                                let running = self.running.contains(&k);
                                if ui.add_enabled(self.rx.is_none(), egui::Button::new("Run")).clicked() {
                                    self.expanded.insert(k.clone());
                                    self.run(ui.ctx(), gokql, target.path, vec![f.name.clone()]);
                                }
                                if running {
                                    ui.spinner();
                                } else if let Some(run) = self.runs.get(&k) {
                                    ui.label(RichText::new(format!("{} UTC", &kql::format_utc(run.at)[..16])).size(12.0).color(t.ink3));
                                }
                            });
                        });
                        if !f.doc.is_empty() {
                            ui.label(RichText::new(&f.doc).color(t.ink2));
                        }
                        if !open {
                            return;
                        }
                        ui.add_space(4.0);
                        match self.shown.get_mut(&k) {
                            None => {
                                ui.label(RichText::new("Not run in this session yet.").color(t.ink3));
                            }
                            Some(shown) => {
                                if let Some(e) = &shown.outcome.error {
                                    ui.label(RichText::new(e).font(Theme::mono(12.5)).color(t.error));
                                } else if let Some(table) = shown.outcome.tables.first() {
                                    // A report whose query ends in render can be seen as its chart.
                                    let render = kql::render_of(f.body.trim().trim_start_matches('{').trim_end_matches('}')).filter(|r| r.kind != "table");
                                    if let Some(render) = &render {
                                        ui.horizontal(|ui| {
                                            ui.selectable_value(&mut shown.chart, true, "Chart");
                                            ui.selectable_value(&mut shown.chart, false, "Table");
                                        });
                                        if shown.chart {
                                            ui.push_id((&k, "chart"), |ui| ui.allocate_ui(egui::vec2(ui.available_width(), 260.0), |ui| crate::chart::show(ui, t, Some(table), render)));
                                            ui.add_space(4.0);
                                        }
                                    }
                                    if render.is_some() && shown.chart {
                                        // the table is one click away
                                    } else {
                                    let height = (40.0 + 25.0 * shown.order.len() as f32).clamp(70.0, 260.0);
                                    let event = ui.push_id(&k, |ui| ui.allocate_ui(egui::vec2(ui.available_width(), height), |ui| grid::show(ui, t, table, &shown.order, shown.sort, None)).inner).inner;
                                    match event {
                                        Some(GridEvent::Sort(s)) => {
                                            shown.sort = s;
                                            shown.order = grid::order_rows(table, "", s);
                                        }
                                        Some(GridEvent::Cell(r, c)) => {
                                            let (name, text) = grid::cell_detail(table, r, c);
                                            acts.push(ReportAct::Cell(name, text));
                                        }
                                        Some(GridEvent::Copy(text)) => ui.ctx().copy_text(text),
                                        Some(GridEvent::Select(..)) | Some(GridEvent::Filter { .. }) | None => {}
                                    }
                                    }
                                }
                            }
                        }
                        ui.horizontal(|ui| {
                            if let Some(table) = self.shown.get(&k).and_then(|s| s.outcome.tables.first().map(|tb| (tb, &s.order))) {
                                ui.menu_button("Export", |ui| {
                                    for format in grid::Format::ALL {
                                        if ui.button(format.label()).clicked() {
                                            acts.push(ReportAct::Notice(grid::save(table.0, table.1, &f.name, export_dir, format)));
                                            ui.close();
                                        }
                                    }
                                });
                            }
                            if ui.button("Open in a query tab").clicked() {
                                acts.push(ReportAct::NewTab(format!("{}()", kql::ident(&f.name))));
                            }
                            if ui.button("Edit definition").clicked() {
                                acts.push(ReportAct::NewTab(f.script()));
                            }
                            if ui.button("Delete…").clicked() {
                                acts.push(ReportAct::NewTab(format!("// Run this to remove the report.\n.drop function {}", kql::ident(&f.name))));
                            }
                        });
                    });
                    ui.add_space(6.0);
                }
            }
        });
        acts
    }
}

fn card(t: &Theme) -> egui::Frame {
    egui::Frame::NONE.fill(t.surface).stroke(Stroke::new(1.0, t.line)).corner_radius(8).inner_margin(egui::Margin::symmetric(12, 10))
}

fn badge(ui: &mut egui::Ui, t: &Theme, text: &str) {
    egui::Frame::NONE.fill(t.select).corner_radius(9).inner_margin(egui::Margin::symmetric(8, 1)).show(ui, |ui| {
        ui.label(RichText::new(text).size(12.0).color(t.ink));
    });
}

#[cfg(test)]
mod tests {
    use super::*;

    fn function(folder: &str, parameters: &str) -> FunctionInfo {
        FunctionInfo { name: "F".into(), parameters: parameters.into(), body: "{T}".into(), doc: String::new(), folder: folder.into() }
    }

    #[test]
    fn reports_are_parameterless_functions_in_a_reports_folder() {
        assert_eq!(category(&function("Reports", "()")), Some("General".into()));
        assert_eq!(category(&function("reports/Usage", "()")), Some("Usage".into()));
        assert_eq!(category(&function("Reports/Usage", "(n:long)")), None);
        assert_eq!(category(&function("Reporting", "()")), None);
        assert_eq!(category(&function("", "()")), None);
    }

    #[test]
    fn the_create_command_is_checked_and_quoted() {
        let mut form = Form { name: "Big Files".into(), query: "T | take 1".into(), ..Default::default() };
        assert!(create_command(&form).is_err());
        form.name = "BigFiles".into();
        form.category = "Usage".into();
        form.description = "Files over \"1 GB\"".into();
        assert_eq!(create_command(&form).unwrap(), ".create-or-alter function with (folder = \"Reports/Usage\", docstring = \"Files over \\\"1 GB\\\"\") BigFiles() {\nT | take 1\n}");
        form.query = ".drop table T".into();
        assert!(create_command(&form).is_err());
    }
}
