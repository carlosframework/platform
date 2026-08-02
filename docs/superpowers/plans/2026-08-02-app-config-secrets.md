# App config and secrets (`carlos env` / `carlos secrets`) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give operators a bucket-backed `carlos env`/`carlos secrets` CLI for per-app runtime config, with secret values sealed client-side, replacing the manually-staged `/etc/carlos/apps/<host>.env`.

**Architecture:** A new `internal/appconfig` package (types, an ECDH-P256/HKDF/AES-GCM seal primitive, CAS-guarded bucket storage on top of `internal/release`'s `Store`, env-file rendering, and an adopt-pass-shaped `Sync`), a new `carlos env`/`carlos secrets` CLI surface in `main`, and one call site wiring `Sync` into the existing root-run `carlos adopt` path.

**Tech Stack:** Go 1.26, `crypto/ecdh` (stdlib), `golang.org/x/crypto/hkdf` (already a direct dependency), `internal/release.Store` (existing CAS bucket abstraction), `internal/registry` (existing route store).

## Global Constraints

- Go 1.26 (per `go.mod`); no new `go.mod` dependencies — `crypto/ecdh` is stdlib since Go 1.20, `golang.org/x/crypto` is already required at v0.52.0.
- Bucket keys are account-scoped: `apps/<acct>/<app>/config.json`, matching `release.AppPrefix` — app names are unique only within an account (spec §3).
- One manifest per app, shared across every channel/route it runs (spec §1) — no per-channel overrides in this pass.
- Secret values are never logged, printed, or round-tripped through the CLI once set — `secrets list` prints key names only (spec §2).
- `CARLOS_SECRETS_KEY` (private, decrypts) must reach every host's `host.env`; `CARLOS_SECRETS_PUBKEY` (public, encrypts) is safe to hold widely (spec §4) — this is the mirror image of `CARLOS_RELEASE_KEY`'s sensitivity split, not the same shape.
- Config sync writes `/etc/carlos/apps/<route.Host>.env` and restarts `carlos-app@<route.Host>.service` — keyed by route **Host**, not by app name, since one app can run several simultaneous routes (spec §5).
- Config sync must run only on the root-privileged `carlos adopt` path (`RunAdopt` in `internal/host/agent.go`, fired by `carlos-adopt.timer`), never the in-process loop inside `carlos agent`/`carlos-edge.service` — that unit runs unprivileged under `ProtectSystem=strict` with `ReadWritePaths=/data /run/carlos` only and cannot write `/etc/carlos/apps` (spec §5, corrected during planning — see `docs/superpowers/specs/2026-08-02-app-config-secrets-design.md`'s commit history for why).
- No per-channel authorization beyond bucket-write IAM (spec §6) — nothing here adds an access-control layer.

---

## Task 1: Manifest types, bucket key, var-name validation

**Files:**
- Create: `internal/appconfig/appconfig.go`
- Test: `internal/appconfig/appconfig_test.go`

**Interfaces:**
- Consumes: nothing new (no dependency on `internal/release` yet — `Key` reproduces `release.AppPrefix`'s shape inline since Task 1 has no reason to import `release` yet; Task 3 will use `release.AppPrefix` directly once it needs the `Store` type anyway).
- Produces: `type Manifest struct{ Schema int; App string; Vars map[string]Var }`, `type Var struct{ Kind, Value, Envelope string }`, `func Key(acct, app string) string`, `func ValidVarName(k string) bool` — every later task in this package builds on these.

- [ ] **Step 1: Write the failing test**

```go
// internal/appconfig/appconfig_test.go
package appconfig

import "testing"

func TestKeyIsAccountScoped(t *testing.T) {
	got := Key("bab", "keymail")
	want := "apps/bab/keymail/config.json"
	if got != want {
		t.Fatalf("Key(bab, keymail) = %q, want %q", got, want)
	}
}

func TestValidVarName(t *testing.T) {
	valid := []string{"LOG_LEVEL", "_FOO", "A", "SES_SECRET_2", "lower_case"}
	invalid := []string{"", "1FOO", "has-hyphen", "has space", "has=equals"}
	for _, k := range valid {
		if !ValidVarName(k) {
			t.Errorf("ValidVarName(%q) = false, want true", k)
		}
	}
	for _, k := range invalid {
		if ValidVarName(k) {
			t.Errorf("ValidVarName(%q) = true, want false", k)
		}
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/appconfig/... -run 'TestKeyIsAccountScoped|TestValidVarName' -v`
Expected: FAIL — `undefined: Key`, `undefined: ValidVarName` (the package doesn't exist yet).

- [ ] **Step 3: Write minimal implementation**

```go
// internal/appconfig/appconfig.go

// Package appconfig is the per-app config/secrets plane: a bucket-backed
// manifest of plain env vars and sealed secrets (internal/release parallel —
// see its doc comment — sharing only the underlying Store), a native
// seal/open primitive, and the host-side render/sync that materializes a
// manifest into the EnvironmentFile carlos-app@.service already reads.
//
// Bucket layout (deployment bucket, account-scoped like every other app key
// internal/release writes):
//
//	apps/<acct>/<app>/config.json   CAS-guarded config manifest
package appconfig

import "regexp"

// Manifest holds every config var and secret an app has set, together so a
// host materializes both with one bucket fetch.
type Manifest struct {
	Schema int            `json:"schema"` // 1
	App    string         `json:"app"`
	Vars   map[string]Var `json:"vars"`
}

// Var is one config var or secret. Kind selects which of Value/Envelope is
// populated: "env" vars are plaintext (Value); "secret" vars are sealed
// client-side before upload (Envelope, base64 — see crypto.go's Seal).
type Var struct {
	Kind     string `json:"kind"`
	Value    string `json:"value,omitempty"`
	Envelope string `json:"envelope,omitempty"`
}

// Key is the bucket key of app's config manifest, account-scoped exactly
// like release.AppPrefix (app names are unique only within an account).
func Key(acct, app string) string {
	return "apps/" + acct + "/" + app + "/config.json"
}

// varNameRe: a leading letter or underscore, then letters/digits/underscore
// — the shape every shell and systemd's EnvironmentFile parser expect a
// variable name to have. Case is not restricted (systemd doesn't care).
var varNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidVarName reports whether k is usable as an env/secret var name.
func ValidVarName(k string) bool { return varNameRe.MatchString(k) }
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/appconfig/... -run 'TestKeyIsAccountScoped|TestValidVarName' -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/appconfig/appconfig.go internal/appconfig/appconfig_test.go
git commit -m "appconfig: manifest types, account-scoped bucket key, var-name validation"
```

---

## Task 2: Crypto primitive — GenerateKey/Parse\*/Seal/Open

**Files:**
- Create: `internal/appconfig/crypto.go`
- Test: `internal/appconfig/crypto_test.go`

**Interfaces:**
- Consumes: nothing from Task 1 (crypto is a standalone primitive; `Manifest`/`Var` don't appear here).
- Produces: `func GenerateKey() (privB64, pubB64 string, err error)`, `func ParsePrivateKey(b64, src string) (*ecdh.PrivateKey, error)`, `func ParsePublicKey(b64, src string) (*ecdh.PublicKey, error)`, `func Seal(pub *ecdh.PublicKey, plaintext []byte) (string, error)`, `func Open(priv *ecdh.PrivateKey, envelopeB64 string) ([]byte, error)` — Task 4 (`RenderEnv`) calls `Open`; the CLI (Tasks 6/7) calls all five.

- [ ] **Step 1: Write the failing test**

```go
// internal/appconfig/crypto_test.go
package appconfig

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"testing"
)

// fixedScalar returns a 32-byte P-256 scalar for deterministic test keys —
// never used outside tests. Byte 0 is pinned to 0x01 to keep it a valid
// scalar well under the P-256 order regardless of the fill byte.
func fixedScalar(b byte) []byte {
	s := make([]byte, 32)
	for i := range s {
		s[i] = b
	}
	s[0] = 0x01
	return s
}

// TestSealOpenGoldenVector pins the wire format (ephPub(65) || nonce(12) ||
// ciphertext, base64) against a fixed ephemeral key and nonce so a future
// change to field order, sizes, or the HKDF info string breaks loudly
// instead of silently producing envelopes older code can't read. The
// expected value was computed by running this exact algorithm once, not
// invented — see the plan's Task 2 for how.
func TestSealOpenGoldenVector(t *testing.T) {
	recipientPriv, err := ecdh.P256().NewPrivateKey(fixedScalar(0x11))
	if err != nil {
		t.Fatalf("recipient key: %v", err)
	}
	ephPriv, err := ecdh.P256().NewPrivateKey(fixedScalar(0x22))
	if err != nil {
		t.Fatalf("ephemeral key: %v", err)
	}
	nonce := make([]byte, 12)
	for i := range nonce {
		nonce[i] = byte(i + 1)
	}
	plaintext := []byte("s3kr1t-value")

	const wantEnvelope = "BKtNPVwwBQiJVQNbG6mW7bJMPFZfpNRwU1bRNeKQcV29Pzvpof1ONhvRxqXEJnk/4+qdPPRg1qWtCl0sgEsTaUgBAgMEBQYHCAkKCwwPFyVKJUipEHkmgC9Wpeogyu3CLH/32CzrKb0y"

	got, err := sealWith(ephPriv, nonce, recipientPriv.PublicKey(), plaintext)
	if err != nil {
		t.Fatalf("sealWith: %v", err)
	}
	if got != wantEnvelope {
		t.Fatalf("envelope drifted from the pinned wire format:\n got:  %s\n want: %s", got, wantEnvelope)
	}
	opened, err := Open(recipientPriv, got)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(opened, plaintext) {
		t.Fatalf("Open = %q, want %q", opened, plaintext)
	}
}

func TestSealOpenRoundTripRandomKeys(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("hello"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	got, err := Open(privKey, envelope)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("Open = %q, want hello", got)
	}
}

func TestOpenRejectsTamperedCiphertext(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("hello"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	raw, err := base64.StdEncoding.DecodeString(envelope)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw[len(raw)-1] ^= 0xFF // flip a ciphertext byte
	tampered := base64.StdEncoding.EncodeToString(raw)
	if _, err := Open(privKey, tampered); err == nil {
		t.Fatal("Open accepted tampered ciphertext, want an error")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/appconfig/... -run 'TestSealOpen|TestOpenRejects' -v`
Expected: FAIL — `undefined: sealWith`, `undefined: Open`, `undefined: GenerateKey`, etc.

- [ ] **Step 3: Write minimal implementation**

```go
// internal/appconfig/crypto.go

// Envelope format and key handling for per-app secrets: ECDH-P256 ephemeral
// -> HKDF-SHA256 -> AES-256-GCM, wire shape ephPub(65) || nonce(12) ||
// ciphertext, base64-encoded for storage in a Manifest Var's Envelope
// field. Mirrors the shape the framework's crypto core plans for its own
// Seal/Open (docs/superpowers/specs/2026-08-01-carlos-framework-design.md
// §6), reimplemented natively here since platform cannot import the
// framework repo (platform is the substrate the framework builds on).
//
// Key sensitivity is the MIRROR IMAGE of CARLOS_RELEASE_KEY's: there, the
// private half stays off every host and only the public half is
// fleet-wide; here, the private half (CARLOS_SECRETS_KEY) must reach every
// host that decrypts, and the public half (CARLOS_SECRETS_PUBKEY) is the
// one safe to hold widely — it can only encrypt, never decrypt.
package appconfig

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"
)

// randReader is a var so tests can inject determinism for golden vectors.
var randReader io.Reader = rand.Reader

// hkdfInfo domain-separates this derivation from any other use of the same
// shared secret, the same convention the framework crypto core's Sign
// context strings use for its own purposes.
const hkdfInfo = "carlos-secrets-v1"

const (
	ephLen   = 65 // uncompressed P-256 point
	nonceLen = 12
)

// GenerateKey mints a fresh P-256 ECDH pair: the base64 private key (the
// operator's secret — must reach every host's host.env as
// CARLOS_SECRETS_KEY) and the base64 public key (CARLOS_SECRETS_PUBKEY,
// safe to hold widely).
func GenerateKey() (privB64, pubB64 string, err error) {
	priv, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(priv.Bytes()),
		base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes()), nil
}

// ParsePrivateKey turns a base64 P-256 scalar — from CARLOS_SECRETS_KEY —
// into the decryption key. src only names the origin in the error.
func ParsePrivateKey(b64, src string) (*ecdh.PrivateKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base64: %w", src, err)
	}
	k, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	return k, nil
}

// ParsePublicKey turns a base64 P-256 point — from CARLOS_SECRETS_PUBKEY —
// into the encryption key.
func ParsePublicKey(b64, src string) (*ecdh.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil {
		return nil, fmt.Errorf("%s: invalid base64: %w", src, err)
	}
	k, err := ecdh.P256().NewPublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	return k, nil
}

// Seal encrypts plaintext for pub with a fresh ephemeral key and nonce.
func Seal(pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	eph, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, nonceLen)
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		return "", err
	}
	return sealWith(eph, nonce, pub, plaintext)
}

// sealWith is Seal with the ephemeral key and nonce supplied — the seam the
// golden-vector test uses for a deterministic envelope.
func sealWith(eph *ecdh.PrivateKey, nonce []byte, pub *ecdh.PublicKey, plaintext []byte) (string, error) {
	shared, err := eph.ECDH(pub)
	if err != nil {
		return "", err
	}
	gcm, err := gcmFor(shared)
	if err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, nil)
	out := make([]byte, 0, ephLen+nonceLen+len(ciphertext))
	out = append(out, eph.PublicKey().Bytes()...)
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return base64.StdEncoding.EncodeToString(out), nil
}

// Open decrypts an envelope Seal produced, using priv.
func Open(priv *ecdh.PrivateKey, envelopeB64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(envelopeB64)
	if err != nil {
		return nil, fmt.Errorf("envelope: invalid base64: %w", err)
	}
	if len(raw) < ephLen+nonceLen {
		return nil, errors.New("envelope: too short")
	}
	ephPub, err := ecdh.P256().NewPublicKey(raw[:ephLen])
	if err != nil {
		return nil, fmt.Errorf("envelope: %w", err)
	}
	nonce := raw[ephLen : ephLen+nonceLen]
	ciphertext := raw[ephLen+nonceLen:]
	shared, err := priv.ECDH(ephPub)
	if err != nil {
		return nil, fmt.Errorf("envelope: %w", err)
	}
	gcm, err := gcmFor(shared)
	if err != nil {
		return nil, err
	}
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("envelope: decryption failed: %w", err)
	}
	return plaintext, nil
}

// gcmFor derives the AES-256-GCM cipher an ECDH shared secret drives.
func gcmFor(shared []byte) (cipher.AEAD, error) {
	r := hkdf.New(sha256.New, shared, nil, []byte(hkdfInfo))
	key := make([]byte, 32)
	if _, err := io.ReadFull(r, key); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/appconfig/... -run 'TestSealOpen|TestOpenRejects' -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/appconfig/crypto.go internal/appconfig/crypto_test.go
git commit -m "appconfig: ECDH-P256/HKDF/AES-GCM seal primitive for secrets"
```

---

## Task 3: CAS-guarded storage — Get/SetEnv/SetSecret/Unset

**Files:**
- Create: `internal/appconfig/store.go`
- Test: `internal/appconfig/store_test.go`

**Interfaces:**
- Consumes: `Manifest`/`Var`/`Key`/`ValidVarName` from Task 1; `release.Store`, `release.ErrCASConflict`, `release.ValidAccount`, `release.ValidApp` from `internal/release` (existing).
- Produces: `func Get(ctx, s release.Store, acct, app string) (*Manifest, error)`, `func SetEnv(ctx, s release.Store, acct, app string, kv map[string]string) error`, `func SetSecret(ctx, s release.Store, acct, app string, sealed map[string]string) error`, `func Unset(ctx, s release.Store, acct, app string, keys []string) error` — Tasks 5, 6, 7 all call these.

- [ ] **Step 1: Write the failing test**

```go
// internal/appconfig/store_test.go
package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestSetEnvThenGet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if v := m.Vars["LOG_LEVEL"]; v.Kind != "env" || v.Value != "debug" {
		t.Fatalf("LOG_LEVEL = %+v, want kind env value debug", v)
	}
}

func TestGetOnMissingManifestReturnsEmpty(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	m, err := Get(context.Background(), s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(m.Vars) != 0 {
		t.Fatalf("Vars = %v, want empty for a never-configured app", m.Vars)
	}
}

func TestUnsetRemovesVar(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := Unset(ctx, s, "bab", "keymail", []string{"LOG_LEVEL"}); err != nil {
		t.Fatalf("Unset: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, ok := m.Vars["LOG_LEVEL"]; ok {
		t.Fatalf("LOG_LEVEL still present after Unset")
	}
}

func TestSetSecretStoresEnvelopeOnly(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetSecret(ctx, s, "bab", "keymail", map[string]string{"SES_SECRET": "opaque-envelope-bytes"}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	v := m.Vars["SES_SECRET"]
	if v.Kind != "secret" || v.Envelope != "opaque-envelope-bytes" || v.Value != "" {
		t.Fatalf("SES_SECRET = %+v, want kind secret, envelope set, value empty", v)
	}
}

func TestSetRejectsInvalidVarName(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	err := SetEnv(context.Background(), s, "bab", "keymail", map[string]string{"has-hyphen": "x"})
	if err == nil {
		t.Fatal("SetEnv accepted an invalid var name, want an error")
	}
}

// TestConcurrentWriteSurfacesCASConflict proves a write against a stale
// read of the manifest is rejected rather than silently clobbering a
// write that landed in between — the same discipline release.Promote
// already uses for channel pointers.
func TestConcurrentWriteSurfacesCASConflict(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"A": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	m, etag, err := getForWrite(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("getForWrite: %v", err)
	}
	// A second operator's write lands first, moving the object on.
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"B": "2"}); err != nil {
		t.Fatalf("SetEnv (racing writer): %v", err)
	}
	// This test's stale etag now loses the race.
	m.Vars["C"] = Var{Kind: "env", Value: "3"}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.Put(ctx, Key("bab", "keymail"), raw, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("Put with stale etag = %v, want ErrCASConflict", err)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/appconfig/... -run 'TestSetEnv|TestGetOnMissing|TestUnset|TestSetSecret|TestSetRejects|TestConcurrentWrite' -v`
Expected: FAIL — `undefined: SetEnv`, `undefined: Get`, `undefined: getForWrite`, etc.

- [ ] **Step 3: Write minimal implementation**

```go
// internal/appconfig/store.go

// CAS-guarded reads and writes of a Manifest, on top of release.Store — the
// same read-modify-write-with-If-Match discipline release.Promote already
// uses for channel pointers, without that function's signing (config
// manifests aren't a fleet trust boundary the way a channel pointer is:
// nothing executes because a manifest says so).
package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

// Get fetches app's config manifest, an empty one (not an error) if it has
// never been configured — a valid state for `list` and for Sync (which
// separately decides whether an empty manifest is worth acting on).
func Get(ctx context.Context, s release.Store, acct, app string) (*Manifest, error) {
	if !release.ValidAccount(acct) {
		return nil, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return nil, fmt.Errorf("config: invalid app %q", app)
	}
	raw, _, err := s.Get(ctx, Key(acct, app))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("config %s: %w", Key(acct, app), err)
	}
	return &m, nil
}

// getForWrite is Get plus the etag a caller needs to write back — a
// not-found manifest reads as empty with etag "" (create-only Put).
func getForWrite(ctx context.Context, s release.Store, acct, app string) (Manifest, string, error) {
	raw, etag, err := s.Get(ctx, Key(acct, app))
	switch {
	case err == nil:
		var m Manifest
		if uerr := json.Unmarshal(raw, &m); uerr != nil {
			return Manifest{}, "", fmt.Errorf("config %s: %w", Key(acct, app), uerr)
		}
		return m, etag, nil
	case errors.Is(err, os.ErrNotExist):
		return Manifest{Schema: 1, App: app, Vars: map[string]Var{}}, "", nil
	default:
		return Manifest{}, "", err
	}
}

// apply reads, applies sets and unsets, and writes back via CAS. A racing
// concurrent write surfaces as release.ErrCASConflict — callers report it
// and let the operator re-run; there is no automatic retry, matching
// release.Promote's own behavior.
func apply(ctx context.Context, s release.Store, acct, app string, sets map[string]Var, unsets []string) error {
	if !release.ValidAccount(acct) {
		return fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return fmt.Errorf("config: invalid app %q", app)
	}
	for k := range sets {
		if !ValidVarName(k) {
			return fmt.Errorf("config: invalid var name %q", k)
		}
	}
	m, etag, err := getForWrite(ctx, s, acct, app)
	if err != nil {
		return err
	}
	if m.Vars == nil {
		m.Vars = map[string]Var{}
	}
	for _, k := range unsets {
		delete(m.Vars, k)
	}
	for k, v := range sets {
		m.Vars[k] = v
	}
	m.Schema, m.App = 1, app
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, Key(acct, app), raw, etag)
	return err
}

// SetEnv writes one or more plaintext config vars.
func SetEnv(ctx context.Context, s release.Store, acct, app string, kv map[string]string) error {
	sets := make(map[string]Var, len(kv))
	for k, v := range kv {
		sets[k] = Var{Kind: "env", Value: v}
	}
	return apply(ctx, s, acct, app, sets, nil)
}

// SetSecret writes one or more secrets. sealed values must already be
// Seal-produced envelopes — this function stores them opaquely and never
// sees plaintext.
func SetSecret(ctx context.Context, s release.Store, acct, app string, sealed map[string]string) error {
	sets := make(map[string]Var, len(sealed))
	for k, v := range sealed {
		sets[k] = Var{Kind: "secret", Envelope: v}
	}
	return apply(ctx, s, acct, app, sets, nil)
}

// Unset removes vars (env or secret) by key. Unsetting a key that isn't set
// is a no-op success, matching heroku config:unset's idempotence.
func Unset(ctx context.Context, s release.Store, acct, app string, keys []string) error {
	return apply(ctx, s, acct, app, nil, keys)
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/appconfig/... -v`
Expected: PASS (all tests from Tasks 1-3)

- [ ] **Step 5: Commit**

```bash
git add internal/appconfig/store.go internal/appconfig/store_test.go
git commit -m "appconfig: CAS-guarded manifest storage (Get/SetEnv/SetSecret/Unset)"
```

---

## Task 4: Render a manifest into an EnvironmentFile

**Files:**
- Create: `internal/appconfig/materialize.go`
- Test: `internal/appconfig/materialize_test.go`

**Interfaces:**
- Consumes: `Manifest`/`Var` from Task 1, `Open` from Task 2.
- Produces: `func RenderEnv(m *Manifest, priv *ecdh.PrivateKey) ([]byte, error)` — Task 5's `Sync` calls this.

- [ ] **Step 1: Write the failing test**

```go
// internal/appconfig/materialize_test.go
package appconfig

import "testing"

func TestRenderEnvMergesPlainAndDecryptedSecrets(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("s3cr3t"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	m := &Manifest{Schema: 1, App: "keymail", Vars: map[string]Var{
		"LOG_LEVEL":  {Kind: "env", Value: "debug"},
		"SES_SECRET": {Kind: "secret", Envelope: envelope},
	}}
	got, err := RenderEnv(m, privKey)
	if err != nil {
		t.Fatalf("RenderEnv: %v", err)
	}
	// Sorted by key, so the diff Sync computes against what's on disk is
	// deterministic — an unrelated key added or removed elsewhere in the
	// map must not reorder every line and force a spurious restart.
	want := "LOG_LEVEL=debug\nSES_SECRET=s3cr3t\n"
	if string(got) != want {
		t.Fatalf("RenderEnv = %q, want %q", got, want)
	}
}

func TestRenderEnvRejectsNewlineInValue(t *testing.T) {
	m := &Manifest{Schema: 1, App: "keymail", Vars: map[string]Var{
		"BAD": {Kind: "env", Value: "line1\nline2"},
	}}
	if _, err := RenderEnv(m, nil); err == nil {
		t.Fatal("RenderEnv accepted a newline in a value, want an error")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/appconfig/... -run TestRenderEnv -v`
Expected: FAIL — `undefined: RenderEnv`

- [ ] **Step 3: Write minimal implementation**

```go
// internal/appconfig/materialize.go

// Rendering a Manifest into the KEY=value lines carlos-app@.service's
// EnvironmentFile directive reads.
package appconfig

import (
	"crypto/ecdh"
	"fmt"
	"sort"
	"strings"
)

// RenderEnv decrypts m's secret entries with priv and renders the whole
// manifest as EnvironmentFile-shaped `KEY=value\n` lines, keys sorted so
// the output is deterministic and diffable against what's already on
// disk. priv may be nil iff m has no "secret" entries (callers that know
// they're only rendering plain env vars, e.g. a future env-only path,
// don't need a key in hand).
func RenderEnv(m *Manifest, priv *ecdh.PrivateKey) ([]byte, error) {
	keys := make([]string, 0, len(m.Vars))
	for k := range m.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		v := m.Vars[k]
		var val string
		switch v.Kind {
		case "env":
			val = v.Value
		case "secret":
			if priv == nil {
				return nil, fmt.Errorf("var %s: secret entry but no decryption key was supplied", k)
			}
			plain, err := Open(priv, v.Envelope)
			if err != nil {
				return nil, fmt.Errorf("decrypt %s: %w", k, err)
			}
			val = string(plain)
		default:
			return nil, fmt.Errorf("var %s: unknown kind %q", k, v.Kind)
		}
		if strings.ContainsAny(val, "\n\x00") {
			return nil, fmt.Errorf("var %s: value contains a newline or NUL, not representable in an EnvironmentFile", k)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, val)
	}
	return []byte(b.String()), nil
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/appconfig/... -v`
Expected: PASS (all tests so far)

- [ ] **Step 5: Commit**

```bash
git add internal/appconfig/materialize.go internal/appconfig/materialize_test.go
git commit -m "appconfig: render a manifest into an EnvironmentFile"
```

---

## Task 5: Sync — the adopt-pass-shaped host convergence sweep

**Files:**
- Create: `internal/appconfig/sync.go`
- Test: `internal/appconfig/sync_test.go`

**Interfaces:**
- Consumes: `Get` from Task 3, `RenderEnv` from Task 4, `release.Store`/`release.RouteAccount` from `internal/release` (existing), `registry.Registry`/`registry.Route` from `internal/registry` (existing).
- Produces: `const DefaultEnvDir = "/etc/carlos/apps"`, `func Sync(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) error` — Task 8 wires this into `RunAdopt`.

- [ ] **Step 1: Write the failing test**

```go
// internal/appconfig/sync_test.go
package appconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func testRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	return reg
}

func TestSyncWritesFileAndRestartsOnChange(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("shh"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := SetSecret(ctx, s, "bab", "keymail", map[string]string{"SES_SECRET": envelope}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "keymail.example.com", Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(envDir, "keymail.example.com.env"))
	if err != nil {
		t.Fatalf("read rendered env: %v", err)
	}
	want := "LOG_LEVEL=debug\nSES_SECRET=shh\n"
	if string(got) != want {
		t.Fatalf("rendered env = %q, want %q", got, want)
	}
	if len(restarted) != 1 || restarted[0] != "keymail.example.com" {
		t.Fatalf("restarted = %v, want exactly [keymail.example.com]", restarted)
	}

	// A second pass with nothing changed must not write or restart again.
	restarted = nil
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync (second pass): %v", err)
	}
	if len(restarted) != 0 {
		t.Fatalf("second pass restarted %v, want none", restarted)
	}
}

func TestSyncSkipsRoutesWithNoConfigEverSet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "bare.example.com", Kind: "instance", App: "bareapp", Account: "bab", Status: "ready",
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	var restarted []string
	restart := func(host string) error { restarted = append(restarted, host); return nil }
	if err := Sync(ctx, reg, s, privKey, envDir, restart); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if _, err := os.Stat(filepath.Join(envDir, "bare.example.com.env")); !os.IsNotExist(err) {
		t.Fatalf("expected no env file for a route with no config ever set, stat err = %v", err)
	}
	if len(restarted) != 0 {
		t.Fatalf("restarted = %v, want none", restarted)
	}
}

func TestSyncMaterializesEveryRouteOfAMultiRouteApp(t *testing.T) {
	// One app, two simultaneous routes (e.g. a stable route and a canary
	// route are two different Hosts) — the shared config must land in
	// both routes' env files, per spec §5's per-route-host materialization.
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()
	priv, _, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	for _, host := range []string{"stable.keymail.example.com", "canary.keymail.example.com"} {
		if err := reg.Upsert(registry.Route{
			Host: host, Kind: "instance", App: "keymail", Account: "bab", Status: "ready",
		}); err != nil {
			t.Fatalf("Upsert %s: %v", host, err)
		}
	}
	if err := Sync(ctx, reg, s, privKey, envDir, func(string) error { return nil }); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	for _, host := range []string{"stable.keymail.example.com", "canary.keymail.example.com"} {
		got, err := os.ReadFile(filepath.Join(envDir, host+".env"))
		if err != nil {
			t.Fatalf("%s: read rendered env: %v", host, err)
		}
		if string(got) != "LOG_LEVEL=debug\n" {
			t.Fatalf("%s: rendered env = %q, want LOG_LEVEL=debug", host, got)
		}
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/appconfig/... -run TestSync -v`
Expected: FAIL — `undefined: Sync`

- [ ] **Step 3: Write minimal implementation**

```go
// internal/appconfig/sync.go

// Sync is the host-side convergence sweep: for every app the box's
// registry runs, fetch its config manifest once and materialize the
// result into every route's EnvironmentFile. Shaped after release.Pass
// (resolve once per group, converge once per route) but with none of that
// function's staging/symlink/bake machinery — config isn't versioned.
package appconfig

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"fmt"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// DefaultEnvDir is where carlos-app@.service's EnvironmentFile directive
// looks for a route's env file in production
// (EnvironmentFile=-/etc/carlos/apps/%i.env, %i = route Host).
const DefaultEnvDir = "/etc/carlos/apps"

// Sync fetches apps/<acct>/<app>/config.json once per distinct
// (Account, App) among reg's routes, then for every route running that
// app renders <envDir>/<route.Host>.env and, if it changed, writes it and
// restarts that route's unit via restart. Die-free by design, like
// release.Pass: a fetch or render failure for one app logs and continues
// rather than aborting the whole sweep.
func Sync(ctx context.Context, reg *registry.Registry, s release.Store, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) error {
	routes, err := reg.List()
	if err != nil {
		return err
	}
	type groupKey struct{ acct, app string }
	manifests := map[groupKey]*Manifest{}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		k := groupKey{release.RouteAccount(rt), rt.App}
		if _, done := manifests[k]; done {
			continue
		}
		m, err := Get(ctx, s, k.acct, k.app)
		if err != nil {
			fmt.Printf("  %s/%s: config fetch failed: %v\n", k.acct, k.app, err)
			manifests[k] = nil
			continue
		}
		manifests[k] = m
	}
	for _, rt := range routes {
		if !syncable(rt) {
			continue
		}
		m := manifests[groupKey{release.RouteAccount(rt), rt.App}]
		if m == nil {
			continue
		}
		syncHost(rt, m, priv, envDir, restart)
	}
	return nil
}

// syncable mirrors release.adoptable: lifecycle-managed instances of a
// known app, excluding platform-minted alias routes (an alias shares its
// canonical route's process and therefore its canonical route's config —
// see release.adoptable's own doc comment for why aliases are excluded
// from adoption the same way).
func syncable(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready")
}

// syncHost converges one route's env file. len(m.Vars)==0 with no existing
// file means the app has never had config set — nothing to converge, and
// writing an empty file would trigger a pointless first restart for every
// app that never touches carlos env/secrets at all.
func syncHost(rt registry.Route, m *Manifest, priv *ecdh.PrivateKey, envDir string, restart func(host string) error) {
	path := filepath.Join(envDir, rt.Host+".env")
	cur, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		fmt.Printf("  %s: read %s: %v\n", rt.Host, path, err)
		return
	}
	if len(m.Vars) == 0 && !existed {
		return
	}
	rendered, err := RenderEnv(m, priv)
	if err != nil {
		fmt.Printf("  %s: render config: %v\n", rt.Host, err)
		return
	}
	if existed && bytes.Equal(cur, rendered) {
		return // up to date — stay quiet on the periodic tick
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, rendered, 0o600); err != nil {
		fmt.Printf("  %s: write %s: %v\n", rt.Host, path, err)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		fmt.Printf("  %s: rename %s: %v\n", rt.Host, path, err)
		return
	}
	if err := restart(rt.Host); err != nil {
		fmt.Printf("  %s: config updated but restart failed: %v\n", rt.Host, err)
		return
	}
	fmt.Printf("  %s: config updated, restarted\n", rt.Host)
}
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/appconfig/... -v`
Expected: PASS (all tests so far)

- [ ] **Step 5: Commit**

```bash
git add internal/appconfig/sync.go internal/appconfig/sync_test.go
git commit -m "appconfig: Sync — adopt-pass-shaped per-route env materialization"
```

---

## Task 6: CLI — `carlos env` (set/unset/list)

**Files:**
- Create: `appconfig_cli.go`
- Modify: `main.go` (add the `env` case and usage line)
- Test: `e2e_test.go` (append `TestEnvCLI`)

**Interfaces:**
- Consumes: `appconfig.SetEnv`/`Unset`/`Get` from Task 3; `openStore()`, `accountFlags(fs)` from `cli.go` (existing, unexported but same package `main`).
- Produces: `func RunEnv(args []string)`, `func parseKV(args []string) (map[string]string, error)` — Task 7 reuses `parseKV`; `main.go`'s switch gains `case "env": RunEnv(args)`.

- [ ] **Step 1: Write the failing test**

```go
// Append to e2e_test.go (package main_test — regexp, release, os/exec,
// path/filepath, strings, context are already imported there).

func TestEnvCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	env := append(os.Environ(), "CARLOS_DEPLOYMENT_DIR="+storeDir)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}

	run("env", "set", "-registry", regPath, "-account", "bab", "-app", "keymail", "LOG_LEVEL=debug", "FEATURE_X=on")
	out := run("env", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	for _, want := range []string{`(?m)^LOG_LEVEL\s+debug$`, `(?m)^FEATURE_X\s+on$`} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Fatalf("env list = %q, want a line matching %s", out, want)
		}
	}

	run("env", "unset", "-registry", regPath, "-account", "bab", "-app", "keymail", "FEATURE_X")
	out = run("env", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	if strings.Contains(out, "FEATURE_X") {
		t.Fatalf("env list = %q, still shows unset FEATURE_X", out)
	}
	if !regexp.MustCompile(`(?m)^LOG_LEVEL\s+debug$`).MatchString(out) {
		t.Fatalf("env list = %q, lost LOG_LEVEL after an unrelated unset", out)
	}

	// The manifest lands at the account-scoped key, matching every other
	// app key internal/release writes.
	store := release.NewDirStore(storeDir)
	if _, _, err := store.Get(context.Background(), "apps/bab/keymail/config.json"); err != nil {
		t.Fatalf("config manifest not at the account-scoped key: %v", err)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test . -run TestEnvCLI -v`
Expected: FAIL to build/run — `carlos env` is not a recognized command (falls into `usage(); os.Exit(2)`, so the CLI test's `run()` helper fatals on the non-zero exit).

- [ ] **Step 3: Write minimal implementation**

```go
// appconfig_cli.go

// The `carlos env` and `carlos secrets` verbs: per-app config, backed by
// internal/appconfig. Dispatch shape mirrors RunAccounts/RunAuth (accounts.go,
// auth.go) — a flat switch on the first arg.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/carlosframework/platform/internal/appconfig"
)

const envUsage = `usage: carlos env <command>

commands:
  set   -app <a> KEY=value [KEY2=value2 ...]   set one or more plain config vars
  unset -app <a> KEY [KEY2 ...]                remove config vars
  list  -app <a>                               list an app's config vars
`

// RunEnv is the `carlos env` verb.
func RunEnv(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, envUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "set":
		runEnvSet(args[1:])
	case "unset":
		runEnvUnset(args[1:])
	case "list":
		runEnvList(args[1:])
	default:
		fmt.Fprint(os.Stderr, envUsage)
		os.Exit(1)
	}
}

// parseKV turns ["KEY=value", "KEY2=value2"] into a map, refusing anything
// without an "=" or with an empty key. Shared by `env set` and `secrets set`.
func parseKV(args []string) (map[string]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("at least one KEY=value pair is required")
	}
	out := map[string]string{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid KEY=value pair %q", a)
		}
		out[k] = v
	}
	return out, nil
}

func runEnvSet(args []string) {
	fs := flag.NewFlagSet("env set", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos env set -app <a> KEY=value [KEY2=value2 ...]")
	}
	kv, err := parseKV(fs.Args())
	if err != nil {
		log.Fatalf("env set: %v", err)
	}
	if err := appconfig.SetEnv(context.Background(), openStore(), acctOf(), *app, kv); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("set %d env var(s) for %s\n", len(kv), *app)
}

func runEnvUnset(args []string) {
	fs := flag.NewFlagSet("env unset", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos env unset -app <a> KEY [KEY2 ...]")
	}
	if err := appconfig.Unset(context.Background(), openStore(), acctOf(), *app, fs.Args()); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("unset %d var(s) for %s\n", fs.NArg(), *app)
}

func runEnvList(args []string) {
	fs := flag.NewFlagSet("env list", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos env list -app <a>")
	}
	m, err := appconfig.Get(context.Background(), openStore(), acctOf(), *app)
	if err != nil {
		log.Fatal(err)
	}
	var keys []string
	for k, v := range m.Vars {
		if v.Kind == "env" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tVALUE")
	for _, k := range keys {
		fmt.Fprintf(w, "%s\t%s\n", k, m.Vars[k].Value)
	}
	w.Flush()
}
```

Wire it into `main.go`: add a case to the switch — no new import needed, `RunEnv` is an unqualified same-package (`main`) call.

```go
// main.go — add this case to the switch in main(), near "accounts":
	case "env":
		RunEnv(args)
```

And extend the `usage()` string (`main.go`), adding a line near the `ship | promote | channels` entry:

```go
  env                         set | unset | list — plain per-app config vars
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test . -run TestEnvCLI -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add appconfig_cli.go main.go e2e_test.go
git commit -m "cli: carlos env set/unset/list"
```

---

## Task 7: CLI — `carlos secrets` (set/unset/list/genkey)

**Files:**
- Modify: `appconfig_cli.go` (append the secrets dispatcher and its run\* functions)
- Modify: `main.go` (add the `secrets` case and usage line)
- Modify: `e2e_test.go` (append `TestSecretsCLI`; add an `internal/appconfig` import)

**Interfaces:**
- Consumes: `appconfig.SetSecret`/`Unset`/`Get`/`GenerateKey`/`Seal`/`ParsePrivateKey`/`ParsePublicKey` from Tasks 2/3; `parseKV`, `accountFlags`, `openStore` from Task 6 / `cli.go`.
- Produces: `func RunSecrets(args []string)`; `main.go`'s switch gains `case "secrets": RunSecrets(args)`.

- [ ] **Step 1: Write the failing test**

```go
// Append to e2e_test.go. Add "github.com/carlosframework/platform/internal/appconfig"
// to the import block (encoding/json, regexp, release, os/exec, strings,
// context are already imported there).

func TestSecretsCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	baseEnv := os.Environ()
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	storeEnv := append(append([]string{}, baseEnv...), "CARLOS_DEPLOYMENT_DIR="+storeDir)

	keys := run(baseEnv, "secrets", "genkey")
	priv := regexp.MustCompile(`(?m)^CARLOS_SECRETS_KEY=(\S+)`).FindStringSubmatch(keys)
	pub := regexp.MustCompile(`(?m)^CARLOS_SECRETS_PUBKEY=(\S+)`).FindStringSubmatch(keys)
	if priv == nil || pub == nil {
		t.Fatalf("secrets genkey printed no key pair:\n%s", keys)
	}

	sealEnv := append(append([]string{}, storeEnv...), "CARLOS_SECRETS_PUBKEY="+pub[1])
	run(sealEnv, "secrets", "set", "-registry", regPath, "-account", "bab", "-app", "keymail", "SES_SECRET=s3kr1t")

	out := run(sealEnv, "secrets", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	if !strings.Contains(out, "SES_SECRET") {
		t.Fatalf("secrets list = %q, want SES_SECRET listed", out)
	}
	if strings.Contains(out, "s3kr1t") {
		t.Fatalf("secrets list = %q, printed a secret value — it must only ever print key names", out)
	}

	// The value stored in the bucket is opaque ciphertext, not the plaintext.
	store := release.NewDirStore(storeDir)
	raw, _, err := store.Get(context.Background(), "apps/bab/keymail/config.json")
	if err != nil {
		t.Fatalf("read config manifest: %v", err)
	}
	if strings.Contains(string(raw), "s3kr1t") {
		t.Fatalf("config.json contains the plaintext secret:\n%s", raw)
	}

	// And it decrypts back to the original plaintext with the private half —
	// the CLI's Seal and the library's Open agree on the wire format.
	var manifest appconfig.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	privKey, err := appconfig.ParsePrivateKey(priv[1], "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	plain, err := appconfig.Open(privKey, manifest.Vars["SES_SECRET"].Envelope)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(plain) != "s3kr1t" {
		t.Fatalf("decrypted secret = %q, want s3kr1t", plain)
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test . -run TestSecretsCLI -v`
Expected: FAIL to build/run — `carlos secrets` is not a recognized command.

- [ ] **Step 3: Write minimal implementation**

Append to `appconfig_cli.go`:

```go
const secretsUsage = `usage: carlos secrets <command>

commands:
  set    -app <a> KEY=value [KEY2=value2 ...]   seal and set one or more secrets
  unset  -app <a> KEY [KEY2 ...]                remove secrets
  list   -app <a>                               list a secret's key names only — never values
  genkey                                        mint a CARLOS_SECRETS_KEY/PUBKEY pair
`

// RunSecrets is the `carlos secrets` verb.
func RunSecrets(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, secretsUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "set":
		runSecretsSet(args[1:])
	case "unset":
		runSecretsUnset(args[1:])
	case "list":
		runSecretsList(args[1:])
	case "genkey":
		runSecretsGenkey(args[1:])
	default:
		fmt.Fprint(os.Stderr, secretsUsage)
		os.Exit(1)
	}
}

// secretsPubKey reads CARLOS_SECRETS_PUBKEY — distinct from cli.go's
// publicKey()/signingKey(), which are the unrelated release signing pair.
func secretsPubKey() *ecdh.PublicKey {
	k, err := appconfig.ParsePublicKey(os.Getenv("CARLOS_SECRETS_PUBKEY"), "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

func runSecretsSet(args []string) {
	fs := flag.NewFlagSet("secrets set", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos secrets set -app <a> KEY=value [KEY2=value2 ...]")
	}
	kv, err := parseKV(fs.Args())
	if err != nil {
		log.Fatalf("secrets set: %v", err)
	}
	pub := secretsPubKey()
	sealed := make(map[string]string, len(kv))
	for k, v := range kv {
		env, err := appconfig.Seal(pub, []byte(v))
		if err != nil {
			log.Fatalf("seal %s: %v", k, err)
		}
		sealed[k] = env
	}
	if err := appconfig.SetSecret(context.Background(), openStore(), acctOf(), *app, sealed); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("set %d secret(s) for %s\n", len(kv), *app)
}

func runSecretsUnset(args []string) {
	fs := flag.NewFlagSet("secrets unset", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos secrets unset -app <a> KEY [KEY2 ...]")
	}
	if err := appconfig.Unset(context.Background(), openStore(), acctOf(), *app, fs.Args()); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("unset %d secret(s) for %s\n", fs.NArg(), *app)
}

func runSecretsList(args []string) {
	fs := flag.NewFlagSet("secrets list", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos secrets list -app <a>")
	}
	m, err := appconfig.Get(context.Background(), openStore(), acctOf(), *app)
	if err != nil {
		log.Fatal(err)
	}
	var keys []string
	for k, v := range m.Vars {
		if v.Kind == "secret" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Println(k)
	}
}

func runSecretsGenkey(args []string) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CARLOS_SECRETS_KEY=%s\nCARLOS_SECRETS_PUBKEY=%s\n", priv, pub)
	fmt.Fprintln(os.Stderr, "store the KEY in your secret manager and in every host's host.env; "+
		"the PUBKEY can be held widely — it only encrypts")
}
```

Add `"crypto/ecdh"` to `appconfig_cli.go`'s import block (needed for `secretsPubKey`'s return type).

Wire it into `main.go`:

```go
// main.go — add this case to the switch, next to "env":
	case "secrets":
		RunSecrets(args)
```

And extend `usage()`:

```go
  secrets                     set | unset | list | genkey — sealed per-app secrets
```

- [ ] **Step 4: Run test to verify it passes**

Run: `go test . -run 'TestEnvCLI|TestSecretsCLI' -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add appconfig_cli.go main.go e2e_test.go
git commit -m "cli: carlos secrets set/unset/list/genkey"
```

---

## Task 8: Wire `appconfig.Sync` into the root `carlos adopt` path

**Files:**
- Modify: `internal/host/agent.go` (`RunAdopt`, and its import block)

**Interfaces:**
- Consumes: `appconfig.Sync`, `appconfig.ParsePrivateKey`, `appconfig.DefaultEnvDir` from Task 5/2; `restartRoute`, `openDeployStore`, `release.Pass` already used by `RunAdopt` (existing).
- Produces: nothing new for later tasks — this is the final integration point.

**Why this task has no new test:** `RunAdopt` (like `adoptLoop`/`statusLoop`/`domainsLoop`) is thin by convention — "everything with behavior lives in" the package function it calls (see `domainsLoop`'s doc comment, `internal/host/agent.go:358`). `appconfig.Sync` is already fully tested in Task 5; this task only wires it in. Verification is `go build ./...` and `go vet ./...` compiling clean, plus the manual smoke check in Step 3.

- [ ] **Step 1: Manually verify the current behavior (no automated test to write first — see above)**

Run: `go test ./internal/host/... -v` to confirm the existing suite is green before touching `RunAdopt`.

- [ ] **Step 2: Make the change**

```go
// internal/host/agent.go — add to the import block:
	"github.com/carlosframework/platform/internal/appconfig"
```

```go
// internal/host/agent.go — replace RunAdopt's body:

// RunAdopt is the `carlos adopt` verb: one immediate adoption pass — the
// carlos-adopt.timer unit's ExecStart, and an operator's "converge now".
// Runs as root (see carlos-adopt.service): this is the ONLY place config
// sync may run, because it writes /etc/carlos/apps and restarts units —
// the same filesystem-write shape release staging needs root for, and
// exactly what the sandboxed carlos-edge.service's in-process adopt loop
// (ProtectSystem=strict, ReadWritePaths=/data /run/carlos only) cannot do.
func RunAdopt(args []string) {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	regPath := fs.String("registry", filepath.Join(dataDir(), "registry.db"), "registry database")
	_ = fs.Parse(args)
	reg, err := registry.Open(*regPath)
	if err != nil {
		log.Fatalf("adopt: open registry %s: %v", *regPath, err)
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Fatalf("adopt: %v", err)
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatalf("adopt: %v", err)
	}
	if err := release.Pass(ctx, reg, store, pub, release.OptDir(), restartRoute); err != nil {
		log.Fatalf("adopt: %v", err)
	}

	// Config sync is optional — inert until CARLOS_SECRETS_KEY is set, the
	// same convention every other optional loop in this package follows.
	if raw := os.Getenv("CARLOS_SECRETS_KEY"); raw != "" {
		secretsPriv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
		if err != nil {
			log.Printf("adopt: config sync disabled: %v", err)
		} else if err := appconfig.Sync(ctx, reg, store, secretsPriv, appconfig.DefaultEnvDir, restartRoute); err != nil {
			log.Printf("adopt: config sync: %v", err)
		}
	}
}
```

- [ ] **Step 3: Verify it compiles and the existing suite still passes**

Run: `go build ./... && go vet ./... && go test ./internal/host/... -v`
Expected: builds clean, `go vet` clean, all `internal/host` tests still PASS (`RunAdopt` has no dedicated test today, per the "untested by convention" note above — this step just proves the change didn't break anything that IS tested, e.g. `TestPassRepointsAwakeAndHibernating`-style coverage that lives in `internal/release`).

- [ ] **Step 4: Commit**

```bash
git add internal/host/agent.go
git commit -m "host: wire appconfig.Sync into the root carlos adopt path"
```

---

## Final full-suite check

- [ ] Run the complete suite once every task above is done: `go build ./... && go vet ./... && go test ./... -v`
- [ ] Confirm `carlos env`/`carlos secrets` both appear in `carlos` with no arguments (the `usage()` output).
