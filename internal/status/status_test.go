package status_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// flakyPutStore wraps a real release.Store and makes its first N Put calls
// return release.ErrCASConflict before delegating — a stand-in for another
// writer racing in between WriteBox's Get-etag and Put. Every other method
// (Get, List) is the embedded Store's real behavior.
type flakyPutStore struct {
	release.Store
	failCount int // Put calls left to fail before delegating
	putCalls  int
}

func (f *flakyPutStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	f.putCalls++
	if f.putCalls <= f.failCount {
		return "", release.ErrCASConflict
	}
	return f.Store.Put(ctx, key, body, ifMatch)
}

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

// TestRouteCountsJSONKeysAreSnakeCase locks RouteCounts' wire shape to the
// design spec's fleet.json example (docs/superpowers/specs/2026-08-01-fleet-
// status-page-design.md §2: {"static":2,"resident":3,"hibernating":4,
// "awake":1,"asleep":3}) — lowercase snake_case, not Go's default
// capitalized field names.
func TestRouteCountsJSONKeysAreSnakeCase(t *testing.T) {
	routes := []registry.Route{
		{Host: "a", Kind: "static"},
		{Host: "b", Kind: "instance"},
		{Host: "c", Kind: "instance", Hibernate: true, Socket: "/c.sock"},
	}
	listening := func(string) *bool { v := true; return &v }
	b := status.CollectBox(routes, status.Probes{MachineID: "m", Listening: listening}, time.Now())
	j, err := json.Marshal(b.Routes)
	if err != nil {
		t.Fatalf("marshal RouteCounts: %v", err)
	}
	for _, key := range []string{`"static"`, `"resident"`, `"hibernating"`, `"awake"`, `"asleep"`} {
		if !strings.Contains(string(j), key) {
			t.Errorf("RouteCounts JSON %s missing key %s", j, key)
		}
	}
	for _, key := range []string{`"Static"`, `"Resident"`, `"Hibernating"`, `"Awake"`, `"Asleep"`} {
		if strings.Contains(string(j), key) {
			t.Errorf("RouteCounts JSON %s carries capitalized Go field name %s", j, key)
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

// TestWriteBoxRetriesOnceOnCASConflict exercises the retry branch directly:
// the first Put loses the CAS race (something else wrote between WriteBox's
// Get and its Put), so WriteBox must re-read the etag and retry exactly
// once — and that retry must succeed.
func TestWriteBoxRetriesOnceOnCASConflict(t *testing.T) {
	dir := t.TempDir()
	real := release.NewDirStore(dir)
	flaky := &flakyPutStore{Store: real, failCount: 1}
	b := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Now())

	if err := status.WriteBox(context.Background(), flaky, b); err != nil {
		t.Fatalf("WriteBox with one transient conflict: %v", err)
	}
	if flaky.putCalls != 2 {
		t.Errorf("Put called %d times, want exactly 2 (fail once, retry once)", flaky.putCalls)
	}

	key := "status/boxes/" + b.Label + ".json"
	if _, _, err := real.Get(context.Background(), key); err != nil {
		t.Fatalf("Get %s after retry: %v", key, err)
	}
}

// TestWriteBoxReturnsErrorOnDoubleCASConflict proves WriteBox does NOT retry
// a second time: if the retried Put also loses the race, that error must
// reach the caller rather than being swallowed or retried forever.
func TestWriteBoxReturnsErrorOnDoubleCASConflict(t *testing.T) {
	dir := t.TempDir()
	real := release.NewDirStore(dir)
	flaky := &flakyPutStore{Store: real, failCount: 2}
	b := status.CollectBox(nil, status.Probes{MachineID: "m"}, time.Now())

	err := status.WriteBox(context.Background(), flaky, b)
	if err == nil {
		t.Fatal("WriteBox: want an error after two consecutive CAS conflicts, got nil")
	}
	if !errors.Is(err, release.ErrCASConflict) {
		t.Errorf("WriteBox error = %v, want it to wrap release.ErrCASConflict", err)
	}
	if flaky.putCalls != 2 {
		t.Errorf("Put called %d times, want exactly 2 (no third attempt)", flaky.putCalls)
	}
}
