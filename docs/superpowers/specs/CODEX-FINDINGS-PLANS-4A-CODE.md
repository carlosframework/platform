Reviewed `8fdccd30d76124f7245d15a7604ec9d240e6755f` against `606afcb9c2ab7749ba7b5d54f5d93a54018f8bcd`. Five **Important** findings; no Critical findings.

1. **Important — the hourly pass can erase recorded notice.**  
   [plangrace_store.go:82](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:82) unconditionally replaces `notice_at`. If the pass reads a row, an owner’s page or CLI request records notice, and the pass then upserts its snapshot, notice returns to zero. The email-marking upsert has the same problem. This violates Review Focus 1 without any usage or period change. Preserve concurrent notice within the same over-cap episode, using an atomic update or transaction.

2. **Important — notice is not tied to the episode actually displayed.**  
   [plangrace_store.go:108](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:108) checks only account, cap, level and an empty notice timestamp. Across midnight, a request can read yesterday’s over-email row, the pass can replace it with today’s newly over row, and the request can credit yesterday’s warning to today’s episode. The supplied timestamp can even precede the new `first_over`. Match the observed period and episode when recording notice, and reject timestamps before `first_over`.

3. **Important — an error page can count as banner notice.**  
   [plangracepass.go:242](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangracepass.go:242) records notice while constructing page data. On the account home, this happens before `AppsIn` and `Assemble`; either can fail, causing [server.go:3246](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/server.go:3246) to render a separate error page without the banner. An owner who never received the warning therefore starts the notice clock. Record notice only on the rendering path that actually serves the banner.

4. **Important — expired periods remain eligible for `afterGraceDue`.**  
   [plangrace.go:122](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace.go:122) does not compare `st.Period` with the current period. An October bandwidth row with notice received on October 25 becomes eligible on November 1, although November must start clean. This persists until successful reevaluation, and measurement failures deliberately retain the old row. Since Plan 4b consumes this predicate, it must reject expired daily/monthly periods. Warning readers also currently display those expired rows.

5. **Important — upload and streaming clients bypass warnings.**  
   [auth.go:406](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/auth.go:406) installs the transport only on the JSON client. `doMultipartHeaders` and `doStream` construct separate clients at lines 533 and 575. A `carlos ship` with explicit account and app flags can make only the multipart request, so it neither requests nor prints the account warning. Share the warning transport with these clients while preserving their existing streaming deadlines and redirect policy.

The SQL interleavings in findings 1–2 were reproduced using an in-memory SQLite database. Targeted Go tests could not start: the read-only sandbox denied creation of Go’s build directory.

The other Review Focus checks look correct in sequential execution: evaluation preserves clocks within a period, clears them on recovery or rollover, and never rolls counts or sizes; members and undeclared old CLI requests earn no notice; successful reminders are spaced by 24 hours; unavailable delivery does not record email notice. Measurements use decimal GB, floor awake hours, treat missing statements as zero, and reject unswept storage. Owner filtering and account-scoped email data are intact. Plans-off guards suppress rows and warning output. The hourly reads are console-side; the pass adds no per-box polling, though it also lists instance keys for running-things counts.

Census verdicts below answer the root-read safety question separately from these correctness findings.

| Unit | Verdict and basis |
|---|---|
| [cmd/console/main.go:606](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/cmd/console/main.go:606), `serve` | **Approve.** Adds the registered worker; existing data paths and service identity remain unchanged. |
| [store.go:552](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/store.go:552), `Store.migrate` | **Approve.** Calls fixed-schema DDL on the existing console database. |
| [layout.html:594](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/templates/layout.html:594), `external` | **Approve.** Renders escaped strings through the embedded template; no new path or execution input. |
| [plangrace_store.go:9](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:9), `Store.migratePlanGrace` | **Approve technically.** Literal DDL for the console’s own table. |
| [plangrace_store.go:43](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:43), `Store.CapStates` | **Approve technically.** Parameterized account-scoped query. |
| [plangrace_store.go:75](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:75), `Store.PutCapState` | **Approve technically.** Parameterized state write; no new privileged input path. |
| [plangrace_store.go:90](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:90), `Store.DeleteCapState` | **Approve technically.** Parameterized deletion scoped to account and cap. |
| [plangrace_store.go:98](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/plangrace_store.go:98), `Store.RecordCapNotice` | **Approve technically.** Dynamic SQL contains placeholder punctuation only; values remain bound parameters. |
| [mailcounts.go:325](/home/paulca/.cache/tmp/claude-1001/plans-4-notices-grace/internal/console/mailcounts.go:325), `Store.AccountSends` | **Approve technically.** Parameterized account/day aggregate over existing console data. |

The six new `plans-4a-store` dispositions remain census-owner decisions under the repository policy; technical approval does not substitute for that classification ruling.

| Re-pinned envelope | Verdict |
|---|---|
| `.` | **Approve.** Transport wrapper adds header handling and stderr output; no privileged reader added. |
| `cmd/console` | **Approve.** Worker startup preserves existing authority boundaries. |
| `internal/console` | **Approve.** Fixed-table SQL, authenticated warning gates, owner-only delivery, and usage reads keyed by resolved account and server-generated dates; no root input boundary weakened. |
| `internal/console/templates` | **Approve.** Embedded, escaped banner rendering. |
| `internal/usage` | **Approve.** Statement read uses the existing store and key shape; the new caller supplies resolved account and calendar month. |

Independently verified all nine unit digests, five envelope fingerprints, legacy fingerprints, and both overlay seals:

- `plans-4a-store`: `539ae875…` → `72dc835c…`
- `plans-4-notices-grace`: `72dc835c…` → `ed240f74…`

HEAD and the working tree remain unchanged. Copy wording was not reviewed.

**Verdict: changes required.**