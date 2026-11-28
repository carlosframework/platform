Reviewed `789dc667387e8c40b32718121ebc7c6bf251180a`.

- `relayAcquire` — **APPROVE**. Class `nonrecord` and kind `sel:Put` unchanged; digest matches. Renewal detection uses the existing pre-CAS lease read, adding no root-reachable input. Lease key, CAS and refusals remain unchanged (`internal/console/relayops.go:193`).
- `internal/host` envelope — **APPROVE**. `208148e0..789dc667` matches main’s `36e9007a..73326fd0` changes exactly, excluding diff metadata. No additional branch changes; all other overlay rows remain unchanged.
- Census conflict resolution — **APPROVE**. Main’s chain is preserved verbatim before the branch overlay; all 304 chain seals validate. The record-write inventory retains both disjoint sets of changes, and all 12 digests match.

No findings. Static verification only; no files edited, subagents spawned, or suites run.

READY