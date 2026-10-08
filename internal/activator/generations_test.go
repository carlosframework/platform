package activator

import (
	"math"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// withGenerations sets the dormant switch for one test and restores it after.
// Every test that builds a Service with the switch on goes through here: the
// switch is package state, so a test that forgot to restore it would turn
// generations on for every test after it.
func withGenerations(t *testing.T, on bool) {
	t.Helper()
	prev := GenerationsEnabled()
	SetGenerations(on)
	t.Cleanup(func() { SetGenerations(prev) })
}

// The cross-plan review item this plan owns: a 120-byte hostname gets
// generation and control sockets under the 108-byte sockaddr_un limit, in
// both layouts, at the largest generation number a uint64 can hold.
func TestGenerationSocketsFitSockaddrUnForLongHosts(t *testing.T) {
	for _, host := range []string{
		"h",
		strings.Repeat("a", 110) + ".bab.io", // 117 bytes
		strings.Repeat("b", 113) + ".bab.io", // 120 bytes
		strings.Repeat("c", 253),
	} {
		for _, n := range []uint64{1, 42, math.MaxUint64} {
			flat := GenSocketPath(host, n)
			if got := len(flat + ".control"); got > 60 {
				t.Errorf("GenSocketPath(%d-byte host, %d)+.control = %d bytes, want at most 60 (spec §7.1)", len(host), n, got)
			}
			nested := NestedGenSocket(host, n)
			for _, p := range []string{flat, flat + ".control", nested, nested + ".control"} {
				if len(p) > provision.MaxUnixPath {
					t.Errorf("%q is %d bytes, over the %d a unix socket address holds", p, len(p), provision.MaxUnixPath)
				}
			}
		}
	}
}

func TestGenSocketPathShape(t *testing.T) {
	got := GenSocketPath("bill.go.tito.io", 7)
	if !strings.HasPrefix(got, "/run/carlos/g/") || !strings.HasSuffix(got, ".7.sock") {
		t.Fatalf("GenSocketPath = %q, want /run/carlos/g/<h12>.7.sock", got)
	}
	h12 := strings.TrimSuffix(strings.TrimPrefix(got, "/run/carlos/g/"), ".7.sock")
	if len(h12) != 12 || strings.Trim(h12, "0123456789abcdef") != "" {
		t.Fatalf("hash part %q is not 12 lower-case hex digits", h12)
	}
	if strings.Contains(got, "bill") {
		t.Fatalf("GenSocketPath %q embeds the hostname; the bound depends on it never doing so", got)
	}
	if GenSocketPath("bill.go.tito.io", 8) == got || GenSocketPath("other.go.tito.io", 7) == got {
		t.Fatal("generation paths collide across generations or hosts")
	}
	if got, want := NestedGenSocket("bill.go.tito.io", 7), "/run/carlos/instances/bill.go.tito.io/app.7.sock"; got != want {
		t.Fatalf("NestedGenSocket = %q, want %q", got, want)
	}
}

func TestGenCounterIsProcessWideAndNeverRepeats(t *testing.T) {
	seen := map[uint64]bool{}
	var last uint64
	for i := 0; i < 1000; i++ {
		n := nextGen()
		if n == 0 || seen[n] || n <= last {
			t.Fatalf("nextGen returned %d after %d (seen=%v); want strictly increasing, never 0", n, last, seen[n])
		}
		seen[n], last = true, n
	}
}

func TestCanonicalGenKeepsTheRouteSocket(t *testing.T) {
	rt := registry.Route{Host: "h.example.com", Socket: "/run/carlos/h.example.com.sock"}
	g := canonicalGen(rt, 3, "v1")
	if g.N != 3 || g.Socket != rt.Socket || g.Control != rt.Socket+".control" || g.Build != "v1" {
		t.Fatalf("canonicalGen = %+v", g)
	}
	if g := canonicalGen(registry.Route{Host: "w"}, 4, ""); g.Control != "" {
		t.Fatalf("a socketless route got control %q", g.Control)
	}
}

func TestGenerationsSwitchDefaultsOff(t *testing.T) {
	if GenerationsEnabled() {
		t.Fatal("generations are on by default; CARLOS_SWAP unset must leave them off (spec §15)")
	}
}
