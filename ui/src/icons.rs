//! Small line icons drawn with the painter, so no icon font is needed.

use eframe::egui::{self, pos2, vec2, Color32, Pos2, Rect, Stroke};

#[derive(Clone, Copy, PartialEq)]
pub enum Icon {
    Query,
    Settings,
    Help,
    Database,
    Table,
    Folder,
    Function,
    Cluster,
    Report,
    Drive,
    Sidebar,
    Snippet,
    History,
    Play,
    Copy,
    Download,
    Plus,
    Close,
    Refresh,
    Chevron(bool),
    Sun,
}

/// Draws an icon centred in `rect`, sized to `size` pixels.
pub fn paint(p: &egui::Painter, rect: Rect, icon: Icon, size: f32, color: Color32) {
    let c = rect.center();
    let s = size / 2.0;
    let st = Stroke::new(1.4, color);
    let at = |x: f32, y: f32| -> Pos2 { pos2(c.x + x * s, c.y + y * s) };
    let line = |a: Pos2, b: Pos2| p.line_segment([a, b], st);
    let poly = |pts: Vec<Pos2>| {
        p.add(egui::Shape::line(pts, st));
    };
    match icon {
        Icon::Query => {
            poly(vec![at(-0.8, -0.55), at(-0.15, 0.0), at(-0.8, 0.55)]);
            line(at(0.1, 0.6), at(0.85, 0.6));
        }
        Icon::Settings => {
            for (y, knob) in [(-0.6, 0.35), (0.0, -0.35), (0.6, 0.15)] {
                line(at(-0.85, y), at(0.85, y));
                p.circle_filled(at(knob, y), s * 0.24, color);
            }
        }
        Icon::Help => {
            p.circle_stroke(c, s * 0.9, st);
            p.text(c, egui::Align2::CENTER_CENTER, "?", egui::FontId::proportional(size * 0.7), color);
        }
        Icon::Database => {
            let (w, h, r) = (0.75, 0.62, 0.26);
            for y in [-h, 0.0, h] {
                let pts: Vec<Pos2> = (0..=16).map(|i| {
                    let a = std::f32::consts::PI * i as f32 / 16.0;
                    at(-w * a.cos(), y + r * a.sin())
                }).collect();
                poly(pts);
            }
            let top: Vec<Pos2> = (0..=16).map(|i| {
                let a = std::f32::consts::PI * i as f32 / 16.0;
                at(-w * a.cos(), -h - r * a.sin())
            }).collect();
            poly(top);
            line(at(-w, -h), at(-w, h));
            line(at(w, -h), at(w, h));
        }
        Icon::Table => {
            p.rect_stroke(Rect::from_center_size(c, vec2(s * 1.7, s * 1.5)), 2.0, st, egui::StrokeKind::Inside);
            line(at(-0.85, -0.2), at(0.85, -0.2));
            line(at(-0.2, -0.2), at(-0.2, 0.75));
        }
        Icon::Folder => {
            poly(vec![at(-0.85, 0.65), at(-0.85, -0.6), at(-0.25, -0.6), at(0.0, -0.3), at(0.85, -0.3), at(0.85, 0.65), at(-0.85, 0.65)]);
        }
        Icon::Function => {
            p.text(c, egui::Align2::CENTER_CENTER, "ƒ", egui::FontId::proportional(size * 1.15), color);
        }
        Icon::Cluster => {
            for (x, y) in [(0.0, -0.5), (-0.5, 0.45), (0.5, 0.45)] {
                p.circle_stroke(at(x, y), s * 0.3, st);
            }
        }
        Icon::Report => {
            line(at(-0.85, 0.8), at(0.85, 0.8));
            for (x, h) in [(-0.55, 0.3), (0.0, 0.85), (0.55, 0.55)] {
                p.rect_stroke(Rect::from_min_max(at(x - 0.17, 0.8 - h * 1.6), at(x + 0.17, 0.8)), 1.0, st, egui::StrokeKind::Inside);
            }
        }
        Icon::Drive => {
            p.rect_stroke(Rect::from_min_max(at(-0.85, -0.1), at(0.85, 0.7)), 2.0, st, egui::StrokeKind::Inside);
            poly(vec![at(-0.85, 0.0), at(-0.5, -0.7), at(0.5, -0.7), at(0.85, 0.0)]);
            p.circle_filled(at(0.5, 0.3), s * 0.12, color);
        }
        Icon::Sidebar => {
            p.rect_stroke(Rect::from_center_size(c, vec2(s * 1.8, s * 1.5)), 2.5, st, egui::StrokeKind::Inside);
            line(at(-0.3, -0.75), at(-0.3, 0.75));
        }
        Icon::Snippet => {
            poly(vec![at(-0.3, -0.8), at(-0.6, -0.8), at(-0.6, -0.2), at(-0.9, 0.0), at(-0.6, 0.2), at(-0.6, 0.8), at(-0.3, 0.8)]);
            poly(vec![at(0.3, -0.8), at(0.6, -0.8), at(0.6, -0.2), at(0.9, 0.0), at(0.6, 0.2), at(0.6, 0.8), at(0.3, 0.8)]);
        }
        Icon::History => {
            p.circle_stroke(c, s * 0.85, st);
            poly(vec![at(0.0, -0.45), at(0.0, 0.05), at(0.35, 0.3)]);
        }
        Icon::Play => {
            p.add(egui::Shape::convex_polygon(vec![at(-0.5, -0.75), at(0.75, 0.0), at(-0.5, 0.75)], color, Stroke::NONE));
        }
        Icon::Copy => {
            p.rect_stroke(Rect::from_min_max(at(-0.3, -0.3), at(0.8, 0.8)), 2.0, st, egui::StrokeKind::Inside);
            poly(vec![at(-0.8, 0.35), at(-0.8, -0.8), at(0.35, -0.8)]);
        }
        Icon::Download => {
            line(at(0.0, -0.8), at(0.0, 0.3));
            poly(vec![at(-0.45, -0.1), at(0.0, 0.35), at(0.45, -0.1)]);
            poly(vec![at(-0.8, 0.35), at(-0.8, 0.8), at(0.8, 0.8), at(0.8, 0.35)]);
        }
        Icon::Plus => {
            line(at(-0.7, 0.0), at(0.7, 0.0));
            line(at(0.0, -0.7), at(0.0, 0.7));
        }
        Icon::Close => {
            line(at(-0.5, -0.5), at(0.5, 0.5));
            line(at(-0.5, 0.5), at(0.5, -0.5));
        }
        Icon::Refresh => {
            let pts: Vec<Pos2> = (0..=20).map(|i| {
                let a = 0.9 + 4.9 * i as f32 / 20.0;
                at(0.75 * a.cos(), 0.75 * a.sin())
            }).collect();
            let end = *pts.last().unwrap();
            poly(pts);
            poly(vec![pos2(end.x - s * 0.45, end.y - s * 0.05), end, pos2(end.x + s * 0.1, end.y - s * 0.5)]);
        }
        Icon::Chevron(open) => {
            if open {
                poly(vec![at(-0.5, -0.25), at(0.0, 0.3), at(0.5, -0.25)]);
            } else {
                poly(vec![at(-0.25, -0.5), at(0.3, 0.0), at(-0.25, 0.5)]);
            }
        }
        Icon::Sun => {
            p.circle_stroke(c, s * 0.38, st);
            for i in 0..8 {
                let a = std::f32::consts::TAU * i as f32 / 8.0;
                line(at(0.62 * a.cos(), 0.62 * a.sin()), at(0.92 * a.cos(), 0.92 * a.sin()));
            }
        }
    }
}

/// A square button showing one icon.
pub fn button(ui: &mut egui::Ui, icon: Icon, tip: &str, color: Color32, hover: Color32) -> egui::Response {
    let (rect, resp) = ui.allocate_exact_size(vec2(28.0, 26.0), egui::Sense::click());
    if resp.hovered() {
        ui.painter().rect_filled(rect, 6.0, hover);
    }
    paint(ui.painter(), rect, icon, 14.0, color);
    resp.on_hover_text(tip)
}
