# Negative fixture: a note belongs in the File cell, not the Text cell (MV-N146, preflight L14)

MV-N1 carries its note in the Text cell, so its text is not a sentence the
code says (a looser match would let the note hide under the code's
fill-in). MV-N2 is the same sentence with the note in the File cell, and is
spoken.

| id | file | text | status |
|---|---|---|---|
| MV-N1 | readiness.go | no fresh rate measurement for the disk's per-file sync (MV-N9 with a new <which>) | approved |
| MV-N2 | readiness.go (the <which> of MV-N9) | the disk's per-file sync | approved |
