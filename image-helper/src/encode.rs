//! A finished picture to bytes, with no metadata: none of these writers is
//! given any.

use crate::options::Class;
use rgb::{RGB8, RGBA8};

const WEBP_QUALITY: u8 = 80;
const AVIF_QUALITY: u8 = 50;
const JPEG_QUALITY: u8 = 82;
/// ravif's scale, where 10 is the fastest and 1 the smallest.
const AVIF_SPEED: u8 = 9;

pub fn encode(mut pixels: Vec<u8>, w: u32, h: u32, alpha: bool, class: Class, q: Option<u8>) -> Option<(&'static str, Vec<u8>)> {
    match class {
        Class::WebP => {
            let encoder = if alpha { webp::Encoder::from_rgba(&pixels, w, h) } else { webp::Encoder::from_rgb(&pixels, w, h) };
            let out = encoder.encode_simple(false, q.unwrap_or(WEBP_QUALITY).into()).ok()?;
            Some(("image/webp", out.to_vec()))
        }
        Class::Avif => {
            let encoder = ravif::Encoder::new().with_quality(q.unwrap_or(AVIF_QUALITY).into()).with_alpha_quality(q.unwrap_or(AVIF_QUALITY).into()).with_speed(AVIF_SPEED).with_num_threads(Some(1));
            let (w, h) = (w as usize, h as usize);
            let out = if alpha {
                let p: Vec<RGBA8> = pixels.chunks_exact(4).map(|c| RGBA8::new(c[0], c[1], c[2], c[3])).collect();
                encoder.encode_rgba(ravif::Img::new(&p[..], w, h))
            } else {
                let p: Vec<RGB8> = pixels.chunks_exact(3).map(|c| RGB8::new(c[0], c[1], c[2])).collect();
                encoder.encode_rgb(ravif::Img::new(&p[..], w, h))
            };
            Some(("image/avif", out.ok()?.avif_file))
        }
        Class::Legacy if alpha => encode(pixels, w, h, alpha, Class::Png, q),
        Class::Jpeg | Class::Legacy => {
            if alpha {
                pixels = on_white(&pixels);
            }
            let q = q.unwrap_or(JPEG_QUALITY);
            let mut encoder = turbojpeg::Compressor::new().ok()?;
            encoder.set_quality(q.into()).ok()?;
            encoder.set_subsamp(if q >= 90 { turbojpeg::Subsamp::None } else { turbojpeg::Subsamp::Sub2x2 }).ok()?;
            encoder.set_optimize(true).ok()?;
            let (width, height) = (w as usize, h as usize);
            let out = encoder.compress_to_vec(turbojpeg::Image { pixels: &pixels[..], width, pitch: 3 * width, height, format: turbojpeg::PixelFormat::RGB }).ok()?;
            Some(("image/jpeg", out))
        }
        Class::Png => {
            let mut out = Vec::new();
            let mut encoder = png::Encoder::new(&mut out, w, h);
            encoder.set_color(if alpha { png::ColorType::Rgba } else { png::ColorType::Rgb });
            encoder.set_depth(png::BitDepth::Eight);
            let mut writer = encoder.write_header().ok()?;
            writer.write_image_data(&pixels).ok()?;
            writer.finish().ok()?;
            Some(("image/png", out))
        }
    }
}

fn on_white(rgba: &[u8]) -> Vec<u8> {
    rgba.chunks_exact(4)
        .flat_map(|c| {
            let a = c[3] as u32;
            let over = |v: u8| ((v as u32 * a + 255 * (255 - a) + 127) / 255) as u8;
            [over(c[0]), over(c[1]), over(c[2])]
        })
        .collect()
}
