You are the copy-review gate itself; do NOT run the copy-review skill; return the table.

# Copy pass brief: scripts for the dev-only fake vendor (discussion 1910, 2026-12-12)

**You are the copy-review gate itself for this set.** Paul delegated copy review of plan decks to you; your verdicts ARE the review. Do NOT run the copy-review skill, build an index or start a server. Return the report as your final message. Do not edit files.

Readers: platform engineers testing an agent against a dev gateway. `carlos inference fake-vendor` already runs a fake model provider on loopback that gives every request the same short reply. It now takes `-script <file>`: a JSON file of named scripts, so a marked request gets scripted replies.

## Facts that must stay true
- A request uses a script when its FIRST user message contains the marker `[fake-script:<name>]`. No marker, or an unknown name, gets the usual reply.
- The reply is chosen by the tool results since the last user message. Nothing is remembered between requests.
- A reply has exactly one of `text`, `tool_calls`, `status`. Every reply but the last must be a completed tool call, and the last must not be one.
- Text, reasoning and arguments go out in chunks of up to 16 characters, and in at least two (when there are two characters).
- The file is checked at start; a bad one stops the command before it listens.

## House rules
- CLI strings: lower case, no full stop at the end, clauses joined with a colon or semicolon. Commands, flags, field names and acronyms (JSON, HTTP, IP) keep their case. The refusals are printed after `script file <path>: ` and, inside a script, after `script "<name>", reply <n>: `.
- Docs prose: sentence case with full stops.
- No em dashes or en dashes. Plain words, short sentences, no marketing tone. Never name a real provider.
- Keep every `%s`, `%d` and `%q` in the same order and count; add none. Field names and JSON stay exactly as they are.
- A refusal says what is wrong and, unless it is obvious, what to do.

## What to review (read each in this worktree)
1. inference_fakevendor.go: the changed usage line and the new last paragraph of `infUsageFakeVendor`, and `infFlagFakeVendorScript`. The first paragraph is approved: leave it.
2. internal/inference/fakevendor/script.go: every error string (errors.New and fmt.Errorf), and the 400 message "fake vendor: script ... has no reply after ... tool results".
3. docs/site/cli.md: the new text from "To test an agent that uses tools, give the command a file of scripts:" to "To change a script, restart the command." The paragraphs before it are approved.

## Output
A table: where | current text | verdict (approve / revise) | final text | reason (revisions only). You may group approvals in one row per file. End with one line: `FLAGS: none` or `FLAGS:` and what Paul should look at.

## Round 2 addition (review only this)

One new paragraph in docs/site/cli.md, right after the `fail_after` bullet:

"A request that does not stream gets the whole reply at once, so `chunk_delay` does not apply, and `fail_after` counts bytes instead of chunks."

Fact: for a non-streaming request the fake writes one JSON body. `chunk_delay` is not used. `fail_after` N writes the first N bytes of that body (never all of it), then drops the connection. Return the same table shape for this one paragraph and the FLAGS line.
