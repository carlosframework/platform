# Anonymous demo copy deck

Approved by delegation: Luna copy pass (gpt-5.6-luna), 2026-11-03, brief and result under .superpowers (controller ruling R22)

API status messages use the API category below even when they report success. Repeated keys on different surfaces retain separate rows. Operator format placeholders receive the values named by their call sites; diagnostic errors are sanitized before reaching API callers. Compiler output, protocol identifiers, JSON keys, SQL, test strings and prose consumed only by agents are excluded.

Copy IDs added beyond the plan table: `DEMO-BUILD-FAILED`, `DEMO-BUILD-FINISHING`, `DEMO-BUILD-LIVE`, `DEMO-BUILD-STARTING`, `DEMO-BUILD-TIMEOUT`, `DEMO-CHECK-FAILED`, `DEMO-COMPILE-FAILED`, `DEMO-NOT-FOUND`, `DEMO-ROLLED-BACK`, `DEMO-STATUS-LIMIT`. `DEMO-OPERATOR-*` and numbered docs keys are collection labels for this deck, not new protocol IDs.

| key | kind (API refusal relayed to a person / operator log / docs) | current text | placeholders | where (file:line) |
| --- | --- | --- | --- | --- |
| DEMO-EXPIRED | API refusal relayed to a person | This demo has expired and will be removed permanently. | none | internal/console/apidemo.go:36 |
| DEMO-POLICY | API refusal relayed to a person | Anonymous demos cannot use this operation. Their restrictions and 24-hour expiry cannot be changed. | none | internal/console/apidemo.go:37 |
| DEMO-CONFIG | API refusal relayed to a person | Anonymous demos are not available right now. Try again later. | none | internal/console/apidemo.go:38 |
| DEMO-CREATE-LIMIT | API refusal relayed to a person | The daily limit for creating demos has been reached. Try again after 24 hours. | none | internal/console/apidemo.go:39 |
| DEMO-LIVE-LIMIT | API refusal relayed to a person | The maximum number of live demos has been reached. Try again later. Existing demos will keep running. | none | internal/console/apidemo.go:40 |
| DEMO-TOKEN | API refusal relayed to a person | This demo token is invalid or no longer available. | none | internal/console/apidemo.go:41 |
| DEMO-UPDATE | API refusal relayed to a person | This demo is already being updated or has reached its update limit. Updates do not extend its expiry. | none | internal/console/apidemo.go:42 |
| DEMO-BUILD | API refusal relayed to a person | Demo builds are unavailable right now. Try again later. | none | internal/console/apidemo.go:43 |
| DEMO-BUILD-STARTING | API refusal relayed to a person | The demo is starting. | none | internal/console/apidemo.go:44 |
| DEMO-BUILD-FINISHING | API refusal relayed to a person | The update is finishing. Try again shortly. | none | internal/console/apidemo.go:45 |
| DEMO-BUILD-LIVE | API refusal relayed to a person | The demo is live. | none | internal/console/apidemo.go:46 |
| DEMO-BUILD-FAILED | API refusal relayed to a person | The demo could not start. Send another update with the same token. | none | internal/console/apidemo.go:47 |
| DEMO-ROLLED-BACK | API refusal relayed to a person | The update failed, but the previous version is still running. Send another update with the same token. | none | internal/console/apidemo.go:48 |
| DEMO-CHECK-FAILED | API refusal relayed to a person (R24: guard requires an explicit failed check; overrides the Luna row) | Could not check this demo. Try again shortly. | none | internal/console/apidemo.go:49 |
| DEMO-COMPILE-FAILED | API refusal relayed to a person | The demo build failed. Send another update with the same token. | none | internal/console/apidemo.go:50 |
| DEMO-BUILD-TIMEOUT | API refusal relayed to a person | The demo was not ready within 60 seconds. Send another update with the same token. | none | internal/console/apidemo.go:51 |
| DEMO-SOURCE | API refusal relayed to a person | Send a gzip tar archive no larger than 5,000,000 bytes within 30 seconds. | none | internal/console/apidemo.go:52 |
| DEMO-CLAIM-LATER | API refusal relayed to a person | Claiming is not available in this release. | none | internal/console/apidemo.go:53 |
| DEMO-STATUS-LIMIT | API refusal relayed to a person | Status requests are too frequent. Try again in two seconds. | none | internal/console/apidemo.go:54 |
| DEMO-NOT-FOUND | API refusal relayed to a person | This demo job is no longer available. | none | internal/console/apidemo.go:55 |
| DEMO-DATA | API refusal relayed to a person | Demo data stays on its assigned server and has no backup. The demo cannot be moved, copied or imported. If that server loses the data, it cannot be restored. | none | internal/console/demo_data.go:7 |
| DEMO-SOURCE | API refusal relayed to a person | The source archive does not match the demo starter requirements. | none | internal/demobuild/diagnostics.go:16 |
| DEMO-BUILD | API refusal relayed to a person | The demo build could not be completed. | none | internal/demobuild/diagnostics.go:17 |
| DEMO-OPERATOR-024 | operator log | console: demo job recovery: %v | %v | cmd/console/main.go:692 |
| DEMO-OPERATOR-025 | operator log | console: record view backstop: %v | %v | cmd/console/main.go:1839 |
| DEMO-OPERATOR-026 | operator log | console: demo backstop: %v | %v | cmd/console/main.go:1844 |
| DEMO-OPERATOR-027 | operator log | console: demo backstop changes: %v | %v | cmd/console/main.go:1851 |
| DEMO-OPERATOR-028 | operator log | %s: refusing to wake: %w: its demo descriptor changed | %s, %w | internal/activator/wakeidentity.go:113 |
| DEMO-OPERATOR-029 | operator log | console: DEMO-CONFIG: %s: %v | %s, %v | internal/console/apidemo.go:69 |
| DEMO-OPERATOR-030 | operator log | console: DEMO-CONFIG: %s | %s | internal/console/apidemo.go:69 |
| DEMO-OPERATOR-031 | operator log | claims mode is incompatible | none | internal/console/apidemo.go:84 |
| DEMO-OPERATOR-032 | operator log | release store is missing | none | internal/console/apidemo.go:87 |
| DEMO-OPERATOR-033 | operator log | registry is missing | none | internal/console/apidemo.go:90 |
| DEMO-OPERATOR-034 | operator log | console origin | none | internal/console/apidemo.go:94 |
| DEMO-OPERATOR-035 | operator log | console host overlap | none | internal/console/apidemo.go:97 |
| DEMO-OPERATOR-036 | operator log | primary apps zone overlap | none | internal/console/apidemo.go:100 |
| DEMO-OPERATOR-037 | operator log | holding account | none | internal/console/apidemo.go:104 |
| DEMO-OPERATOR-038 | operator log | holding account memberships | none | internal/console/apidemo.go:107 |
| DEMO-OPERATOR-039 | operator log | holding account credentials | none | internal/console/apidemo.go:108 |
| DEMO-OPERATOR-040 | operator log | holding account ordinary apps | none | internal/console/apidemo.go:109 |
| DEMO-OPERATOR-041 | operator log | registry open | none | internal/console/apidemo.go:118 |
| DEMO-OPERATOR-042 | operator log | fleet listing | none | internal/console/apidemo.go:122 |
| DEMO-OPERATOR-043 | operator log | fleet ownership: holding account owns another fleet | none | internal/console/apidemo.go:128 |
| DEMO-OPERATOR-044 | operator log | fleet ownership | none | internal/console/apidemo.go:128 |
| DEMO-OPERATOR-045 | operator log | domain claims listing | none | internal/console/apidemo.go:142 |
| DEMO-OPERATOR-046 | operator log | domain claims key is invalid | none | internal/console/apidemo.go:150 |
| DEMO-OPERATOR-047 | operator log | domain claims overlap | none | internal/console/apidemo.go:153 |
| DEMO-OPERATOR-048 | operator log | holding account: %w | %w | internal/console/apidemo.go:164 |
| DEMO-OPERATOR-049 | operator log | holding account is unavailable | none | internal/console/apidemo.go:167 |
| DEMO-OPERATOR-050 | operator log | admission registry or release store is missing | none | internal/console/apidemo.go:170 |
| DEMO-OPERATOR-051 | operator log | fleet routes registry: %w | %w | internal/console/apidemo.go:174 |
| DEMO-OPERATOR-052 | operator log | fleet routes listing: %w | %w | internal/console/apidemo.go:178 |
| DEMO-OPERATOR-053 | operator log | fleet routes lifecycle: %w | %w | internal/console/apidemo.go:184 |
| DEMO-OPERATOR-054 | operator log | fleet routes include a non-demo or orphan route | none | internal/console/apidemo.go:187 |
| DEMO-OPERATOR-055 | operator log | orphan list failure: %w | %w | internal/console/apidemo.go:194 |
| DEMO-OPERATOR-056 | operator log | orphan objects: invalid app key | none | internal/console/apidemo.go:200 |
| DEMO-OPERATOR-057 | operator log | orphan objects lifecycle: %w | %w | internal/console/apidemo.go:204 |
| DEMO-OPERATOR-058 | operator log | orphan objects lack a demo app | none | internal/console/apidemo.go:207 |
| DEMO-OPERATOR-059 | operator log | admission refused | none | internal/console/apidemo.go:241 |
| DEMO-OPERATOR-060 | operator log | console: demo admission ready | none | internal/console/apidemo.go:243 |
| DEMO-OPERATOR-061 | operator log | console: demo mutation %s/%s: app life: %v | %s, %v | internal/console/demo_domains.go:23 |
| DEMO-OPERATOR-062 | operator log | demo-build: unavailable or fenced job | none | internal/console/demo_jobs.go:25 |
| DEMO-OPERATOR-063 | operator log | demo-build: queue full | none | internal/console/demo_jobs.go:26 |
| DEMO-OPERATOR-064 | operator log | console: demo outbox pending: %v | %v | internal/console/demo_jobs.go:220 |
| DEMO-OPERATOR-065 | operator log | console: demo recovery outbox pending: %v | %v | internal/console/demo_jobs.go:408 |
| DEMO-OPERATOR-066 | operator log | console: demo changes: %v | %v | internal/console/demo_jobs.go:459 |
| DEMO-OPERATOR-067 | operator log | console: demo publication: %v | %v | internal/console/demo_jobs.go:462 |
| DEMO-OPERATOR-068 | operator log | console: demo deadlines: %v | %v | internal/console/demo_jobs.go:482 |
| DEMO-OPERATOR-069 | operator log | demo deny-all small policy | none | internal/console/demo_policy.go:54 |
| DEMO-OPERATOR-070 | operator log | demo-build: assigned worker is unavailable | none | internal/console/demo_publish.go:25 |
| DEMO-OPERATOR-071 | operator log | demo-build: starting timed out | none | internal/console/demo_publish.go:26 |
| DEMO-OPERATOR-072 | operator log | demo-build: settling failed publication | none | internal/console/demo_publish.go:27 |
| DEMO-OPERATOR-073 | operator log | demo-build: %s | %s | internal/console/demo_publish.go:33 |
| DEMO-OPERATOR-074 | operator log | console: demo publication %s: %v | %s, %v | internal/console/demo_publish.go:298 |
| DEMO-OPERATOR-075 | operator log | console: demo settlement %s: %v | %s, %v | internal/console/demo_publish.go:303 |
| DEMO-OPERATOR-076 | operator log | console: demo readiness %s: %v | %s, %v | internal/console/demo_publish.go:316 |
| DEMO-OPERATOR-077 | operator log | console: demo completion %s: %v | %s, %v | internal/console/demo_publish.go:323 |
| DEMO-OPERATOR-078 | operator log | console: demo restore readiness %s: %v | %s, %v | internal/console/demo_publish.go:434 |
| DEMO-OPERATOR-079 | operator log | console: demo job %q: invalid spool %q; failed or pending publication settlement | %q | internal/console/demo_spool.go:247 |
| DEMO-OPERATOR-080 | operator log | console: demo job %q: non-canonical spool %q; clearing reference without accessing path | %q | internal/console/demo_spool.go:260 |
| DEMO-OPERATOR-081 | operator log | demo: create budget exhausted | none | internal/console/demo_store.go:19 |
| DEMO-OPERATOR-082 | operator log | demo: live ceiling reached | none | internal/console/demo_store.go:20 |
| DEMO-OPERATOR-083 | operator log | demo: unavailable credential | none | internal/console/demo_store.go:21 |
| DEMO-OPERATOR-084 | operator log | demo: update budget exhausted | none | internal/console/demo_store.go:22 |
| DEMO-OPERATOR-085 | operator log | demo: job already active | none | internal/console/demo_store.go:23 |
| DEMO-OPERATOR-086 | operator log | demo: name already reserved | none | internal/console/demo_store.go:24 |
| DEMO-OPERATOR-087 | operator log | console: demo abuse retention: %v | %v | internal/console/expirypass.go:53 |
| DEMO-OPERATOR-088 | operator log | %w: %s must be unset or 1 | %w, %s | internal/demo/config.go:39 |
| DEMO-OPERATOR-089 | operator log | %w: %s must be a positive integer | %w, %s | internal/demo/config.go:50 |
| DEMO-OPERATOR-090 | operator log | %w: %s must be positive | %w, %s | internal/demo/config.go:71 |
| DEMO-OPERATOR-091 | operator log | %w: CARLOS_DEMO_BUILD_CONCURRENCY must be between 1 and 4 | %w | internal/demo/config.go:75 |
| DEMO-OPERATOR-092 | operator log | %w: %s is missing or invalid | %w, %s | internal/demo/config.go:89 |
| DEMO-OPERATOR-093 | operator log | %w: CARLOS_DEMO_TOOLCHAIN_DIR must be absolute | %w | internal/demo/config.go:93 |
| DEMO-OPERATOR-094 | operator log | demo-build: invalid or expired job | none | internal/demobuild/job.go:30 |
| DEMO-OPERATOR-095 | operator log | instance-control: demo box configuration refused | none | internal/host/claimstop_run.go:24 |
| DEMO-OPERATOR-096 | operator log | agent: demo worker: box configuration refused | none | internal/host/demo_jobs.go:67 |
| DEMO-OPERATOR-097 | operator log | agent: demo worker: fleet identity refused | none | internal/host/demo_jobs.go:72 |
| DEMO-OPERATOR-098 | operator log | agent: demo worker: root build backend unavailable | none | internal/host/demo_jobs.go:77 |
| DEMO-OPERATOR-099 | operator log | agent: demo worker: release key unavailable | none | internal/host/demo_jobs.go:82 |
| DEMO-OPERATOR-100 | operator log | agent: demo worker: store door unavailable | none | internal/host/demo_jobs.go:88 |
| DEMO-OPERATOR-101 | operator log | agent: demo worker: console origin unavailable | none | internal/host/demo_jobs.go:93 |
| DEMO-OPERATOR-102 | operator log | agent: demo stream: %v | %v | internal/host/demo_jobs.go:119 |
| DEMO-OPERATOR-103 | operator log | demo-build: malformed stream | none | internal/host/demo_jobs.go:394 |
| DEMO-OPERATOR-104 | operator log | demo unit cleanup: remove %s: %v; will retry next pass | %s, %v | internal/host/demo_policy.go:40 |
| DEMO-OPERATOR-105 | operator log | adopt: demo unit settings: %v | %v | internal/host/systemunits.go:158 |
| DEMO-OPERATOR-106 | operator log | %w: unit readback: %v | %w, %v | internal/instancectl/demo_policy.go:52 |
| DEMO-OPERATOR-107 | operator log | %w: network readback | %w | internal/instancectl/demo_policy.go:58 |
| DEMO-OPERATOR-108 | operator log | %w: %s readback | %w, %s | internal/instancectl/demo_policy.go:65 |
| DEMO-OPERATOR-109 | operator log | %w: %s mount readback | %w, %s | internal/instancectl/demo_policy.go:85 |
| DEMO-OPERATOR-110 | operator log | %w: unit slice | %w | internal/instancectl/demo_policy.go:89 |
| DEMO-OPERATOR-111 | operator log | %w: slice readback: %v | %w, %v | internal/instancectl/demo_policy.go:96 |
| DEMO-OPERATOR-112 | operator log | %w: size readback | %w | internal/instancectl/demo_policy.go:105 |
| DEMO-OPERATOR-113 | operator log | %w: %s kernel readback | %w, %s | internal/instancectl/demo_policy.go:128 |
| DEMO-OPERATOR-114 | operator log | %w: cpu.max readback | %w | internal/instancectl/demo_policy.go:134 |
| DEMO-OPERATOR-115 | operator log | %w: cpu.max readback | %w | internal/instancectl/demo_policy.go:139 |
| DEMO-OPERATOR-116 | operator log | instance-control: demo box configuration refused | none | internal/instancectl/server.go:273 |
| DEMO-OPERATOR-117 | operator log | instance-control: demo builder: %v | %v | internal/instancectl/server.go:349 |
| DEMO-OPERATOR-118 | operator log | instance-control: demo builder: %v | %v | internal/instancectl/server.go:377 |
| DEMO-OPERATOR-DOCS-01 | docs | ### Anonymous demo apps in development | none | README.md:602 |
| DEMO-OPERATOR-DOCS-02 | docs | Anonymous demos accept a locked Go source archive and keep a local SQLite database for 24 hours. Updates keep the same expiry and database. There are no backups, and data is not recoverable after box loss. Demos cannot send mail, use object storage or schedules, run sidecars, or use custom domains. Claiming is not available in this release. | none | README.md:604 |
| DEMO-OPERATOR-DOCS-03 | docs | Keep admission off until the designated dev witness and branch review have passed. Local protocol tests do not prove systemd isolation, public DNS or TLS. Infrastructure work needs approval for its exact scope before you create or change anything. | none | README.md:606 |
| DEMO-OPERATOR-DOCS-04 | docs | Use a dedicated non-ops holding account with no human members or service credentials. It must own only the demo fleet. The fleet must be empty when you first enable admission, with no ordinary apps or orphaned app objects. Demos stay on their assigned box. Run nested linux-arm64 boxes with host claims off. Root applies the small tier and denies outbound networking to every instance on a demo box. Do not share that fleet with ordinary apps. | none | README.md:608 |
| DEMO-OPERATOR-DOCS-05 | docs | Set these variables on the console: | none | README.md:610 |
| DEMO-OPERATOR-DOCS-06 | docs | \| Variable \| Setting \|<br>\| --- \| --- \|<br>\| `CARLOS_DEMO_APPS` \| `1` enables admission; leaving it unset keeps admission off. \|<br>\| `CARLOS_DEMO_ACCOUNT` \| The dedicated holding account's sqid. \|<br>\| `CARLOS_DEMO_FLEET` \| The fleet owned by that account. \|<br>\| `CARLOS_DEMO_DOMAIN` \| Your bare demo domain, for example `demo.example.com`. It must not overlap the console, primary apps zone or another domain claim. \|<br>\| `CARLOS_DEMO_CREATE_PER_IP_DAY` \| Positive integer. Default `30`. IPv6 callers share their /64 budget. \|<br>\| `CARLOS_DEMO_CREATE_GLOBAL_DAY` \| Positive integer. Default `100`. \|<br>\| `CARLOS_DEMO_MAX_LIVE` \| Positive integer. Default `20`. Failed and retiring demos keep their place until cleanup completes. \| | none | README.md:612 |
| DEMO-OPERATOR-DOCS-07 | docs | Put each demo box's settings in its root-owned `/etc/carlos/host.env`. Set `CARLOS_DEMO_BOX=1` and the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET` and `CARLOS_DEMO_DOMAIN` tuple as the console. Keep the box's existing `CARLOS_FLEET`, box identity, tunnel credentials and release public key consistent with that fleet. These are per-box authority settings. Preserve them through host.env rewrites, using the same per-box mechanism as `CARLOS_FLEET`; do not deliver them through shared or regional parameters. | none | README.md:622 |
| DEMO-OPERATOR-DOCS-08 | docs | On each designated builder, also set `CARLOS_DEMO_BUILD_WORKER=1`, `CARLOS_DEMO_BUILD_CONCURRENCY=1`, `CARLOS_DEMO_TOOLCHAIN_DIR` to its absolute immutable bundle directory, and `CARLOS_DEMO_CONSOLE_URL` to the console's HTTPS origin, for example [https://console.example.com](https://console.example.com). Preserve these per-box values through rewrites too. Concurrency accepts values from `1` through `4`; each build needs a 1 GiB memory allowance, so keep `1` until the box has capacity for more. The console URL must be the console origin, not the tunnel hostname or the operator's CLI setting. | none | README.md:624 |
| DEMO-OPERATOR-DOCS-09 | docs | Build the toolchain bundle on the operator side before enabling a worker. Use native linux-arm64 Go 1.26.10 and the Rastrillo v0.30.2 dependency closure in `internal/demobuild/toolchain.lock.json`. Copy the Go distribution into the bundle root, the complete module cache into `mod/`, and a cache prewarmed by an offline build of `internal/console/testdata/demo` into `cache/`. Include Fiesta as embedded starter assets when needed; it is not a Go module. The starter contract permits only standard-library and pinned Rastrillo imports, exact locked module requirements and sums, and no vendor tree, toolchain directive, generator or alternate dependency inputs. | none | README.md:626 |
| DEMO-OPERATOR-DOCS-10 | docs | Make the directory and its ancestors root-owned and safe from agent writes. Bundle files must be regular files with mode `0444` or `0555`; symlinks, hard links and unlisted files are refused. Write `MANIFEST` with LF endings and a final LF. Its first lines are `go<TAB>1.26.10` and `modules<TAB><Lock.ModulesDigest()>`. Follow them with one tab-separated row per file other than `MANIFEST`, sorted by relative path: relative path, four-digit octal mode, decimal size, lowercase SHA-256. `Lock.ModulesDigest()` hashes the canonical dependency lock; the worker's bundle digest separately hashes the exact manifest bytes. `host.CheckDemoToolchain` checks the entire bundle, then worker initialization must pass the nested isolation check and compile its trusted probe in the disposable offline service. There is no download fallback. To replace a bundle, drain builds, install a new immutable directory, update the per-box path and restart root control. | <TAB>, <Lock.ModulesDigest()> | README.md:628 |
| DEMO-OPERATOR-DOCS-11 | docs | For an approved rollout, point wildcard DNS for your demo domain at the existing ingress and install wildcard TLS through the deployment's existing certificate workflow. The edge includes `CARLOS_DEMO_DOMAIN` among its explicit wildcard parents. Roll out the built boxes and ingress first, then the console. Confirm the box reports `anonymous-demo-v1` with the expected verified bundle digest, the policy writer can acquire its lease, and change delivery is working before enabling admission. Verify an ordinary app through its own hostname as well. | none | README.md:630 |
| DEMO-OPERATOR-DOCS-12 | docs | For the smoke check, gzip a tar archive of the locked starter's files without a wrapper directory. Submit it without logging in to `POST /api/demo/apps` as `application/gzip`; the compressed limit is 5,000,000 bytes. Keep the returned claim token private. Poll `GET /api/demo/jobs/<jobID>` until it reports live. Then GET its exact HTTPS URL and check `X-Carlos-Version`. Write a SQLite value, submit changed source to the same POST endpoint with `Authorization: Bearer <claimToken>`, and verify that a new version serves the saved value. An update must not extend the 24-hour lifetime. An unavailable worker or failed policy check must refuse admission. | <jobID>, <claimToken> | README.md:632 |
| DEMO-OPERATOR-DOCS-13 | docs | Run `CARLOS_DEMO_DEV_WITNESS=1 go test ./internal/host -run '^TestDemoDevKernelAndPurge$' -count=1 -v` only on an explicitly designated disposable, idle linux-arm64 systemd sandbox. Install the built binary and this checkout's unit templates first. The application witness needs no pre-existing demo drop-ins; the builder witness needs root control active with its worker switch off, concurrency one, and `CARLOS_DEMO_TOOLCHAIN_DIR` pointing at the verified bundle. The root release/adoption gate must be available for the purge witness. The test exercises application and builder isolation, root stop-before-delete, and the local protocol and durability checks. A skipped test is outstanding evidence, not a rollout pass. Real DNS, TLS and fleet activation still need a separately recorded deployment check. | none | README.md:634 |
| DEMO-OPERATOR-DOCS-14 | docs | After the smoke check, unset `CARLOS_DEMO_APPS` unless persistent dev admission was approved. Retain the account, fleet and domain settings and keep cleanup workers running. The next healthy five-minute expiry pass retires demos at 24 hours. Allow up to ten minutes for serving to stop. Local DB, WAL, SHM, runtime and build scratch must be removed before the assigned box acknowledges cleanup. Bucket content and the initialization marker must be gone before the place is released. A disconnected box keeps its cleanup obligation until reconnect. It must not restart the expired demo. Confirm that the job is expired, the host no longer serves, and cleanup has completed before dismantling witness resources. Never reuse public demo hostnames. Keep minimal host tombstones after detailed history ages out. | none | README.md:636 |

## Delta (approved by delegation)

Approved by the same delegation: Luna copy pass (gpt-5.6-luna), 2026-11-03, controller ruling R22. Result: `docs/superpowers/specs/LUNA-COPY-RESULT-AGENT-START-DEMO-1-DELTA.md`. Task 8 added these surfaces after the delegated deck. The retirement audit reuses the approved `DEMO-EXPIRED` text above.

| key | kind (API refusal relayed to a person / operator log / docs) | current text | placeholders | where (file:line) |
| --- | --- | --- | --- | --- |
| DEMO-EXPIRED-CLEANUP | operator log | cleanup failed. its place stays reserved until cleanup succeeds | demo ID, host, assigned box, error | internal/console/demo_expiry.go:expireDemos; internal/console/apidemo.go:demoCopy |
| DEMO-EXPIRED-WAITING | operator log | cleanup is waiting for its box. if the box is offline, cleanup resumes when it reconnects. its place stays reserved | demo ID, host, assigned box | internal/console/demo_expiry.go:expireDemoLocked; internal/console/apidemo.go:demoCopy |
| DEMO-EXPIRED-PURGED | audit | The expired demo has been permanently removed. | none | internal/console/demo_expiry.go:finishDemoPurge; internal/console/apidemo.go:demoCopy |
| DEMO-EXPIRED-AGENT | operator log | agent: DEMO-EXPIRED: cleanup failed demo=%s host=%s box=%s retry=%s: %v | demo ID, host, box, backoff, error | internal/host/demo_cleanup.go:demoWorker.deliverDemoRetirement |
| DEMO-EXPIRED-DANGLING | operator log | instance-control: demo purge: skipping dangling live link %s | live link name | internal/instancectl/demo_versions.go:Server.purgeDemoVersions |
| DEMO-EXPIRED-CLEANUP-LOG | operator log | console: DEMO-EXPIRED: %s demo=%s host=%s box=%s: %v | copy message, demo ID, host, assigned box, error | internal/console/demo_expiry.go:expireDemos |
| DEMO-EXPIRED-WAITING-LOG | operator log | console: DEMO-EXPIRED: %s demo=%s host=%s box=%s | copy message, demo ID, host, assigned box | internal/console/demo_expiry.go:expireDemoLocked |
| DEMO-EXPIRED | audit | This demo has expired and will be removed permanently. | none | internal/console/demo_expiry.go:expireDemoLocked; internal/console/apidemo.go:demoCopy |

## Follow-ups delta (approved by delegation)

Approved by the same delegation: Luna copy pass (gpt-5.6-luna), 2026-11-04, controller ruling R22. Brief: `docs/superpowers/specs/LUNA-COPY-BRIEF-AGENT-START-DEMO-1-FOLLOWUPS.md`. No flags. Branch `agent-start-demo-1-followups` (amadan #527).

| key | kind | current text | placeholders | where |
| --- | --- | --- | --- | --- |
| STARTER-SOCKET | starter flag help | path to the Unix socket | none | internal/console/testdata/demo/main.go:16 |
| STARTER-DB | starter flag help | path to the SQLite database | none | internal/console/testdata/demo/main.go:17 |
| DEMO-BUILD | API refusal relayed to a person | Demo builds are unavailable right now. Try again shortly. | none | internal/console/apidemo.go:42 |
| DEMO-SUPERSEDED | API status relayed to a person | A newer update replaced this job. Follow the newer update's status URL. | none | internal/console/apidemo.go:45 |
| README-ISSUER-TUPLE | operator docs | On every ingress box for the demo domain and every box that can become the housekeeper, set the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET` and `CARLOS_DEMO_DOMAIN` in root-owned `/etc/carlos/host.env`, without `CARLOS_DEMO_BOX`. | none | README.md:634 |
| README-ISSUER-DNS | operator docs | unchanged from draft (see README.md:634) | none | README.md:634 |
| README-ISSUER-RESTART | operator docs | unchanged from draft (see README.md:634) | none | README.md:634 |
| README-STATUS | operator docs | unchanged from draft (see README.md:638) | none | README.md:638 |
| README-RETRY | operator docs | unchanged from draft (see README.md:638) | none | README.md:638 |
