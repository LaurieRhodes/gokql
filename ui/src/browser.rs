//! A file browser drawn in the window itself, for choosing a database
//! directory or a gokql.yaml file.

use crate::config;
use crate::icons::{self, Icon};
use crate::theme::Theme;
use eframe::egui::{self, pos2, vec2, Align2, FontId, Rect, RichText, Sense};
use std::path::{Path, PathBuf};

pub enum Choice {
    Database(PathBuf),
    Config(PathBuf),
    /// A data file to read into a database.
    Data(PathBuf),
    /// A file of KQL to open in a tab.
    Query(PathBuf),
}

/// What the browser is being used to choose.
#[derive(Clone, Copy, PartialEq)]
pub enum Mode {
    Open,
    Import,
    Query,
}

/// The gokql function that reads a data file, by its extension.
pub fn source_function(path: &Path) -> Option<&'static str> {
    match path.extension()?.to_str()?.to_ascii_lowercase().as_str() {
        "csv" => Some("csv"),
        "json" => Some("json"),
        "ndjson" | "jsonl" => Some("ndjson"),
        "parquet" => Some("parquet"),
        "arrow" => Some("arrow"),
        _ => None,
    }
}

struct Item {
    name: String,
    path: PathBuf,
    dir: bool,
    database: bool,
}

pub struct Browser {
    dir: PathBuf,
    typed: String,
    items: Vec<Item>,
    selected: Option<usize>,
    error: Option<String>,
    extents: usize,
    places: Vec<(String, PathBuf)>,
    mode: Mode,
}

/// Home, the common folders in it, the filesystem root and every
/// mounted drive, as the system's own file dialogs list them.
fn places() -> Vec<(String, PathBuf)> {
    let mut out: Vec<(String, PathBuf)> = vec![("Home".into(), home())];
    for name in ["Desktop", "Documents", "Downloads"] {
        let p = home().join(name);
        if p.is_dir() {
            out.push((name.into(), p));
        }
    }
    let mut add = |label: String, p: PathBuf| {
        if p.is_dir() && !out.iter().any(|(_, q)| *q == p) {
            out.push((label, p));
        }
    };
    if cfg!(windows) {
        for letter in b'A'..=b'Z' {
            let drive = format!("{}:\\", letter as char);
            add(drive.clone(), PathBuf::from(&drive));
        }
        return out;
    }
    add("Computer".into(), PathBuf::from("/"));
    let label = |p: &Path| p.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_else(|| p.display().to_string());
    // Mounted filesystems that hold files a person keeps
    const REAL: [&str; 16] = ["ext2", "ext3", "ext4", "btrfs", "xfs", "zfs", "f2fs", "ntfs", "ntfs3", "fuseblk", "vfat", "exfat", "nfs", "nfs4", "cifs", "smb3"];
    if let Ok(mounts) = std::fs::read_to_string("/proc/mounts") {
        for line in mounts.lines() {
            let mut f = line.split_whitespace();
            let (Some(_), Some(point), Some(kind)) = (f.next(), f.next(), f.next()) else { continue };
            let point = point.replace("\\040", " ");
            if !REAL.contains(&kind) || point == "/" || point.starts_with("/boot") || point.starts_with("/snap") || point.starts_with("/var/") {
                continue;
            }
            let p = PathBuf::from(point);
            add(label(&p), p);
        }
    }
    // Places where removable and extra drives appear
    let user = std::env::var("USER").unwrap_or_default();
    for parent in [format!("/media/{user}"), format!("/run/media/{user}"), "/mnt".to_string(), "/Volumes".to_string()] {
        if let Ok(entries) = std::fs::read_dir(&parent) {
            for e in entries.flatten() {
                let p = e.path();
                if p.is_dir() && std::fs::read_dir(&p).is_ok_and(|mut d| d.next().is_some()) {
                    add(label(&p), p);
                }
            }
        }
    }
    out
}

fn file_choice(mode: Mode, p: PathBuf) -> Choice {
    match mode {
        Mode::Open => Choice::Config(p),
        Mode::Import => Choice::Data(p),
        Mode::Query => Choice::Query(p),
    }
}

fn home() -> PathBuf {
    std::env::var_os("HOME").or_else(|| std::env::var_os("USERPROFILE")).map(PathBuf::from).unwrap_or_else(|| PathBuf::from("/"))
}

impl Browser {
    pub fn new(start: Option<&Path>, mode: Mode) -> Self {
        let mut b = Self { mode, dir: PathBuf::new(), typed: String::new(), items: vec![], selected: None, error: None, extents: 0, places: places() };
        let start = start.filter(|p| p.is_dir()).map(Path::to_path_buf).unwrap_or_else(home);
        b.go(start);
        b
    }

    fn go(&mut self, dir: PathBuf) {
        let entries = match std::fs::read_dir(&dir) {
            Ok(e) => e,
            Err(e) => {
                self.error = Some(format!("{}: {e}", dir.display()));
                return;
            }
        };
        self.error = None;
        self.selected = None;
        self.items.clear();
        self.extents = 0;
        for e in entries.flatten() {
            let path = e.path();
            let name = e.file_name().to_string_lossy().to_string();
            let is_dir = path.is_dir();
            if path.extension().is_some_and(|x| x == "vtx") {
                self.extents += 1;
                continue;
            }
            let wanted = match self.mode {
                Mode::Open => path.extension().is_some_and(|x| x == "yaml" || x == "yml"),
                Mode::Import => source_function(&path).is_some(),
                Mode::Query => path.extension().is_some_and(|x| x == "kql" || x == "csl" || x == "txt"),
            };
            if name.starts_with('.') || !(is_dir || wanted) {
                continue;
            }
            self.items.push(Item { database: is_dir && config::is_database(&path), name, path, dir: is_dir });
        }
        self.items.sort_by(|a, b| b.dir.cmp(&a.dir).then(a.name.to_lowercase().cmp(&b.name.to_lowercase())));
        self.typed = dir.display().to_string();
        self.dir = dir;
    }

    /// Draws the window. Returns the choice once made; `open` goes false
    /// when the window is closed either way.
    pub fn show(&mut self, ctx: &egui::Context, t: &Theme, open: &mut bool) -> Option<Choice> {
        let mut choice = None;
        let mut keep = true;
        egui::Window::new(match self.mode {
            Mode::Open => "Open a database or a gokql.yaml file",
            Mode::Import => "Choose a data file to import",
            Mode::Query => "Open a query file",
        }).collapsible(false).open(&mut keep).resizable(false).anchor(Align2::CENTER_CENTER, vec2(0.0, 0.0)).show(ctx, |ui| {
            ui.horizontal(|ui| {
                if ui.button("Up").clicked() {
                    if let Some(p) = self.dir.parent().map(Path::to_path_buf) {
                        self.go(p);
                    }
                }
                if ui.button("Home").clicked() {
                    self.go(home());
                }
                let resp = ui.add(egui::TextEdit::singleline(&mut self.typed).desired_width(f32::INFINITY).margin(egui::Margin::symmetric(8, 5)));
                if resp.lost_focus() && ui.input(|i| i.key_pressed(egui::Key::Enter)) {
                    let p = PathBuf::from(self.typed.trim());
                    if p.is_dir() {
                        self.go(p);
                    } else if p.is_file() {
                        choice = Some(file_choice(self.mode, p));
                    } else {
                        self.error = Some("There is no such directory.".into());
                    }
                }
            });
            if let Some(e) = &self.error {
                ui.colored_label(t.error, e);
            }
            if self.extents > 0 {
                ui.label(RichText::new(format!("This directory is a gokql database ({} extent files).", self.extents)).color(t.ink2));
            }
            ui.separator();
            let mut enter = None;
            ui.horizontal_top(|ui| {
            ui.set_height(326.0);
            ui.vertical(|ui| {
                ui.set_width(160.0);
                ui.label(RichText::new("PLACES").font(Theme::bold(11.0)).color(t.ink2));
                egui::ScrollArea::vertical().id_salt("places").auto_shrink([false, false]).max_height(300.0).show(ui, |ui| {
                    ui.spacing_mut().item_spacing.y = 1.0;
                    for (i, (label, path)) in self.places.iter().enumerate() {
                        let (rect, resp) = ui.allocate_exact_size(vec2(ui.available_width(), 26.0), Sense::click());
                        let here = self.dir == *path;
                        if here {
                            ui.painter().rect_filled(rect, 6.0, t.select);
                        } else if resp.hovered() {
                            ui.painter().rect_filled(rect, 6.0, t.hover);
                        }
                        let _ = i;
                        let icon = if path.starts_with(home()) { Icon::Folder } else { Icon::Drive };
                        icons::paint(ui.painter(), Rect::from_center_size(pos2(rect.left() + 14.0, rect.center().y), vec2(14.0, 14.0)), icon, 12.0, t.ink2);
                        ui.painter().with_clip_rect(rect).text(pos2(rect.left() + 28.0, rect.center().y), Align2::LEFT_CENTER, label, FontId::proportional(13.5), t.ink);
                        if resp.on_hover_text(path.display().to_string()).clicked() {
                            enter = Some(path.clone());
                        }
                    }
                });
            });
            ui.separator();
            ui.vertical(|ui| {
            ui.set_width(540.0);
            egui::ScrollArea::vertical().id_salt("files").auto_shrink([false, false]).max_height(318.0).show(ui, |ui| {
                ui.spacing_mut().item_spacing.y = 1.0;
                if self.items.is_empty() {
                    ui.label(RichText::new(match self.mode {
                        Mode::Open => "No directories or .yaml files here.",
                        Mode::Import => "No directories or csv, json, ndjson, parquet or arrow files here.",
                        Mode::Query => "No directories or .kql, .csl or .txt files here.",
                    }).color(t.ink3));
                }
                for (i, item) in self.items.iter().enumerate() {
                    let (rect, resp) = ui.allocate_exact_size(vec2(ui.available_width(), 26.0), Sense::click());
                    if self.selected == Some(i) {
                        ui.painter().rect_filled(rect, 6.0, t.select);
                    } else if resp.hovered() {
                        ui.painter().rect_filled(rect, 6.0, t.hover);
                    }
                    let icon = if item.database { Icon::Database } else if item.dir { Icon::Folder } else { Icon::Settings };
                    icons::paint(ui.painter(), Rect::from_center_size(pos2(rect.left() + 16.0, rect.center().y), vec2(14.0, 14.0)), icon, 12.0, if item.database { t.accent } else { t.ink2 });
                    ui.painter().text(pos2(rect.left() + 32.0, rect.center().y), Align2::LEFT_CENTER, &item.name, FontId::proportional(13.5), t.ink);
                    let note = if item.database { "database" } else if item.dir { "" } else { match self.mode { Mode::Import => "data file", Mode::Query => "query", Mode::Open => "config" } };
                    ui.painter().text(pos2(rect.right() - 8.0, rect.center().y), Align2::RIGHT_CENTER, note, FontId::proportional(11.5), t.ink3);
                    if resp.double_clicked() {
                        if item.dir {
                            // a database directory is entered too: its gokql.yaml is inside
                            enter = Some(item.path.clone());
                        } else {
                            choice = Some(file_choice(self.mode, item.path.clone()));
                        }
                    } else if resp.clicked() {
                        self.selected = Some(i);
                    }
                }
            });
            });
            });
            if let Some(p) = enter.take() {
                self.go(p);
            }
            ui.separator();
            ui.horizontal(|ui| {
                let picked = self.selected.and_then(|i| self.items.get(i));
                let label = match picked {
                    Some(i) if !i.dir && self.mode == Mode::Import => "Import this file",
                    Some(i) if !i.dir && self.mode == Mode::Query => "Open this file",
                    Some(i) if !i.dir => "Open config",
                    Some(i) if !i.database => "Open directory",
                    Some(_) => "Open database",
                    None => "Open",
                };
                if ui.add_enabled(picked.is_some(), egui::Button::new(label)).clicked() {
                    if let Some(i) = picked {
                        if !i.dir {
                            choice = Some(file_choice(self.mode, i.path.clone()));
                        } else if i.database {
                            choice = Some(Choice::Database(i.path.clone()));
                        } else {
                            enter = Some(i.path.clone());
                        }
                    }
                }
                let here = if self.extents > 0 { "Open this database" } else { "Use this directory as a database" };
                if self.mode == Mode::Open && ui.button(here).on_hover_text("An empty directory becomes a new database when the first table is written to it").clicked() {
                    choice = Some(Choice::Database(self.dir.clone()));
                }
                ui.with_layout(egui::Layout::right_to_left(egui::Align::Center), |ui| {
                    if ui.button("Cancel").clicked() {
                        *open = false;
                    }
                });
            });
            if let Some(p) = enter {
                self.go(p);
            }
        });
        if !keep || choice.is_some() {
            *open = false;
        }
        choice
    }
}
