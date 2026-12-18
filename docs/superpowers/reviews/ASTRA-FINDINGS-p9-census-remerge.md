# P9 census re-approval

Reviewed `ae7605a2f990c94dfd4633fd593139a89783f83c` against approved P9 `a7b7b8191` and main `963d7a78d`.

| Envelope | Recomputed SHA-256 prefix | Verdict |
|---|---|---|
| `.` | `66949055ca69` | APPROVE |
| `internal/appconfig` | `a9ca74b1b9e2` | APPROVE |
| `internal/moves` | `7537b31199b4` | APPROVE |
| `internal/secretstatus` | `de54aff57e0d` | APPROVE |

All four full hashes match the overlay. Main’s chain is intact. P9 preserves P15’s seal `9052f2776220…`. No root-read units or claims changed.

Only `.` changed from `dfa6750437ba…`, entirely from `f1a082754` and `c38c32e67`. Replaying P9’s original hunks on main reproduced both overlaps byte for byte (`apimode.go`, `approved_moves_copy_test.go`). Every other root Go file matches its contributing parent, including P9’s `appconfig_cli.go`.

The app-default extraction preserves the same config read and console check. P9 reaches no new import, domain or cache input or writer. Its five record-write fingerprints and classifications are unchanged atop P15 (`internal/provision/region_secrets_key_census_test.go:37–57`).

Root-read, root-scope and record-write census tests passed. No findings.
