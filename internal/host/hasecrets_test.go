package host

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// testRegistryHA is a registry holding host as a born-HA instance on the
// nested layout.
func testRegistryHA(t *testing.T, dd, host string) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := os.MkdirAll(provision.InstanceDir(dd, host), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{
		Host: host, Kind: "instance", Account: "bab", App: "shop", Status: "ready", Hibernate: true, HA: true,
		DBPath: provision.NestedDBPath(dd, host), Socket: provision.NestedSocket(host),
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

// The schedule runner never mints an HA host's token: it only reads, and
// answers "" when there is none (the activator fills the token from the
// restored env after the wake).
func TestHAScheduleTokenNeverMints(t *testing.T) {
	const host = "shop.example.com"
	for _, svc := range []*activator.Service{nil, {}} {
		dd := t.TempDir()
		reg := testRegistryHA(t, dd, host)
		tok, err := scheduleToken(dd, svc, reg)(host)
		nested := filepath.Join(provision.InstanceDir(dd, host), host+".env")
		if err != nil || tok != "" || exists(nested) || exists(filepath.Join(dd, host+".env")) {
			t.Fatalf("svc %v: token %q, err %v; minted %v", svc != nil, tok, err, exists(nested))
		}
		// A token already there is read, not rewritten.
		if err := os.WriteFile(nested, []byte("CARLOS_ADMIN_TOKEN=held\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if tok, err := scheduleToken(dd, svc, reg)(host); err != nil || tok != "held" {
			t.Fatalf("svc %v: token %q, err %v", svc != nil, tok, err)
		}
	}
}

// haKeys is a backfiller that also classifies, as the exec backend does.
type haKeys struct {
	fakeKeyBackfiller
	ha map[string]bool
}

func (k *haKeys) IsHA(_ context.Context, rt registry.Route) (bool, error) { return k.ha[rt.Host], nil }

// The instance-key backfill skips HA hosts: their key is minted only at
// their launch, behind the mint gate. The row's mark and the box's
// classification each count.
func TestHABackfillSkipsHAHosts(t *testing.T) {
	ready := func(host string, ha bool) registry.Route {
		return registry.Route{Host: host, Kind: "instance", Status: "ready", Socket: "/run/carlos/" + host + ".sock", HA: ha}
	}
	marked, recorded, shop := ready("marked.example.com", true), ready("recorded.example.com", false), ready("shop.example.com", false)
	keys := &haKeys{fakeKeyBackfiller: fakeKeyBackfiller{got: map[string]activator.InstanceKeyOutcome{shop.Host: activator.InstanceKeyMinted}},
		ha: map[string]bool{marked.Host: true, recorded.Host: true}}
	g := keyBackfillInSlot{keys: keys, slot: openSlot, route: routeOf(marked, recorded, shop)}
	st := backfillInstanceKeys(t.Context(), []registry.Route{marked, recorded, shop}, g)
	if !reflect.DeepEqual(keys.asked, []string{shop.Host}) || st != (instanceKeyBackfill{Minted: 1, Skipped: 2}) {
		t.Fatalf("asked %v, stats %+v", keys.asked, st)
	}
	// A backfiller that cannot classify: the row's mark decides.
	plain := &fakeKeyBackfiller{}
	g = keyBackfillInSlot{keys: plain, slot: openSlot, route: routeOf(marked)}
	if st := backfillInstanceKeys(t.Context(), []registry.Route{marked}, g); len(plain.asked) != 0 || st != (instanceKeyBackfill{Skipped: 1}) {
		t.Fatalf("asked %v, stats %+v", plain.asked, st)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }
