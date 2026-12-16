//! Charts for queries that end in `render`.

use crate::engine::Table;
use crate::kql;
use crate::theme::Theme;
use eframe::egui::{self, RichText, Stroke};
use egui_plot::{Bar, BarChart, Corner, GridMark, Legend, Line, Plot, PlotPoints, Points};

fn compact(v: f64) -> String {
    let a = v.abs();
    for (n, s) in [(1e12, "T"), (1e9, "B"), (1e6, "M"), (1e3, "k")] {
        if a >= n {
            return format!("{}{s}", trim(v / n));
        }
    }
    trim(v)
}

fn trim(v: f64) -> String {
    let s = format!("{v:.2}");
    s.trim_end_matches('0').trim_end_matches('.').to_string()
}

/// Tick steps for a time axis, in seconds.
const TIME_STEPS: [f64; 14] = [60.0, 300.0, 900.0, 3600.0, 10800.0, 21600.0, 43200.0, 86400.0, 172800.0, 604800.0, 1209600.0, 2592000.0, 7776000.0, 31536000.0];

pub fn show(ui: &mut egui::Ui, t: &Theme, table: Option<&Table>, render: &kql::Render) {
    let Some(table) = table else { return };
    if let Some(title) = &render.title {
        ui.label(RichText::new(title).font(Theme::bold(15.0)));
    }
    if render.kind == "piechart" {
        pie(ui, t, table);
        return;
    }
    // x is the first column; each numeric column is a series, split by
    // the first other string column when there is one.
    let xi = 0;
    let ys: Vec<usize> = (0..table.columns.len()).filter(|&i| i != xi && table.columns[i].numeric()).collect();
    let si = (0..table.columns.len()).find(|&i| i != xi && !ys.contains(&i) && table.columns[i].kind == "string");
    if ys.is_empty() || table.rows.is_empty() {
        ui.label(RichText::new("Nothing to plot: the result needs a numeric column besides the first column.").color(t.ink2));
        return;
    }
    let time = table.columns[xi].kind == "datetime";
    let bars = matches!(render.kind.as_str(), "columnchart" | "barchart");
    let horizontal = render.kind == "barchart";
    let categorical = bars || (!time && !table.columns[xi].numeric());
    let mut cats: Vec<String> = vec![];
    let mut series: Vec<(String, Vec<[f64; 2]>)> = vec![];
    for (r, row) in table.rows.iter().enumerate() {
        let x = if categorical {
            let label = &table.text[r][xi];
            let label = if time { label.get(..10).unwrap_or(label).to_string() } else { label.clone() };
            cats.iter().position(|c| *c == label).unwrap_or_else(|| {
                cats.push(label);
                cats.len() - 1
            }) as f64
        } else if time {
            match kql::epoch_seconds(&table.text[r][xi]) {
                Some(s) => s,
                None => continue,
            }
        } else {
            match row[xi].as_f64() {
                Some(v) => v,
                None => continue,
            }
        };
        for &yi in &ys {
            let Some(y) = row[yi].as_f64() else { continue };
            let mut name = match si {
                Some(s) if ys.len() > 1 => format!("{} · {}", table.text[r][s], table.columns[yi].name),
                Some(s) => table.text[r][s].clone(),
                None => table.columns[yi].name.clone(),
            };
            if !series.iter().any(|(n, _)| *n == name) && series.len() >= 8 {
                name = "Other".into();
            }
            match series.iter_mut().find(|(n, _)| *n == name) {
                Some((_, pts)) => pts.push([x, y]),
                None => series.push((name, vec![[x, y]])),
            }
        }
    }
    let labels = cats.clone();
    let category = move |mark: GridMark| {
        let i = mark.value.round();
        if (mark.value - i).abs() < 1e-6 && i >= 0.0 && (i as usize) < labels.len() { labels[i as usize].clone() } else { String::new() }
    };
    let value = |mark: GridMark| compact(mark.value);

    let mut plot = Plot::new("chart")
        .legend(Legend::default().position(Corner::RightTop).background_alpha(0.85))
        .allow_scroll(false)
        .show_background(false)
        .grid_spacing(70.0..=500.0)
        .y_axis_min_width(44.0)
        .set_margin_fraction(egui::vec2(0.03, 0.08));
    plot = if horizontal {
        plot.show_grid([true, false]).y_axis_formatter(move |m, _| category(m)).x_axis_formatter(move |m, _| value(m)).include_x(0.0)
    } else if categorical {
        plot.show_grid([false, true]).x_axis_formatter(move |m, _| category(m)).y_axis_formatter(move |m, _| value(m))
    } else if time {
        plot.show_grid([false, true]).x_grid_spacer(|input| {
            let (lo, hi) = input.bounds;
            let step = TIME_STEPS.iter().copied().find(|s| (hi - lo) / s <= 12.0).unwrap_or(31536000.0);
            let mut marks = vec![];
            let mut v = (lo / step).ceil() * step;
            while v <= hi {
                marks.push(GridMark { value: v, step_size: step });
                v += step;
            }
            marks
        })
        .x_axis_formatter(|m, range| kql::format_epoch(m.value, range.end() - range.start()))
        .y_axis_formatter(move |m, _| value(m))
    } else {
        plot.x_axis_formatter(move |m, _| value(m)).y_axis_formatter(|m, _| compact(m.value))
    };
    // Counts and sizes read honestly from zero; only data that goes
    // negative, or a scatter of positions, is left to its own range.
    let lowest = series.iter().flat_map(|(_, p)| p.iter().map(|p| p[1])).fold(f64::INFINITY, f64::min);
    if !horizontal && lowest >= 0.0 {
        plot = plot.include_y(0.0);
    }
    plot.show(ui, |plot_ui| {
        let n = series.len();
        let mut drawn: Vec<BarChart> = vec![];
        for (i, (name, pts)) in series.into_iter().enumerate() {
            let color = if name == "Other" { t.ink3 } else { t.series(i) };
            if bars {
                let width = if render.stacked { 0.6 } else { 0.8 / n as f64 };
                let offset = if render.stacked { 0.0 } else { (i as f64 - (n as f64 - 1.0) / 2.0) * width };
                let bars = pts.iter().map(|p| Bar::new(p[0] + offset, p[1]).width(width * 0.92).fill(color).stroke(Stroke::new(1.5, t.surface))).collect();
                let mut chart = BarChart::new(name, bars).color(color);
                if horizontal {
                    chart = chart.horizontal();
                }
                if render.stacked {
                    let below: Vec<&BarChart> = drawn.iter().collect();
                    chart = chart.stack_on(&below);
                }
                drawn.push(chart);
            } else {
                if render.kind == "scatterchart" {
                    plot_ui.points(Points::new(name, PlotPoints::from(pts)).color(color).radius(3.5));
                    continue;
                }
                let mut line = Line::new(name, PlotPoints::from(pts)).color(color).width(2.0);
                if render.kind == "areachart" {
                    line = line.fill(0.0).fill_alpha(0.18);
                }
                plot_ui.line(line);
            }
        }
        for chart in drawn {
            plot_ui.bar_chart(chart);
        }
    });
}

/// A pie: the first text column names the slices and the first numeric
/// column sizes them. More than eight slices fold into "Other".
fn pie(ui: &mut egui::Ui, t: &Theme, table: &Table) {
    use egui::{pos2, vec2, Align2, FontId, Sense};
    let Some(vi) = (0..table.columns.len()).find(|&i| table.columns[i].numeric()) else {
        ui.label(RichText::new("Nothing to plot: a pie needs a numeric column.").color(t.ink2));
        return;
    };
    let li = (0..table.columns.len()).find(|&i| i != vi && !table.columns[i].numeric()).unwrap_or(if vi == 0 { 1.min(table.columns.len() - 1) } else { 0 });
    let mut parts: Vec<(String, f64)> = vec![];
    for (r, row) in table.rows.iter().enumerate() {
        let Some(v) = row[vi].as_f64().filter(|v| *v > 0.0) else { continue };
        let label = table.text[r][li].clone();
        match parts.iter_mut().find(|(l, _)| *l == label) {
            Some(p) => p.1 += v,
            None => parts.push((label, v)),
        }
    }
    if parts.is_empty() {
        ui.label(RichText::new("Nothing to plot: no positive values.").color(t.ink2));
        return;
    }
    if parts.len() > 8 {
        parts.sort_by(|a, b| b.1.partial_cmp(&a.1).unwrap_or(std::cmp::Ordering::Equal));
        let rest: f64 = parts[7..].iter().map(|p| p.1).sum();
        parts.truncate(7);
        parts.push(("Other".into(), rest));
    }
    let total: f64 = parts.iter().map(|p| p.1).sum();
    let (rect, resp) = ui.allocate_exact_size(ui.available_size(), Sense::hover());
    let painter = ui.painter_at(rect);
    let radius = (rect.height() / 2.0 - 12.0).min(rect.width() / 3.0).max(30.0);
    let centre = pos2(rect.left() + radius + 16.0, rect.center().y);
    let colour = |i: usize, label: &str| if label == "Other" { t.ink3 } else { t.series(i) };
    let mut start = -std::f64::consts::FRAC_PI_2;
    let mut hovered = None;
    for (i, (label, v)) in parts.iter().enumerate() {
        let sweep = std::f64::consts::TAU * v / total;
        // A slice is drawn as a few wedges, each under a third of a turn
        // so that it is convex, with a smooth arc.
        let wedges = ((sweep / 2.0).ceil() as usize).max(1);
        for wdg in 0..wedges {
            // Wedges of one slice overlap a little, so no seam shows between them.
            let overlap = if wdg + 1 < wedges { 0.02 } else { 0.0 };
            let (a, b) = (start + sweep * wdg as f64 / wedges as f64, start + sweep * (wdg + 1) as f64 / wedges as f64 + overlap);
            let steps = (((b - a) / 0.03).ceil() as usize).max(2);
            let mut pts = vec![centre];
            for s in 0..=steps {
                let ang = a + (b - a) * s as f64 / steps as f64;
                pts.push(pos2(centre.x + radius * ang.cos() as f32, centre.y + radius * ang.sin() as f32));
            }
            painter.add(egui::Shape::convex_polygon(pts, colour(i, label), Stroke::NONE));
        }
        // a gap in the surface colour between neighbours
        if parts.len() > 1 {
            painter.line_segment([centre, pos2(centre.x + radius * start.cos() as f32, centre.y + radius * start.sin() as f32)], Stroke::new(2.0, t.surface));
        }
        if let Some(p) = resp.hover_pos() {
            let d = p - centre;
            let mut ang = (d.y as f64).atan2(d.x as f64);
            while ang < start {
                ang += std::f64::consts::TAU;
            }
            if d.length() <= radius && ang < start + sweep && ang >= start {
                hovered = Some(i);
            }
        }
        start += sweep;
    }
    let mut y = centre.y - (parts.len() as f32 * 22.0) / 2.0 + 11.0;
    let x = centre.x + radius + 28.0;
    for (i, (label, v)) in parts.iter().enumerate() {
        painter.rect_filled(egui::Rect::from_center_size(pos2(x, y), vec2(10.0, 10.0)), 2.0, colour(i, label));
        let text = format!("{label}   {}   {:.1}%", compact(*v), 100.0 * v / total);
        painter.text(pos2(x + 12.0, y), Align2::LEFT_CENTER, text, if hovered == Some(i) { Theme::bold(13.0) } else { FontId::proportional(13.0) }, t.ink);
        y += 22.0;
    }
    if let Some(i) = hovered {
        resp.on_hover_text_at_pointer(format!("{}\n{} of {}  ({:.1}%)", parts[i].0, compact(parts[i].1), compact(total), 100.0 * parts[i].1 / total));
    }
}
