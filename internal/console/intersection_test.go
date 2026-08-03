package console

// The CLI-API x scoped-keys intersection (issue #26, item 3): the console's
// three CLI doors that read or replace an EXISTING channel pointer —
// handleAPIChannels, handleAPIPromote, handleAPIRollback — must all cope with
// a pointer that a scoped key (release-keygen -scope) signed, not just one
// the console's own root key wrote. The console itself never HOLDS a scoped
// key (refuseScopedKey, cmd/console/main.go, pinned in guard_test.go), but
// every pointer it reads was written by whatever key an operator's CI or
// laptop was using at the time, and that is routinely a scoped one.
//
// These tests use release-keygen -scope's own primitives — MintKeyGrant and
// ScopedSigner — directly against the fixture's root key, so a scoped-signed
// pointer can be planted in the bucket without shelling out to the CLI.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// scopedSignerFixture mints a fresh scoped key + grant against fx's root key
// and returns the release.Signer a CLI-side `carlos promote`/`rollback` run
// with CARLOS_RELEASE_KEY/CARLOS_RELEASE_GRANT set to it would use.
func scopedSignerFixture(t *testing.T, fx *consoleFixture, name string, rungs []string) release.Signer {
	t.Helper()
	seed, grantB64, err := release.MintKeyGrant(fx.priv, name, rungs, 24*time.Hour)
	if err != nil {
		t.Fatalf("MintKeyGrant: %v", err)
	}
	key, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatalf("ParseSigningKey: %v", err)
	}
	sg, err := release.ScopedSigner(key, grantB64, fx.pub)
	if err != nil {
		t.Fatalf("ScopedSigner: %v", err)
	}
	return sg
}

// TestAPIChannelsRendersGrantBearingPointer: a channel whose current pointer
// was signed by a scoped key (grant attached) reads back as an ordinary row —
// version, rung, promoted_at — exactly like a root-signed one, with no error.
func TestAPIChannelsRendersGrantBearingPointer(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")

	sg := scopedSignerFixture(t, fx, "ci-builder", []string{release.RungCanary})
	if err := sg.Promote(context.Background(), fx.rel, release.OpsAccount, "titogo", "canary/x", "abc1234"); err != nil {
		t.Fatalf("scoped Promote: %v", err)
	}

	token := cliToken(t, fx, "paul@keymail.dev", "code-channels-grant-row")
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/channels", token)
	if status != http.StatusOK {
		t.Fatalf("channels = %d %v", status, out)
	}
	chans, _ := out["channels"].([]any)
	if len(chans) != 1 {
		t.Fatalf("channels = %v, want exactly the one grant-bearing row", out["channels"])
	}
	row, _ := chans[0].(map[string]any)
	if str(t, row, "channel") != "canary/x" || str(t, row, "version") != "abc1234" || str(t, row, "rung") != "canary" {
		t.Fatalf("grant-bearing row = %v", row)
	}
	if _, present := row["error"]; present {
		t.Fatalf("grant-bearing row = %v, want no error field at all", row)
	}
	if _, err := time.Parse(time.RFC3339, str(t, row, "promoted_at")); err != nil {
		t.Fatalf("grant-bearing row promoted_at = %q, not RFC3339: %v", str(t, row, "promoted_at"), err)
	}
}

// TestAPIPromoteClimbsLadderOverScopedSignedLowerRung: a build sitting on edge
// via a SCOPED-signed pointer must still be recognised as being on edge when
// the console (always signing with its root key) promotes it on to beta —
// VersionRung's scan has to verify the grant chain on the lower rung's
// pointer, not just root-signed ones, or a build a scoped key legitimately
// promoted to edge could never climb any higher.
func TestAPIPromoteClimbsLadderOverScopedSignedLowerRung(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")

	sg := scopedSignerFixture(t, fx, "ci-builder", []string{release.RungEdge})
	if err := sg.Promote(context.Background(), fx.rel, release.OpsAccount, "titogo", "edge", "abc1234"); err != nil {
		t.Fatalf("scoped Promote onto edge: %v", err)
	}

	token := cliToken(t, fx, "paul@keymail.dev", "code-promote-climbs-scoped")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/promote",
		map[string]string{"version": "abc1234", "channel": "beta"}, token)
	if status != http.StatusOK {
		t.Fatalf("promote to beta = %d %v", status, out)
	}
	if str(t, out, "result") != "promoted" || str(t, out, "from") != "edge" || str(t, out, "to") != "beta" {
		t.Fatalf("promote body = %v, want from edge to beta", out)
	}
	cp := fx.channelVersion(t, "titogo", "beta")
	if cp.Version != "abc1234" {
		t.Fatalf("beta channel after promote = %q, want abc1234", cp.Version)
	}
}

// TestAPIRollbackOverScopedSignedPointer: the pointer a rollback REPLACES was
// signed by a scoped key — handleAPIRollback (via release.Channel, then
// release.Rollback) must verify that grant chain to read its History before
// writing the new, root-signed pointer back over it.
func TestAPIRollbackOverScopedSignedPointer(t *testing.T) {
	fx := newConsoleFixture(t)
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "titogo", "abc1234")
	shipVersion(t, fx, "titogo", "def5678")
	// The first promotion is root-signed (an ordinary seedChannel), the
	// SECOND — the pointer currently live, the one rollback must read and
	// replace — is scoped-signed, carrying abc1234 forward into its History.
	seedChannel(t, fx, "titogo", "canary/x", "abc1234")
	sg := scopedSignerFixture(t, fx, "ci-builder", []string{release.RungCanary})
	if err := sg.Promote(context.Background(), fx.rel, release.OpsAccount, "titogo", "canary/x", "def5678"); err != nil {
		t.Fatalf("scoped Promote: %v", err)
	}
	if cp := fx.channelVersion(t, "titogo", "canary/x"); cp.Version != "def5678" {
		t.Fatalf("channel before rollback = %q, want def5678", cp.Version)
	}

	token := cliToken(t, fx, "paul@keymail.dev", "code-rollback-over-scoped")
	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/rollback",
		map[string]string{"channel": "canary/x"}, token)
	if status != http.StatusOK {
		t.Fatalf("rollback = %d %v", status, out)
	}
	if str(t, out, "result") != "rolled back" {
		t.Fatalf("rollback body = %v", out)
	}
	if cp := fx.channelVersion(t, "titogo", "canary/x"); cp.Version != "abc1234" {
		t.Fatalf("channel after rollback = %q, want abc1234 (the scoped-signed pointer's own History[0])", cp.Version)
	}
}
