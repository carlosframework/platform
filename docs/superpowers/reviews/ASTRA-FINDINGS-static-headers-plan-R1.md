Reviewed `c9c260afa1f3afeb156825cbbbd3ef22361d0778` against spec rev 4 and the named code at `a8b52609`. No files changed, subagents spawned, or tests run.

1. **P1 — Task 1, Step 3: the redirect regression command cannot compile.**

   [Steps 1–3](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:59) create tests referencing `parseHeaders` and `headerRules`, explicitly expect undefined-symbol failures, then require the redirect tests to pass before Step 4 defines those symbols. `-run` selects execution, not compilation: Go compiles all package test files ([Go source:64](/home/paulca/.local/go-dist/src/cmd/go/internal/test/test.go:64)).

   **Failure scenario:** following the steps leaves `headers_test.go` uncompilable during the supposedly passing regression check.

   **Fix:** factor and verify `pathPattern` before adding the new tests, or temporarily move the new test file aside for that check.

   **Fault family:** test checkpoints must have their compilation prerequisites.

2. **P1 — Task 2, Step 5: revalidation cannot pass until Task 3’s cache exclusion exists.**

   [Task 2:86](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:86) enables the shared cache and requires a 200 followed by an `If-None-Match` request returning 304. Static routes remain eligible at [edge.go:2072](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2072); their new positive `max-age` permits storage at [edge.go:2191](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2191). A hit replays the stored status and body without checking conditions ([edge.go:2479](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/edge.go:2479)).

   **Failure scenario:** the initial GET stores a 200; revalidation returns that 200, failing Task 2’s required passing gate. A subsequent range request can likewise receive the cached 200.

   **Fix:** combine Tasks 2 and 3 into one implementation checkpoint: demonstrate the cache failures after header wiring, apply the exclusion, then run the combined passing gate before committing and reviewing.

   **Fault family:** static conditional responses must reach the file handler.

3. **P2 — Task 2, Steps 3–4: late-header synchronization is missing.**

   The complete writer interface at [plan:84](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:84) only synchronizes headers at status time. Neither its implementation step nor its wiring adds finalization. The approved [spec:205](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:205) explicitly requires late additions to propagate, following [gzipWriter.finish:266](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/internal/edge/compress.go:266).

   **Failure scenario:** a declared trailer assigned after `WriteHeader` remains in the private map and never reaches the underlying writer. Current `ServeContent` need not emit trailers for this to be a missing specified contract.

   **Fix:** specify trailer synchronization on completion, wire it with a defer around serving, and add a test assigning a trailer after the final status.

   **Fault family:** response-writer header ownership and late-header propagation.

4. **P2 — Task 3, Step 1: the tests do not independently prove lookup and storage exclusion.**

   Both tests at [plan:112](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:112) start empty and infer bypass from two requests reaching the handler. The [spec:263](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:263) requires both lookup and store bypass.

   **Failure scenario:** disabling only storage makes both tests pass while lookup remains active. Conversely, disabling only lookup also passes while responses continue being stored.

   **Fix:** retain these behavioral checks, assert the exact cache key remains absent after serving, and separately seed a live sentinel entry with `Cache.Put` before requesting the same key. Assert the handler’s response wins for both local and proxied static routes.

   **Fault family:** independent enforcement of cache admission and retrieval.

5. **P2 — Task 1, Step 1: ship-refusal coverage omits required error classes.**

   [Plan:66](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:66) exercises `PackDir` only with an unsupported header. Other invalid inputs are tested directly against the parser. [Spec:317](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/specs/2026-10-29-static-headers-design.md:317) requires ship-level tests for bad values, misplaced header lines, empty blocks, and limits too.

   **Failure scenario:** a regression that mishandles one parser-error category at the packing boundary can pass the planned tests.

   **Fix:** make the `PackDir` test table-driven across the specified categories, checking `_headers` and the applicable line or limit diagnostic.

   **Fault family:** ship-time validation must reject every invalid configuration class.

6. **P2 — Task 5, Steps 2–4: final changes are never explicitly committed, pushed, and gated.**

   The only push occurs before census generation and review fixes ([plan:132](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/docs/superpowers/plans/2026-10-29-static-headers.md:132)). The plan then proceeds directly to merge. [AGENTS.md:185](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/static-headers/AGENTS.md:185) requires green CI on the exact tip.

   **Failure scenario:** generated census files or review fixes remain local, while the remote branch still has its earlier failing census run; the merge is refused.

   **Fix:** add an explicit final commit/push step for census and review changes, update the branch description, and wait for green CI on the full SHA supplied to `-expect`.

   **Fault family:** the reviewed, tested, and merged revisions must agree.

The proposed address-backed static route reaches the intended cache path. The file-replacement technique detects replayed bytes, and the separate golden fixture can compile before Task 2’s implementation.

**NOT READY**