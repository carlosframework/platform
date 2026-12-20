//! The one step from a decoded picture to sRGB, the colour space of a file
//! with no profile. It runs at full size, before resizing, so pixels are
//! mixed as the colours a person sees.

use crate::decode::{Picture, Samples};
use moxcms::{curve_from_gamma, Chromaticity, CicpProfile, ColorPrimaries, ColorProfile, DataColorSpace, Layout, MatrixCoefficients, ToneReprCurve, TransformOptions, XyY};

/// What to make of a PNG's own account of its colours.
pub enum Declared {
    /// Nothing, or sRGB: the pixels are in sRGB.
    Srgb,
    Profile(Box<ColorProfile>),
    /// Colours this cannot copy faithfully: high dynamic range, which an
    /// 8-bit copy cannot hold, or samples in the narrow range of video,
    /// black at 16, which are rare enough to refuse.
    Refused,
}

/// The PNG specification's order: cICP, iCCP, sRGB, then gAMA with cHRM.
/// Each is taken only if it can be used, else the next.
pub fn declared(info: &png::Info) -> Declared {
    let gray = matches!(info.color_type, png::ColorType::Grayscale | png::ColorType::GrayscaleAlpha);
    let layout = if gray { Layout::Gray } else { Layout::Rgb };
    if let Some(c) = &info.coding_independent_code_points {
        if matches!(c.transfer_function, 16 | 18) || !c.is_video_full_range_image {
            return Declared::Refused;
        }
        if let (Ok(color_primaries), Ok(transfer_characteristics)) = (c.color_primaries.try_into(), c.transfer_function.try_into()) {
            let cicp = CicpProfile { color_primaries, transfer_characteristics, matrix_coefficients: MatrixCoefficients::Identity, full_range: true };
            // Its answer cannot be trusted (moxcms 0.9.2 says false even when
            // it worked), so what it set is looked at instead.
            let mut p = ColorProfile::new_srgb();
            p.cicp = None;
            p.update_rgb_colorimetry_from_cicp(cicp);
            if gray {
                (p.color_space, p.gray_trc) = (DataColorSpace::Gray, p.red_trc.clone());
            }
            if p.cicp.is_some() && ToneReprCurve::try_from(transfer_characteristics).is_ok() && usable(&p, layout) {
                return Declared::Profile(Box::new(p));
            }
        }
    }
    if let Some(p) = info.icc_profile.as_ref().and_then(|icc| ColorProfile::new_from_slice(icc).ok()) {
        if usable(&p, layout) {
            return Declared::Profile(Box::new(p));
        }
    }
    if info.srgb.is_some() {
        return Declared::Srgb;
    }
    let mut p = ColorProfile::new_srgb();
    let mut other = false;
    // Within a twentieth of sRGB's 1/2.2 it is sRGB, and the true curve is
    // the better one.
    if let Some(g) = info.gama_chunk.map(|g| g.into_value()).filter(|g| (0.1..=10.0).contains(g) && (g * 2.2 - 1.0).abs() > 0.05) {
        let curve = curve_from_gamma(1.0 / g);
        (p.red_trc, p.green_trc, p.blue_trc, p.gray_trc) = (Some(curve.clone()), Some(curve.clone()), Some(curve.clone()), Some(curve));
        p.cicp = None;
        if gray {
            p.color_space = DataColorSpace::Gray;
        }
        other = true;
    }
    // Grey has no primaries to convert.
    if let Some(c) = info.chrm_chunk.filter(|_| !gray) {
        let at = |(x, y): (png::ScaledFloat, png::ScaledFloat)| (x.into_value(), y.into_value());
        let (w, r, g, b) = (at(c.white), at(c.red), at(c.green), at(c.blue));
        let srgb = [(0.3127, 0.329), (0.64, 0.33), (0.3, 0.6), (0.15, 0.06)];
        let points = [w, r, g, b];
        let same = points.iter().zip(srgb).all(|(p, s)| (p.0 - s.0).abs() < 0.005 && (p.1 - s.1).abs() < 0.005);
        // Three corners of a triangle, or there is no telling colours apart.
        let area = (g.0 - r.0) * (b.1 - r.1) - (b.0 - r.0) * (g.1 - r.1);
        if !same && area.abs() > 0.01 && points.iter().all(|p| p.0 < 1.0 && p.1 > 0.0 && p.1 < 1.0) {
            let corner = |p: (f32, f32)| Chromaticity::new(p.0, p.1);
            p.update_rgb_colorimetry(XyY::new(w.0.into(), w.1.into(), 1.0), ColorPrimaries { red: corner(r), green: corner(g), blue: corner(b) });
            other = true;
        }
    }
    if other {
        Declared::Profile(Box::new(p))
    } else {
        Declared::Srgb
    }
}

/// Whether a profile converts pixels laid out so.
pub fn usable(p: &ColorProfile, from: Layout) -> bool {
    let to = if from == Layout::Gray { Layout::Rgb } else { from };
    p.create_transform_8bit(from, &ColorProfile::new_srgb(), to, TransformOptions::default()).is_ok()
}

/// The picture in sRGB, three bytes a pixel or four with alpha. A profile that
/// cannot be used is taken for sRGB. Inks without one are what a browser
/// shows: the light left after each ink. The work is done a few thousand
/// pixels at a time, in the same memory where the result is no larger.
pub fn to_srgb(p: &mut Picture) {
    let (from, to) = match p.samples {
        Samples::Gray => (Layout::Gray, Layout::Rgb),
        Samples::GrayAlpha => (Layout::GrayAlpha, Layout::Rgba),
        Samples::Rgb => (Layout::Rgb, Layout::Rgb),
        Samples::Rgba => (Layout::Rgba, Layout::Rgba),
        Samples::Inks => (Layout::Rgba, Layout::Rgb),
    };
    let inks = p.samples == Samples::Inks;
    let t = p.profile.take().and_then(|prof| prof.create_transform_8bit(from, &ColorProfile::new_srgb(), to, TransformOptions::default()).ok());
    p.samples = if to == Layout::Rgba { Samples::Rgba } else { Samples::Rgb };
    let (a, b) = (from.channels(), to.channels());
    if t.is_none() && a == b {
        return; // already sRGB
    }
    const AT_ONCE: usize = 4096;
    let n = p.pixels.len() / a;
    let mut out = if b > a { vec![0; n * b] } else { Vec::new() };
    let (mut src, mut dst) = (vec![0; a * AT_ONCE], vec![0; b * AT_ONCE]);
    let times = |x: u8, y: u8| ((u32::from(x) * u32::from(y) + 127) / 255) as u8;
    for first in (0..n).step_by(AT_ONCE) {
        let m = AT_ONCE.min(n - first);
        let (src, dst) = (&mut src[..a * m], &mut dst[..b * m]);
        src.copy_from_slice(&p.pixels[a * first..a * (first + m)]);
        if inks {
            src.iter_mut().for_each(|v| *v = 255 - *v); // JPEG stores 255 for no ink
        }
        match &t {
            // A profile's transform over buffers sized to its own layouts
            // has nothing to fail on. If it ever did, the job is refused
            // (the panic is caught: invalid), never given the colours of
            // the no-profile path below, which is for grey and inks only.
            Some(t) => t.transform(src, dst).expect("colour transform"),
            None => {
                for (s, d) in src.chunks_exact(a).zip(dst.chunks_exact_mut(b)) {
                    match (inks, a) {
                        (true, _) => d.copy_from_slice(&[255 - s[0], 255 - s[1], 255 - s[2]].map(|v| times(v, 255 - s[3]))),
                        (false, 1) => d.fill(s[0]),
                        (false, _) => d.copy_from_slice(&[s[0], s[0], s[0], s[1]]),
                    }
                }
            }
        }
        let into = if b > a { &mut out } else { &mut p.pixels };
        into[b * first..b * (first + m)].copy_from_slice(dst);
    }
    if b > a {
        p.pixels = out;
    } else {
        p.pixels.truncate(n * b);
    }
}
