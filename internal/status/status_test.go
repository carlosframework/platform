package status_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestBandBoundaries(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		frac *float64
		want string
	}{
		{f(0.69), "plenty"}, {f(0.70), "getting-full"},
		{f(0.90), "getting-full"}, {f(0.91), "at-capacity"},
	}
	for _, c := range cases {
		got := status.CollectBox(nil, status.Probes{MachineID: "m", DiskFrac: c.frac}, time.Now()).Capacity
		if got == nil || *got != c.want {
			t.Errorf("frac %v: got %v want %s", *c.frac, got, c.want)
		}
	}
	if b := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Now()); b.Capacity != nil || b.Load != nil {
		t.Error("unknown fractions must band to null, not a word")
	}
}

func TestAwakeAsleepNullWhenUnreadable(t *testing.T) {
	routes := []registry.Route{{Host: "a", Kind: "instance", Hibernate: true, Socket: "/x.sock"}}
	b := status.CollectBox(routes, status.Probes{MachineID: "m"}, time.Now()) // nil Listening
	if b.Routes.Awake != nil || b.Routes.Asleep != nil {
		t.Error("nil socket probe must publish null, never 0")
	}
}

func TestLabelStableAndOpaque(t *testing.T) {
	a, b := status.Label("machine-1"), status.Label("machine-1")
	if a != b || a == "" || strings.Contains(a, "machine") {
		t.Errorf("label %q must be stable and never contain the machine id", a)
	}
}

func TestSnapshotJSONCarriesNoHostnames(t *testing.T) {
	routes := []registry.Route{{Host: "secret.example.com", Kind: "instance", Status: "ready"}}
	b := status.CollectBox(routes, status.Probes{MachineID: "ip-10-0-0-7"}, time.Now())
	j, _ := json.Marshal(b)
	for _, leak := range []string{"secret", "example.com", "ip-10-0-0-7"} {
		if strings.Contains(string(j), leak) {
			t.Errorf("snapshot leaked %q: %s", leak, j)
		}
	}
}

// TestWriteBoxPutsUnderLabeledKey isn't in the plan's Step-1 listing, but
// WriteBox is part of the exported contract Task 3 relies on — worth locking
// down that it actually lands the box at the key CollectBox's label implies.
func TestWriteBoxPutsUnderLabeledKey(t *testing.T) {
	dir := t.TempDir()
	store := release.NewDirStore(dir)
	b := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Now())

	if err := status.WriteBox(context.Background(), store, b); err != nil {
		t.Fatalf("WriteBox: %v", err)
	}

	key := "status/boxes/" + b.Label + ".json"
	got, _, err := store.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	var round status.Box
	if err := json.Unmarshal(got, &round); err != nil {
		t.Fatalf("unmarshal written box: %v", err)
	}
	if round.Label != b.Label {
		t.Errorf("round-tripped label %q, want %q", round.Label, b.Label)
	}
}

// TestWriteBoxOverwritesOnSecondTick proves WriteBox is last-writer-wins for
// a given label: boxes publish every 5 minutes to the same key, so a
// create-only Put (which fails once the object exists) would break on the
// second tick. Both calls must succeed, and the second call's content must
// be what a reader sees afterward.
func TestWriteBoxOverwritesOnSecondTick(t *testing.T) {
	dir := t.TempDir()
	store := release.NewDirStore(dir)
	ctx := context.Background()

	first := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Unix(1000, 0))
	if err := status.WriteBox(ctx, store, first); err != nil {
		t.Fatalf("first WriteBox: %v", err)
	}

	second := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Unix(2000, 0))
	if err := status.WriteBox(ctx, store, second); err != nil {
		t.Fatalf("second WriteBox (must overwrite, not conflict): %v", err)
	}

	key := "status/boxes/" + second.Label + ".json"
	got, _, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get %s: %v", key, err)
	}
	var round status.Box
	if err := json.Unmarshal(got, &round); err != nil {
		t.Fatalf("unmarshal written box: %v", err)
	}
	if !round.GeneratedAt.Equal(second.GeneratedAt) {
		t.Errorf("stored box has GeneratedAt %v, want the second write's %v (second write must win)", round.GeneratedAt, second.GeneratedAt)
	}
}
