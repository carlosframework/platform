Reviewed `36e9007a..aa72352a`, census round 1. All references below are to the reviewed source.

| Unit | Verdict and evidence |
|---|---|
| `runAgent` | **APPROVE** — existing shipping loops move into a helper; the added logger reads only counters. `internal/host/agent.go:1146`, `internal/host/logloops.go:18`. |
| `OpenRootFenceStore` | **APPROVE** — protected credentials, permissions, receipt checks, role and bucket remain unchanged. Only the meter option is added. `internal/hostfence/writer.go:32–69`. |
| `DirStore.ListETags` | **APPROVE** — unchanged walk and hashing; adds in-memory counting. `internal/release/store.go:769–806`. |
| `DirStore.ListSizes` | **APPROVE** — unchanged walk and metadata reads; adds counting. `internal/release/store.go:811–852`. |
| `DirStore.Open` | **APPROVE** — same path validation and safe open. `internal/release/store.go:515–528`. |
| `DirStore.getRaw` | **APPROVE** — moved `Get` body retains validation, locking and `safefile.ReadFile`; accepted-legacy disposition is appropriate. `internal/release/store.go:498–512`. |
| `DirStore.listDirsRaw` | **APPROVE** — moved directory read retains validation, locking and exclusions; accepted-legacy disposition is appropriate. `internal/release/store.go:868–894`. |
| `DirStore.listModRaw` | **APPROVE** — moved walk retains locking, filtering and exclusions; accepted-legacy disposition is appropriate. `internal/release/store.go:710–750`. |
| `DirStore.Get` | **APPROVE** — quiet retirement is appropriate: direct read moved to the separately inventoried `getRaw`. `internal/release/store.go:491–494`. |
| `DirStore.ListDirs` | **APPROVE** — quiet retirement is appropriate: normalizes the prefix and delegates to the inventoried reader. `internal/release/store.go:859–865`. |
| `DirStore.ListMod` | **APPROVE** — quiet retirement is appropriate: delegates to the inventoried walk and counts its result. `internal/release/store.go:702–705`. |

| Envelope | Verdict and evidence |
|---|---|
| `internal/awsinv` | **APPROVE** — meter option only; no credential, region or request changes. `clients.go:288`. |
| `internal/grouprollaws` | **APPROVE** — meter added beside unchanged endpoint and checksum settings. `objects.go:26`. |
| `internal/host` | **APPROVE** — marker client gains counting; shipping retains its existing sinks and identity reads; hourly logger is context-bound. `claimproduction_marker.go:27`, `logloops.go:18–26`. |
| `internal/hostfence` | **APPROVE** — authority checks and bounded transport retained. `writer.go:32–69`. |
| `internal/lease` | **APPROVE** — passes only the meter through `ClientOptions`; root credential restrictions remain. `endpoint.go:133–154`. |
| `internal/objstore` | **APPROVE** — meter added without changing endpoint configuration or credentials. `aws.go:130`. |
| `internal/release` | **APPROVE** — counting preserves existing operations; backoff is memory-only; explicit scope bumps use the existing CAS loop and fixed index key. `requestcount.go:44–81`, `retrybackoff.go:42–99`, `changeindex.go:138–178,227–231`, `batchdelete.go:109–125`, `conditional_delete.go:64–82`. |
| `internal/s3compat` | **APPROVE** — adds counting while retaining endpoint-only request modifications. `s3compat.go:71–88`. |
| `internal/s3meter` | **APPROVE** — classification reads existing parameters; counters use memory; both middleware handlers pass inputs through unchanged. No external read or new authority. `meter.go:186–245`. |
| `third_party/litestream/s3` | **APPROVE** — both client constructors receive the meter; existing client configuration remains intact. `replica_client.go:118–123,460,615`. |

| Record-write unit | Verdict and evidence |
|---|---|
| `DirStore.Put` | **APPROVE** — counted wrapper retains `putRaw` and successful-write bump conditions. `internal/release/store.go:541–565`. |
| `DirStore.PutFrom` | **APPROVE** — counter added before unchanged write and bump. `internal/release/store.go:608–616`. |
| `relayAcquire` | **APPROVE** — same lease key and CAS; successful acquisition additionally advances the local epoch. `internal/console/relayops.go:193–239`. |
| `relayPublishOnce` | **APPROVE** — removed write-site entry correctly becomes a forced delegation. `internal/console/relayops.go:851–853`. |
| `relayPublishOnceIf` | **APPROVE** — retains authority key, lease checks, gated publication and caller’s expected ETag. Unchanged background publication may be skipped; completing mutations force publication. `internal/console/relayops.go:866–921,2300–2311`. |
| `placeAppTarget` | **APPROVE** — placement checks and typed record writes remain; notification follows placement changes. `internal/console/fleets.go:1083–1152`. |
| `relayRotate` | **APPROVE** — issuer key, lease check and CAS remain; notification follows the attempted write. `internal/console/relayops.go:1940–1951`. |
| `registerFleetSecretsKey` | **APPROVE** — existing key-change refusals and writes remain; notification follows the registry write. `internal/console/fleetsecretskey.go:320–356`. |
| `claimAppWith` | **APPROVE** — creation and placement conditions remain; deferred notification covers adoption or placement. `internal/console/server.go:5593–5637`. |
| `BumpChangeIndexScope` | **APPROVE** — rejects empty scope and delegates to the existing CAS loop, whose sole destination is `control/changes.json`. `internal/release/changeindex.go:169,227–231`. |

Findings: **P1: none. P2: none. P3: none.**

Static checks confirmed all eight active root-unit digests and seven record-write digests match their source. Targeted tests could not start because Go attempted to update `go.mod` in the read-only filesystem; census test execution remains unverified. No files were edited, no subagents were spawned, and no full suites ran.

**READY**