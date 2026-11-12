package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

// drillViewFixtures are the carlos instances list outputs the stateless
// replicas drill (scripts/stateless-replicas-drill) parses, rendered by the
// real printInstancesList. The drill is its own program and cannot import
// this package, so its parser is tested against these files, and this test
// keeps them equal to what the renderer prints today: a change to the
// table's labels or layout fails here until the fixtures are rewritten
// (CARLOS_DRILL_FIXTURES_UPDATE=1) and the drill's parser tests pass again.
func drillViewFixtures() map[string][]apiInstanceRecord {
	no, yes := false, true
	host := "shop.example.com"
	copy := func(box, version, state string, healthy bool) replicas.Copy {
		return replicas.Copy{Box: box, Version: version, State: state, Healthy: healthy, WorkersRunning: 1, WorkersDeclared: 1}
	}
	base := func(health, status string, copies ...replicas.Copy) apiInstanceRecord {
		return apiInstanceRecord{Host: host, Region: "fleet/pi", Channel: "stable", Health: health, Runtime: "rootfs-v1",
			Hibernate: &no, DesiredCopies: len(copies), Copies: copies, DeployStatus: status, CreatedAt: "2026-11-11", CreatedBy: "ops"}
	}
	other := apiInstanceRecord{Host: "other.example.com", Region: "fleet/pi", Channel: "stable", Health: "Running", Hibernate: &no}
	asleep := base("Asleep", "")
	asleep.Hibernate = &yes
	return map[string][]apiInstanceRecord{
		// The hard-stop: one copy running and healthy, the other down.
		"one-of-two.txt": {base("Running", "", copy("pi-1", "v1", "running", true), copy("pi-2", "v1", "down", false))},
		// A copy whose box is not assigned yet.
		"one-of-two-missing.txt": {base("Running", "", copy("pi-1", "v1", "running", true), replicas.Copy{State: "missing"})},
		// Both copies back, after a good deploy.
		"two-of-two-done.txt": {base("Running", "deploy complete", copy("pi-1", "v2", "running", true), copy("pi-2", "v2", "running", true)), other},
		// The failing release: no copy moved.
		"two-of-two-failed.txt": {base("Running", "the release command failed, so no copy switched to the new build", copy("pi-1", "v2", "running", true), copy("pi-2", "v2", "running", true))},
		// Scaled down to one copy: no copies table.
		"one-copy.txt": {base("Running", "")},
		// One copy that is not running.
		"one-copy-asleep.txt":         {asleep},
		"one-copy-not-responding.txt": {base("Not responding", "")},
	}
}

func TestReplicaDrillViewFixturesMatchRenderer(t *testing.T) {
	dir := filepath.Join("scripts", "stateless-replicas-drill", "testdata", "view")
	update := os.Getenv("CARLOS_DRILL_FIXTURES_UPDATE") == "1"
	for name, recs := range drillViewFixtures() {
		var buf bytes.Buffer
		printInstancesList(&buf, recs)
		path := filepath.Join(dir, name)
		if update {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: %v (rewrite with CARLOS_DRILL_FIXTURES_UPDATE=1)", name, err)
		}
		if !bytes.Equal(want, buf.Bytes()) {
			t.Fatalf("%s is not what carlos instances list prints now; rewrite it with CARLOS_DRILL_FIXTURES_UPDATE=1 and rerun the drill's tests:\n--- fixture\n%s--- renderer\n%s", name, want, buf.Bytes())
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, ok := drillViewFixtures()[e.Name()]; !ok {
			t.Fatalf("%s: a fixture no renderer case produces", e.Name())
		}
	}
}
