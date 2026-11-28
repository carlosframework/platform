# Derived fixtures, not captures

The 18 `.show`, `.all.show` and `.cat` files here started as the systemd 257
capture that `capture.json` describes: run `20261109T074820-cf2de7`,
invocation 24, linux-arm64, instance `i-058f07e6f448797bb`.

Commit c6a3b2c1 (gVisor slice 2, F7) then edited every one of them by hand.
It inserted `--platform=systrap --directfs=true` into the runsc argv, after
`--overlay2=none`, and changed nothing else:

- each `.cat` file: its `ExecStart=` line (6 lines);
- each `.show` and `.all.show` file: its `ExecStart=` and `ExecStartEx=`
  lines (24 lines).

So `capture.json`'s `bytes` and `sha256` are the original capture's, not
these files'. The timestamps, PIDs and other process metadata are from a
unit that ran without the two flags; they are not evidence that systemd or
runsc ran with them. A fresh capture from a box running the pinned argv
replaces these files and this note.
