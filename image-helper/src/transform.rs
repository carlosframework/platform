//! What a transform does (spec §7): judge the size, decode, convert to sRGB,
//! resize, turn upright, encode.
//!
//! The picture is resized as it is stored and turned afterwards, so only the
//! small copy is moved about. A crop from the centre is the same either way.

use crate::colour::to_srgb;
use crate::decode::{self, Failed, Samples};
use crate::encode::encode;
use crate::meta::Turn;
use crate::options::{Class, Options};
use fast_image_resize::{images::Image, images::ImageRef, FilterType, PixelType, ResizeAlg, ResizeOptions, Resizer};

const MAX_OUTPUT_SIDE: f64 = 4096.0;

pub enum Outcome {
    Resized { media_type: &'static str, body: Vec<u8> },
    Passthrough,
    TooLarge,
    Invalid,
}

pub fn run(source: Vec<u8>, o: &Options, class: Class) -> Outcome {
    let mut p = match decode::decode(&source) {
        Ok(p) => p,
        Err(Failed::TooLarge) => return Outcome::TooLarge,
        Err(Failed::Animated) => return Outcome::Passthrough,
        Err(Failed::Invalid) => return Outcome::Invalid,
    };
    drop(source);
    to_srgb(&mut p);
    if p.samples == Samples::Rgba && p.pixels.chunks_exact(4).all(|c| c[3] == 255) {
        p.pixels = p.pixels.chunks_exact(4).flat_map(|c| [c[0], c[1], c[2]]).collect();
        p.samples = Samples::Rgb;
    }
    let alpha = p.samples == Samples::Rgba;
    let (up_w, up_h) = if p.turn.sideways() { (p.h, p.w) } else { (p.w, p.h) };
    let (w, h) = target(up_w, up_h, o);
    let (stored_w, stored_h) = if p.turn.sideways() { (h, w) } else { (w, h) };
    let resized = resize(&p, stored_w, stored_h, o.cover);
    p.pixels = Vec::new();
    let Some(pixels) = resized else { return Outcome::Invalid };
    let pixels = upright(pixels, stored_w as usize, stored_h as usize, if alpha { 4 } else { 3 }, p.turn);
    match encode(pixels, w, h, alpha, class, o.q) {
        Some((media_type, body)) => Outcome::Resized { media_type, body },
        None => Outcome::Invalid,
    }
}

/// The output's size for an upright source. It is never larger than the
/// source, and no side passes 4096, the one an option leaves open included.
fn target(w: u32, h: u32, o: &Options) -> (u32, u32) {
    let (sw, sh) = (f64::from(w), f64::from(h));
    let side = |v: f64| (v.round() as u32).max(1);
    if let (true, Some(ow), Some(oh)) = (o.cover, o.w, o.h) {
        // The box keeps its shape and shrinks until the source covers it.
        let (ow, oh) = (f64::from(ow), f64::from(oh));
        let k = (sw / ow).min(sh / oh).min(1.0);
        return (side(ow * k).min(w), side(oh * k).min(h));
    }
    let fit = |most: Option<u32>, have: f64| most.map_or(1.0, |m| f64::from(m) / have);
    let k = fit(o.w, sw).min(fit(o.h, sh)).min(MAX_OUTPUT_SIDE / sw).min(MAX_OUTPUT_SIDE / sh).min(1.0);
    (side(sw * k), side(sh * k))
}

fn resize(p: &decode::Picture, w: u32, h: u32, cover: bool) -> Option<Vec<u8>> {
    if (w, h) == (p.w, p.h) {
        return Some(p.pixels.clone());
    }
    let kind = if p.samples == Samples::Rgba { PixelType::U8x4 } else { PixelType::U8x3 };
    let from = ImageRef::new(p.w, p.h, &p.pixels, kind).ok()?;
    let mut to = Image::new(w, h, kind);
    let mut options = ResizeOptions::new().resize_alg(ResizeAlg::Convolution(FilterType::Lanczos3));
    if cover {
        options = options.fit_into_destination(Some((0.5, 0.5)));
    }
    Resizer::new().resize(&from, &mut to, &options).ok()?;
    Some(to.into_vec())
}

fn upright(stored: Vec<u8>, w: usize, h: usize, n: usize, t: Turn) -> Vec<u8> {
    if t == Turn::default() {
        return stored;
    }
    let (uw, uh) = if t.sideways() { (h, w) } else { (w, h) };
    let mut out = Vec::with_capacity(stored.len());
    for y in 0..uh {
        for x in 0..uw {
            let (sx, sy) = match t.quarters {
                0 => (x, y),
                1 => (y, h - 1 - x),
                2 => (w - 1 - x, h - 1 - y),
                _ => (w - 1 - y, x),
            };
            let sx = if t.mirror { w - 1 - sx } else { sx };
            let i = (sy * w + sx) * n;
            out.extend_from_slice(&stored[i..i + n]);
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::options::parse;

    #[test]
    fn sizes() {
        for (w, h, o, want) in [
            (4000, 3000, "w=800", (800, 600)),
            (4000, 3000, "h=300", (400, 300)),
            (4000, 3000, "w=800,h=300", (400, 300)),
            (3000, 4000, "w=800,h=300", (225, 300)),
            (4000, 3000, "w=80,h=80,fit=cover", (80, 80)),
            (16, 16, "w=80", (16, 16)),
            (40, 100, "w=80,h=80,fit=cover", (40, 40)),
            (100, 50, "w=160,h=90,fit=cover", (89, 50)),
            (1000, 10000, "w=800", (410, 4096)),
            (10000, 1000, "h=800", (4096, 410)),
            (10000, 1, "w=80", (80, 1)),
        ] {
            assert_eq!(target(w, h, &parse(o).unwrap()), want, "{w}x{h} {o}");
        }
    }
}
