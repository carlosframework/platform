Reviewed `ci-opentofu-tests` at `4d35fbabc52e9b7d0ce6ad30ad3f00e93b5836e2` against `origin/main`.

- **APPROVE — unit `infra/modules/region-host/tests/mailer_group.tftest.hcl:external`.** Line 14 only removes `most_recent` from the override; `infra/modules/region-host/group.tf:7` still sets it to `false`. The mock provider remains at test line 4, both runs remain plan-only at lines 120 and 139, and assertions at lines 129, 133 and 141 are unchanged. No root read gains access to tenant-, app- or box-agent-controlled input. No check, refusal, validation, argument or environment supporting the recorded basis is weakened. The `legacy` / `accepted-legacy` disposition remains appropriate.

- **APPROVE — envelope `infra/modules/region-host/tests`.** The branch diff confirms that this envelope contains exactly the one-line change above. Its re-pin is recorded at `internal/provision/testdata/plan14-root-reads-ci-opentofu-tests.tsv:5`; the overlay is appended at `internal/provision/testdata/plan14-root-reads-chain.tsv:266`.

The remaining changes are CI/test plumbing, documentation and census records outside the source scope; I found no omitted in-scope unit. No files edited, tests run or reviewers spawned.

CENSUS APPROVED