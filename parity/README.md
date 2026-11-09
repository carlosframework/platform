# Parity table

`parity.tsv` lists every CLI command and console route, one row per capability, with its status (`both`, `partial`, `gap`, `cli-only`, `console-only`, or a status outside customer parity). `packages.tsv` lists the work packages that close the `gap` rows.

The rule: a branch that adds a CLI command or subcommand, or a console route declaration, adds its row here in the same branch. Tests in `internal/parity` and `internal/console` fail when the table and the code disagree. A word that selects code is a `clireg` node with its row here; a leaf never compares an argument to a word that picks different behaviour. The CLI rows are checked against `cli.tsv`, the command registry's projection.

After editing either file, run `make parity-doc` to regenerate `docs/parity.md`.
