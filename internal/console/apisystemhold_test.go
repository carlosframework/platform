package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// updateHoldFleet seeds fleet "pi" with boxes on stable: live a and b (running
// rel), dark (silent for 20 minutes), canary-box (on canary), and a
// platform box plat running v0.43.11, below the holds floor. A hold edit
// on stable is then refused without the override, since plat is also below
// release.SystemMovedAtFloor; updateHoldFleetWithPlat seeds plat elsewhere.
func updateHoldFleet(t *testing.T, fx *consoleFixture, rel string) {
	t.Helper()
	updateHoldFleetWithPlat(t, fx, rel, "v0.43.11")
}

// updateHoldFleetWithPlat is updateHoldFleet with plat running platRel.
func updateHoldFleetWithPlat(t *testing.T, fx *consoleFixture, rel, platRel string) {
	t.Helper()
	reg := openTestReg(t, fx)
	t.Cleanup(func() { reg.Close() })
	if err := reg.UpsertFleet(registry.Fleet{Name: "pi", Account: fx.sqid, Bucket: "pi-bucket"}); err != nil {
		t.Fatal(err)
	}
	fleetStore := release.NewPrefixStore(fx.rel, "fleets/pi/")
	now := time.Now()
	for _, c := range []struct {
		label, channel string
		at             time.Time
	}{{"a", "stable", now}, {"b", "stable", now}, {"dark", "stable", now.Add(-20 * time.Minute)}, {"canary-box", "canary", now}} {
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: c.label, TokenHash: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		b := status.CollectBox(nil, status.Probes{Release: rel, Platform: "linux-arm64", SystemChannel: c.channel}, c.at)
		b.Label = c.label
		if err := status.WriteBox(context.Background(), fleetStore, b); err != nil {
			t.Fatal(err)
		}
	}
	seedBox(t, fx, "plat", "linux-arm64", "stable", platRel)
}

func holdTestRelease(v string) release.SystemRelease {
	return release.SystemRelease{Version: v, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(v, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}
}

// TestSystemHoldDoorWritesHoldsAndRefusesBadBoxes: a hold records who set
// it and when, ends after --for, and keeps the promote (Moved); an unknown,
// silent or other-channel box and a --for over the cap are refused.
func TestSystemHoldDoorWritesHoldsAndRefusesBadBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold")
	updateHoldFleet(t, fx, release.SystemMovedAtFloor)
	ctx := context.Background()
	promoted, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	serial, _, _ := release.ReadSerial(ctx, fx.rel)
	before := time.Now().UTC().Truncate(time.Second)
	// plat is below the moved_at floor too, so this hold needs the override
	// (TestHoldEditsWaitForEveryReaderAtTheMovedAtFloor covers the refusal).
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a", "plat"}, "for": "3h", "reason": "roll one at a time", "allow_below_hold_edit_floor": true}, owner)
	if st != http.StatusOK {
		t.Fatalf("hold = %d %v", st, out)
	}
	p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	// A new head, strictly after the promote, that still carries it.
	if !p.Moved().Equal(promoted.PromotedAt) || !p.PromotedAt.After(promoted.PromotedAt) {
		t.Fatalf("promote %v -> moved %v, written %v: a hold is a later head of the same promote", promoted.PromotedAt, p.Moved(), p.PromotedAt)
	}
	h, ok := p.HoldFor("pi", "a")
	if !ok || h.SetBy != "paul@keymail.dev" || h.SetAt.Before(before) || h.Until.Sub(h.SetAt) != 3*time.Hour || h.Reason != "roll one at a time" {
		t.Fatalf("hold = %+v (found %v)", h, ok)
	}
	if _, ok := p.HoldFor("", "plat"); !ok {
		t.Fatal("platform box plat not held")
	}
	if after, _, _ := release.ReadSerial(ctx, fx.rel); after.Serial == serial.Serial {
		t.Fatal("serial not bumped: boxes would wait for the hourly read")
	}
	for name, c := range map[string]struct {
		body map[string]any
		code int
	}{
		"unknown box":   {map[string]any{"channel": "stable", "boxes": []string{"pi/nope"}}, http.StatusNotFound},
		"unknown fleet": {map[string]any{"channel": "stable", "boxes": []string{"nofleet/a"}}, http.StatusNotFound},
		"dead box":      {map[string]any{"channel": "stable", "boxes": []string{"pi/dark"}}, http.StatusConflict},
		"other channel": {map[string]any{"channel": "stable", "boxes": []string{"pi/canary-box"}}, http.StatusConflict},
		"over the cap":  {map[string]any{"channel": "stable", "boxes": []string{"pi/b"}, "for": "25h"}, http.StatusBadRequest},
		"not a box":     {map[string]any{"channel": "stable", "boxes": []string{"pi/B_1"}}, http.StatusBadRequest},
		"no channel":    {map[string]any{"channel": "edge", "boxes": []string{"pi/b"}}, http.StatusBadRequest},
	} {
		if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", c.body, owner); st != c.code {
			t.Errorf("%s: hold = %d %v, want %d", name, st, out, c.code)
		}
	}
	if p2, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable"); len(p2.Holds) != 2 {
		t.Fatalf("holds after refusals = %+v, want the two that were accepted", p2.Holds)
	}

	// Status lists the holds, and flags the one whose box cannot honour it.
	st, out = getJSON(t, fx.ts.URL+"/api/cli/system/status", owner)
	if st != http.StatusOK {
		t.Fatalf("status = %d %v", st, out)
	}
	holds := out["pointers"].(map[string]any)["stable"].(map[string]any)["holds"].([]any)
	got := map[string]map[string]any{}
	for _, h := range holds {
		row := h.(map[string]any)
		got[row["box"].(string)] = row
	}
	if a := got["pi/a"]; a == nil || a["honoured"] != true || a["expired"] != false || a["set_by"] != "paul@keymail.dev" || a["until"] == "" {
		t.Fatalf("pi/a status row = %v", a)
	}
	if plat := got["plat"]; plat == nil || plat["honoured"] != false || plat["release"] != "v0.43.11" {
		t.Fatalf("plat status row = %v, want flagged as not honoured", plat)
	}
	for _, r := range out["boxes"].([]any) {
		row := r.(map[string]any)
		if row["label"] == "a" && row["fleet"] != "pi" {
			t.Fatalf("box row a carries fleet %v, want pi", row["fleet"])
		}
	}

	// Release lets one box go, and only once.
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/a", "allow_below_hold_edit_floor": true}, owner); st != http.StatusOK {
		t.Fatalf("release = %d %v", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/a", "allow_below_hold_edit_floor": true}, owner); st != http.StatusNotFound {
		t.Fatalf("second release = %d %v, want 404", st, out)
	}
	p3, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if _, ok := p3.HoldFor("pi", "a"); ok || len(p3.Holds) != 1 || !p3.Moved().Equal(promoted.PromotedAt) {
		t.Fatalf("after release: holds %+v moved %v", p3.Holds, p3.Moved())
	}
}

// TestSystemUpdateWritesItsHoldsWithThePromote: `update --hold` signs the
// holds into the promote's own pointer write, and refuses a bad box before
// any job starts.
//
// The feed names the release the fleet's boxes run (SystemMovedAtFloor,
// past the holds floor): the fleet's boxes report no layout and dark is
// stale, so a feed tag from before the instance layout is refused as the
// resolved latest (hunt H6-M3) before any hold is judged, and one below the
// boxes' release is refused as a step back (hunt H3-M9).
func TestSystemUpdateWritesItsHoldsWithThePromote(t *testing.T) {
	fx := newConsoleFixture(t)
	systemFeedTag(t, fx, release.SystemMovedAtFloor, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-update-hold")
	updateHoldFleet(t, fx, release.SystemMovedAtFloor)
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "holds": []string{"pi/dark"}}, owner); st != http.StatusConflict {
		t.Fatalf("update holding a dead box = %d %v, want 409 before any job", st, out)
	}
	if _, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable"); err == nil {
		t.Fatal("a refused update wrote a pointer")
	}
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "holds": []string{"pi/a", "pi/b"}, "hold_for": "90m", "allow_below_fleet_forward_floor": true}, owner)
	if st != http.StatusOK {
		t.Fatalf("update = %d %v", st, out)
	}
	if job := waitJob(t, fx, owner, str(t, out, "job")); job["error"] != "" {
		t.Fatalf("job failed: %v", job)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != release.SystemMovedAtFloor || len(p.Holds) != 2 {
		t.Fatalf("pointer %s holds %+v, want %s with pi/a and pi/b held", p.Current.Version, p.Holds, release.SystemMovedAtFloor)
	}
	if h, _ := p.HoldFor("pi", "b"); h.Until.Sub(h.SetAt) != 90*time.Minute || h.SetBy != "paul@keymail.dev" {
		t.Fatalf("pi/b hold = %+v", h)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "hold_for": "1h"}, owner); st != http.StatusBadRequest {
		t.Fatalf("--for without --hold = %d %v, want 400", st, out)
	}
}

// TestSystemHoldDoorsAreForOpsOwnersOnly: the hold doors answer a member
// with the gate's bare 404, as every update door does.
func TestSystemHoldDoorsAreForOpsOwnersOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "member@example.com", "code-sys-hold-member")
	_, want := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", member)
	for _, u := range []string{"/api/cli/system/hold", "/api/cli/system/hold/release"} {
		if st, body := postRaw(t, fx.ts.URL+u, map[string]any{"channel": "stable", "box": "pi/a"}, member); st != http.StatusNotFound || body != want {
			t.Errorf("POST %s as a member = %d %q, want 404 %q", u, st, body, want)
		}
	}
}

// holdCASStore fails the first n Puts of key with a CAS conflict, as
// another console's write landing in between would.
type holdCASStore struct {
	release.Store
	key string
	mu  sync.Mutex
	n   int
}

func (s *holdCASStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key {
		s.mu.Lock()
		fail := s.n > 0
		s.n--
		s.mu.Unlock()
		if fail {
			return "", release.ErrCASConflict
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// TestSystemHoldDoorAnswerNamesEachBoxAndItsHonour: the hold door's body
// decodes into the type the CLI reads, with each box named and a box below
// the floor reported as not honoured (#1442 review P2-4, P2.2).
func TestSystemHoldDoorAnswerNamesEachBoxAndItsHonour(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-answer")
	updateHoldFleet(t, fx, release.SystemMovedAtFloor)
	if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	st, body := postRaw(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a", "plat"}, "allow_below_hold_edit_floor": true}, owner)
	if st != http.StatusOK {
		t.Fatalf("hold = %d %s", st, body)
	}
	var out struct {
		Holds []release.SystemHoldReport `json:"holds"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]release.SystemHoldReport{}
	for _, h := range out.Holds {
		got[h.Box] = h
	}
	if a, ok := got["pi/a"]; !ok || !a.Honoured || a.Release != release.SystemMovedAtFloor || a.Until.IsZero() {
		t.Fatalf("pi/a = %+v (body %s)", a, body)
	}
	if p, ok := got["plat"]; !ok || p.Honoured || p.Release != "v0.43.11" {
		t.Fatalf("plat = %+v, want named and not honoured (body %s)", p, body)
	}
}

// TestSystemHoldsAreRefusedWithReservations: a deployment with a host
// floor or actor roster refuses every way in to holds, before anything is
// written (#1442 review ruling 2).
func TestSystemHoldsAreRefusedWithReservations(t *testing.T) {
	for _, key := range []string{hostfloor.Key, hostfloor.AuthKey, hostactors.Key} {
		t.Run(key, func(t *testing.T) {
			fx := newConsoleFixture(t)
			systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
			owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-floor")
			updateHoldFleet(t, fx, release.SystemMovedAtFloor)
			if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(context.Background(), key, []byte("{}"), ""); err != nil {
				t.Fatal(err)
			}
			before, _, _ := fx.rel.Get(context.Background(), release.SystemPointerKey("router", "stable"))
			for door, in := range map[string]map[string]any{
				"/api/cli/system/hold":         {"channel": "stable", "boxes": []string{"pi/a"}},
				"/api/cli/system/hold/release": {"channel": "stable", "box": "pi/a"},
				"/api/cli/system/update":       {"channel": "stable", "holds": []string{"pi/a"}},
			} {
				st, out := postJSON(t, fx.ts.URL+door, in, owner)
				if st != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "holds are not available on this deployment") {
					t.Errorf("%s = %d %v, want the reservations refusal", door, st, out)
				}
			}
			after, _, _ := fx.rel.Get(context.Background(), release.SystemPointerKey("router", "stable"))
			if !bytes.Equal(before, after) {
				t.Fatal("a refused hold wrote the pointer")
			}
		})
	}
}

// TestSystemHoldWriteRetriesACASAndRefusesABusyChannel: one lost CAS is
// retried; three in a row and a promote running on the channel are each a
// 409 with nothing written (#1442 review P2.7).
func TestSystemHoldWriteRetriesACASAndRefusesABusyChannel(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-cas")
	updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
	if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	real := fx.srv.cfg.Releases
	flaky := &holdCASStore{Store: real, key: release.SystemPointerKey("router", "stable"), n: 1}
	fx.srv.cfg.Releases = flaky
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner); st != http.StatusOK {
		t.Fatalf("hold after one lost CAS = %d %v, want retried and written", st, out)
	}
	flaky.n = 3
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/b"}}, owner)
	if st != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "kept changing") {
		t.Fatalf("hold after three lost CAS = %d %v, want 409", st, out)
	}
	fx.srv.cfg.Releases = real
	fx.srv.systemMu.Lock()
	if fx.srv.systemRunning == nil {
		fx.srv.systemRunning = map[string]string{}
	}
	fx.srv.systemRunning["router/stable"] = "promote-job"
	fx.srv.systemMu.Unlock()
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/b"}}, owner)
	if st != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "is running on this console") {
		t.Fatalf("hold while a promote runs = %d %v, want 409", st, out)
	}
	p, _, _ := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if _, ok := p.HoldFor("pi", "b"); ok {
		t.Fatal("a refused hold was written")
	}
}

// TestSystemHoldDoorRefusesThe257thHold: a full channel is a refusal with
// a sentence, not a 500.
func TestSystemHoldDoorRefusesThe257thHold(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-full")
	updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
	ctx := context.Background()
	sg := release.RootSigner(fx.priv)
	if _, err := release.PromoteSystem(ctx, fx.rel, sg, "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := release.SetSystemHolds(ctx, fx.rel, sg, "router", "stable", now, func([]release.SystemHold) ([]release.SystemHold, error) {
		var full []release.SystemHold
		for i := 0; i < release.SystemHoldsMax; i++ {
			full = append(full, release.SystemHold{Fleet: "other", Label: fmt.Sprintf("box-%d", i), SetBy: "ops@example.com", SetAt: now, Until: now.Add(time.Hour)})
		}
		return full, nil
	}); err != nil {
		t.Fatal(err)
	}
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner)
	if st != http.StatusConflict || out["error"] != "a channel can hold at most 256 boxes" {
		t.Fatalf("257th hold = %d %v, want 409 and the cap sentence", st, out)
	}
}

// rosterOnPutStore creates the actor roster the moment the pointer is
// written: reservations starting while a hold write is in flight.
type rosterOnPutStore struct {
	release.Store
	once sync.Once
}

func (s *rosterOnPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == release.SystemPointerKey("router", "stable") {
		s.once.Do(func() { _, _ = s.Store.Put(ctx, hostactors.Key, []byte("{}"), "") })
	}
	return etag, err
}

// TestSystemHoldRacingReservationsIsTakenBack: a roster that appears
// while the hold is written is seen by the door's check after its write:
// the hold comes back off and the door refuses (#1442 round 3, ruling 3).
func TestSystemHoldRacingReservationsIsTakenBack(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-race")
	updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
	if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = &rosterOnPutStore{Store: fx.srv.cfg.Releases}
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner)
	if st != http.StatusConflict || !strings.Contains(fmt.Sprint(out["error"]), "holds are not available on this deployment") {
		t.Fatalf("hold racing a roster = %d %v, want the reservations refusal", st, out)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Holds) != 0 {
		t.Fatalf("holds = %+v, want the racing hold taken back", p.Holds)
	}
}

// checkFailsAfterWriteStore fails every read of the reservation objects
// once the stable pointer has been written: the check after the write
// cannot be made.
type checkFailsAfterWriteStore struct {
	release.Store
	mu      sync.Mutex
	written bool
}

func (s *checkFailsAfterWriteStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := s.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == release.SystemPointerKey("router", "stable") {
		s.mu.Lock()
		s.written = true
		s.mu.Unlock()
	}
	return etag, err
}

func (s *checkFailsAfterWriteStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	written := s.written
	s.mu.Unlock()
	if written && (key == hostfloor.Key || key == hostfloor.AuthKey || key == hostactors.Key) {
		return nil, "", context.DeadlineExceeded
	}
	return s.Store.Get(ctx, key)
}

// TestHoldWriteKeepsEveryHoldWhenTheCheckAfterCannotBeMade: only the
// reservations refusal clears holds. A failed check after the write keeps
// every hold on both channels, bumps nothing, and says so, on the hold
// door and on update --hold (#1442 final round).
func TestHoldWriteKeepsEveryHoldWhenTheCheckAfterCannotBeMade(t *testing.T) {
	for _, door := range []string{"hold", "update"} {
		t.Run(door, func(t *testing.T) {
			fx := newConsoleFixture(t)
			// The release the boxes run, not below the v0.44.0 the channel
			// serves nor the boxes' v0.44.1: a resolved latest below either
			// is refused (hunts H6-M3, H3-M9).
			systemFeedTag(t, fx, release.SystemMovedAtFloor, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
			owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-keep-"+door)
			updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
			ctx := context.Background()
			sg := release.RootSigner(fx.priv)
			for _, ch := range []string{"canary", "stable"} {
				if _, err := release.PromoteSystem(ctx, fx.rel, sg, "router", ch, holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC().Truncate(time.Second)
			if _, err := release.SetSystemHolds(ctx, fx.rel, sg, "router", "canary", now, func(h []release.SystemHold) ([]release.SystemHold, error) {
				return append(h, release.SystemHold{Fleet: "pi", Label: "canary-box", SetBy: "ops@example.com", SetAt: now, Until: now.Add(time.Hour)}), nil
			}); err != nil {
				t.Fatal(err)
			}
			fx.srv.cfg.Releases = &checkFailsAfterWriteStore{Store: fx.srv.cfg.Releases}
			serial, _, _ := release.ReadSerial(ctx, fx.rel)
			var errText string
			if door == "hold" {
				st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner)
				if st == http.StatusOK {
					t.Fatalf("hold = %d %v, want an error", st, out)
				}
				errText = fmt.Sprint(out["error"])
			} else {
				st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "holds": []string{"pi/a"}, "allow_below_fleet_forward_floor": true, "allow_below_rootfs_floor": true, "allow_below_regional_floor": true}, owner)
				if st != http.StatusOK {
					t.Fatalf("update = %d %v", st, out)
				}
				errText = fmt.Sprint(waitJob(t, fx, owner, str(t, out, "job"))["error"])
			}
			if !strings.Contains(errText, "failed, so every hold was kept") {
				t.Fatalf("error = %q, want the kept-holds answer", errText)
			}
			for ch, box := range map[string][2]string{"stable": {"pi", "a"}, "canary": {"pi", "canary-box"}} {
				p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", ch)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := p.HoldFor(box[0], box[1]); !ok {
					t.Errorf("%s lost %s/%s's hold: %+v", ch, box[0], box[1], p.Holds)
				}
			}
			if after, _, _ := release.ReadSerial(ctx, fx.rel); after.Serial != serial.Serial {
				t.Errorf("serial bumped %v -> %v, want nothing bumped", serial.Serial, after.Serial)
			}
		})
	}
}

// holdAudits is the ops account's platform audit rows of action, newest
// first.
func holdAudits(t *testing.T, fx *consoleFixture, action string) []Event {
	t.Helper()
	ev, err := fx.st.Events(OpsAccountID, "platform", 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range ev {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// seedStaleBox is seedBox with a heartbeat 20 minutes old: a box that is
// not reporting.
func seedStaleBox(t *testing.T, fx *consoleFixture, label, channel, rel string) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{Release: rel, Platform: "linux-arm64", SystemChannel: channel}, time.Now().Add(-20*time.Minute))
	b.Label = label
	if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

// TestHoldEditsWaitForEveryReaderAtTheMovedAtFloor: a box below
// release.SystemMovedAtFloor reads a holds-only rewrite as a new promote of
// the same release, and retries a build it rolled back on every one. So
// while a reporting box on the channel is below that floor, the hold and
// release doors refuse, name the box and the floor, and write nothing. The
// override writes anyway, and its audit row says so.
func TestHoldEditsWaitForEveryReaderAtTheMovedAtFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-moved-at")
	updateHoldFleet(t, fx, release.SystemMovedAtFloor)
	ctx := context.Background()
	sg := release.RootSigner(fx.priv)
	if _, err := release.PromoteSystem(ctx, fx.rel, sg, "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := release.SetSystemHolds(ctx, fx.rel, sg, "router", "stable", now, func(h []release.SystemHold) ([]release.SystemHold, error) {
		return append(h, release.SystemHold{Fleet: "pi", Label: "b", SetBy: "ops@example.com", SetAt: now, Until: now.Add(time.Hour)}), nil
	}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable"))
	serial, _, _ := release.ReadSerial(ctx, fx.rel)
	for door, in := range map[string]map[string]any{
		"/api/cli/system/hold":         {"channel": "stable", "boxes": []string{"pi/a"}},
		"/api/cli/system/hold/release": {"channel": "stable", "box": "pi/b"},
	} {
		st, out := postJSON(t, fx.ts.URL+door, in, owner)
		msg := fmt.Sprint(out["error"])
		if st != http.StatusConflict || !strings.Contains(msg, "plat runs v0.43.11") || !strings.Contains(msg, release.SystemMovedAtFloor) || !strings.Contains(msg, "--"+release.SystemHoldEditFloorOverrideFlag) {
			t.Errorf("%s with plat below the floor = %d %q, want 409 naming plat, the floor and the override", door, st, msg)
		}
	}
	if after, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable")); !bytes.Equal(before, after) {
		t.Fatal("a refused hold edit wrote the pointer")
	}
	if after, _, _ := release.ReadSerial(ctx, fx.rel); after.Serial != serial.Serial {
		t.Fatal("a refused hold edit bumped the serial")
	}
	if rows := append(holdAudits(t, fx, "system-hold"), holdAudits(t, fx, "system-release")...); len(rows) != 0 {
		t.Fatalf("a refused hold edit was audited: %+v", rows)
	}

	// The override writes, and each audit row names what it overrode.
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}, "allow_below_hold_edit_floor": true}, owner); st != http.StatusOK {
		t.Fatalf("hold with the override = %d %v", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/b", "allow_below_hold_edit_floor": true}, owner); st != http.StatusOK {
		t.Fatalf("release with the override = %d %v", st, out)
	}
	p, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if _, ok := p.HoldFor("pi", "a"); !ok {
		t.Fatalf("holds = %+v, want pi/a held", p.Holds)
	}
	if _, ok := p.HoldFor("pi", "b"); ok {
		t.Fatalf("holds = %+v, want pi/b released", p.Holds)
	}
	for _, action := range []string{"system-hold", "system-release"} {
		rows := holdAudits(t, fx, action)
		if len(rows) != 1 || !strings.Contains(rows[0].Detail, "below "+release.SystemMovedAtFloor) || !strings.Contains(rows[0].Detail, "plat runs v0.43.11") || rows[0].Address != "paul@keymail.dev" {
			t.Errorf("%s audit = %+v, want one row by paul naming the override and plat", action, rows)
		}
	}
}

// TestHoldEditsPassWhenEveryReportingReaderIsAtTheFloor: with every box
// on the channel at or above the floor the doors write without the
// override, and say nothing of one. A box that follows another channel is
// not counted even when it is below the floor, and neither is a fleet box
// the registry holds detached.
func TestHoldEditsPassWhenEveryReportingReaderIsAtTheFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-moved-at-ok")
	updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
	seedBox(t, fx, "old-canary", "linux-arm64", "canary", "v0.43.11")
	seedDetachedFleetBox(t, fx, "gone", "v0.43.11")
	if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner); st != http.StatusOK {
		t.Fatalf("hold = %d %v", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/a"}, owner); st != http.StatusOK {
		t.Fatalf("release = %d %v", st, out)
	}
	for _, action := range []string{"system-hold", "system-release"} {
		if rows := holdAudits(t, fx, action); len(rows) != 1 || strings.Contains(rows[0].Detail, "override") {
			t.Errorf("%s audit = %+v, want one row with no override", action, rows)
		}
	}
}

// seedDetachedFleetBox adds label to fleet pi running rel on stable, silent
// for 20 minutes, with its registry row detached (carlos fleets
// detach-box): a box taken out of the fleet.
func seedDetachedFleetBox(t *testing.T, fx *consoleFixture, label, rel string) {
	t.Helper()
	reg := openTestReg(t, fx)
	defer reg.Close()
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "pi", Label: label, TokenHash: strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("pi", label, "detached"); err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(nil, status.Probes{Release: rel, Platform: "linux-arm64", SystemChannel: "stable"}, time.Now().Add(-20*time.Minute))
	b.Label = label
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// TestHoldEditsWaitForASilentBoxBelowTheFloor: a box that stopped
// reporting may still read the channel, or come back after the edit, so
// heartbeat silence does not make it a compatible reader. While its last
// report is below the floor the doors refuse and name it as not
// reporting; the refusal writes nothing.
func TestHoldEditsWaitForASilentBoxBelowTheFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-silent")
	updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
	seedStaleBox(t, fx, "old-dark", "stable", "v0.43.11")
	ctx := context.Background()
	if _, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	before, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable"))
	for door, in := range map[string]map[string]any{
		"/api/cli/system/hold":         {"channel": "stable", "boxes": []string{"pi/a"}},
		"/api/cli/system/hold/release": {"channel": "stable", "box": "pi/a"},
	} {
		st, out := postJSON(t, fx.ts.URL+door, in, owner)
		msg := fmt.Sprint(out["error"])
		if st != http.StatusConflict || !strings.Contains(msg, "old-dark runs v0.43.11 (not reporting)") {
			t.Errorf("%s with silent old-dark below the floor = %d %q, want 409 naming old-dark as not reporting", door, st, msg)
		}
	}
	if after, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable")); !bytes.Equal(before, after) {
		t.Fatal("a refused hold edit wrote the pointer")
	}
}

// TestHoldEditsRefuseAnIncompleteBoxInventory: a heartbeat that cannot be
// read is a box that cannot be judged, on the platform's reports or a
// fleet's. The doors refuse and write nothing; the override writes, and
// its audit row says the inventory was incomplete.
func TestHoldEditsRefuseAnIncompleteBoxInventory(t *testing.T) {
	for name, key := range map[string]string{
		"platform": "status/boxes/broken.json",
		"fleet":    "fleets/pi/status/boxes/broken.json",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-partial-"+name)
			updateHoldFleetWithPlat(t, fx, release.SystemMovedAtFloor, release.SystemMovedAtFloor)
			ctx := context.Background()
			if _, err := fx.rel.Put(ctx, key, []byte("{not json"), ""); err != nil {
				t.Fatal(err)
			}
			if _, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
				t.Fatal(err)
			}
			before, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable"))
			st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}}, owner)
			msg := fmt.Sprint(out["error"])
			if st != http.StatusConflict || !strings.Contains(msg, "could not be read") || !strings.Contains(msg, "--"+release.SystemHoldEditFloorOverrideFlag) {
				t.Fatalf("hold with an unreadable heartbeat = %d %q, want 409 saying so and naming the override", st, msg)
			}
			if after, _, _ := fx.rel.Get(ctx, release.SystemPointerKey("router", "stable")); !bytes.Equal(before, after) {
				t.Fatal("a refused hold edit wrote the pointer")
			}
			if rows := holdAudits(t, fx, "system-hold"); len(rows) != 0 {
				t.Fatalf("a refused hold edit was audited: %+v", rows)
			}
			if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}, "allow_below_hold_edit_floor": true}, owner); st != http.StatusOK {
				t.Fatalf("hold with the override = %d %v", st, out)
			}
			if rows := holdAudits(t, fx, "system-hold"); len(rows) != 1 || !strings.Contains(rows[0].Detail, "override") || !strings.Contains(rows[0].Detail, "incomplete") {
				t.Fatalf("audit = %+v, want one row naming the override and the incomplete inventory", rows)
			}
		})
	}
}

// TestHoldOverrideIsAuditedWhenTheCheckAfterFails: once the holds are
// written, the audit row names the change and the override before the
// reservation check after the write runs, and a second row records that
// the check failed, so an applied override is always attributable.
func TestHoldOverrideIsAuditedWhenTheCheckAfterFails(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-audit-after")
	updateHoldFleet(t, fx, release.SystemMovedAtFloor)
	ctx := context.Background()
	if _, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	fx.srv.cfg.Releases = &checkFailsAfterWriteStore{Store: fx.srv.cfg.Releases}
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a"}, "allow_below_hold_edit_floor": true}, owner)
	if st == http.StatusOK || !strings.Contains(fmt.Sprint(out["error"]), "failed, so every hold was kept") {
		t.Fatalf("hold = %d %v, want the kept-holds answer", st, out)
	}
	p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.HoldFor("pi", "a"); !ok {
		t.Fatalf("holds = %+v, want pi/a kept", p.Holds)
	}
	rows := holdAudits(t, fx, "system-hold")
	if len(rows) != 2 {
		t.Fatalf("audit = %+v, want the write and the check's outcome", rows)
	}
	// Newest first: the check's failure, then the write and its override.
	if !strings.Contains(rows[1].Detail, "held pi/a") || !strings.Contains(rows[1].Detail, "override") || !strings.Contains(rows[1].Detail, "plat runs v0.43.11") || rows[1].Address != "paul@keymail.dev" {
		t.Errorf("write row = %+v, want the hold and the override by paul", rows[1])
	}
	if !strings.Contains(rows[0].Detail, errHoldCheckUnreadable) || rows[0].Address != "paul@keymail.dev" {
		t.Errorf("check row = %+v, want the failed check by paul", rows[0])
	}
}
