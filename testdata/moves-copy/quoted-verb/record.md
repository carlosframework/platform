# Negative fixture: %q prints quotes (preflight L14, Paul 2026-10-10)

The gate renders %q as a quoted fill-in. MV-N1's row shows the quotes the
code prints, so it is spoken. MV-N2's row shows quotes the code's %s does
not print, so it is not.

| id | file | text | status |
|---|---|---|---|
| MV-N1 | quoted.go | region "<name>" is not one of this app's regions | approved |
| MV-N2 | quoted.go | zone "<name>" is not one of this region's zones | approved |
