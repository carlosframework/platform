# Luna copy brief, round 2: ha-generations verify failure and runbook (#1764)

You are the copy-review gate itself for this set. Paul delegated copy review of platform CLI and
runbook copy to you; your verdict IS the review. Do NOT run the copy-review skill, do NOT start any
server, and do not edit any file. Write your answer as your final message only.

House rules: plain words, short sentences, no em dashes, say what to do and what it costs. The reader
is a platform operator on a box, mid-incident.

Why round 2: your round 1 text (LUNA-COPY-RESULT-ha-gens-point-fallback-1764.md) was reviewed by
Astra and Fable. They found two problems in what it tells the operator:
1. verify can fail for reasons that say nothing about the folder: a storage listing that failed, a
   full scratch disk, a cancelled run. Telling the operator to give up data then is wrong; they
   should fix the cause and run verify again. The code now tells the two cases apart.
2. "the newest folder marked (in history)" is ambiguous: list sorts folders by name, and after an
   earlier point the highest-numbered one may be the very folder that already failed. The right
   target is the folder on the FIRST `history:` line of `carlos ops ha-generations list` (the most
   recently ended), after verify passes for it; if it fails too, the next `history:` line. If none
   passes, point cannot recover the host.

## String A: printed after "g-25: verify failed: <error>" when the folder itself is damaged

Draft ({gen}, {host} filled in):

    {gen} cannot be restored. If head.json names this folder, point the host to the folder on the first history: line of carlos ops ha-generations list {host}, once verify passes for that folder. If it fails too, try the next history: line. This loses every change written after that folder stopped being current.

## String B: printed after the same failure line when the error is a storage, local or cancelled failure

Draft:

    This failure does not show that {gen} is damaged. Fix the cause above and run verify again before you point the host anywhere.

## String C: the runbook paragraph (replaces round 1's)

Draft:

    If verify says the folder named in `head.json` cannot be restored, the host cannot restart from that folder. This can happen when the folder's newest L0 upload files are lost and the wake was refused with `clean_marker_above_l0`, `no_plan_to_l0` or `no_l0`. If verify instead says the failure does not show damage, fix the cause and run verify again first. For a damaged folder, point the host to the folder on the first `history:` line of `carlos ops ha-generations list <host>`, once verify passes for that folder, using its newest L0 transaction from `list`. If it fails too, try the next `history:` line. If none passes, point cannot recover the host; report it on discussion #1764. This loses every change written after that folder stopped being current, including changes still present in the lost folder's compacted files. The 2026-12-07 dev drill lost 138 transactions. There is no supported way to restart from a damaged folder.

## Answer format

A table: key | final text | why (only if changed). Then `FLAGS: none` or the flags.
