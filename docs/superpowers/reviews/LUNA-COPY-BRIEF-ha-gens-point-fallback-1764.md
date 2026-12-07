# Luna copy brief: ha-generations, what to do when the current folder cannot be restored (#1764)

You are the copy-review gate itself for this set. Paul delegated copy review of platform CLI and
runbook copy to you; your verdict IS the review. Do NOT run the copy-review skill, do NOT start any
server, and do not edit any file. Write your answer as your final message only.

House rules: plain words, short sentences, no em dashes, no jargon an operator would not know,
say what to do and what it costs. The reader is a platform operator on a box, mid-incident.

Background: a region HA host keeps its database replica in numbered folders (g-<number>). head.json
names the current one; older ones are listed "(in history)". When the current folder's newest L0
(upload) files are lost, the host's wake is refused (clean_marker_above_l0 or no_plan_to_l0) and
`carlos ops ha-generations verify <host> --gen <current>` fails. We decided NOT to build a way to
restart from such a folder (discussion #1764). The only recovery is to point the host at the newest
folder in its history, which gives up every change written after that folder stopped being current.
In the dev drill on 2026-12-07 that cost 138 transactions.

## String 1: CLI, printed by `carlos ops ha-generations verify` after its existing failure line

Existing line (not under review): `g-25: verify failed: <error>`

Draft of the new line that follows it ({gen} and {host} are filled in):

    {gen} cannot be restored. If head.json names it, point the host at the newest folder marked (in history) in carlos ops ha-generations list {host} instead. That gives up every change written since that folder stopped being current.

## String 2: runbook paragraph, docs/region-ha-runbook.md, after the numbered recovery steps

Draft:

    If verify fails for the folder `head.json` names, the host cannot restart from that folder. This happens when the folder's newest L0 files are lost, and the wake was refused with `clean_marker_above_l0` or `no_plan_to_l0`. Point the host at the newest folder marked `(in history)` instead, using that folder's newest L0 transaction from `list`. This gives up every change written after that folder stopped being current, even changes the lost folder still holds in its compacted files. In the dev drill on 2026-12-07 that cost 138 transactions. A way to restart from such a folder was designed and turned down; see discussion #1764.

## Answer format

A table: key | final text | why (only if you changed it). Then a line `FLAGS: none` or the flags.
