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
// platform box plat running v0.43.11, below the holds floor.
func updateHoldFleet(t *testing.T, fx *consoleFixture, rel string) {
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
	seedBox(t, fx, "plat", "linux-arm64", "stable", "v0.43.11")
}

func holdTestRelease(v string) release.SystemRelease {
	return release.SystemRelease{Version: v, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(v, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}
}

// TestSystemHoldDoorWritesHoldsAndRefusesBadBoxes: a hold records who set
// it and when, ends after --for, and leaves PromotedAt alone; an unknown,
// silent or other-channel box and a --for over the cap are refused.
func TestSystemHoldDoorWritesHoldsAndRefusesBadBoxes(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold")
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
	ctx := context.Background()
	promoted, err := release.PromoteSystem(ctx, fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	serial, _, _ := release.ReadSerial(ctx, fx.rel)
	before := time.Now().UTC().Truncate(time.Second)
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a", "plat"}, "for": "3h", "reason": "roll one at a time"}, owner)
	if st != http.StatusOK {
		t.Fatalf("hold = %d %v", st, out)
	}
	p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if !p.PromotedAt.Equal(promoted.PromotedAt) {
		t.Fatalf("PromotedAt moved %v -> %v: a hold is not a promote", promoted.PromotedAt, p.PromotedAt)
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
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/a"}, owner); st != http.StatusOK {
		t.Fatalf("release = %d %v", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/hold/release", map[string]any{"channel": "stable", "box": "pi/a"}, owner); st != http.StatusNotFound {
		t.Fatalf("second release = %d %v, want 404", st, out)
	}
	p3, _, _ := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable")
	if _, ok := p3.HoldFor("pi", "a"); ok || len(p3.Holds) != 1 || !p3.PromotedAt.Equal(promoted.PromotedAt) {
		t.Fatalf("after release: holds %+v promoted %v", p3.Holds, p3.PromotedAt)
	}
}

// TestSystemUpdateWritesItsHoldsWithThePromote: `update --hold` signs the
// holds into the promote's own pointer write, and refuses a bad box before
// any job starts.
func TestSystemUpdateWritesItsHoldsWithThePromote(t *testing.T) {
	fx := newConsoleFixture(t)
	systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-update-hold")
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
	if p.Current.Version != "v0.18.0" || len(p.Holds) != 2 {
		t.Fatalf("pointer %s holds %+v, want v0.18.0 with pi/a and pi/b held", p.Current.Version, p.Holds)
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
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
	if _, err := release.PromoteSystem(context.Background(), fx.rel, release.RootSigner(fx.priv), "router", "stable", holdTestRelease("v0.44.0"), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	st, body := postRaw(t, fx.ts.URL+"/api/cli/system/hold", map[string]any{"channel": "stable", "boxes": []string{"pi/a", "plat"}}, owner)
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
	if a, ok := got["pi/a"]; !ok || !a.Honoured || a.Release != release.SystemHoldsFloor || a.Until.IsZero() {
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
			updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
	updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
			systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
			owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-hold-keep-"+door)
			updateHoldFleet(t, fx, release.SystemHoldsFloor)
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
