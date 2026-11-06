package host

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
	"github.com/carlosframework/platform/internal/version"
)

type sweptMarks struct {
	mu sync.Mutex
	n  int
}

func (m *sweptMarks) MarkRootfsSwept() { m.mu.Lock(); m.n++; m.mu.Unlock() }

// TestStartupSweepMarksOnlyWhenClean: the startup sweep wrapper, over the
// real control client, opens rootfs admission (MarkRootfsSwept) only when
// the sweep answers with no error: never on a 502 (some instance units
// would not stop) or a transport error. It sweeps exactly once per call,
// and marking never sweeps.
func TestStartupSweepMarksOnlyWhenClean(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status int
		body   instancectl.SweepResponse
		down   bool // the control socket does not answer
		marks  int
	}{
		"clean":            {status: http.StatusOK, body: instancectl.SweepResponse{Units: []string{"carlos-instance-rootfs-cmd@shop.example.com.service"}}, marks: 1},
		"nothing left":     {status: http.StatusOK, marks: 1},
		"a unit kept":      {status: http.StatusBadGateway, body: instancectl.SweepResponse{Failed: map[string]string{"carlos-instance-rootfs-cmd@shop.example.com.service": "stop: exit status 1"}}},
		"transport error":  {down: true},
		"list-units fails": {status: http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sock := filepath.Join(t.TempDir(), "c.sock")
			var mu sync.Mutex
			sweeps := 0
			if !c.down {
				ln, err := net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && r.URL.Path == "/sweep" {
						mu.Lock()
						sweeps++
						mu.Unlock()
					}
					w.Header().Set(instancectl.BuildHeader, version.Build)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(c.status)
					_ = json.NewEncoder(w).Encode(c.body)
				})}
				go func() { _ = srv.Serve(ln) }()
				t.Cleanup(func() { srv.Close() })
			}
			marks := &sweptMarks{}
			// The agent's Sweep literal: one sweep through the real client,
			// its answer to startupSwept.
			sw, serr := instancectl.NewClient(sock).Sweep(context.Background())
			err := startupSwept(sw, serr, marks)
			if (err == nil) != (c.marks == 1) {
				t.Fatalf("err = %v with %d marks wanted", err, c.marks)
			}
			if marks.n != c.marks {
				t.Fatalf("MarkRootfsSwept called %d times, want %d", marks.n, c.marks)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := map[bool]int{true: 0, false: 1}[c.down]; sweeps != want {
				t.Fatalf("swept %d times, want %d", sweeps, want)
			}
		})
	}
}

// Arming the overlap scheduler opens the rootfs admission's armed half
// (ArmRootfs) and a refused arming does not: an unarmed box's refusal is
// the member's RFS-3-C12 event with RFS-3-C14, an armed box's refusal at
// a later rootfs gate is the operator's log alone.
func TestArmingOpensRootfsAdmission(t *testing.T) {
	_, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	unarmed := "this box cannot run the instance: overlap swaps are not armed here"
	if got := rolloutwords.EventRootfsRefused; got != "this box cannot run the instance: %s" || rolloutwords.RootfsRefusedUnarmed != "overlap swaps are not armed here" {
		t.Fatalf("copy: %q %q", got, rolloutwords.RootfsRefusedUnarmed)
	}
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: "acme", Status: "ready",
		Hibernate: true, Runtime: registry.RuntimeRootfsV1}
	for name, c := range map[string]struct {
		store func(context.Context) (release.Store, error)
		armed bool
	}{
		"armed":       {func(context.Context) (release.Store, error) { return release.NewDirStore(t.TempDir()), nil }, true},
		"unavailable": {func(context.Context) (release.Store, error) { return nil, errors.New("no deployment store") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			svc, reg, dd := rolloutFixtureWith(t, true, &activator.SplitBackend{Exec: &activator.ExecBackend{ServedPools: testSharedPoolEvidence}})
			svc.GenerationsFile = release.GenerationsPath(dd)
			sink := &armSink{}
			svc.Logs = sink
			svc.MarkRootfsSwept()
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			if m := armRollout(ctx, overlapEnv(pub), svc, reg, dd, nil, c.store); (m != nil) != c.armed {
				t.Fatalf("armed = %v, want %v", m != nil, c.armed)
			}
			t.Cleanup(func() { svc.Shutdown(context.Background()) })
			rctx, rcancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer rcancel()
			req := httptest.NewRequest(http.MethodGet, "http://shop.example.com/", nil).WithContext(rctx)
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, req, rt, http.NotFoundHandler())
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status %d, want 503", rec.Code)
			}
			got := sink.has(unarmed)
			if got == c.armed {
				t.Fatalf("armed %v, unarmed event %v; events %v", c.armed, got, sink.list())
			}
		})
	}
}

type armSink struct {
	mu     sync.Mutex
	events []string
}

func (s *armSink) App(string, string, string, string) {}
func (s *armSink) Event(_, _, _, _, msg string) {
	s.mu.Lock()
	s.events = append(s.events, msg)
	s.mu.Unlock()
}
func (s *armSink) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}
func (s *armSink) has(msg string) bool {
	for _, e := range s.list() {
		if e == msg {
			return true
		}
	}
	return false
}

var _ activator.EventSink = (*armSink)(nil)
