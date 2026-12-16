//! The result grid, shared by the query view and the reports.

use crate::engine::Table;
use crate::theme::Theme;
use eframe::egui::{self, RichText, Sense};

pub enum GridEvent {
    Sort(Option<(usize, bool)>),
    /// Show the whole value of a cell (row, column).
    Cell(usize, usize),
    Select(usize, usize),
    Copy(String),
    /// Add a `where` line for this cell's value: keep only it, or leave it out.
    Filter { row: usize, col: usize, keep: bool },
}

/// One row as tab-separated text, the form spreadsheets paste.
pub fn row_text(t: &Table, r: usize) -> String {
    t.text[r].join("\t")
}

/// The shown rows with a header line, tab-separated.
pub fn all_text(t: &Table, order: &[usize]) -> String {
    let mut out = t.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>().join("\t");
    for &r in order {
        out.push('\n');
        out += &row_text(t, r).replace('\n', " ");
    }
    out
}

/// One row as a JSON object.
pub fn row_json(t: &Table, r: usize) -> String {
    let map: serde_json::Map<String, serde_json::Value> = t.columns.iter().zip(&t.rows[r]).map(|(c, v)| (c.name.clone(), v.clone())).collect();
    serde_json::to_string_pretty(&serde_json::Value::Object(map)).unwrap_or_default()
}

/// Which rows to show, and in what order.
pub fn order_rows(t: &Table, filter: &str, sort: Option<(usize, bool)>) -> Vec<usize> {
    let needle = filter.to_lowercase();
    let mut order: Vec<usize> = (0..t.rows.len()).filter(|&i| needle.is_empty() || t.text[i].iter().any(|c| c.to_lowercase().contains(&needle))).collect();
    if let Some((col, asc)) = sort {
        if col < t.columns.len() {
            let numeric = t.columns[col].numeric();
            order.sort_by(|&a, &b| {
                let ord = if numeric {
                    t.rows[a][col].as_f64().partial_cmp(&t.rows[b][col].as_f64()).unwrap_or(std::cmp::Ordering::Equal)
                } else {
                    t.text[a][col].cmp(&t.text[b][col])
                };
                if asc { ord } else { ord.reverse() }
            });
        }
    }
    order
}

/// The whole value of a cell, with JSON laid out for reading.
pub fn cell_detail(t: &Table, r: usize, c: usize) -> (String, String) {
    let v = &t.rows[r][c];
    let text = if v.is_object() || v.is_array() { serde_json::to_string_pretty(v).unwrap_or_default() } else { t.text[r][c].clone() };
    (t.columns[c].name.clone(), text)
}

/// The file types the shown rows can be saved as.
#[derive(Clone, Copy, PartialEq, Debug)]
pub enum Format {
    Csv,
    Tsv,
    Json,
    JsonLines,
    Markdown,
}

impl Format {
    pub const ALL: [Format; 5] = [Format::Csv, Format::Tsv, Format::Json, Format::JsonLines, Format::Markdown];

    pub fn label(self) -> &'static str {
        match self {
            Format::Csv => "CSV (comma-separated)",
            Format::Tsv => "TSV (tab-separated)",
            Format::Json => "JSON (one array)",
            Format::JsonLines => "JSON lines (one row per line)",
            Format::Markdown => "Markdown table",
        }
    }

    pub fn extension(self) -> &'static str {
        match self {
            Format::Csv => "csv",
            Format::Tsv => "tsv",
            Format::Json => "json",
            Format::JsonLines => "jsonl",
            Format::Markdown => "md",
        }
    }
}

/// The shown rows as the text of a file of the given type.
pub fn render(t: &Table, order: &[usize], format: Format) -> String {
    let object = |r: usize| serde_json::Value::Object(t.columns.iter().zip(&t.rows[r]).map(|(c, v)| (c.name.clone(), v.clone())).collect());
    match format {
        Format::Csv => {
            let quote = |s: &str| if s.contains([',', '"', '\n', '\r']) { format!("\"{}\"", s.replace('"', "\"\"")) } else { s.to_string() };
            let mut out = t.columns.iter().map(|c| quote(&c.name)).collect::<Vec<_>>().join(",") + "\r\n";
            for &r in order {
                out += &(t.text[r].iter().map(|c| quote(c)).collect::<Vec<_>>().join(",") + "\r\n");
            }
            out
        }
        Format::Tsv => {
            let flat = |s: &str| s.replace(['\t', '\n', '\r'], " ");
            let mut out = t.columns.iter().map(|c| flat(&c.name)).collect::<Vec<_>>().join("\t") + "\n";
            for &r in order {
                out += &(t.text[r].iter().map(|c| flat(c)).collect::<Vec<_>>().join("\t") + "\n");
            }
            out
        }
        Format::Json => serde_json::to_string_pretty(&order.iter().map(|&r| object(r)).collect::<Vec<_>>()).unwrap_or_default() + "\n",
        Format::JsonLines => order.iter().map(|&r| serde_json::to_string(&object(r)).unwrap_or_default() + "\n").collect(),
        Format::Markdown => {
            let flat = |s: &str| s.replace('|', "\\|").replace(['\n', '\r'], " ");
            let mut out = format!("| {} |\n", t.columns.iter().map(|c| flat(&c.name)).collect::<Vec<_>>().join(" | "));
            out += &format!("|{}\n", t.columns.iter().map(|c| if c.numeric() { " ---: |" } else { " --- |" }).collect::<String>());
            for &r in order {
                out += &format!("| {} |\n", t.text[r].iter().map(|c| flat(c)).collect::<Vec<_>>().join(" | "));
            }
            out
        }
    }
}

/// Writes the shown rows into the export folder (Downloads, or home, when
/// none is set) and returns a line saying where.
pub fn save(t: &Table, order: &[usize], name: &str, folder: &str, format: Format) -> String {
    let home = std::env::var_os("HOME").or_else(|| std::env::var_os("USERPROFILE")).map(std::path::PathBuf::from).unwrap_or_default();
    let chosen = std::path::PathBuf::from(folder.trim());
    let dir = if !folder.trim().is_empty() && chosen.is_dir() { chosen } else if home.join("Downloads").is_dir() { home.join("Downloads") } else { home };
    let stamp = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0);
    let safe: String = name.chars().map(|c| if c.is_ascii_alphanumeric() { c } else { '_' }).collect();
    let path = dir.join(format!("gokql-{safe}-{stamp}.{}", format.extension()));
    match std::fs::write(&path, render(t, order, format)) {
        Ok(()) => format!("Saved {} rows to {}", order.len(), path.display()),
        Err(e) => format!("Could not save {}: {e}", path.display()),
    }
}

pub fn show(ui: &mut egui::Ui, t: &Theme, table: &Table, order: &[usize], sort: Option<(usize, bool)>, selected: Option<(usize, usize)>) -> Option<GridEvent> {
    use egui_extras::{Column, TableBuilder};
    let mut event = None;
    let mono = Theme::mono(12.5);
    egui::ScrollArea::horizontal().auto_shrink([false, false]).show(ui, |ui| {
        let ui_ctx = ui.ctx().clone();
        let mut builder = TableBuilder::new(ui).striped(true).resizable(true).cell_layout(egui::Layout::left_to_right(egui::Align::Center));
        // The row-number column: as wide as its largest number.
        let digits = ui_ctx.fonts_mut(|f| f.layout_no_wrap(order.len().max(1).to_string(), mono.clone(), egui::Color32::WHITE).size().x);
        builder = builder.column(Column::exact(digits + 10.0));
        for (ci, c) in table.columns.iter().enumerate() {
            // As wide as the header or the widest of the first screens of rows, measured
            // in the fonts they are drawn in, and no wider.
            let measure = |text: &str, font: egui::FontId| ui_ctx.fonts_mut(|f| f.layout_no_wrap(text.to_string(), font, egui::Color32::WHITE).size().x);
            let head = measure(&c.name, Theme::bold(13.0)) + measure(&c.kind, egui::FontId::proportional(11.5)) + 22.0;
            let body = order.iter().take(50).map(|&r| measure(table.text[r][ci].lines().next().unwrap_or(""), mono.clone())).fold(0.0_f32, f32::max);
            let null = if order.iter().take(50).any(|&r| table.rows[r][ci].is_null()) { measure("null", mono.clone()) } else { 0.0 };
            let width = (head.max(body + 14.0).max(null + 14.0)).clamp(36.0, 520.0);
            builder = builder.column(Column::initial(width).at_least(40.0).clip(true).resizable(true));
        }
        builder
            .header(30.0, |mut header| {
                header.col(|_| {});
                for (i, c) in table.columns.iter().enumerate() {
                    header.col(|ui| {
                        let arrow = match sort {
                            Some((s, true)) if s == i => "  ▲",
                            Some((s, false)) if s == i => "  ▼",
                            _ => "",
                        };
                        let resp = ui.add(egui::Button::new(RichText::new(format!("{}{arrow}", c.name)).font(Theme::bold(13.0))).frame(false)).on_hover_text("Sort");
                        ui.label(RichText::new(&c.kind).size(11.5).color(t.ink3));
                        if resp.clicked() {
                            event = Some(GridEvent::Sort(match sort {
                                Some((s, true)) if s == i => Some((i, false)),
                                Some((s, false)) if s == i => None,
                                _ => Some((i, true)),
                            }));
                        }
                        resp.context_menu(|ui| {
                            if ui.button("Sort ascending").clicked() {
                                event = Some(GridEvent::Sort(Some((i, true))));
                                ui.close();
                            }
                            if ui.button("Sort descending").clicked() {
                                event = Some(GridEvent::Sort(Some((i, false))));
                                ui.close();
                            }
                            if ui.button("Clear sorting").clicked() {
                                event = Some(GridEvent::Sort(None));
                                ui.close();
                            }
                            ui.separator();
                            if ui.button("Copy column name").clicked() {
                                event = Some(GridEvent::Copy(c.name.clone()));
                                ui.close();
                            }
                            if ui.button("Copy column values").clicked() {
                                event = Some(GridEvent::Copy(order.iter().map(|&r| table.text[r][i].clone()).collect::<Vec<_>>().join("\n")));
                                ui.close();
                            }
                        });
                    });
                }
            })
            .body(|body| {
                body.rows(25.0, order.len(), |mut row| {
                    let n = row.index();
                    let r = order[n];
                    row.col(|ui| {
                        ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| ui.label(RichText::new((n + 1).to_string()).font(mono.clone()).color(t.ink3)));
                    });
                    for (ci, c) in table.columns.iter().enumerate() {
                        row.col(|ui| {
                            if selected == Some((r, ci)) {
                                ui.painter().rect_filled(ui.max_rect().expand2(egui::vec2(4.0, 0.0)), 0.0, t.select);
                            }
                            let cell = &table.text[r][ci];
                            let resp = if table.rows[r][ci].is_null() {
                                ui.add(egui::Label::new(RichText::new("null").font(mono.clone()).italics().color(t.ink3)).sense(Sense::click()))
                            } else if c.numeric() {
                                ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| ui.add(egui::Label::new(RichText::new(cell).font(mono.clone())).sense(Sense::click()))).inner
                            } else {
                                ui.add(egui::Label::new(RichText::new(cell).font(mono.clone())).truncate().sense(Sense::click()))
                            };
                            if resp.double_clicked() {
                                event = Some(GridEvent::Cell(r, ci));
                            } else if resp.clicked() || resp.secondary_clicked() {
                                event = Some(GridEvent::Select(r, ci));
                            }
                            resp.context_menu(|ui| {
                                let mut item = |ui: &mut egui::Ui, label: &str, e: GridEvent| {
                                    if ui.button(label).clicked() {
                                        event = Some(e);
                                        ui.close();
                                    }
                                };
                                item(ui, "Copy cell", GridEvent::Copy(cell.clone()));
                                item(ui, "Copy row", GridEvent::Copy(row_text(table, r)));
                                item(ui, "Copy row as JSON", GridEvent::Copy(row_json(table, r)));
                                item(ui, "Copy all rows with headers", GridEvent::Copy(all_text(table, order)));
                                ui.separator();
                                let filterable = table.rows[r][ci].is_null() || crate::kql::literal(&table.rows[r][ci], &c.kind).is_some();
                                if filterable {
                                    item(ui, "Filter to this value", GridEvent::Filter { row: r, col: ci, keep: true });
                                    item(ui, "Exclude this value", GridEvent::Filter { row: r, col: ci, keep: false });
                                    ui.separator();
                                }
                                item(ui, "Show the whole value", GridEvent::Cell(r, ci));
                            });
                        });
                    }
                });
            });
    });
    event
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::engine::Column;
    use serde_json::json;

    fn sample() -> Table {
        Table {
            name: "T".into(),
            columns: vec![Column { name: "Name".into(), kind: "string".into() }, Column { name: "N".into(), kind: "long".into() }],
            rows: vec![vec![json!("a,b"), json!(1)], vec![json!("c|d"), json!(2)]],
            text: vec![vec!["a,b".into(), "1".into()], vec!["c|d".into(), "2".into()]],
        }
    }

    #[test]
    fn renders_each_format() {
        let t = sample();
        assert_eq!(render(&t, &[0, 1], Format::Csv), "Name,N\r\n\"a,b\",1\r\nc|d,2\r\n");
        assert_eq!(render(&t, &[1], Format::Tsv), "Name\tN\nc|d\t2\n");
        assert_eq!(render(&t, &[0, 1], Format::JsonLines), "{\"Name\":\"a,b\",\"N\":1}\n{\"Name\":\"c|d\",\"N\":2}\n");
        let parsed: serde_json::Value = serde_json::from_str(&render(&t, &[1, 0], Format::Json)).unwrap();
        assert_eq!(parsed, json!([{"Name": "c|d", "N": 2}, {"Name": "a,b", "N": 1}]));
        assert_eq!(render(&t, &[1], Format::Markdown), "| Name | N |\n| --- | ---: |\n| c\\|d | 2 |\n");
    }
}
