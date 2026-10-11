# Negative fixture: list templates (preflight L14, Paul 2026-10-10)

A final `<element>, ...` is one runtime list placeholder: the head is spoken
with the list as the code's own fill-in, and the element is checked
separately where the code builds it. MV-N1 and MV-N2 are spoken; MV-N3 to
MV-N6 are not, each for one reason.

| id | file | text | status |
|---|---|---|---|
| MV-N1 | head.go | the environment differs from the source's: <NAME (kind)>, ... | approved |
| MV-N2 | head.go | account "<segment>" is ambiguous. pick one of: <sqid> ("<name>"), ... | approved |
| MV-N3 | head.go | the region "<region>" has several boxes: <id> [<zone>], ... | approved |
| MV-N4 | head.go | no box answered the probe: <box>, ... | approved |
| MV-N5 | head.go | the boxes <box>, ... | approved |
| MV-N6 | head.go | the store differs from the source's: <NAME (kind)>, ... | approved |
