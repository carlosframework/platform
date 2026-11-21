# Census approval: ci-opentofu-tests

Ruling `census-ruling-ci-opentofu-tests`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `infra/modules/region-host/tests/mailer_group.tftest.hcl` `external` | body | unchanged (1) | Test-only: the data.aws_ami.group override no longer sets most_recent, a configuration argument (group.tf sets it false) that OpenTofu 1.13 refuses to override in a test ("Non-computed field most_recent is not allowed to be overridden"). The override keeps root_device_type, root_device_name and architecture; the module, its AMI lookup and every assertion are unchanged. No read added. |

Envelopes re-pinned: `infra/modules/region-host/tests`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `infra/modules/region-host/tests/mailer_group.tftest.hcl` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-platform-mail-submission;basis=Task 8, new: plan-only runs under mock_provider with group.tftest.hcl's fixtures (plus an AMI override): the two region parameters' names and values with mailer set, none without. Test-only.

Seal: `2967f0ba9722910621cedcfafc270cea3268a6de55738667574a20e67fd7f4e5` → `57ba3cadaf39de336f9a077d59a80148012e6d202de9059c166ce4f7dfc51ee0`.

Overlay: `internal/provision/testdata/plan14-root-reads-ci-opentofu-tests.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
