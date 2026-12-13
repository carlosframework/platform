package host

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Every reconcile pass fills the one lifetime index the activator reads.
func TestBoxProvisionConfigCarriesTheLifetimeIndex(t *testing.T) {
	reg, noEnv := testRegistry(t), func(string) string { return "" }
	if a, b := BoxProvisionConfig(reg, noEnv, nil, nil), BoxProvisionConfig(reg, noEnv, nil, nil); a.Lifetimes == nil || a.Lifetimes != boxLifetimes || b.Lifetimes != boxLifetimes {
		t.Fatalf("pass configs carry %p and %p, want the box's %p", a.Lifetimes, b.Lifetimes, boxLifetimes)
	}
}

// Config.Record on this box: the record from the deployment store, under
// the route's effective account and the box's judge, as a lifetime entry;
// the store opened once; a missing record or a store that will not open is
// an error. Run claims-on (nil judge) and claims-off (the box's judge).
func TestHARecordFactsReadsTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name  string
		judge *provision.LifetimeJudge
	}{{"claims on", newBoxJudge(claimsOnEnv)}, {"claims off", newBoxJudge(claimsOffEnv)}} {
		t.Run(tc.name, func(t *testing.T) { testHARecordFactsReadsTheRecord(t, tc.judge) })
	}
}

func testHARecordFactsReadsTheRecord(t *testing.T, judge *provision.LifetimeJudge) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	acct := domains.Sqid(2)
	rec := provision.Record{Schema: 1, Host: "shop.example.com", App: "shop", Account: acct, Channel: "stable",
		CreatedAt: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC), HA: true}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	opens := 0
	read := haRecordFacts(func(context.Context) (release.Store, error) { opens++; return s, nil }, judge)
	got, err := read(ctx, registry.Route{Host: rec.Host, App: rec.App, Account: acct})
	want, _ := activator.RecordFactsOf(rec)
	if err != nil || got != want || !got.HA {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := read(ctx, registry.Route{Host: "gone.example.com", App: rec.App, Account: acct}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing record: %v", err)
	}
	if opens != 1 {
		t.Fatalf("the store was opened %d times", opens)
	}
	down := haRecordFacts(func(context.Context) (release.Store, error) { return nil, errors.New("no bucket") }, judge)
	if _, err := down(ctx, registry.Route{Host: rec.Host, App: rec.App}); err == nil || !strings.Contains(err.Error(), "no bucket") {
		t.Fatalf("a store that will not open: %v", err)
	}
}

// Claims off, the record read is judged: once the host's incarnation slot
// no longer vouches for the record (its lifetime retired), the HA wake's
// record read is os.ErrNotExist, never the stale record's lifetime.
func TestHARecordFactsJudgesTheLifetime(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	acct := domains.Sqid(2)
	rec := provision.Record{Schema: 1, Host: "shop.example.com", App: "shop", Account: acct, Channel: "stable",
		CreatedAt: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC), HA: true}
	if err := provision.CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	reads := &slotReads{Store: s}
	read := haRecordFacts(func(context.Context) (release.Store, error) { return reads, nil }, newBoxJudge(claimsOffEnv))
	rt := registry.Route{Host: rec.Host, App: rec.App, Account: acct}
	if got, err := read(ctx, rt); err != nil || !got.HA {
		t.Fatalf("a live record: %+v, %v", got, err)
	}
	if reads.reads() == 0 {
		t.Fatal("the record read did not observe the host incarnation slot")
	}
	retireLifetime(t, s, acct, rec.App, rec.Host)
	if got, err := read(ctx, rt); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a record its slot no longer vouches for: %+v, %v; want os.ErrNotExist", got, err)
	}
}

// RunAgent wires the HA wake before the Service starts: the record facts,
// the identity, the index, the registry, the startup sweep's proof, the
// escrow key and the obligation store (syntactic, like the policy cache's
// wiring test).
func TestAgentWiresTheHAWake(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "Start:   svc.Start,")
	for _, want := range []string{
		"cfg.Record = haRecordFacts(openDeployStore, boxJudge)",
		"cfg.Self = lease.CurrentSelf",
		"eb.Lifetimes = boxLifetimes",
		"eb.Registry = reg",
		"eb.StartupSwept = seedSweptAtStart.Load",
		"eb.FilesStore = fs",
		`eb.EscrowKeys = haEscrowKeys(os.Getenv)`,
		`lease.SetObligationDir(filepath.Join(dd, ".ha-owed"))`,
	} {
		i := strings.Index(body, want)
		if i < 0 || start < 0 || i > start {
			t.Errorf("%q is not wired before the Service starts", want)
		}
	}
}

// The escrow keys are LoadKeys of the environment, surrounding space
// trimmed: their P-256 key is CARLOS_SECRETS_KEY. One that is unset or does
// not parse leaves no P-256 key, and HA publication refuses on the box.
func TestHAEscrowKeyParsesTheSecretsKey(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw := base64.StdEncoding.EncodeToString(priv.Bytes())
	env := func(v string) func(string) string {
		return func(name string) string {
			if name == "CARLOS_SECRETS_KEY" {
				return v
			}
			return ""
		}
	}
	if got := haEscrowKeys(env(" " + raw + "\n")).P256(); got == nil || !got.Equal(priv) {
		t.Fatalf("the escrow key is %v, want the configured one", got)
	}
	for _, bad := range []string{"", "not-a-key"} {
		if got := haEscrowKeys(env(bad)).P256(); got != nil {
			t.Fatalf("%q parsed as an escrow key", bad)
		}
	}
}

// The files store an HA wake restores from and publishes to is the one
// builder lease shares (Task 10): it reaches a CARLOS_S3_ENDPOINT store
// even when no region is configured anywhere, signing as the lease does,
// and does both halves (a conditional create, then a read) there.
func TestProductionFilesStoreHonoursTheEndpoint(t *testing.T) {
	fx := locktest.NewLockFixture(t)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	ctx := context.Background()
	s, err := newProductionFilesStore(ctx, fx.Bucket, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "shop.example.com/files/0/manifest.json", []byte(`{}`), ""); err != nil {
		t.Fatalf("put through the endpoint: %v", err)
	}
	if body, _, err := s.Get(ctx, "shop.example.com/files/0/manifest.json"); err != nil || string(body) != `{}` {
		t.Fatalf("get through the endpoint: %q, %v", body, err)
	}
	if got := strings.Join(fx.Requests(), ","); got != "PUT shop.example.com/files/0/manifest.json,GET shop.example.com/files/0/manifest.json" {
		t.Fatalf("the endpoint saw %s", got)
	}
}
