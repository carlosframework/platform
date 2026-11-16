### Controller errors

| file:line | current | proposed | why |
|---|---|---|---|
| internal/console/apiconfig.go:526 | `if_version cannot cover exec_delivery, which is a separate write. send exec_delivery in a request of its own` | `if_version cannot cover exec_delivery. send exec_delivery in a request of its own` | Shorter and clearer |
| internal/console/apiconfig.go:533 | `conditional writes need a store that supports them` | `conditional writes are not supported here` | Avoids the internal term “store” |
| internal/console/apiconfig.go:550 | `%s is in both set and unset, which a write with if_version does not accept. send it in one of them` | `%s is in both set and unset. a write with if_version accepts it in only one of them` | More direct |
| internal/console/apiconfig.go:1001 | `if_version and the If-Match header name different versions. send one of them, or the same version in both` | `if_version and the If-Match header name different versions. send one, or send the same version in both` | Fixes the grammar |
| internal/console/apiconfig.go:1043 | `the config is not at the version you sent, so nothing was written. read it again before you retry` | `the bundle is not at the version you sent, so nothing was written. read it again before you retry` | Uses the feature’s user-facing term |

### CLI help and errors

| file:line | current | proposed | why |
|---|---|---|---|
| appconfig_cli.go:183 | `print a plain var's digest, to check a receipt` | `print a plain var's digest for comparison` | Receipts do not contain digests |
| appconfig_cli.go:224-230 | `every bundle has a version, which changes whenever its stored contents do, and every var has a digest, which changes whenever that var does. list shows the version, and --digests adds the digests. set and unset print what they changed and the version after. --if-version <v> writes only if the bundle is still at version v ("none" if it must not exist yet); otherwise nothing is written, the current version is printed and carlos exits with code 4. --if-version needs a console.` | `every bundle has a version, which changes whenever its contents change, and every var has a digest, which changes whenever that var changes. list shows the version, and --digests adds the digests. set and unset print a receipt with what changed and the version after. --if-version <v> writes only if the bundle is still at version v ("none" if it must not exist yet). otherwise nothing is written, the current version is printed and carlos exits with code 4. --if-version needs a console` | Less repetitive and explains the receipt |
| appconfig_cli.go:236-238 | `digest computes a digest locally. for a secret, pass the envelope that was sent and, with --sealed-to, the fingerprint it was sealed to: both are part of the stored var, and secrets set fills in sealed_to.` | `digest computes a digest locally. for a secret, pass the envelope that was sent and, with --sealed-to, the fingerprint of the key it was sealed to. both are part of the stored var, and secrets set fills in sealed_to` | Clearer description of the fingerprint |
| appconfig_cli.go:1000-1002 | `versions, digests and --if-version work as for "carlos env". a secret's digest is taken over its sealed envelope, so it says nothing about the value and changes every time the secret is set, even to the same value.` | `versions, digests and --if-version work as for "carlos env". a secret's digest is computed from its sealed envelope, so it reveals nothing about the value and changes every time the secret is set, even to the same value` | Plainer wording |
| appconfig_cli.go:616 | `print the bundle as JSON, with its version and every digest` | `print the bundle as JSON, including its version and every digest` | More natural phrasing |
| appconfig_cli.go:1409 | `print the bundle's secrets as JSON, with its version and every digest` | `print the bundle's secrets as JSON, including its version and every digest` | Same improvement |
| appconfig_cli.go:1730 | `a file holding the sealed envelope that was sent (--kind secret)` | `a file containing the sealed envelope that was sent (--kind secret)` | Plain, natural wording |
| appconfig_cli.go:1686 | `%s is empty. it should hold the envelope that was sent` | `%s is empty. it should contain the envelope that was sent` | “Contain” is clearer |
| appconfig_cli.go:384-385 | `removed: %s` / `not there: %s` | `removed: %s` / `not there: %s` | Keep. These are concise and distinguish the two outcomes |
| appconfig_cli.go:386 | `version %s, was %s` | `version %s, before %s` | Makes the ordering explicit |
| apimode.go:3069 | `the config is not at the version you sent, so nothing was written (status %d)` | `the bundle is not at the version you sent, so nothing was written (status %d)` | Consistent with the rest of the feature |

The usage blocks already use lower-case fragments without final full stops, so I kept that style.

### Documentation

| file:line | current | proposed | why |
|---|---|---|---|
| docs/site/cli.md:988-1007 | `Every bundle has a version, and every var in it has a digest. They answer the question "has this changed since I last looked?" without you comparing values by eye.` | `Every bundle has a version, and every var in it has a digest. They let you check whether something changed since you last looked, without comparing values by eye.` | More direct prose |
| docs/site/cli.md:1031-1043 | `carlos env digest computes a digest on your machine, with no console call, so you can compare it with the digest a listing shows.` | `carlos env digest computes a digest on your machine without contacting a console, so you can compare it with the digest in a listing.` | Smoother and avoids internal phrasing |
| docs/site/cli.md:1052-1055 | `--json prints the console's answer as it is. It shows the stored layers only.` | `--json prints the console's answer as JSON. It shows only the stored layers.` | More precise and less awkward |
| docs/site/cli.md:1069-1075 | `The check is made by the console against the store, so it holds even if someone else writes at the same moment. For that reason --if-version needs a console: in direct-bucket mode it is refused before anything is written. A console whose store cannot make that guarantee refuses it too.` | `The console makes the check where the bundle is stored, so it still holds if someone else writes at the same moment. For that reason --if-version needs a console. In direct mode it is refused before anything is written. A console that cannot make this guarantee refuses it too.` | Removes internal terms and improves flow |
| docs/site/cli.md:1079-1088 | `Every write through a console prints a receipt of what the console stored (a direct-bucket write prints none)` | `Every write through a console prints a receipt of what was stored. A direct-mode write prints no receipt.` | Avoids internal terminology |
| docs/site/cli.md:1057-1092 | `#### Writing only if the bundle has not moved` | `#### Writing only if the bundle has not changed` | “Changed” is clearer to readers |
| docs/site/cli.md:1150-1152 | `The same shape as carlos env, sealed. list prints key names and never values.` | `The same commands as carlos env, with sealed values. list prints key names and never values.` | “Same shape” is vague |

### Flags

- The phrase “the envelope that was sent” assumes callers can retain that envelope. `carlos secrets set` does not expose it, as the docs note. Confirm that this wording is intended for scripts that perform their own sealing.
- `secrets set always sends one` in the `--sealed-to` help should be checked against every supported secrets write path.
- The docs say a secret digest changes every time the secret is set, including when the value is unchanged. Confirm that sealing is intentionally randomized on every write.
- Confirm that `none` is the exact version value for both an absent default bundle and an absent named environment bundle.
- Confirm that exit code `4` is reserved for version mismatches across both CLI and console paths.

COPY PASS DONE