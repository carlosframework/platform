package console

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The box floor of the lifetimes cutover (lifetimes_floor.go): the door's
// two refusals and the hourly page after the cutover.

// ---- the box floor ----------------------------------------------------------

// writeEdges is an edges file of box as a box running this release publishes
// it with region HA off and unchanged routes: written days ago, never
// rewritten since.
func writeEdges(t *testing.T, st release.Store, box string, caps ...string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"v": 1, "box": box, "box_id": box, "eip": "203.0.113.10",
		"generation": "2026-10-01T09:00:00Z", "capabilities": caps, "hosts": map[string]any{}})
	if _, err := st.Put(context.Background(), "control/edges/"+box+".json", body, ""); err != nil {
		t.Fatal(err)
	}
}

func writeBoxStatus(t *testing.T, st release.Store, label string, at time.Time) {
	t.Helper()
	writeBoxStatusAt(t, st, label, label, at)
}

// writeBoxStatusAt writes a status report for label under status/boxes/<key>.json.
func writeBoxStatusAt(t *testing.T, st release.Store, key, label string, at time.Time) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"generated_at": at, "label": label, "routes": map[string]any{}, "replication": map[string]any{}})
	if _, err := st.Put(context.Background(), "status/boxes/"+key+".json", body, ""); err != nil {
		t.Fatal(err)
	}
}

func TestCutoverRefusesBoxesBelowTheFloor(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, l lifetimesFx)
		code    int
		msg     string
	}{
		{"a box without the capability", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
			writeEdges(t, l.fx.rel, "bert")
			writeBoxStatus(t, l.fx.rel, "annie", time.Now())
			writeBoxStatus(t, l.fx.rel, "bert", time.Now())
		}, http.StatusConflict, "box bert does not publish lifetimes-1; every box must run this release before the cutover"},
		{"a stale status report", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
			writeBoxStatus(t, l.fx.rel, "annie", time.Now().Add(-11*time.Minute))
		}, http.StatusConflict, "box annie has not reported in 10 minutes"},
		{"a future-dated status report", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
			writeBoxStatus(t, l.fx.rel, "annie", time.Now().Add(11*time.Minute))
		}, http.StatusConflict, "box annie has not reported in 10 minutes"},
		{"two status reports with one label", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
			writeBoxStatus(t, l.fx.rel, "annie", time.Now())
			writeBoxStatusAt(t, l.fx.rel, "annie-clone", "annie", time.Now())
		}, http.StatusConflict, "could not confirm box annie. try again in a minute"},
		{"a missing status report", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
		}, http.StatusConflict, "box annie has not reported in 10 minutes"},
		{"an old edges file and a fresh report", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1, "region-ha-1")
			writeBoxStatus(t, l.fx.rel, "annie", time.Now().Add(-time.Minute))
		}, http.StatusOK, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLifetimesFx(t)
			c.arrange(t, l)
			code, _, body := l.cutover(t, l.operator)
			if code != c.code || (c.msg != "" && cutoverErrorOf(body) != c.msg) {
				t.Fatalf("cutover = %d %s, want %d %q", code, body, c.code, c.msg)
			}
			_, _, err := l.fx.rel.Get(context.Background(), lifetimesCutoverKey)
			if written := err == nil; written != (c.code == http.StatusOK) {
				t.Fatalf("marker written = %v, want %v", written, c.code == http.StatusOK)
			}
		})
	}
	t.Run("a file losing the capability after the cutover pages hourly", func(t *testing.T) {
		l := newLifetimesFx(t)
		writeEdges(t, l.fx.rel, "annie", capLifetimes1)
		writeBoxStatus(t, l.fx.rel, "annie", time.Now())
		turnLifetimesOn(t, l.fx.srv, l.clock)
		var pages []string
		var mu sync.Mutex
		old := lifetimesPage
		lifetimesPage = func(_ context.Context, _, subject, _ string) error {
			mu.Lock()
			pages = append(pages, subject)
			mu.Unlock()
			return nil
		}
		t.Cleanup(func() { lifetimesPage = old })
		ctx := context.Background()
		l.fx.srv.lifetimesWatchOnce(ctx)
		writeEdges(t, l.fx.rel, "bert")
		l.clock.Advance(lifetimesFloorEvery)
		l.fx.srv.lifetimesWatchOnce(ctx)
		l.clock.Advance(lifetimesFloorEvery)
		l.fx.srv.lifetimesWatchOnce(ctx) // within the hour: no second page
		mu.Lock()
		got := append([]string(nil), pages...)
		mu.Unlock()
		if len(got) != 1 || got[0] != "box bert regressed below the lifetimes floor" {
			t.Fatalf("pages = %q, want one for bert", got)
		}
		l.clock.Advance(time.Hour)
		l.fx.srv.lifetimesWatchOnce(ctx)
		mu.Lock()
		defer mu.Unlock()
		if len(pages) != 2 {
			t.Fatalf("pages = %q, want a second after the hour", pages)
		}
	})
}

// A watcher read failure while the marker is absent closes admission
// (before -> draining) but is no evidence that a marker exists: the door must
// still run the box floor. Only a validated marker read skips it (final
// review F1).
func TestCutoverFloorRunsAfterAMarkerReadFailure(t *testing.T) {
	failOnce := func(t *testing.T, l lifetimesFx) {
		t.Helper()
		fault := &markerFaultStore{Store: l.fx.rel}
		fault.fail.Store(true)
		l.fx.srv.cfg.Releases = fault
		l.fx.srv.lifetimesWatchOnce(context.Background())
		l.fx.srv.cfg.Releases = l.fx.rel // storage recovers
		if st := l.fx.srv.cutover.status(); st.State != "draining" || l.fx.srv.cutover.markerValidated() {
			t.Fatalf("after a failed marker read = %+v (validated %v), want draining with no validated marker", st, l.fx.srv.cutover.markerValidated())
		}
	}
	for _, c := range []struct {
		name    string
		arrange func(t *testing.T, l lifetimesFx)
		msg     string
	}{
		{"a box without the capability", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
			writeEdges(t, l.fx.rel, "bert")
			writeBoxStatus(t, l.fx.rel, "annie", time.Now())
			writeBoxStatus(t, l.fx.rel, "bert", time.Now())
		}, "box bert does not publish lifetimes-1; every box must run this release before the cutover"},
		{"a missing status report", func(t *testing.T, l lifetimesFx) {
			writeEdges(t, l.fx.rel, "annie", capLifetimes1)
		}, "box annie has not reported in 10 minutes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newLifetimesFx(t)
			c.arrange(t, l)
			failOnce(t, l)
			code, _, body := l.cutover(t, l.operator)
			if code != http.StatusConflict || cutoverErrorOf(body) != c.msg {
				t.Fatalf("cutover after a failed marker read = %d %s, want 409 %q", code, body, c.msg)
			}
			if _, _, err := l.fx.rel.Get(context.Background(), lifetimesCutoverKey); err == nil {
				t.Fatal("the refused cutover wrote the marker")
			}
			l.clock.Advance(2 * lifetimeSettle)
			l.fx.srv.lifetimesWatchOnce(context.Background())
			if got := l.fx.srv.cutover.status().State; got != "before" {
				t.Fatalf("after the refusal and a clean read = %s, want before", got)
			}
		})
	}
	t.Run("a validated marker skips the floor", func(t *testing.T) {
		l := newLifetimesFx(t)
		at := l.clock.Now()
		body, _ := json.Marshal(cutoverMarker{At: at, By: "paul@keymail.dev"})
		if _, err := l.fx.rel.Put(context.Background(), lifetimesCutoverKey, body, ""); err != nil {
			t.Fatal(err)
		}
		l.fx.srv.lifetimesWatchOnce(context.Background())
		if !l.fx.srv.cutover.markerValidated() {
			t.Fatal("the watcher read the marker and did not validate it")
		}
		etag := markerETag(t, l.fx.rel, lifetimesCutoverKey)
		writeEdges(t, l.fx.rel, "bert") // below the floor: the door must not look
		code, st, out := l.cutover(t, l.operator)
		if code != http.StatusOK || st.State != "draining" || !st.At.Equal(at) {
			t.Fatalf("cutover over a validated marker = %d %s, want 200 draining at %v", code, out, at)
		}
		if markerETag(t, l.fx.rel, lifetimesCutoverKey) != etag {
			t.Fatal("the door rewrote a validated marker")
		}
	})
}
