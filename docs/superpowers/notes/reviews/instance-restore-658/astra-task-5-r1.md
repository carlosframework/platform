Task 5 review, round 1 of 3. Reviewed `6fdc6b19..f2dbba608eb17e51c239b9d35c48aa22d87dd970` against the task brief, approved spec rev 5, plan rev 4 and the controller's recorded rulings. The design decisions are not reopened.

1. **P1 — A corrupt current record can produce an eligible verdict.**

   Evidence: `internal/console/restore_proof.go:171-178` handles `LifetimeUnreadable` and a valid duplicate, but lets `LifetimeCorrupt` continue. `internal/provision/lifetime_judge.go:67-72` assigns that verdict on a decode error and returns it at lines 87-88. This includes malformed JSON and a body naming a different account, app or host (`internal/provision/lifetime.go:182-188`). The existing reader explicitly treats corruption as an error, not absence (`internal/console/lifetimes_read.go:20-24`).

   Failure scenario: start with the otherwise eligible create/delete fixture, then put `{` under its instance-record key while leaving its retired slot, origin and committed retirement intact. The judge reports a present corrupt record with an error. The proof ignores that error, passes the remaining rows and returns `Owner: true, Refusal: nil` at `restore_proof.go:239`. Thus the admission authority grants a restore despite being unable to read the current record. This is not protected by the later create planner: `internal/console/lifetimes_create.go:274-276` accepts a present corrupt body under a retired slot as a predecessor to replace. No cross-account data disclosure is claimed; the demonstrated defect is an affirmative admission on an unreadable record.

   Fix: return `unchecked(true, "read the record", obs.Err)` for `LifetimeCorrupt` as well as `LifetimeUnreadable`. Add cases for malformed JSON and a body whose identity disagrees with its key, on an otherwise eligible fixture, requiring R1/503 and no eligible payload. Also pair corruption with a later refusal to pin row 1's precedence.

   Fault family: **fail-closed source reads / admission row 1**. The plan's Global Constraints and row 1 require a source that cannot be read to refuse with R1, never pass.

2. **P2 — An explicit home-region request passes on a non-home console.**

   Evidence: `internal/console/restore_proof.go:66-67` defines `ask.Region` as already normalized. `internal/console/apiinstancemove.go:324-329` maps the configured home name to `""`. At `restore_proof.go:224`, the request comparison is skipped whenever that normalized value is empty. Non-home console placement is supported by `internal/console/server.go:664-668`; the feature's approved scope is the console's own region, not exclusively the home console.

   Failure scenario: `HomeRegion = "ie"`, console `Region = "uk"`, and an otherwise eligible stored body in `"uk"`. A request explicitly naming `"ie"` becomes `ask.Region == ""` and passes, just like an omitted region. The verdict chooses `"uk"` despite the caller naming a different region. The existing home-name test (`internal/console/restore_proof_test.go:438-440`) only exercises a home console.

   Fix: preserve whether the request supplied a region, alongside the normalized value (for example, `RegionSpecified bool`). When supplied, compare the normalized value with the stored/console region even when it is empty. Test a non-home console with omitted region, its own region, and the explicit home name: eligible, eligible, R5 respectively. Carry the presence bit through Task 6's two calls.

   Fault family: **explicit region selection / admission row 11**. A request naming any region other than the stored body's region must receive R5; omission alone allows the stored region to be chosen.

3. **P2 — An undecodable retained body gets R8 instead of R1.**

   Evidence: `internal/console/restore_proof.go:314-316` converts `provision.DecodeRecord` failure into an ordinary eligibility reason; lines 213-215 then answer R8/409. This differs from the treatment of malformed marks and slots and from admission row 1.

   Failure scenario: an otherwise eligible, normal, committed, restorable retirement has nonempty malformed `record_body` bytes. The proof cannot read its stored record, but tells the owner that the instance predates restore support. It correctly refuses, so this is P2 rather than P1.

   Fix: distinguish a decoding error from missing or disqualifying evidence in `retiredBody`'s result and route the decoding error to R1/503. Keep a genuinely absent body or retirement as R8. Add separate malformed-body and absent-body assertions.

   Fault family: **fail-closed source reads / admission row 1**, shared with finding 1; this instance returns the wrong refusal rather than admitting.

No P3 findings.

Verification and scope:

- Ran only `nice go test ./internal/console -run 'TestRestoreProof|TestRestoreCopyApproved' -count=1`: PASS, 54.900 s, default GOCACHE. The findings above are verified by source tracing; I did not add reproduction files or modify the implementation.
- The diff adds three files and changes no existing create path. Call-site inspection found no production caller of the new proof yet; Task 6 owns that wiring. Existing ordinary-create answers, checks and lock order are therefore unchanged by this task.
- For deadlock risk, inspected the proof's callees: `PendingForHost`, `HostLineage` and `NewestRetirement` query the store directly; the judge reads records/slots; `hostsMode` uses only the history mutex. No app or hostname lock is acquired. The test holding both locks passed.
- For provenance and newest-row selection, inspected `internal/console/lifetimes_store.go:174-193`, `:303-324` and `:402-410`. Query/scan errors propagate; lineage excludes void rows and orders by incarnation; retirement selection uses descending incarnation, creation time and rowid. The proof rejects empty/foreign lineage, missing slot-incarnation evidence and a newest retirement that is not normal, committed and restorable. The controller's R4 restriction is respected.
- For staging coverage, checked the production data-store wiring in `cmd/console/main.go:463-469`, bounded S3 listing in `internal/release/store.go:1074`, and promotion in `internal/activator/backend_exec.go:3849`. The new check lists the same whole `MovesPrefix(host)` with its trailing slash, without an LTX filter, and propagates list errors. Ownership precedes these detailed checks.
- `TestRestoreProofPrecedence` generates all 66 pairs of the 12 refusal-row builders (`internal/console/restore_proof_test.go:576-631`), rather than hand-listing pairs. The fixtures create and delete through real handlers. One discriminating witness checked by reading is `TestRestoreProofPendingRetirement`: it verifies a valid record before N1, requires R1 at begin/N1/N2, then requires eligibility after recovery. Removing pending detection or putting duplicate detection first fails that witness. The generated table's read-error builder covers a failed mark read, which does not expose the corrupt-record fallthrough in finding 1.

**NOT READY**
