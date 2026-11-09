package status

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestExecSandboxStatus(t *testing.T) {
	for _, ready := range []bool{false, true} {
		report := &LayoutReport{Mode: "nested", ExecSandbox: &ExecSandbox{Configured: "auto", Effective: "gvisor", Runsc: &RunscStatus{Version: "release-20261102.0", SHA256: strings.Repeat("a", 64)}, Ready: ready, Blocked: "probe-blocked"}, Rows: map[string]RowLayout{"demo.example.com": {Layout: "nested", Sandbox: "gvisor"}}}
		box := CollectBox(nil, Probes{MachineID: "box", Layout: report}, time.Now())
		raw, err := json.Marshal(box)
		if err != nil {
			t.Fatal(err)
		}
		var round Box
		if err := json.Unmarshal(raw, &round); err != nil {
			t.Fatal(err)
		}
		if round.Metrics == nil || !reflect.DeepEqual(round.Metrics.Layout, report) {
			t.Fatalf("round trip: %s", raw)
		}
		for _, s := range []string{`"exec_sandbox":`, `"configured":"auto"`, `"effective":"gvisor"`, `"runsc":`, `"sha256":`, `"ready":`, `"blocked":"probe-blocked"`, `"sandbox":"gvisor"`} {
			if !strings.Contains(string(raw), s) {
				t.Errorf("missing %s: %s", s, raw)
			}
		}
		store := release.NewDirStore(t.TempDir())
		if err := WriteBox(context.Background(), store, box); err != nil {
			t.Fatal(err)
		}
		fleet, err := BuildFleet(context.Background(), store, nil, time.Now(), 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		public, _ := json.Marshal(fleet)
		for _, s := range []string{"exec_sandbox", "sandbox", "probe-blocked", "release-20261102.0"} {
			if strings.Contains(string(public), s) {
				t.Fatalf("private data leaked: %s", public)
			}
		}
	}
	var old LayoutReport
	if err := json.Unmarshal([]byte(`{"mode":"nested","rows":{"sleep":{"layout":"nested"}}}`), &old); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(old)
	if old.ExecSandbox != nil || old.Rows["sleep"].Sandbox != "" || strings.Contains(string(raw), "sandbox") {
		t.Fatalf("old report guessed: %s", raw)
	}
}

func TestExecSandboxStatusDryRunFixtures(t *testing.T) {
	routes, probes := dryRunFixtures()
	raw, err := json.Marshal(CollectBox(routes, probes, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range []string{"dryrun-sandbox-host-4242.invalid", "dryrun-sandbox-pin-4242", "dryrun-sandbox-blocked-4242"} {
		if !strings.Contains(string(raw), needle) {
			t.Fatalf("dry-run fixture lacks %q", needle)
		}
		if len(ScanForLeaks([]byte(needle), dryRunMetricsNeedles)) == 0 {
			t.Fatalf("dry-run scanner misses %q", needle)
		}
	}
}
