# Census approval: branch ci-opentofu-tests, commit e01957115396858f9b97e3c16eb490d793c0e059

You are the independent census reviewer (Paul's standing ruling on amadan #280: the cross-model reviewer decides every census class; nothing escalates to Paul). Read-only; do not run tests, commit, or spawn reviewers.

Read the card docs/superpowers/notes/census-proposal-ci-opentofu-tests.md and the overlay it names (internal/provision/testdata/plan14-root-reads-ci-opentofu-tests.tsv, and its line at the end of internal/provision/testdata/plan14-root-reads-chain.tsv). Then read `git diff origin/main...HEAD -- infra/modules/region-host/tests/mailer_group.tftest.hcl`, and enough of infra/modules/region-host/group.tf (the `data "aws_ami" "group"` block) and of the test file itself to settle the claim.

The branch's other changes (.amadan/opentofu.sh, .amadan/ci.d/10-gate, the Makefile, internal/provision/region_group_guards_test.go, internal/mediaaws/module_test.go, docs) are CI and test plumbing outside the census's scope; the card lists no unit for them. Say so if you find otherwise.

Answer the card's review question for the one unit and the one re-pinned envelope (`infra/modules/region-host/tests`): does any root read now open, run, query or follow a path or input a tenant, app or box agent can create, write or name? Does the change weaken a check, refusal, validation, argument or environment the recorded basis relies on? Confirm the envelope re-pin is only this file's change.

Output: per unit and envelope, APPROVE or REJECT with the evidence (file:line); then one verdict line: CENSUS APPROVED or CENSUS REJECTED.
