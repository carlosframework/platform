### Console door 400s

| file:line | current | proposed | why |
|---|---|---|---|
| `internal/console/apiconfig.go:1075` | `if_version is empty. send the version to write against, or leave if_version out` | `if_version is empty. send the version to write against, or leave the field out` | “The field” is clearer than repeating the JSON name. |
| `internal/console/apiconfig.go:1076` | `If-Match must name one version, quoted or not. an empty tag, "*", a weak tag and a list are not accepted` | `if-match must name one version, quoted or not. empty tags, "*", weak tags and lists are not accepted` | Matches the lower-case console style and makes the categories parallel. |
| `internal/console/apiconfig.go:1077` | `if_version and the If-Match header name different versions. send one, or send the same version in both` | `the if_version field and if-match header name different versions. send one, or send the same version in both` | Fixes the awkward grammar and identifies both inputs plainly. |

### CLI lines

| file:line | current | proposed | why |
|---|---|---|---|
| `appconfig_cli.go:415` | `the default bundle could not be read either side of this write, so whether it changed meanwhile is not known` | `the default bundle could not be read before or after this write, so it is not known whether it changed` | “Before or after” is clearer than “either side,” and the ending is shorter. |
| `appconfig_cli.go:416` | `--if-version is empty, so nothing was written. pass the version to write against, or leave the flag out` | `--if-version is empty, so nothing was written. pass the version to write against, or omit the flag` | “Omit the flag” is more direct. |
| `apimode.go:3179` | `or %s is not one of this app's routes (check --host), or this console predates carlos env effective and needs updating` | `or %s is not one of this app's routes (check --host), or this console needs updating before carlos env effective can be used` | Removes the internal-sounding “predates” and states the required action. |

### Flags

- Confirm that displaying `if-match` in lower case is acceptable even though the HTTP header is conventionally written as `If-Match`.
- Confirm that the default bundle is always the intended bundle for the “before or after” diagnostic, rather than the bundle being written.

COPY PASS DONE