Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-INTERACTIVE-PASSKEY-TASK78-R2.md, fix commit 794925cd2. Round 2. Final answer verbatim below.

R1 P1 — **Partly resolved:** cancellation now reaches re-check and consumption, but a blocked reader can prevent disconnect detection.
R1 P2 — **Resolved:** the app timer uses the remaining duration from attach; the no-limit path is unchanged.

**P1 — A pending frame defeats the new disconnect checks.** The cancellation goroutine and `legGone` checks depend on `leg.gone` closing ([apiinteractiveapproval.go:116](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractiveapproval.go:116)). However, `readCLI` sends frames through an unbuffered channel and can block there indefinitely ([apiinteractiveapproval.go:263](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractiveapproval.go:263)).

After `wait` returns ready, nothing receives those frames during re-check. If a keepalive arrives then and the CLI disconnects, the reader remains blocked delivering that frame. It cannot observe the disconnect or read deadline. Consequently, the new check before commit returns false ([apiinteractiveapproval.go:507](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractiveapproval.go:507)), the approval becomes `used`, and admission can write the grant and start row before `awaitBox` resumes receiving.

The regression closes an otherwise idle connection and explicitly waits for `leg.gone`; it misses this blocked-delivery case ([apiinteractiveapproval_test.go:566](/home/paulca/.cache/platform-passkey-gate/internal/console/apiinteractiveapproval_test.go:566)).

**Invariant:** approval authority dies with its connection, including while ready and during re-check. **Fix direction:** keep the single reader observing connection closure and deadlines independently of frame consumption during re-check. Add a synchronized regression with a pending frame followed by disconnect, asserting cancellation and no consume, grant or start row.

This repeats R1’s fault family, triggering stopping rule 2. Stop further fixes pending Paul’s choice; I recommend enforcing this invariant in one place with that guard test.

Static review at the named commits using `git show`; no files changed or tests run.

NOT READY