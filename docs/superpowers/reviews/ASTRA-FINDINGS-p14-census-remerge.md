# P14 census re-approval

Reviewed `9f946999b21284c226c606b83a2fd002cab813a3` against R4 `81452c3cc`, P14 parent `82a4ad8b3` and main parent `ea4c03354`.

| Envelope | Recomputed SHA-256 prefix | Verdict |
|---|---|---|
| `.` | `3cb2c0316413` | APPROVE |
| `internal/objstore` | `4fd497fd3c13` | APPROVE |

Both full hashes match the overlay. Main's chain is an exact prefix. P14 preserves its final seal `53085563f753…` and changes no root-read units or dispositions.

The root change from `45abce6c60ab…` comes entirely from main. The root file sets are disjoint and every changed file matches its contributing parent byte for byte.

The merge preserved P14's objstore bytes. Since R4, `region.go:284–289` rejects empty regions in present provisioned blocks while allowing interrupted grants. The remaining production changes are the repair error at line 35 and comments there and in `walk.go:425–434`.

No new P14 authority. Main's account allow-list gates managed fleet allocation. Its region-host IAM change narrows data-bucket version access and leaves store grants unchanged. The authority inventory tracks the regional constructor. The record-write inventory retains main's host-retire fence and re-pins only `Server.runFrom` with its classification unchanged.

All five census tests passed, including record-write and J4 (41,935 reachable declarations, zero failures).
