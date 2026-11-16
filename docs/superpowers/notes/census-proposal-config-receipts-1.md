# Census approval: config-receipts-1

Ruling `census-ruling-config-receipts-1`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `appconfig_cli.go` `const envUsage` | body | unchanged (1) | usage text gains the --if-version, effective and digest lines and their help paragraphs; a constant string the CLI prints, no read |

Envelopes re-pinned: `.`, `internal/appconfig`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `appconfig_cli.go` `const envUsage`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-team-scoped-credentials;basis=team-scoped credentials (#449 §5): the usage text names the three owner verbs adopt, release and fork and says what an owned environment is; a constant string the CLI prints, no read

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `appconfig_cli.go:envDigest`: reads +file:ReadFile; written legacy, accepted-legacy, frozen

Seal: `c3e74a3069651a7ae638b2ecba5e38c4dbaec2831865318a52f254b5a041160f` → `4abde13ec40d53a479684b7f1e2079fbedb6c40cb1a28819c97853cdab768b2f`.

Overlay: `internal/provision/testdata/plan14-root-reads-config-receipts-1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
