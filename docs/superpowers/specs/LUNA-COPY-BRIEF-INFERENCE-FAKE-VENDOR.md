You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: the dev-only fake vendor command (inference, 2026-12-08)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you; your verdicts ARE the review. Do NOT run the copy-review skill, build an index or start a server. Return the report as your final message. Do not edit files.

Readers: platform engineers running a dev box. The command `carlos inference fake-vendor -listen <ip:port>` starts a fake model provider on a loopback address so a dev inference gateway can serve requests without a real provider key. It answers every chat completion with the same short reply and its token usage; it never calls a real provider; it refuses any listen address that is not a loopback IP (checked before binding). It must never run on a production box.

## House rules
- CLI strings: lower case, no full stop at the end, join clauses with a colon or semicolon (the usage block's prose lines are sentences, as the neighbours' usage blocks are). Commands, flags and field names keep their case.
- Docs prose: sentence case with full stops.
- No em dashes or en dashes. Plain words; no jargon a reader must look up; no marketing tone.
- Keep every `%s`/`%q` in the same order and count; add none.
- Never name a real vendor. Neutral examples only.

## Strings (file: what)
1. inference_fakevendor.go `infUsageFakeVendor` (usage block).
2. inference_fakevendor.go `infFlagFakeVendorListen` (flag help).
3. inference_fakevendor.go `infFakeVendorServing` (printed to stderr at start; %s is the address).
4. internal/inference/fakevendor (MsgNotLoopback): the refusal; %q is the address given.
5. parity/parity.tsv row `inference-fake-vendor`: its description column (rendered in docs/parity.md).
6. docs/site/cli.md: the paragraph headed "Dev only: a fake model provider." at the end of "### carlos inference".

Read each in the worktree. Approved neighbours for tone: the other usage blocks and refusals in inference_cli.go and inference_console_copy.go.

## Output
A table: item | verdict (approve / revise) | final text | reason (only for a revision). End with one line: `FLAGS: none` or `FLAGS:` and what Paul should look at.
