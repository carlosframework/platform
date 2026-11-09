//go:build linux

package instancectl

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestSandboxFix1EgressRevokes(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "narrowing", true: "restart due"}[restart], func(t *testing.T) {
			policy := EgressPolicy{Allow: []string{"10.0.5.21"}}
			if restart {
				policy = EgressPolicy{}
			}
			ctl, e, unit := nudgeBox(t, "10.0.5.20/32 10.0.5.21/32", "", policy, nil)
			e.DueDir = t.TempDir()
			s := &Server{SandboxEffective: execsandbox.EffectiveSystemd, SandboxConfigErr: execsandbox.ErrConfig, Egress: e}
			s.bindSandboxEgress()
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/egress?host="+egressHost, nil))
			want := 204
			if restart {
				want = 502
			}
			if w.Code != want {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			if len(ctl.sets()) == 0 {
				t.Fatal("refused config suppressed revoke")
			}
			calls := ctl.takeCalls()
			if got := ctl.held[SliceName(egressHost)]; (restart && got != "") || (!restart && got != "10.0.5.21/32") {
				t.Fatalf("held allow=%q", got)
			}
			if !restart && !strings.Contains(strings.Join(calls, "\n"), "set-property --runtime "+unit+" IPAddressAllow=") {
				t.Fatal("running filter not nudged")
			}
			for _, call := range calls {
				if strings.HasPrefix(call, "try-restart ") {
					t.Fatalf("native start: %s", call)
				}
			}
			if restart {
				if !e.isRestartDue(SliceName(egressHost)) {
					t.Fatal("restart debt lost")
				}
				restored := newEgressAsserter(ctl, staticSource(policy, nil))
				restored.DueDir = e.DueDir
				restored.CgroupRoot = e.CgroupRoot
				next := &Server{SandboxEffective: execsandbox.EffectiveSystemd, Egress: restored}
				next.bindSandboxEgress()
				if !restored.isRestartDue(SliceName(egressHost)) {
					t.Fatal("restart debt not persisted")
				}
				if err := restored.Assert(context.Background(), egressHost); err != nil {
					t.Fatal(err)
				}
				if restored.isRestartDue(SliceName(egressHost)) {
					t.Fatal("recovered config failed to finish revoke")
				}
				if !strings.Contains(strings.Join(ctl.takeCalls(), "\n"), "try-restart "+unit) {
					t.Fatal("owed restart not retried")
				}
			} else if e.isRestartDue(SliceName(egressHost)) {
				t.Fatal("successful live narrowing left debt")
			}
		})
	}
}
