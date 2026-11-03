| key | new | why |
| --- | --- | --- |
| DEMO-EXPIRED | This demo has expired and will be removed permanently. | Clarifies the outcome. |
| DEMO-POLICY | Anonymous demos cannot use this operation. Their restrictions and 24-hour expiry cannot be changed. | Puts the subject first and keeps the limit clear. |
| DEMO-CONFIG | Anonymous demos are not available right now. Try again later. | Removes internal setup terms from a message relayed to a person. |
| DEMO-CREATE-LIMIT | The daily limit for creating demos has been reached. Try again after 24 hours. | Uses plain wording. |
| DEMO-LIVE-LIMIT | The maximum number of live demos has been reached. Try again later. Existing demos will keep running. | Explains the ceiling without calling demos places. |
| DEMO-TOKEN | This demo token is invalid or no longer available. | Uses the agent-facing term without suggesting the token be shared. |
| DEMO-UPDATE | This demo is already being updated or has reached its update limit. Updates do not extend its expiry. | Separates the two refusal reasons clearly. |
| DEMO-BUILD | Demo builds are unavailable right now. Try again later. | Adds a plain retry instruction. |
| DEMO-BUILD-STARTING | The demo is starting. | unchanged |
| DEMO-BUILD-FINISHING | The update is finishing. Try again shortly. | unchanged |
| DEMO-BUILD-LIVE | The demo is live. | unchanged |
| DEMO-BUILD-FAILED | The demo could not start. Send another update with the same token. | Makes the retry action direct and keeps the token private. |
| DEMO-ROLLED-BACK | The update failed, but the previous version is still running. Send another update with the same token. | Replaces the semicolon with two plain clauses. |
| DEMO-CHECK-FAILED | The service could not check this demo. Try again shortly. | Removes implementation wording. |
| DEMO-COMPILE-FAILED | The demo build failed. Send another update with the same token. | Makes the retry action direct. |
| DEMO-BUILD-TIMEOUT | The demo was not ready within 60 seconds. Send another update with the same token. | Uses plain wording and preserves the timeout. |
| DEMO-SOURCE | Send a gzip tar archive no larger than 5,000,000 bytes within 30 seconds. | Keeps the exact archive requirements while replacing tarball with plain wording. |
| DEMO-CLAIM-LATER | Claiming is not available in this release. | States the release scope directly. |
| DEMO-STATUS-LIMIT | Status requests are too frequent. Try again in two seconds. | unchanged |
| DEMO-NOT-FOUND | This demo job is no longer available. | Makes the likely state clear without exposing internals. |
| DEMO-DATA | Demo data stays on its assigned server and has no backup. The demo cannot be moved, copied or imported. If that server loses the data, it cannot be restored. | Uses direct wording and makes the loss condition explicit. |
| DEMO-SOURCE | The source archive does not match the demo starter requirements. | unchanged; internal/demobuild/diagnostics.go:15 |
| DEMO-BUILD | The demo build could not be completed. | unchanged; internal/demobuild/diagnostics.go:16 |
| DEMO-OPERATOR-024 | console: demo job recovery: %v | unchanged |
| DEMO-OPERATOR-025 | console: record view backstop: %v | unchanged |
| DEMO-OPERATOR-026 | console: demo backstop: %v | unchanged |
| DEMO-OPERATOR-027 | console: demo backstop changes: %v | unchanged |
| DEMO-OPERATOR-028 | %s: refusing to wake: %w: its demo descriptor changed | unchanged |
| DEMO-OPERATOR-029 | console: DEMO-CONFIG: %s: %v | unchanged |
| DEMO-OPERATOR-030 | console: DEMO-CONFIG: %s | unchanged |
| DEMO-OPERATOR-031 | claims mode is incompatible | unchanged |
| DEMO-OPERATOR-032 | release store is missing | unchanged |
| DEMO-OPERATOR-033 | registry is missing | unchanged |
| DEMO-OPERATOR-034 | console origin | unchanged |
| DEMO-OPERATOR-035 | console host overlap | unchanged |
| DEMO-OPERATOR-036 | primary apps zone overlap | unchanged |
| DEMO-OPERATOR-037 | holding account | unchanged |
| DEMO-OPERATOR-038 | holding account memberships | unchanged |
| DEMO-OPERATOR-039 | holding account credentials | unchanged |
| DEMO-OPERATOR-040 | holding account ordinary apps | unchanged |
| DEMO-OPERATOR-041 | registry open | unchanged |
| DEMO-OPERATOR-042 | fleet listing | unchanged |
| DEMO-OPERATOR-043 | fleet ownership: holding account owns another fleet | unchanged |
| DEMO-OPERATOR-044 | fleet ownership | unchanged |
| DEMO-OPERATOR-045 | domain claims listing | unchanged |
| DEMO-OPERATOR-046 | domain claims key is invalid | unchanged |
| DEMO-OPERATOR-047 | domain claims overlap | unchanged |
| DEMO-OPERATOR-048 | holding account: %w | unchanged |
| DEMO-OPERATOR-049 | holding account is unavailable | unchanged |
| DEMO-OPERATOR-050 | admission registry or release store is missing | unchanged |
| DEMO-OPERATOR-051 | fleet routes registry: %w | unchanged |
| DEMO-OPERATOR-052 | fleet routes listing: %w | unchanged |
| DEMO-OPERATOR-053 | fleet routes lifecycle: %w | unchanged |
| DEMO-OPERATOR-054 | fleet routes include a non-demo or orphan route | unchanged |
| DEMO-OPERATOR-055 | orphan list failure: %w | unchanged |
| DEMO-OPERATOR-056 | orphan objects: invalid app key | unchanged |
| DEMO-OPERATOR-057 | orphan objects lifecycle: %w | unchanged |
| DEMO-OPERATOR-058 | orphan objects lack a demo app | unchanged |
| DEMO-OPERATOR-059 | admission refused | unchanged |
| DEMO-OPERATOR-060 | console: demo admission ready | unchanged |
| DEMO-OPERATOR-061 | console: demo mutation %s/%s: app life: %v | unchanged |
| DEMO-OPERATOR-062 | demo-build: unavailable or fenced job | unchanged |
| DEMO-OPERATOR-063 | demo-build: queue full | unchanged |
| DEMO-OPERATOR-064 | console: demo outbox pending: %v | unchanged |
| DEMO-OPERATOR-065 | console: demo recovery outbox pending: %v | unchanged |
| DEMO-OPERATOR-066 | console: demo changes: %v | unchanged |
| DEMO-OPERATOR-067 | console: demo publication: %v | unchanged |
| DEMO-OPERATOR-068 | console: demo deadlines: %v | unchanged |
| DEMO-OPERATOR-069 | demo deny-all small policy | unchanged |
| DEMO-OPERATOR-070 | demo-build: assigned worker is unavailable | unchanged |
| DEMO-OPERATOR-071 | demo-build: starting timed out | unchanged |
| DEMO-OPERATOR-072 | demo-build: settling failed publication | unchanged |
| DEMO-OPERATOR-073 | demo-build: %s | unchanged |
| DEMO-OPERATOR-074 | console: demo publication %s: %v | unchanged |
| DEMO-OPERATOR-075 | console: demo settlement %s: %v | unchanged |
| DEMO-OPERATOR-076 | console: demo readiness %s: %v | unchanged |
| DEMO-OPERATOR-077 | console: demo completion %s: %v | unchanged |
| DEMO-OPERATOR-078 | console: demo restore readiness %s: %v | unchanged |
| DEMO-OPERATOR-079 | console: demo job %q: invalid spool %q; failed or pending publication settlement | unchanged |
| DEMO-OPERATOR-080 | console: demo job %q: non-canonical spool %q; clearing reference without accessing path | unchanged |
| DEMO-OPERATOR-081 | demo: create budget exhausted | unchanged |
| DEMO-OPERATOR-082 | demo: live ceiling reached | unchanged |
| DEMO-OPERATOR-083 | demo: unavailable credential | unchanged |
| DEMO-OPERATOR-084 | demo: update budget exhausted | unchanged |
| DEMO-OPERATOR-085 | demo: job already active | unchanged |
| DEMO-OPERATOR-086 | demo: name already reserved | unchanged |
| DEMO-OPERATOR-087 | console: demo abuse retention: %v | unchanged |
| DEMO-OPERATOR-088 | %w: %s must be unset or 1 | unchanged |
| DEMO-OPERATOR-089 | %w: %s must be a positive integer | unchanged |
| DEMO-OPERATOR-090 | %w: %s must be positive | unchanged |
| DEMO-OPERATOR-091 | %w: CARLOS_DEMO_BUILD_CONCURRENCY must be between 1 and 4 | unchanged |
| DEMO-OPERATOR-092 | %w: %s is missing or invalid | unchanged |
| DEMO-OPERATOR-093 | %w: CARLOS_DEMO_TOOLCHAIN_DIR must be absolute | unchanged |
| DEMO-OPERATOR-094 | demo-build: invalid or expired job | unchanged |
| DEMO-OPERATOR-095 | instance-control: demo box configuration refused | unchanged |
| DEMO-OPERATOR-096 | agent: demo worker: box configuration refused | unchanged |
| DEMO-OPERATOR-097 | agent: demo worker: fleet identity refused | unchanged |
| DEMO-OPERATOR-098 | agent: demo worker: root build backend unavailable | unchanged |
| DEMO-OPERATOR-099 | agent: demo worker: release key unavailable | unchanged |
| DEMO-OPERATOR-100 | agent: demo worker: store door unavailable | unchanged |
| DEMO-OPERATOR-101 | agent: demo worker: console origin unavailable | unchanged |
| DEMO-OPERATOR-102 | agent: demo stream: %v | unchanged |
| DEMO-OPERATOR-103 | demo-build: malformed stream | unchanged |
| DEMO-OPERATOR-104 | demo unit cleanup: remove %s: %v; will retry next pass | unchanged |
| DEMO-OPERATOR-105 | adopt: demo unit settings: %v | unchanged |
| DEMO-OPERATOR-106 | %w: unit readback: %v | unchanged |
| DEMO-OPERATOR-107 | %w: network readback | unchanged |
| DEMO-OPERATOR-108 | %w: %s readback | unchanged |
| DEMO-OPERATOR-109 | %w: %s mount readback | unchanged |
| DEMO-OPERATOR-110 | %w: unit slice | unchanged |
| DEMO-OPERATOR-111 | %w: slice readback: %v | unchanged |
| DEMO-OPERATOR-112 | %w: size readback | unchanged |
| DEMO-OPERATOR-113 | %w: %s kernel readback | unchanged |
| DEMO-OPERATOR-114 | %w: cpu.max readback | unchanged |
| DEMO-OPERATOR-115 | %w: cpu.max readback | unchanged |
| DEMO-OPERATOR-116 | instance-control: demo box configuration refused | unchanged |
| DEMO-OPERATOR-117 | instance-control: demo builder: %v | unchanged |
| DEMO-OPERATOR-118 | instance-control: demo builder: %v | unchanged |
| DEMO-OPERATOR-DOCS-01 | ### Anonymous demo apps in development | Replaces the platform-specific phrase “on dev”. |
| DEMO-OPERATOR-DOCS-02 | Anonymous demos accept a locked Go source archive and keep a local SQLite database for 24 hours. Updates keep the same expiry and database. There are no backups, and data is not recoverable after box loss. Demos cannot send mail, use object storage or schedules, run sidecars, or use custom domains. Claiming is not available in this release. | Uses direct sentences and states the current claiming scope. |
| DEMO-OPERATOR-DOCS-03 | Keep admission off until the designated dev witness and branch review have passed. Local protocol tests do not prove systemd isolation, public DNS or TLS. Infrastructure work needs approval for its exact scope before you create or change anything. | Makes the rollout gate grammatical and direct. |
| DEMO-OPERATOR-DOCS-04 | Use a dedicated non-ops holding account with no human members or service credentials. It must own only the demo fleet. The fleet must be empty when you first enable admission, with no ordinary apps or orphaned app objects. Demos stay on their assigned box. Run nested linux-arm64 boxes with host claims off. Root applies the small tier and denies outbound networking to every instance on a demo box. Do not share that fleet with ordinary apps. | Uses shorter sentences and makes the fleet restriction explicit. |
| DEMO-OPERATOR-DOCS-05 | Set these variables on the console: | unchanged |
| DEMO-OPERATOR-DOCS-06 | \| Variable \| Setting \|<br>\| --- \| --- \|<br>\| `CARLOS_DEMO_APPS` \| `1` enables admission; leaving it unset keeps admission off. \|<br>\| `CARLOS_DEMO_ACCOUNT` \| The dedicated holding account's sqid. \|<br>\| `CARLOS_DEMO_FLEET` \| The fleet owned by that account. \|<br>\| `CARLOS_DEMO_DOMAIN` \| Your bare demo domain, for example `demo.example.com`. It must not overlap the console, primary apps zone or another domain claim. \|<br>\| `CARLOS_DEMO_CREATE_PER_IP_DAY` \| Positive integer. Default `30`. IPv6 callers share their /64 budget. \|<br>\| `CARLOS_DEMO_CREATE_GLOBAL_DAY` \| Positive integer. Default `100`. \|<br>\| `CARLOS_DEMO_MAX_LIVE` \| Positive integer. Default `20`. Failed and retiring demos keep their place until cleanup completes. \| | Keeps the table structure and technical names while simplifying the settings. |
| DEMO-OPERATOR-DOCS-07 | Put each demo box's settings in its root-owned `/etc/carlos/host.env`. Set `CARLOS_DEMO_BOX=1` and the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET` and `CARLOS_DEMO_DOMAIN` tuple as the console. Keep the box's existing `CARLOS_FLEET`, box identity, tunnel credentials and release public key consistent with that fleet. These are per-box authority settings. Preserve them through host.env rewrites, using the same per-box mechanism as `CARLOS_FLEET`; do not deliver them through shared or regional parameters. | Clarifies the sequence without changing the configuration requirements. |
| DEMO-OPERATOR-DOCS-08 | On each designated builder, also set `CARLOS_DEMO_BUILD_WORKER=1`, `CARLOS_DEMO_BUILD_CONCURRENCY=1`, `CARLOS_DEMO_TOOLCHAIN_DIR` to its absolute immutable bundle directory, and `CARLOS_DEMO_CONSOLE_URL` to the console's HTTPS origin, for example [https://console.example.com](https://console.example.com). Preserve these per-box values through rewrites too. Concurrency accepts values from `1` through `4`; each build needs a 1 GiB memory allowance, so keep `1` until the box has capacity for more. The console URL must be the console origin, not the tunnel hostname or the operator's CLI setting. | Makes the numeric range and operator instruction easier to scan. |
| DEMO-OPERATOR-DOCS-09 | Build the toolchain bundle on the operator side before enabling a worker. Use native linux-arm64 Go 1.26.10 and the Rastrillo v0.30.2 dependency closure in `internal/demobuild/toolchain.lock.json`. Copy the Go distribution into the bundle root, the complete module cache into `mod/`, and a cache prewarmed by an offline build of `internal/console/testdata/demo` into `cache/`. Include Fiesta as embedded starter assets when needed; it is not a Go module. The starter contract permits only standard-library and pinned Rastrillo imports, exact locked module requirements and sums, and no vendor tree, toolchain directive, generator or alternate dependency inputs. | Uses direct wording while preserving the exact bundle contract. |
| DEMO-OPERATOR-DOCS-10 | Make the directory and its ancestors root-owned and safe from agent writes. Bundle files must be regular files with mode `0444` or `0555`; symlinks, hard links and unlisted files are refused. Write `MANIFEST` with LF endings and a final LF. Its first lines are `go<TAB>1.26.10` and `modules<TAB><Lock.ModulesDigest()>`. Follow them with one tab-separated row per file other than `MANIFEST`, sorted by relative path: relative path, four-digit octal mode, decimal size, lowercase SHA-256. `Lock.ModulesDigest()` hashes the canonical dependency lock; the worker's bundle digest separately hashes the exact manifest bytes. `host.CheckDemoToolchain` checks the entire bundle, then worker initialization must pass the nested isolation check and compile its trusted probe in the disposable offline service. There is no download fallback. To replace a bundle, drain builds, install a new immutable directory, update the per-box path and restart root control. | Preserves all placeholders and exact technical requirements while tightening the prose. |
| DEMO-OPERATOR-DOCS-11 | For an approved rollout, point wildcard DNS for your demo domain at the existing ingress and install wildcard TLS through the deployment's existing certificate workflow. The edge includes `CARLOS_DEMO_DOMAIN` among its explicit wildcard parents. Roll out the built boxes and ingress first, then the console. Confirm the box reports `anonymous-demo-v1` with the expected verified bundle digest, the policy writer can acquire its lease, and change delivery is working before enabling admission. Verify an ordinary app through its own hostname as well. | Replaces rollout jargon with direct instructions without changing the order or checks. |
| DEMO-OPERATOR-DOCS-12 | For the smoke check, gzip a tar archive of the locked starter's files without a wrapper directory. Submit it without logging in to `POST /api/demo/apps` as `application/gzip`; the compressed limit is 5,000,000 bytes. Keep the returned claim token private. Poll `GET /api/demo/jobs/<jobID>` until it reports live. Then GET its exact HTTPS URL and check `X-Carlos-Version`. Write a SQLite value, submit changed source to the same POST endpoint with `Authorization: Bearer <claimToken>`, and verify that a new version serves the saved value. An update must not extend the 24-hour lifetime. An unavailable worker or failed policy check must refuse admission. | Makes the smoke-check sequence easier to follow and keeps the token private. |
| DEMO-OPERATOR-DOCS-13 | Run `CARLOS_DEMO_DEV_WITNESS=1 go test ./internal/host -run '^TestDemoDevKernelAndPurge$' -count=1 -v` only on an explicitly designated disposable, idle linux-arm64 systemd sandbox. Install the built binary and this checkout's unit templates first. The application witness needs no pre-existing demo drop-ins; the builder witness needs root control active with its worker switch off, concurrency one, and `CARLOS_DEMO_TOOLCHAIN_DIR` pointing at the verified bundle. The root release/adoption gate must be available for the purge witness. The test exercises application and builder isolation, root stop-before-delete, and the local protocol and durability checks. A skipped test is outstanding evidence, not a rollout pass. Real DNS, TLS and fleet activation still need a separately recorded deployment check. | Clarifies that a skip is not evidence of readiness. |
| DEMO-OPERATOR-DOCS-14 | After the smoke check, unset `CARLOS_DEMO_APPS` unless persistent dev admission was approved. Retain the account, fleet and domain settings and keep cleanup workers running. The next healthy five-minute expiry pass retires demos at 24 hours. Allow up to ten minutes for serving to stop. Local DB, WAL, SHM, runtime and build scratch must be removed before the assigned box acknowledges cleanup. Bucket content and the initialization marker must be gone before the place is released. A disconnected box keeps its cleanup obligation until reconnect. It must not restart the expired demo. Confirm that the job is expired, the host no longer serves, and cleanup has completed before dismantling witness resources. Never reuse public demo hostnames. Keep minimal host tombstones after detailed history ages out. | Uses shorter sentences and makes the cleanup checks explicit. |

**Flags**

- `DEMO-BUILD-TIMEOUT` retains the deck's 60-second readiness timeout. The brief states the 30-second source-upload limit but does not independently confirm the build timeout.
- `DEMO-EXPIRED` says removal is permanent, while the operator docs retain minimal host tombstones. Confirm that “permanently removed” refers to the demo and its data, not every cleanup record.
