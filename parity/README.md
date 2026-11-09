# Parity table

`parity.tsv` lists every CLI command and console route, one row per capability, with its status (`both`, `partial`, `gap`, `cli-only`, `console-only`, or a status outside customer parity). `packages.tsv` lists the work packages that close the `gap` rows.

The rule: a branch that adds a CLI command or subcommand, or a console route declaration, adds its row here in the same branch. Tests in `internal/parity` and `internal/console` fail when the table and the code disagree.

After editing either file, run `make parity-doc` to regenerate `docs/parity.md`.
