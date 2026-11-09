package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/execsandbox"
)

func TestGVisorSwapUsesOriginalRun(t *testing.T) {
	resetRollout(t)
	placement := stubPlacementCheck(t, nil)
	for _, value := range []string{"overlap", "hold", "", "off", "invalid"} {
		t.Run(value, func(t *testing.T) {
			eb := &activator.ExecBackend{SandboxEffective: execsandbox.EffectiveGVisor}
			if swapArming(func(key string) string {
				if key == "CARLOS_SWAP" {
					return value
				}
				return ""
			}, eb) {
				t.Fatal("gVisor enabled generations")
			}
			if got := rolloutUnarmed(); got != rolloutExecSandbox {
				t.Fatalf("reason = %q", got)
			}
			if *placement != 0 {
				t.Fatal("attempted a generation placement")
			}
		})
	}
}
