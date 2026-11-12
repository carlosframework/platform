package host

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/status"
)

// Moved from joining_test.go (region HA P1a Task 2). A group box resolves
// its reference before the agent starts, whatever the claim and region HA
// switches say; any other box resolves nothing.
func TestAGroupBoxResolvesItsReferenceBeforeTheAgentStarts(t *testing.T) {
	quick := func(int) time.Duration { return time.Millisecond }
	for name, tc := range map[string]struct {
		env    map[string]string
		marked bool
	}{
		"group box, switches off": {env: map[string]string{hostenv.BoxReference: hostenv.GroupReference}, marked: true},
		"group box, switches on": {env: map[string]string{hostenv.BoxReference: hostenv.GroupReference, "CARLOS_HOST_CLAIM": "1", "CARLOS_REGION_HA": "1", "CARLOS_REGION": "eu-west-1"},
			marked: true},
		"other box, switches off": {env: map[string]string{}},
		"other box, switches on":  {env: map[string]string{"CARLOS_HOST_CLAIM": "1", "CARLOS_REGION_HA": "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			withGroupIdentity(t, "", "", nil)
			asked := 0
			groupIdentity = func() (string, string, error) {
				asked++
				if asked < 3 {
					return "", "", errors.New("IMDS answered 500")
				}
				return "123456789012", "i-0a61f580df1acfa65", nil
			}
			env := map[string]string{"CARLOS_DATA_DIR": t.TempDir()}
			maps.Copy(env, tc.env)
			getenv := groupEnv(env)
			var lines []string
			logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
			ranAt, label := -1, ""
			run := func() { ranAt = asked; label = metricsBoxLabel(getenv, "machine-1") }
			agentEntry(getenv, resolveGroupBoxReference, quick, logf, func() hafresh.Self { return hafresh.Self{Ref: "test-box"} }, run)
			want, ref := 0, status.Label("machine-1")
			if tc.marked {
				want, ref = 3, hostactors.GroupBoxReference("123456789012", "i-0a61f580df1acfa65")
			}
			if ranAt != want {
				t.Fatalf("agent after %d IMDS reads; want %d", ranAt, want)
			}
			if label != ref {
				t.Fatalf("the agent started with label %q, want %q", label, ref)
			}
			failures := 0
			for _, l := range lines {
				if strings.Contains(l, "IMDS answered 500") {
					failures++
				}
			}
			if tc.marked && failures != 2 {
				t.Fatalf("logged %d failures with their cause, want 2: %q", failures, lines)
			}
		})
	}
}

// Moved from joining_test.go (region HA P1a Task 2).
func TestAwaitGroupReferenceStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	failing := func() (string, error) { return "", errors.New("IMDS answered 500") }
	if awaitGroupReference(ctx, failing, func(int) time.Duration { return time.Hour }, func(string, ...any) {}) {
		t.Fatal("a stopped wait reported the reference resolved")
	}
	var got []time.Duration
	for n := 1; n <= 8; n++ {
		got = append(got, groupReferenceBackoff(n))
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("backoff %v, want %v", got, want)
	}
}
