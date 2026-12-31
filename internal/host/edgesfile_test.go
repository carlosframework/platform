package host

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "", &lastBody); err != nil {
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	if s.puts != 1 {
		t.Fatalf("first pass puts = %d, want 1", s.puts)
	}

	// Second pass, identical registry state: a fresh generation timestamp
	// would differ from the first pass's, but the change-gate excludes
	// Generation, so this must not write.
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	if s.puts != 1 {
		t.Fatalf("unchanged second pass puts = %d, want still 1 (no write)", s.puts)
	}

	// A registry change makes the next pass write again.
	seedRoute(t, reg, "second.example.com")
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}

	// Simulate a transient IMDS blip: this tick's probe returns "".
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "", &last); err != nil {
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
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

// A sidecar row is READY — that is what makes it runnable — so the readiness
// filter above lets it straight through, and this file is published to every
// box in the deployment. That matters more than it looks: a REMOTE edge has
// no sidecar row and never sees a Kind, so edge.Reload's refusal cannot
// protect it. It misses on its own upstream lookup, reads this file through
// the home map, and backhauls — dialing the home box with the sidecar's own
// name as SNI. The same entry also satisfies deploymentHost, which is what
// admits a name to the cert machinery.
//
// So the guarantee has to be made by the WRITER, exactly as
// publishResidentFleetBindings makes it: a sidecar is never advertised as
// served, by this box or any other.
func TestEdgesFileNeverPublishesASidecar(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "ready.example.com")
	// Minted the way the sidecar reconcile pass mints one: ready, and
	// carrying neither socket nor addr, because nothing dials it.
	if err := reg.Upsert(registry.Route{
		Host: "bot.eleven.bdm.sidecar.internal", Kind: "sidecar",
		App: "eleven", Account: "bdm", Status: "ready", Provisioned: true,
	}); err != nil {
		t.Fatal(err)
	}

	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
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
		t.Fatalf("hosts = %+v, want the ordinary route still published", f.Hosts)
	}
	if _, ok := f.Hosts["bot.eleven.bdm.sidecar.internal"]; ok {
		t.Fatalf("hosts = %+v, want the sidecar ABSENT — publishing it makes every remote edge a backhaul door onto a member nothing may dial", f.Hosts)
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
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
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "quiet-harbour", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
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

	want := `{"v":1,"box":"quiet-harbour","eip":"203.0.113.10","hibernation_configured":false,"serves_shared_pool":false,"accepts_inbound":false,"named_pools":[],"burst_notices":true,"ha_handover":1,"capabilities":["names-2"],"moves_protocol":0,"seeds_protocol":0,"addrs":null,"generation":"` +
		probe.Generation + `","hosts":{"app.example.com":{"role":"home","platform":false,"route_account":"bab"}}}`
	if string(got) != want {
		t.Fatalf("raw wire body =\n%s\nwant\n%s", got, want)
	}
}

// FINDING 5 (task 1, 2026-08-22): region is additive to the pinned schema —
// this extends FINDING 4's raw-body pin rather than replacing it. Two
// bodies, byte for byte: an unresolved region (edgesFileRegion's "" case —
// off EC2, no CARLOS_AWS_REGION override) must produce the IDENTICAL bytes
// FINDING 4 already pins (no "region" key at all, omitempty), and a
// resolved region must insert exactly `"region":"eu-west-1"` between "eip"
// and "generation" — the struct field order — with nothing else disturbed.
// This test drives edgesFilePass directly with the resolved value; the
// resolution contract itself (override wins, IMDS otherwise, trimmed) is
// pinned separately in TestEdgesFileRegionResolution.
func TestEdgesFileRawWireBodyRegionField(t *testing.T) {
	t.Parallel()
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	genOf := func(t *testing.T, body []byte) string {
		t.Helper()
		var probe struct {
			Generation string `json:"generation"`
		}
		if err := json.Unmarshal(body, &probe); err != nil {
			t.Fatal(err)
		}
		return probe.Generation
	}

	t.Run("unset region is omitted entirely", func(t *testing.T) {
		var last []byte
		if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "quiet-harbour", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
		if err != nil {
			t.Fatal(err)
		}
		gen := genOf(t, got)
		want := `{"v":1,"box":"quiet-harbour","eip":"203.0.113.10","hibernation_configured":false,"serves_shared_pool":false,"accepts_inbound":false,"named_pools":[],"burst_notices":true,"ha_handover":1,"capabilities":["names-2"],"moves_protocol":0,"seeds_protocol":0,"addrs":null,"generation":"` +
			gen + `","hosts":{"app.example.com":{"role":"home","platform":false,"route_account":"bab"}}}`
		if string(got) != want {
			t.Fatalf("raw wire body (region unset) =\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("set region is inserted between eip and generation", func(t *testing.T) {
		s2, reg2 := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
		seedRoute(t, reg2, "app.example.com")
		var last []byte
		if err := edgesFilePass(context.Background(), s2, reg2, edgesFile{Box: "quiet-harbour", Region: "eu-west-1", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
		got, _, err := s2.Get(context.Background(), "control/edges/quiet-harbour.json")
		if err != nil {
			t.Fatal(err)
		}
		gen := genOf(t, got)
		want := `{"v":1,"box":"quiet-harbour","eip":"203.0.113.10","region":"eu-west-1","hibernation_configured":false,"serves_shared_pool":false,"accepts_inbound":false,"named_pools":[],"burst_notices":true,"ha_handover":1,"capabilities":["names-2"],"moves_protocol":0,"seeds_protocol":0,"addrs":null,"generation":"` +
			gen + `","hosts":{"app.example.com":{"role":"home","platform":false,"route_account":"bab"}}}`
		if string(got) != want {
			t.Fatalf("raw wire body (region set) =\n%s\nwant\n%s", got, want)
		}
	})
}

// Plan re-ruling (2026-08-23, review catch): CARLOS_REGION is the CARLOS
// placement code ("ie"), NOT an AWS region — Task 5's
// ChangeResourceRecordSets would reject it batch-wide, so the field's
// value must come from CARLOS_AWS_REGION / IMDS instead, never
// CARLOS_REGION. edgesFileRegion is the pure half of that contract
// (getenv/probe-injectable, domainsTickConfig's own shape) — this pins
// override-wins, unset-and-no-probe-answer → "", and trimming on both
// inputs, all without a live IMDS server.
func TestEdgesFileRegionResolution(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}

	cases := []struct {
		name   string
		env    map[string]string
		probed string
		want   string
	}{
		{
			name:   "override set wins over the probed value",
			env:    map[string]string{"CARLOS_AWS_REGION": "eu-west-1"},
			probed: "us-east-1",
			want:   "eu-west-1",
		},
		{
			name:   "override set, untrimmed, wins and is trimmed",
			env:    map[string]string{"CARLOS_AWS_REGION": "  eu-west-1  "},
			probed: "us-east-1",
			want:   "eu-west-1",
		},
		{
			name:   "override unset falls back to the probed value",
			env:    map[string]string{},
			probed: "eu-west-1",
			want:   "eu-west-1",
		},
		{
			name:   "override unset, probed value untrimmed, is trimmed",
			env:    map[string]string{},
			probed: "  eu-west-1  ",
			want:   "eu-west-1",
		},
		{
			name:   "CARLOS_REGION (the placement code) is never consulted",
			env:    map[string]string{"CARLOS_REGION": "ie"},
			probed: "",
			want:   "",
		},
		{
			name:   "unset override and no probe answer (off EC2) is empty, not an error",
			env:    map[string]string{},
			probed: "",
			want:   "",
		},
		{
			name:   "blank override (set but empty) does not shadow the probed value",
			env:    map[string]string{"CARLOS_AWS_REGION": ""},
			probed: "eu-west-1",
			want:   "eu-west-1",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := edgesFileRegion(env(c.env), c.probed); got != c.want {
				t.Fatalf("edgesFileRegion() = %q, want %q", got, c.want)
			}
		})
	}
}

// FINDING 6 (task 1, 2026-08-22, the plan-2 final review's Important 1): a
// freshly ARMED loop must seed its change-gate from whatever this box last
// published, or two bugs follow — see seedEdgesFileGate's doc. This test
// pins the seed-then-pass contract directly: a process that primes its
// *last from seedEdgesFileGate, then runs a pass against UNCHANGED registry
// state, must write ZERO times. Before this task, edgesFileLoop always
// started with a bare `var last []byte`, so the very first tick after any
// restart always wrote — this is the regression that closes.
func TestEdgesFileSeedGateSkipsWriteOnUnchangedBucketState(t *testing.T) {
	real := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	// A prior process (or the prior pass of this one) already published.
	var priming []byte
	if err := edgesFilePass(context.Background(), real, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &priming); err != nil {
		t.Fatal(err)
	}

	// A fresh process arms: seed the gate from the bucket, as edgesFileLoop
	// now does at loop arm.
	last := seedEdgesFileGate(context.Background(), real, "annie")
	if last == nil {
		t.Fatal("seedEdgesFileGate returned nil, want the prior file's gate body")
	}

	counting := &putCountingStore{Store: real}
	if err := edgesFilePass(context.Background(), counting, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	if counting.puts != 0 {
		t.Fatalf("puts = %d, want 0 — a seeded gate against unchanged state must not write", counting.puts)
	}
}

// The restart-blip case named in the final review: a process restarts,
// arms, and its very FIRST tick hits both a transient IMDS blank AND a real
// registry change (so the pass must write). The write must still carry the
// bucket's held EIP, not the blank probe — seedEdgesFileGate's dual
// contract (gate AND EIP hold) has to survive an ACTUAL write, not just a
// no-op pass, or the hold half of the fix is unverified.
func TestEdgesFileSeedHoldsEIPThroughRestartBlip(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	var priming []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &priming); err != nil {
		t.Fatal(err)
	}

	last := seedEdgesFileGate(context.Background(), s, "annie")
	if last == nil {
		t.Fatal("seedEdgesFileGate returned nil, want the prior file's gate body")
	}

	// This tick both hits a transient IMDS blip AND sees a real registry
	// change, so the pass must write.
	seedRoute(t, reg, "second.example.com")
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "", &last); err != nil {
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
		t.Fatalf("eip after restart + blank probe = %q, want held %q", f.EIP, "1.2.3.4")
	}
	if _, ok := f.Hosts["second.example.com"]; !ok {
		t.Fatalf("hosts = %+v, want second.example.com present — the write must carry the real registry change too", f.Hosts)
	}
}

// Without the seed, a fresh *last is nil and edgesFilePass's own hold guard
// (`*last != nil`) cannot fire — this pins that this really is the bug the
// two tests above close, not a tautology of the hold logic that would pass
// regardless of seeding.
func TestEdgesFileUnseededLastPublishesBlankEIPOnFirstTickBlip(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	var priming []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &priming); err != nil {
		t.Fatal(err)
	}

	// The pre-fix shape: a fresh process's *last starts nil (no seed read).
	var unseeded []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "", &unseeded); err != nil {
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
		t.Fatalf("eip = %q, want blank — demonstrating why the seed in the tests above is load-bearing, not incidental", f.EIP)
	}
}

// Self-review: does the seed interact correctly with the change gate when
// the bucket file PREDATES the region field? A box upgraded to this build
// finds a bucket file an older build left with no "region" key at all.
// Seeding *last from it must not treat this build's first pass — the one
// that finally sets a real region — as unchanged: Region participates in
// the change gate exactly like every other field (edgesFilePass's doc), so
// a seeded pre-region gate and a fresh body WITH region differ in bytes and
// must write exactly once, not zero and not on every tick after.
func TestEdgesFileSeedPreRegionBucketWritesOnceWhenRegionArrives(t *testing.T) {
	real := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")

	// Hand-written exactly as a pre-region build would have left it in the
	// bucket: no "region" key present.
	preRegion := []byte(`{"v":1,"box":"annie","eip":"1.2.3.4","generation":"2026-08-01T00:00:00Z","hosts":{"app.example.com":{"role":"home"}}}`)
	if err := putReplacing(context.Background(), real, edgesFileKey("annie"), preRegion); err != nil {
		t.Fatal(err)
	}

	last := seedEdgesFileGate(context.Background(), real, "annie")
	if last == nil {
		t.Fatal("seedEdgesFileGate returned nil")
	}

	// This build now has CARLOS_REGION set: the first pass must write, once.
	counting := &putCountingStore{Store: real}
	if err := edgesFilePass(context.Background(), counting, reg, edgesFile{Box: "annie", Region: "eu-west-1", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	if counting.puts != 1 {
		t.Fatalf("puts = %d, want 1 — a region arriving on a seeded pre-region body is a real change", counting.puts)
	}
	got, _, err := real.Get(context.Background(), edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(got, &f); err != nil {
		t.Fatal(err)
	}
	if f.Region != "eu-west-1" {
		t.Fatalf("region = %q, want eu-west-1", f.Region)
	}

	// A second, identical-region pass must not write again — the gate now
	// includes region on both sides.
	if err := edgesFilePass(context.Background(), counting, reg, edgesFile{Box: "annie", Region: "eu-west-1", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	if counting.puts != 1 {
		t.Fatalf("puts after unchanged second pass = %d, want still 1", counting.puts)
	}
}

// The class mark (#300): platform-minted rows carry platform:true; a stray
// operator row does not, so no remote edge derives a wildcard parent from it.
func TestEdgesFileMarksPlatformRows(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	for _, r := range []registry.Route{
		{Host: "app.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true},
		{Host: "prov.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3001", Status: "ready", Provisioned: true},
		{Host: "stray.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3002", Status: "ready"},
		{Host: "pending.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3003", Status: "pending", Platform: true},
	} {
		if err := reg.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]struct {
			Platform bool `json:"platform"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{"app.acct.apps.test": true, "prov.acct.apps.test": true, "stray.acct.apps.test": false} {
		if got := f.Hosts[host].Platform; got != want {
			t.Errorf("%s platform = %v; want %v", host, got, want)
		}
	}
	if _, ok := f.Hosts["pending.acct.apps.test"]; ok {
		t.Error("a non-ready row is published regardless of class")
	}
	// The mark is always written, so a keyless host object can only mean a
	// pre-mark publisher.
	if !strings.Contains(string(body), `"stray.acct.apps.test":{"role":"home","platform":false,`) {
		t.Errorf("mark not emitted for an unclassed row: %s", body)
	}
}

// #287: attached custom domains are published under their own names —
// only when their primary is served AND their DNS points here, marked as
// aliases, never platform-class, catch-alls never, and never over a real
// route. Detaching one republishes without it.
func TestEdgesFilePublishesPointingAliasesOfServedPrimaries(t *testing.T) {
	withheldAliasSaid = sync.Map{} // once per PROCESS: isolate from -count>1
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "app.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "pending.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3001", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "real.example.net", Kind: "service", Addr: "10.0.0.1:3002", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []registry.RouteAlias{
		{Alias: "www.customer.com", Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "pointing"},
		{Alias: "unpointed.customer.com", Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "elsewhere"},
		{Alias: "fresh.customer.com", Host: "app.acct.apps.test", Account: "acct", App: "app"},
		{Alias: "*.customer.com", Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "pointing"},
		{Alias: "orphan.example.org", Host: "pending.acct.apps.test", Account: "acct", App: "pending", DNSStatus: "pointing"},
		{Alias: "real.example.net", Host: "app.acct.apps.test", Account: "acct", App: "app", DNSStatus: "pointing"}, // shadowed
	} {
		if err := reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	type hostView struct {
		Role     string `json:"role"`
		Platform bool   `json:"platform"`
		Alias    bool   `json:"alias"`
	}
	publish := func() map[string]hostView {
		t.Helper()
		var lastBody []byte
		if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(context.Background(), "control/edges/annie.json")
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Hosts map[string]hostView `json:"hosts"`
		}
		if err := json.Unmarshal(body, &f); err != nil {
			t.Fatal(err)
		}
		return f.Hosts
	}
	buf := captureLogBuffer(t)
	hosts := publish()
	h, ok := hosts["www.customer.com"]
	if !ok || h.Role != "home" || !h.Alias || h.Platform {
		t.Errorf("www.customer.com = %+v, %v; want home, alias, not platform", h, ok)
	}
	for _, absent := range []string{"unpointed.customer.com", "fresh.customer.com", "*.customer.com", "orphan.example.org"} {
		if _, ok := hosts[absent]; ok {
			t.Errorf("%s must not be published", absent)
		}
	}
	if h := hosts["real.example.net"]; !h.Platform || h.Alias {
		t.Errorf("an alias colliding with a real route displaced the route's entry: %+v", h)
	}
	// A withheld alias says so once per process, not once per pass.
	publish()
	publish()
	if n := strings.Count(buf.String(), "unpointed.customer.com not published"); n != 1 {
		t.Errorf("withheld line logged %d times over 3 passes; want 1:\n%s", n, buf.String())
	}
	// Detach: gone on the next pass.
	if err := reg.DeleteAlias("www.customer.com"); err != nil {
		t.Fatal(err)
	}
	if _, ok := publish()["www.customer.com"]; ok {
		t.Error("a detached alias was still published")
	}
}

// #305: delegated customer wildcard parents publish as "*.<parent>" in their
// own class — never platform, never over an existing key.
func TestEdgesFilePublishesDelegatedWildcardParents(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.acct.apps.test")
	if err := reg.Upsert(registry.Route{Host: "*.taken.example", Kind: "service", Addr: "10.0.0.1:3001", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	// customer.example has a served catch-all (Catchall claim) → dial half
	// too; certonly.example is a Wildcard claim without Catchall → cert
	// half only; pending.example's catch-all points at an unserved primary.
	if err := reg.Upsert(registry.Route{Host: "pend.acct.apps.test", Kind: "service", Addr: "10.0.0.1:3002", Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []registry.RouteAlias{
		{Alias: "*.customer.example", Host: "app.acct.apps.test", Account: "acct", App: "app"},
		{Alias: "*.pending.example", Host: "pend.acct.apps.test", Account: "acct", App: "pend"},
	} {
		if err := reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []registry.WildcardDomain{
		{Host: "customer.example", Account: "acct", App: "app"},
		{Host: "certonly.example", Account: "acct", App: "app"},
		{Host: "pending.example", Account: "acct", App: "pend"},
		{Host: "*.odd.example", Account: "acct", App: "app"}, // never written by the pass; refused here too
		{Host: "taken.example", Account: "acct", App: "app"}, // a real route owns the key
	} {
		if err := reg.UpsertWildcardDomain(w); err != nil {
			t.Fatal(err)
		}
	}
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]struct {
			Role     string `json:"role"`
			Platform bool   `json:"platform"`
			Wildcard bool   `json:"wildcard"`
			Alias    bool   `json:"alias"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	// Marked alias BECAUSE the dial half is on: a catch-all we serve is a
	// materialized claim, and DeploymentRoutes keys the whole "is this
	// somebody's real route" question on that mark. See the end-to-end
	// tripwire below for what an unmarked row does to the claim.
	h, ok := f.Hosts["*.customer.example"]
	if !ok || h.Role != "home" || !h.Wildcard || h.Platform || !h.Alias {
		t.Fatalf("*.customer.example = %+v, %v; want home, wildcard, alias, not platform", h, ok)
	}
	for _, name := range []string{"*.certonly.example", "*.pending.example"} {
		h, ok := f.Hosts[name]
		if !ok || h.Role != "wildcard" || !h.Wildcard || h.Platform || h.Alias {
			t.Errorf("%s = %+v, %v; want the cert half only (role wildcard, unmarked)", name, h, ok)
		}
	}
	if _, ok := f.Hosts["*.*.odd.example"]; ok {
		t.Error("a malformed wildcard_domains row was published")
	}
	// A real route owns the key: it keeps role and class, and the parent's
	// class is added — the reader must still load the PEM everywhere. It
	// stays UNMARKED, which is the other half of the mark's meaning: this
	// hostname really is served as a route, so it must go on outranking any
	// claim another box makes on the same name.
	if h := f.Hosts["*.taken.example"]; !h.Platform || !h.Wildcard || h.Role != "home" || h.Alias {
		t.Errorf("route-owned key = %+v; want platform AND wildcard, role home, unmarked", h)
	}
}

// The tripwire on a loop that ran in production: a served catch-all published
// without the alias mark is read back by DeploymentRoutes as evidence that
// some live box serves that hostname as a REAL route, so the next
// domains.ReconcileAliases pass refuses the very claim that produced the row
// and deletes the alias. Deleting it turns the dial half off, which drops the
// row, which lets the pass after that recreate it — and the name flaps
// on/off forever (*.woodstar.app, every 5-6 minutes, down about half the
// time). Neither half is wrong alone, so only an end-to-end check catches it:
// publish with the real publisher, then fold with the real reader.
func TestEdgesFileServedCatchAllIsNotItsOwnDeploymentRoute(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.acct.apps.test")
	if err := reg.UpsertAlias(registry.RouteAlias{
		Alias: "*.customer.example", Host: "app.acct.apps.test", Account: "acct", App: "app",
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertWildcardDomain(registry.WildcardDomain{
		Host: "customer.example", Account: "acct", App: "app",
	}); err != nil {
		t.Fatal(err)
	}
	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := status.WriteBox(context.Background(), s, status.Box{Label: "annie", GeneratedAt: now}); err != nil {
		t.Fatal(err)
	}

	routes := edgesfile.DeploymentRoutes(context.Background(), s, now)
	if routes["*.customer.example"] {
		t.Errorf("routes = %v, want the served catch-all NOT counted as a real route — counting it makes the claim refuse itself every pass", routes)
	}
	// The join really happened: without this, an empty set would pass the
	// assertion above for the wrong reason (a snapshot/label mismatch reads
	// as "nothing known", which is permissive by contract).
	if !routes["app.acct.apps.test"] {
		t.Fatalf("routes = %v, want the box's real route counted — the fold did not join", routes)
	}
}

// The whole EIP fold rests on ONE identity: the `box` name this loop
// publishes under and the `label` the status snapshot is written under must
// be the same string, or edgesfile.EdgeIPs' liveness join drops every edge
// silently and the deployment's edge set degrades to env-only forever — a
// failure with no error, no log line and no red test.
//
// They are the same today because both resolve through metricsBoxLabel over
// the same machine id: edgesFileLoop calls it directly, and statusTick's
// snapshot label is status.Label(Probes.MachineID), which is exactly what
// metricsBoxLabel falls through to off a fleet box. (A fleet box never gets
// here: edgesFileLoop returns early on shouldSkipPublisherElection.) This
// test is the tripwire on that, end to end through the real fold.
func TestEdgesFileBoxNameJoinsTheStatusSnapshotLabel(t *testing.T) {
	const machineID = "ip-10-0-0-7"
	notAFleetBox := func(string) string { return "" }

	box := metricsBoxLabel(notAFleetBox, machineID)
	snapshot := status.CollectBox(nil, status.Probes{MachineID: machineID}, time.Now())
	if box != snapshot.Label {
		t.Fatalf("edges file box %q vs status snapshot label %q — the fold's liveness join needs one name", box, snapshot.Label)
	}

	ctx := context.Background()
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	if err := edgesFilePass(ctx, s, reg, edgesFile{Box: box, Region: "eu-west-1", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.7", &last); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, s, snapshot); err != nil {
		t.Fatal(err)
	}
	got := edgesfile.EdgeIPs(ctx, s, nil, time.Now())
	if len(got) != 1 || got[0] != "203.0.113.7" {
		t.Fatalf("fold = %v, want this box's own EIP — the two writers disagree about its name", got)
	}
}

// The placement code (issue #329): CARLOS_REGION verbatim, additive between
// region and generation, omitted entirely when the box has none — the
// console's armed-placement gate stays dormant on a fleet that never
// publishes it, which is what makes roll order irrelevant.
func TestEdgesFileRawWireBodyPlacementField(t *testing.T) {
	t.Parallel()
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "quiet-harbour", Region: "eu-west-2", Placement: "uk", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		Placement  string `json:"placement"`
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal(got, &probe); err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"box":"quiet-harbour","eip":"203.0.113.10","region":"eu-west-2","placement":"uk","hibernation_configured":false,"serves_shared_pool":false,"accepts_inbound":false,"named_pools":[],"burst_notices":true,"ha_handover":1,"capabilities":["names-2"],"moves_protocol":0,"seeds_protocol":0,"addrs":null,"generation":"` +
		probe.Generation + `","hosts":{"app.example.com":{"role":"home","platform":false,"route_account":"bab"}}}`
	if string(got) != want {
		t.Fatalf("raw wire body (placement set) =\n%s\nwant\n%s", got, want)
	}

	// Unset placement publishes no key at all.
	s2, reg2 := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg2, "app.example.com")
	var last2 []byte
	if err := edgesFilePass(context.Background(), s2, reg2, edgesFile{Box: "quiet-harbour", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last2); err != nil {
		t.Fatal(err)
	}
	got2, _, err := s2.Get(context.Background(), "control/edges/quiet-harbour.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got2), "placement") {
		t.Fatalf("raw wire body with no CARLOS_REGION carries a placement key: %s", got2)
	}
}

// Data-bucket coordinates (instance-move spec): published verbatim from the
// hibernate env pair, absent when unset — the same additive rule as
// placement.
func TestEdgesFileRawWireBodyDataBucketFields(t *testing.T) {
	t.Parallel()
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "quiet-harbour", Region: "eu-west-2", Placement: "uk", DataBucket: "carlos-tito-uk-1", DataBucketRegion: "eu-west-2"}, "203.0.113.10", &last); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		DataBucket       string `json:"data_bucket"`
		DataBucketRegion string `json:"data_bucket_region"`
	}
	if err := json.Unmarshal(got, &probe); err != nil {
		t.Fatal(err)
	}
	if probe.DataBucket != "carlos-tito-uk-1" || probe.DataBucketRegion != "eu-west-2" {
		t.Fatalf("data bucket fields = %+v", probe)
	}
	s2, reg2 := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg2, "app.example.com")
	var last2 []byte
	if err := edgesFilePass(context.Background(), s2, reg2, edgesFile{Box: "quiet-harbour", Region: "", Placement: "", DataBucket: "", DataBucketRegion: ""}, "203.0.113.10", &last2); err != nil {
		t.Fatal(err)
	}
	got2, _, err := s2.Get(context.Background(), "control/edges/quiet-harbour.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got2), "data_bucket") {
		t.Fatalf("unset hibernate env still published a data_bucket key: %s", got2)
	}
}

// --- #162: the replica placement's edges-file entries ----------------------

// TestEdgesFilePublishesReplicaEntries pins the data plane of replica
// placements: a served row minted from a role=replica record — the Replica
// mark set, Account/App carried so the account apex derives — publishes its
// own host and the account's platform apex under role "home" with the
// replica mark set. A PLAIN row never gains the mark, whatever placement the
// box publishes; the mark is the row's, not the box's. (Raw map decode, not
// the struct: the test is about the WIRE, and a struct field would make an
// omitempty typo invisible.)
func TestEdgesFilePublishesReplicaEntries(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{
		Host: "acme-uk.go.tito.io", Slug: "acme-uk", Kind: "service", Addr: "10.0.0.1:3000",
		Status: "ready", Account: "bab", App: "tito", Region: "uk",
		Replica: true,
	}); err != nil {
		t.Fatal(err)
	}
	// The home row, on the same box only for the test's convenience — its
	// entries must NOT carry the mark even when it sits here.
	if err := reg.Upsert(registry.Route{
		Host: "acme.go.tito.io", Slug: "acme", Kind: "service", Addr: "10.0.0.2:3000",
		Status: "ready", Account: "bab", App: "tito", Region: "ie",
	}); err != nil {
		t.Fatal(err)
	}

	var lastBody []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "ukbox", Placement: "uk"}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(context.Background(), "control/edges/ukbox.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Hosts map[string]struct {
			Role    string `json:"role"`
			Replica bool   `json:"replica"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(got, &raw); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acme-uk.go.tito.io"} {
		h, ok := raw.Hosts[name]
		if !ok {
			t.Errorf("replica row published nothing at %s (hosts: %+v)", name, raw.Hosts)
			continue
		}
		if h.Role != "home" || !h.Replica {
			t.Errorf("%s = %+v, want role home with the replica mark", name, h)
		}
	}
	if h := raw.Hosts["acme.go.tito.io"]; h.Replica {
		t.Errorf("the home row's entry carries the replica mark: %+v — the mark is the ROW's, and the home row is not a replica", h)
	}
	// The account apex is deliberately NOT published: a name the replica box
	// has no local row for must not be claimed (an apex key here would let
	// foldHomes' first-sorted-box rule hand the apex dial target to a
	// replica box fleet-wide).
	if _, ok := raw.Hosts["tito.bab"]; ok {
		t.Errorf("replica row published the account apex tito.bab — a name this box has no local row for must not be claimed (hosts: %+v)", raw.Hosts)
	}
}

// TestEdgesFileReplicaMarkFollowsTheRow pins the fail-closed default: a
// plain served row publishes exactly as before #162 — no replica key at all
// on the wire — on a box with no placement published, with no placement, or
// with any placement. The mark cannot leak from the box's identity into an
// unrelated row.
func TestEdgesFileReplicaMarkFollowsTheRow(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{
		Host: "acme.go.tito.io", Kind: "service", Addr: "10.0.0.1:3000",
		Status: "ready",
	}); err != nil {
		t.Fatal(err)
	}
	for _, ident := range []edgesFile{{Box: "annie"}, {Box: "annie", Placement: "uk"}} {
		var lastBody []byte
		if err := edgesFilePass(context.Background(), s, reg, ident, "1.2.3.4", &lastBody); err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Get(context.Background(), "control/edges/annie.json")
		if err != nil {
			t.Fatal(err)
		}
		var raw struct {
			Hosts map[string]struct {
				Replica bool `json:"replica"`
			} `json:"hosts"`
		}
		if err := json.Unmarshal(got, &raw); err != nil {
			t.Fatal(err)
		}
		if h, ok := raw.Hosts["acme.go.tito.io"]; ok && h.Replica {
			t.Errorf("hosts = %+v, want no replica mark on a plain row (box placement %q)", raw.Hosts, ident.Placement)
		}
	}
}

// ---- owners (#175 P7, the edge-local door) ---------------------------------

// publishHosts runs one pass on box "annie" and reads its hosts back.
func publishHosts(t *testing.T, reg *registry.Registry) map[string]edgeHost {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	return f.Hosts
}

func ownedRoute(t *testing.T, reg *registry.Registry, host, account, app string) {
	t.Helper()
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Account: account, App: app}); err != nil {
		t.Fatal(err)
	}
}

func wantOwner(t *testing.T, hosts map[string]edgeHost, host, account, app string) {
	t.Helper()
	h, ok := hosts[host]
	if !ok {
		t.Fatalf("%s not published: %+v", host, hosts)
	}
	if h.Account != account || h.App != app {
		t.Errorf("%s owner = %q/%q, want %q/%q", host, h.Account, h.App, account, app)
	}
}

// A home row publishes its own account and app, which the door checks
// remotely. A row with no app has no owner a door key could name.
func TestEdgesFilePublishesTheOwnerOfAHomeRow(t *testing.T) {
	reg := edgesTestRegistry(t)
	ownedRoute(t, reg, "acme.go.tito.io", "bae", "titogo")
	ownedRoute(t, reg, "*.go.tito.io", "bae", "titogo")
	seedRoute(t, reg, "appless.example.com")
	hosts := publishHosts(t, reg)
	wantOwner(t, hosts, "acme.go.tito.io", "bae", "titogo")
	wantOwner(t, hosts, "*.go.tito.io", "bae", "titogo")
	wantOwner(t, hosts, "appless.example.com", "", "")
}

// An alias is served by its primary's route, so it carries the primary's
// owner, not the alias row's own columns.
func TestEdgesFilePublishesAnAliasWithItsPrimarysOwner(t *testing.T) {
	withheldAliasSaid = sync.Map{}
	reg := edgesTestRegistry(t)
	ownedRoute(t, reg, "acme.go.tito.io", "bae", "titogo")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "tickets.acme.com", Host: "acme.go.tito.io",
		Account: "bae", App: "somethingelse", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	wantOwner(t, publishHosts(t, reg), "tickets.acme.com", "bae", "titogo")
}

// The served catch-all carries the wildcard claim's owner, when the primary
// it serves agrees.
func TestEdgesFilePublishesTheServedCatchAllsOwner(t *testing.T) {
	reg := edgesTestRegistry(t)
	ownedRoute(t, reg, "acme.go.tito.io", "bae", "titogo")
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "*.acme.com", Host: "acme.go.tito.io", Account: "bae", App: "titogo"}); err != nil {
		t.Fatal(err)
	}
	for _, w := range []registry.WildcardDomain{
		{Host: "acme.com", Account: "bae", App: "titogo"},
		{Host: "certonly.com", Account: "bae", App: "titogo"},
	} {
		if err := reg.UpsertWildcardDomain(w); err != nil {
			t.Fatal(err)
		}
	}
	hosts := publishHosts(t, reg)
	wantOwner(t, hosts, "*.acme.com", "bae", "titogo")
	// The cert half dials nothing, so it names no owner.
	wantOwner(t, hosts, "*.certonly.com", "", "")
}

// Review focus 2: a hostname whose path prefixes reach two apps publishes no
// owner, nor does its alias, so the door refuses it remotely. A hostname whose
// prefixes all reach one app still publishes that owner.
func TestEdgesFilePublishesNoOwnerForAMixedPathPrefixHostname(t *testing.T) {
	withheldAliasSaid = sync.Map{}
	reg := edgesTestRegistry(t)
	ownedRoute(t, reg, "ti.to", "bae", "titogo")
	ownedRoute(t, reg, "a.go.tito.io", "bae", "titogo")
	ownedRoute(t, reg, "b.classic.tito.io", "bae", "classic")
	ownedRoute(t, reg, "one.example", "bae", "titogo")
	for _, p := range []registry.RoutePath{
		{Host: "ti.to", Prefix: "a", Target: "a.go.tito.io", Account: "bae", App: "titogo"},
		{Host: "ti.to", Prefix: "b", Target: "b.classic.tito.io", Account: "bae", App: "titogo"},
		{Host: "one.example", Prefix: "a", Target: "a.go.tito.io", Account: "bae", App: "titogo"},
	} {
		if err := reg.UpsertPath(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "tickets.example", Host: "ti.to", Account: "bae", App: "titogo", DNSStatus: "pointing"}); err != nil {
		t.Fatal(err)
	}
	hosts := publishHosts(t, reg)
	wantOwner(t, hosts, "ti.to", "", "")
	wantOwner(t, hosts, "tickets.example", "", "")
	wantOwner(t, hosts, "one.example", "bae", "titogo")
	wantOwner(t, hosts, "b.classic.tito.io", "bae", "classic")
}

// The two eligibility fields are NOT omitempty: absent means "a writer
// that predates the field" (unknown), false means "no" (spec §6.1).
func TestEdgesFileRawWireBodyEligibilityFields(t *testing.T) {
	t.Parallel()
	for _, want := range []bool{true, false} {
		s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
		seedRoute(t, reg, "app.example.com")
		var last []byte
		ident := edgesFile{Box: "quiet-harbour", Region: "eu-west-2", Placement: "uk",
			ServesSharedPool: want, AcceptsInbound: want}
		if err := edgesFilePass(context.Background(), s, reg, ident, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]any
		if err := json.Unmarshal(got, &raw); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"serves_shared_pool", "accepts_inbound"} {
			v, present := raw[k]
			if !present || v != want {
				t.Fatalf("%s = %v (present %v), want %v always published", k, v, present, want)
			}
		}
	}
}

// What the loop publishes is the reconcile config's own answer, for every
// spelling an operator might write. CARLOS_POOLS=",tito" parses to
// ["tito"] (agent.go's parser drops empty elements), so it does NOT serve
// the shared pool and must publish false (codex R3-3).
func TestEdgesFileEligibilityFollowsTheReconcileConfig(t *testing.T) {
	cases := []struct {
		pools, inbound string
		shared, accept bool
	}{
		{"", "", true, true},
		{"tito", "", false, true},
		{",tito", "", false, true},
		{"@shared,hapair", "", true, true},
		{"@shared", "", true, true},
		{"cohort1,hapair", "", false, true},
		{"", "none", true, false},
		{"tito", "NONE", false, false},
	}
	for _, c := range cases {
		getenv := func(k string) string {
			switch k {
			case "CARLOS_POOLS":
				return c.pools
			case "CARLOS_INBOUND":
				return c.inbound
			}
			return ""
		}
		shared, inbound, _ := edgesFileEligibility(getenv)
		cfg := provisionTickConfig(getenv)
		wantShared, wantInbound := cfg.SharedInstanceEligibility()
		if shared != wantShared || inbound != wantInbound {
			t.Fatalf("%+v: published (%v, %v) but the reconciler says (%v, %v)", c, shared, inbound, wantShared, wantInbound)
		}
		if shared != c.shared || inbound != c.accept {
			t.Fatalf("%+v: got (%v, %v), want (%v, %v)", c, shared, inbound, c.shared, c.accept)
		}
	}
}

// R9: the box publishes the fingerprint of its secrets key's public half,
// never the key; no key, or a key that does not parse, publishes nothing.
func TestEdgesFileSecretsKeyFingerprint(t *testing.T) {
	t.Parallel()
	priv, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	privB64 := base64.StdEncoding.EncodeToString(priv.Bytes())
	pubB64 := base64.StdEncoding.EncodeToString(priv.PublicKey().Bytes())
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_SECRETS_KEY" {
				return v
			}
			return ""
		}
	}
	want := appconfig.KeyFingerprint(priv.PublicKey())
	if got := edgesFileSecretsFP(env(privB64)); got != want {
		t.Fatalf("with a key = %q, want %q", got, want)
	}
	for _, v := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if got := edgesFileSecretsFP(env(v)); got != "" {
			t.Errorf("CARLOS_SECRETS_KEY=%q published %q, want nothing", v, got)
		}
	}

	for _, fp := range []string{want, ""} {
		s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
		seedRoute(t, reg, "app.example.com")
		var last []byte
		ident := edgesFile{Box: "quiet-harbour", Region: "eu-west-2", Placement: "uk", SecretsKeyFP: fp}
		if err := edgesFilePass(context.Background(), s, reg, ident, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
		if err != nil {
			t.Fatal(err)
		}
		has := strings.Contains(string(body), `"secrets_key_fp"`)
		if has != (fp != "") {
			t.Fatalf("fp %q: key present = %v in %s", fp, has, body)
		}
		for _, secret := range []string{privB64, pubB64} {
			if strings.Contains(string(body), secret) {
				t.Fatal("the edges file carries key material")
			}
		}
	}
}

// replica-generations-1 (region HA storage generations, §9): every box at
// this release publishes it, whatever its switches, so the gate can see
// that a pool is ready before generations are turned on for it.
func TestEdgesFilePublishesGenerationsCapability(t *testing.T) {
	for _, env := range []map[string]string{
		{},
		{"CARLOS_REGION_HA": "1"},
		{"CARLOS_HA_GENERATIONS": "on"},
		{"CARLOS_HA_GENERATIONS": "0", "CARLOS_REGION_HA": "0"},
	} {
		caps := edgesFileCapabilities(func(k string) string { return env[k] })
		if n := slices.Index(caps, "replica-generations-1"); n < 0 || slices.Index(caps[n+1:], "replica-generations-1") >= 0 {
			t.Fatalf("%v: capabilities %v, want replica-generations-1 once", env, caps)
		}
	}
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	ident := edgesFile{Box: "annie", BoxID: "annie", Capabilities: edgesFileCapabilities(func(string) string { return "" })}
	var last []byte
	if err := edgesFileWrite(context.Background(), s, reg, ident, "203.0.113.10", &last, false); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesfile.PlacementView
	if err := json.Unmarshal(body, &f); err != nil || !slices.Contains(f.Capabilities, "replica-generations-1") {
		t.Fatalf("published capabilities %v (%v)", f.Capabilities, err)
	}
}

func TestEdgesFileCapabilityFollowsTheFlag(t *testing.T) {
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CARLOS_REGION_HA" {
				return v
			}
			return ""
		}
	}
	// lifetimes-1 is the lifetimes cutover's box floor, published always,
	// as is replica-generations-1, the storage generations floor.
	if got := edgesFileCapabilities(env("")); !slices.Equal(got, []string{"lifetimes-1", "replica-generations-1", "refuses-generations-lock-1", "names-2"}) {
		t.Fatalf("unset: %v", got)
	}
	if got := edgesFileCapabilities(env("1")); !slices.Equal(got, []string{"lifetimes-1", "replica-generations-1", "region-ha-1", "refuses-generations-lock-1", "names-2"}) {
		t.Fatalf("set: %v", got)
	}
	if got := edgesFileCapabilities(env("0")); !slices.Equal(got, []string{"lifetimes-1", "replica-generations-1", "refuses-generations-lock-1", "names-2"}) {
		t.Fatalf("\"0\" is off: %v", got)
	}
}

// The lifetimes cutover's box floor through the real publisher (self-serve
// moves plan 1, Task 4): with region HA off and nothing changing, the edges
// file carries lifetimes-1 and is written once, so its generation stands
// while the box stays healthy (the console takes liveness from the status
// report instead).
func TestEdgesFilePublishesTheLifetimesFloor(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	none := func(string) string { return "" }
	ident := edgesFile{Box: "annie", BoxID: "annie", Capabilities: edgesFileCapabilities(none)}
	var last []byte
	if err := edgesFileWrite(context.Background(), s, reg, ident, "203.0.113.10", &last, false); err != nil {
		t.Fatal(err)
	}
	b1, e1, err := s.Get(context.Background(), edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesfile.PlacementView
	if err := json.Unmarshal(b1, &f); err != nil || !slices.Equal(f.Capabilities, []string{capLifetimes1, capReplicaGenerations1, boxchoice.RefusesGenerationsLockCapability, edgesfile.NamesCapability}) {
		t.Fatalf("capabilities = %v (%v), want [lifetimes-1 replica-generations-1 refuses-generations-lock-1 names-2]", f.Capabilities, err)
	}
	if err := edgesFileWrite(context.Background(), s, reg, ident, "203.0.113.10", &last, false); err != nil {
		t.Fatal(err)
	}
	if _, e2, _ := s.Get(context.Background(), edgesFileKey("annie")); e2 != e1 {
		t.Fatal("an unchanged edges file was rewritten")
	}
}

func TestEdgesFileRawWireBodyCarriesBoxEvidence(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	ident := edgesFile{Box: "annie", BoxID: "i-0abc", Capabilities: []string{"region-ha-1"},
		Headroom: &edgeHeadroom{MemFreeMiB: 2210, DiskFreeMiB: 31200, Awake: 14}}
	if err := edgesFilePass(context.Background(), s, reg, ident, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"box_id":       `"i-0abc"`,
		"capabilities": `["region-ha-1","names-2"]`,
		"headroom":     `{"mem_free_mib":2210,"disk_free_mib":31200,"awake":14}`,
	} {
		if string(raw[key]) != want {
			t.Errorf("%s = %s, want %s", key, raw[key], want)
		}
	}
	if _, ok := raw["draining"]; ok {
		t.Error("draining:false must be omitted")
	}
}

func TestEdgesFileOmitsBoxEvidenceWhenAbsent(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, _ := s.Get(context.Background(), "control/edges/annie.json")
	for _, key := range []string{"box_id", "draining", "headroom"} {
		if bytes.Contains(body, []byte(`"`+key+`"`)) {
			t.Errorf("%s present in %s", key, body)
		}
	}
}

// Every file this build writes says it accepts probe-burst notices, whatever
// identity it was handed: the edge's interceptor is in every build that
// runs this writer, and the other edges send only to a box that says so.
func TestEdgesFileAdvertisesBurstNotices(t *testing.T) {
	s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if got := string(raw["burst_notices"]); got != "true" {
		t.Fatalf("burst_notices = %q in %s, want true", got, body)
	}
}

// An HA box says ha_take: 1 (region HA §25.7): its edge answers take
// requests itself, and a draining box sends takes only to a file that says
// so. Every other box's file has no ha_take key at all. Every box, HA or
// not, says ha_handover: 1 (§25.9): the binary understands held requests,
// which is what the group roll's floor counts.
func TestEdgesFileAdvertisesHATake(t *testing.T) {
	for name, tc := range map[string]struct {
		caps []string
		want string
	}{
		"an HA box":     {[]string{capRegionHA1}, "1"},
		"a non-HA box":  {nil, ""},
		"other ability": {[]string{"offline-1"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
			seedRoute(t, reg, "app.example.com")
			var last []byte
			if err := edgesFilePass(context.Background(), s, reg, edgesFile{Box: "annie", Capabilities: tc.caps}, "1.2.3.4", &last); err != nil {
				t.Fatal(err)
			}
			body, _, err := s.Get(context.Background(), "control/edges/annie.json")
			if err != nil {
				t.Fatal(err)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(body, &raw); err != nil {
				t.Fatal(err)
			}
			got, ok := raw["ha_take"]
			if tc.want == "" && ok || tc.want != "" && string(got) != tc.want {
				t.Fatalf("ha_take = %q (present %v) in %s, want %q", got, ok, body, tc.want)
			}
			// ha_handover is the binary's, whatever the box's capabilities.
			if got := string(raw["ha_handover"]); got != "1" {
				t.Fatalf("ha_handover = %q in %s, want 1", got, body)
			}
		})
	}
}

func TestEdgesFileHeadroomAloneDoesNotRewriteTheFile(t *testing.T) {
	st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	ident := edgesFile{Box: "annie", Headroom: &edgeHeadroom{MemFreeMiB: 100}}
	if err := edgesFilePass(context.Background(), st, reg, ident, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	ident.Headroom = &edgeHeadroom{MemFreeMiB: 99}
	if err := edgesFilePass(context.Background(), st, reg, ident, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	if st.puts != 1 {
		t.Fatalf("puts = %d, want 1: a headroom change alone is not a reason to write", st.puts)
	}
}

// The loop's timed pass refreshes headroom even when nothing else moved.
func TestEdgesFileTimedPassRefreshesHeadroom(t *testing.T) {
	st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	ident := edgesFile{Box: "annie", Headroom: &edgeHeadroom{MemFreeMiB: 100}}
	if err := edgesFileWrite(context.Background(), st, reg, ident, "1.2.3.4", &last, false); err != nil {
		t.Fatal(err)
	}
	ident.Headroom = &edgeHeadroom{MemFreeMiB: 42}
	if err := edgesFileWrite(context.Background(), st, reg, ident, "1.2.3.4", &last, true); err != nil {
		t.Fatal(err)
	}
	if st.puts != 2 {
		t.Fatalf("puts = %d, want 2: the timed pass must publish the new reading", st.puts)
	}
	body, _, err := st.Get(context.Background(), "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil || f.Headroom == nil || f.Headroom.MemFreeMiB != 42 {
		t.Fatalf("published headroom = %+v, err %v", f.Headroom, err)
	}
	// A box that publishes no headroom keeps today's behaviour exactly:
	// a timed pass with nothing changed writes nothing.
	plain := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	var plainLast []byte
	for i := 0; i < 2; i++ {
		if err := edgesFileWrite(context.Background(), plain, reg, edgesFile{Box: "betty"}, "1.2.3.4", &plainLast, true); err != nil {
			t.Fatal(err)
		}
	}
	if plain.puts != 1 {
		t.Fatalf("puts = %d, want 1 for a box with no headroom", plain.puts)
	}
}

// A restart must not rewrite an unchanged file just because the stored
// copy carries a headroom reading.
func TestEdgesFileSeededGateIgnoresStoredHeadroom(t *testing.T) {
	st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	ident := edgesFile{Box: "annie", Headroom: &edgeHeadroom{MemFreeMiB: 100}}
	if err := edgesFilePass(context.Background(), st, reg, ident, "1.2.3.4", &last); err != nil {
		t.Fatal(err)
	}
	seeded := seedEdgesFileGate(context.Background(), st, "annie")
	ident.Headroom = &edgeHeadroom{MemFreeMiB: 7}
	if err := edgesFilePass(context.Background(), st, reg, ident, "1.2.3.4", &seeded); err != nil {
		t.Fatal(err)
	}
	if st.puts != 1 {
		t.Fatalf("puts = %d, want 1", st.puts)
	}
}

func TestEdgesFileStampIsOmittedWhenZero(t *testing.T) {
	b, _ := json.Marshal(edgeHost{Role: "home"})
	if bytes.Contains(b, []byte("stamp")) {
		t.Fatalf("zero stamp on the wire: %s", b)
	}
	b, _ = json.Marshal(edgeHost{Role: "home", Stamp: 41})
	if !bytes.Contains(b, []byte(`"stamp":41`)) {
		t.Fatalf("stamp missing: %s", b)
	}
}

// The move door (Task 4) admits a move only when every edges file of both
// regions shows the box's armed floor and its verdict on carlos.prev, so
// the writer publishes them from the box's own files at every write.
func TestEdgesFilePublishesMovesProtocolFloorAndPrev(t *testing.T) {
	t.Parallel()
	type published struct {
		MovesProtocol *int    `json:"moves_protocol"`
		Floor         *string `json:"moves_floor_min_release"`
		Prev          *string `json:"prev_release"`
		Allowed       *string `json:"prev_allowed_for"`
	}
	publish := func(t *testing.T, dd, opt string) (published, string) {
		t.Helper()
		s, reg := release.NewDirStore(t.TempDir()), edgesTestRegistry(t)
		seedRoute(t, reg, "app.example.com")
		var last []byte
		ident := withMovesFields(edgesFile{Box: "quiet-harbour"}, dd, opt)
		if err := edgesFilePass(context.Background(), s, reg, ident, "203.0.113.10", &last); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(context.Background(), "control/edges/quiet-harbour.json")
		if err != nil {
			t.Fatal(err)
		}
		var p published
		if err := json.Unmarshal(body, &p); err != nil {
			t.Fatal(err)
		}
		return p, string(body)
	}

	// Nothing armed, no carlos.prev.
	dd, opt := t.TempDir(), t.TempDir()
	p, body := publish(t, dd, opt)
	if p.MovesProtocol == nil || *p.MovesProtocol != moves.ProtocolVersion || !strings.Contains(body, `"moves_protocol":1`) {
		t.Fatalf("moves_protocol missing: %s", body)
	}
	if p.Floor != nil || p.Allowed != nil || p.Prev == nil || *p.Prev != "none" {
		t.Fatalf("unarmed box with no carlos.prev published %s", body)
	}

	// A carlos.prev with no sidecar: its release is unknown, so absent.
	os.WriteFile(systemPrevPath(opt), []byte("#!/bin/sh\n"), 0o755)
	if p, body = publish(t, dd, opt); p.Prev != nil {
		t.Fatalf("carlos.prev without a sidecar published %s", body)
	}

	// Armed, judged: every value as the box's files hold it, one line each.
	if err := writeLocalFloor(dd, moves.Floor{Min: 1, MinRelease: "v0.30.0"}); err != nil {
		t.Fatal(err)
	}
	if err := writePrevVersion(opt, "v0.31.0"); err != nil {
		t.Fatal(err)
	}
	writeFileDurable(filepath.Join(opt, moves.PrevAllowedFile), []byte("v0.30.0\n"), 0o644)
	p, body = publish(t, dd, opt)
	if p.Floor == nil || *p.Floor != "v0.30.0" || p.Prev == nil || *p.Prev != "v0.31.0" || p.Allowed == nil || *p.Allowed != "v0.30.0" {
		t.Fatalf("armed box published %s", body)
	}

	// No verdict: absent, which the door reads as below the floor.
	os.Remove(filepath.Join(opt, moves.PrevAllowedFile))
	if p, body = publish(t, dd, opt); p.Allowed != nil {
		t.Fatalf("no verdict, yet published %s", body)
	}
}

// Region HA spec 2 §7 reads a box's edges file as stale after 15 minutes
// (boxchoice.MaxEdgesAge), and the gate clears Generation, so a quiet box
// stays placeable only if its timed pass rewrites an UNCHANGED body. With
// headroom published (region HA on) it does, every timed pass (at most six
// minutes apart); an untimed pass with nothing changed does not; and with
// region HA off (no headroom) nothing is ever rewritten.
func TestEdgesFileQuietBoxStaysFreshOnTimedPassesOnlyWithRegionHA(t *testing.T) {
	ctx, reg := context.Background(), edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	run := func(ident edgesFile) (untimedPuts, timedPuts int) {
		st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
		var last []byte
		if err := edgesFileWrite(ctx, st, reg, ident, "1.2.3.4", &last, false); err != nil {
			t.Fatal(err)
		}
		if err := edgesFileWrite(ctx, st, reg, ident, "1.2.3.4", &last, false); err != nil {
			t.Fatal(err)
		}
		untimedPuts = st.puts
		if err := edgesFileWrite(ctx, st, reg, ident, "1.2.3.4", &last, true); err != nil {
			t.Fatal(err)
		}
		return untimedPuts, st.puts
	}
	on := edgesFile{Box: "annie", Capabilities: []string{capRegionHA1},
		Headroom: &edgeHeadroom{MemFreeMiB: 100, DiskFreeMiB: 100, Awake: 1, MemTotalMiB: 1000, DiskTotalMiB: 1000}}
	if untimed, timed := run(on); untimed != 1 || timed != 2 {
		t.Fatalf("region HA on: puts = %d untimed, %d after a timed pass; want 1, 2", untimed, timed)
	}
	if untimed, timed := run(edgesFile{Box: "annie"}); untimed != 1 || timed != 1 {
		t.Fatalf("region HA off: puts = %d untimed, %d after a timed pass; want 1, 1", untimed, timed)
	}
}

// addrsReader is a box-address reader that answers what it holds now.
type addrsReader struct {
	mu  sync.Mutex
	out []netip.Prefix
	err error
}

func (a *addrsReader) set(err error, prefixes ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.out, a.err = nil, err
	for _, p := range prefixes {
		a.out = append(a.out, netip.MustParsePrefix(p))
	}
}

func (a *addrsReader) read() ([]netip.Prefix, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.out), a.err
}

// What procfs answers on a box (instancectl.LocalAddresses over a
// fib_trie and if_inet6 like hardening_test.go's): loopback's range and
// address, the interface address once from each routing table, and the v6
// loopback and link-local addresses.
var fibTrieBox = []string{"127.0.0.0/8", "127.0.0.1/32", "10.0.1.5/32", "10.0.1.5/32", "::1/128", "fe80::1/128"}

func TestBoxAddrsDropsLoopback(t *testing.T) {
	t.Parallel()
	r := &addrsReader{}
	r.set(nil, fibTrieBox...)
	if got := boxAddrs(r.read); !slices.Equal(got, []string{"10.0.1.5", "fe80::1"}) {
		t.Errorf("boxAddrs = %q", got)
	}
	// A wider LOCAL range is published as a prefix; the order is by address.
	r.set(nil, "fd00:5::20/128", "10.0.9.0/24", "127.0.0.1/32", "10.0.1.5/32")
	if got := boxAddrs(r.read); !slices.Equal(got, []string{"10.0.1.5", "10.0.9.0/24", "fd00:5::20"}) {
		t.Errorf("boxAddrs = %q", got)
	}
	// Loopback alone is nothing to publish, which is not a failed read.
	r.set(nil, "127.0.0.0/8", "127.0.0.1/32", "::1/128")
	if got := boxAddrs(r.read); got == nil || len(got) != 0 {
		t.Errorf("loopback only: boxAddrs = %#v, want an empty list", got)
	}
	r.set(errors.New("no fib_trie"))
	if got := boxAddrs(r.read); got != nil {
		t.Errorf("failed read: boxAddrs = %#v, want nil", got)
	}
	if got := boxAddrs(nil); got != nil {
		t.Errorf("no reader: boxAddrs = %#v, want nil", got)
	}
}

// addrs is part of the change gate: the same routes with a different
// address list write the file again, the same list writes nothing, and a
// restart's seeded gate carries the list through.
func TestEdgesFileAddrsInTheGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	r := &addrsReader{}
	r.set(nil, fibTrieBox...)
	ident := edgesFile{Box: "annie"}
	var last []byte
	for i := 0; i < 2; i++ {
		if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &last, true, nil, false, nil, r.read); err != nil {
			t.Fatal(err)
		}
	}
	if st.puts != 1 {
		t.Fatalf("puts = %d, want 1: an unchanged address list is not a reason to write", st.puts)
	}
	r.set(nil, "10.0.1.6/32")
	if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &last, false, nil, false, nil, r.read); err != nil {
		t.Fatal(err)
	}
	if st.puts != 2 {
		t.Fatalf("puts = %d, want 2: a changed address list must be published", st.puts)
	}
	if f := readEdgesFile(t, st, "annie"); !slices.Equal(f.Addrs, []string{"10.0.1.6"}) {
		t.Fatalf("published addrs = %q", f.Addrs)
	}
	// A restart with the same addresses writes nothing, an empty list
	// included.
	for _, addrs := range [][]string{{"10.0.1.6/32"}, {"127.0.0.1/32"}} {
		r.set(nil, addrs...)
		if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &last, false, nil, false, nil, r.read); err != nil {
			t.Fatal(err)
		}
		puts := st.puts
		seeded := seedEdgesFileGate(ctx, st, "annie")
		if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &seeded, false, nil, false, nil, r.read); err != nil {
			t.Fatal(err)
		}
		if st.puts != puts {
			t.Fatalf("%v: a restart rewrote an unchanged file", addrs)
		}
	}
}

// Review Focus 5: a box with no non-loopback address publishes "addrs":[],
// and a box whose procfs read fails publishes "addrs":null, which the
// console's reader takes as lacking.
func TestEdgesFileAddrsEmptyAndUnreadable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	s := release.NewDirStore(t.TempDir())
	write := func(box string, r *addrsReader) string {
		t.Helper()
		var last []byte
		if err := edgesFileWriteClaims(ctx, s, reg, edgesFile{Box: box}, "203.0.113.10", &last, false, nil, false, nil, r.read); err != nil {
			t.Fatal(err)
		}
		body, _, err := s.Get(ctx, edgesFileKey(box))
		if err != nil {
			t.Fatal(err)
		}
		var probe struct {
			Generation string `json:"generation"`
		}
		if err := json.Unmarshal(body, &probe); err != nil {
			t.Fatal(err)
		}
		return strings.Replace(string(body), probe.Generation, "GEN", 1)
	}
	const head = `{"v":1,"box":"%s","eip":"203.0.113.10","hibernation_configured":false,"serves_shared_pool":false,"accepts_inbound":false,"named_pools":[],"burst_notices":true,"ha_handover":1,"capabilities":["names-2"],"moves_protocol":0,"seeds_protocol":0,`
	const tail = `,"generation":"GEN","hosts":{"app.example.com":{"role":"home","platform":false,"route_account":"bab"}}}`

	r := &addrsReader{}
	r.set(nil, "127.0.0.0/8", "127.0.0.1/32", "::1/128")
	if got, want := write("annie", r), strings.Replace(head, "%s", "annie", 1)+`"addrs":[]`+tail; got != want {
		t.Errorf("no non-loopback address:\n%s\nwant\n%s", got, want)
	}
	r.set(errors.New("open /proc/net/fib_trie: permission denied"))
	if got, want := write("betty", r), strings.Replace(head, "%s", "betty", 1)+`"addrs":null`+tail; got != want {
		t.Errorf("failed read:\n%s\nwant\n%s", got, want)
	}
	r.set(nil, fibTrieBox...)
	if got, want := write("carla", r), strings.Replace(head, "%s", "carla", 1)+`"addrs":["10.0.1.5","fe80::1"]`+tail; got != want {
		t.Errorf("addresses:\n%s\nwant\n%s", got, want)
	}

	// The console's reader: an empty list is a box with nothing to
	// publish, null is a box lacking.
	inv, err := edgesfile.ReadAddrs(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := inv.Boxes["annie"]; !ok || len(got) != 0 {
		t.Errorf("annie = %v, %v; want present and empty", got, ok)
	}
	if !slices.Equal(inv.Missing, []string{"betty"}) || len(inv.Unreadable) != 0 {
		t.Errorf("Missing = %v, Unreadable = %v", inv.Missing, inv.Unreadable)
	}
	if h, ok := inv.Holder(netip.MustParseAddr("fe80::1")); !ok || h != "carla" {
		t.Errorf("Holder(fe80::1) = %q, %v", h, ok)
	}
}

// The box-side request budget (spec §3a): a day of the loop's passes
// (288, one per five minutes) with the routes and the addresses unchanged
// makes exactly the requests the same passes make with no addresses
// published at all, with or without headroom. A changed address adds one
// write: putReplacing's read of the ETag and its Put.
func TestEdgesFileAddrsAddNoRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	day := func(ident edgesFile, read func() ([]netip.Prefix, error)) []string {
		st := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
		var last []byte
		for i := 0; i < 288; i++ {
			if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &last, i%2 == 0, nil, false, nil, read); err != nil {
				t.Fatal(err)
			}
		}
		return slices.Clone(st.seen)
	}
	r := &addrsReader{}
	r.set(nil, fibTrieBox...)
	for _, ident := range []edgesFile{
		{Box: "annie"},
		{Box: "annie", Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: 100, MemTotalMiB: 1000}},
	} {
		without, with := day(ident, nil), day(ident, r.read)
		if !slices.Equal(with, without) {
			t.Errorf("headroom %v: with addrs %d requests %v, without %d %v", ident.Headroom != nil, len(with), with, len(without), without)
		}
	}

	st := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
	var last []byte
	pass := func() {
		t.Helper()
		if err := edgesFileWriteClaims(ctx, st, reg, edgesFile{Box: "annie"}, "1.2.3.4", &last, false, nil, false, nil, r.read); err != nil {
			t.Fatal(err)
		}
	}
	pass()
	before := st.total()
	pass()
	r.set(nil, "10.0.1.6/32")
	pass()
	pass()
	if got, want := st.seen[before:], []string{"GET " + edgesFileKey("annie"), "PUT " + edgesFileKey("annie")}; !slices.Equal(got, want) {
		t.Errorf("a changed address made %v, want %v", got, want)
	}
}

// ---- the lifetime pair (self-serve moves plan 1, Task 8) -------------------

// lifetimeRow upserts a ready relocatable instance at the lifetime pair
// (inc, seq). A fresh insert writes the pair (registry.Upsert).
func lifetimeRow(t *testing.T, reg *registry.Registry, host string, inc, seq uint64) {
	t.Helper()
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", Socket: "/run/carlos/" + host + ".sock",
		Provisioned: true, Account: "bab", App: "shop", Status: "ready", Incarnation: inc, ServingSeq: seq}); err != nil {
		t.Fatal(err)
	}
}

// publishLifetimes runs the real writer once as box and returns the raw
// body and its hosts. lifetimes is the box-side lifetimes switch.
func publishLifetimes(t *testing.T, reg *registry.Registry, box string, lifetimes bool) ([]byte, map[string]edgeHost) {
	t.Helper()
	st := release.NewDirStore(t.TempDir())
	var last []byte
	if err := edgesFileWriteClaims(context.Background(), st, reg, edgesFile{Box: box, BoxID: box}, "1.2.3.4", &last, false, nil, lifetimes, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err := st.Get(context.Background(), edgesFileKey(box))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesFile
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	return body, f.Hosts
}

// pairRegistry is a box serving shop.example.com at (2, 3), its pointing
// alias, a served catch-all whose parent (shop.example.net) is not its
// primary, and a certificate-only wildcard parent.
func pairRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	withheldAliasSaid = sync.Map{}
	reg := edgesTestRegistry(t)
	lifetimeRow(t, reg, "shop.example.com", 2, 3)
	for _, a := range []registry.RouteAlias{
		{Alias: "www.shop.example.net", Host: "shop.example.com", Account: "bab", App: "shop", DNSStatus: "pointing"},
		{Alias: "*.shop.example.net", Host: "shop.example.com", Account: "bab", App: "shop"},
	} {
		if err := reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range []registry.WildcardDomain{
		{Host: "shop.example.net", Account: "bab", App: "shop"},
		{Host: "certonly.example.net", Account: "bab", App: "shop"},
	} {
		if err := reg.UpsertWildcardDomain(w); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func wantEntry(t *testing.T, why string, hosts map[string]edgeHost, key string, inc, seq uint64, target string) edgeHost {
	t.Helper()
	h, ok := hosts[key]
	if !ok {
		t.Fatalf("%s: %s not published: %+v", why, key, hosts)
	}
	if h.Incarnation != inc || h.ServingSeq != seq || h.TargetHost != target {
		t.Errorf("%s: %s = (%d, %d) target %q, want (%d, %d) target %q", why, key, h.Incarnation, h.ServingSeq, h.TargetHost, inc, seq, target)
	}
	return h
}

func TestEdgesFilePublishesThePairAndTargetHost(t *testing.T) {
	reg := pairRegistry(t)
	body, hosts := publishLifetimes(t, reg, "annie", true)
	wantEntry(t, "the row", hosts, "shop.example.com", 2, 3, "")
	if h := wantEntry(t, "the alias", hosts, "www.shop.example.net", 2, 3, "shop.example.com"); !h.Alias {
		t.Errorf("alias entry = %+v, want marked alias", h)
	}
	if h := wantEntry(t, "the served catch-all", hosts, "*.shop.example.net", 2, 3, "shop.example.com"); h.Role != "home" || !h.Wildcard || !h.Alias {
		t.Errorf("catch-all entry = %+v, want home, wildcard, alias", h)
	}
	if h := wantEntry(t, "the cert-only parent", hosts, "*.certonly.example.net", 0, 0, ""); h.Role != "wildcard" {
		t.Errorf("cert-only entry = %+v, want role wildcard", h)
	}
	for _, s := range []string{`"incarnation":2,"serving_seq":3,"route_account":`, `"incarnation":2,"serving_seq":3,"target_host":"shop.example.com"}`} {
		if !bytes.Contains(body, []byte(s)) {
			t.Errorf("raw body lacks %s:\n%s", s, body)
		}
	}
}

func TestLifetimesOffWriterPublishesNoPair(t *testing.T) {
	reg := pairRegistry(t)
	body, hosts := publishLifetimes(t, reg, "annie", false)
	for _, key := range []string{"shop.example.com", "www.shop.example.net", "*.shop.example.net"} {
		if h := hosts[key]; h.Stamp != 0 {
			t.Errorf("%s stamp %d, want 0", key, h.Stamp)
		}
	}
	wantEntry(t, "lifetimes off", hosts, "shop.example.com", 0, 0, "")
	wantEntry(t, "lifetimes off", hosts, "www.shop.example.net", 0, 0, "shop.example.com")
	wantEntry(t, "lifetimes off", hosts, "*.shop.example.net", 0, 0, "shop.example.com")
	wantEntry(t, "lifetimes off", hosts, "*.certonly.example.net", 0, 0, "")
	for _, s := range []string{"incarnation", "serving_seq"} {
		if bytes.Contains(body, []byte(s)) {
			t.Errorf("a lifetimes-off body carries %s:\n%s", s, body)
		}
	}
	if !bytes.Contains(body, []byte(`"target_host":"shop.example.com"`)) {
		t.Errorf("a lifetimes-off body lacks target_host:\n%s", body)
	}
}

// publication is one writer configuration and the pair it must publish for
// the host. No writer stamps: the claim reader that did is gone (region HA
// P1a Task 1), so every entry is unstamped.
type publication struct {
	lifetimes bool
	row       registry.Pair
	pair      registry.Pair
}

func (p publication) String() string {
	return fmt.Sprintf("lifetimes=%v row=(%d, %d)", p.lifetimes, p.row.Incarnation, p.row.ServingSeq)
}

func pairLess(a, b registry.Pair) bool {
	if a.Incarnation != b.Incarnation {
		return a.Incarnation < b.Incarnation
	}
	return a.ServingSeq < b.ServingSeq
}

// mixedHistory is the brief's mixed-history statement, unstamped: whether
// the earlier file's publication keeps the dial, and the clause that says
// so.
func mixedHistory(first, second publication) (bool, string) {
	switch {
	case first.pair == second.pair:
		return true, "equal pairs fold as today"
	case first.pair == (registry.Pair{}) || second.pair == (registry.Pair{}):
		return second.pair == (registry.Pair{}), "an unstamped (0, 0) loses to a retained publication carrying a pair"
	default:
		return pairLess(second.pair, first.pair), "the higher pair wins (the design's moves)"
	}
}

func TestPublicationUnderEveryLifetimesState(t *testing.T) {
	const host = "shop.example.com"
	regs := map[registry.Pair]*registry.Registry{}
	regFor := func(p registry.Pair) *registry.Registry {
		if regs[p] == nil {
			regs[p] = edgesTestRegistry(t)
			lifetimeRow(t, regs[p], host, p.Incarnation, p.ServingSeq)
		}
		return regs[p]
	}
	// publish runs the real writer as box under p and checks what it
	// published against p's pair.
	publish := func(p publication, box string) []byte {
		t.Helper()
		body, hosts := publishLifetimes(t, regFor(p.row), box, p.lifetimes)
		h, ok := hosts[host]
		if !ok {
			t.Fatalf("%s as %s: host not published", p, box)
		}
		if h.Stamp != 0 || h.Incarnation != p.pair.Incarnation || h.ServingSeq != p.pair.ServingSeq {
			t.Errorf("%s as %s: published stamp %d pair (%d, %d), want unstamped pair (%d, %d)",
				p, box, h.Stamp, h.Incarnation, h.ServingSeq, p.pair.Incarnation, p.pair.ServingSeq)
		}
		return body
	}
	states := func(row registry.Pair) []publication {
		var out []publication
		for _, lifetimes := range []bool{false, true} {
			p := publication{lifetimes: lifetimes, row: row}
			if lifetimes {
				p.pair = row // the pair only with lifetimes
			}
			out = append(out, p)
		}
		return out
	}
	retained := states(registry.Pair{Incarnation: 1, ServingSeq: 3})
	var fresh []publication
	for _, seq := range []uint64{2, 3, 4} {
		fresh = append(fresh, states(registry.Pair{Incarnation: 1, ServingSeq: seq})...)
	}
	bodies := map[string][]byte{} // publication and box -> body
	bodyOf := func(p publication, box string) []byte {
		k := p.String() + " " + box
		if bodies[k] == nil {
			bodies[k] = publish(p, box)
		}
		return bodies[k]
	}
	clauses := map[string]int{}
	for _, r := range retained {
		for _, f := range fresh {
			for _, order := range [][2]publication{{r, f}, {f, r}} {
				files := map[string][]byte{
					edgesFileKey("annie"): bodyOf(order[0], "annie"),
					edgesFileKey("betty"): bodyOf(order[1], "betty"),
				}
				box, ok, err := edge.FoldedHome(files, "carol", host)
				if err != nil || !ok {
					t.Fatalf("fold %s | %s: %q %v %v", order[0], order[1], box, ok, err)
				}
				firstWins, clause := mixedHistory(order[0], order[1])
				clauses[clause]++
				want := "betty"
				if firstWins {
					want = "annie"
				}
				if box != want {
					t.Errorf("annie %s | betty %s: fold chose %s, want %s (%s)", order[0], order[1], box, want, clause)
				}
			}
		}
	}
	// Every clause of the statement was exercised, in both orders.
	for _, clause := range []string{
		"equal pairs fold as today",
		"an unstamped (0, 0) loses to a retained publication carrying a pair",
		"the higher pair wins (the design's moves)",
	} {
		if clauses[clause] == 0 {
			t.Errorf("no fold exercised %q", clause)
		}
	}
	// The statement's named case, spelled out: a lifetimes-off publication
	// against a retained lifetimes-on one carrying (1, 3) loses to it in
	// both orders.
	ret := publication{lifetimes: true, row: registry.Pair{Incarnation: 1, ServingSeq: 3}, pair: registry.Pair{Incarnation: 1, ServingSeq: 3}}
	off := publication{lifetimes: false, row: registry.Pair{Incarnation: 1, ServingSeq: 4}}
	for _, boxes := range [][2]string{{"annie", "betty"}, {"betty", "annie"}} {
		files := map[string][]byte{edgesFileKey(boxes[0]): bodyOf(ret, boxes[0]), edgesFileKey(boxes[1]): bodyOf(off, boxes[1])}
		if box, _, _ := edge.FoldedHome(files, "carol", host); box != boxes[0] {
			t.Errorf("retained %s on %s against lifetimes-off %s: fold chose %s", ret, boxes[0], off, box)
		}
	}
}

// Moved from edgesclaims_test.go (region HA P1a Task 1): an alias and a
// served catch-all publish as home with their primary, and no entry is
// stamped, with or without the box's address source.
func TestEdgesFilePublishesAliasesAndCatchAllsUnstamped(t *testing.T) {
	reg := edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "mine.bab.test", Kind: "instance", Socket: "/run/carlos/mine.bab.test.sock",
		Provisioned: true, App: "jam", Account: "bab", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	for _, a := range []registry.RouteAlias{
		{Alias: "www.customer.com", Host: "mine.bab.test", Account: "bab", App: "jam", DNSStatus: "pointing"},
		{Alias: "*.customer.com", Host: "mine.bab.test", Account: "bab", App: "jam", DNSStatus: "pointing"},
	} {
		if err := reg.UpsertAlias(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.UpsertWildcardDomain(registry.WildcardDomain{Host: "customer.com", Account: "bab", App: "jam"}); err != nil {
		t.Fatal(err)
	}
	for _, src := range []AddressSource{nil, staticAddresses{Public: "1.2.3.4"}} {
		st := release.NewDirStore(t.TempDir())
		var last []byte
		if err := edgesFileWriteClaims(context.Background(), st, reg, testIdent("annie"), "1.2.3.4", &last, false, src, false, nil, nil); err != nil {
			t.Fatal(err)
		}
		hosts := readEdgesFile(t, st, "annie").Hosts
		for _, key := range []string{"mine.bab.test", "www.customer.com", "*.customer.com"} {
			if h, ok := hosts[key]; !ok || h.Stamp != 0 || h.Role != "home" {
				t.Errorf("address source %v: %s = %+v, %v; want home, unstamped", src != nil, key, h, ok)
			}
		}
	}
}

// The box-side lifetimes switch is the one the box judge is built from
// (controller ruling 1): runAgent derives it from boxJudge, once, and hands
// it to the edges file loop, which hands it to the writer.
func TestEdgesFileLoopTakesTheJudgesLifetimesSwitch(t *testing.T) {
	assigns, derived, handed := 0, false, false
	inspectFunc(t, "agent.go", "runAgent", func(n ast.Node) {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if id, ok := l.(*ast.Ident); !ok || id.Name != "lifetimes" {
					continue
				}
				assigns++
				if len(n.Rhs) != len(n.Lhs) {
					continue
				}
				be, ok := n.Rhs[i].(*ast.BinaryExpr)
				if !ok || be.Op != token.NEQ {
					continue
				}
				x, xok := be.X.(*ast.Ident)
				y, yok := be.Y.(*ast.Ident)
				derived = xok && yok && x.Name == "boxJudge" && y.Name == "nil"
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "edgesFileLoop" {
				for _, a := range n.Args {
					if ai, ok := a.(*ast.Ident); ok && ai.Name == "lifetimes" {
						handed = true
					}
				}
			}
		}
	})
	if assigns != 1 || !derived {
		t.Errorf("runAgent assigns lifetimes %d times (derived from boxJudge != nil: %v), want once, from it", assigns, derived)
	}
	if !handed {
		t.Error("runAgent's edgesFileLoop call does not pass lifetimes")
	}
	passed := false
	inspectFunc(t, "edgesfile.go", "edgesFileLoop", func(n ast.Node) {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "edgesFileWriteClaims" || len(call.Args) < 3 {
			return
		}
		// The lifetimes argument comes just before the asset policy and the
		// box-address reader.
		if a, ok := call.Args[len(call.Args)-3].(*ast.Ident); ok && a.Name == "lifetimes" {
			passed = true
		}
	})
	if !passed {
		t.Error("edgesFileLoop does not hand its lifetimes to edgesFileWriteClaims")
	}
}

// inspectFunc walks the body of fn, declared in file of this package.
func inspectFunc(t *testing.T, file, fn string, visit func(ast.Node)) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn {
			ast.Inspect(fd.Body, func(n ast.Node) bool { visit(n); return true })
			return
		}
	}
	t.Fatalf("%s: no func %s", file, fn)
}

// ---- the box's memory total (instance sizes plan 3, Task 8) ----------------

// box_mem_total_mib is published at the top level with region HA off (no
// headroom), so the console's size door can judge a size against the box
// without waiting on region HA (ruling C3: the nested headroom total is a
// different field, published only with headroom).
func TestEdgesFilePublishesBoxMemTotal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	if err := edgesFileWriteClaims(ctx, st, reg, edgesFile{Box: "annie", BoxMemTotalMiB: 3884}, "1.2.3.4", &last, false, nil, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err := st.Get(ctx, edgesFileKey("annie"))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatal(err)
	}
	if got := string(top["box_mem_total_mib"]); got != "3884" {
		t.Errorf("top-level box_mem_total_mib = %q, want 3884 in %s", got, body)
	}
	if _, ok := top["headroom"]; ok {
		t.Errorf("region HA off published headroom: %s", body)
	}

	// An unreadable total (0) publishes no key at all.
	var last0 []byte
	if err := edgesFileWriteClaims(ctx, st, reg, edgesFile{Box: "betty"}, "1.2.3.4", &last0, false, nil, false, nil, nil); err != nil {
		t.Fatal(err)
	}
	body, _, err = st.Get(ctx, edgesFileKey("betty"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(body, []byte("box_mem_total_mib")) {
		t.Errorf("a 0 total was published: %s", body)
	}
}

// The total is inside the change gate: a changed total writes again, an
// unchanged one writes nothing, and a restart's seeded gate carries it.
func TestEdgesFileBoxMemTotalIsInTheGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &putCountingStore{Store: release.NewDirStore(t.TempDir())}
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	var last []byte
	pass := func(total int64) {
		t.Helper()
		if err := edgesFileWriteClaims(ctx, st, reg, edgesFile{Box: "annie", BoxMemTotalMiB: total}, "1.2.3.4", &last, false, nil, false, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	pass(3884)
	pass(3884)
	if st.puts != 1 {
		t.Fatalf("puts = %d, want 1: an unchanged total is not a reason to write", st.puts)
	}
	pass(7820)
	if st.puts != 2 {
		t.Fatalf("puts = %d, want 2: a changed total must be published", st.puts)
	}
	if f := readEdgesFile(t, st, "annie"); f.BoxMemTotalMiB != 7820 {
		t.Fatalf("published total = %d, want 7820", f.BoxMemTotalMiB)
	}
	pass(7820)
	if st.puts != 2 {
		t.Fatalf("puts = %d, want 2: an unchanged total is not a reason to write", st.puts)
	}
	last = seedEdgesFileGate(ctx, st, "annie")
	pass(7820)
	if st.puts != 2 {
		t.Fatalf("puts = %d, want 2: a restart rewrote an unchanged total", st.puts)
	}
}

// The box-side request budget for sizes (spec §3a, ruling 11), pinned: a
// day of the loop's passes (288, one per five minutes) with the routes and
// the total unchanged makes exactly the requests the same passes make with
// no total published, with or without headroom. A changed total adds one
// write: putReplacing's read of the ETag and its Put. (The activator's
// live-size loop takes no store at all: Task 6's retrySizeLocked reads
// a.Routes, the local registry.)
func TestSizesAddNoBoxStoreRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg := edgesTestRegistry(t)
	seedRoute(t, reg, "app.example.com")
	day := func(ident edgesFile) []string {
		st := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
		var last []byte
		for i := 0; i < 288; i++ {
			if err := edgesFileWriteClaims(ctx, st, reg, ident, "1.2.3.4", &last, i%2 == 0, nil, false, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		return slices.Clone(st.seen)
	}
	for _, without := range []edgesFile{
		{Box: "annie"},
		{Box: "annie", Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: 100, MemTotalMiB: 1000}},
	} {
		with := without
		with.BoxMemTotalMiB = 3884
		w, wo := day(with), day(without)
		if !slices.Equal(w, wo) {
			t.Errorf("headroom %v: with the total %d requests %v, without %d %v", without.Headroom != nil, len(w), w, len(wo), wo)
		}
	}

	st := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
	var last []byte
	pass := func(total int64) {
		t.Helper()
		if err := edgesFileWriteClaims(ctx, st, reg, edgesFile{Box: "annie", BoxMemTotalMiB: total}, "1.2.3.4", &last, false, nil, false, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	pass(3884)
	before := st.total()
	pass(3884)
	pass(7820)
	pass(7820)
	if got, want := st.seen[before:], []string{"GET " + edgesFileKey("annie"), "PUT " + edgesFileKey("annie")}; !slices.Equal(got, want) {
		t.Errorf("a changed total made %v, want %v", got, want)
	}
}

// updateGoldens rewrites the regional edges-file goldens from the real
// writer: go test ./internal/host/ -run TestEdgesFileNeverPublishesRegionalNames -update
var updateGoldens = flag.Bool("update", false, "rewrite the regional edges-file goldens (internal/edgesfile/testdata) from the real writer")

// regionalBoxGoldens are the hosts blocks the real writer publishes for each
// box of the W1 scene (#447): box name, region, the bound target this box
// serves, and the golden file that pins its hosts block. internal/edge's W1
// (Task 5) serves each box's file from these, rebased only to the box's EIP;
// it cannot import this package to run the writer itself.
var regionalBoxGoldens = []struct {
	box, region, target, golden string
}{
	{"annie", "", "shop-ie.example.net", "regional-box.golden.json"},
	{"betty", "uk", "shop-uk.example.net", "regional-box-uk.golden.json"},
}

// regionalEdgesHosts runs one box of the regional scene through production
// wiring: the regional claim (Wildcard and Catchall, placements home ->
// shop-ie.example.net and uk -> shop-uk.example.net) written by
// domains.SetClaimPlacements, the agent's alias pass (aliasPassReporting)
// with the box's region, then the real edges-file writer. target, when not
// "", is a ready, provisioned, socket-served instance of the claim's app on
// the box in its region. It returns the published hosts block raw and
// parsed.
func regionalEdgesHosts(t *testing.T, box, region, target string) (json.RawMessage, map[string]edgeHost) {
	t.Helper()
	return regionalEdgesHostsAfter(t, box, region, target, 0)
}

// regionalClaimUnreadable is the deployment bucket with the regional claim's
// GET failing while the listing still shows it (spec §7.2's unread claim).
type regionalClaimUnreadable struct{ release.Store }

func (s regionalClaimUnreadable) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == domains.ClaimKey("shop.example.com") {
		return nil, "", errors.New("synthetic 403")
	}
	return s.Store.Get(ctx, key)
}

// regionalEdgesHostsAfter is regionalEdgesHosts with unreadPasses more alias
// passes, each unable to read the claim, between the first pass and the
// write.
func regionalEdgesHostsAfter(t *testing.T, box, region, target string, unreadPasses int) (json.RawMessage, map[string]edgeHost) {
	t.Helper()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	claim := domains.Claim{
		Schema: 2, Host: "shop.example.com", Account: "abc", App: "shop", Route: "shop-ie.example.net",
		Wildcard: true, Catchall: true,
		CreatedAt: "2026-10-29T00:00:00Z", CreatedBy: "owner@example.com",
		Placements: []domains.Placement{
			{Region: "", Host: "shop-ie.example.net"},
			{Region: "uk", Host: "shop-uk.example.net"},
		},
	}
	if changed, err := domains.SetClaimPlacements(ctx, s, claim, nil, ""); err != nil || !changed {
		t.Fatalf("SetClaimPlacements: changed=%v err=%v", changed, err)
	}
	reg := edgesTestRegistry(t)
	if target != "" {
		if err := reg.Upsert(registry.Route{Host: target, Kind: "instance", Socket: "/run/carlos/" + target + ".sock",
			Status: "ready", Account: "abc", App: "shop", Region: region}); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetProvisioned(target, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := aliasPassReporting(ctx, s, reg, nil, newAssetAuthority(nil), region); err != nil {
		t.Fatalf("alias pass: %v", err)
	}
	for i := 0; i < unreadPasses; i++ {
		if err := aliasPassReporting(ctx, regionalClaimUnreadable{s}, reg, nil, newAssetAuthority(nil), region); err != nil {
			t.Fatalf("unread alias pass: %v", err)
		}
	}
	var last []byte
	if err := edgesFileWrite(ctx, s, reg, edgesFile{Box: box}, "1.2.3.4", &last, false); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(ctx, edgesFileKey(box))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edgesfile.Parse(body); err != nil {
		t.Fatalf("the file does not parse: %v", err)
	}
	var raw struct {
		Hosts json.RawMessage `json:"hosts"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	var hosts map[string]edgeHost
	if err := json.Unmarshal(raw.Hosts, &hosts); err != nil {
		t.Fatal(err)
	}
	return raw.Hosts, hosts
}

// TestEdgesFileNeverPublishesRegionalNames (W2, #447 spec §7.1): a box that
// serves a regional claim's bound target publishes the target as a home row
// and the claim's "*.<apex>" as the certificate-only wildcard entry, and
// never the apex under any role nor the star under a dial-capable one. A box
// without a target publishes neither name. Each bound box's hosts block is
// byte for byte the golden W1 serves.
func TestEdgesFileNeverPublishesRegionalNames(t *testing.T) {
	const apex, star = "shop.example.com", "*.shop.example.com"
	for _, b := range regionalBoxGoldens {
		t.Run(b.box, func(t *testing.T) {
			raw, hosts := regionalEdgesHosts(t, b.box, b.region, b.target)
			if h, ok := hosts[b.target]; !ok || h.Role != "home" || h.Alias {
				t.Fatalf("target %s = %+v %v, want a home row", b.target, h, ok)
			}
			if h, ok := hosts[apex]; ok {
				t.Fatalf("the regional apex is published: %+v", h)
			}
			h, ok := hosts[star]
			if !ok || h.Role != "wildcard" || !h.Wildcard || h.Alias || h.TargetHost != "" {
				t.Fatalf("%s = %+v %v, want the certificate-only wildcard entry", star, h, ok)
			}
			if len(hosts) != 2 {
				t.Fatalf("hosts = %+v, want the target and the wildcard entry only", hosts)
			}

			path := filepath.Join("..", "edgesfile", "testdata", b.golden)
			if *updateGoldens {
				var pretty bytes.Buffer
				if err := json.Indent(&pretty, raw, "", "  "); err != nil {
					t.Fatal(err)
				}
				pretty.WriteByte('\n')
				if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			golden, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var want, got bytes.Buffer
			if err := json.Compact(&want, golden); err != nil {
				t.Fatal(err)
			}
			if err := json.Compact(&got, raw); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("hosts block =\n%s\nwant (golden %s)\n%s", got.Bytes(), b.golden, want.Bytes())
			}
		})
	}
	// (#447, T4+T5 R1 P2-1) After passes that cannot read the claim, a
	// bound box still publishes the same block, the certificate-only
	// wildcard entry included, so every box keeps loading the parent's PEM
	// for the names the kept rows serve. internal/edge's
	// TestRegionalWildcardCertSurvivesAnUnreadableClaim is the reader half.
	for _, b := range regionalBoxGoldens {
		t.Run(b.box+" after unread passes", func(t *testing.T) {
			raw, _ := regionalEdgesHostsAfter(t, b.box, b.region, b.target, 2)
			golden, err := os.ReadFile(filepath.Join("..", "edgesfile", "testdata", b.golden))
			if err != nil {
				t.Fatal(err)
			}
			var want, got bytes.Buffer
			if err := json.Compact(&want, golden); err != nil {
				t.Fatal(err)
			}
			if err := json.Compact(&got, raw); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("hosts block after unread passes =\n%s\nwant (golden %s)\n%s", got.Bytes(), b.golden, want.Bytes())
			}
		})
	}
	t.Run("unbound", func(t *testing.T) {
		_, hosts := regionalEdgesHosts(t, "carol", "de", "")
		for _, k := range []string{apex, star} {
			if h, ok := hosts[k]; ok {
				t.Fatalf("a box with no target published %s: %+v", k, h)
			}
		}
	})
}

func TestDemoClaimSeedCapabilityRequiresConfiguration(t *testing.T) {
	for _, flag := range []string{"", "0", "invalid", "1"} {
		caps := edgesFileCapabilities(func(k string) string {
			if k == "CARLOS_DEMO_CLAIM" {
				return flag
			}
			return ""
		})
		found := false
		for _, c := range caps {
			if c == "demo-claim-seed-v1" {
				found = true
			}
		}
		if found != (flag == "1") {
			t.Fatalf("flag %q: %v", flag, caps)
		}
	}
}

// TestEdgesFilePublishesDerivedRowAtOnce (account subdomains spec §4.4): the
// alias pass, as the agent runs it, derives shop.harbour.<apps> from an
// account namespace claim with the apps domain the box is configured with,
// and writes the row with its twin's DNS status, so the very next edges file
// publishes the name as an alias of its twin. No DNS sweep runs in between.
func TestEdgesFilePublishesDerivedRowAtOnce(t *testing.T) {
	aliasClaimCache.Reset()
	oldAuthority := boxAssetAuthority
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
	t.Setenv("CARLOS_REGION_HA", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	// The routes the platform rows below were minted from.
	for app, addr := range map[string]string{"shop": "10.0.0.1:3000", "mail": "10.0.0.1:3001", "blog": "10.0.0.1:3002"} {
		if err := reg.Upsert(registry.Route{Host: app + ".example.org", Account: "bdq", App: app, Kind: "service",
			Addr: addr, Status: "ready"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Upsert(registry.Route{Host: "shop.bdq.apps.test", Account: "bdq", App: "shop", Kind: "service",
		Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	// A twin the DNS sweep stamped "elsewhere" is still published (routes
	// under the apps domain publish whatever their stamp), so its derived
	// name must be too (fix round 1, Fable I-1).
	if err := reg.Upsert(registry.Route{Host: "mail.bdq.apps.test", Account: "bdq", App: "mail", Kind: "service",
		Addr: "10.0.0.1:3001", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetDNSStatus("mail.bdq.apps.test", "elsewhere", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	// An exact claim in the derived shape wins the name and is published like
	// a derived row (fix round 1, Astra I-1).
	if err := reg.Upsert(registry.Route{Host: "blog.bdq.apps.test", Account: "bdq", App: "blog", Kind: "service",
		Addr: "10.0.0.1:3002", Status: "ready", Platform: true}); err != nil {
		t.Fatal(err)
	}
	putStartupClaim(t, store, domains.Claim{Host: "blog.harbour.apps.test", Account: "bdq", App: "blog", Route: "blog.bdq.apps.test"})
	if _, created, err := domains.AttachAccountNamespace(ctx, store, "harbour", "apps.test", "bdq", "2026-11-11T00:00:00Z", "ops@example.com"); err != nil || !created {
		t.Fatalf("hold: %v %v", created, err)
	}
	if ok, err := aliasPassReportingComplete(ctx, store, reg, &aliasClaimCache, boxAssetAuthority, "", false); err != nil || !ok {
		t.Fatalf("alias pass: complete=%v err=%v", ok, err)
	}
	var lastBody []byte
	if err := edgesFilePass(ctx, store, reg, edgesFile{Box: "annie"}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(ctx, "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]struct {
			Role       string `json:"role"`
			Alias      bool   `json:"alias"`
			Account    string `json:"account"`
			TargetHost string `json:"target_host"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"shop", "mail", "blog"} {
		name, twin := p+".harbour.apps.test", p+".bdq.apps.test"
		h, ok := f.Hosts[name]
		if !ok || h.Role != "home" || !h.Alias || h.TargetHost != twin || h.Account != "bdq" {
			t.Errorf("%s = %+v (published %v); want a home alias of %s owned by bdq", name, h, ok, twin)
		}
	}
}

// nsGetFailStore fails the GET of one claim key, the way a transient bucket
// error reads.
type nsGetFailStore struct {
	*release.DirStore
	key string
}

func (f nsGetFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errors.New("synthetic read failure")
	}
	return f.DirStore.Get(ctx, key)
}

// TestEdgesFilePublishesExactClaimUnderKeptName (Astra re-review, fix round
// 2): with the namespace body unread and the name kept from the table, an
// exact claim in the derived shape made meanwhile is published at once.
func TestEdgesFilePublishesExactClaimUnderKeptName(t *testing.T) {
	aliasClaimCache.Reset()
	oldAuthority := boxAssetAuthority
	boxAssetAuthority = newAssetAuthority(nil)
	t.Cleanup(func() {
		aliasClaimCache.Reset()
		boxAssetAuthority = oldAuthority
	})
	t.Setenv("CARLOS_REGION_HA", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	ctx := context.Background()
	store := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	route := func(p string) {
		t.Helper()
		if err := reg.Upsert(registry.Route{Host: p + ".example.org", Account: "bdq", App: p, Kind: "service",
			Addr: "10.0.0.1:3000", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(registry.Route{Host: p + ".bdq.apps.test", Account: "bdq", App: p, Kind: "service",
			Addr: "10.0.0.1:3000", Status: "ready", Platform: true}); err != nil {
			t.Fatal(err)
		}
	}
	route("shop")
	if _, created, err := domains.AttachAccountNamespace(ctx, store, "harbour", "apps.test", "bdq", "2026-11-11T00:00:00Z", "ops@example.com"); err != nil || !created {
		t.Fatalf("hold: %v %v", created, err)
	}
	if ok, err := aliasPassReportingComplete(ctx, store, reg, &aliasClaimCache, boxAssetAuthority, "", false); err != nil || !ok {
		t.Fatalf("setup pass: complete=%v err=%v", ok, err)
	}
	// blog's route and bdq's exact claim on its derived-shape name arrive
	// after the setup pass, so no derived row of it exists yet.
	route("blog")
	putStartupClaim(t, store, domains.Claim{Host: "blog.harbour.apps.test", Account: "bdq", App: "blog", Route: "blog.bdq.apps.test"})
	unread := nsGetFailStore{store, domains.ClaimKey(domains.NamespaceHost("harbour", "apps.test"))}
	if ok, err := aliasPassReportingComplete(ctx, unread, reg, &aliasClaimCache, boxAssetAuthority, "", false); err != nil || ok {
		t.Fatalf("unread pass: complete=%v err=%v; want incomplete, no error", ok, err)
	}
	var lastBody []byte
	if err := edgesFilePass(ctx, store, reg, edgesFile{Box: "annie"}, "1.2.3.4", &lastBody); err != nil {
		t.Fatal(err)
	}
	body, _, err := store.Get(ctx, "control/edges/annie.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hosts map[string]struct {
			Alias      bool   `json:"alias"`
			TargetHost string `json:"target_host"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"shop", "blog"} {
		if h, ok := f.Hosts[p+".harbour.apps.test"]; !ok || !h.Alias || h.TargetHost != p+".bdq.apps.test" {
			t.Errorf("%s.harbour.apps.test = %+v (published %v); want an alias of %s.bdq.apps.test", p, h, ok, p)
		}
	}
}

// #1767: refuses-generations-lock-1 says the box takes no storage-
// generations lock: anything but a group member whose switch is on or fast
// (Option A), or a fixed box whose switch is single. Placement and the drain never hand such a box a generations
// host.
func TestEdgesFileRefusesGenerationsLockCapability(t *testing.T) {
	for _, c := range []struct {
		ref, value string
		prefix     string
		refuses    bool
	}{
		{"group", "on", "", false},
		{"group", "fast", "", false},
		{"group", "off", "", true},
		{"group", "", "", true},
		{"", "on", "instances", true},
		{"", "fast", "instances", true},
		{"", "single", "instances", false},
		{"", "single", "", true},
		{"group", "single", "instances", true},
	} {
		env := map[string]string{"CARLOS_BOX_REFERENCE": c.ref, "CARLOS_HA_GENERATIONS": c.value, "CARLOS_HIBERNATE_PREFIX": c.prefix}
		caps := edgesFileCapabilities(func(k string) string { return env[k] })
		if got := slices.Contains(caps, "refuses-generations-lock-1"); got != c.refuses {
			t.Fatalf("reference %q, switch %q: refuses-generations-lock-1 %v, want %v (%v)", c.ref, c.value, got, c.refuses, caps)
		}
	}
}
