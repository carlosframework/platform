//! The CARLOS image helper (edge image resize spec §7 and §8). systemd starts
//! one for each connection to its socket, with the connection as stdin and
//! stdout. It does one job and exits; the edge reads the end of the
//! connection as proof that it has gone.
//!
//! The wire is `internal/imagewire`'s. The helper opens no file and no
//! socket, and reads no environment.
#![forbid(unsafe_code)]

mod colour;
mod decode;
mod encode;
mod meta;
mod options;
mod transform;
mod wire;

use std::io::{self, Read};
use std::panic;
use std::process::exit;
use std::thread;

/// Part of every stored copy's key, so each published version has its own.
const ENGINE: &str = concat!("carlos-image-", env!("CARGO_PKG_VERSION"));

/// All the memory a job may take, the C libraries' included (plan 2, Paul's
/// ruling of 2026-12-15: one hard limit). A job that would take more ends
/// without a reply, and the edge answers it as `invalid`. It sits under the
/// unit's MemoryMax of 512 MiB, which also counts what the kernel holds for
/// the process, so the cap is what ends a job and the unit only backs it.
const MEMORY: u64 = 480 << 20;

/// Whether `f=auto` may choose AVIF: the verdict of plan 2's R4.
const AVIF: bool = true;

fn main() {
    if rlimit::setrlimit(rlimit::Resource::DATA, MEMORY, MEMORY).is_err() {
        exit(3);
    }
    // One line for the journal, with nothing from the image in it.
    panic::set_hook(Box::new(|p| {
        let at = p.location().map_or(String::new(), |l| format!(" at {}:{}", l.file(), l.line()));
        eprintln!("carlos-image: gave up on an image{at}");
    }));
    let mut input = io::stdin().lock();
    let reply = match wire::read_request(&mut input) {
        Err(_) => wire::Reply::status("invalid"),
        Ok(wire::Request::Info) => wire::Reply::info(ENGINE, AVIF),
        Ok(wire::Request::Transform { options, class, len }) => {
            let mut source = vec![0; len];
            if input.read_exact(&mut source).is_err() {
                exit(3);
            }
            drop(input);
            leave_with_the_edge();
            let job = panic::catch_unwind(move || transform::run(source, &options, class));
            wire::Reply::outcome(job.unwrap_or(transform::Outcome::Invalid), ENGINE)
        }
    };
    exit(if wire::write_reply(&mut io::stdout().lock(), &reply).is_ok() { 0 } else { 3 });
}

/// The edge sends nothing after the request, and ends its side only to give
/// the job up. So the end of the input, or any byte more, ends the process,
/// whatever it is doing.
fn leave_with_the_edge() {
    thread::spawn(|| {
        let _ = io::stdin().lock().read(&mut [0]);
        exit(3);
    });
}
