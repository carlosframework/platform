Reviewed **dc30dbca29908f8ef921440e07f35f345fdfaf1e**, round **3 of 3**, restricted to the specified delta from `709ba857`. Earlier approvals remain unchanged.

All six scoped declaration hashes, three envelope hashes, chain seals and eight record-write re-pins match. Main’s dispositions and bases are preserved.

Paths below are repository-relative. Record-write rows cite `internal/provision/region_ha_p1a_census_test.go`; their source and re-pins are unchanged since round two.

| Unit or envelope | Class | Verdict | Lines read |
|---|---|---|---|
| `internal/host/agent.go:haRecordFacts` | Revised new / legacy | APPROVE | 3573–3601; `boxjudge.go` 21–34; `provision/lifetime_judge.go` 45–107, 133–152 |
| `internal/host/claimcensus.go:claimUnitCensus` | Body / authority | APPROVE | 166–216; `retiredunits.go` 10–22; `hostbox/empty_census.go` 176–224, 260–338 |
| `internal/host/agent.go:runAgent` | Body / authority | APPROVE | 239–289, 423–489, 802–807, 921–954, 1084–1093; merge diff |
| `internal/host/edgesfile.go:edgesFileWriteClaims` | Sites / authority | APPROVE | 522–595, 759–817; loop 1054–1066, 1095–1114 |
| `internal/activator/activator.go:Service.sweepOnce` | Body / legacy | APPROVE | 4644–4658, 5150–5202; `tenancies.go` 14–47 |
| `internal/activator/activator.go:type Service` | Body / authority | APPROVE | 1232–1254; merge diff |
| `.` | Envelope | APPROVE | `apimode.go` 5282–5296; `assets_cli.go` 144–180; both identical to main |
| `internal/activator` | Envelope | APPROVE | Rows above; `tenancies.go` 1–80; other merged files identical to main |
| `internal/host` | Envelope | APPROVE | Host rows above; `retiredunits.go` 10–22; other merged files identical to main |
| `Server.handleAPIImportStopped` | Record-writer / re-pin | APPROVE | Census 50, 59–72 |
| `Server.handleAPIInstanceMoveRequest` | Record-writer / re-pin | APPROVE | Census 51, 59–72 |
| `Server.attachDomainAs` | Record-writer / re-pin | APPROVE | Census 52, 59–72 |
| `Server.placeAppTarget` | Record-writer / re-pin | APPROVE | Census 53, 59–72 |
| `bootstrapWith` | Key-site / re-pin | APPROVE | Census 54, 59–72 |
| `Publisher.Commit` | Nonrecord / re-pin | APPROVE | Census 55, 59–72 |
| `SetRecordRegion` | Record-writer / re-pin | APPROVE | Census 56, 59–72 |
| `Reconcile` | Key-site / re-pin | APPROVE | Census 57, 59–72 |

The retirement classification accepts only the two compiled filenames as regular files and the one exact enablement link. Its consumer compares the raw symlink target without following it. The HA lookup uses the existing lifetime judge; stale, retired or unreadable lifetimes return errors. The merged asset-cache and metrics changes preserve main’s rulings.

**P1:** None found.

**P2:** None found.

**P3:** None newly identified. The round-one follow-up remains: replace the generated card’s census-owner escalation wording with reviewer rejection and findings.

Targeted census tests could not start because the read-only sandbox refused Go’s work directory. This is static review approval, not a test-pass claim. No files edited, subagents spawned or full suites run; GOCACHE was left unset.

**READY**