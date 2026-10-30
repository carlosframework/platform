Round 1 of 3, commit `f6a309bf67d5a45f0f7ee72ff349fd5349c38e97`.

**Findings:** P1: none. P2: none. P3: none.

The takeover preserves all required exclusions: same boot, different instance or reference, missing identity, older owners without a boot ID, and HA locks. It still uses the classified ETag and increments the generation once.

Mixed-version readers remain safe: old readers classify boot-bearing owners as legacy and respect expiry; HA owners retain their existing format. The legacy wake retains the local database. Release obligations remain conditional on ETags, without dependence on the previous PID or boot.

The boot read fails conservatively to an empty value and introduces no platform-specific API. The edge unit’s sandbox leaves the kernel path readable. Error wrapping preserves callers’ decisions and limits appended stderr to 200 bytes.

Census verdicts:

| Unit or envelope | Verdict and evidence |
|---|---|
| `systemctlControlGroup` | **APPROVE** — command, arguments and successful parsing unchanged; only error wrapping changes. `control.go:168` |
| `systemctlUnitMainExit` | **APPROVE** — same query and exit-policy parsing; no weakened check. `control.go:135` |
| `systemctlUnitState` | **APPROVE** — same query; failures remain failures. `control.go:101` |
| `readBootID` | **APPROVE**, including `legacy/accepted-legacy` disposition — production reads a fixed kernel path, with no tenant-controlled path selection. `haself.go:27` |
| `internal/activator` | **APPROVE** — bounded diagnostic wrapping adds no authority or root input. `control.go:199` |
| `internal/hafresh` | **APPROVE** — boot serialization excludes HA; takeover requires the approved identity conditions. `owner.go:40`, `owner.go:122` |
| `internal/host` | **APPROVE** — startup and identity retry carry the fixed-path boot read; cloud identity completeness is unchanged. `haself.go:27`, `haself.go:70` |
| `internal/lease` | **APPROVE** — HA refusal precedes the exception; conditional-write and generation safeguards remain intact. `legacytake.go:58`, `legacytake.go:90` |

Validation limits: changed Go files pass formatting checks; the scoped diff passes whitespace checks. Targeted tests could not start because the sandbox denied Go’s work directory. Cross-compilation and census execution remain unverified. Network restrictions prevented reading #451 or recording verdicts on #280. No files changed.

**READY**