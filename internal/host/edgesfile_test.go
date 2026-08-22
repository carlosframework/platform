package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func edgesTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

// seedRoute upserts a minimal ready route under the given host — any served
// kind does for these tests, since edgesFilePass folds every kind in
// (the serving-class split is the reader's business, Task 3).
func seedRoute(t *testing.T, reg *registry.Registry, host string) {
	t.Helper()
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
}

// putCountingStore wraps a release.Store and counts Put calls — the same
// wrap-and-count idiom agent_test.go's countingStore uses for Get, applied
// to Put so the change-gate test can pin "second identical pass writes
// nothing" without inspecting store internals.
type putCountingStore struct {
	release.Store
	puts int
}

func (p *putCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	p.puts++
	return p.Store.Put(ctx, key, body, ifMatch)
}

func TestEdgesFilePublishesHomedHosts(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(got, &f); err != nil {
		t.Fatal(err)
	}
	if f.V != 1 || f.Box != "annie" || f.EIP != "1.2.3.4" {
		t.Fatalf("file = %+v", f)
	}
	if r, ok := f.Hosts["app.example.com"]; !ok || r.Role != "home" {
		t.Fatalf("hosts = %+v", f.Hosts)
	}
	if f.Generation == "" {
		t.Fatal("generation must be stamped")
	}
	if got, want := edgesFileKey("annie"), "control/edges/annie.json"; got != want {
		t.Fatalf("edgesFileKey = %q, want %q", got, want)
	}
}

// A box with no discoverable public IP still publishes the file, with
// "eip":"" — the DR runbook's hosts list must not depend on IMDS working.
func TestEdgesFilePublishesWithEmptyEIP(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "", &lastBody); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(got, &f); err != nil {
		t.Fatal(err)
	}
	if f.EIP != "" {
		t.Fatalf("eip = %q, want empty", f.EIP)
	}
	if _, ok := f.Hosts["app.example.com"]; !ok {
		t.Fatalf("hosts = %+v, want app.example.com present despite empty eip", f.Hosts)
	}
}

func TestEdgesFileSkipsWriteWhenUnchanged(t *testing.T) {
	real := release.NewDirStore(t.TempDir())
	s := &putCountingStore{Store: real}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	if s.puts != 1 {
		t.Fatalf("first pass puts = %d, want 1", s.puts)
	}

	// Second pass, identical registry state: a fresh generation timestamp
	// would differ from the first pass's, but the change-gate excludes
	// Generation, so this must not write.
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	if s.puts != 1 {
		t.Fatalf("unchanged second pass puts = %d, want still 1 (no write)", s.puts)
	}

	// A registry change makes the next pass write again.
	seedRoute(t, reg, "second.example.com")
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	if s.puts != 2 {
		t.Fatalf("changed third pass puts = %d, want 2", s.puts)
	}
}
