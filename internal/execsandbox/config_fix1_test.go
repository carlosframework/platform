package execsandbox

import (
	"errors"
	"testing"
)

func TestExecSandboxSharedResolver(t *testing.T) {
	env := map[string]string{"CARLOS_DEMO_BOX": "1", "CARLOS_DEMO_ACCOUNT": "demo", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example", "CARLOS_EXEC_SANDBOX": "auto"}
	get := func(k string) string { return env[k] }
	// auto never resolves to gvisor; on a demo box admission refuses it.
	if _, got, err := ResolveFromEnv(get); got != EffectiveSystemd || err != nil {
		t.Fatalf("auto: %s %v", got, err)
	}
	if _, _, err := Configure(get); !errors.Is(err, ErrUnset) {
		t.Fatalf("auto on a demo box admitted: %v", err)
	}
	for _, bad := range []string{"0", "invalid", "1"} {
		for _, configured := range []string{"", "auto", "systemd", "gvisor", "invalid"} {
			broken := map[string]string{"CARLOS_DEMO_BOX": bad, "CARLOS_EXEC_SANDBOX": configured}
			get := func(k string) string { return broken[k] }
			_, mode, err := ResolveFromEnv(get)
			want := EffectiveSystemd
			if configured == "gvisor" || configured == "invalid" {
				want = EffectiveGVisor
			}
			if mode != want || (err != nil) != (configured == "invalid") {
				t.Fatalf("demo %q sandbox %q: %s %v", bad, configured, mode, err)
			}
			if _, _, err := Configure(get); err == nil {
				t.Fatalf("control allowed invalid demo %q", bad)
			}
		}
	}
}
