Round 1 found two merge blockers at `3aa2a4819e76b8f4434d8e42a4d961437efc3060`.

### P1

1. **The decoder can lose a transport error returned with the last bytes of a field.** A reader may return a complete 100-byte LTX header and a connection reset in the same call, then return EOF on the next read. `inputReader.Read` passes the bytes and reset to `io.ReadFull`, which discards the error because the header is full. The next page-header read reports `io.ErrUnexpectedEOF`. The test misses this case because its reader always delivers the error in a separate, zero-byte read. Preserve a pending non-EOF error at the decoder input and make `Close` honor it before reading the raw tail. Add decoder and compactor cases at both the file-header boundary and the zero-page terminator. **Invariant:** a transport error remains discoverable with `errors.Is` regardless of which read delivers it. [Decoder header read](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/third_party/ltx/decoder.go:128) · [Input reader](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/third_party/ltx/decoder.go:307) · [Raw tail read](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/third_party/ltx/decoder.go:80) · [Go’s `ReadFull` contract](/home/paulca/.local/go-dist/src/io/io.go:346) · [Test reader](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/lease/ltxtruncate_test.go:188)

2. **An unrecognized journal mode can count as current.** With source header bytes 18–19 equal to `(1,2)` and equal counters, `sourceHeader` returns `wal=false`. The box drill then counts the replica as current, and the hibernate drill records `not_stale`. The pinned SQLite reader checks byte 19 to decide whether to open the WAL, so `(1,2)` cannot establish rollback-journal freshness. Require `(1,1)` to award current, retain the existing `(2,2)` verdict, and report unknown for other pairs on the level-or-ahead path. Add a mixed-version fixture and preserve the existing lower-counter STALE rule. **Invariant:** current requires affirmative evidence of rollback-journal mode. [Mode detection](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/freshness.go:150) · [Current verdict](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/freshness.go:112) · [Hibernate mapping](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/hibernate_verify.go:779) · [Pinned SQLite WAL decision](/home/paulca/go/pkg/mod/modernc.org/sqlite@v1.55.0/lib/sqlite_g_0000000000003a80.go:8824)

### P2

None.

### P3

**The summary prints “1 are current.”** The mixed-freshness test pins that exact phrase. Use count labels such as “current 1, could not be judged 2” during the planned copy review. **Invariant:** the summary reads correctly for zero, one, and multiple replicas. [Summary](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/litestream.go:570) · [Output assertion](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/freshness_test.go:144)

### Verification

By inspection, the short-tail guard precedes the checksum slice, the zero-page marker still ends the page block, and complete inputs retain index, trailer, and checksum verification. The tests sweep every strict prefix of two real replicated files through the decoder and compactor, then exercise the former panic through a pinned lease restore. I found no healthy-file regression or added S3 request in the restore, compaction, console seed, drill, move, or `dbdoor` paths. The box drill retains its existing retry and exit conditions. The hibernate drill retains its lease check and returns unknown for an empty source path. [Prefix sweep](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/lease/ltxtruncate_test.go:147) · [Restore witness](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/lease/ltxtruncate_test.go:233) · [Restore and retry](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/litestream.go:516) · [Empty-path guard](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/sqlite-integrity-safe/internal/ops/hibernate_verify.go:905)

The read-only sandbox prevented the targeted Go test from starting. Network restrictions also prevented reading #1673 directly or posting the census verdicts to #280. The scope ruling used here is the one recorded in the pinned brief.

### Census

These verdicts cover root read authority at the reviewed tip.

| Unit or envelope | Verdict | Lines read and basis |
|---|---|---|
| `RestoreVerify` | APPROVE | `internal/ops/litestream.go:501–575,591–599` — same config, restore command, arguments, retry, and cleanup. |
| `Decoder.Close` | APPROVE | `third_party/ltx/decoder.go:69–121` — reads the existing stream and checks the file and snapshot checksums. The length guard precedes slicing. |
| `sourceHeader` | APPROVE | `internal/ops/freshness.go:92–110,136–150` and `internal/lease/check.go:399–413` — the replacement opens the same source path and reads the same first 28 bytes. |
| `inputReader.Read` | APPROVE | `third_party/ltx/decoder.go:30–38,305–321` — delegates to the supplied reader. It introduces no path or input selection. |
| `.` | APPROVE | `go.mod:102–110` — the fork comment changed. Both replacement targets are identical to the base. |
| `internal/ops` | APPROVE | `freshness.go:71–150`, `litestream.go:488–575`, `hibernate_verify.go:767–799,898–909` — the existing lease gate still precedes the local read. The empty-path guard returns before opening a file. |
| `third_party/ltx` | APPROVE | `decoder.go:30–38,69–121,149–206,286–322,351–385` — header, LZ4, index, and trailer handling use the caller’s stream or bytes already read from it. |

**NOT READY**