package instancectl

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestPlan14GenerationLegacyLaunchTransport(t *testing.T) {
	ctl := &fakeCtl{}
	_, socket := serveOnSocket(t, ctl, func(s *Server) {
		s.ClaimStop = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("legacy request reached claim authority")
		})
	})
	c := NewClient(socket)
	x := StagedExe{Path: "/opt/carlos/versions/v1/app", Version: "v1", Digest: strings.Repeat("a", 64)}
	for name, run := range map[string]func(context.Context) error{
		"run-live": func(ctx context.Context) error { _, e := c.Start(ctx, "legacy.example", RoleRun, 536870912); return e },
		"run-staged": func(ctx context.Context) error {
			_, e := c.StartExe(ctx, "legacy.example", RoleRun, 536870912, x)
			return e
		},
		"generation-live": func(ctx context.Context) error { _, e := c.StartGen(ctx, "legacy.example", 7, 536870912); return e },
		"generation-staged": func(ctx context.Context) error {
			_, e := c.StartGenExe(ctx, "legacy.example", 7, 536870912, x)
			return e
		},
		"seed-live":   func(ctx context.Context) error { _, e := c.Seed(ctx, "legacy.example", 536870912); return e },
		"seed-staged": func(ctx context.Context) error { _, e := c.SeedExe(ctx, "legacy.example", 536870912, x); return e },
		"sidecar-live": func(ctx context.Context) error {
			_, e := c.Start(ctx, "legacy.example", RoleSidecar, 536870912)
			return e
		},
		"sidecar-staged": func(ctx context.Context) error {
			_, e := c.StartSidecarExe(ctx, "legacy.example", 536870912, x)
			return e
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := run(t.Context()); err == nil || !strings.Contains(err.Error(), ": 503:") {
				t.Fatalf("legacy launch did not meet root refusal: %v", err)
			}
		})
	}
	if got := ctl.joined(); got != "" {
		t.Fatalf("legacy launch reached systemctl: %s", got)
	}
}
