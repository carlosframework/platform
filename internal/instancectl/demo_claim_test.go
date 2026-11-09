package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoClaimFreezeClientCancellation(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer r.Body.Close()
		var req DemoFreezeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.OperationID != "operation" || r.URL.Path != "/demo-freeze" || r.Method != "POST" {
			t.Error("freeze wire changed")
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := &Client{Dial: func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.FreezeDemo(ctx, demo.Descriptor{}, "operation") }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("request did not arrive")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancellation lost")
		}
	case <-time.After(time.Second):
		t.Fatal("freeze did not cancel")
	}
}

func TestDemoClaimFreezeRecovery(t *testing.T) {
	for _, fault := range []string{"restartBeforeAck", "otherHold", "foreignLifetime", "unheld", "noGuard", "unprovenStop", "missingCgroupTree", "unknownCgroup", "populated", "missingRoute", "allGenerations"} {
		t.Run(fault, func(t *testing.T) {
			op, _ := demobuild.NewJobID()
			d := demo.Descriptor{ID: "AAAAAAAAAAAAAAAAAAAAAA", Host: "bright-otter-42.example.com", Lifetime: "life", ExpiresAt: time.Now().Add(time.Hour).Unix()}
			rt := &registry.Route{Host: d.Host, Account: "shop", App: "tmp-demo-bright-otter-42", DemoID: d.ID, DemoHost: d.Host, DemoLifetime: d.Lifetime, DemoExpiresAt: d.ExpiresAt, Status: "moving", HoldOp: "demo-claim/" + op}
			cg := t.TempDir()
			slice := filepath.Join(cg, parentSlices, SliceName(d.Host))
			if e := os.MkdirAll(slice, 0700); e != nil {
				t.Fatal(e)
			}
			events := "populated 0\n"
			if fault == "unknownCgroup" {
				events = "unknown\n"
			}
			if fault == "populated" {
				events = "populated 1\n"
			}
			if e := os.WriteFile(filepath.Join(slice, "cgroup.events"), []byte(events), 0600); e != nil {
				t.Fatal(e)
			}
			switch fault {
			case "otherHold":
				rt.HoldOp = "other"
			case "foreignLifetime":
				rt.DemoLifetime = "other"
			case "unheld":
				rt.Status = "ready"
			case "missingRoute":
				rt = nil
			}
			var stopped []string
			s := &Server{removeSandbox: func(string) error { return nil }, DemoBox: true, DemoConfig: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com"}, HostDemo: func(string) (*registry.Route, error) { return rt, nil }, CgroupRoot: cg, cgroupWaitBudget: 10 * time.Millisecond, ExeRoot: t.TempDir(), DropInDir: t.TempDir()}
			if fault == "missingCgroupTree" {
				s.CgroupRoot = filepath.Join(cg, "missing")
			}
			if e := os.Mkdir(filepath.Join(s.ExeRoot, GenKey(d.Host, 7)), 0700); e != nil {
				t.Fatal(e)
			}
			if e := os.Mkdir(filepath.Join(s.DropInDir, GenUnitName(d.Host, 8)+".d"), 0700); e != nil {
				t.Fatal(e)
			}
			s.Systemctl = func(ctx context.Context, args ...string) (string, error) {
				switch args[0] {
				case "list-jobs":
					return "", nil
				case "list-units":
					return GenUnitName(d.Host, 6) + " loaded active running\n" + GenUnitName("sibling.example.com", 3) + " loaded active running\n", nil
				case "stop":
					stopped = append(stopped, args[1])
					if fault == "unprovenStop" {
						return "", errors.New("unproven")
					}
					return "", nil
				case "show":
					if strings.Contains(strings.Join(args, " "), runProofProperties) {
						return systemd257Stopped(args[len(args)-1]), nil
					}
					return "ActiveState=inactive\n", nil
				}
				t.Fatalf("unexpected command %v", args)
				return "", nil
			}
			if fault != "noGuard" {
				s.DemoPurgeGuard = func(ctx context.Context, f func() error) error { return f() }
			}
			for attempt := 0; attempt < 2; attempt++ {
				raw, _ := json.Marshal(DemoFreezeRequest{Demo: d, OperationID: op})
				out := httptest.NewRecorder()
				s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-freeze", bytes.NewReader(raw)))
				want := 409
				if fault == "restartBeforeAck" || fault == "allGenerations" {
					want = 204
				}
				if out.Code != want {
					t.Fatalf("status %d want %d: %s", out.Code, want, out.Body.String())
				}
			}
			if fault == "otherHold" || fault == "foreignLifetime" || fault == "unheld" || fault == "missingRoute" || fault == "noGuard" {
				if len(stopped) != 0 {
					t.Fatal("refusal stopped something")
				}
			}
			if fault == "allGenerations" || fault == "restartBeforeAck" {
				for _, unit := range []string{UnitName(RoleRun, d.Host), GenUnitName(d.Host, 6), GenUnitName(d.Host, 7), GenUnitName(d.Host, 8), SliceName(d.Host)} {
					count := 0
					for _, got := range stopped {
						if got == unit {
							count++
						}
					}
					if count != 2 {
						t.Fatalf("%s stopped %d times", unit, count)
					}
				}
			}
			for _, unit := range stopped {
				if strings.Contains(unit, "sibling") {
					t.Fatal("sibling stopped")
				}
			}
			if rt != nil && fault == "otherHold" && rt.HoldOp != "other" {
				t.Fatal("other hold altered")
			}
		})
	}
}

func TestDemoClaimFreezeStartGate(t *testing.T) {
	for _, query := range []string{"", "&gen=7", "&gen=8&exe=/opt/carlos/versions/v1/shop/app"} {
		for _, missing := range []bool{false, true} {
			s := &Server{DemoBox: true, HostDemo: func(string) (*registry.Route, error) {
				if missing {
					return nil, nil
				}
				return &registry.Route{DemoID: "AAAAAAAAAAAAAAAAAAAAAA", Status: "moving", HoldOp: "demo-claim/operation"}, nil
			}}
			called := false
			h := s.demoHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
			out := httptest.NewRecorder()
			h.ServeHTTP(out, httptest.NewRequest("POST", "/start?host=bright-otter-42.example.com"+query, nil))
			if called || out.Code != 409 {
				t.Fatal("held or unknown start dispatched")
			}
		}
	}
}

func TestDemoClaimFreezeStrictRequest(t *testing.T) {
	for _, body := range []string{`{"path":"/data/source.db"}`, `{"operationId":"one","operationId":"two"}`, strings.Repeat(" ", 16385) + `{}`} {
		s := &Server{DemoBox: true, DemoPurgeGuard: func(context.Context, func() error) error { t.Fatal("invalid request reached guard"); return nil }}
		out := httptest.NewRecorder()
		s.Handler().ServeHTTP(out, httptest.NewRequest("POST", "/demo-freeze", strings.NewReader(body)))
		if out.Code != 400 {
			t.Fatalf("status=%d", out.Code)
		}
	}
}
