package console

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
	"golang.org/x/net/websocket"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDemoTakedownBeforeExpiry(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	life, _ := s.store.AppLife(d.AccountID, d.App)
	now := time.Now()
	unlock := s.lockApp(d.AccountSqid, d.App)
	err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, now, "operator")
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, r.Wire)
	if err != nil || receipt.Reason != "operator" || receipt.Demo.ExpiresAt != life.ExpiresAt || receipt.Tombstone >= life.ExpiresAt {
		t.Fatalf("receipt %+v %v", receipt, err)
	}
	unlock = s.lockApp(d.AccountSqid, d.App)
	err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, now.Add(time.Second), "operator")
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	retry, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil || !bytes.Equal(retry.Wire, r.Wire) {
		t.Fatal("retiring retry replaced signed receipt")
	}
	if err = s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("publication after fence")
	}
	s.expireDemos(t.Context(), now.Add(time.Second), true)
	if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	s.expireDemos(t.Context(), now.Add(2*time.Second), true)
	d, err = s.store.demoByID(t.Context(), d.ID)
	if err != nil || d.State != "retired" {
		t.Fatalf("retry before expiry %+v %v", d, err)
	}
}

func TestDemoKillFence(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	s.demoJobs.peers = nil // Simulate an offline worker with a prior protected acknowledgement.
	if _, err := s.store.db.Exec(`UPDATE demo_caps SET initialized=1 WHERE demo_id=?`, d.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	before, _ := s.demoServingSetting(t.Context())
	if err := s.setDemoServing(t.Context(), false, "operator@example.com", now); err != nil {
		t.Fatal(err)
	}
	setting, err := s.demoServingSetting(t.Context())
	if err != nil || setting.Enabled || setting.Revision <= before.Revision {
		t.Fatalf("fence %+v %v", setting, err)
	}
	var path string
	if err = s.store.db.QueryRow(`SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if demoServingEnabled(t.Context(), reopened.db) {
		t.Fatal("off lost on restart")
	}
	if err = s.store.SpendDemoUpdate(t.Context(), d.ID, now); err == nil {
		t.Fatal("off admitted update")
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	if _, err = s.store.ReserveDemo(t.Context(), in); err == nil {
		t.Fatal("off admitted create")
	}
	view, err := s.demoOperatorView(t.Context(), now)
	if err != nil || view.ServingConfirmed {
		t.Fatalf("offline prematurely stopped %+v %v", view, err)
	}
	view, err = s.demoOperatorView(t.Context(), now.Add(34*time.Second))
	if err != nil || view.ServingConfirmed {
		t.Fatal("stop before bound")
	}
	s.demoStopMu.Lock()
	bound := s.demoStopDeadlines[setting.ChangedAt]
	s.demoStopMu.Unlock()
	view, err = s.demoOperatorView(t.Context(), bound)
	if err != nil || !view.ServingConfirmed {
		t.Fatalf("stop bound %+v %v", view, err)
	}
	if err = s.setDemoServing(t.Context(), false, "operator@example.com", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	same, _ := s.demoServingSetting(t.Context())
	if same != setting {
		t.Fatal("idempotent off moved fence")
	}
	unlock := s.lockApp(d.AccountSqid, d.App)
	err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, now, "operator")
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.setDemoServing(t.Context(), true, "operator@example.com", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	view, err = s.demoOperatorView(t.Context(), now.Add(time.Second))
	if err != nil || len(view.Demos) != 1 || view.Demos[0].ServingDesired || view.Demos[0].Cleanup != "pending" {
		t.Fatalf("on revived retirement %+v %v", view, err)
	}
}

func TestDemoOperatorAuthority(t *testing.T) {
	fx := newConsoleFixture(t)
	unsigned := httptest.NewRecorder()
	fx.srv.cliNotSignedIn(unsigned)
	fx.srv.cfg.Demo = demoTestConfig(t)
	fx.srv.cfg.SystemOperators = []string{"operator@example.com"}
	owner := cliToken(t, fx, "owner@example.com", "demo-owner")
	if err := fx.st.AddMember(OpsAccountID, "owner@example.com", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	listed := cliToken(t, fx, "operator@example.com", "demo-listed")
	member := cliToken(t, fx, "member@example.com", "demo-member")
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	svc := serviceToken(t, fx.st, OpsAccountID, "demo-admin", "shop", svcrole.Admin)
	app, err := fx.st.NewAppToken(OpsAccountID, "shop", "owner@example.com", "demo-app", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{owner, listed} {
		st, _, out := rawReq(t, "GET", fx.ts.URL+"/api/cli/system/demos", token, "")
		if st != 200 {
			t.Fatalf("operator=%d %s", st, out)
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/cli/system/demos", ""},
		{"PUT", "/api/cli/system/demos/serving", `{"enabled":true}`},
		{"POST", "/api/cli/system/demos/takedown", `{"host":"shop.example.com"}`},
		{"GET", "/api/cli/system/demos/takedown?host=shop.example.com", ""},
	} {
		for _, token := range []string{member, svc, app, "forged", ""} {
			st, _, body := rawReq(t, tc.method, fx.ts.URL+tc.path, token, tc.body)
			wantStatus, want := http.StatusNotFound, "404 page not found\n"
			if token == "" || token == "forged" {
				wantStatus, want = unsigned.Code, unsigned.Body.String()
			}
			if st != wantStatus || body != want {
				t.Fatalf("authority %s: %d %q want %q", tc.path, st, body, want)
			}
		}
	}
	reg, err := registry.Open(fx.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err = reg.Upsert(registry.Route{Host: "shop.example.com", Account: "shop", App: "shop", Kind: "service", Addr: "127.0.0.1:1", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err = reg.UpsertAlias(registry.RouteAlias{Host: "shop.example.com", Alias: "alias.example.com"}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"shop.example.com", "alias.example.com", "SHOP.example.com", "https://shop.example.com", "shop.example.com:443"} {
		st, _, body := rawReq(t, "POST", fx.ts.URL+"/api/cli/system/demos/takedown", owner, `{"host":"`+host+`"}`)
		if st != 404 {
			t.Fatalf("non-demo host %q: %d %s", host, st, body)
		}
	}
	fx.srv.cfg.Demo = demo.Config{}
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/cli/system/demos", ""},
		{"PUT", "/api/cli/system/demos/serving", `{"enabled":true}`},
		{"POST", "/api/cli/system/demos/takedown", `{"host":"shop.example.com"}`},
		{"GET", "/api/cli/system/demos/takedown?host=shop.example.com", ""},
		{"GET", "/api/cli/system/demos/reports", ""},
		{"POST", "/api/cli/system/demos/reports/report/resolve", ""},
	} {
		for _, token := range []string{owner, listed, member, svc, app, "forged", ""} {
			status, _, body := rawReq(t, tc.method, fx.ts.URL+tc.path, token, tc.body)
			wantStatus, want := http.StatusNotFound, "404 page not found\n"
			if token == "" || token == "forged" {
				wantStatus, want = unsigned.Code, unsigned.Body.String()
			}
			if status != wantStatus || body != want {
				t.Fatalf("disabled demo door %s %s: %d %s", tc.method, tc.path, status, body)
			}
		}
	}
}

func TestDemoServingStreamConsole(t *testing.T) {
	s, storage := demoJobServer(t)
	d, _ := reserveDemoJob(t, s)
	beforeGets, beforePuts, beforeLists := storage.gets.Load(), storage.puts.Load(), storage.lists.Load()
	ts := httptest.NewServer(s.mux)
	defer ts.Close()
	wsURL, _ := interactive.WebSocketURL(ts.URL + "/api/box/demo-builds")
	ws, err := interactive.DialFrame(t.Context(), wsURL, ts.URL, http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}, demobuild.MaxJobWire*2)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ready := s.demoJobs.peers["box"].ready
	ready.ServingProbe = 100
	if err = websocket.JSON.Send(ws, ready); err != nil {
		t.Fatal(err)
	}
	read := func() demo.ServingControl {
		t.Helper()
		ws.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			var msg demobuild.StreamMessage
			if err := websocket.JSON.Receive(ws, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Serving != nil {
				return *msg.Serving
			}
		}
	}
	c := read()
	if !c.Enabled || c.Probe != 100 || len(c.Demos) != 1 || !c.Demos[0].Initialize || c.Demos[0].Identity.ID != d.ID {
		t.Fatalf("initial %+v", c)
	}
	s.demoJobs.mu.Lock()
	peer := s.demoJobs.peers["box"]
	s.demoJobs.mu.Unlock()
	if err = s.ackDemoServing(t.Context(), peer, c.Revision+1); err == nil {
		t.Fatal("unissued revision ack")
	}
	if err = s.ackDemoServing(t.Context(), &demoPeer{name: peer.name}, c.Revision); err == nil {
		t.Fatal("foreign session ack")
	}
	ready.ServingProbe = 101
	if err = websocket.JSON.Send(ws, ready); err != nil {
		t.Fatal(err)
	}
	retry := read()
	if retry.Revision != c.Revision || retry.Probe != 101 || !retry.Demos[0].Initialize {
		t.Fatalf("unacknowledged initialization not retried: %+v", retry)
	}
	var initialized bool
	if err = s.store.db.QueryRow(`SELECT initialized FROM demo_caps WHERE demo_id=?`, d.ID).Scan(&initialized); err != nil || initialized {
		t.Fatalf("initialized before acknowledgement: %t %v", initialized, err)
	}
	ready.ServingAck = c.Revision
	ready.ServingProbe = 102
	if err = websocket.JSON.Send(ws, ready); err != nil {
		t.Fatal(err)
	}
	next := read()
	if next.Revision != c.Revision || next.Probe != 102 || next.Demos[0].Initialize {
		t.Fatalf("ack/renewal %+v", next)
	}
	if err = s.setDemoServing(t.Context(), false, "operator@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	off := read()
	if off.Enabled || off.Revision <= c.Revision || off.Probe != 102 {
		t.Fatalf("off %+v", off)
	}
	ready.ServingProbe = 103
	ready.ServingAck = off.Revision
	if err = websocket.JSON.Send(ws, ready); err != nil {
		t.Fatal(err)
	}
	read()
	view, err := s.demoOperatorView(t.Context(), time.Now())
	if err != nil || !view.ServingConfirmed {
		t.Fatalf("ack status %+v %v", view, err)
	}
	if storage.gets.Load() != beforeGets || storage.puts.Load() != beforePuts || storage.lists.Load() != beforeLists {
		t.Fatal("control/status used object storage")
	}
}

type demoPausePublicationStore struct {
	release.Store
	once            sync.Once
	entered, resume chan struct{}
}

func (s *demoPausePublicationStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	s.once.Do(func() {
		close(s.entered)
		select {
		case <-s.resume:
		case <-ctx.Done():
		}
	})
	return s.Store.Put(ctx, key, b, tag)
}
func TestDemoTakedownRacesPublication(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	store := &demoPausePublicationStore{Store: s.cfg.Releases, entered: make(chan struct{}), resume: make(chan struct{})}
	s.cfg.Releases = store
	published := make(chan error, 1)
	go func() { published <- s.publishDemo(t.Context(), testSigninHold(s), d, j, out) }()
	select {
	case <-store.entered:
	case <-time.After(5 * time.Second):
		close(store.resume)
		t.Fatal("publication did not enter store")
	}
	retired := make(chan error, 1)
	go func() {
		defer s.lockApp(d.AccountSqid, d.App)()
		retired <- s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator")
	}()
	select {
	case <-retired:
		close(store.resume)
		t.Fatal("retirement passed publication lock")
	case <-time.After(20 * time.Millisecond):
	}
	close(store.resume)
	if err := <-published; err != nil && !errors.Is(err, ErrDemoToken) {
		t.Fatal(err)
	}
	if err := <-retired; err != nil {
		t.Fatal(err)
	}
	current, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil || current.State != "retiring" || current.Generation != d.Generation+1 {
		t.Fatalf("fence %+v %v", current, err)
	}
	if err = s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("late publication escaped retirement")
	}
}
func TestDemoTakedownFenceFailures(t *testing.T) {
	for _, stage := range []string{"sql", "cleanup"} {
		t.Run(stage, func(t *testing.T) {
			s, d, _, _ := demoPublishFixture(t)
			if stage == "sql" {
				if _, err := s.store.db.Exec(`CREATE TRIGGER refuse_retire BEFORE UPDATE OF state ON demo_apps BEGIN SELECT RAISE(ABORT,'injected fence failure'); END`); err != nil {
					t.Fatal(err)
				}
			} else {
				s.cfg.Releases.(*demoCountingStore).fail.Store(true)
			}
			unlock := s.lockApp(d.AccountSqid, d.App)
			err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator")
			unlock()
			if err == nil {
				t.Fatal("injected failure absent")
			}
			current, err := s.store.demoByID(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if stage == "sql" {
				if current.State != "anonymous" || current.Generation != d.Generation {
					t.Fatal("partial SQL fence")
				}
				if _, err = s.demoRetirement(t.Context(), d.ID); !errors.Is(err, sql.ErrNoRows) {
					t.Fatalf("receipt without fence %v", err)
				}
			} else {
				if current.State != "retiring" {
					t.Fatal("cleanup failure reopened lifetime")
				}
				if _, err = s.demoRetirement(t.Context(), d.ID); err != nil {
					t.Fatal("durable receipt lost")
				}
			}
		})
	}
}

func TestDemoKillDefaultAndRestartBound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "console.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := &Server{store: store, cfg: Config{Demo: demoTestConfig(t)}}
	setting, err := s.demoServingSetting(t.Context())
	if err != nil || setting.Enabled || setting.Revision != 1 {
		t.Fatalf("default %+v %v", setting, err)
	}
	// Persisted wall time is insufficient after restart, even for an old fence.
	at := time.Now().Add(-time.Hour)
	now := time.Now()
	if s.demoStopConfirmed("box", 1, at, now, true) {
		t.Fatal("restart trusted old wall clock as stop proof")
	}
	s.demoStopMu.Lock()
	bound := s.demoStopDeadlines[at.UnixNano()]
	s.demoStopMu.Unlock()
	if s.demoStopConfirmed("box", 1, at, bound.Add(-time.Nanosecond), true) {
		t.Fatal("stop before monotonic bound")
	}
	if !s.demoStopConfirmed("box", 1, at, bound, true) {
		t.Fatal("stop not confirmed at bound")
	}
}

func TestDemoOperatorUnprotectedStopPending(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		for _, retiring := range []bool{false, true} {
			t.Run(fmt.Sprintf("legacy=%t/retiring=%t", legacy, retiring), func(t *testing.T) {
				s, d, _, _ := demoPublishFixture(t)
				if legacy {
					if _, err := s.store.db.Exec(`DELETE FROM demo_caps WHERE demo_id=?`, d.ID); err != nil {
						t.Fatal(err)
					}
				}
				if retiring {
					unlock := s.lockApp(d.AccountSqid, d.App)
					err := s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator")
					unlock()
					if err != nil {
						t.Fatal(err)
					}
				} else if err := s.setDemoServing(t.Context(), false, "operator@example.com", time.Now()); err != nil {
					t.Fatal(err)
				}
				// Reading after the resident bound cannot prove an old worker stopped.
				view, err := s.demoOperatorView(t.Context(), time.Now().Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				if view.ServingConfirmed || len(view.Demos) != 1 || view.Demos[0].ServingConfirmed {
					t.Fatalf("unacknowledged stop reported confirmed: %+v", view)
				}
			})
		}
	}
}

func TestDemoOperatorProtectedStopEvidence(t *testing.T) {
	for _, mode := range []string{"offline-acknowledged", "connected-acknowledged", "probe-without-ack", "old-binary", "legacy-acknowledged"} {
		t.Run(mode, func(t *testing.T) {
			s, d, _, _ := demoPublishFixture(t)
			life, err := s.store.AppLife(d.AccountID, d.App)
			if err != nil {
				t.Fatal(err)
			}
			setting, err := s.demoServingSetting(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			peer := s.demoJobs.peers[d.AssignedBox]
			peer.issued = []demo.ServingControl{{Revision: setting.Revision, Demos: []demo.ServingDemo{{Identity: demo.TrafficIdentity{ID: d.ID, Lifetime: life.Lifetime, Host: d.Host}, Initialize: true}}}}
			if mode != "probe-without-ack" {
				if err := s.ackDemoServing(t.Context(), peer, setting.Revision); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "offline-acknowledged":
				s.demoJobs.peers = nil
			case "old-binary":
				peer.ready.ServingProbe = 0
			case "legacy-acknowledged":
				if _, err := s.store.db.Exec(`DELETE FROM demo_caps WHERE demo_id=?`, d.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.setDemoServing(t.Context(), false, "operator@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			view, err := s.demoOperatorView(t.Context(), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if view.ServingConfirmed {
				t.Fatal("unacknowledged new revision confirmed early")
			}
			view, err = s.demoOperatorView(t.Context(), time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			want := mode == "offline-acknowledged" || mode == "connected-acknowledged"
			if view.ServingConfirmed != want {
				t.Fatalf("confirmed=%t want %t", view.ServingConfirmed, want)
			}
			// Purge acknowledgement remains sufficient even for a legacy worker.
			unlock := s.lockApp(d.AccountSqid, d.App)
			err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator")
			unlock()
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.demoRetirement(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
				t.Fatal(err)
			}
			view, err = s.demoOperatorView(t.Context(), time.Now())
			if err != nil || !view.ServingConfirmed {
				t.Fatalf("purge ack not confirmed: %+v %v", view, err)
			}
		})
	}
}
