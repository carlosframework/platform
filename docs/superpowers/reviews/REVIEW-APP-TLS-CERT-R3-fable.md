# Review: `app-tls-cert`, round 3 of 3 (security and census)

**Verdict: READY.** No P1 and no P2 at `a35c18b0696d8144967e18686c1982f282f20468` against merge base `4885615f3`. The census is approved.

- **What I ran:** targeted tests only, all passing: `internal/caps` (whole package), `internal/domains -run 'Cert|Usable|Exact'`, `internal/host -run 'TestAppTLS|TestAgentStartsTheEscrowLoop|TestBuildPlansAdvises|Isolation|…'`, and `internal/provision -run 'TestPlan14RootReadCensus$|TestPlan9B8RecordWriteCensus$|TestCensusScopeIsTheRootBinary$'`.
- **What I did not check:** systemd's runtime behaviour on a real box. The bind landing inside the `/opt/carlos` tmpfs, a rename showing through it, and the `-` prefix on `ReadWritePaths=` rest on the spec's "checked with systemd 257" and on systemd's documented behaviour.
- **Housekeeping:** no files edited, no scratch created, no agents spawned, nothing posted.

## Earlier findings

| Finding | Status | Evidence |
|---|---|---|
| R1 P2-1, crash recovery misses young stages | Resolved | `safefile.Reap` runs on every pass (`internal/host/apptls.go:67-74`); regression test at `apptls_test.go:240-268` |
| R1 P2-2, atomicity promise exceeds what readers get | Resolved | spec lines 24-28 now say one read, parse both; the test does that (`apptls_test.go:114-119`) |
| R1 P2-3, unreadable-grants test could not detect a replacement | Resolved | distinct certificate bodies and an inode check for both cases (`apptls_test.go:205-237`) |
| R2 P1-1, folder target must be a distinct child | Resolved | `makeTLSDir` checks the name against `tlsHostRe` and the 253 limit before any syscall (`internal/caps/tlsdir.go:53-68`); `validHost` now refuses a separator (`converge.go:1046-1052`); tests cover 18 bad names with the base's mode and entries unchanged (`tlscert_test.go:131-145`) |

## What I checked, by the brief's six items

**1. What root does.**
- Root's only new actions are the constant tmpfiles line (`bootstrap.go:166`), the staging directory (`bootstrap.go:639`) and `makeTLSDir`.
- `makeTLSDir` never opens a file. The host must match the hostname regex, so `base/host` is one path element that is not `.` or `..`.
- The base must be a directory owned by root that group and others cannot write (`tlsdir.go:69-78`). `/etc/carlos` is `0755` root (`bootstrap.go:634`), so uid carlos cannot create, rename or link `tls` or any entry in it.
- `Chmod` follows links, but the entry was just `Lstat`ed as a directory and only root can replace it.
- The drop-in lines are constants (`render.go:275-287`). The drop-in is written only under `carlos-app@<host>.service.d` (`converge.go:119-131`), so `%i` is the same validated string as the folder name. The regex excludes `%`, `:`, `\` and whitespace.
- A registry row can make root create a folder for any well-formed hostname. It can only bind that folder into that hostname's own unit.

**2. Who can read a published key.** I compared every unit in `internal/host/units` and the templates rendered elsewhere.

| Identity | Units | Why it cannot reach a sibling's key |
|---|---|---|
| Tenant as uid carlos, instance templates | `carlos-instance@`, `-cmd@`, `-gen@`, `-seed@`, `-sidecar@`, `-tty@`, `-probe`, and `claimunit_template.go:35` | `InaccessiblePaths=/etc/carlos` |
| Tenant as uid carlos, rootfs templates | the five `carlos-instance-rootfs*` units | root is the image (`RootImage=`); the host's `/etc/carlos` is not in it |
| gVisor | `carlos-instance-gvisor@`, probe, `demo-build-gvisor@` | `InaccessiblePaths=/etc/carlos` (`execsandbox/hardening.go:197`) |
| Dynamic users | `carlos-app@`, `dbread@`, `image@`, `demo-build@`, `demo-snapshot@` | not in group carlos, stopped at `0750`; all but `carlos-app@` hide or empty the tree as well |
| `host_role` app user | `carlos-app@` with the drop-in's `User=carlos-<app>` | own group, no `SupplementaryGroups=` in `render.go` |
| Group carlos by supplement | `carlos-inference`, `carlos-inference-litestream` | `TemporaryFileSystem=/etc/carlos:ro` |
| Own users | `carlos-mailer`, `carlos-pusher` | not in group carlos |
| Platform code as uid carlos | edge, edge-drain, hibernate-verify, litestream, relay, restore-verify | can read it, and already read `/data/acme` |

Flat exec children and flat sidecars of the agent share its uid and its view, so they can read every published key. They could already read `/data/acme`; see P3-2.

**3. What can be published.**
- `ExactHostCert` (`certusable.go:38-48`) needs an entry named exactly the host, in date, with a matching key, exactly one DNS name equal to the host, and no IP, email or URI names.
- The other cache names are not hostnames (`+import`, `+rsa`, `acme_account+key`), with one exception.
- `wildcard-<parent>.pem` does have a hostname's shape, so a route named that would read the wildcard entry. The one-name check refuses it, because the certificate names `*.<parent>`.
- Every writer of a `<host>` entry uses a key made for that order: autocert, `preIssuer.issue` (`edge/precert.go:440-461`) and `dns01Order` (`edge/wildcard.go:830`). Imports go to `<host>+import` only (`domains/certimport.go:24-32`).
- I found no path that puts a wildcard's key, an import, or a shared key under a bare host name.

**4. Who can get a certificate.**
- The declaration is the tenant's signed manifest.
- The grant is the registry `caps` column, written only by `SetCaps` behind `carlos route` (`cli.go:1601`), with the same door and rail as `host-role`.
- The host is the registry's primary key.
- A tenant in a unit cannot write any of the three. A process running as the agent's uid can write the registry, but it already holds every key.

**5. Revocation, removal, rollback, missing folder.**
- A revoked grant, a removed route, a route no longer unit-backed, and a route turned platform all withdraw the file within 30 s (`apptls.go:87-98`, tested).
- An unreadable registry or caps column changes nothing in either direction.
- `Restore` only rewrites drop-ins, and the folder is never removed, so a restored bind always has its source.
- With `/etc/carlos/tls` missing, `Converge` refuses the plan with a clear line, the agent returns quietly, and the edge starts.
- System apply runs tmpfiles and `daemon-reload` before it restarts the edge (`systemapply.go:833-845`, `1784-1789`).
- Rollback to an older build is P3-4.

**6. Edge start and unchanged bytes.**
- The new line is `ReadWritePaths=-/etc/carlos/tls` (`carlos-edge.service:84`); the `-` covers a box without the folder.
- `RenderService` adds bytes only when the route both declares and holds the grant. `Grants.String` is unchanged for existing columns.
- The existing goldens and the unit-pin tests pass.

## New findings

### P1

None.

### P2

None.

### P3 (follow-up list; none needs another round)

**P3-1. The agent publishes on the grant alone; root binds on declaration and grant.**
- Evidence: `apptls.go:110-122` reads only the caps column; `converge.go:300` needs both.
- Scenario: a release stops declaring `tls_cert`. The bind goes, but `tls.pem` stays in the folder and is renewed until the grant is revoked.
- Impact: no new reader, only a second copy of the key at rest.
- Fix: say so in the spec, or have the root pass leave a marker the agent checks.
- Invariant: the key is on disk only where an app is meant to read it.

**P3-2. The spec's reader paragraph leaves out flat exec children and flat sidecars.**
- Evidence: they run as the agent's uid in the edge's namespace (`layoutleg.go:868-875`, `activator/admintoken.go:8-12`). The new `ReadWritePaths` line lets them write in every host folder as well as read it.
- Impact: nothing they lacked. They already read and write `/data/acme` and the registry.
- Fix: one sentence in the spec's "Who does what".
- Invariant: sibling isolation of keys.

**P3-3. `ExactHostCert` hands back the cache file's raw bytes.**
- Evidence: `certusable.go:38-48`.
- Scenario: any extra PEM block in a `<host>` entry would be published. No writer adds one today.
- Fix: re-encode the parsed key and chain, and add test cases for IP, email and URI names, which the code refuses but no test covers.
- Invariant: only the host's own key leaves the cache.

**P3-4. Rollback past this build freezes the feature in place.**
- Evidence: an older binary refuses a manifest's whole capabilities block for the unknown `tls_cert` (`caps.go:116-129`) and cannot parse a caps column holding `tls-cert` (`caps_pass.go:186-190`).
- Scenario: the bind and the published file stay, nothing renews or withdraws them, and the old CLI cannot revoke.
- Fix: a runbook line. Revoke before rolling back, and update every box before a release declares `tls_cert`.
- Invariant: revocation removes the key.

**P3-5. A folder made after the edge started is read-only to the agent until the edge restarts.**
- Evidence: system apply continues when tmpfiles fails (`systemapply.go:1784-1786`); the agent's error line (`apptls.go:141`) does not name the cause.
- Fix: name the cause in the log line when the error is `EROFS`.
- Invariant: a grant leads to a certificate or to a line that says why not.

**P3-6. `--grant tls-cert` is accepted for a host that `makeTLSDir` will refuse.**
- Evidence: `grantRail` checks kind and backing only (`cli.go:1680-1693`). `Converge` then refuses the whole plan on every pass, the route's other capabilities included (`converge.go:300-305`).
- Fix: refuse at the grant if the host is not a lower-case hostname.
- Invariant: refuse up front.

## Census

| Unit | Verdict | Lines read | Reason |
|---|---|---|---|
| `cli.go` `portGrantConflict` | APPROVE | `cli.go:1695-1717` | One more token that is not a box-wide resource. No read added. |
| `cli.go` `runRoute` | APPROVE | `cli.go:777-830` | Help and usage text only. |
| `caps.go` `Set.UnmarshalJSON` | APPROVE | `internal/caps/caps.go:116-129, 207, 257-262` | Exact-key bool decode, the `doc_engine` shape. |
| `caps.go` `type Set` | APPROVE | `caps.go:135-148` | One bool field. |
| `converge.go` `Converge` | APPROVE | `internal/caps/converge.go:195-316, 1040-1052` | `ensureTLS` runs after `authorizeMutation`, `CheckHost` and the strengthened `validHost`, and before any drop-in is written. An error refuses the plan. No check is weakened. |
| `converge.go` `type Ops` | APPROVE | `converge.go:47-59` | Test seam, nil in production. |
| `render.go` `RenderService` | APPROVE | `internal/caps/render.go:129-133, 148, 275-292`; golden `testdata/mailhost.service.conf` | Two constant lines; no input reaches them. `%i` equals the validated folder name because the drop-in is written only for `carlos-app@<host>`. |
| `agent.go` `runAgent` | APPROVE | `internal/host/agent.go:1192`; `savedcopy.go:13-21`; `acmedir.go:11-20` | Passes the cache path to a loop that runs as uid carlos. |
| `bootstrap.go` `bootstrapWithGroup` | APPROVE | `internal/host/bootstrap.go:585-655` | One more staged directory, constant path, `0750`. |
| `bootstrap.go` `const tmpfilesConf` | APPROVE | `bootstrap.go:85-175` | One constant `d` line, root-owned, group carlos, no input. |
| `units/carlos-edge.service` `external` | APPROVE | `internal/host/units/carlos-edge.service:41, 70-84` | Lifts the read-only mount for one root-owned folder; ownership still decides what uid carlos can write there. |
| `caps_pass.go` `undeclaredGrantAdvice` | APPROVE | `internal/host/caps_pass.go:263-292` | One log line. |
| `caps_pass.go` `ungrantedAdvice` | APPROVE | `caps_pass.go:219-242` | One log line. |
| new `tlsdir.go` `makeTLSDir` | APPROVE | `internal/caps/tlsdir.go:1-95`; `tlsdir_unix.go:1-14`; `tlsdir_other.go:1-8` | Two metadata reads, no open. The agent names the host but cannot create or replace the entry root `Lstat`s, and the name is checked first. Disposition fits its reads. |
| new `certusable.go` `readPerHostCert` | APPROVE | `internal/domains/certusable.go:16-86`; `claims.go:965-981` | The body `UsablePerHostCert` had, unchanged. Runs as the agent. |
| new `apptls.go` `appTLSGrantOf` | APPROVE | `internal/host/apptls.go:102-122`; `release/adopt.go:1362-1365, 1402-1404` | Agent reads its own registry row. |
| new `apptls.go` `appTLSPublisher.pass` | APPROVE | `apptls.go:41-100`; `safefile/reap_linux.go:14-200` | Agent only; root reads nothing it writes. |
| new `apptls.go` `appTLSPublisher.publish` | APPROVE | `apptls.go:124-160`; `safefile/file_linux.go:15-195` | Agent only; private `0700` stage, then rename. |
| quiet `certusable.go` `UsablePerHostCert` | APPROVE | `certusable.go:27-30, 50-52` | Same answer for every input; reads moved to the helper. |

### Re-pinned envelopes

| Envelope | Verdict | Lines read |
|---|---|---|
| `.` | APPROVE | `cli.go:777-830, 1549-1605, 1680-1717` |
| `internal/caps` | APPROVE | all of `tlsdir*.go`; `grants.go:13-62, 70-128, 150-200, 236-276`; `caps.go:116-148, 257-262`; `converge.go:47-59, 117-131, 195-316, 973-1052, 1121-1140`; `render.go:129-133, 148, 255-292` |
| `internal/domains` | APPROVE | `certusable.go:1-86`; `certimport.go:1-129`; `claims.go:965-994` |
| `internal/host` | APPROVE | `apptls.go:1-177`; `savedcopy.go:10-22`; `agent.go:1192`; `bootstrap.go:85-175, 585-655`; `caps_pass.go:60-95, 183-205, 219-292`; `systemapply.go:818-848, 1740-1795` |
| `internal/host/units` | APPROVE | `carlos-edge.service:70-84`; `carlos-app@.service:40-100`; `carlos-instance-rootfs-gen@.service:30-130`; the `User=`, `Group=`, `SupplementaryGroups=`, `DynamicUser=`, `RootImage=`, `InaccessiblePaths=` and `TemporaryFileSystem=` lines of every other `.service` file |

### Record-write layer

**APPROVE**: `internal/provision/app_tls_cert_census_test.go:1-33` and `plan9_b8_census_test.go:369`. Three existing entries are re-pinned, class and kinds are checked equal, an unlisted unit panics, and no writer is added. The test passes.

**CENSUS APPROVED**

## Verdict

**READY**

The author is a Claude model (Opus). This round was read by a fresh Fable reviewer, chosen by Paul on 2026-12-22 because Astra declined the security half twice. That makes the census reviewer the same model family as the author, by Paul's choice rather than the usual other-family rule.
