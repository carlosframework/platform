package console

// TestAPIChannelsErrorRowHidesGrantDetails pins issue #26 item 4: a channel
// pointer that fails verification because of ITS GRANT (an expired scoped
// key's delegation, in this case) used to leak the grant's label and
// timestamps straight into the per-row "error" field — readable by any
// member's CLI token, whether or not that member could ever have read the
// grant blob itself. handleAPIChannels must answer the same generic
// "pointer failed verification" sentence here as it does for a plain
// corrupted pointer (TestAPIChannelsErrorRow), with the real reason only
// reaching the server's own log.
//
// The grant-bearing pointer here is built BY HAND, one wire-format layer
// below release.Signer/MintKeyGrant: signPointer (release.go) always stamps
// PromotedAt at the moment of signing, and Signer.allows runs the identical
// scope check at that same moment — so a pointer produced through the real
// API can never be born already outside its own grant's window. A grant
// that has since expired relative to an OLDER promoted_at (the realistic
// way this is reached: the grant's own TTL elapsing under a pointer that
// hasn't been touched since) is exactly what this constructs directly, using
// nothing but exported types (release.Grant, release.ChannelPointer) and the
// wire format's own (documented, stable) JSON field names.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// plantExpiredGrantPointer writes a hand-built, grant-bearing channel pointer
// wrapper straight into the fixture's release store: a real scoped key,
// really delegated by fx's root key, whose grant has already expired as of
// the pointer's own promoted_at — the one way (see file doc) to get a
// pointer whose grant.allows() check genuinely fails at read time.
func plantExpiredGrantPointer(t *testing.T, fx *consoleFixture, app, channel, version, grantName string) {
	t.Helper()
	scopedPub, scopedPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	grant := release.Grant{
		Schema:    1,
		Pub:       base64.StdEncoding.EncodeToString(scopedPub),
		Rungs:     []string{release.RungCanary},
		Name:      grantName,
		MintedAt:  now.Add(-2 * time.Hour),
		ExpiresAt: now.Add(-1 * time.Hour), // expired before `now`, below
	}
	grantPayload, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	grantB64 := base64.StdEncoding.EncodeToString(grantPayload)
	grantSig := ed25519.Sign(fx.priv, []byte(grantB64))

	pointer := release.ChannelPointer{
		Schema:     1,
		App:        app,
		Channel:    channel,
		Version:    version,
		PromotedAt: now, // after ExpiresAt: grant.allows() fails right here
	}
	pointerPayload, err := json.Marshal(pointer)
	if err != nil {
		t.Fatal(err)
	}
	pointerB64 := base64.StdEncoding.EncodeToString(pointerPayload)
	pointerSig := ed25519.Sign(scopedPriv, []byte(pointerB64))

	wrapper := map[string]any{
		"payload": pointerB64,
		"sig":     base64.StdEncoding.EncodeToString(pointerSig),
		"grant": map[string]any{
			"payload": grantB64,
			"sig":     base64.StdEncoding.EncodeToString(grantSig),
		},
	}
	raw, err := json.Marshal(wrapper)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), release.ChannelKey(release.OpsAccount, app, channel), raw, ""); err != nil {
		t.Fatal(err)
	}
}

func TestAPIChannelsErrorRowHidesGrantDetails(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")

	const grantName = "topsecret-ci-label"
	plantExpiredGrantPointer(t, fx, "titogo", "canary/x", "abc1234", grantName)

	// Confirms the row error really would have carried the label and the
	// server's own console log gets the detail — verifyPointer's error text
	// is checked directly here (bypassing the HTTP door) so a future refactor
	// of handleAPIChannels can't make this pass for the wrong reason (e.g. if
	// verifyPointer itself stopped mentioning the grant at all).
	var logBuf bytes.Buffer
	origOut, origFlags := log.Writer(), log.Flags()
	log.SetOutput(&logBuf)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(origOut); log.SetFlags(origFlags) })

	if _, err := release.Channel(context.Background(), fx.rel, fx.pub, release.OpsAccount, "titogo", "canary/x"); err == nil {
		t.Fatal("test setup: the hand-built pointer must fail verification (expired grant), got nil error")
	} else if !strings.Contains(err.Error(), grantName) {
		t.Fatalf("test setup: verifyPointer error %q does not mention the grant label %q — this test would not catch a regression", err.Error(), grantName)
	}

	token := cliToken(t, fx, "paul@keymail.dev", "code-channels-hide-grant")
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", token)
	if status != http.StatusOK {
		t.Fatalf("channels = %d %v, want 200 even with a grant-verification failure", status, out)
	}
	chans, _ := out["channels"].([]any)
	if len(chans) != 1 {
		t.Fatalf("channels = %v, want exactly the one row", out["channels"])
	}
	row, _ := chans[0].(map[string]any)
	if str(t, row, "channel") != "canary/x" {
		t.Fatalf("row = %v, want the canary/x row", row)
	}
	const wantGeneric = "pointer failed verification"
	if got := str(t, row, "error"); got != wantGeneric {
		t.Fatalf("row error = %q, want the generic %q", got, wantGeneric)
	}
	if strings.Contains(str(t, row, "error"), grantName) {
		t.Fatalf("row error = %q, leaks the grant label %q", str(t, row, "error"), grantName)
	}
	if !strings.Contains(logBuf.String(), grantName) {
		t.Fatalf("console log = %q, want the detailed (grant-naming) error logged server-side", logBuf.String())
	}
}

// TestAPIPromoteHidesGrantDetailsOnExistingPointer: the same class of leak as
// TestAPIChannelsErrorRowHidesGrantDetails, reached through a different door.
// Promoting a fresh version onto a channel whose CURRENT pointer fails
// verification (an expired grant, here) makes Signer.Promote's own
// re-verification of that existing pointer fail (internal/release/release.go),
// and its wrapped error — same verifyPointer text, same grant label and
// timestamps — used to ride the 409 body straight back to the caller
// unchanged (review round, issue #26 item 4 follow-up: the fix originally
// only covered handleAPIChannels).
func TestAPIPromoteHidesGrantDetailsOnExistingPointer(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")

	const grantName = "topsecret-promote-label"
	// canary/x already holds a pointer (some earlier version) whose grant has
	// expired — the promote below targets the SAME channel with a different,
	// freshly-shipped version, so PromoteOnLadder's write step must read and
	// re-verify this exact pointer before replacing it.
	plantExpiredGrantPointer(t, fx, "titogo", "canary/x", "def5678", grantName)

	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-hide-grant")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "canary/x"}, token)
	if status != http.StatusConflict {
		t.Fatalf("promote over an unverifiable existing pointer = %d %v, want 409", status, out)
	}
	errText := str(t, out, "error")
	if strings.Contains(errText, grantName) {
		t.Fatalf("promote error = %q, leaks the grant label %q", errText, grantName)
	}
	if strings.Contains(errText, "expired") {
		t.Fatalf("promote error = %q, leaks grant expiry detail", errText)
	}
	if errText == "" {
		t.Fatal("promote error is empty, want a generic refusal naming the failure")
	}
}
