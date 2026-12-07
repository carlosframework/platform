package activator

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/pushsubmit"
	"github.com/carlosframework/platform/internal/registry"
)

// pushRecorder is a pushsubmit.Forwarder that records the stamped requests
// and answers each as Apple's 200.
type pushRecorder struct {
	mu    sync.Mutex
	calls []pushsubmit.SendRequest
}

func (p *pushRecorder) Send(_ context.Context, req pushsubmit.SendRequest) (int, pushsubmit.Answer, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req)
	return http.StatusOK, pushsubmit.Answer{Status: 200, APNsID: "0a6f8c1e-6c1b-4b8e-9d3c-2f0a1b2c3d4e"}, "", nil
}

func (p *pushRecorder) hosts() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.calls {
		out = append(out, c.Host)
	}
	return out
}

// pushPost sends one well-formed POST /v1/push on a control socket, whose
// body also names another host and app (test 8.2).
func pushPost(t *testing.T, ctl, bearer string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"device_token": "0a1b2c3d", "topic": "works.oficina.equipo", "push_type": "alert",
		"priority": 10, "environment": "production", "payload": map[string]any{"aps": map[string]any{"badge": 1}},
		"host": "someone-else.example.com", "app": "other", "account": "otheracct",
	})
	req, err := http.NewRequest(http.MethodPost, "http://carlos/v1/push", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := socketClient(ctl).Do(req)
	if err != nil {
		t.Fatalf("dial control socket %s: %v", ctl, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// POST /v1/push is mounted at BOTH bind sites (design decision 1), under
// its own condition: with Timers, UpdatesReader and Mail all nil it is
// still there, and with Push nil it is absent at both.
func TestPushMountedAtBothBindSites(t *testing.T) {
	t.Run("flat, mounted", func(t *testing.T) {
		b := testExecBackend(t)
		rec := &pushRecorder{}
		b.Push = rec
		ctl, token, stop := startAndReachControlSocket(t, b, "flatpush.example.com")
		defer stop()
		if code := pushPost(t, ctl, token); code != http.StatusOK {
			t.Fatalf("POST /v1/push on the flat socket = %d", code)
		}
		if h := rec.hosts(); len(h) != 1 || h[0] != "flatpush.example.com" {
			t.Fatalf("stamped hosts %v, want the socket's", h)
		}
		if code := pushPost(t, ctl, "not-the-token"); code != http.StatusUnauthorized {
			t.Fatalf("wrong bearer = %d", code)
		}
	})
	t.Run("flat, not mounted", func(t *testing.T) {
		b := testExecBackend(t)
		ctl, token, stop := startAndReachControlSocket(t, b, "flatnopush.example.com")
		defer stop()
		if code := pushPost(t, ctl, token); code != http.StatusNotFound {
			t.Fatalf("POST /v1/push with Push nil = %d, want 404", code)
		}
	})
	nested := func(t *testing.T, push pushsubmit.Forwarder) (string, string, func()) {
		b, rt := nestedBackend(t, &fakeControl{}, &fakeUnit{})
		b.GenContainment = true
		b.Push = push
		p0 := b.pathsFor(rt)
		if err := os.MkdirAll(p0.runDir, 0o750); err != nil {
			t.Fatal(err)
		}
		sock := nestedGenSocketIn(p0.runDir, 7)
		p, ctl, logs, _, err := b.prepareAt(rt, instancectl.RoleRun, sock, 7)
		if err != nil {
			t.Fatalf("prepareAt: %v", err)
		}
		if ctl == nil {
			t.Fatal("prepareAt bound no control listener")
		}
		env, err := readEnvFileBeneath(p.dataDir, rt.Host+".env")
		if err != nil {
			t.Fatal(err)
		}
		return sock + ".control", env["CARLOS_ADMIN_TOKEN"], func() {
			ctl.Close()
			if logs != nil {
				logs.Close()
			}
		}
	}
	t.Run("nested, mounted", func(t *testing.T) {
		rec := &pushRecorder{}
		ctl, token, stop := nested(t, rec)
		defer stop()
		if code := pushPost(t, ctl, token); code != http.StatusOK {
			t.Fatalf("POST /v1/push on the nested socket = %d", code)
		}
		if h := rec.hosts(); len(h) != 1 || h[0] == "someone-else.example.com" {
			t.Fatalf("stamped hosts %v", h)
		}
	})
	t.Run("nested, not mounted", func(t *testing.T) {
		ctl, token, stop := nested(t, nil)
		defer stop()
		if code := pushPost(t, ctl, token); code != http.StatusNotFound {
			t.Fatalf("POST /v1/push with Push nil = %d, want 404", code)
		}
	})
}

// Test 8.10 (design decision 10): CARLOS_PUSH=submit follows the bind and
// the mounted verb; anything else strips it, a tenant's own value
// included. The seed and one-shot paths strip it too.
func TestCarlosPushIsAgentOwned(t *testing.T) {
	rt := registry.Route{Host: "a.equipo.example.com", Account: "abcxyz", App: "equipo"}
	tenant := map[string]string{"CARLOS_PUSH": "submit", "APP": "1"}
	for _, c := range []struct {
		name    string
		push    pushsubmit.Forwarder
		control bool
		want    bool
	}{
		{"bound and mounted", &pushRecorder{}, true, true},
		{"no control socket", &pushRecorder{}, false, false},
		{"verb not mounted", nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := &ExecBackend{ServedPools: eligibleSharedPools, Push: c.push}
			for _, file := range []map[string]string{{}, tenant} {
				got := b.agentOwnedVars(rt, "/run/carlos/x.sock.control", file, c.control)
				v, ok := got["CARLOS_PUSH"]
				if c.want && (!ok || v != "submit") {
					t.Fatalf("file %v: CARLOS_PUSH = %q (present %v), want submit", file, v, ok)
				}
				if !c.want && ok {
					t.Fatalf("file %v: CARLOS_PUSH = %q, want it stripped", file, v)
				}
				if got["APP"] != file["APP"] {
					t.Fatalf("the tenant's own variable changed: %v", got)
				}
			}
		})
	}
	if _, ok := seedVars(tenant, rt.Host)["CARLOS_PUSH"]; ok {
		t.Fatal("seedVars kept CARLOS_PUSH")
	}
}
