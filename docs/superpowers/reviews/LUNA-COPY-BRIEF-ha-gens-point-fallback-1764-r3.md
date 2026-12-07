# Luna copy brief, round 3: ha-generations verify failure and runbook (#1764)

You are the copy-review gate itself for this set. Paul delegated copy review of platform CLI and
runbook copy to you; your verdict IS the review. Do NOT run the copy-review skill, do NOT start any
server, and do not edit any file. Write your answer as your final message only.

House rules: plain words, short sentences, no em dashes, say what to do and what it costs. Keep
command names, file names and refusal names in backticks in the runbook. The reader is a platform
operator on a box, mid-incident.

Why round 3: your round 2 text (LUNA-COPY-RESULT-ha-gens-point-fallback-1764-r2.md) was reviewed by
Astra and Fable. Corrections in meaning, which the new text must carry:
1. Walking the history: only a folder verify calls damaged moves the operator on to the next
   `history:` line. If verify says a failure does not show damage, the operator fixes that and
   verifies the SAME folder again. Moving on after an inconclusive failure can lose writes the first
   folder still holds.
2. A `history:` line that names `root` cannot be verified or pointed to: skip it.
3. The recovery applies only when the host's wake was refused with `ha_generation_refused`. A first
   folder that simply has no uploads yet is not damaged (its next wake starts normally).
4. Runbook: "point cannot recover the host", not "the point cannot".

## String A (CLI, printed after "g-25: verify failed: <error>" when the folder is damaged)

Draft ({gen}, {host} filled in):

    {gen} is damaged and cannot be restored. If head.json names this folder and the host's wake was refused with ha_generation_refused, run `carlos ops ha-generations list {host}`. Start with the folder on its first `history:` line, skipping root. Verify that folder. If it passes, point the host to it. If verify says it is damaged too, try the next `history:` line. If verify says its failure does not show damage, fix that and verify the same folder again. You will lose every change written after that folder stopped being current.

## String B (CLI, otherwise): unchanged from round 2; no review needed.

## String C (runbook paragraph)

Draft:

    If verify says the folder named in `head.json` is damaged and cannot be restored, and the host's wake was refused with `ha_generation_refused`, the host cannot restart from that folder. This can happen when the folder's newest L0 upload files are lost and the wake was refused with `clean_marker_above_l0`, `no_plan_to_l0` or `no_l0`. If verify says the failure does not show damage, fix the cause and run verify again. For a damaged folder, run `carlos ops ha-generations list <host>` and start with the folder on its first `history:` line, skipping `root`. Verify it. If it passes, point the host to it using its newest L0 transaction from `list`. If verify says it is damaged too, try the next `history:` line. If verify says its failure does not show damage, fix that and verify the same folder again. If no history folder passes, point cannot recover the host. Report it on discussion #1764. Pointing the host to an older folder loses every change written after that folder stopped being current, including changes still present in the lost folder's compacted files. The 2026-12-07 dev drill lost 138 transactions. There is no supported way to restart from a damaged folder.

## Answer format

A table: key | final text | why (only if changed). Then `FLAGS: none` or the flags.
