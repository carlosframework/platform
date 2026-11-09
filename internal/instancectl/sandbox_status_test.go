package instancectl

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func sandboxReportClient(t *testing.T, status int, rep ProbeReport, expected execsandbox.Effective) *Client {
	t.Helper()
	c := NewClient("test", expected)
	c.Build = "test-build"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(BuildHeader, "test-build")
		writeJSON(w, status, rep)
	}))
	t.Cleanup(srv.Close)
	c.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(srv.URL, "http://"))
	}
	return c
}

func TestAgentSandboxReadyMode(t *testing.T) {
	for _, mode := range []execsandbox.Effective{"", execsandbox.EffectiveSystemd, execsandbox.EffectiveGVisor} {
		c := sandboxReportClient(t, 200, ProbeReport{Ready: true, Sandbox: mode}, execsandbox.EffectiveGVisor)
		err := c.Ready(context.Background())
		if mode == execsandbox.EffectiveGVisor && err != nil || mode != execsandbox.EffectiveGVisor && !errors.Is(err, execsandbox.ErrMismatch) {
			t.Fatalf("mode %q: %v", mode, err)
		}
	}
}

func TestAgentSandboxStatusPreservesBlockedRootReport(t *testing.T) {
	state := execsandbox.State{Configured: execsandbox.GVisor, Effective: execsandbox.EffectiveGVisor, RunscVersion: "pinned", RunscSHA256: "sha", Blocked: "EXEC-SANDBOX-RUNSC"}
	c := sandboxReportClient(t, 503, ProbeReport{Sandbox: state.Effective, ExecSandbox: &state}, state.Effective)
	got, err := c.SandboxStatus(context.Background())
	var nr *NotReadyError
	if !errors.As(err, &nr) || got != state {
		t.Fatalf("status %+v, %v", got, err)
	}
	c.Dial = func(context.Context, string) (net.Conn, error) { return nil, errors.New("transport unavailable") }
	got, err = c.SandboxStatus(context.Background())
	if err == nil || got.Ready || got.Blocked == "" || got.RunscVersion != "" {
		t.Fatalf("transport retained ready state: %+v %v", got, err)
	}
}

func TestAgentSandboxOldRootKeepsRestartGuidance(t *testing.T) {
	for _, status := range []int{204, 503} {
		c := sandboxReportClient(t, status, ProbeReport{}, execsandbox.EffectiveGVisor)
		c.Build = "new-build"
		err := c.Ready(context.Background())
		var stale *StaleBuildError
		if !errors.As(err, &stale) || !strings.Contains(err.Error(), "restart carlos-instance-control.service") {
			t.Fatalf("status %d: %v", status, err)
		}
	}
}
