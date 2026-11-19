# Luna copy result

| id | new text | why |
|---|---|---|
| NU-H01 | unchanged | Clear usage summary; placeholders and commands stay exact. |
| NU-H02 | install <file> as this box's /etc/carlos/named-units.json. Run it on the box as root. | Removes an unnecessary comma and keeps the action and requirement direct. |
| NU-H03 | check <file>, then write it to the box's parameter, /carlos/host/named-units/<id>, using your AWS profile. | Makes the sequence and credential requirement explicit. |
| NU-H04 | print the box's parameter and its last report. | Shorter and clearer. |
| NU-H05 | unchanged | The example and required flag are clear. |
| NU-H06 | the AWS region where the box runs (default: your AWS profile's region) | More direct wording without changing the default. |
| NU-H07 | unchanged | Clear source selection for the report. |
| NU-H08 | A fixed box's named units (see carlos system named-units help): | Clear section heading. |
| NU-H09 | unchanged | Clear command summary. |
| NU-H10 | unchanged | Clear command summary. |
| NU-H11 | named-units show     the box's parameter and its last report | Matches the shorter show wording. |
| NU-P01 | unchanged | Clear success result with parameter, version and region. |
| NU-P02 | The box installs it on its next config pass (any config write to an app on that box starts one) or within the hour. | Already states both pickup paths and timing clearly. |
| NU-P03 | unchanged | Gives a complete next command with the relevant values. |
| NU-P04 | unchanged | Keeps the validation error and the important no-write result. |
| NU-P05 | unchanged | Keeps the AWS error and the important no-write result. |
| NU-P06 | unchanged | The lower-case error text follows the CLI convention. |
| NU-P07 | unchanged | Clear refusal with the invalid value preserved. |
| NU-P08 | unchanged | Concise usage errors. |
| NU-S01 | unchanged | Clear stored-parameter status. |
| NU-S02 | unchanged | Clearly says that no value is stored. |
| NU-S03 | unchanged | Clearly distinguishes a read failure from no value. |
| NU-S04 | unchanged | Clear report-availability error. |
| NU-S05 | unchanged | Explains the missing row and the possible next checks. |
| NU-S06 | unchanged | Clear box and heartbeat-age row. |
| NU-S07 | unchanged | Short stale-state explanation. |
| NU-S08 | unchanged | Explains both reasons for no record. |
| NU-S09 | unchanged | Gives the mismatch and the corrective command. |
| NU-S10 | unchanged | Clearly states the version gap and heartbeat age. |
| NU-S11 | unchanged | Lower-case text after the error prefix follows the CLI convention. |
| NU-S12 | unchanged | Clearly explains why direct mode cannot show a console report. |
| NU-G01 | unchanged | Clear outcome gloss. |
| NU-G02 | unchanged | Clear outcome gloss. |
| NU-G03 | unchanged | Clear outcome gloss. |
| NU-G04 | unchanged | Clear outcome gloss. |
| NU-G05 | unchanged | Clear outcome gloss and retained-file consequence. |
| NU-G06 | unchanged | Clear outcome gloss and retry consequence. |
| NU-G07 | unchanged | Clear outcome gloss. |
| NU-G08 | unchanged | Clear outcome gloss. |
| NU-R01 | unchanged | Clear reason and retained-file consequence. |
| NU-R02 | unchanged | Clear reason, error and retained-file consequence. |
| NU-R03 | unchanged | Clear reason for holding the install. |
| NU-R04 | unchanged | Clear reason and error. |
| NU-R05 | unchanged | Clear file-read failure. |
| NU-R06 | unchanged | Clear journal record with version and digest. |
| NU-R07 | unchanged | Clear unchanged journal record. |
| NU-R08 | unchanged | Clear per-unit refusal reason. |
| NU-V01 | unchanged | Clear size validation error. |
| NU-V02 | unchanged | Clear host validation error. |
| NU-V03 | unchanged | Clear account validation error. |
| NU-V04 | unchanged | Clear app validation error. |
| NU-V05 | unchanged | Clear missing-address error. |
| NU-V06 | unchanged | Clear missing-health-path error. |
| NU-V07 | unchanged | Clear missing-unit error. |
| NU-V08 | unchanged | Clear unit-name validation error. |
| NU-V09 | unchanged | Clear refusal and reason for carlos-app@ units. |
| NU-V10 | unchanged | Clear duplicate-host error. |
| NU-V11 | unchanged | Clear duplicate-unit error. |
| NU-V12 | unchanged | States the exact console-guard requirements. |
| NU-V13 | unchanged | Clear document-count validation error. |
| NU-V14 | unchanged | Clear schema validation error. |
| NU-D01 | A fixed box's named-unit file, `/etc/carlos/named-units.json`, can come from an SSM parameter for that box, so you can change it from your own machine. Root reads `/carlos/host/named-units/<instance-id>` in the box's own AWS region on every config pass. It installs a value only if it passes the same checks as a local install. If the parameter does not exist, the installed file stays as it is. | Leads with the file and removes the ambiguous plural “them.” |
| NU-D02 | `carlos system named-units put` checks a declaration file, then writes it to the box's parameter with your AWS profile. You need `ssm:PutParameter` on that path; root does not. A file that would fail on the box is refused before anything is written. `--aws-region` must be the box's region; without it, your profile's region is used. | Replaces the awkward “and not root” with a direct permission distinction. |
| NU-D03 | unchanged | Clear pickup timing, clearing value and deletion behavior. |
| NU-D04 | `carlos system named-units show` prints the stored value and its version, then what the box last reported in its heartbeat: the version it read, what it did with that version, and each unit's delivery state. The box report comes through the console, so you need to be logged in as a system operator. Without a console, `show` still prints the parameter and says why the box report is missing. It also says when the box reads another region, or has not yet taken the stored version. | Replaces the ambiguous second “it” with “that version.” |
| NU-D05 | unchanged | Clear direct-install use cases, checks and locking behavior. |
| NU-D06 | unchanged | Clear parity description. |

## Flags for Paul

None.
