package edge

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestQueueJournalMinute(t *testing.T) {
	logs := captureLog(t)
	backhaulCap(t, 1)
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan struct{}, 1)
		e := &Edge{queueEntered: func() { entered <- struct{}{} }}
		episode := func() {
			slot, ok, _ := e.backhaulAcquire("home", keyed(""))
			if !ok {
				t.Fatal("slot leaked")
			}
			done := enqueueTestRead(t.Context(), e, "home", "")
			<-entered
			slot()
			g := <-done
			if g.release == nil {
				t.Fatal(g.result)
			}
			g.release()
		}
		for range 1000 {
			episode()
		}
		if strings.Contains(logs.String(), "forward queue") {
			t.Fatal("premature report")
		}
		<-time.After(time.Minute)
		episode()
		want := "edge: forward queue to home: episodes=1000 peak=1 longest=0s granted=1000 full=0 share=0 expired=0 cancelled=0 stopped=0"
		if line := logs.String(); strings.Count(line, "forward queue") != 1 || !strings.Contains(line, want) {
			t.Fatal(line)
		}
		e.sigtermShutdown(completedDrain{})
		if line := logs.String(); strings.Count(line, "forward queue") != 2 || !strings.Contains(line, "episodes=1 peak=1") {
			t.Fatal(line)
		}
	})
}

func TestQueueJournalCooling(t *testing.T) {
	logs := captureLog(t)
	backhaulCap(t, 1)
	synctest.Test(t, func(t *testing.T) {
		e := &Edge{}
		slot, _, _ := e.backhaulAcquire("home", keyed(""))
		if g := e.reserveRead(t.Context(), "home", keyed(""), nil); g.result != queueExpired {
			t.Fatal(g.result)
		}
		for range 3 {
			if g := e.reserveRead(t.Context(), "home", keyed(""), nil); g.result != queueFull {
				t.Fatal(g.result)
			}
		}
		slot()
		slot, _, _ = e.backhaulAcquire("home", keyed(""))
		if g := e.reserveRead(t.Context(), "home", keyed(""), nil); g.result != queueExpired {
			t.Fatal(g.result)
		}
		slot()
		e.sigtermShutdown(completedDrain{})
		if line := logs.String(); strings.Count(line, "forward queue") != 1 || !strings.Contains(line, "episodes=2 peak=1 longest=8s granted=0 full=3 share=0 expired=2") {
			t.Fatal(line)
		}
	})
}

func TestQueueUnchangedRoute(t *testing.T) {
	for _, shape := range []string{"wildcard", "alias", "group member", "local prefix", "local takeover", "prefix fallback"} {
		t.Run(shape, func(t *testing.T) {
			t.Setenv("CARLOS_BACKHAUL_QUEUE", "on")
			backhaulCap(t, 1)
			rec, ip := fakeHomeEdge(t, nil)
			e, m, key := hopEdge(t, "sender")
			name, extra := "example.com", ""
			var asked bool
			switch shape {
			case "wildcard":
				name = "*.com"
			case "alias":
				extra = `,"alias":true,"target_host":"shop.example.com"`
			case "group member":
				// A group member with a local wildcard contributes a local claim
				// to the HA check. The remote exact name wins the normal backhaul.
				readyRoute(t, e.reg, "*.com", "def", "local")
				if err := e.Reload(); err != nil {
					t.Fatal(err)
				}
				e.admission = groupAdmission{HAAdmission: shutdownAdmission{}, member: true}
				e.SetHAIngressLookup(func(host string) (registry.Route, bool) { asked = true; return registry.Route{}, false })
			case "local prefix", "local takeover":
				// An attached alias with a local target loses to the remote exact name.
				readyRoute(t, e.reg, "shop.example", "def", "front")
				readyRoute(t, e.reg, "target.example", "def", "target")
				if err := e.reg.UpsertAlias(registry.RouteAlias{Alias: name, Host: "shop.example", Account: "def", App: "front"}); err != nil {
					t.Fatal(err)
				}
				remotePathRow(t, e.reg, "shop.example", "acme", "target.example", "def", "front")
				if err := e.Reload(); err != nil {
					t.Fatal(err)
				}
			case "prefix fallback":
				// A front with a missing target still goes to its own home.
				remotePathRow(t, e.reg, name, "acme", "missing.example", "abc", "shop")
				if err := e.Reload(); err != nil {
					t.Fatal(err)
				}
				extra = `,"route_account":"abc","route_app":"shop","path_front":true,"incarnation":1`
			}
			putJSON(t, m.s, "control/edges/home.json", fmt.Sprintf(`{"v":1,"box":"home","eip":%q,"box_role":"serve","admitted":true,"drained":false,"hosts":{%q:{"role":"home","account":"abc","app":"shop","stamp":5%s}}}`, ip, name, extra))
			refreshHomeMap(t, m)
			r := httptest.NewRequest("GET", "https://example.com/acme/x", nil)
			sel := e.selectUpstream(r, "example.com", r.URL.Path)
			if (shape == "local prefix" || shape == "local takeover") && (sel.Prefix == "" || !sel.LocalTarget) {
				t.Fatal("missing local path selection")
			}
			if shape == "prefix fallback" && (sel.Prefix == "" || sel.OK || sel.Remote != nil) {
				t.Fatal("not a fallback")
			}
			if shape == "group member" && !sel.OK {
				t.Fatal("missing local claim")
			}
			entered := make(chan struct{}, 1)
			e.queueEntered = func() { entered <- struct{}{} }
			slot := queueSlots(t, e, "home", 1)[0]
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); e.ServeHTTP(w, r) }()
			select {
			case <-entered:
			case <-done:
				t.Fatal("did not wait", w.Code, w.Body.String())
			case <-time.After(4 * time.Second):
				t.Fatal("wait never started")
			}
			if shape == "local takeover" {
				readyRoute(t, e.reg, name, "def", "local")
				if err := e.Reload(); err != nil {
					t.Fatal(err)
				}
			}
			refreshHomeMap(t, m)
			slot()
			waitQueue(t, done)
			if shape == "group member" && !asked {
				t.Fatal("no HA lookup")
			}
			seen := rec.get()
			if shape == "local takeover" {
				if w.Code != 503 || seen.n != 0 {
					t.Fatal("forwarded despite new local owner", w.Code, seen.n)
				}
				return
			}
			if w.Code != 200 || seen.n != 1 || !verifyHop(key, "example.com", seen.auth, time.Now()) {
				t.Fatalf("status %d deliveries %d body %q", w.Code, seen.n, w.Body.String())
			}
		})
	}
}
