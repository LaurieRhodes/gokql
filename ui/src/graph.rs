//! A node-link view of a result table whose rows are edges: one column
//! names the source, another the target.

use crate::engine::Table;
use crate::theme::Theme;
use eframe::egui::{self, pos2, vec2, Align2, FontId, Pos2, RichText, Sense, Stroke, Vec2};
use std::collections::HashMap;

/// Above this the layout and the drawing stop being useful.
const MAX_EDGES: usize = 3000;

struct Node {
    name: String,
    pos: Vec2,
    ins: usize,
    outs: usize,
}

#[derive(Default)]
pub struct GraphView {
    key: String,
    pub src: usize,
    pub dst: usize,
    pub label: Option<usize>,
    nodes: Vec<Node>,
    edges: Vec<(usize, usize, String)>,
    truncated: bool,
    heat: f32,
    pan: Vec2,
    zoom: f32,
    /// How much wider than tall the layout is drawn, so that it fills a
    /// wide panel and the names, which run sideways, have room.
    stretch: f32,
    dragging: Option<usize>,
    /// Set once the person pans, zooms or drags; until then the view
    /// keeps the whole graph in sight.
    moved: bool,
}

/// True when a query's text and result suggest rows that are edges.
pub fn applies(csl: &str, table: Option<&Table>) -> bool {
    let lower = csl.to_ascii_lowercase();
    table.is_some_and(|t| t.columns.len() >= 2 && !t.rows.is_empty()) && (lower.contains("graph-to-table") || lower.contains("graph-match") || lower.contains("make-graph") || lower.contains("graph-shortest-paths"))
}

/// The likely source and target columns: by name, else the first two.
fn guess(table: &Table) -> (usize, usize) {
    let find = |names: &[&str]| table.columns.iter().position(|c| names.contains(&c.name.to_ascii_lowercase().as_str()));
    let src = find(&["source", "src", "from", "sourceid", "source_id"]).unwrap_or(0);
    let dst = find(&["target", "dst", "dest", "destination", "to", "targetid", "target_id"]).unwrap_or(if src == 0 { 1 } else { 0 });
    (src, dst)
}

impl GraphView {
    fn build(&mut self, table: &Table) {
        self.nodes.clear();
        self.edges.clear();
        let mut index: HashMap<String, usize> = HashMap::new();
        self.truncated = table.rows.len() > MAX_EDGES;
        for r in 0..table.rows.len().min(MAX_EDGES) {
            if table.rows[r][self.src].is_null() || table.rows[r][self.dst].is_null() {
                continue;
            }
            let mut id = |name: &str, nodes: &mut Vec<Node>| {
                *index.entry(name.to_string()).or_insert_with(|| {
                    nodes.push(Node { name: name.to_string(), pos: Vec2::ZERO, ins: 0, outs: 0 });
                    nodes.len() - 1
                })
            };
            let a = id(&table.text[r][self.src], &mut self.nodes);
            let b = id(&table.text[r][self.dst], &mut self.nodes);
            self.nodes[a].outs += 1;
            self.nodes[b].ins += 1;
            self.edges.push((a, b, self.label.map(|l| table.text[r][l].clone()).unwrap_or_default()));
        }
        // Start on a circle; the layout pulls it into shape.
        let n = self.nodes.len().max(1) as f32;
        let radius = 40.0 * n.sqrt();
        for (i, node) in self.nodes.iter_mut().enumerate() {
            let a = std::f32::consts::TAU * i as f32 / n;
            node.pos = vec2(radius * a.cos(), radius * a.sin());
        }
        self.heat = 1.0;
        self.pan = Vec2::ZERO;
        self.zoom = 1.0;
        self.stretch = 1.0;
        self.dragging = None;
        self.moved = false;
    }

    fn scale(&self) -> Vec2 {
        vec2(self.zoom * self.stretch, self.zoom)
    }

    /// One step of a force-directed layout: nodes repel, edges pull.
    fn step(&mut self) {
        let n = self.nodes.len();
        if n < 2 {
            self.heat = 0.0;
            return;
        }
        let k = 70.0_f32;
        let mut push = vec![Vec2::ZERO; n];
        for i in 0..n {
            for j in (i + 1)..n {
                let mut d = self.nodes[i].pos - self.nodes[j].pos;
                if d.length_sq() < 0.01 {
                    d = vec2(0.1 + i as f32 * 0.01, 0.1);
                }
                let f = d.normalized() * (k * k / d.length());
                push[i] += f;
                push[j] -= f;
            }
        }
        for &(a, b, _) in &self.edges {
            if a == b {
                continue;
            }
            let d = self.nodes[a].pos - self.nodes[b].pos;
            let f = d.normalized() * (d.length_sq() / k);
            push[a] -= f;
            push[b] += f;
        }
        let limit = 60.0 * self.heat;
        for (i, node) in self.nodes.iter_mut().enumerate() {
            if self.dragging == Some(i) {
                continue;
            }
            let f = push[i] - node.pos * 0.04; // a light pull to the middle
            let len = f.length();
            if len > 0.0 {
                node.pos += f / len * len.min(limit);
            }
        }
        self.heat *= 0.975;
    }

    pub fn show(&mut self, ui: &mut egui::Ui, t: &Theme, table: &Table, csl: &str) {
        let columns = table.columns.len();
        let key = format!("{csl}\n{}", table.rows.len());
        if self.key != key {
            self.key = key;
            (self.src, self.dst) = guess(table);
            self.label = (0..columns).find(|&i| i != self.src && i != self.dst && table.columns[i].kind == "string");
            self.build(table);
        }
        let before = (self.src, self.dst, self.label);
        ui.horizontal(|ui| {
            let pick = |ui: &mut egui::Ui, id: &str, value: &mut usize| {
                egui::ComboBox::from_id_salt(id).selected_text(&table.columns[*value].name).width(130.0).show_ui(ui, |ui| {
                    for (i, c) in table.columns.iter().enumerate() {
                        ui.selectable_value(value, i, &c.name);
                    }
                });
            };
            ui.label(RichText::new("From").color(t.ink2));
            pick(ui, "graph-src", &mut self.src);
            ui.label(RichText::new("to").color(t.ink2));
            pick(ui, "graph-dst", &mut self.dst);
            ui.label(RichText::new("edge label").color(t.ink2));
            egui::ComboBox::from_id_salt("graph-label").selected_text(self.label.map(|l| table.columns[l].name.clone()).unwrap_or_else(|| "none".into())).width(130.0).show_ui(ui, |ui| {
                ui.selectable_value(&mut self.label, None, "none");
                for (i, c) in table.columns.iter().enumerate() {
                    ui.selectable_value(&mut self.label, Some(i), &c.name);
                }
            });
            if ui.button("Reset view").clicked() {
                self.build(table);
            }
            let mut note = format!("{} nodes, {} edges", self.nodes.len(), self.edges.len());
            if self.truncated {
                note += &format!(" (the first {MAX_EDGES} rows)");
            }
            ui.label(RichText::new(note).color(t.ink2));
        });
        if before != (self.src, self.dst, self.label) {
            self.build(table);
        }

        let (rect, resp) = ui.allocate_exact_size(ui.available_size(), Sense::click_and_drag());
        let painter = ui.painter_at(rect);
        if self.heat > 0.02 {
            for _ in 0..3 {
                self.step();
            }
            ui.ctx().request_repaint();
        }

        if !self.moved && !self.nodes.is_empty() {
            let (mut lo, mut hi) = (self.nodes[0].pos, self.nodes[0].pos);
            for n in &self.nodes {
                lo = lo.min(n.pos);
                hi = hi.max(n.pos);
            }
            let size = (hi - lo).max(vec2(1.0, 1.0));
            let room = vec2(rect.width() - 240.0, rect.height() - 70.0).max(vec2(60.0, 60.0));
            self.stretch = ((room.x / size.x) / (room.y / size.y)).clamp(1.0, 2.4);
            self.zoom = (room.x / (size.x * self.stretch)).min(room.y / size.y).clamp(0.1, 2.6);
            self.pan = -(lo + hi) * 0.5 * self.scale();
        }

        // Scroll zooms about the pointer; dragging moves a node or the view.
        let centre = rect.center().to_vec2() + self.pan;
        let to_screen = |p: Vec2, scale: Vec2, centre: Vec2| -> Pos2 { (centre + p * scale).to_pos2() };
        if let Some(pointer) = resp.hover_pos() {
            let scroll = ui.input(|i| i.smooth_scroll_delta.y);
            if scroll != 0.0 {
                let factor = (scroll * 0.004).exp();
                let new_zoom = (self.zoom * factor).clamp(0.1, 6.0);
                let world = (pointer.to_vec2() - centre) / self.scale();
                let before = self.scale();
                self.zoom = new_zoom;
                self.pan += world * (before - self.scale());
                self.moved = true;
            }
        }
        let centre = rect.center().to_vec2() + self.pan;
        let radius = |n: &Node| 5.0 + ((n.ins + n.outs) as f32).sqrt() * 1.8;
        let hovered = resp.hover_pos().and_then(|p| self.nodes.iter().position(|n| to_screen(n.pos, self.scale(), centre).distance(p) <= radius(n) + 3.0));
        if resp.drag_started() {
            self.dragging = hovered;
        }
        if resp.dragged() {
            self.moved = true;
            match self.dragging {
                Some(i) => {
                    let scale = self.scale();
                    self.nodes[i].pos += resp.drag_delta() / scale;
                    self.heat = self.heat.max(0.15);
                }
                None => self.pan += resp.drag_delta(),
            }
        }
        if resp.drag_stopped() {
            self.dragging = None;
        }
        let focus = self.dragging.or(hovered);

        let show_names = self.nodes.len() <= 150 || self.zoom > 1.6;
        // Where each node's neighbours lie, on screen, so that its name can
        // be written on the side away from them.
        let mut toward = vec![Vec2::ZERO; self.nodes.len()];
        for &(a, b, _) in &self.edges {
            if a != b {
                let d = (to_screen(self.nodes[b].pos, self.scale(), centre) - to_screen(self.nodes[a].pos, self.scale(), centre)).normalized();
                toward[a] += d;
                toward[b] -= d;
            }
        }
        // Where each name goes, worked out first so that edge labels can
        // keep clear of the names.
        let names: Vec<Option<(Pos2, Align2, egui::Rect)>> = self
            .nodes
            .iter()
            .enumerate()
            .map(|(i, n)| {
                if !(show_names || focus == Some(i)) {
                    return None;
                }
                let p = to_screen(n.pos, self.scale(), centre);
                let (v, gap) = (toward[i], radius(n) + 4.0);
                let degree = (n.ins + n.outs) as f32;
                let (offset, align) = if degree >= 3.0 && v.length() < degree * 0.5 {
                    // Neighbours all round: above the node.
                    (vec2(0.0, -gap), Align2::CENTER_BOTTOM)
                } else if v.y.abs() > v.x.abs() * 2.0 {
                    if v.y > 0.0 { (vec2(0.0, -gap), Align2::CENTER_BOTTOM) } else { (vec2(0.0, gap), Align2::CENTER_TOP) }
                } else if v.x > 0.0 {
                    (vec2(-gap, 0.0), Align2::RIGHT_CENTER)
                } else {
                    (vec2(gap, 0.0), Align2::LEFT_CENTER)
                };
                let size = painter.layout_no_wrap(n.name.clone(), FontId::proportional(11.5), t.ink).size();
                Some((p + offset, align, align.anchor_size(p + offset, size)))
            })
            .collect();

        let dim = t.ink3.gamma_multiply(0.55);
        let show_edge_labels = self.label.is_some() && self.edges.len() <= 80;
        for &(a, b, ref label) in &self.edges {
            let (pa, pb) = (to_screen(self.nodes[a].pos, self.scale(), centre), to_screen(self.nodes[b].pos, self.scale(), centre));
            let lit = focus.is_some_and(|f| f == a || f == b);
            let stroke = Stroke::new(if lit { 1.8 } else { 1.1 }, if lit { t.accent } else { dim });
            if a == b {
                painter.circle_stroke(pa + vec2(0.0, -radius(&self.nodes[a]) - 6.0), 7.0, stroke);
                continue;
            }
            let dir = (pb - pa).normalized();
            let tip = pb - dir * (radius(&self.nodes[b]) + 2.0);
            painter.line_segment([pa, tip], stroke);
            let side = vec2(-dir.y, dir.x);
            painter.add(egui::Shape::convex_polygon(vec![tip, tip - dir * 8.0 + side * 3.5, tip - dir * 8.0 - side * 3.5], stroke.color, Stroke::NONE));
            if (show_edge_labels || lit) && !label.is_empty() {
                let mid = pa + (pb - pa) * 0.5;
                let galley = painter.layout_no_wrap(label.clone(), FontId::proportional(10.5), if lit { t.ink } else { t.ink2 });
                let place = Align2::CENTER_CENTER.anchor_size(mid, galley.size());
                // A label that would run into a name is left out; hovering
                // either end of the edge shows it.
                if lit || !names.iter().flatten().any(|(_, _, r)| r.expand(2.0).intersects(place)) {
                    painter.rect_filled(place.expand2(vec2(2.0, 0.0)), 2.0, t.surface);
                    painter.galley(place.min, galley, t.ink2);
                }
            }
        }
        for (i, n) in self.nodes.iter().enumerate() {
            let p = to_screen(n.pos, self.scale(), centre);
            if !rect.expand(40.0).contains(p) {
                continue;
            }
            // Colour says what kind of node it is in this result.
            let fill = if n.ins == 0 { t.series(0) } else if n.outs == 0 { t.series(1) } else { t.series(2) };
            painter.circle(p, radius(n), fill, Stroke::new(if focus == Some(i) { 2.5 } else { 1.5 }, if focus == Some(i) { t.ink } else { t.surface }));
            if let Some((at, align, _)) = names[i] {
                painter.text(at, align, &n.name, FontId::proportional(11.5), t.ink);
            }
        }

        // Key, bottom left
        let mut y = rect.bottom() - 14.0;
        for (i, text) in ["only incoming", "both", "only outgoing"].iter().enumerate() {
            let colour = t.series([1, 2, 0][i]);
            painter.circle_filled(pos2(rect.left() + 10.0, y), 5.0, colour);
            painter.text(pos2(rect.left() + 22.0, y), Align2::LEFT_CENTER, *text, FontId::proportional(11.5), t.ink2);
            y -= 18.0;
        }
        if let Some(i) = hovered {
            let n = &self.nodes[i];
            resp.on_hover_text_at_pointer(format!("{}\n{} in, {} out", n.name, n.ins, n.outs));
        }
    }
}
