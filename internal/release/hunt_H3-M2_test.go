package release

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// hunt H3-M2 (Opus verifier). A scoped key the operator minted for one
// account's builder ("ci-for-cdf") is used against another account ("dee").
// Grant (grant.go:58) has no account or app, Grant.allows (grant.go:254)
// checks rung and promoted_at only, and verifyPointer (release.go:465) checks
// the payload's account against the KEY's account, which the signer chose.

func TestHunt_H3_M2_ScopedKeyMovesAnotherAccountsChannel(t *testing.T) {
	ctx := context.Background()
	root, rootPub := testKeys(t)
	key, blob := mintGrantFor(t, root, "cdf", "ci-for-cdf", []string{RungCanary, RungEdge}, 30*24*time.Hour)
	sg, err := ScopedSigner(key, blob, rootPub)
	if err != nil {
		t.Fatal(err)
	}
	s := NewDirStore(t.TempDir())
	// The victim account's build, shipped by the victim.
	shipRelease(t, s, "dee", "victim", "v1", adoptPlatform, []byte("dee's build"))

	// The production promote verb (claim_app_writes.go:31), as the CLI runs
	// it with CARLOS_RELEASE_KEY + CARLOS_RELEASE_GRANT.
	_, perr := sg.PromoteOnLadder(ctx, s, "dee", "victim", "edge", "v1", PromoteOptions{Hotfix: true, Actor: "ci-for-cdf"})

	opt := t.TempDir()
	reg := testRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "victim.example.com", Kind: "instance", App: "victim", Channel: "edge", Account: "dee"}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	withCapturedStdout(t, &out, func() {
		if err := Pass(ctx, reg, s, rootPub, opt, func(string) error { return nil },
			BakeDir(t.TempDir()), WithDigestRatchet(NewDigestRatchet(t.TempDir(), nil, false))); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	})
	ptr, cerr := Channel(ctx, s, rootPub, "dee", "victim", "edge")
	live, _ := LiveVersion(opt, "victim.example.com")
	if perr == nil || (cerr == nil && ptr.Version == "v1") || live == "v1" {
		t.Fatalf("H3-M2: grant %q (minted for cdf) moved dee/victim edge: promote err=%v, Channel=%+v err=%v, box live=%q; pass log:\n%s",
			"ci-for-cdf", perr, ptr, cerr, live, out.String())
	}
}

// lapsedFixtureHead puts on the bucket a dee/victim edge pointer to v9,
// stamped at promotedAt and signed by a scoped key under a genuine root
// grant for dee covering edge from minted to expires: a grant the operator
// minted for dee's own builder. The grant names the pointer's account, so
// the only thing that can refuse the pointer is the grant's window (fix
// round 2, Astra P2-3: without the account it fails as ErrGrantUnbound and
// the witness would pass for the wrong reason).
func lapsedFixtureHead(t *testing.T, minted, expires, promotedAt time.Time) (Store, ed25519.PublicKey) {
	t.Helper()
	ctx := context.Background()
	root, rootPub := testKeys(t)
	_, priv, _ := ed25519.GenerateKey(nil)
	g := Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)),
		Account: "dee", Rungs: []string{RungEdge}, Name: "ci-for-dee", MintedAt: minted, ExpiresAt: expires}
	sub := forgeGrantSub(t, root, g)

	s := NewDirStore(t.TempDir())
	shipRelease(t, s, "dee", "victim", "v9", adoptPlatform, []byte("dee's build"))
	p := ChannelPointer{Schema: 1, Account: "dee", App: "victim", Channel: "edge", Version: "v9", PromotedAt: promotedAt}
	payload, _ := json.MarshalIndent(p, "", "  ")
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, _ := json.MarshalIndent(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64))), Grant: sub}, "", "  ")
	if _, err := s.Put(ctx, ChannelKey("dee", "victim", "edge"), wire, ""); err != nil {
		t.Fatal(err)
	}
	return s, rootPub
}

// The control for the lapsed witness below: the same fixture under a grant
// whose window covers today verifies. So when the witness's pointer is
// refused, the grant's lapse is the only difference that can refuse it.
func TestHunt_H3_M2_LapsedFixtureControlVerifies(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	s, rootPub := lapsedFixtureHead(t, now.Add(-time.Hour), now.Add(time.Hour), now.Add(-time.Minute))
	if got, err := Channel(context.Background(), s, rootPub, "dee", "victim", "edge"); err != nil || got.Version != "v9" {
		t.Fatalf("control: a pointer from dee's own builder, inside its grant's window, does not verify: %+v, %v", got, err)
	}
}

// Expiry is not revocation (grant.go, allowsRung): a key whose grant lapsed
// in 2025 still signs, today, a pointer dated inside its old window. SECURE:
// a lapsed key signs nothing that verifies.
func TestHunt_H3_M2_LapsedScopedKeyStillSigns(t *testing.T) {
	// Open: a box cannot tell when a scoped signature was made, since the
	// signer sets promoted_at. The options are a design decision for Paul:
	// docs/superpowers/notes/2026-11-29-scoped-key-expiry.md. Unskip only
	// with a refusal that names the grant's lapse.
	t.Skip("H3-M2 lapsed-grant half open: docs/superpowers/notes/2026-11-29-scoped-key-expiry.md")
	s, rootPub := lapsedFixtureHead(t, // the operator's genuine 2025 grant for dee
		time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 2, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC))
	if got, err := Channel(context.Background(), s, rootPub, "dee", "victim", "edge"); err == nil {
		t.Fatalf("H3-M2: a grant that expired 2025-02-01 signed, today, a pointer for dee/victim edge -> %s that verifies", got.Version)
	} else if errors.Is(err, ErrGrantUnbound) {
		t.Fatalf("refused for naming no account, not for the lapse: %v", err)
	}
}
