Review: Task 7, round 1  
Diff: `8d8670fc9..8d5d84693`  
Read-only review; no builds, tests, or edits performed.

No P1 findings.

**P2 — Malformed key columns with trailing closing delimiters are accepted**

- **Evidence:** `internal/edge/imagekeys.go:64` trusts `provision.DecodeImageKeys`. That decoder uses `dec.More()` to detect trailing data at `internal/provision/imagekeys.go:101`. `More` returns false for `]` and `}`; it does not establish end-of-input. This is a defect in the Task 5 dependency that Task 7 now consumes.
- **Failure scenario:** Append `]` or `}` to an otherwise valid encoded key list containing an envelope for this app. The first decode succeeds, `More()` returns false, and the malformed column supplies keys to `imageKeyCache.keys`. A signature can therefore verify despite the requirement to refuse undecodable columns.
- **Test gap:** `internal/edge/imagekeys_test.go:153` checks truncated JSON only. The decoder’s trailing-data case at `internal/provision/imagekeys_test.go:99` appends `[]`, which does not expose this defect.
- **Concrete fix:** After decoding the list, attempt a second decode and require `io.EOF`. Add cases appending `]`, `}`, and closing delimiters followed by further data. Assert rejection by the decoder and no returned keys with both cold and populated caches.
- **Fault family:** Fail-closed parsing of the route’s key column. This does not bypass envelope binding or forge a key, so P2 is appropriate.

No P3 findings.

READY AFTER FIXES