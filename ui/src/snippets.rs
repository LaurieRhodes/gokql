//! Snippets: reusable pieces of KQL with blanks to fill in.
//!
//! A blank is written `{{name}}`, or `{{name=default}}`. When a snippet
//! is inserted, each blank is asked for once. Blanks named for a table
//! or a column offer the names of the current database, so a snippet
//! becomes a runnable query in two clicks.

use crate::engine::TableInfo;
use crate::theme::Theme;
use eframe::egui::{self, Color32, RichText, Stroke};
use serde::{Deserialize, Serialize};

#[derive(Serialize, Deserialize, Clone, Default, PartialEq)]
pub struct Snippet {
    pub name: String,
    #[serde(default)]
    pub description: String,
    pub text: String,
    /// The group it is listed under; empty for none.
    #[serde(default)]
    pub tag: String,
}

/// The forms behind "Create a function…" and "Create a table…" in the
/// tree: (name, text).
pub const TEMPLATES: &[(&str, &str)] = &[
    ("Create a table with rows", ".set-or-append {{new table=NewTable}} <| datatable(Name:string, Value:long)\n[\n    \"first\", 1,\n    \"second\", 2\n]"),
    ("Store a function", ".create-or-alter function with (docstring = \"{{what it returns=What it returns}}\") {{name=MyFunction}}() {\n    {{table}}\n    | take 10\n}"),
];

#[derive(Clone, Debug, PartialEq)]
pub struct Field {
    pub name: String,
    pub default: String,
}

/// The blanks of a snippet, each once, in the order they appear.
pub fn fields(text: &str) -> Vec<Field> {
    let mut out: Vec<Field> = vec![];
    let mut rest = text;
    while let Some(start) = rest.find("{{") {
        let Some(len) = rest[start + 2..].find("}}") else { break };
        let inner = &rest[start + 2..start + 2 + len];
        let (name, default) = inner.split_once('=').unwrap_or((inner, ""));
        let name = name.trim().to_string();
        if !name.is_empty() && !name.contains('\n') && !out.iter().any(|f| f.name == name) {
            out.push(Field { name, default: default.trim().to_string() });
        }
        rest = &rest[start + 2 + len + 2..];
    }
    out
}

/// The snippet with its blanks replaced.
pub fn fill(text: &str, values: &[(String, String)]) -> String {
    let mut out = String::new();
    let mut rest = text;
    while let Some(start) = rest.find("{{") {
        let Some(len) = rest[start + 2..].find("}}") else { break };
        let inner = &rest[start + 2..start + 2 + len];
        let name = inner.split_once('=').map(|(n, _)| n).unwrap_or(inner).trim();
        out.push_str(&rest[..start]);
        match values.iter().find(|(n, _)| n == name) {
            Some((_, v)) => out.push_str(v),
            None => out.push_str(&rest[start..start + len + 4]),
        }
        rest = &rest[start + 2 + len + 2..];
    }
    out + rest
}

#[derive(PartialEq, Clone, Copy)]
enum Kind {
    Table,
    NewName,
    Column,
    Time,
    Number,
    Text,
}

fn kind(name: &str) -> Kind {
    let n = name.to_ascii_lowercase();
    if n.starts_with("new ") || n == "name" {
        Kind::NewName
    } else if n == "table" || n.ends_with(" table") {
        Kind::Table
    } else if n == "time" {
        Kind::Time
    } else if n == "number" {
        Kind::Number
    } else if matches!(n.as_str(), "column" | "key" | "source" | "target") {
        Kind::Column
    } else {
        Kind::Text
    }
}

/// A snippet on its way into the editor, with its blanks being filled.
pub struct Fill {
    title: String,
    text: String,
    values: Vec<(String, String)>,
}

impl Fill {
    /// None when the snippet has no blanks and can go straight in.
    pub fn start(title: &str, text: &str, tables: &[TableInfo]) -> Option<Self> {
        let found = fields(text);
        if found.is_empty() {
            return None;
        }
        let mut fill = Self { title: title.to_string(), text: text.to_string(), values: vec![] };
        for f in found {
            let mut value = f.default.clone();
            if value.is_empty() && kind(&f.name) == Kind::Table {
                // Prefer a table that has the kinds of column the snippet needs.
                let needs_time = text.contains("{{time}}");
                let needs_number = text.contains("{{number}}");
                let fits = |t: &&TableInfo| (!needs_time || t.columns.iter().any(|c| c.kind == "datetime")) && (!needs_number || t.columns.iter().any(|c| c.numeric()));
                value = tables.iter().find(fits).or(tables.first()).map(|t| t.name.clone()).unwrap_or_default();
            }
            fill.values.push((f.name, value));
        }
        // Columns start on a fitting column of the first table chosen.
        for i in 0..fill.values.len() {
            if fill.values[i].1.is_empty() {
                let options = fill.options(i, tables);
                // A key or a column to group by is most often text.
                let text_column = fill.table(tables).and_then(|t| t.columns.iter().find(|c| c.kind == "string" && options.contains(&c.name))).map(|c| c.name.clone());
                let choice = if kind(&fill.values[i].0) == Kind::Column { text_column.or(options.first().cloned()) } else { options.first().cloned() };
                if let Some(first) = choice {
                    fill.values[i].1 = first;
                }
            }
        }
        Some(fill)
    }

    fn table<'a>(&self, tables: &'a [TableInfo]) -> Option<&'a TableInfo> {
        let chosen = self.values.iter().find(|(n, _)| kind(n) == Kind::Table).map(|(_, v)| v.as_str())?;
        tables.iter().find(|t| t.name == chosen)
    }

    /// The names a blank can take from the database, if it is that kind.
    fn options(&self, i: usize, tables: &[TableInfo]) -> Vec<String> {
        let k = kind(&self.values[i].0);
        match k {
            Kind::Table => tables.iter().map(|t| t.name.clone()).collect(),
            Kind::Column | Kind::Time | Kind::Number => self
                .table(tables)
                .map(|t| {
                    t.columns
                        .iter()
                        .filter(|c| match k {
                            Kind::Time => c.kind == "datetime",
                            Kind::Number => c.numeric(),
                            _ => true,
                        })
                        .map(|c| c.name.clone())
                        .collect()
                })
                .unwrap_or_default(),
            _ => vec![],
        }
    }

    pub fn result(&self) -> String {
        // A blank left empty stays visible as a blank.
        let quoted: Vec<(String, String)> = self.values.iter().filter(|(_, v)| !v.trim().is_empty()).map(|(n, v)| (n.clone(), if matches!(kind(n), Kind::Table | Kind::Column | Kind::Time | Kind::Number | Kind::NewName) { crate::kql::ident(v) } else { v.clone() })).collect();
        fill(&self.text, &quoted)
    }

    /// Draws the form. Some(true) to insert, Some(false) when cancelled.
    pub fn show(&mut self, ctx: &egui::Context, t: &Theme, tables: &[TableInfo]) -> Option<bool> {
        let mut decided = None;
        egui::Window::new(self.title.clone()).collapsible(false).resizable(false).anchor(egui::Align2::CENTER_CENTER, egui::vec2(0.0, 0.0)).show(ctx, |ui| {
            ui.set_width(520.0);
            egui::Grid::new("fill").num_columns(2).spacing([16.0, 8.0]).show(ui, |ui| {
                for i in 0..self.values.len() {
                    let options = self.options(i, tables);
                    let (name, value) = &mut self.values[i];
                    ui.label(RichText::new(name.as_str()).color(t.ink2));
                    if options.is_empty() {
                        ui.add(egui::TextEdit::singleline(value).desired_width(300.0));
                    } else {
                        egui::ComboBox::from_id_salt(("fill", i)).selected_text(value.clone()).width(300.0).show_ui(ui, |ui| {
                            for o in &options {
                                ui.selectable_value(value, o.clone(), o);
                            }
                        });
                    }
                    ui.end_row();
                    // A new table choice makes the column choices stale.
                    if kind(&self.values[i].0) == Kind::Table {
                        for j in 0..self.values.len() {
                            let opts = self.options(j, tables);
                            if !opts.is_empty() && !opts.contains(&self.values[j].1) {
                                self.values[j].1 = opts[0].clone();
                            }
                        }
                    }
                }
            });
            ui.add_space(4.0);
            code_block(ui, t, &self.result());
            ui.add_space(4.0);
            ui.horizontal(|ui| {
                let missing: Vec<&str> = self.values.iter().filter(|(_, v)| v.trim().is_empty()).map(|(n, _)| n.as_str()).collect();
                if ui.add_enabled(missing.is_empty(), egui::Button::new(RichText::new("Insert").font(Theme::bold(13.5)).color(Color32::WHITE)).fill(t.accent)).clicked() {
                    decided = Some(true);
                }
                if ui.button("Cancel").clicked() || ui.input(|i| i.key_pressed(egui::Key::Escape)) {
                    decided = Some(false);
                }
                if let Some(first) = missing.first() {
                    let why = match (kind(first), self.table(tables)) {
                        (Kind::Time, Some(tb)) => format!("{} has no datetime column.", tb.name),
                        (Kind::Number, Some(tb)) => format!("{} has no numeric column.", tb.name),
                        _ => format!("Fill in {first}."),
                    };
                    ui.label(RichText::new(why).color(t.ink2));
                }
            });
        });
        decided
    }
}

fn code_block(ui: &mut egui::Ui, t: &Theme, text: &str) {
    egui::Frame::NONE.fill(t.chrome).stroke(Stroke::new(1.0, t.line)).corner_radius(6).inner_margin(10).show(ui, |ui| {
        ui.set_width(ui.available_width());
        let job = crate::kql::highlight(text, Theme::mono(12.5), &t.code);
        ui.label(job);
    });
}

pub enum SnippetAct {
    /// Put this snippet (name, text) into the query editor.
    Insert(String, String),
    Copy(String),
    Changed,
}

pub struct SnippetsView {
    pick: usize,
    search: String,
}

impl Default for SnippetsView {
    fn default() -> Self {
        Self { pick: 0, search: String::new() }
    }
}

/// The groups in use, in alphabetical order.
pub fn tags(mine: &[Snippet]) -> Vec<String> {
    let set: std::collections::BTreeSet<String> = mine.iter().map(|s| s.tag.trim().to_string()).filter(|t| !t.is_empty()).collect();
    set.into_iter().collect()
}

impl SnippetsView {
    /// Opens the view on a new snippet holding this text.
    pub fn add(&mut self, mine: &mut Vec<Snippet>, text: String) {
        let n = (1..).find(|n| !mine.iter().any(|s| s.name == format!("My snippet {n}"))).unwrap_or(1);
        mine.push(Snippet { name: format!("My snippet {n}"), description: String::new(), text, tag: String::new() });
        self.pick = mine.len() - 1;
        self.search.clear();
    }

    pub fn show(&mut self, ui: &mut egui::Ui, t: &Theme, mine: &mut Vec<Snippet>) -> Vec<SnippetAct> {
        let mut acts = vec![];
        ui.add_space(8.0);
        ui.horizontal(|ui| {
            ui.label(RichText::new("Snippets").font(Theme::bold(18.0)));
            ui.label(RichText::new("Pieces of KQL you reuse. Ctrl+K inserts one from the query editor.").color(t.ink2));
        });
        ui.add_space(6.0);
        let height = ui.available_height();
        ui.horizontal_top(|ui| {
            ui.set_height(height);
            // The list
            ui.vertical(|ui| {
                ui.set_width(300.0);
                ui.horizontal(|ui| {
                    ui.add(egui::TextEdit::singleline(&mut self.search).hint_text("Search").desired_width(190.0).margin(egui::Margin::symmetric(8, 5)));
                    if ui.button("New snippet").clicked() {
                        self.add(mine, String::new());
                        acts.push(SnippetAct::Changed);
                    }
                });
                let needle = self.search.to_lowercase();
                let hit = |name: &str, text: &str| needle.is_empty() || name.to_lowercase().contains(&needle) || text.to_lowercase().contains(&needle);
                egui::ScrollArea::vertical().id_salt("snippet-list").auto_shrink([false, false]).show(ui, |ui| {
                    ui.spacing_mut().item_spacing.y = 1.0;
                    let row = |ui: &mut egui::Ui, label: &str, pick: usize, current: &mut usize| {
                        let (rect, resp) = ui.allocate_exact_size(egui::vec2(ui.available_width(), 27.0), egui::Sense::click());
                        if *current == pick {
                            ui.painter().rect_filled(rect, 6.0, t.select);
                        } else if resp.hovered() {
                            ui.painter().rect_filled(rect, 6.0, t.hover);
                        }
                        ui.painter().with_clip_rect(rect).text(rect.left_center() + egui::vec2(10.0, 0.0), egui::Align2::LEFT_CENTER, label, egui::FontId::proportional(13.5), t.ink);
                        if resp.clicked() {
                            *current = pick;
                        }
                    };
                    {
                        // Ungrouped first, then each group under its name.
                        let groups = tags(mine);
                        for group in std::iter::once(String::new()).chain(groups.iter().cloned()) {
                            let members: Vec<usize> = (0..mine.len()).filter(|&i| mine[i].tag.trim() == group && hit(&mine[i].name, &mine[i].text)).collect();
                            if members.is_empty() {
                                continue;
                            }
                            ui.add_space(6.0);
                            if !group.is_empty() {
                                ui.label(RichText::new(group.to_uppercase()).font(Theme::bold(11.0)).color(t.ink2));
                            } else if !groups.is_empty() {
                                ui.label(RichText::new("NO GROUP").font(Theme::bold(11.0)).color(t.ink3));
                            }
                            for i in members {
                                row(ui, &mine[i].name, i, &mut self.pick);
                            }
                        }
                    }
                });
            });
            ui.separator();
            // The one selected
            ui.vertical(|ui| {
                ui.set_width(ui.available_width().min(720.0));
                let i = match self.pick {
                    i if i < mine.len() => i,
                    _ if !mine.is_empty() => 0,
                    _ => {
                        ui.add_space(30.0);
                        ui.label(RichText::new("You have no snippets yet").font(Theme::bold(16.0)));
                        ui.label(RichText::new("A snippet is a query, or part of one, kept under a name. Save one from the query editor by right-clicking a statement and choosing \"Save as a snippet\", or start an empty one here.").color(t.ink2));
                        ui.add_space(8.0);
                        if ui.add(egui::Button::new(RichText::new("New snippet").font(Theme::bold(13.5)).color(Color32::WHITE)).fill(t.accent)).clicked() {
                            self.add(mine, String::new());
                            acts.push(SnippetAct::Changed);
                        }
                        return;
                    }
                };
                self.pick = i;
                let before = mine[i].clone();
                let groups = tags(mine);
                let mut delete = false;
                {
                    let s = &mut mine[i];
                    ui.add(egui::TextEdit::singleline(&mut s.name).font(Theme::bold(16.0)).hint_text("Name").desired_width(f32::INFINITY));
                    ui.horizontal(|ui| {
                        ui.label(RichText::new("Group").color(t.ink2));
                        ui.add(egui::TextEdit::singleline(&mut s.tag).hint_text("none (type a name to make one)").desired_width(240.0));
                        if !groups.is_empty() {
                            ui.menu_button("Choose", |ui| {
                                if ui.button(RichText::new("No group").color(t.ink2)).clicked() {
                                    s.tag.clear();
                                    ui.close();
                                }
                                for g in &groups {
                                    if ui.button(g).clicked() {
                                        s.tag = g.clone();
                                        ui.close();
                                    }
                                }
                            });
                        }
                    });
                    ui.add(egui::TextEdit::singleline(&mut s.description).hint_text("What it is for (optional)").desired_width(f32::INFINITY));
                    ui.add_space(4.0);
                    let font = Theme::mono(13.0);
                    let mut layouter = |ui: &egui::Ui, buf: &dyn egui::TextBuffer, _w: f32| {
                        let mut job = crate::kql::highlight(buf.as_str(), font.clone(), &t.code);
                        job.wrap.max_width = f32::INFINITY;
                        ui.fonts_mut(|f| f.layout_job(job))
                    };
                    ui.add(egui::TextEdit::multiline(&mut s.text).code_editor().hint_text("The KQL to keep").desired_rows(9).desired_width(f32::INFINITY).layouter(&mut layouter));
                    let asks: Vec<String> = fields(&s.text).into_iter().map(|f| if f.default.is_empty() { f.name } else { format!("{} (default {})", f.name, f.default) }).collect();
                    if !asks.is_empty() {
                        ui.label(RichText::new(format!("Asks for: {}", asks.join(", "))).color(t.ink2));
                    }
                    ui.add_space(6.0);
                    ui.horizontal(|ui| {
                        if ui.add_enabled(!s.text.trim().is_empty(), egui::Button::new(RichText::new("Insert into the query").font(Theme::bold(13.5)).color(Color32::WHITE)).fill(t.accent)).clicked() {
                            acts.push(SnippetAct::Insert(s.name.clone(), s.text.clone()));
                        }
                        if ui.button("Copy").clicked() {
                            acts.push(SnippetAct::Copy(s.text.clone()));
                        }
                        if ui.button("Delete").clicked() {
                            delete = true;
                        }
                        ui.label(RichText::new("Changes are kept as you type.").color(t.ink3));
                    });
                }
                if delete {
                    mine.remove(i);
                    self.pick = i.saturating_sub(1);
                    acts.push(SnippetAct::Changed);
                } else if mine[i] != before {
                    acts.push(SnippetAct::Changed);
                }
                ui.add_space(12.0);
                egui::CollapsingHeader::new("Optional: blanks to fill in when it is inserted").id_salt("blanks-help").show(ui, |ui| {
                    ui.label(RichText::new("Write {{name}} where a value should be asked for, or {{name=default}} to suggest one. A snippet without blanks is inserted as written.").color(t.ink2));
                    ui.label(RichText::new("{{table}} offers the tables of the current database. {{column}}, {{key}}, {{time}} and {{number}} offer the columns of the chosen table; time offers only datetime columns and number only numeric ones.").color(t.ink2));
                });
            });
        });
        acts
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::engine::Column;

    #[test]
    fn blanks_are_found_once_and_filled() {
        let text = "{{table}}\n| where {{time}} > ago({{span=1d}})\n| project {{time}}";
        assert_eq!(fields(text), vec![Field { name: "table".into(), default: "".into() }, Field { name: "time".into(), default: "".into() }, Field { name: "span".into(), default: "1d".into() }]);
        let values = vec![("table".to_string(), "Events".to_string()), ("time".to_string(), "Time".to_string()), ("span".to_string(), "7d".to_string())];
        assert_eq!(fill(text, &values), "Events\n| where Time > ago(7d)\n| project Time");
        assert_eq!(fill("a {{unknown}} b {{", &values), "a {{unknown}} b {{");
    }

    #[test]
    fn every_template_has_well_formed_blanks() {
        for (name, text) in TEMPLATES {
            assert_eq!(text.matches("{{").count(), text.matches("}}").count(), "{name}");
        }
    }

    #[test]
    fn a_fill_starts_on_names_from_the_database() {
        let tables = vec![TableInfo { name: "Events".into(), rows: 1, columns: vec![Column { name: "User".into(), kind: "string".into() }, Column { name: "When".into(), kind: "datetime".into() }, Column { name: "Bytes".into(), kind: "long".into() }] }];
        let fill = Fill::start("x", "{{table}}\n| summarize arg_max({{time}}, *) by {{key}}\n| top 1 by {{number}}", &tables).unwrap();
        assert_eq!(fill.result(), "Events\n| summarize arg_max(When, *) by User\n| top 1 by Bytes");
        assert!(Fill::start("x", "T | take 1", &tables).is_none());
        // A table without the needed kind of column is passed over.
        let mut two = vec![TableInfo { name: "Edges".into(), rows: 1, columns: vec![Column { name: "Src".into(), kind: "string".into() }] }];
        two.extend(tables.clone());
        let fill = Fill::start("x", "{{table}} | where {{time}} > ago(1d)", &two).unwrap();
        assert_eq!(fill.result(), "Events | where When > ago(1d)");
        let fill = Fill::start("x", "{{table}} | where {{time}} > ago(1d)", &two[..1]).unwrap();
        assert_eq!(fill.result(), "Edges | where {{time}} > ago(1d)");
    }
}
