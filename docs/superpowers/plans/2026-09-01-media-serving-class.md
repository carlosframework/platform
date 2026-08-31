# `kind:media` Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A fourth route kind, `kind:media`, that serves an app's store
bucket through the edge — cached, on its own hostname, public files
openly and private files by signed capability link.

**Architecture:** The provisioner attaches a read-only bucket policy on
one declared prefix of one store, so the edge can `GetObject` there and
nowhere else. A media route carries an ed25519 public key in its record;
the app holds the private half, sealed in `config.json`, and mints
prefix-scoped expiring tokens. The edge verifies the token *before* it
looks in its cache, and the cache key is the object key alone — which is
what lets a private file be cached once and shared by every live link.

**Tech Stack:** Go (stdlib `crypto/ed25519`; `CGO_ENABLED=0` holds — no
new dependency), SQLite (registry columns), AWS S3 + IAM via
`aws-sdk-go-v2` (already vendored in `internal/objstore/aws.go`),
OpenTofu (`infra/`).

**Spec:** `docs/superpowers/specs/2026-09-01-media-serving-class-design.md`
— read it first; every task below argues from a numbered section of it.

## Global Constraints

- **Wire shapes are additive.** Every new record/JSON field is
  `omitempty` with a zero value that reproduces today's behaviour.
  Records written before this change must still parse and still
  materialize a byte-identical route.
- **`store.json`'s `grant` and `provisioned` key names must not move.**
  `release.PurgeApp` parses them with its own local struct and refuses
  the box-side auto-purge when either is present
  (`internal/objstore/objstore.go:54`, mirror test
  `walk_test.go:TestPurgeGuardSeesOurRecord`).
- **`CGO_ENABLED=0`** (`.amadan/ci.d/20-cross@5`). No cgo dependency.
- **Gate before every commit:** `go build ./...`, `go vet ./...`,
  `TMPDIR=/tmp go test ./... -count=1`, `gofmt -l .` clean. Sandbox:
  `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`.
  `TMPDIR=/tmp` is required or three socket tests fail phantomly.
- **CI is the `amadan` remote, not GitHub.** A branch pushed only to
  `origin` has been gated by nothing. Push to `amadan` and read the run.
- **Every change lands through a PR.** No direct commit to `main`.
- **The edge never writes.** Any step that would give the edge a
  non-`GetObject` permission, or the handler a non-`GET`/`HEAD` method,
  is a plan violation, not a judgement call.
- **Hostname is `<app>-media.<sqid>.<apps-domain>`** — one label. Never
  `media.<app>.…`; see spec §3 for why (it mints a cert per app).

---

### Task 1: Verify the IAM assumption — no code

Spec §5 rests on one fact: **for S3 within a single AWS account, a
resource-based (bucket) policy alone authorizes a principal — the
principal does not also need an identity-policy grant.** If it is false,
the design needs the host role widened and that has to be argued
separately, so nothing else in this plan may be built first.

**Files:** none. This task produces a finding, recorded on issue #375.

- [ ] **Step 1: Pick a scratch bucket and the IE edge role**

Use the operator account that holds store buckets. Create
`carlos-media-iamcheck-<date>` and put one object at `media/public/ok.txt`.
Find the IE region host's role ARN from the `region-host` module's
outputs (`infra/`), the same role `region-host/main.tf:76` scopes.

- [ ] **Step 2: Attach a bucket policy naming exactly that role**

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Sid": "CarlosEdgeMediaRead",
    "Effect": "Allow",
    "Principal": {"AWS": "<edge role ARN>"},
    "Action": "s3:GetObject",
    "Resource": "arn:aws:s3:::carlos-media-iamcheck-<date>/media/*"
  }]
}
```

Do **not** touch `region-host/main.tf`. The whole point is that the host
role's own policy stays scoped to its two ARNs.

- [ ] **Step 3: Read the object from the IE box as the host role**

From an SSM session on the IE flagship edge (this is platform-internal
work, so direct AWS access is in scope per AGENTS.md):

```bash
aws s3api get-object --bucket carlos-media-iamcheck-<date> \
  --key media/public/ok.txt /tmp/ok.txt && cat /tmp/ok.txt
```

Expected: the object's bytes. Also confirm the negative — a key *outside*
the granted prefix must fail:

```bash
aws s3api get-object --bucket carlos-media-iamcheck-<date> \
  --key other/secret.txt /tmp/no.txt
```

Expected: `AccessDenied`.

- [ ] **Step 4: Record the finding on #375 and tear the bucket down**

Comment on #375 with both results verbatim. **If the positive check
failed**, stop the plan and reopen spec §5 with Paul — the alternative is
widening the host role, which re-opens what #351 narrowed and is his call,
not the executor's. Then delete the object, the policy and the bucket.

---

### Task 2: `internal/media` — the capability token

Spec §4. A pure package: no I/O, no AWS, no HTTP. It is the security core
of the feature, so it is built test-first and alone.

**Files:**
- Create: `internal/media/token.go`
- Test: `internal/media/token_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  ```go
  func Sign(seed []byte, host, prefix string, exp time.Time) (string, error)
  func Verify(tok, host, path string, pub, prevPub ed25519.PublicKey, now time.Time) (Claim, error)
  type Claim struct { Prefix string; Exp time.Time }
  var ErrMalformed, ErrVersion, ErrExpired, ErrSignature, ErrPrefix error
  ```
  Task 6 (edge handler) and Task 8 (CLI) both call these.

- [ ] **Step 1: Write the failing round-trip test**

```go
package media

import (
	"crypto/ed25519"
	"testing"
	"time"
)

func testKey(t *testing.T) (seed []byte, pub ed25519.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return priv.Seed(), pub
}

func TestSignVerifyRoundTrip(t *testing.T) {
	seed, pub := testKey(t)
	now := time.Unix(1_756_000_000, 0)
	tok, err := Sign(seed, "photos-media.bab.oncarlos.com", "u/42/", now.Add(15*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	claim, err := Verify(tok, "photos-media.bab.oncarlos.com", "u/42/holiday.jpg", pub, nil, now)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if claim.Prefix != "u/42/" {
		t.Fatalf("prefix %q, want u/42/", claim.Prefix)
	}
}
```

- [ ] **Step 2: Run it and watch it fail**

Run: `TMPDIR=/tmp go test ./internal/media/ -run TestSignVerifyRoundTrip -v`
Expected: FAIL — `undefined: Sign`.

- [ ] **Step 3: Write `token.go`**

```go
// Package media implements the capability token that authorizes a private
// fetch on a kind:media route (spec 2026-09-01-media-serving-class-design
// §4). It is deliberately dependency-free and does no I/O: the edge
// verifies with it on every private request, and the CLI signs with it,
// and neither wants anything else in the blast radius.
//
// The token is prefix-scoped, not key-scoped, so one token covers a whole
// directory — which is what lets an HLS manifest and its hundreds of
// segments share one grant instead of falling back to signed cookies.
package media

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is the only token version this build mints or accepts. An
// unknown version is refused rather than guessed at, so a future format
// can land without a window in which old edges misread new tokens.
const Version = "v1"

var (
	ErrMalformed = errors.New("media: malformed token")
	ErrVersion   = errors.New("media: unknown token version")
	ErrExpired   = errors.New("media: token expired")
	ErrSignature = errors.New("media: bad signature")
	ErrPrefix    = errors.New("media: path outside token prefix")
)

// Claim is what a verified token asserts.
type Claim struct {
	Prefix string
	Exp    time.Time
}

var enc = base64.RawURLEncoding

// signedBytes is the exact message both halves sign over. Host is bound in
// even though the key is already per-route: two media routes of the SAME
// app would otherwise be able to replay each other's links, and binding it
// costs one line on each side.
func signedBytes(host, prefix string, exp int64) []byte {
	return []byte(Version + "\n" + host + "\n" + prefix + "\n" + strconv.FormatInt(exp, 10))
}

// Sign mints a token for prefix on host, good until exp. seed is the
// 32-byte ed25519 seed the app receives as CARLOS_MEDIA_KEY.
func Sign(seed []byte, host, prefix string, exp time.Time) (string, error) {
	if len(seed) != ed25519.SeedSize {
		return "", fmt.Errorf("media: seed is %d bytes, want %d", len(seed), ed25519.SeedSize)
	}
	if host == "" {
		return "", errors.New("media: sign: empty host")
	}
	if strings.HasPrefix(prefix, "/") {
		return "", fmt.Errorf("media: sign: prefix %q must not start with /", prefix)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	unix := exp.Unix()
	sig := ed25519.Sign(priv, signedBytes(host, prefix, unix))
	return strings.Join([]string{
		Version,
		enc.EncodeToString([]byte(prefix)),
		strconv.FormatInt(unix, 36),
		enc.EncodeToString(sig),
	}, "."), nil
}

// Verify checks tok authorizes reading path on host at time now. prevPub
// may be nil; when set it is accepted too, which is what makes a key
// rotation overlap rather than break every outstanding link.
//
// ORDER MATTERS and is the design: version, then expiry, then signature,
// then prefix. Nothing here reveals whether the object exists — that is
// the handler's business, and only after this returns nil.
func Verify(tok, host, path string, pub, prevPub ed25519.PublicKey, now time.Time) (Claim, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 4 {
		return Claim{}, ErrMalformed
	}
	if parts[0] != Version {
		return Claim{}, ErrVersion
	}
	prefixRaw, err := enc.DecodeString(parts[1])
	if err != nil {
		return Claim{}, ErrMalformed
	}
	unix, err := strconv.ParseInt(parts[2], 36, 64)
	if err != nil {
		return Claim{}, ErrMalformed
	}
	sig, err := enc.DecodeString(parts[3])
	if err != nil || len(sig) != ed25519.SignatureSize {
		return Claim{}, ErrMalformed
	}
	exp := time.Unix(unix, 0)
	// No forward skew allowance: the fleet is NTP-synced, and a lenient
	// window is only ever a weaker expiry.
	if !now.Before(exp) {
		return Claim{}, ErrExpired
	}
	prefix := string(prefixRaw)
	msg := signedBytes(host, prefix, unix)
	ok := len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, msg, sig)
	if !ok && len(prevPub) == ed25519.PublicKeySize {
		ok = ed25519.Verify(prevPub, msg, sig)
	}
	if !ok {
		return Claim{}, ErrSignature
	}
	if hasTraversal(path) || !strings.HasPrefix(path, prefix) {
		return Claim{}, ErrPrefix
	}
	return Claim{Prefix: prefix, Exp: exp}, nil
}

// hasTraversal reports whether p carries a ".." segment.
//
// This package deliberately does NOT normalize paths — the handler cleans
// once, and two normalizers are one bug. But a prefix check is HasPrefix,
// and "u/42/../u/43/secret.jpg" starts with "u/42/" while naming a file
// outside it, so a caller that forgets to clean would hand out a token
// good for the whole bucket. Refusing the segment outright costs four
// lines and makes the escape impossible rather than merely documented.
func hasTraversal(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
```

**This code was compiled and its tests run before this plan was written**
(`go test`, `go vet`, `gofmt` all clean). `hasTraversal` is there because
the first draft did not have it and the `"prefix is not a path-segment
boundary"` case in step 5 failed: `u/42/../u/43/x.jpg` starts with
`u/42/`, so `HasPrefix` alone hands out a token good for the whole bucket.
Do not remove it in favour of "the handler cleans first" — the handler
does clean first, and this is the second lock.

- [ ] **Step 4: Run the round-trip test to green**

Run: `TMPDIR=/tmp go test ./internal/media/ -run TestSignVerifyRoundTrip -v`
Expected: PASS.

- [ ] **Step 5: Write the refusal table — every way a token must fail**

```go
func TestVerifyRefusals(t *testing.T) {
	seed, pub := testKey(t)
	otherSeed, _ := testKey(t)
	now := time.Unix(1_756_000_000, 0)
	const host = "photos-media.bab.oncarlos.com"
	good, err := Sign(seed, host, "u/42/", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	wrongKey, _ := Sign(otherSeed, host, "u/42/", now.Add(time.Minute))
	expired, _ := Sign(seed, host, "u/42/", now.Add(-time.Second))
	otherHost, _ := Sign(seed, "other-media.bab.oncarlos.com", "u/42/", now.Add(time.Minute))

	for _, tc := range []struct {
		name, tok, path string
		want            error
	}{
		{"wrong key", wrongKey, "u/42/x.jpg", ErrSignature},
		{"expired", expired, "u/42/x.jpg", ErrExpired},
		{"other host's token", otherHost, "u/42/x.jpg", ErrSignature},
		{"path outside prefix", good, "u/43/x.jpg", ErrPrefix},
		{"prefix is not a path-segment boundary", good, "u/42/../u/43/x.jpg", ErrPrefix},
		{"truncated", "v1.dS80Mi8.abc", "u/42/x.jpg", ErrMalformed},
		{"future version", "v2." + strings.SplitN(good, ".", 2)[1], "u/42/x.jpg", ErrVersion},
		{"empty", "", "u/42/x.jpg", ErrMalformed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Verify(tc.tok, host, tc.path, pub, nil, now); !errors.Is(err, tc.want) {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
		})
	}
}

// A tampered signature must never verify, whichever byte moved.
func TestVerifyTamperedSignature(t *testing.T) {
	seed, pub := testKey(t)
	now := time.Unix(1_756_000_000, 0)
	const host = "photos-media.bab.oncarlos.com"
	tok, _ := Sign(seed, host, "u/42/", now.Add(time.Minute))
	parts := strings.Split(tok, ".")
	sig, _ := enc.DecodeString(parts[3])
	for i := range sig {
		flipped := append([]byte(nil), sig...)
		flipped[i] ^= 0x01
		parts[3] = enc.EncodeToString(flipped)
		if _, err := Verify(strings.Join(parts, "."), host, "u/42/x.jpg", pub, nil, now); !errors.Is(err, ErrSignature) {
			t.Fatalf("byte %d flipped: err %v, want ErrSignature", i, err)
		}
	}
}

// A rotation keeps outstanding links working: prevPub is accepted.
func TestVerifyPreviousKey(t *testing.T) {
	oldSeed, oldPub := testKey(t)
	_, newPub := testKey(t)
	now := time.Unix(1_756_000_000, 0)
	const host = "photos-media.bab.oncarlos.com"
	tok, _ := Sign(oldSeed, host, "", now.Add(time.Minute))
	if _, err := Verify(tok, host, "anything.jpg", newPub, oldPub, now); err != nil {
		t.Fatalf("prev key rejected: %v", err)
	}
	if _, err := Verify(tok, host, "anything.jpg", newPub, nil, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("after prev key is dropped: err %v, want ErrSignature", err)
	}
}
```

The `"prefix is not a path-segment boundary"` case is the one that caught
the missing `hasTraversal` check. It must pass **without** the caller
having cleaned the path: `Verify` refuses a `..` segment on its own, and
the handler also cleans (Task 6), so the escape is closed twice.

- [ ] **Step 6: Run and make them pass**

Run: `TMPDIR=/tmp go test ./internal/media/ -v`
Expected: PASS, all four tests. `TestVerifyTamperedSignature` flips every
one of the signature's 64 bytes, so a `Verify` that short-circuits on
length rather than checking the signature will not survive it.

- [ ] **Step 7: Commit**

```bash
git add internal/media/
git commit -m "media: the capability token that authorizes a private fetch"
```

---

### Task 3: The record accepts `kind:media`

Spec §6. `provision.Record` is the app-facing wire shape; `ValidateShape`
is the door.

**Files:**
- Modify: `internal/provision/provision.go` (`ValidKind` ~:337,
  `ValidateShape`, `Record`)
- Test: `internal/provision/provision_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `Record.MediaPrefix`, `Record.MediaPubKey`,
  `Record.MediaPrevPubKey`, `Record.MediaEpoch uint64`;
  `ValidKind("media") == true`. Tasks 4, 5, 7 all read these names.

- [ ] **Step 1: Write the failing rails test**

```go
func TestValidateShapeMedia(t *testing.T) {
	base := Record{Host: "photos-media.bab.oncarlos.com", App: "photos", Kind: "media"}
	if err := ValidateShape(base); err != nil {
		t.Fatalf("plain media record refused: %v", err)
	}
	hib := true
	for _, tc := range []struct {
		name string
		rec  Record
		want string
	}{
		{"addr", Record{Host: base.Host, App: base.App, Kind: "media", Addr: "127.0.0.1:8080"}, "proxies to nothing"},
		{"unit", Record{Host: base.Host, App: base.App, Kind: "media", Unit: "x.service"}, "no process"},
		{"hibernate", Record{Host: base.Host, App: base.App, Kind: "media", Hibernate: &hib}, "nothing to wake"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateShape(tc.rec)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one containing %q", err, tc.want)
			}
		})
	}
}
```

- [ ] **Step 2: Run it and watch it fail**

Run: `TMPDIR=/tmp go test ./internal/provision/ -run TestValidateShapeMedia -v`
Expected: FAIL — `kind "media": want instance, service or static`.

- [ ] **Step 3: Add `"media"` to `ValidKind` and update its message**

In `ValidKind`, add `"media"` to the accepted set. Update the two error
strings in `ValidateShape` that enumerate the vocabulary so they name it:
`want instance, service, static or media (empty means instance)`.

- [ ] **Step 4: Add the media rails beside the static ones**

Immediately after the existing `if rec.KindOrDefault() == "static"` block:

```go
	if rec.KindOrDefault() == "media" {
		if len(rec.AddrsOrDefault()) > 0 {
			return errors.New("kind media with addr: a media route serves objects from a store bucket and proxies to nothing — drop one of the two")
		}
		if rec.Unit != "" {
			return errors.New("kind media with unit: a media route has no process for a unit to own — drop one of the two")
		}
		if rec.Hibernate != nil && *rec.Hibernate {
			return errors.New("kind media with hibernate: a media route has no process to wake, so arming the activator for it would wedge the host — drop hibernate")
		}
		if rec.MediaPrefix != "" && !ValidMediaPrefix(rec.MediaPrefix) {
			return fmt.Errorf("media_prefix %q: want a slash-terminated path prefix of [a-z0-9-_/]", rec.MediaPrefix)
		}
	}
```

- [ ] **Step 5: Add the fields to `Record`**

At the end of the shape-field block, following the `Steering` field's
comment discipline (state the zero value's meaning, state what is inert):

```go
	// --- media fields (2026-09-01, kind:media design §6) ------------------

	// MediaPrefix is the bucket prefix this route serves; "" means
	// DefaultMediaPrefix ("media/"), which is what every record written
	// before this field existed reads as. Under it, <prefix>public/ is
	// served without a token and everything else requires one — the split
	// is a path convention, not converged state, so a mistake in it is
	// visible in the URL rather than hidden in a config that has to reach
	// every edge and stay in step.
	MediaPrefix string `json:"media_prefix,omitempty"`
	// MediaPubKey is the base64 (raw URL) ed25519 public half that verifies
	// capability tokens. EMPTY IS A SAFE STATE, not a broken one: a media
	// route with no key serves its public prefix and 403s every private
	// path, so the route can exist — and its certificate can be minted —
	// before a key is delivered to the app.
	MediaPubKey string `json:"media_pubkey,omitempty"`
	// MediaPrevPubKey is accepted alongside MediaPubKey for one token
	// lifetime after a rotation, so outstanding links keep working.
	MediaPrevPubKey string `json:"media_prev_pubkey,omitempty"`
	// MediaEpoch is the cache generation. It is part of the edge's media
	// cache key, so bumping it invalidates every entry for this route on
	// every edge within one serial bump — which is how a media route is
	// purged, since it has no process and therefore no control socket
	// (design §8). Zero is the starting generation.
	MediaEpoch uint64 `json:"media_epoch,omitempty"`
```

Add `DefaultMediaPrefix = "media/"` and `ValidMediaPrefix` beside
`ValidKind`, with the same closed-vocabulary discipline:

```go
var mediaPrefixRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_/-]{0,62}/$`)

// ValidMediaPrefix pins a media route's bucket prefix. Slash-terminated so
// a prefix can never half-match a sibling ("med" matching "media/"), and
// no dots at all so no spelling of it can walk out of itself.
func ValidMediaPrefix(p string) bool { return mediaPrefixRe.MatchString(p) }

// MediaPrefixOrDefault is the prefix this record's route actually serves.
func (r Record) MediaPrefixOrDefault() string {
	if r.MediaPrefix == "" {
		return DefaultMediaPrefix
	}
	return r.MediaPrefix
}
```

- [ ] **Step 6: Run the package's tests**

Run: `TMPDIR=/tmp go test ./internal/provision/ -count=1`
Expected: PASS, including every pre-existing test — a `ValidKind` change
that broke an existing refusal test would mean the vocabulary widened
somewhere it should not have.

- [ ] **Step 7: Commit**

```bash
git add internal/provision/
git commit -m "provision: kind media, its rails, and the four fields a media route carries"
```

---

### Task 4: The columns reach the route table

Spec §6. **Follow `Steering` end to end** — it is the worked example for
"a new record field becomes a registry column", added by the multi-region
ingress work, and every site it touches is a site these four touch:

| Site | File:line | What to do |
|---|---|---|
| Column doc + field | `internal/registry/registry.go:207-226` | Four fields beside `Steering` |
| Migration | `internal/registry/registry.go:386` | Four `ALTER TABLE` lines |
| Scan | `internal/registry/registry.go:625` | Four scan targets |
| Upsert insert | `internal/registry/registry.go:801` | Four values |
| Upsert preservation | `internal/registry/registry.go:745-751` | See step 3 |
| Mint from record | `internal/provision/reconcile.go:246` | Four assignments |
| Converge owned | `internal/provision/reconcile.go:416-434` | Stamp all four |

**Files:**
- Modify: `internal/registry/registry.go`, `internal/provision/reconcile.go`
- Test: `internal/registry/registry_test.go`,
  `internal/provision/reconcile_test.go`

**Interfaces:**
- Consumes: `provision.Record.Media*` (Task 3).
- Produces: `registry.Route.MediaPrefix/MediaPubKey/MediaPrevPubKey/MediaEpoch`,
  and `(*Registry).SetMediaKeys(host, pub, prev string) error` plus
  `(*Registry).BumpMediaEpoch(host string) (uint64, error)`. Tasks 6 and 7
  consume both.

- [ ] **Step 1: Write the failing round-trip test**

```go
func TestRouteMediaColumnsRoundTrip(t *testing.T) {
	r := openTestRegistry(t) // the package's existing helper
	want := Route{
		Host: "photos-media.bab.oncarlos.com", App: "photos", Account: "bab",
		Kind: "media", MediaPrefix: "media/", MediaPubKey: "AAAA", MediaEpoch: 0,
	}
	if err := r.Upsert(want); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(want.Host)
	if err != nil {
		t.Fatal(err)
	}
	if got.MediaPrefix != "media/" || got.MediaPubKey != "AAAA" {
		t.Fatalf("media columns did not round-trip: %+v", got)
	}
	n, err := r.BumpMediaEpoch(want.Host)
	if err != nil || n != 1 {
		t.Fatalf("BumpMediaEpoch = %d, %v; want 1, nil", n, err)
	}
	got, _ = r.Get(want.Host)
	if got.MediaEpoch != 1 {
		t.Fatalf("epoch %d, want 1", got.MediaEpoch)
	}
}
```

- [ ] **Step 2: Run it, watch it fail, then add the field/migration/scan/insert**

Run: `TMPDIR=/tmp go test ./internal/registry/ -run TestRouteMediaColumnsRoundTrip -v`
Expected: FAIL — `unknown field MediaPrefix`.

Then make the first four table rows above. The migration lines:

```go
		`ALTER TABLE routes ADD COLUMN media_prefix TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN media_pubkey TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN media_prev_pubkey TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE routes ADD COLUMN media_epoch INTEGER NOT NULL DEFAULT 0`,
```

Migration is additive (`ALTER TABLE` on an existing DB, tolerated
duplicate), matching `migrate`'s stated contract at `registry.go:341`.

- [ ] **Step 3: Preserve on Upsert, exactly as `Steering` is**

`registry.go:745-751` documents the trap: a full-row `Upsert` from
`carlos add` carries no media values and would silently blank them on
re-add or re-mint. Carry `existing.MediaPubKey`, `MediaPrevPubKey` and
`MediaEpoch` onto the literal before the call, beside `Addrs`/`Health`/
`Steering`.

**`MediaPrefix` is NOT preserved** — like `Steering`, it is stamped from
the record by `convergeOwned`, so the record stays its one authority.
`MediaEpoch` *is* preserved, because it is a counter the console bumps,
not a value the record expresses; an epoch reset by a re-mint would serve
stale bytes after a purge.

- [ ] **Step 4: Add the two narrow setters**

Beside `SetSteering` (`registry.go:1072`), following its shape — a
`UPDATE ... WHERE host = ?` that touches one column set and nothing else:

```go
// SetMediaKeys repoints a media route's verification keys. Narrow, like
// SetSteering, because a full-row Upsert here would blank whatever the
// caller did not happen to load.
func (r *Registry) SetMediaKeys(host, pub, prev string) error { … }

// BumpMediaEpoch increments the route's cache generation and answers the
// new value. This is the purge door for kind:media (design §8): the edge's
// media cache key includes the epoch, so one increment makes every entry
// for this route unreachable on every edge at the next route sync.
func (r *Registry) BumpMediaEpoch(host string) (uint64, error) { … }
```

Implement `BumpMediaEpoch` as a single
`UPDATE routes SET media_epoch = media_epoch + 1 WHERE host = ?` followed
by a read in the same transaction — never read-then-write, or two
concurrent purges collapse into one.

- [ ] **Step 5: Run to green, then wire the reconciler**

Run: `TMPDIR=/tmp go test ./internal/registry/ -count=1` — PASS.

Then `reconcile.go:246` (`routeFor`): four assignments from the record,
using `rec.MediaPrefixOrDefault()` for the prefix. And `convergeOwned`
(`reconcile.go:416-434`): stamp `MediaPrefix` unconditionally the way
`Steering` is stamped, and add `MediaPubKey`/`MediaPrevPubKey`/
`MediaEpoch` to the *exclusion* list beside `Channel` and `Environment`,
with a comment saying why — the console owns the keys and the counter,
the record does not express them, and a converge that stamped them would
undo every rotation and every purge on the next pass.

- [ ] **Step 6: Test the exclusion, because it is the subtle half**

```go
// A converge pass must not undo a key rotation or a purge: the record
// does not express those, the console owns them.
func TestConvergeOwnedLeavesMediaKeysAndEpoch(t *testing.T) { … }
```

Model it on the existing test that pins the same property for `Channel`.

Run: `TMPDIR=/tmp go test ./internal/provision/ ./internal/registry/ -count=1`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/registry/ internal/provision/
git commit -m "registry: the four media columns, and the two doors that own two of them"
```

---

### Task 5: The grant — `store.json` and the bucket policy

Spec §5. **Task 1 must be green before this starts.**

**Files:**
- Modify: `internal/objstore/objstore.go` (the `media` block),
  `internal/objstore/provisioner.go` (two methods),
  `internal/objstore/aws.go` (the real implementation),
  `internal/objstore/memprovisioner.go` (the fake),
  `internal/objstore/walk.go` (`Deployment`, `Grant`, `Teardown`)
- Test: `internal/objstore/walk_test.go`, `internal/objstore/objstore_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces: `objstore.MediaBlock`, `Record.Media *MediaBlock`,
  `Provisioner.EnsureMediaRead/RevokeMediaRead`,
  `Deployment.EdgeRoleARNs []string`,
  `objstore.GrantMedia(ctx, s, p, d, acct, app, prefix, pubkey, by) (*Record, error)`
  and `objstore.RevokeMedia(ctx, s, p, acct, app) error`. Task 7 calls both.

- [ ] **Step 1: Write the failing PARSER-LIST guard test first**

The one thing that must not break. Extend the existing mirror test rather
than writing a new one:

```go
// The media block is ADDITIVE: release.PurgeApp's local struct must still
// find `grant` and `provisioned` in a record that carries it.
func TestPurgeGuardSeesOurRecordWithMedia(t *testing.T) { … }
```

Copy `TestPurgeGuardSeesOurRecord` (`walk_test.go:1333`) and add a
populated `Media` block to the record it marshals.

- [ ] **Step 2: Add the block to `objstore.Record`**

```go
// MediaBlock is the operator's edge-read grant (kind:media design §5): a
// bucket policy letting the edge role GetObject under one prefix of this
// one bucket. It is additive and independent of Grant/Provisioned, whose
// key names release.PurgeApp parses and which must not move.
type MediaBlock struct {
	Prefix     string    `json:"prefix"`
	PubKey     string    `json:"pubkey,omitempty"`
	PrevPubKey string    `json:"prev_pubkey,omitempty"`
	GrantedAt  time.Time `json:"granted_at"`
	By         string    `json:"by,omitempty"`
	// Roles records the ARNs the policy actually names, so teardown removes
	// exactly what grant attached and an audit does not have to infer the
	// authority from AWS.
	Roles []string `json:"roles,omitempty"`
}
```

and `Media *MediaBlock \`json:"media,omitempty"\`` on `Record`.

- [ ] **Step 3: Add the two Provisioner methods and the fake**

Interface (`provisioner.go:12`), verbatim from spec §5. Then
`MemProvisioner`: record calls in a map keyed by bucket so tests can
assert the exact policy shape, and honour the existing `takeFailure`
hook so the walk's crash-safety can be tested.

- [ ] **Step 4: Implement `awsProvisioner.EnsureMediaRead`**

The one subtle requirement, stated in the interface doc: S3 has **one**
bucket policy document, so this must `GetBucketPolicy`, replace only the
statement whose `Sid` is `CarlosEdgeMediaRead`, and `PutBucketPolicy` the
whole thing back. Blindly putting a fresh document would delete any other
statement on that bucket. `RevokeMediaRead` removes that `Sid` and, if no
statements remain, calls `DeleteBucketPolicy` rather than leaving an empty
document.

```go
const mediaPolicySid = "CarlosEdgeMediaRead"
```

Action is exactly `["s3:GetObject"]`. Resource is exactly
`arn:aws:s3:::<bucket>/<prefix>*`. Nothing else, ever — a media grant that
could write is the failure mode this whole design is shaped to avoid.

- [ ] **Step 5: Wire `GrantMedia` / `RevokeMedia` into the walks**

`GrantMedia` is a read-modify-write on `store.json` with the caller's CAS
etag, exactly as `Grant` (`walk.go:133`) is: refuse if there is no
`Provisioned` block (no bucket yet — the refusal names `carlos store
grant`), refuse if `d.EdgeRoleARNs` is empty (naming the deployment,
because a grant against no roles is a policy that authorizes nobody and
would read as success), call `EnsureMediaRead`, then write the block.
Order is attach-then-record, so a crash leaves an attached policy that the
next idempotent call re-attaches and re-records — the same crash-safety
shape `Grant` already has, and the reason `Roles` is recorded at all.

`RevokeMedia` reverses it, and `Teardown` (`walk.go:390`) calls it before
`EmptyBucket` so a torn-down app is never briefly readable-but-empty.

- [ ] **Step 6: Test the walk, including the refusals**

```go
func TestGrantMediaAttachesAndRecords(t *testing.T)      { … }
func TestGrantMediaRefusesWithoutProvisionedStore(t *testing.T) { … }
func TestGrantMediaRefusesWithNoEdgeRoles(t *testing.T)   { … }
func TestGrantMediaIsIdempotent(t *testing.T)             { … }
func TestTeardownRevokesMediaFirst(t *testing.T)          { … }
```

Run: `TMPDIR=/tmp go test ./internal/objstore/ ./internal/release/ -count=1`
Expected: PASS — `internal/release` included because that is where the
purge guard lives.

- [ ] **Step 7: Add `EdgeRoleARNs` to the deployment's tofu outputs**

`Deployment.EdgeRoleARNs []string` (`walk.go:53`), populated from an
`edge_role_arns` output on the region-host modules and delivered to the
console the way the rest of `Deployment` already is. **Do not modify
`region-host/main.tf`'s policy** — only add an output naming
`aws_iam_role.host.arn`.

- [ ] **Step 8: Commit**

```bash
git add internal/objstore/ infra/
git commit -m "objstore: the edge-read grant — one prefix, one bucket, GetObject only"
```

---

### Task 6: The edge serves it

Spec §7. The largest task, and the one to model closely on
`internal/edge/static.go`.

**Files:**
- Create: `internal/edge/media.go`, `internal/edge/media_test.go`
- Modify: `internal/edge/edge.go` (`:334` neighbourhood, `:503` dispatch,
  `:990` cacheable)

**Interfaces:**
- Consumes: `media.Verify` (Task 2), `registry.Route.Media*` (Task 4),
  `objstore.Get` for bucket/region (Task 5).
- Produces: `(*Edge).mediaHandlerFor(rt registry.Route) http.Handler`,
  `(*Edge).EnableMedia(objectsFor func(bucket, region string) ObjectGetter, cacheBytes int64)`.

- [ ] **Step 1: Exempt `kind:media` from the shared LRU, with a test**

```go
// A media route caches for itself: its keyspace is a tenant's whole
// bucket, and its cache key must exclude the token that authorized the
// request — neither property is available to the shared LRU's key.
func TestSharedCacheSkipsMediaRoutes(t *testing.T) { … }
```

Then at `edge.go:990`:

```go
	cacheable := e.cache != nil && (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		!cachesForItself(up.route.Kind)
```

with

```go
// cachesForItself names the serving classes excluded from the shared
// response cache in BOTH directions. Both are here for the same reason:
// an unbounded per-tenant keyspace in a process-global LRU lets one tenant
// evict every other tenant's entries, and an evicted entry for a
// hibernating route is a wake this cache exists to prevent. Media adds a
// second reason — its cache key must not contain the capability token, and
// this one's does.
func cachesForItself(kind string) bool { return kind == "status" || kind == "media" }
```

Move the long existing comment at `edge.go:974-989` to this helper rather
than duplicating it.

- [ ] **Step 2: Write the handler's authorization tests before the handler**

```go
func TestMediaPublicPrefixNeedsNoToken(t *testing.T)     { … } // 200
func TestMediaPrivateWithoutTokenIsForbidden(t *testing.T){ … } // 403, and the object is never fetched
func TestMediaPrivateWithValidToken(t *testing.T)        { … } // 200
func TestMediaExpiredTokenIsForbidden(t *testing.T)      { … } // 403
func TestMediaWrongPrefixTokenIsForbidden(t *testing.T)  { … } // 403
func TestMediaWriteMethodsRefused(t *testing.T)          { … } // 405 for PUT/POST/DELETE
func TestMediaDirectoryIs404(t *testing.T)               { … } // no listing, no index.html
```

`TestMediaPrivateWithoutTokenIsForbidden` must assert that the fake
`ObjectGetter` **was never called** — a 403 produced after a fetch is a
different, worse bug than a 403 produced before one.

- [ ] **Step 3: Write the two cache tests that are the point of the design**

```go
// Two DIFFERENT valid tokens for the same object are one cache entry: the
// key is the object key, not the URL. This is what makes a popular private
// file cacheable at all, and it is the property the shared LRU cannot have.
func TestMediaCacheKeyExcludesToken(t *testing.T) {
	// fetch the same key with two independently minted tokens,
	// assert the ObjectGetter saw exactly ONE call.
}

// Verification happens BEFORE the cache read, so a warm entry can never be
// served to a request that did not authorize.
func TestMediaCacheHitStillVerifies(t *testing.T) {
	// warm the entry with a valid token, then request with no token,
	// assert 403 and that the warm bytes did not appear in the response.
}
```

These two are the reason `kind:media` exists as a separate class. If
either fails, stop and re-read spec §7 rather than adjusting the test.

- [ ] **Step 4: Write `media.go`**

Model `newMediaHandler` on `newStaticHandler` (`static.go:127`): take the
route, resolve `acct` via `release.RouteAccount(rt)`, resolve bucket and
region from the app's `store.json` once at build time (the route does not
carry them — one authority for where an app's objects live), and hold a
bounded per-route cache. Serve in exactly the order spec §7 lists:
method gate, key resolution, authorize, cache, fetch.

Path cleaning happens here and only here, before `media.Verify` — see
Task 2, step 5. Use `path.Clean("/" + r.URL.Path)` and refuse anything
that does not stay under the prefix after cleaning.

Set `X-Content-Type-Options: nosniff` on every response. Set
`Cache-Control` per spec §7: `public, max-age=…` for a public path;
`private, max-age=min(default, time until claim.Exp)` for a token-fetched
one. A token-fetched object must never get `public`.

- [ ] **Step 5: Range, conditional GET, and the bounded cache**

`ETag` and `Last-Modified` pass through from S3; `If-None-Match` and
`If-Modified-Since` answer `304`; `Range` answers `206`. The cache admits
objects under a per-object ceiling and is bounded by both entry count and
total bytes; anything larger streams through uncached. Key is
`(bucket, objectKey, epoch)` — the epoch from `rt.MediaEpoch`, which is
what makes Task 7's purge work.

- [ ] **Step 6: Dispatch, and the pre-config 404**

At `edge.go:503`, `case t.Kind == "media": proxy = e.mediaHandlerFor(t)`.
`mediaHandlerFor` returns the "media serving not configured" 404 when
`EnableMedia` has not run or the route has no resolvable store — the same
cert-first shape `staticHandlerFor` has, so a media route's certificate
can be minted before the bytes can flow.

Also confirm the version header stays off media: `edge.go:538` excludes
`static` and `status`; add `media` for the same reason (nothing adopts it,
so a row `Version` would describe a build it is not serving).

- [ ] **Step 7: Run the package and commit**

Run: `TMPDIR=/tmp go test ./internal/edge/ -count=1`
Expected: PASS, all of it — this package holds the cache, purge and
compression tests that a wrapper mistake breaks.

```bash
git add internal/edge/
git commit -m "edge: kind:media — verify, then cache by object key, then fetch"
```

---

### Task 7: The console doors

Spec §5, §6, §8.

**Files:**
- Modify: `internal/console/apiinstances.go` (`handleAPIInstanceCreate`
  ~:495), `internal/console/appsettings.go` (`StoreCard`, :100)
- Create: `internal/console/apimedia.go`, `internal/console/apimedia_test.go`

**Interfaces:**
- Consumes: `objstore.GrantMedia/RevokeMedia` (Task 5),
  `registry.SetMediaKeys/BumpMediaEpoch` (Task 4), `provision` fields (Task 3).
- Produces: `POST /a/<sqid>/apps/<app>/media/enable`,
  `POST …/media/rotate-key`, `POST …/media/purge`,
  `DELETE …/media`. Task 8 calls all four.

- [ ] **Step 1: Accept `{"kind":"media"}` on instance create, test first**

```go
func TestInstanceCreateAcceptsMediaKind(t *testing.T)       { … }
func TestInstanceCreateMediaRefusesWithoutStore(t *testing.T){ … } // 409 naming `carlos store grant`
```

The existing hostname rails apply unchanged — one DNS label plus the
app's own manifest domain, a sibling app's apex refused with 409.

- [ ] **Step 2: `POST …/media/enable`**

Mint an ed25519 pair; deliver the seed to the app as `CARLOS_MEDIA_KEY`
through the sealed `config.json` path (the same door that delivers
`*_SECRET_KEY`, `objstore` §7); call `objstore.GrantMedia` with the public
half; mint the route at `<app>-media.<sqid>.<apps-domain>` with
`kind: media`. **The seed is never returned in the response and never
logged** — the console mints it, seals it, and forgets it.

Order matters: seal-and-deliver **before** the grant, so a crash leaves an
app holding a key for a route that does not exist yet (harmless) rather
than a live media route whose app cannot sign (an outage).

- [ ] **Step 3: `POST …/media/rotate-key`**

Mint a new pair, move the current `pubkey` to `prev_pubkey`, deliver the
new seed, and record the rotation time. A second call inside one token
lifetime is refused with a message naming when it may next run — dropping
two generations at once would invalidate every outstanding link.

- [ ] **Step 4: `POST …/media/purge`**

`registry.BumpMediaEpoch`, then bump the route serial so the sync carries
it. Respond with the new epoch. Rate-limit it the way the ship budget
limits `POST /ship` (2/minute + `Retry-After`) — a purge is cheap for the
member and expensive for the fleet, since every entry for the route is
refetched from S3.

- [ ] **Step 5: `DELETE …/media`**

`objstore.RevokeMedia`, delete the route, and leave the bucket and its
objects alone — a media route is a serving class over a store, and
deleting one must never delete the other. Assert that in a test.

- [ ] **Step 6: Surface it on the Settings tab**

`StoreCard` (`appsettings.go:100`) gains the media prefix, the media
hostname, the key's age, and the epoch. Read-only; the verbs are the CLI's.

- [ ] **Step 7: Run and commit**

Run: `TMPDIR=/tmp go test ./internal/console/ -count=1`

```bash
git add internal/console/
git commit -m "console: the four media doors, and the seed the console forgets"
```

---

### Task 8: `carlos media`

Spec §3. Every verb must work for a member with no infra access and no
box commands (AGENTS.md).

**Files:**
- Create: `cli.go`'s `runMedia` and its subcommands (follow `runStore`),
  `media_cli_test.go`

**Interfaces:**
- Consumes: the four console doors (Task 7), `media.Sign` (Task 2).
- Produces: the `carlos media` verb set.

- [ ] **Step 1: `carlos media enable -app <app> [-prefix media/]`**

Calls `…/media/enable` and prints the block from spec §3 — the declared
prefix, the minted host, the grant, the delivery, and the two URL shapes.

- [ ] **Step 2: `carlos media status -app <app>`**

Prefix, host, key age, epoch, grant state. This is the command that
answers "is media on, and is it healthy" without an SSM session.

- [ ] **Step 3: `carlos media sign <path> [-ttl 15m] [-prefix P]`**

Signs locally from `CARLOS_MEDIA_KEY` in the environment (which
`carlos env` puts there). When the variable is absent, refuse with a
message naming it and naming `carlos env` — never by reaching for the
console, which does not hold the seed and must not.

Default `-ttl` is 15m. Default `-prefix` is the path's own directory,
which is the least surprising scope for a single-file link.

- [ ] **Step 4: `carlos media purge -app <app>`, `rotate-key`, `disable`**

Thin calls onto Task 7's doors. `disable` prompts for confirmation naming
the hostname that will stop answering, and states that the bucket and its
objects are untouched.

- [ ] **Step 5: Flag conventions and tests**

Follow `2026-08-19-cli-flag-conventions-design.md`. Tests build their env
through `carlosTestEnv` and set `cmd.Dir` to a scratch dir — the binary
walks cwd ancestors for project defaults otherwise.

Run: `TMPDIR=/tmp go test ./... -count=1`

- [ ] **Step 6: Commit**

```bash
git add cli.go media_cli_test.go
git commit -m "cli: carlos media — enable, status, sign, purge, rotate-key, disable"
```

---

### Task 9: Docs, roll, and live verification

- [ ] **Step 1: Docs, in the same batch as the code**

Per the standing website-feature-sync rule: a docs page for `kind:media`
covering the token format (so an app in any language can implement
signing in twenty lines), the public/private path convention, and the
purge model. Update the route-kinds vocabulary wherever it is enumerated —
grep for `instance | service | static` across `docs/` and the website.

- [ ] **Step 2: Gate, push to `amadan`, read the run, open the PR**

```bash
go build ./... && go vet ./... && TMPDIR=/tmp go test ./... -count=1 && gofmt -l .
git push amadan media
amadan ci status
git push origin media
gh pr create --title "kind:media — serving an app's store through the edge" --body "…"
```

A branch pushed only to `origin` has been gated by nothing.

- [ ] **Step 3: Roll to flagship and run spec §11 verbatim**

Six checks, in order: public object cached on second fetch; private object
with a valid token carrying `Cache-Control: private`; four refusals (no
token, wrong prefix, tampered signature, expired); two different valid
tokens producing one cache entry; purge then miss; a `PUT` answering 405
with nothing written to the bucket.

Verify with the binary you built, against the host you changed — stale
`CARLOS_BIN` binaries and stale DNS have both produced false "verified"
reports here in a single day.

- [ ] **Step 4: Close out**

Tick piece A's task list on #375, leave B and C filed and unscheduled, and
note on the issue that spec §5's IAM finding (Task 1) is what the grant
shape rests on.

---

## Self-review

**Spec coverage.** §1 rulings → Tasks 2/5/7 embody all four. §2 measured
facts → cited in the tasks that touch each. §3 member view → Tasks 7-8;
the one-label hostname is a Global Constraint. §4 token → Task 2. §5 grant
→ Tasks 1 and 5. §6 record → Tasks 3-4, console door in Task 7. §7 handler
→ Task 6. §8 purge → epoch in Tasks 3/4/6, door in Task 7, verb in Task 8.
§9 amendment → already applied to the object-storage spec on this branch.
§10 out of scope → Task 6 step 4 reads no transform params and never
writes. §11 verification → Task 9 step 3.

**Naming consistency.** `MediaPrefix`/`MediaPubKey`/`MediaPrevPubKey`/
`MediaEpoch` are the same four names in `provision.Record` (Task 3),
`registry.Route` (Task 4) and the handler (Task 6). `media.Sign`/`Verify`
are used under those names in Tasks 6 and 8. `EnsureMediaRead`/
`RevokeMediaRead` in Task 5 are called by `GrantMedia`/`RevokeMedia`, which
Task 7 calls.

**Known gap, stated rather than hidden.** Task 6's `ObjectGetter` seam and
Task 5's `EdgeRoleARNs` delivery are named but not written out line by
line; both follow an existing worked example in the same file
(`static.go`'s store seam, `Deployment`'s existing fields). An executor
who cannot find the precedent should ask rather than invent a second
pattern.
