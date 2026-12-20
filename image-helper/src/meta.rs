//! The one thing read from a source's metadata: which way up it is.

/// How the stored picture is turned to stand upright: mirrored left to right
/// first, then turned clockwise by quarters.
#[derive(Debug, Clone, Copy, PartialEq, Default)]
pub struct Turn {
    pub mirror: bool,
    pub quarters: u8,
}

impl Turn {
    /// Whether upright width and height are the stored ones swapped.
    pub fn sideways(self) -> bool {
        self.quarters % 2 == 1
    }
}

/// The turn an EXIF block asks for, none when it has no orientation or cannot
/// be read.
pub fn turn(exif: &[u8]) -> Turn {
    let (mirror, quarters) = match orientation(exif.strip_prefix(b"Exif\0\0").unwrap_or(exif)) {
        Some(2) => (true, 0),
        Some(3) => (false, 2),
        Some(4) => (true, 2),
        Some(5) => (true, 3),
        Some(6) => (false, 1),
        Some(7) => (true, 1),
        Some(8) => (false, 3),
        _ => (false, 0),
    };
    Turn { mirror, quarters }
}

fn orientation(tiff: &[u8]) -> Option<u16> {
    let big = match tiff.get(..4)? {
        b"II*\0" => false,
        b"MM\0*" => true,
        _ => return None,
    };
    let u16_at = |i: usize| -> Option<u16> {
        let b: [u8; 2] = tiff.get(i..i.checked_add(2)?)?.try_into().ok()?;
        Some(if big { u16::from_be_bytes(b) } else { u16::from_le_bytes(b) })
    };
    let b: [u8; 4] = tiff.get(4..8)?.try_into().ok()?;
    let first = if big { u32::from_be_bytes(b) } else { u32::from_le_bytes(b) } as usize;
    for i in 0..u16_at(first)? as usize {
        let entry = first.checked_add(2 + 12 * i)?;
        if u16_at(entry)? == 0x0112 {
            return u16_at(entry + 8);
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn survives_nonsense() {
        for exif in [&b""[..], b"II*\0", b"II*\0\xff\xff\xff\xff", b"MM\0*\0\0\0\x08\xff\xff", b"Exif\0\0II*\0\x08\0\0\0\x01\0\x12\x01"] {
            assert_eq!(turn(exif), Turn::default());
        }
        let six = b"MM\0*\0\0\0\x08\0\x01\x01\x12\0\x03\0\0\0\x01\0\x06\0\0\0\0\0\0";
        assert_eq!(turn(six), Turn { mirror: false, quarters: 1 });
    }
}
