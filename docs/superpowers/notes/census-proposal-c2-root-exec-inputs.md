# Census approval: c2-root-exec-inputs

Ruling `census-ruling-c2-root-exec-inputs`. The independent reviewer approves or rejects every change below, 11 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `infra/modules/box-fence-writer/tests/writer.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/deployment-buckets/tests/data_lifecycle.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/deployment-buckets/tests/db_reads.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/deployment-buckets/tests/evidence.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/deployment-buckets/tests/fence_writers.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-host/tests/console_mail.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-host/tests/instance_metadata.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-host/tests/store_scanning.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/region-remote-host/tests/data_lifecycle.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/scanner-host/files/scanner-selftest:external`: reads +file:external; written legacy, accepted-legacy, frozen
- new `infra/modules/scanner-host/tests/scanner_host.tftest.hcl:external`: reads +file:external; written legacy, accepted-legacy, frozen

Seal: `cde7633fb2f680b355d65b17a1e21333754c675f672178d5e80902506c83b40c` → `0ef813eebfb1a2e2812d897c4f0b5fd7f75e3e39c7602cf64d1634e8374327af`.

Overlay: `internal/provision/testdata/plan14-root-reads-c2-root-exec-inputs.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
