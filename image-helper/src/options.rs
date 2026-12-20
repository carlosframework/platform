//! The resize options, in the one form `internal/imageurl` gives them. The
//! edge has parsed them already; anything else is refused here.

#[derive(Debug, Default, Clone, PartialEq)]
pub struct Options {
    pub w: Option<u32>,
    pub h: Option<u32>,
    pub cover: bool,
    pub q: Option<u8>,
    f: Option<String>,
}

/// The format to answer in. Legacy is JPEG, or PNG when the source has
/// transparency.
#[derive(Debug, Clone, Copy, PartialEq)]
pub enum Class {
    Avif,
    WebP,
    Jpeg,
    Png,
    Legacy,
}

impl Class {
    pub fn parse(s: &str) -> Option<Class> {
        Some(match s {
            "avif" => Class::Avif,
            "webp" => Class::WebP,
            "jpeg" => Class::Jpeg,
            "png" => Class::Png,
            "legacy" => Class::Legacy,
            _ => return None,
        })
    }
}

pub fn parse(s: &str) -> Option<Options> {
    let mut o = Options::default();
    for part in s.split(',') {
        let (key, value) = part.split_once('=')?;
        match key {
            "w" => o.w = Some(number(value, 4096)?),
            "h" => o.h = Some(number(value, 4096)?),
            "q" => o.q = Some(number(value, 100)? as u8),
            "fit" if value == "cover" => o.cover = true,
            "f" if ["avif", "webp", "jpeg", "png"].contains(&value) => o.f = Some(value.to_owned()),
            _ => return None,
        }
    }
    let sized = if o.cover { o.w.is_some() && o.h.is_some() } else { o.w.is_some() || o.h.is_some() };
    // Writing it out again refuses keys out of order or twice, and zeros in
    // front of a number.
    (sized && o.canonical() == s).then_some(o)
}

fn number(s: &str, most: u32) -> Option<u32> {
    if s.is_empty() || !s.bytes().all(|b| b.is_ascii_digit()) {
        return None;
    }
    s.parse().ok().filter(|n| (1..=most).contains(n))
}

impl Options {
    fn canonical(&self) -> String {
        let parts = [
            self.w.map(|n| format!("w={n}")),
            self.h.map(|n| format!("h={n}")),
            self.cover.then(|| "fit=cover".to_owned()),
            self.q.map(|n| format!("q={n}")),
            self.f.as_ref().map(|f| format!("f={f}")),
        ];
        parts.into_iter().flatten().collect::<Vec<_>>().join(",")
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // The rows of internal/imageurl's TestParseOptionsTable, with those that
    // carry a signature refused: the edge takes it off.
    #[test]
    fn parses_what_the_edge_does() {
        for s in ["w=80", "h=80", "w=80,h=80", "w=80,h=80,fit=cover", "w=4096,q=100,f=png", "w=1,h=1,fit=cover,q=1,f=avif", "w=80,f=webp", "w=80,f=jpeg"] {
            assert!(parse(s).is_some(), "refused {s}");
        }
        for s in [
            "", "fit=cover", "w=80,fit=cover", "h=80,fit=cover", "w=80,fit=inside", "w=80,f=auto", "h=80,w=80", "w=80,w=80", "w=080", "w=0", "w=4097",
            "q=0", "q=101", "w=80,x=1", "w=80,", ",w=80", "w=+80", "w=8 0", "W=80", "w=80,f=gif", "w=80,s=", "w=80,q=0", "w=80,q=050", "w=-1",
            "w=99999999999999999999", "w", "w=", "=80", "w==80", "w=80,,h=80", "q=80", "f=png", "w=80,fit=cover,h=80", "w=80,s=abcdefgh.AAAAAAAAAAAAAAAAAAAAAA",
        ] {
            assert!(parse(s).is_none(), "took {s}");
        }
    }
}
