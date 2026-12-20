//! One request and one reply, as `internal/imagewire` frames them: a 4-byte
//! big-endian length, at most `MAX_HEADER`, that many bytes of JSON, and then
//! the source or the output.

use crate::options::{self, Class, Options};
use crate::transform::Outcome;
use serde_json::{json, Value};
use std::io::{self, Read, Write};

const MAX_HEADER: usize = 4096;
const MAX_SOURCE: u64 = 32 << 20;
pub const MAX_OUTPUT: usize = 16 << 20;

#[derive(Debug)]
pub enum Request {
    Info,
    Transform { options: Options, class: Class, len: usize },
}

/// A request that is not one this helper takes. The edge never sends one.
#[derive(Debug)]
pub struct Refused;

impl From<io::Error> for Refused {
    fn from(_: io::Error) -> Self {
        Refused
    }
}

pub fn read_request(r: &mut impl Read) -> Result<Request, Refused> {
    let mut n = [0; 4];
    r.read_exact(&mut n)?;
    let n = u32::from_be_bytes(n) as usize;
    if n == 0 || n > MAX_HEADER {
        return Err(Refused);
    }
    let mut head = vec![0; n];
    r.read_exact(&mut head)?;
    let head: Value = serde_json::from_slice(&head).map_err(|_| Refused)?;
    if head["v"].as_u64() != Some(1) {
        return Err(Refused);
    }
    let len = match &head["src_len"] {
        Value::Null => 0,
        v => v.as_u64().ok_or(Refused)?,
    };
    match head["op"].as_str() {
        Some("info") if len == 0 => Ok(Request::Info),
        Some("transform") if (1..=MAX_SOURCE).contains(&len) => Ok(Request::Transform {
            options: options::parse(head["options"].as_str().ok_or(Refused)?).ok_or(Refused)?,
            class: Class::parse(head["class"].as_str().ok_or(Refused)?).ok_or(Refused)?,
            len: len as usize,
        }),
        _ => Err(Refused),
    }
}

pub struct Reply {
    head: Value,
    body: Vec<u8>,
}

impl Reply {
    pub fn status(status: &str) -> Reply {
        Reply { head: json!({ "status": status }), body: Vec::new() }
    }

    pub fn info(engine: &str, avif: bool) -> Reply {
        Reply { head: json!({ "status": "info", "engine": engine, "avif": avif, "inputs": ["jpeg", "png", "webp"] }), body: Vec::new() }
    }

    /// A resized body says which engine made it: the edge stores it only
    /// under the engine it armed on.
    pub fn outcome(o: Outcome, engine: &str) -> Reply {
        match o {
            Outcome::Resized { media_type, body } if !body.is_empty() && body.len() <= MAX_OUTPUT => {
                Reply { head: json!({ "status": "resized", "type": media_type, "len": body.len(), "engine": engine }), body }
            }
            Outcome::Resized { .. } | Outcome::Invalid => Reply::status("invalid"),
            Outcome::TooLarge => Reply::status("too-large"),
            Outcome::Passthrough => Reply::status("passthrough"),
        }
    }
}

pub fn write_reply(w: &mut impl Write, r: &Reply) -> io::Result<()> {
    let head = r.head.to_string();
    w.write_all(&(head.len() as u32).to_be_bytes())?;
    w.write_all(head.as_bytes())?;
    w.write_all(&r.body)?;
    w.flush()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn read(head: &str) -> Result<Request, Refused> {
        let mut b = (head.len() as u32).to_be_bytes().to_vec();
        b.extend(head.as_bytes());
        read_request(&mut &b[..])
    }

    #[test]
    fn takes_what_the_edge_sends() {
        assert!(matches!(read(r#"{"v":1,"op":"info"}"#), Ok(Request::Info)));
        let Ok(Request::Transform { options, class, len }) = read(r#"{"v":1,"op":"transform","options":"w=80,h=80,fit=cover","class":"webp","src_len":7,"later":true}"#) else {
            panic!("refused");
        };
        assert!(options.cover && options.w == Some(80) && class == Class::WebP && len == 7);
    }

    #[test]
    fn refuses_the_rest() {
        for head in [
            "",
            "{}",
            "[1]",
            r#"{"v":2,"op":"info"}"#,
            r#"{"v":1,"op":"info","src_len":1}"#,
            r#"{"v":1,"op":"other"}"#,
            r#"{"v":1,"op":"transform","options":"w=80","class":"webp"}"#,
            r#"{"v":1,"op":"transform","options":"w=80","class":"webp","src_len":-1}"#,
            r#"{"v":1,"op":"transform","options":"w=80","class":"webp","src_len":33554433}"#,
            r#"{"v":1,"op":"transform","options":"w=80","class":"gif","src_len":7}"#,
            r#"{"v":1,"op":"transform","options":"w=080","class":"webp","src_len":7}"#,
            r#"{"v":1,"op":"transform","class":"webp","src_len":7}"#,
        ] {
            assert!(read(head).is_err(), "took {head}");
        }
        assert!(read(&format!(r#"{{"v":1,"op":"info","x":"{}"}}"#, "a".repeat(MAX_HEADER))).is_err());
        assert!(read_request(&mut &[0, 0, 0, 9, b'{'][..]).is_err());
    }
}
