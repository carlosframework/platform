# Rows that match every format of the error-text fixture. The gate must still
# refuse each sink: a placeholder never carries an error's text.

| id | file | text | status |
|---|---|---|---|
| MV-N1 | emit.go | region <to> is not one of this app's regions: <list> | pending |
| MV-N2 | emit.go | the region refused it: <detail> | pending |
| MV-N3 | emit.go | region <to> failed: <why> | pending |
| MV-N4 | emit.go | the region refused: <why> | pending |
| MV-N5 | emit.go | the last attempt failed: <why> | pending |
| MV-N6 | emit.go | the copy failed: <why> | pending |
