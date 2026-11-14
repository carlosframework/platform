Reviewed `fe516719e18e85445c2972fd4a69b3393d9557cf` against local `amadan/main`, within the brief’s round-2 scope.

No P1, P2, or P3 findings.

Round-1 P2: **resolved**. Snapshot acquisition now occurs under `n.mu`, matching peer creation ([burst_notice.go:395](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edge/burst_notice.go:395), lines 395–406).

The icon exclusion requires a plain 404 with no guard verdict. Hard/probe matches still count, and cool-down refusal runs before the observer’s exclusion. Both checks start from `r.URL.Path`; catalogue normalization and query matching retain priority through the verdict. Empty paths are safe; trailing slashes are not treated as icon filenames.

`TestBurstIconMissesNeverCount` tests its stated behavior through a real Edge: repeated icon 404s produce no counts or trips, followed by ordinary misses that trip the same client. It does not directly cover icon-shaped catalogue matches or escaping variants.

Census verdicts:

- **`Edge.noteBurst`: APPROVE**, retaining `legacy / accepted-legacy`. Read [guard.go:287](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edge/guard.go:287), lines 287–352. The added string check introduces no file, store, registry, or execution access and preserves catalogue verdicts.
- **`internal/edge` envelope: APPROVE.** Read the changed functions and tests, including `guard.go` lines 297–352 and [burst_notice.go:252](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edge/burst_notice.go:252), lines 252–305 and 362–498; traced guard callers in `edge.go` lines 2864–2909 and `static.go` lines 638–703. No new tenant-controlled root access; signing, transport checks, static-file exemptions, and record-only behavior remain intact.
- **`internal/edgeguard` envelope: APPROVE.** Read [catalogue.go:114](/home/paulca/github.com/carlosframework/platform-probe-burst-block-491/internal/edgeguard/catalogue.go:114), lines 114–171, and the changed lookup test. Promotion changes the existing rule’s mode without adding input paths or weakening its checks.

`git diff --check` passed. Targeted tests could not start: the read-only sandbox denied Go’s work-directory creation. No files changed; no full suites run.

READY