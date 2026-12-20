//! A source to 8-bit pixels as it stores them, and the colour profile they
//! are in. Its size is judged from the header, before any pixel is decoded.
//! Memory is not judged here: the process has a cap of its own (main.rs).

use crate::colour::{declared, Declared};
use crate::meta::{turn, Turn};
use moxcms::ColorProfile;
use std::io::Cursor;
use turbojpeg::{Colorspace, PixelFormat};

const MAX_SIDE: u64 = 16384;
const MAX_PIXELS: u64 = 40_000_000;
/// A progressive JPEG has about ten scans. Each passes over every pixel, so a
/// small file of very many would take minutes.
const MAX_SCANS: u32 = 100;
/// What the PNG reader may hold besides the picture: some rows, and a colour
/// profile once it is unpacked. Real profiles are under 4 MiB. This only
/// makes a clean refusal of what the cap would end anyway.
const PNG_EXTRA: usize = 8 << 20;

/// What a pixel's bytes are.
#[derive(Clone, Copy, PartialEq, Debug)]
pub enum Samples {
    Gray,
    GrayAlpha,
    Rgb,
    Rgba,
    /// JPEG's four inks, 255 for none.
    Inks,
}

pub struct Picture {
    pub w: u32,
    pub h: u32,
    pub pixels: Vec<u8>,
    pub samples: Samples,
    /// The colour profile the pixels are in, when it is not sRGB.
    pub profile: Option<Box<ColorProfile>>,
    pub turn: Turn,
}

pub enum Failed {
    TooLarge,
    Animated,
    Invalid,
}

pub fn decode(src: &[u8]) -> Result<Picture, Failed> {
    if src.starts_with(b"\xff\xd8\xff") {
        jpeg(src)
    } else if src.starts_with(b"\x89PNG\r\n\x1a\n") {
        png(src)
    } else if src.len() >= 12 && src.starts_with(b"RIFF") && &src[8..12] == b"WEBP" {
        webp(src)
    } else {
        Err(Failed::Invalid)
    }
}

fn judge(w: u64, h: u64) -> Result<(), Failed> {
    if w == 0 || h == 0 {
        Err(Failed::Invalid)
    } else if w > MAX_SIDE || h > MAX_SIDE || w * h > MAX_PIXELS {
        Err(Failed::TooLarge)
    } else {
        Ok(())
    }
}

fn bad<E>(_: E) -> Failed {
    Failed::Invalid
}

fn profile(icc: &[u8]) -> Option<Box<ColorProfile>> {
    ColorProfile::new_from_slice(icc).ok().map(Box::new)
}

/// libjpeg-turbo decodes here, as in the browsers. It warns of a Huffman scan
/// that ends before its picture does, wherever the rest went, and its wrapper
/// makes a failure of any warning. What it does not warn of, jpeg_complete
/// refuses first: a scan missing whole, an arithmetic-coded frame, a
/// progression that sends a coefficient twice.
fn jpeg(src: &[u8]) -> Result<Picture, Failed> {
    let JpegHead { size, turn, icc } = jpeg_head(src);
    if let Some((w, h)) = size {
        judge(w, h)?; // libjpeg calls a size past its own limit a broken file
    }
    if !jpeg_complete(src) {
        return Err(Failed::Invalid);
    }
    let mut d = turbojpeg::Decompressor::new().map_err(bad)?;
    d.set_scan_limit(MAX_SCANS).map_err(bad)?;
    let head = d.read_header(src).map_err(bad)?;
    let (w, h) = (head.width, head.height);
    judge(w as u64, h as u64)?;
    let (format, samples) = match head.colorspace {
        Colorspace::CMYK | Colorspace::YCCK => (PixelFormat::CMYK, Samples::Inks),
        Colorspace::Gray => (PixelFormat::GRAY, Samples::Gray),
        _ => (PixelFormat::RGB, Samples::Rgb),
    };
    let n = format.size();
    let mut pixels = vec![0; w * h * n];
    d.decompress(src, turbojpeg::Image { pixels: &mut pixels[..], width: w, pitch: w * n, height: h, format }).map_err(bad)?;
    Ok(Picture { w: w as u32, h: h as u32, pixels, samples, profile: profile(&icc), turn })
}

#[derive(Default)]
struct JpegHead {
    size: Option<(u64, u64)>,
    turn: Turn,
    icc: Vec<u8>,
}

/// What the segments before a JPEG's first scan say: its size, which way up
/// it is, and its colour profile, which comes in numbered parts.
fn jpeg_head(src: &[u8]) -> JpegHead {
    let (mut size, mut exif, mut icc) = (None, None, Vec::new());
    let mut at = 2;
    while let Some(&[0xff, marker]) = src.get(at..at + 2) {
        if matches!(marker, 0xff | 0x01 | 0xd0..=0xd7) {
            at += if marker == 0xff { 1 } else { 2 }; // no length follows
            continue;
        }
        let Some(&[a, b]) = src.get(at + 2..at + 4) else { break };
        let end = at + 2 + usize::from(u16::from_be_bytes([a, b]));
        let (0xc0..=0xd9 | 0xdb..=0xfe, Some(body)) = (marker, src.get(at + 4..end)) else { break };
        if marker == 0xe1 && exif.is_none() && body.starts_with(b"Exif\0\0") {
            exif = Some(turn(body));
        } else if let (0xe2, Some([n, _, part @ ..])) = (marker, body.strip_prefix(b"ICC_PROFILE\0")) {
            icc.push((*n, part));
        }
        if let (0xc0..=0xcf, [_, h1, h2, w1, w2, ..]) = (marker, body) {
            // A frame, but for the tables that share its numbers.
            if !matches!(marker, 0xc4 | 0xc8 | 0xcc) && size.is_none() {
                size = Some((u16::from_be_bytes([*w1, *w2]).into(), u16::from_be_bytes([*h1, *h2]).into()));
            }
        }
        at = end;
    }
    icc.sort_by_key(|(n, _)| *n);
    JpegHead { size, turn: exif.unwrap_or_default(), icc: icc.into_iter().flat_map(|(_, part)| part).copied().collect() }
}

/// Whether a JPEG's scans hold all of its picture. libjpeg takes an end
/// marker after the first of several scans for a whole picture, and fills
/// what it never saw with grey. So every component must be in a scan, and in
/// a progressive file every coefficient of every component must be, the DC
/// ones to full precision. (AC refinements that stop early cost only detail.)
///
/// And the scans must be a progression: each coefficient sent once, then
/// refined a bit at a time. libjpeg expects a scan's Ah to be the bit its
/// coefficients are at, and a coefficient never sent and one already at full
/// precision are both at 0 to it, so a second first scan of one it has
/// finished passes without a warning and overwrites it.
///
/// Only Huffman-coded frames are taken: baseline, extended and progressive.
/// libjpeg warns when a Huffman scan's data ends early, and the warning
/// fails the decode; an arithmetic-coded scan that ends early is filled
/// with zeros without a word, so a damaged one would pass for whole.
/// Browsers show neither arithmetic nor lossless JPEGs anyway.
fn jpeg_complete(src: &[u8]) -> bool {
    const NONE: u8 = u8::MAX;
    let (mut ids, mut progressive) = (Vec::new(), false);
    let mut at_bit: Vec<[u8; 64]> = Vec::new(); // the bit each coefficient is at, NONE before it is sent
    let mut at = 2;
    loop {
        let Some(&[0xff, marker]) = src.get(at..at + 2) else { return false };
        match marker {
            0xd9 => break,
            0xff => {
                at += 1;
                continue;
            }
            0x01 | 0xd0..=0xd8 => {
                at += 2;
                continue;
            }
            _ => {}
        }
        let Some(&[a, b]) = src.get(at + 2..at + 4) else { return false };
        let Some(body) = src.get(at + 4..at + 2 + usize::from(u16::from_be_bytes([a, b]))) else { return false };
        at += 4 + body.len();
        match marker {
            0xc0..=0xcf if !matches!(marker, 0xc4 | 0xc8 | 0xcc) => {
                if !matches!(marker, 0xc0..=0xc2) {
                    return false; // not Huffman-coded, or lossless
                }
                let Some(&n) = body.get(5) else { return false };
                if !ids.is_empty() || n == 0 {
                    return false; // libjpeg reads one frame
                }
                ids = (0..usize::from(n)).filter_map(|i| body.get(6 + 3 * i).copied()).collect();
                if ids.len() != usize::from(n) {
                    return false;
                }
                progressive = marker == 0xc2;
                at_bit = vec![[NONE; 64]; ids.len()];
            }
            0xda => {
                let Some(&n) = body.first() else { return false };
                let n = usize::from(n);
                let Some(&[ss, se, a]) = body.get(1 + 2 * n..4 + 2 * n) else { return false };
                let (first, last, ah, al) = if progressive { (ss, se.min(63), a >> 4, a & 15) } else { (0, 63, 0, 0) };
                for i in 0..n {
                    let Some(c) = ids.iter().position(|id| body.get(1 + 2 * i) == Some(id)) else { return false };
                    for k in usize::from(first)..=usize::from(last) {
                        let now = at_bit[c][k];
                        // A first scan sends what was never sent; a
                        // refinement moves a sent one down by one bit.
                        let follows = if ah == 0 { now == NONE } else { now == ah && al + 1 == ah };
                        if !follows {
                            return false;
                        }
                        at_bit[c][k] = al;
                    }
                }
                // The scan's data runs to the next marker that is not a
                // stuffed byte or a restart.
                while let Some(&[x, y]) = src.get(at..at + 2) {
                    if x == 0xff && !matches!(y, 0x00 | 0xd0..=0xd7 | 0xff) {
                        break;
                    }
                    at += 1;
                }
            }
            _ => {}
        }
    }
    !ids.is_empty() && at_bit.iter().all(|c| c[0] == 0 && c.iter().all(|&bit| bit != NONE))
}

fn png(src: &[u8]) -> Result<Picture, Failed> {
    let mut d = png::Decoder::new_with_limits(Cursor::new(src), png::Limits { bytes: PNG_EXTRA });
    d.set_transformations(png::Transformations::EXPAND | png::Transformations::STRIP_16);
    d.set_ignore_text_chunk(true);
    let head = d.read_header_info().map_err(bad)?;
    judge(head.width.into(), head.height.into())?;
    let mut r = d.read_info().map_err(bad)?;
    if r.info().animation_control.is_some() {
        return Err(Failed::Animated);
    }
    let profile = match declared(r.info()) {
        Declared::Srgb => None,
        Declared::Profile(p) => Some(p),
        Declared::Refused => return Err(Failed::Invalid),
    };
    let mut pixels = vec![0; r.output_buffer_size().ok_or(Failed::Invalid)?];
    let frame = r.next_frame(&mut pixels).map_err(bad)?;
    pixels.truncate(frame.buffer_size());
    r.finish().map_err(bad)?; // which way up it is may come after the picture
    let turn = r.info().exif_metadata.as_ref().map_or(Turn::default(), |e| turn(e));
    let samples = match frame.color_type {
        png::ColorType::Rgb => Samples::Rgb,
        png::ColorType::Rgba => Samples::Rgba,
        png::ColorType::Grayscale => Samples::Gray,
        png::ColorType::GrayscaleAlpha => Samples::GrayAlpha,
        png::ColorType::Indexed => return Err(Failed::Invalid),
    };
    Ok(Picture { w: frame.width, h: frame.height, pixels, samples, profile, turn })
}

fn webp(src: &[u8]) -> Result<Picture, Failed> {
    let mut d = image_webp::WebPDecoder::new(Cursor::new(src)).map_err(bad)?;
    let (w, h) = d.dimensions();
    judge(w.into(), h.into())?;
    if d.is_animated() {
        return Err(Failed::Animated);
    }
    // The decoder goes by the picture's own size and compares the canvas's,
    // which was judged, only afterwards.
    if webp_pictures(src).any(|size| size != Some((w, h))) {
        return Err(Failed::Invalid);
    }
    let icc = d.icc_profile().map_err(bad)?;
    let turn = d.exif_metadata().map_err(bad)?.map_or(Turn::default(), |e| turn(&e));
    let mut pixels = vec![0; d.output_buffer_size().ok_or(Failed::Invalid)?];
    d.read_image(&mut pixels).map_err(bad)?;
    let samples = if d.has_alpha() { Samples::Rgba } else { Samples::Rgb };
    Ok(Picture { w, h, pixels, samples, profile: icc.and_then(|icc| profile(&icc)), turn })
}

/// The size each picture in a WebP says it has, None for one that cannot be
/// read.
fn webp_pictures(src: &[u8]) -> impl Iterator<Item = Option<(u32, u32)>> + '_ {
    let mut at = 12usize;
    std::iter::from_fn(move || loop {
        let head = src.get(at..at.checked_add(8)?)?;
        let body = &src[at + 8..];
        let len = u32::from_le_bytes([head[4], head[5], head[6], head[7]]) as usize;
        at = at.checked_add(8 + len)?.checked_add(len % 2)?;
        let size = match &head[..4] {
            b"VP8 " => body.get(6..10).map(|b| (u32::from(u16::from_le_bytes([b[0], b[1]]) & 0x3fff), u32::from(u16::from_le_bytes([b[2], b[3]]) & 0x3fff))),
            b"VP8L" => body.get(1..5).map(|b| u32::from_le_bytes([b[0], b[1], b[2], b[3]])).map(|v| ((v & 0x3fff) + 1, (v >> 14 & 0x3fff) + 1)),
            _ => continue,
        };
        return Some(size);
    })
}
