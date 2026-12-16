package console

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestLabelRepeatsVersion(t *testing.T) {
	for _, c := range []struct {
		label, version string
		want           bool
	}{
		{"commit dc6cbf47", "dc6cbf47-jit", true},
		{"Commit dc6cbf47", "dc6cbf47-jit", true},
		{"commit DC6CBF47", "dc6cbf47-jit", false}, // no case folding
		{"dc6cbf47", "dc6cbf47", true},
		{"v1", "v1", true},
		{"", "v1", false},
		{"commit", "v1", false},
		{"v", "v1", false},          // too short to be a hash
		{"fix", "fix-login", false}, // too short to be a hash
		{"Faster checkout page", "3e1a9c02-jit", false},
		{"commit 3e1a9c02", "dc6cbf47-jit", false},
	} {
		if got := labelRepeatsVersion(c.label, c.version); got != c.want {
			t.Errorf("labelRepeatsVersion(%q, %q) = %v, want %v", c.label, c.version, got, c.want)
		}
	}
}

func TestDecorateVersions(t *testing.T) {
	rows := []VersionView{
		{Version: "v4", Kind: "rootfs", BuiltAt: "2026-12-07T14:00:00Z"},
		{Version: "v3", Kind: "rootfs", BuiltAt: "not a time"},
		{Version: "v2", Kind: "rootfs"},
		{Version: "v1", Kind: "rootfs"},
	}
	channels := []ChannelView{{Name: "edge", Version: "v3", Previous: "v2"}}
	pending := []PendingChangeView{
		{Promote: true, Version: "v4", Channel: "edge"},
		{Promote: true, Version: "v3", Channel: "edge"}, // already live: not marked proposed
		{Kind: kindPolicy},
	}
	if showKind := decorateVersions(rows, channels, "edge", pending); showKind {
		t.Error("one kind on the page, want no Kind column")
	}
	if !rows[0].Proposed || rows[0].Live || rows[0].Built.IsZero() {
		t.Errorf("v4 = %+v, want proposed, not live, built parsed", rows[0])
	}
	if !rows[1].Live || rows[1].Proposed || rows[1].Previous || !rows[1].Built.IsZero() {
		t.Errorf("v3 = %+v, want live only, built unparsed", rows[1])
	}
	if !rows[2].Previous || rows[2].Live {
		t.Errorf("v2 = %+v, want previous", rows[2])
	}
	if rows[3].Live || rows[3].Previous || rows[3].Proposed {
		t.Errorf("v1 = %+v, want unmarked", rows[3])
	}

	// Several channels: live on each by name, and no Previous (the Live now
	// table shows each channel's build before).
	rows = []VersionView{{Version: "v2", Kind: "binary"}, {Version: "v1", Kind: "static"}}
	channels = []ChannelView{{Name: "beta", Version: "v2", Previous: "v1"}, {Name: "stable", Version: "v2"}, {Name: "broken", Err: "x"}}
	if showKind := decorateVersions(rows, channels, "", nil); !showKind {
		t.Error("two kinds on the page, want a Kind column")
	}
	if got := strings.Join(rows[0].LiveOn, ","); got != "beta,stable" {
		t.Errorf("v2 live on %q, want beta,stable", got)
	}
	if rows[1].Previous {
		t.Error("v1 marked previous on a multi-channel app")
	}

	// A one-channel app with a canary: only the declared channel marks a
	// row. The canary's build keeps its Make live (it is not live on edge),
	// the canary's history lends no Before, and a proposal onto the canary
	// marks nothing. With edge unreadable, no row is live at all.
	rows = []VersionView{{Version: "v3"}, {Version: "v2"}, {Version: "v1"}}
	channels = []ChannelView{{Name: "edge", Version: "v2"}, {Name: "canary/rc1", Version: "v3", Previous: "v1"}}
	decorateVersions(rows, channels, "edge", []PendingChangeView{{Promote: true, Version: "v1", Channel: "canary/rc1"}})
	if rows[0].Live || len(rows[0].LiveOn) > 0 || !rows[1].Live || rows[2].Previous || rows[2].Proposed {
		t.Errorf("canary leaked into a one-channel app's rows: %+v", rows)
	}
	rows = []VersionView{{Version: "v3"}, {Version: "v2"}}
	channels = []ChannelView{{Name: "edge", Err: "unreadable"}, {Name: "canary/rc1", Version: "v3"}}
	decorateVersions(rows, channels, "edge", nil)
	if rows[0].Live || rows[1].Live {
		t.Errorf("edge unreadable, yet a row is live: %+v", rows)
	}
}

// TestReleasesTabMarksLiveBeforeAndProposed renders a one-channel app whose
// edge moved v1 -> v2, with v3 proposed: the page says which build is live,
// which was before, and what is waiting, and offers no Make live on the live
// row (#1776).
func TestReleasesTabMarksLiveBeforeAndProposed(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "shop", "v1", release.PipelineChannel{Name: "edge", Rules: release.ChannelRules{PromoteApprovals: 2}})
	shipVersion(t, fx, "shop", "v2")
	shipVersion(t, fx, "shop", "v3")
	seedChannel(t, fx, "shop", "edge", "v2")
	payload, _ := json.Marshal(promotePayload{Version: "v3", Channel: "edge"})
	if _, err := fx.st.ProposeChange(OpsAccountID, "shop", kindPromote, payload, 2, "paul@keymail.dev", true, time.Now()); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/shop/releases"))

	card := section(t, body, `<section class="banner pending-promote"`, "</section>")
	for _, want := range []string{"Waiting for approval", "<code>v2</code>", "<code>v3</code>", "1 of 2 confirmed", "paul@keymail.dev",
		">just now</time>", "Expires in 7 days.", `/apps/shop/pending/`, ">Confirm</button>", ">Reject</button>"} {
		if !strings.Contains(card, want) {
			t.Errorf("pending card missing %q:\n%s", want, card)
		}
	}
	if strings.Index(body, `class="banner pending-promote"`) > strings.Index(body, `id="live-now"`) {
		t.Error("the pending card is below Live now, want it above")
	}
	if strings.Contains(body, "Pending changes") {
		t.Error("a promote also rendered in the one-line Pending changes list")
	}

	live := section(t, body, `id="live-now"`, `id="versions"`)
	if !strings.Contains(live, `<th scope="col">Before</th>`) || !strings.Contains(live, "#version-v1\"><code>v1</code>") {
		t.Errorf("Live now does not show v1 as the build before:\n%s", live)
	}

	v2 := section(t, body, `<tr id="version-v2"`, "</tr>")
	if !strings.Contains(v2, `class="is-live"`) || !strings.Contains(v2, ">Live</span>") || strings.Contains(v2, "<form") {
		t.Errorf("live row not marked, or still offers Make live:\n%s", v2)
	}
	v1 := section(t, body, `<tr id="version-v1"`, "</tr>")
	if !strings.Contains(v1, ">Before</span>") || !strings.Contains(v1, ">Make live</button>") {
		t.Errorf("build before not marked, or has no Make live:\n%s", v1)
	}
	v3 := section(t, body, `<tr id="version-v3"`, "</tr>")
	// Built is a date in words, the exact UTC time in its title, never the
	// raw ISO stamp that wrapped mid-token.
	if !strings.Contains(v3, ">Proposed</span>") ||
		!strings.Contains(v3, `<time datetime="2026-07-03T10:00:00Z" title="2026-07-03 10:00 UTC">3 Jul`) ||
		strings.Contains(v3, ">2026-07-03T10:00:00Z<") {
		t.Errorf("proposed row not marked, or Built not a <time> in words:\n%s", v3)
	}
	if strings.Contains(body, `<th scope="col">Kind</th>`) {
		t.Error("Kind column shown for an app with one kind")
	}
}

// TestAppReleasesShowsTheJITChip: a release shipped with --jit carries a JIT
// chip in its version cell, on an app with one kind too (no Kind column to
// say it in); a release shipped without it carries none (#405).
func TestAppReleasesShowsTheJITChip(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "shop", "v1", release.PipelineChannel{Name: "edge"})
	m := release.Manifest{
		Schema: 1, App: "shop", Version: "v2", Kind: "binary", JIT: true,
		BuiltAt:   "2026-07-03T10:00:00Z",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "shop"}},
	}
	if err := release.Ship(context.Background(), fx.rel, release.OpsAccount, m,
		map[string][]byte{"linux-amd64": []byte("binary v2")}); err != nil {
		t.Fatal(err)
	}
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/shop/releases"))

	if strings.Contains(body, `<th scope="col">Kind</th>`) {
		t.Fatal("Kind column shown for an app with one kind; the chip must not lean on it")
	}
	v2 := section(t, body, `<tr id="version-v2"`, "</tr>")
	if !strings.Contains(v2, `<span class="chip chip-env">JIT</span>`) {
		t.Errorf("jit release has no JIT chip:\n%s", v2)
	}
	v1 := section(t, body, `<tr id="version-v1"`, "</tr>")
	if strings.Contains(v1, ">JIT</span>") {
		t.Errorf("release shipped without --jit shows a JIT chip:\n%s", v1)
	}
}

func TestTimesInWords(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Time{}, "—"},
		{now.Add(time.Minute), "just now"}, // a clock a little ahead
		{now.Add(-30 * time.Second), "just now"},
		{now.Add(-time.Minute), "1 minute ago"},
		{now.Add(-20 * time.Minute), "20 minutes ago"},
		{now.Add(-time.Hour), "1 hour ago"},
		{now.Add(-23*time.Hour - 59*time.Minute), "23 hours ago"},
		{time.Date(2026, 12, 6, 1, 0, 0, 0, time.UTC), "yesterday"},
		{time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC), "4 Dec"},
		{time.Date(2025, 12, 4, 9, 0, 0, 0, time.UTC), "4 Dec 2025"},
	} {
		if got := agoWords(c.at, now); got != c.want {
			t.Errorf("agoWords(%v) = %q, want %q", c.at, got, c.want)
		}
	}
	for _, c := range []struct {
		in   time.Duration
		want string
	}{
		{-time.Hour, "less than a minute"},
		{30 * time.Second, "less than a minute"},
		{45 * time.Minute, "45 minutes"},
		{time.Hour, "1 hour"},
		{47 * time.Hour, "47 hours"},
		{7*24*time.Hour - time.Minute, "7 days"},
		{60 * time.Hour, "3 days"},
	} {
		if got := inWords(now.Add(c.in), now); got != c.want {
			t.Errorf("inWords(+%v) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := inWords(time.Time{}, now); got != "less than a minute" {
		t.Errorf("inWords(zero) = %q", got)
	}
}

// TestPromotedByIsTheCurrentWrite: Live now's "<when> by <who>" credits the
// write PromotedAt dates. After a rollback, which appends no audit entry,
// nobody is credited rather than whoever promoted the build before (#1776).
func TestPromotedByIsTheCurrentWrite(t *testing.T) {
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	frame := func(p release.ChannelPointer) appFrame {
		return appFrame{Channels: []frameChannel{{Name: "edge", Pointer: &p}}}
	}
	for _, c := range []struct {
		name string
		p    release.ChannelPointer
		want string
	}{
		{"a promote", release.ChannelPointer{Version: "v2", PromotedAt: at.Add(300 * time.Millisecond),
			Audit: []release.Promotion{{Version: "v2", Actor: "bob@example.com", At: at}, {Version: "v1", Actor: "alice@example.com", At: at.Add(-time.Hour)}}}, "bob@example.com"},
		{"rolled back to v1", release.ChannelPointer{Version: "v1", PromotedAt: at.Add(time.Hour), History: []string{"v2"},
			Audit: []release.Promotion{{Version: "v2", Actor: "bob@example.com", At: at}, {Version: "v1", Actor: "alice@example.com", At: at.Add(-time.Hour)}}}, ""},
		{"rolled back, then forward to v2 again", release.ChannelPointer{Version: "v2", PromotedAt: at.Add(2 * time.Hour), History: []string{"v1"},
			Audit: []release.Promotion{{Version: "v2", Actor: "bob@example.com", At: at}}}, ""},
		{"no trail", release.ChannelPointer{Version: "v2", PromotedAt: at}, ""},
	} {
		got := assembleChannels(frame(c.p), at)
		if len(got) != 1 || got[0].PromotedBy != c.want {
			t.Errorf("%s: PromotedBy = %q, want %q", c.name, got[0].PromotedBy, c.want)
		}
	}
}
