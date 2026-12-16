//! Colours, fonts and spacing.

use crate::kql;
use eframe::egui::{self, Color32, FontFamily, FontId, Stroke};

const SERIES_LIGHT: [u32; 8] = [0x257de0, 0xf47230, 0x00b894, 0xf2a600, 0xee7fac, 0x008a17, 0x6a4ce2, 0xec4647];
const SERIES_DARK: [u32; 8] = [0x338ced, 0xe76624, 0x00a888, 0xd28e05, 0xe24d8b, 0x0aac23, 0x9887ef, 0xeb6263];

pub fn rgb(hex: u32) -> Color32 {
    Color32::from_rgb((hex >> 16) as u8, (hex >> 8) as u8, hex as u8)
}

pub struct Theme {
    pub dark: bool,
    /// Editor and results.
    pub surface: Color32,
    /// The database panel.
    pub side: Color32,
    /// The icon rail, tab strip and status bar.
    pub chrome: Color32,
    pub ink: Color32,
    pub ink2: Color32,
    pub ink3: Color32,
    pub line: Color32,
    pub accent: Color32,
    /// Background of a selected or hovered item.
    pub select: Color32,
    pub hover: Color32,
    pub error: Color32,
    pub code: kql::Palette,
}

impl Theme {
    pub fn new(dark: bool) -> Self {
        if dark {
            Self {
                dark,
                surface: rgb(0x16181d),
                side: rgb(0x1a1d23),
                chrome: rgb(0x111318),
                ink: rgb(0xe6e8ec),
                ink2: rgb(0x9ba1ad),
                ink3: rgb(0x6b7180),
                line: rgb(0x2a2e37),
                accent: rgb(0x4c8df6),
                select: rgb(0x232b3d),
                hover: rgb(0x20242c),
                error: rgb(0xf2867f),
                code: kql::Palette { text: rgb(0xe6e8ec), keyword: rgb(0x7fb2ff), string: rgb(0xf1a37a), number: rgb(0x5fd08a), comment: rgb(0x6b7180), function: rgb(0xb7a8f7) },
            }
        } else {
            Self {
                dark,
                surface: rgb(0xffffff),
                side: rgb(0xfafbfc),
                chrome: rgb(0xf3f4f7),
                ink: rgb(0x161a22),
                ink2: rgb(0x5d6472),
                ink3: rgb(0x9aa1ae),
                line: rgb(0xe4e7ec),
                accent: rgb(0x2563eb),
                select: rgb(0xe8effd),
                hover: rgb(0xf0f2f6),
                error: rgb(0xb3261e),
                code: kql::Palette { text: rgb(0x161a22), keyword: rgb(0x1d4ed8), string: rgb(0xa1420d), number: rgb(0x0f7a3d), comment: rgb(0x8b93a1), function: rgb(0x6d3fd4) },
            }
        }
    }

    pub fn series(&self, i: usize) -> Color32 {
        rgb(if self.dark { SERIES_DARK } else { SERIES_LIGHT }[i.min(7)])
    }

    pub fn mono(size: f32) -> FontId {
        FontId::monospace(size)
    }

    pub fn bold(size: f32) -> FontId {
        FontId::new(size, FontFamily::Name("bold".into()))
    }

    pub fn apply(&self, ctx: &egui::Context) {
        ctx.set_theme(if self.dark { egui::Theme::Dark } else { egui::Theme::Light });
        ctx.all_styles_mut(|style| {
            use egui::{FontFamily::Proportional, TextStyle};
            style.text_styles.insert(TextStyle::Body, FontId::new(13.5, Proportional));
            style.text_styles.insert(TextStyle::Button, FontId::new(13.5, Proportional));
            style.text_styles.insert(TextStyle::Small, FontId::new(11.5, Proportional));
            style.text_styles.insert(TextStyle::Heading, FontId::new(17.0, Proportional));
            style.text_styles.insert(TextStyle::Monospace, FontId::monospace(13.0));
            style.spacing.item_spacing = egui::vec2(8.0, 6.0);
            style.spacing.button_padding = egui::vec2(10.0, 5.0);
            style.spacing.interact_size.y = 26.0;
            style.spacing.scroll.bar_width = 8.0;
            let v = &mut style.visuals;
            v.panel_fill = self.surface;
            v.window_fill = self.surface;
            v.window_stroke = Stroke::new(1.0, self.line);
            v.extreme_bg_color = self.surface;
            v.faint_bg_color = if self.dark { rgb(0x1b1e25) } else { rgb(0xf8f9fb) };
            v.override_text_color = Some(self.ink);
            v.selection.bg_fill = self.accent.gamma_multiply(0.25);
            v.selection.stroke = Stroke::new(1.0, self.accent);
            v.widgets.noninteractive.bg_stroke = Stroke::new(1.0, self.line);
            for w in [&mut v.widgets.inactive, &mut v.widgets.hovered, &mut v.widgets.active, &mut v.widgets.open] {
                w.corner_radius = egui::CornerRadius::same(6);
            }
            v.widgets.inactive.weak_bg_fill = self.surface;
            // The track of a slider and the ring of a radio button
            v.widgets.inactive.bg_fill = if self.dark { rgb(0x343945) } else { rgb(0xdfe3ea) };
            v.widgets.inactive.bg_stroke = Stroke::new(1.0, self.line);
            v.widgets.hovered.weak_bg_fill = self.hover;
            v.widgets.hovered.bg_stroke = Stroke::new(1.0, self.ink3);
            v.widgets.active.weak_bg_fill = self.select;
        });
    }
}

/// Loads the interface fonts: a regular and a bold sans from the
/// system when it has them, over egui's bundled faces.
pub fn install_fonts(ctx: &egui::Context) {
    let mut fonts = egui::FontDefinitions::default();
    let pairs = [
        ("/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf", "/usr/share/fonts/truetype/noto/NotoSans-Bold.ttf"),
        ("/usr/share/fonts/noto/NotoSans-Regular.ttf", "/usr/share/fonts/noto/NotoSans-Bold.ttf"),
        ("C:/Windows/Fonts/segoeui.ttf", "C:/Windows/Fonts/segoeuib.ttf"),
    ];
    let mut bold_chain = fonts.families.get(&FontFamily::Proportional).cloned().unwrap_or_default();
    for (regular, bold) in pairs {
        if let (Ok(r), Ok(b)) = (std::fs::read(regular), std::fs::read(bold)) {
            fonts.font_data.insert("ui".into(), std::sync::Arc::new(egui::FontData::from_owned(r)));
            fonts.font_data.insert("ui-bold".into(), std::sync::Arc::new(egui::FontData::from_owned(b)));
            fonts.families.entry(FontFamily::Proportional).or_default().insert(0, "ui".into());
            bold_chain.insert(0, "ui".into());
            bold_chain.insert(0, "ui-bold".into());
            break;
        }
    }
    // Fallback faces for scripts the main fonts lack, so data in other
    // languages shows as text and not as empty boxes.
    let fallbacks = [
        "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
        "/usr/share/fonts/noto-cjk/NotoSansCJK-Regular.ttc",
        "/usr/share/fonts/truetype/droid/DroidSansFallbackFull.ttf",
        "/usr/share/fonts/truetype/noto/NotoSansArabic-Regular.ttf",
        "/usr/share/fonts/truetype/noto/NotoNaskhArabic-Regular.ttf",
        "/usr/share/fonts/truetype/noto/NotoSansHebrew-Regular.ttf",
        "/usr/share/fonts/truetype/noto/NotoSansDevanagari-Regular.ttf",
        "/usr/share/fonts/truetype/noto/NotoSansThai-Regular.ttf",
        "/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
        "C:/Windows/Fonts/msyh.ttc",
        "C:/Windows/Fonts/YuGothR.ttc",
        "C:/Windows/Fonts/malgun.ttf",
        "C:/Windows/Fonts/arial.ttf",
        "/System/Library/Fonts/PingFang.ttc",
        "/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
    ];
    for (i, path) in fallbacks.iter().enumerate() {
        if let Ok(bytes) = std::fs::read(path) {
            let name = format!("fallback-{i}");
            fonts.font_data.insert(name.clone(), std::sync::Arc::new(egui::FontData::from_owned(bytes)));
            fonts.families.entry(FontFamily::Proportional).or_default().push(name.clone());
            fonts.families.entry(FontFamily::Monospace).or_default().push(name.clone());
            bold_chain.push(name);
        }
    }
    fonts.families.insert(FontFamily::Name("bold".into()), bold_chain);
    ctx.set_fonts(fonts);
}
