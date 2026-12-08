You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: inference console follow-ups (plan 4, follow-up 3)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you on 2026-10-25; your verdicts ARE the review, and no human reviews these strings before they ship. Do NOT run the copy-review skill, do not build a strings index, and do not start any server. Return a review report as your final message. Do not edit any files.

You reviewed the console side of the inference gateway earlier (`docs/superpowers/notes/inference-console-copy.md`, its first table plus Follow-ups 1 and 2). The whole-branch review's fix wave added six strings and one changed line. They are in that file under "## Follow-up 3", which gives each string's key, where it appears, and the implementer's draft. Read the section and its prose above the table. Use the approved strings elsewhere in that file as neighbours for tone.

Readers: **members** (developers who enable inference for their apps and read `carlos inference status`) and **operators** (platform engineers who run `recover`).

## House rules

- CLI strings are lower case, with no full stop at the end. Join clauses with a colon or a semicolon. Proper nouns, environment variables, commands and field names keep their case.
- No em dashes or en dashes. Plain words, short sentences, no jargon a reader would need to look up, no marketing tone.
- Keep every `%s` in the same order and count; add none.
- Every refusal or warning says what to do next unless the fix is obvious.
- Match the approved neighbours in tone and shape.

## Facts that must stay true

- The gateway re-reads the signed authority object from the bucket every 60 s. Its lease is live only while it holds a verified, unexpired object AND has read it successfully within the last 15 minutes. Without a live lease it refuses new requests (it serves nothing). Its heartbeat (written about once a minute) can stay fresh while the lease has lapsed. The member cannot fix this; the operator must (bucket access, the console publishing).
- `last bucket read` shows the age of the gateway's last successful read of the authority object, or `never`.
- A disable while the console's publisher is off (no gateway configured, no box, or no signing key) retires the key at once and finishes in the door. Removing `CARLOS_INFERENCE` from the app's config can still fail; the console will not retry that on its own in this state, so the member runs disable again. The key is retired either way.
- `status.cleanup_failed` shows when the last config update failed (time) and the error.
- The recover dry run ends with the line `recover.confirm_cmd` (approved, unchanged) and now appends ` --console <origin>`, the console the plan came from, so the copied command acts on the same deployment. Judge only whether that appended form reads correctly.

## Output

A table: key | verdict (approve / revise) | final text | reason (only for a revision). Then one line per changed line (the confirm command). End with one line: `FLAGS: none` or `FLAGS:` and what Paul should look at.
