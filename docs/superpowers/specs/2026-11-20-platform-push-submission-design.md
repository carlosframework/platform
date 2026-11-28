# Platform push submission: instances send Apple push notifications without holding the key

**Date:** 2026-11-20 · **Status:** **APPROVED by Paul, 2026-11-20** (all five §11 items as recommended, given through the coordinating session; recorded in §11 and discussion #1296), revision 4 ·
**Branch:** `design/platform-push-submission` from `origin/main` `cdf98181c`
· **Author:** Claude Opus 5.5, for Paul.

**Review history (stopping rules apply).** The design and its plan
(`docs/superpowers/plans/2026-11-20-platform-push-submission.md`) are
reviewed together. **Round 1:** Codex GPT-6-Astra on revision 1
(`b26d155b5`) returned NOT READY: 2 P1s, 6 P2s, 1 P3
(`docs/superpowers/reviews/CODEX-FINDINGS-platform-push-submission-R1.md`).
P1-1 is in the family "an APNs connection's authentication must match
every request on it" (decision 9, §5 "The connection"); P1-2 in "the plan
must preserve existing gates" (plan only). Revision 2 answers all of them;
the table at the end maps each finding to its change. Round 2 is limited to
revision 2's diff. **Round 2:** Codex GPT-6-Astra on revision 2
(`d6f8ae57e`) returned NOT READY: 1 P1, 2 P2, 1 P3
(`docs/superpowers/reviews/CODEX-FINDINGS-platform-push-submission-R2.md`).
P1-1, P1-2, P2-4, P2-5, P2-6 and P2-8 of round 1 are resolved. **The new P1
is the second round running in the family "an APNs connection's
authentication must match every request on it", so stopping rule 2
applies: revision 3 writes no third fix in that family and puts the choice
to Paul (§11 item 5).** Revision 3 applies round 2's two P2s and its P3,
which are in other families. A round 3, if Paul wants one, is limited to
his ruling and revision 3's diff.

**Builds on:** `2026-11-12-platform-mail-submission-design.md` (APPROVED;
built and merged as `9eec02360`). This design reuses its shape on purpose:
the control-socket verb (decision 1 there), the box-local unit with its own
uid and the `instancectl` peer rule (decisions 2 and 3), the operator-armed
key (§5), and the box report's armed bit (plan gap G6 (b)). Where it departs
from mail, it says why.

**Stopping rule 5.** Who asks: Paul, for Equipo's native slice 2
(`amadan.net/oficina/equipo`, branch `native/slice-2-plan`,
`docs/superpowers/plans/2026-11-20-equipo-native-slice-2.md`, decision D1,
ruled 2026-11-20: "CARLOS platform push, like mail submission: instances
hold no sending credential"). What they get: Equipo's instances send push
notifications and Live Activity updates to iPhones and Macs, and no Equipo
instance holds the Apple key. When it switches on: when Equipo's slice 2
server lands, which this design blocks (the slice 2 plan's "Order", step 1).

**Facts (2026-11-20).** The key exists in Apple's portal: name "Oficina
Equipo Push Production", key ID `NS36T57NS4`, Team ID `9U4A84C4WK`. It is
**production only** and **topic-specific**: its only topic is
`works.oficina.equipo` (Live Activity pushes use
`works.oficina.equipo.push-type.liveactivity` under that topic). Apple
issues topic-specific keys per environment, so a sandbox key would be a
second key. The `.p8` has not been downloaded yet; Apple allows one
download.

---

## 1. The problem

Apple's token-based provider authentication uses one auth key (a `.p8`)
per team, or, as here, per topic and environment. Whoever holds the key can
sign provider tokens and push to every device token of every topic the key
allows, from anywhere, until the key is revoked. Three costs follow from
putting it in an app's environment, which is the alternative Equipo's plan
names:

1. **The key is copied to every instance.** Equipo runs an instance per
   team (`lagged.equipo.oficina.works` and so on). Each copy is one more
   place it can leak from, and the key cannot be rotated without touching
   every instance.
2. **The key is the authority.** Nothing between the instance and Apple
   can pause it, rate it, or narrow its topics.
3. **Flat instances share uid `carlos`** (mail spec §1.3). A compromised
   flat instance on the same box can read a sibling's environment file, and
   so the key.

Mail had the same three costs, and Paul ruled on 2026-11-12 that team
instances must not hold sending credentials. D1 applies that ruling to push.

## 2. The design in one paragraph

**An instance submits one notification on its own control socket, and the
platform sends it.** A new verb on the control socket, `POST /v1/push`,
token-gated by the instance's `CARLOS_ADMIN_TOKEN` exactly as `/v1/mail` is,
takes a device token, topic, push type, priority, optional collapse ID,
expiration and APNs ID, the APNs environment, and a JSON payload of at most
4 KB. The agent checks the shape, the app's pause, and its own in-flight
bounds, stamps the request with the route that owns the socket, and
forwards it to a **box-local pusher**. The pusher admits only the agent's
main process, checks the app's grant (the topic) and the instance's rate,
signs an ES256 provider token with the APNs auth key that only it can read,
and sends over one long-lived HTTP/2 connection to Apple. **Apple's status,
`apns-id`, reason and timestamp come back to the instance unchanged**, so
the instance can tell `410 Unregistered` from `400 BadDeviceToken` and
delete the token.

## 3. Decisions

| # | Decision | Rejected |
|---|---|---|
| 1 | **Submission is a verb on the existing control socket,** mounted by the one composer for both bind sites (`controlMount`, `internal/activator/backend_exec.go:2836`; flat `:2620`, nested and rootfs `prepare.go:285`) under its own condition, `b.Push != nil`, beside `b.Mail` | A per-instance Apple key (Equipo's alternative to D1). A network push gateway with per-app passwords, which puts a credential back in every instance |
| 2 | **A separate unit and uid, `carlos-pusher`, not a second job of `carlos-mailer`.** The mailer parses untrusted RFC 5322 messages (`internal/mailer/encoded.go`, `hygiene.go`); a parser bug there must not reach the APNs key, and an APNs bug must not reach the SES key. Each key is readable by exactly one uid | One "submission" unit holding both keys, which joins the two blast radii for one fewer unit |
| 3 | **The pusher's peer rule is the mailer's:** `SO_PEERCRED` uid `carlos` **and** pid equal to `carlos-edge.service`'s MainPID (`instancectl.EdgeMainPIDPeer`, `internal/instancectl/peer_linux.go:79`), applied inside `Accept` as `internal/mailer/peer.go` does. The socket directory `/run/carlos-pusher` and the key directory `/etc/carlos-pusher` go into every instance template's `InaccessiblePaths`, beside `-/run/carlos-mailer -/etc/carlos-mailer` (eleven today: nine in `internal/host/units`, `claimunit_template.go` and `demo_units/demo.conf`; the test's derived set is authoritative). The rootfs templates drop the line on purpose, as they drop the mailer's: their root is the image, where neither path exists | A uid-only check, which every flat exec child passes (mail round 1, P1-2) |
| 4 | **The pusher holds no AWS credential and reads no bucket.** Its authority is entirely in two operator-armed files (§5): the APNs key, and a grant file naming which `(account, app)` may use which topic. **This is where push departs from mail.** Mail's sender policy (From domains, cap, pause) is tenant-and-console data that changes at runtime, so the mailer reads it from the bucket with its own IAM user. A push topic is a bundle ID owned by the Apple team that holds the key; no tenant can prove it owns one, so the grant is the key holder's decision and belongs with the key. It also leaves the pusher with no IAM user, no tofu change, and no AWS key to arm or rotate | A bucket record of the app's topics, written through a console door, read by the pusher through a `carlos-pusher-<region>` IAM user (mail's shape). It costs an IAM user per region, a second secret per box, and a console door whose authority (who may claim a bundle ID) is the same operator decision anyway. It is the stated upgrade path once grants change often or customer accounts need push (§10) |
| 5 | **No "route on this box" check in the pusher.** Mail's decision 4 bounds a compromised agent by reading instance records: exactly to its own box where a record names one (`FleetBox`), and to its box's region and pool where it does not. Here, with no bucket read (decision 4), the pusher believes the agent's stamp, and the **grant file bounds it instead**: a box is armed only where a granted app runs (runbook), and the grant names `(account, app)` pairs. Apple bounds it a third time: the key is topic-specific, so it cannot push to any other app whatever the pusher does. §6 states the residual | Reading instance records, which needs the AWS credential decision 4 avoids, and narrows the residual only from "the granted apps" to "the granted apps that run here" |
| 6 | **The pause is a console-written per-app record, enforced by the agent.** `carlos push pause --app <a>` and `carlos push resume --app <a>` (operator only, as `carlos email pause` is: `mail_cli.go:135`, parity row `email-pause`) write `apps/<acct>/<app>/push/pause.json` and bump the serial. The agent reads it through its deploy store, caches it, refreshes it on every serial move (as `internal/host/mailswitch.go` does for mail's switch), and answers `429 PAUSED` before the body is forwarded. A pause is the **configured** state: the console records it at once, and it normally reaches each agent within seconds of the serial bump, when the agent can read the store. **Its limits, stated:** an agent whose read of the record fails keeps the last value it read; an agent that has never read it (just started, store unreachable) treats the app as not paused and logs that once per app; and a compromised agent ignores it (§6). A box-wide brake that depends on nothing but the box also exists for the operator: removing the grant file disarms the pusher (runbook) | The pause in the pusher, which would need the bucket read decision 4 avoids. A pause that only an instance can set, which is no brake |
| 7 | **The per-instance rate cap is in the pusher, keyed by the stamped host,** a token bucket of 5 a second with a burst of 50, plus a box-wide bucket of 50 a second per key. The agent also bounds in-flight requests per socket and in total, as mail does (`MaxInFlightPerSocket`, `MaxInFlight`, `internal/mailsubmit/proto.go`). Numbers are package constants for Paul to confirm (§11) | A daily cap with a durable counter (mail §4.1). A push is small and its abuse is a burst, not a daily total; Apple throttles per device on its side (`429 TooManyRequests`) |
| 8 | **Apple's answer is passed through, not interpreted.** When Apple answers, the verb answers `200` with Apple's status, `apns-id`, reason and (for `410`) timestamp in the body, **every status included, Apple's `500` and `503` too**. The platform's own refusals use non-200 statuses with a `code`. The instance never has to tell an Apple `429` from a platform `429` by guessing. One family of Apple answers is the platform's fault, not the instance's, and is mapped instead: `403` with `InvalidProviderToken` or `MissingProviderToken`, `429 TooManyProviderTokenUpdates`, and an `ExpiredProviderToken` that is still the answer after the one re-mint §5 allows (or when the token is too young to re-mint) become `503 APNS_UNAVAILABLE` and an `ALERT` line, because the instance can do nothing about them. Only these, and failures with no answer from Apple (dial, TLS, timeout, reset stream), are `503 APNS_UNAVAILABLE` | Mirroring Apple's status as the verb's status, which makes Apple's `429` and `403` collide with the platform's |
| 9 | **One key per (environment, topic set), selected by the pusher.** The grant file may arm several keys. For a request, the pusher picks the one key whose environment matches the request's and whose topics include the request's bundle ID. None is `403 ENVIRONMENT_NOT_ARMED` (a development request today, since `NS36T57NS4` is production only). Two is a configuration error the pusher refuses to load. **Each key has its own HTTP/2 connections** (round 1, P1-1): Apple binds a connection to the key that first authenticated on it, and refuses a request on it signed by an unrelated key (`UnrelatedKeyIdInToken`) or another team's. So the pusher keeps one transport per key, never per environment alone, and a request only ever travels on its own key's connection | One key per box, which cannot serve a sandbox key beside a production key, or a second app's key. One transport per environment shared by keys (revision 1), which Apple refuses |
| 10 | **`CARLOS_PUSH=submit` follows the bind,** as `CARLOS_MAIL` does (mail decision 11): set when the control socket is bound and the verb is mounted, whatever the pusher's health or the app's grant. It is agent-owned: added to `agentOwnedNames` (`backend_exec.go:2857`) and to `moves.AgentOwnedVars`, which `TestAgentOwnedVarsAreMovesBoxOwned` pins as a pair, so a tenant-supplied copy is stripped | Setting it from the grant, which the agent cannot read (decision 4) |
| 11 | **Device tokens and payloads are never logged,** by the agent or the pusher, nor anything derived from them (no hash, no prefix). Logs carry metadata only: account, app, host, topic, push type, priority, environment, payload size, `apns-id`, Apple's status and reason, and latency. A guard test sends a known token and payload through both processes and searches every captured log line for them | Logging a token hash for debugging, which is still a stable identifier of a person's device |

## 4. The verb

`POST /v1/push` on the instance's control socket (`$CARLOS_CONTROL_SOCKET`),
with `Authorization: Bearer <CARLOS_ADMIN_TOKEN>` and a JSON body.

### 4.1 Request

```json
{
  "device_token": "5b0c1c…e3",
  "topic": "works.oficina.equipo",
  "push_type": "alert",
  "priority": 10,
  "collapse_id": "card-123",
  "expiration": 1763683200,
  "apns_id": "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e",
  "environment": "production",
  "payload": {"aps": {"alert": {"title": "…", "body": "…"}, "badge": 3}}
}
```

| Field | Required | Rule (the agent checks it, and the pusher again) |
|---|---|---|
| `device_token` | yes | Non-empty, even-length hex, at most 1,024 hex characters. **The length cap is the platform's, not Apple's** (round 1, P2-6): Apple says tokens vary in length and providers must not assume a size, so nothing here checks a minimum or an exact length; the cap only keeps the request inside `MaxBody` and is far above any token Apple issues today (32 bytes). A Live Activity push token or push-to-start token is the same shape |
| `topic` | yes | A bundle ID, or `<bundle>.push-type.liveactivity`. It must end in `.push-type.liveactivity` **if and only if** `push_type` is `liveactivity` |
| `push_type` | yes | `alert`, `background` or `liveactivity`. Nothing else (no `voip`, `complication`, `fileprovider`, `location` or `mdm`: each needs its own key or entitlement, and none is asked for) |
| `priority` | yes | `5` or `10`. `background` must be `5` (Apple refuses `10` for it) |
| `collapse_id` | no | At most 64 bytes, Apple's limit |
| `expiration` | no | Unix seconds, `0` or more. Absent sends no `apns-expiration` header (Apple then stores and retries per its default); `0` means deliver once or drop |
| `apns_id` | no | A canonical lowercase UUID. Absent lets Apple assign one, which comes back in the answer |
| `environment` | yes | `production` or `development`. TestFlight and App Store builds use `production`; Xcode debug builds use `development` |
| `payload` | yes | A JSON object, at most **4096 bytes** after `json.Compact`, which is what is sent. It is forwarded byte for byte after compaction, never re-encoded |

The request body is at most 8 KiB (`MaxBody`), which bounds the hex token,
the payload and the JSON around them. Unknown fields are ignored and never
read: nothing in the body names an account, app or host.

### 4.2 Answers

**Apple answered** (decision 8): `200` with

```json
{"status": 200, "apns_id": "0a6f8c1e-…"}
{"status": 410, "apns_id": "0a6f8c1e-…", "reason": "Unregistered", "timestamp": 1763683200000}
{"status": 400, "apns_id": "0a6f8c1e-…", "reason": "BadDeviceToken"}
```

`status` is Apple's HTTP status, `reason` Apple's reason string verbatim,
`timestamp` Apple's (milliseconds, only on `410`). The instance acts on
`status` and `reason`:

| Apple's answer | What the instance does |
|---|---|
| `200` | Delivered to Apple |
| `410` `Unregistered` or `ExpiredToken` | Delete the token. If the token was registered after `timestamp`, keep the newer registration |
| `400` `BadDeviceToken` | Delete the token. (Apple also says this when a development token is sent to production; the device re-registers with the right environment) |
| `400` `DeviceTokenNotForTopic` | Delete the token: it belongs to another app |
| `429` `TooManyRequests` | Too many pushes to this one device. Back off for that token |
| `500`, `503` | Apple's own trouble. Retry later, from the app's queue and not at once: Apple's guidance is to retry these after **15 minutes**, with backoff after that. rastrillo never retries these itself |
| any other `4xx` | Do not retry; it is a bug in the request. Log the reason |

**The platform refused or could not send:** a non-200 status with
`{"code": "<CODE>"}` and, for `429` and `503`, a `Retry-After` in seconds.

| Status | Code | Meaning | Retry |
|---|---|---|---|
| `400` | `BAD_REQUEST` | The body breaks a rule in §4.1 | No |
| `400` | `PAYLOAD_TOO_LARGE` | The compacted payload is over 4096 bytes | No |
| `401` | (plain text) | Missing or wrong bearer, as every control-socket verb | No |
| `403` | `TOPIC_NOT_ALLOWED` | This app has no grant for this topic on this box | No |
| `403` | `ENVIRONMENT_NOT_ARMED` | No key is armed for this environment and topic | No |
| `429` | `PAUSED` | An operator paused this app's push (decision 6). `Retry-After: 300` | After `Retry-After` |
| `429` | `RATE` | This instance is over its rate (decision 7), or over its in-flight bound in the agent. `Retry-After: 1` | After `Retry-After` |
| `503` | `PUSHER_UNAVAILABLE` | The pusher is not armed on this box, not running, or full | Yes, with backoff |
| `503` | `APNS_UNAVAILABLE` | Apple could not be reached, timed out, or refused the platform's provider token (decision 8). `Retry-After: 60` | After `Retry-After` |

Every `429` and `503` carries `Retry-After`; `PUSHER_UNAVAILABLE` carries
`Retry-After: 5`. A client retries no sooner than it says, and only inside
its own deadline.

A `200` is only ever an answer Apple gave; a dial, TLS or stream failure is
never a `200`. When the pusher cannot tell whether Apple received a request
(the stream reset after the request was written), it answers `503
APNS_UNAVAILABLE`, and a retry may deliver twice; `apns_id` and
`collapse_id` let the app make that harmless.

**Not available to** seeds, sidecars, or cmd/tty one-shots, which have no
control socket (mail §4).

### 4.3 Agent to pusher

The agent forwards `POST /v1/send` over `/run/carlos-pusher/pusher.sock`,
one request per dial, as `mailsubmit.SocketForwarder` does, with a 30 s
timeout. The body is the request of §4.1 with `account`, `app` and `host`
added from the socket's route (never from the body). The pusher's answers
are the shapes of §4.2; any other answer, or a dial failure, is `503
PUSHER_UNAVAILABLE` to the instance. The pusher also serves `GET
/v1/health`, which the agent's status tick calls for the box report's
`pusher_armed` (as `mailerArmed`, `internal/host/mailerreport.go:15`).

## 5. The pusher

- **The unit and its user.** `carlos-pusher.service` in
  `internal/host/units`, static user `carlos-pusher` (sysusers, before
  tmpfiles, as `carlos-mailer` is: `internal/host/bootstrap.go:133`),
  `ExecStart=/opt/carlos/carlos pusher serve`. Socket-activated by
  `carlos-pusher.socket` (`ListenStream=/run/carlos-pusher/pusher.sock`,
  `SocketUser=carlos`, `SocketMode=0600`), which `carlos-pusher-arm.path`
  starts once `/etc/carlos-pusher/apns.conf` exists. The arm path is added
  to `enabledUnits` (`bootstrap.go:199`); the socket and service are never
  enabled on their own. Hardening copies `carlos-mailer.service`
  (`ProtectSystem=strict`, `NoNewPrivileges`, the same `UnsetEnvironment`
  list, `SystemCallFilter=@system-service`, `MemoryDenyWriteExecute`), with
  `MemoryMax=128M`.
- **Its network.** `IPAddressDeny=any` with `IPAddressAllow=` Apple's
  published APNs ranges (`17.0.0.0/8`, and the IPv6 ranges Apple lists,
  confirmed against Apple's current documentation in the build), plus
  `localhost` for the resolver stub. So a compromised pusher can reach
  Apple and the box's loopback, and nothing else (round 1, P2-5: loopback
  is an exception, not nothing; services listening on `127.0.0.1` are
  reachable from it as from any local process). IMDS is denied. The build verifies name
  resolution on a real box image under this allow-list; if the image's
  resolver is not on loopback, its address is added and named in the unit's
  comment.
- **Its directories** (tmpfiles, root's, beside the mailer's):
  - `/run/carlos-pusher` `0750 root:carlos`, so the agent can dial and no
    `carlos` process can replace the socket.
  - `/etc/carlos-pusher` `0750 root:carlos-pusher`, which uid `carlos`
    cannot traverse.
- **The key.** `/etc/carlos-pusher/AuthKey_<KEYID>.p8`, the file exactly as
  Apple ships it, `0640 root:carlos-pusher`. A PKCS #8 PEM holding a P-256
  private key; anything else is refused at load. The pusher refuses a key
  or grant file not owned by root, not group `carlos-pusher`, or not mode
  `0640` (as `internal/mailer/keys.go` refuses the mailer's).
- **The grant file.** `/etc/carlos-pusher/apns.conf`, `0640
  root:carlos-pusher`, written by the operator by hand. It is the arming
  file: written **after** the key, because its existence starts the socket.

  ```
  # key <key-id> <team-id> <environment> <topic> [<topic> ...]
  key NS36T57NS4 9U4A84C4WK production works.oficina.equipo
  # grant <account-sqid>/<app> <topic>
  grant <sqid>/equipo works.oficina.equipo
  ```

  A `key` line names a `.p8` in the same directory by its ID. Topics are
  bundle IDs; `<bundle>.push-type.liveactivity` is allowed whenever
  `<bundle>` is. A `grant` line may name only a topic some `key` line
  carries. The file is refused whole (the pusher answers every send `503
  PUSHER_UNAVAILABLE` and fails its health check) on any line it cannot
  read, a key ID with no `.p8`, a team ID that is not ten characters, an
  environment other than `production` or `development`, or two keys
  covering the same (environment, topic). The pusher re-reads both files
  when either changes, with no restart.
- **Delivery and rotation follow the mailer's key** (mail spec §5, runbook
  `docs/mailer-runbook.md` §3 and §5): armed by an operator through an
  interactive Session Manager shell with echo off, never through
  `user_data`, an SSM parameter, the bucket, tofu state, a repository or a
  chat. Rotation needs no overlap: both keys stay valid at Apple until the
  old one is revoked. Create the new key in Apple's portal; on every armed
  box, install its `.p8`, then change the `key` line's ID to it in one
  write; confirm every box reports armed and one push succeeds; then revoke
  the old key in the portal and delete its `.p8`. Apple allows only one
  download of a `.p8`, so the operator keeps one copy outside every
  repository (runbook).
- **The provider token.** An ES256 JWT, header `{"alg":"ES256","kid":<key
  ID>}`, claims `{"iss":<team ID>,"iat":<now>}`, signed with the standard
  library (`crypto/ecdsa`, the signature as JWS `r||s`, 64 bytes). One
  token per key, minted at first use and **re-minted when it is 40 minutes
  old**: inside Apple's hour, and never more often than every 20 minutes.
  On `403 ExpiredProviderToken` it re-mints once, only if the token is at
  least 20 minutes old, and retries the request once; otherwise the answer
  is `503 APNS_UNAVAILABLE` (decision 8). **Minting is serialized per key**
  (round 1, P2-4): concurrent first sends wait for one mint and share it.
  **Token state survives a reload** for a key whose identity (key ID, team
  ID and the `.p8`'s bytes) is unchanged, so a grant-only edit or a
  `SIGHUP` mints nothing and keeps the connection. A key whose identity
  changed gets a new token **and** a new transport, and the old transport's
  connections are closed, so a connection never carries two keys' tokens.
  Apple counts token updates per connection, which this keeps within its
  rule; a pusher restart opens new connections with new tokens, which
  Apple does not count against the old ones.
- **The connection.** Go's `net/http` client with HTTP/2 (`ForceAttemptHTTP2`,
  `http.HTTP2Config` with a ping timeout so a dead connection is noticed),
  **one transport per key** (decision 9), to `https://api.push.apple.com` or
  `https://api.sandbox.push.apple.com` (the key's environment) on port 443,
  TLS 1.2 or later with the system roots. Apple asks providers to keep
  connections open rather than reconnect per push; each transport keeps one
  open and reuses it. Each request carries a 15 s deadline.
- **Headers sent to Apple:** `authorization: bearer <token>`,
  `apns-topic`, `apns-push-type`, `apns-priority`, and, when given,
  `apns-collapse-id`, `apns-expiration` and `apns-id`. The device token is
  the path, `/3/device/<token>`.
- **Policy before sending,** in this order, each with no call to Apple:
  re-validate §4.1's shape; the grant (`(account, app)` granted the bundle
  ID, else `403 TOPIC_NOT_ALLOWED`); the key (decision 9, else `403
  ENVIRONMENT_NOT_ARMED`); the host's token bucket, then the key's box-wide
  bucket (else `429 RATE`); the in-flight bound, 32 (else `503
  PUSHER_UNAVAILABLE`).
- **Logs** (decision 11): one line per send, metadata only, and an `ALERT`
  line (at most one a minute) when the key or grant file fails to load or
  Apple refuses the provider token.

## 6. What this protects, and what it does not

- **No instance holds the key,** on either layout. The key is readable by
  uid `carlos-pusher` alone, and the pusher can reach only Apple and the
  box's loopback (§5).
- **An instance pushes only as its own route,** only to topics its app is
  granted, only within its rate, and not while its app is paused, **as
  long as the agent is sound.** Which component enforces each:
  - the pusher: the grant, the key choice, the per-host rate (keyed by the
    agent's stamp) and the key-wide rate;
  - the agent: the route stamp, the pause, and the in-flight bounds.
- **Residual, stated (as mail §6).** On a box with any flat instance, a
  compromised flat instance can read any instance's admin token on that box
  and submit as that instance. That gives it what the instance has: the
  granted topics, within the rate. It cannot reach the pusher's socket
  (peer rule), the key, or Apple directly.
- **Not closed:** a same-uid flat child that traces the agent process passes
  the peer rule, as for mail and `instancectl`. **A compromised agent** (or
  such a tracing child) can push as any granted `(account, app)` on its
  box, not only those whose routes run there (decision 5), to any device
  token it knows. **It also bypasses the pause** (enforced only in the
  agent, decision 6) **and the per-host rate and attribution** (it can
  stamp any host). What still holds against it: the grants, the key-wide
  rate, and Apple's topic restriction. That is weaker than mail, whose
  mailer re-reads the pause from the bucket; it is the cost of decision 4,
  and the operator's box-local brake (disarming) still works. Apple's topic restriction holds whatever the pusher does:
  with `NS36T57NS4`, the most it can reach is Equipo's devices. Device
  tokens are not secret, but an attacker still needs them; they live in the
  instances' databases.
- **Not attempted:** content checks on the payload. The payload is the
  app's; the platform bounds its size and shape only.

## 7. Migration and rollout

There is nothing to migrate: no instance sends push today (Calls' `cmd/calls`
never read its `CALLS_APNS_*` variables). The order is:

1. **Build** (the plan): the pusher, the verb and agent wiring, the pause
   door and CLI, the box report bit, rastrillo's `push` package, the runbook.
2. **Release and roll** the platform to the box or boxes that host Equipo,
   and restart the console.
3. **Arm** those boxes (Paul, runbook): the `.p8`, then the grant file.
   `carlos push status --app equipo` shows them armed.
4. **Equipo** re-pins rastrillo, uses the `push` package, and deploys. Its
   first push is the switch-on.

There is no per-app switch beyond the grant: an app with no `grant` line is
refused `403 TOPIC_NOT_ALLOWED` and can push nothing.

## 8. Tests and gates

1. **No key reaches an instance.** The pusher's directories are in every
   instance template's `InaccessiblePaths` (a test over all eleven
   templates, as for the mailer's), and no rendered environment holds an
   APNs variable.
2. **Identity from the socket.** A request on host A's socket is stamped A
   whatever its body says (an `account` or `host` field in the body is
   ignored).
3. **The peer rule.** A uid-`carlos` process that is not the agent's main
   pid is refused before a byte is read, under real systemd (as the mailer's
   `server_linux_test.go`).
4. **Shape refusals.** Each rule of §4.1 has a refusing case, in the agent
   and in the pusher, with no call to Apple (fake APNs server).
5. **Grant and key selection.** An ungranted `(account, app)`, a granted app
   with another topic, a `liveactivity` topic without its suffix and the
   reverse, and a development request with only a production key, each
   refuse with no call to Apple. The grant file's refusals (§5) each have a
   case, and a refused file refuses every send.
6. **Rate and pause.** The host bucket and the key bucket each refuse at
   their boundary with `Retry-After`. A paused app is refused by the agent
   before its body is read, and resumes on the next serial move.
7. **Apple's answers.** Against a fake HTTP/2 APNs server: `200` with
   `apns-id`; `410 Unregistered` with its timestamp; `400 BadDeviceToken`;
   `429 TooManyRequests`, `500` and `503` passed through in the envelope;
   `403 ExpiredProviderToken` re-mints once and retries once, and is `503`
   if it comes back or the token is too young; `403 InvalidProviderToken`
   and `TooManyProviderTokenUpdates` become `503 APNS_UNAVAILABLE`; a reset
   stream is `503`, never `200`. With two keys armed, alternating requests
   each travel on their own key's connection (the fake binds a connection
   to the first `kid` it sees and refuses others with
   `UnrelatedKeyIdInToken`), and a reload that changes one key's identity
   closes its old connection and keeps the other's.
8. **The provider token.** It verifies against the key's public half with
   the JWS rules (ES256, `r||s`); it is reused under 40 minutes and
   re-minted after; no path mints twice inside 20 minutes (a fake clock),
   including concurrent first sends, a grant-only reload and repeated
   `SIGHUP`.
9. **Never logged.** A known token and payload pass through the agent and
   the pusher, every captured log line is searched, and neither appears.
10. **Agent-owned variable.** A tenant-supplied `CARLOS_PUSH` is stripped;
    `CARLOS_PUSH=submit` is set when the socket is bound and the verb
    mounted; the `agentOwnedNames` and `AgentOwnedVars` pair is pinned.
11. **The unit.** `IPAddressDeny=any`, the Apple allow-list,
    `User=carlos-pusher`, `ConditionPathExists` on the grant file, and the
    `UnsetEnvironment` list equal to the mailer's, asserted on the unit file.
12. **rastrillo `push`.** It is chosen only on `CARLOS_PUSH=submit`, maps
    every answer of §4.2 to a typed result, retries `503` a bounded number of
    times inside the caller's deadline, never retries `429` hot, and refuses
    at construction when `CARLOS_PUSH=submit` is set without a control
    socket or token.

Every guard above is broken on purpose once during the build, and its test
watched to fail, before it is restored.

## 9. Open: facts to establish in the build

1. **Apple's IPv6 APNs ranges and the box image's resolver,** for §5's
   allow-list. If the allow-list cannot be made to resolve on the image,
   the fallback is mail's `IPAddressDeny` of IMDS only, and the plan says
   so as a gap for Paul rather than shipping it silently.
2. **Which box or boxes host Equipo,** for the runbook's arming list
   (`carlos instances --app equipo`).
3. **One real push** through the armed pusher to Paul's TestFlight build,
   once armed, as the end-to-end check (Equipo's plan, "Gates").

## 10. Out of scope

- A console or CLI door to grant topics (decision 4's upgrade path), and
  push for customer accounts in other AWS or Apple teams.
- VoIP, complication, file provider, location and MDM push types.
- Answering from a notification (Equipo D4), and anything about payload
  content.
- Web Push (browsers). A separate design if an app asks.
- Calls' push. Calls can use this verb once its bundle ID is on a key and
  granted; nothing here is Calls-specific.

## 11. For Paul

**Paul's rulings, 2026-11-20** (given through the coordinating session,
each as recommended):

1. "Grants live in a file the operator writes on the box beside the key (no
   AWS credential for the pusher)." **Decision 4 approved.**
2. "Rate limits approved: 5/s burst 50 per instance, 50/s per key per box."
   **Decision 7's numbers approved.**
3. "Pause is operator-only, as email's." **Decision 6 approved.**
4. "Scoped approval to arm the box(es) hosting Equipo: YES (once built; no
   AWS resource, no cost)." **Arming approved**, within the runbook's scope.
5. "Rule-2 choice: (c) rebuild the connection whenever key, environment or
   app list changes, enforced in one function with a guard test."
   **Option (c) ruled**: a connection pool is keyed by (signing identity,
   environment, topic set) in one function, `connKeyOf`, with
   `TestConnectionFollowsConnKey` as its guard (plan Task 2 and 3).

The items as they were put to him follow.

1. **Decision 4: grants in an operator-armed file on the box,** with no AWS
   credential for the pusher (recommended), or mail's shape: a console door
   and bucket record read through a `carlos-pusher-<region>` IAM user.
2. **Decision 7's numbers:** 5 pushes a second with a burst of 50 per
   instance, and 50 a second per key per box.
3. **Decision 6: pause is operator only,** as email's is. The alternative
   lets an app's own members pause it too.
4. **Arming production** (AGENTS.md, "Production infrastructure needs scoped
   approval"): writing the key and grant file on the box or boxes that host
   Equipo is a production change, scoped in the runbook: no AWS resource is
   created, no cost, cleanup is "Disarming a box".

5. **Stopping rule 2, family "an APNs connection's authentication must match
   every request on it"** (round 1 P1-1, round 2 P1-1). Round 2 found that
   Apple fixes a connection's team-to-topic mapping when the connection is
   opened: if an operator adds a topic to an armed key's line (a new bundle
   ID on the same key), revision 2 keeps the old connection, because the
   key's signing identity did not change, and Apple refuses the new topic on
   it. Choose one:
   - **(a) Refuse the case up front.** A reload that changes an armed key's
     topic set is refused, the pusher keeps the old file, alerts, and the
     runbook says to restart `carlos-pusher.service` after such an edit.
   - **(b) Cut the feature.** No live reload of a key line at all: any change
     to a `key` line takes effect only at the next pusher restart; `grant`
     lines still reload live.
   - **(c) One invariant in one place, with a guard test (recommended,
     Astra's recommendation too).** A connection pool is keyed by its whole
     connection configuration: signing identity, environment and topic set.
     One function builds that key and is the only way to get a transport; a
     change to any part gets a new pool and closes the old one, while the
     JWT state stays with the signing identity. A guard test drives a fake
     APNs server that fixes each connection's topics when it opens and
     refuses others, through every reload kind (grant only, topic added,
     topic removed, key replaced, environment changed).

   Nothing in this family is fixed until you choose.

---

## Appendix A: round 1 (Codex GPT-6-Astra, revision 1 `b26d155b5`)

| Finding | Family | Answer in revision 2 |
|---|---|---|
| P1-1 one transport per environment shared by keys; Apple binds a connection to one key | APNs connection authentication | Decision 9 and §5: one transport per key; a changed key identity gets a new transport and token, old connections closed; plan Task 3 tests alternating keys against a fake that binds a connection to its first `kid` |
| P1-2 the plan grows `agent.go` past its code-health cap and breaks `units_rootfs_test.go` and `dbreads_test.go` | Plan preserves existing gates | Plan only: Tasks 1 and 4 extract the existing mail wiring and armed report out of `agent.go` and `runAgent` first, and update both tests |
| P2-3 Apple `5xx` mapped to `503` against decision 8; rastrillo retried too early | Response provenance and retry timing | Decision 8: every Apple answer, `5xx` included, is a `200` envelope; a terminal `ExpiredProviderToken` is `503`; §4.2: every `429`/`503` has `Retry-After`, honoured by clients; rastrillo never retries Apple `5xx` |
| P2-4 token state across reloads and concurrency | Token lifecycle matches connection lifecycle | §5: minting serialized per key; state kept across reloads for an unchanged key identity; a changed one replaces token and transport; the claim is per connection |
| P2-5 residual understated pause bypass; "Apple only" ignored loopback; mail comparison inexact | Guarantees match the enforcing component | §6 names the enforcing component of each guarantee and what a compromised agent bypasses; §5 names loopback; decision 5 states mail's exact and region-and-pool bounds |
| P2-6 token length 32 to 100 bytes is not Apple's rule | Opaque identifiers | §4.1: non-empty even-length hex, a platform cap of 1,024 hex characters stated as the platform's |
| P2-7 status implied readiness and instant pause | Operator-visible state | Decision 6 states propagation and the read-error limits; the plan's status says "not paused" and "set up", never "ready", and says grants are not shown; copy deck rows changed and back to Luna |
| P2-8 disarm glob expands before `sudo` | Cleanup removes credentials | Plan's operator steps: the exact path, the glob inside `sudo sh -c`, a check that the file is gone, and the session-logging check before pasting |
| P3-9 twelve templates, not eleven | Inventory | Decision 3 says eleven and keeps the derived set authoritative |

**Round 2 (Codex GPT-6-Astra, revision 2 `d6f8ae57e`): NOT READY.**

| Finding | Family | Answer in revision 3 |
|---|---|---|
| P1-1 a topic-set change keeps a connection Apple has mapped to the old topics | APNs connection authentication (**second round**) | **Not fixed: stopping rule 2. §11 item 5 puts (a), (b) or (c) to Paul** |
| P2-2 "minutes, not seconds" dilutes Apple's 15-minute retry guidance for `5xx` | Response provenance and retry timing | §4.2 says 15 minutes |
| P2-3 pause wording promises timely enforcement the agent cannot guarantee | Operator-visible state | Decision 6: configured state, normally seconds when readable, read failures delay it, disarming is the independent brake; the docs copy (PPS-C11) says the same, back to Luna; plan Task 5 adds the two status cases |
| P3-4 §8.1 still said twelve | Inventory | Eleven |
