| key | final text | why |
|---|---|---|
| String 1 | `{gen} cannot be restored. If head.json names this folder, point the host to the newest folder marked (in history) in the output of carlos ops ha-generations list {host}. This loses every change written after that folder stopped being current.` | Clarified the reference to `head.json` and the command output. |
| String 2 | `If verify fails for the folder named in head.json, the host cannot restart from that folder. This happens when the folder's newest L0 upload files are lost and the wake was refused with clean_marker_above_l0 or no_plan_to_l0. Point the host to the newest folder marked (in history) in carlos ops ha-generations list <host>, instead of the folder named in head.json. Use that folder's newest L0 transaction from list. This loses every change written after that folder stopped being current, including changes still present in its compacted files. The 2026-12-07 dev drill lost 138 transactions. There is no supported way to restart from this kind of folder. See discussion #1764.` | Shortened long phrases, made the recovery action explicit, and stated the loss plainly. |

FLAGS: none

Applied verbatim, with one change by the author: in string 2, "including changes still present in its compacted files" became "including changes still present in the lost folder's compacted files", because "its" read as the history folder's. The runbook text also puts command and refusal names in code spans.
