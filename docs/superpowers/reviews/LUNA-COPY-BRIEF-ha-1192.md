# Luna copy brief: ha-1192, one close-lost line

You are the copy-review gate itself for this set. Paul delegated copy review
of platform CLI copy to you (2026-10-25); your verdict IS the review. Do NOT
run the copy-review skill or start any server, and do not edit any file.
Write your answer as your final message only.

## The string

Key `lost_edges_published` in `internal/grouproll/text.go`, printed by
`carlos system group close-lost` (an operator CLI for region HA groups).

Draft:

    The member's edges record {key} is still published. Termination recovery on the remaining boxes retires it; drains do not wait for the member once a box has recorded its departure.

Where it appears: an operator closes a stuck group transaction whose member
(an EC2 instance) is already terminated. The terminal first prints the
existing line "Transaction closed with outcome failed-member-lost. This does
not record recovery." This line follows only when the dead member's edges
record (the file each box publishes in the deployment bucket to say it is
serving) is still there. That leftover blocked a drain on 2026-11-17. The
line must tell the operator: (1) which record is still there, (2) the
remaining boxes remove it themselves (do not delete it by hand), and (3)
until then, drains on the other members do not wait for the dead member,
provided a box has recorded the member's departure.

`{key}` is replaced with a path such as
`control/edges/g-03152630d13dc3375e31.json` and must stay exactly
`{key}`. No other placeholders may be added.

## House rules (Paul)

- No em dashes. Use a full stop and a new sentence.
- Plain, direct, short. No jargon the operator would not know; "edges
  record", "termination recovery", "drain" and "departure" are terms the
  operator runbook uses and may stay.
- Sentences start with a capital and end with a full stop, as the
  neighbouring lines in text.go do. Use the same straight apostrophe the
  neighbouring lines use (this is terminal text in Go source).
- Do not change meaning: the boxes, never the operator, remove the record.

## Answer

A table with columns key | new text | why, one row. If the draft is fine,
repeat it unchanged and say so. Then a FLAGS line: "FLAGS: none", or each
fact you cannot verify from this brief or a wording Paul should see.
