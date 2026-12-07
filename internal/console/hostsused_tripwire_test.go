package console

// The tripwire and invalidation (nearest-region never-reuse plan, Task 8;
// spec §4): at a start with the history active, a record with no mark that
// may hold data invalidates it; an operator may invalidate it; a fresh
// inventory makes it active again.

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// startHostsAgain is a console start as far as the history goes.
func startHostsAgain(t *testing.T, srv *Server) {
	t.Helper()
	srv.hosts.reset()
	srv.LoadHostsMode(context.Background())
}

func putHistoryRecord(t *testing.T, l lifetimesFx, host, kind string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: "x", App: ltApp, Account: "bab", Channel: "stable", Kind: kind, CreatedAt: time.Now().UTC()}
	b, _ := json.Marshal(rec)
	if _, err := l.fx.rel.Put(context.Background(), provision.RecordKey("bab", ltApp, host), b, ""); err != nil {
		t.Fatal(err)
	}
}

func modeOf(t *testing.T, l lifetimesFx) provision.HostsState {
	t.Helper()
	st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestTripwireInvalidatesOnUnmarkedRecord(t *testing.T) {
	for name, write := range map[string]func(l lifetimesFx){
		"instance": func(l lifetimesFx) { putHistoryRecord(t, l, "nomark.shop.example.com", "") },
		"undecodable": func(l lifetimesFx) {
			l.fx.rel.Put(context.Background(), provision.RecordKey("bab", ltApp, "bad.shop.example.com"), []byte("{no"), "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLifetimesFx(t)
			forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
			write(l)
			startHostsAgain(t, l.fx.srv)
			if st := modeOf(t, l); st.Mode != provision.HostsModeInvalidated || st.Reason == "" {
				t.Fatalf("state after the tripwire = %+v, want invalidated with a reason", st)
			}
			if code, out := createAs(t, l, `{"host":"after.shop.example.com"}`); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
				t.Fatalf("create once invalidated = %d %s, want 503 S5", code, out)
			}
		})
	}
}

func TestTripwireIgnoresExemptUnmarked(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive})
	putHistoryRecord(t, l, "site.shop.example.com", "static")
	putHistoryRecord(t, l, "svc.shop.example.com", "service")
	putHistoryRecord(t, l, "marked.shop.example.com", "")
	if _, err := provision.MarkHostUsed(context.Background(), l.fx.rel, provision.HostUse{Host: "marked.shop.example.com", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	startHostsAgain(t, l.fx.srv)
	if st := modeOf(t, l); st.Mode != provision.HostsModeActive {
		t.Fatalf("state = %+v, want active", st)
	}
}

// TestRestoreDroppingMarksInvalidates: a control-bucket restore that lost a
// mark is found at the next start; data-kind creates are refused and the
// nearest-region switch goes off.
func TestRestoreDroppingMarksInvalidates(t *testing.T) {
	l := newLifetimesFx(t)
	if code, out := createAs(t, l, `{"host":"kept.shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie"}})
	l.fx.srv.cfg.AppRegions, l.fx.srv.cfg.HomeRegion = true, "ie"
	if !l.fx.srv.appRegionsOn() {
		t.Fatal("the switch is not on while active")
	}
	dropMark(t, l.fx.rel, "kept.shop.example.com")
	startHostsAgain(t, l.fx.srv)
	if st := modeOf(t, l); st.Mode != provision.HostsModeInvalidated {
		t.Fatalf("state = %+v, want invalidated", st)
	}
	if l.fx.srv.appRegionsOn() {
		t.Fatal("the switch stayed on once invalidated")
	}
	if code, out := createAs(t, l, `{"host":"new.shop.example.com"}`); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create = %d %s, want 503 S5", code, out)
	}
}

// TestStartupCheckGatesCreates: until the start-up check has passed, an
// active history admits no data-kind create and keeps the region switch
// off; once it passes, both work.
func TestStartupCheckGatesCreates(t *testing.T) {
	l := newLifetimesFx(t)
	forceHostsState(t, l.fx.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie"}})
	l.fx.srv.cfg.AppRegions, l.fx.srv.cfg.HomeRegion = true, "ie"
	l.fx.srv.cfg.Releases = &checkCounter{Store: l.fx.srv.cfg.Releases, n: map[string]int{}, failApps: 1}
	resume := make(chan struct{})
	l.fx.srv.hosts.wait = func(context.Context, time.Duration) bool {
		<-resume
		return true
	}
	startHostsAgain(t, l.fx.srv) // its first attempt fails
	if code, out := createAs(t, l, `{"host":"early.shop.example.com"}`); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create before the check passed = %d %s, want 503 S5", code, out)
	}
	if l.fx.srv.appRegionsOn() {
		t.Fatal("the switch is on before the check passed")
	}
	close(resume) // the bucket answers the next attempt
	waitHostsCheck(t, l.fx.srv)
	if !l.fx.srv.appRegionsOn() {
		t.Fatal("the check never passed once the bucket answered")
	}
	if code, out := createAs(t, l, `{"host":"later.shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create once the check passed = %d %s", code, out)
	}
}
