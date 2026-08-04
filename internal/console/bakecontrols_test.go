package console

// The bake controls (2026-08-04 console bake controls spec §7). Properties
// in the order they'd hurt if lost: OFF cannot happen without owner +
// passkey (and a member probing it gets the byte-identical 404); ON is any
// member's, instantly; fast-track is owner + passkey and lands on the
// pointer; the stable-promote checkbox flips the flag in the same confirmed
// action.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// productionFlag reads the app's flag straight from the bucket, through the
// same verification the adopt path uses. The fixture carries the release
// public key, so there is nothing to derive.
func productionFlag(t *testing.T, fx *consoleFixture, app string) *release.ProductionFlag {
	t.Helper()
	f, err := release.GetProduction(context.Background(), fx.rel, fx.pub, release.OpsAccount, app)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestProductionOnIsAnyMembers(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sam-bake")
	csrf := sessionToken(t, fx, c)

	status, _, _ := postForm(t, c, fx.u("/apps/kass/production"),
		url.Values{"csrf": {csrf}, "production": {"on"}})
	if status != http.StatusSeeOther {
		t.Fatalf("member turning bake ON = %d, want a plain redirect (no step-up)", status)
	}
	if f := productionFlag(t, fx, "kass"); f == nil || !f.Production {
		t.Fatalf("flag = %+v, want production on", f)
	}
}

func TestProductionOffIsOwnerPasskeyGated(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	// Seed on, as any member could.
	if err := release.SetProduction(context.Background(), fx.rel, fx.priv,
		release.OpsAccount, "kass", true, "test"); err != nil {
		t.Fatal(err)
	}

	// Without the passkey the flag does not move.
	status, loc, _ := postForm(t, c, fx.u("/apps/kass/production"),
		url.Values{"csrf": {csrf}, "production": {"off"}})
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("un-stepped-up off = %d -> %q, want a redirect into Keymail", status, loc)
	}
	if f := productionFlag(t, fx, "kass"); f == nil || !f.Production {
		t.Fatal("the flag flipped off with no passkey confirmation")
	}
	// With it, the held action resumes.
	if status, _, body := completeStepUp(t, fx, c, loc); status != http.StatusSeeOther {
		t.Fatalf("resumed off = %d:\n%s", status, body)
	}
	if f := productionFlag(t, fx, "kass"); f == nil || f.Production {
		t.Fatal("the flag did not flip off after confirmation")
	}
}

// A MEMBER probing the off direction meets the byte-identical 404 — before
// any step-up redirect could confirm the account exists.
func TestProductionOffMemberGets404(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sam-bake2")
	csrf := sessionToken(t, fx, c)
	status, _, _ := postForm(t, c, fx.u("/apps/kass/production"),
		url.Values{"csrf": {csrf}, "production": {"off"}})
	if status != http.StatusNotFound {
		t.Fatalf("member turning bake OFF = %d, want 404", status)
	}
}

func TestFastTrackIsOwnerPasskeyGatedAndLands(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	// The fixture's stable already points at v1; waive it as the owner with
	// the full passkey round trip.
	postGated(t, fx, c, fx.u("/apps/kass/fasttrack"),
		url.Values{"csrf": {csrf}, "channel": {"stable"}})
	p := fx.channelVersion(t, "kass", "stable")
	if !p.FastTrack {
		t.Fatalf("pointer = %+v, want fast_track set", p)
	}
	if len(p.Audit) == 0 || !p.Audit[0].FastTrack || p.Audit[0].Actor != "paul@keymail.dev" {
		t.Fatalf("audit[0] = %+v, want the waiver recorded with its actor", p.Audit)
	}
}

// A MEMBER probing fast-track meets the byte-identical 404 — the loud
// instant path past the window is the owner's alone.
func TestFastTrackMemberGets404(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("sam@keymail.dev")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sam-bake3")
	csrf := sessionToken(t, fx, c)
	status, _, _ := postForm(t, c, fx.u("/apps/kass/fasttrack"),
		url.Values{"csrf": {csrf}, "channel": {"stable"}})
	if status != http.StatusNotFound {
		t.Fatalf("member fast-tracking = %d, want 404", status)
	}
	if p := fx.channelVersion(t, "kass", "stable"); p.FastTrack {
		t.Fatal("a member's post waived the bake window")
	}
}

// The stable-promote prompt (spec §7): enable_bake rides the same
// passkey-confirmed promote, and flips the flag on only when it is off.
func TestPromoteEnableBakeFlipsTheFlag(t *testing.T) {
	fx := newConsoleFixture(t)
	shipVersion(t, fx, "kass", "v3")
	seedChannel(t, fx, "kass", "beta", "v3")
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	postGated(t, fx, c, fx.u("/apps/kass/promote"),
		url.Values{"csrf": {csrf}, "channel": {"stable"}, "version": {"v3"}, "enable_bake": {"1"}})
	if p := fx.channelVersion(t, "kass", "stable"); p.Version != "v3" {
		t.Fatalf("stable = %s, want v3", p.Version)
	}
	if f := productionFlag(t, fx, "kass"); f == nil || !f.Production {
		t.Fatalf("flag = %+v after enable_bake promote, want production on", f)
	}
	// The flash tells the truth about both halves of what just happened: the
	// flag went on in this action, so the bake note is now accurate.
	if _, _, body := get(t, c, fx.u("/apps/kass")); !strings.Contains(body, "Supply-chain bake enabled.") ||
		!strings.Contains(body, "Adopts after the bake window") {
		t.Fatalf("enable_bake flash missing its two halves:\n%s", body)
	}
}

// The bake note is a claim about this app, not about the channel: a
// non-production app adopts a held channel immediately (spec §2), so
// promising a window would be a lie.
func TestPromoteBakeNoteFollowsTheFlag(t *testing.T) {
	fx := newConsoleFixture(t)
	shipVersion(t, fx, "kass", "v3")
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	// No flag at all: beta holds, but this app does not bake. (edge first —
	// the ladder promotes a build one rung at a time.)
	seedChannel(t, fx, "kass", "edge", "v3")
	postForm(t, c, fx.u("/apps/kass/promote"),
		url.Values{"csrf": {csrf}, "version": {"v3"}, "channel": {"beta"}})
	if _, _, body := get(t, c, fx.u("/apps/kass")); strings.Contains(body, "Adopts after the bake window") {
		t.Fatalf("a flagless app was promised a bake window:\n%s", body)
	}

	// Flag on: the same rung now says so.
	if err := release.SetProduction(context.Background(), fx.rel, fx.priv,
		release.OpsAccount, "kass", true, "test"); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, fx, "kass", "v4")
	seedChannel(t, fx, "kass", "edge", "v4")
	postForm(t, c, fx.u("/apps/kass/promote"),
		url.Values{"csrf": {csrf}, "version": {"v4"}, "channel": {"beta"}})
	if _, _, body := get(t, c, fx.u("/apps/kass")); !strings.Contains(body, "Adopts after the bake window") {
		t.Fatalf("a production app's held promotion did not mention the window:\n%s", body)
	}
}
