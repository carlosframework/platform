package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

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

// FINDING 1 (review, 2026-08-22): readPublicIP is a single 2s best-effort
// IMDS attempt, re-run every tick — a transient throttle or blip returns ""
// exactly like a box that never had a public IP at all. Without a hold, a
// single hiccuped tick would blank a known-good EIP in the published file,
// costing every remote edge its dial address for this box's home-boxed
// hosts until the next successful tick (up to 5min + jitter). A pass
// reporting "" after a pass that reported "1.2.3.4" must keep "1.2.3.4".
func TestEdgesFileHoldsLastKnownGoodEIPOnTransientBlank(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}

	// Simulate a transient IMDS blip: this tick's probe returns "".
	if err := edgesFilePass(context.Background(), s, reg, "annie", "", &last); err != nil {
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
	if f.EIP != "1.2.3.4" {
		t.Fatalf("eip after a blank probe = %q, want held value %q", f.EIP, "1.2.3.4")
	}
}

// FINDING 2 (review, 2026-08-22, ruling): edge.Reload (internal/edge/edge.go)
// skips any route whose Status != "ready" — that gate is the deployment's
// own definition of "serves", so a pending/creating/failed row must not
// claim role:"home" here either. Hibernating routes stay Status "ready",
// so this filter excludes nothing a remote backhaul could actually reach.
func TestEdgesFileExcludesNonReadyRows(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "ready.example.com")
	if err := reg.Upsert(registry.Route{Host: "creating.example.com", Kind: "service", Addr: "10.0.0.2:3000", Status: "creating"}); err != nil {
		t.Fatal(err)
	}

	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &last); err != nil {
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
	if _, ok := f.Hosts["ready.example.com"]; !ok {
		t.Fatalf("hosts = %+v, want ready.example.com present", f.Hosts)
	}
	if _, ok := f.Hosts["creating.example.com"]; ok {
		t.Fatalf("hosts = %+v, want creating.example.com ABSENT (not ready, nothing serves it yet)", f.Hosts)
	}
}

// FINDING 3 (review, 2026-08-22): a catch-all claim's registry row is a real
// "*.parent" host (Task 3's reconcile pass derives it the same way
// edge.go's upstream map does). This writer performs no wildcard expansion
// — the row's Host lands in Hosts verbatim, exactly like every other row —
// so an exact-match reader must apply edge.go's lookupUpstream one-label
// rule itself; that contract is documented at the call site and in the
// spec, not enforced here.
func TestEdgesFileWildcardRowPublishesVerbatim(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "*.example.com", Kind: "service", Addr: "10.0.0.3:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}

	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie", "1.2.3.4", &last); err != nil {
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
	if r, ok := f.Hosts["*.example.com"]; !ok || r.Role != "home" {
		t.Fatalf("hosts = %+v, want \"*.example.com\" present verbatim with role home", f.Hosts)
	}
}

// FINDING 4 (review, 2026-08-22): every other test in this file round-trips
// through the edgesFile struct on both the write and the assert side, so a
// json-tag rename (e.g. "eip" -> "publicIP") would stay green everywhere
// while breaking Task 3's parser, which reads the wire bytes independently
// of this package's Go types. This test pins the RAW body against a
// hand-written literal matching the brief's exact schema string — every
// byte is fixed except the generation timestamp, which this fixed
// signature has no clock seam to inject (edgesFilePass takes no `now`
// parameter, per the brief's pinned interface); that one field is read
// back and re-inserted into the literal rather than relaxed by a regex.
func TestEdgesFileRawWireBodyMatchesSchema(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, "annie-welding", "99.81.104.219", &last); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/annie-welding.json")
	if err != nil {
		t.Fatal(err)
	}

	var probe struct {
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal(got, &probe); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, probe.Generation); err != nil {
		t.Fatalf("generation %q is not RFC3339: %v", probe.Generation, err)
	}

	want := `{"v":1,"box":"annie-welding","eip":"99.81.104.219","generation":"` +
		probe.Generation + `","hosts":{"app.example.com":{"role":"home"}}}`
	if string(got) != want {
		t.Fatalf("raw wire body =\n%s\nwant\n%s", got, want)
	}
}
