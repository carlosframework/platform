package host

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Fleet secrets key, Task 10 (spec 2026-10-29-fleet-secrets-key-design.md §6):
// no box code changes, so the box side is proved here. A fleet box with
// CARLOS_SECRETS_KEY set runs the config guard and the sync pass over the
// store door, and the console seals a fleet app's values to the fleet's own
// key. These tests stand up the real door (a real edge, the registry-backed
// credential table, the real ACL, a DirStore behind it) and drive a box that
// is built from its environment the way runAgent builds it: the guard and the
// sync pass over openDeployStoreEnv's store, CARLOS_REGION=fleet/<name>,
// CARLOS_SECRETS_KEY the fleet's key.
//
// Neutral names: account "bab" is the sqid of id 7, app "shop", fleets "home"
// and "away", one box "box-1" in each.

const (
	fskApp   = "shop"
	fskHost  = "shop.home.example.com"
	fskLabel = "box-1"
)

// fskWorld is one platform and two fleets of one account. The bucket (store)
// is the console's side: the tests write config to it the way the console
// does, and no box code path touches it. A box sees only the door.
type fskWorld struct {
	t       *testing.T
	srvURL  string
	store   *release.DirStore
	account string
	tokens  map[string]string // fleet -> that fleet's box token
	// The three keys of the world: each fleet's own, and the deployment's.
	keys map[string]*ecdh.PrivateKey // "home", "away", "deployment"
}

func newFSKWorld(t *testing.T) *fskWorld {
	t.Helper()
	w := &fskWorld{
		t:       t,
		account: domains.Sqid(7),
		tokens:  map[string]string{"home": "home-token", "away": "away-token"},
		keys:    map[string]*ecdh.PrivateKey{},
		store:   release.NewDirStore(t.TempDir()),
	}
	for _, name := range []string{"home", "away", "deployment"} {
		k, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		w.keys[name] = k
	}

	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	for fleet, token := range w.tokens {
		if err := reg.UpsertFleet(registry.Fleet{Name: fleet, Account: w.account, Bucket: fleet + "-data"}); err != nil {
			t.Fatalf("UpsertFleet(%s): %v", fleet, err)
		}
		sum := sha256.Sum256([]byte(token))
		if err := reg.AddFleetBox(registry.FleetBox{
			Fleet: fleet, Label: fskLabel, TokenHash: hex.EncodeToString(sum[:]), Status: "active",
		}); err != nil {
			t.Fatalf("AddFleetBox(%s): %v", fleet, err)
		}
	}

	_, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatalf("edge.New: %v", err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	w.srvURL = srv.URL
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(w.store, pub, filepath.Join(t.TempDir(), "cache"))
	e.EnableTunnels(edge.NewTunnelHub(u.Hostname(), nil))
	if err := e.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	return w
}

// putConfig writes the app's default config the way the console does: one
// secret sealed with a v2 envelope bound to (account, app) to the key named
// by sealedTo, plus one plain variable.
func (w *fskWorld) putConfig(sealedTo, plaintext string) {
	w.t.Helper()
	s := appconfig.NewSealer(w.keys[sealedTo].PublicKey(), appconfig.Binding{Account: w.account, App: fskApp}, true)
	v, err := s.Seal(appconfig.Binding{Account: w.account, App: fskApp}, []byte(plaintext))
	if err != nil {
		w.t.Fatal(err)
	}
	body, err := json.Marshal(appconfig.Manifest{Schema: 1, App: fskApp, Vars: map[string]appconfig.Var{
		"STRIPE_KEY": v,
		"LOG_LEVEL":  {Kind: "env", Value: "info"},
	}})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.store.Put(context.Background(), appconfig.Key(w.account, fskApp), body, ""); err != nil {
		w.t.Fatal(err)
	}
}

// fskBox is one fleet box: its environment, the store its loops open from it,
// the config guard built from it, and the data directory its sync writes to.
type fskBox struct {
	getenv func(string) string
	store  release.Store
	guard  *configGuard
	reg    *registry.Registry
	dd     string
	route  registry.Route
}

// box builds the box of fleet, holding the key named holds (the box's own
// CARLOS_SECRETS_KEY), with no deployment bucket or dir so that its store is
// the door.
func (w *fskWorld) box(fleet, holds string) *fskBox {
	w.t.Helper()
	env := map[string]string{
		"CARLOS_FLEET":        fleet,
		"CARLOS_FLEET_BOX":    fskLabel,
		"CARLOS_REGION":       "fleet/" + fleet,
		"CARLOS_TUNNEL_URL":   w.srvURL,
		"CARLOS_TUNNEL_TOKEN": w.tokens[fleet],
		"CARLOS_SECRETS_KEY":  keyB64(w.keys[holds]),
	}
	getenv := func(k string) string { return env[k] }
	store, err := openDeployStoreEnv(context.Background(), getenv)
	if err != nil {
		w.t.Fatalf("open the box's store: %v", err)
	}
	if _, ok := store.(*release.DirStore); ok {
		w.t.Fatal("the box's store is the bucket itself, not the door")
	}
	g := newConfigGuard(getenv, func(ctx context.Context) (release.Store, error) {
		return openDeployStoreEnv(ctx, getenv)
	})
	reg := restartTestRegistry(w.t)
	rt := registry.Route{Host: fskHost, Kind: "instance", App: fskApp, Account: w.account,
		Hibernate: true, Status: "ready", Socket: "/run/carlos/" + fskHost + ".sock"}
	if err := reg.Upsert(rt); err != nil {
		w.t.Fatal(err)
	}
	return &fskBox{getenv: getenv, store: store, guard: g, reg: reg, dd: w.t.TempDir(), route: rt}
}

// admit is the guard's answer for the instance: the admission the activator
// asks before it takes the lease.
func (b *fskBox) admit() error {
	return b.guard.Gate(context.Background(), b.route)
}

// sync runs the box's config pass (the one configSyncLoop runs) and returns
// the rendered <host>.config.env, or "" when the pass wrote none.
func (b *fskBox) sync(t *testing.T) string {
	t.Helper()
	priv, err := appconfig.ParsePrivateKey(b.getenv("CARLOS_SECRETS_KEY"), "CARLOS_SECRETS_KEY")
	if err != nil {
		t.Fatal(err)
	}
	// The pass may refuse a host it cannot render; what matters is the file.
	_ = syncExecSerialized(context.Background(), b.reg, b.store, appconfigtest.Keys(t, priv, nil), b.dd, nil)
	raw, err := os.ReadFile(filepath.Join(b.dd, fskHost+".config.env"))
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A v2 envelope sealed to the fleet key renders into <host>.config.env on a
// fleet box that holds that key, and the admission question answers nil.
func TestFleetBoxRendersFleetKeyConfig(t *testing.T) {
	w := newFSKWorld(t)
	w.putConfig("home", "sk_live_example")
	b := w.box("home", "home")

	if err := b.admit(); err != nil {
		t.Fatalf("CanProvideConfig through the guard = %v, want nil", err)
	}
	if got := b.sync(t); got != "LOG_LEVEL=info\nSTRIPE_KEY=sk_live_example\n" {
		t.Errorf("%s.config.env = %q, want the fleet-sealed secret rendered", fskHost, got)
	}
}

// The same box refuses an envelope sealed to the deployment key: it renders
// nothing and the guard says cannot_open.
func TestFleetBoxRefusesDeploymentKeyConfig(t *testing.T) {
	w := newFSKWorld(t)
	w.putConfig("deployment", "sk_live_example")
	b := w.box("home", "home")

	if got := reasonOfGate(t, b.admit()); got != appconfig.ReasonCannotOpen {
		t.Errorf("reason = %q, want %q", got, appconfig.ReasonCannotOpen)
	}
	if got := b.sync(t); got != "" {
		t.Errorf("%s.config.env = %q, want none written", fskHost, got)
	}
}

// Fleet away's box, holding away's key, cannot render an app of fleet home:
// the door lets it read the account's config (one account), and its key
// does not open what the console sealed to home's.
func TestFleetBoxCannotRenderAnotherFleetsApp(t *testing.T) {
	w := newFSKWorld(t)
	w.putConfig("home", "sk_live_example")
	b := w.box("away", "away")

	if got := reasonOfGate(t, b.admit()); got != appconfig.ReasonCannotOpen {
		t.Errorf("reason = %q, want %q", got, appconfig.ReasonCannotOpen)
	}
	if got := b.sync(t); got != "" {
		t.Errorf("%s.config.env = %q, want none written", fskHost, got)
	}
}

// The witnesses above are expected to pass at once, so this is the proof that
// each can fail: the same fixtures with one thing changed give the opposite
// answer on every line. Sealing to the wrong recipient fails the rendering
// witness; handing a refusing box the matching key fails the refusal ones.
func TestFleetBoxWitnessesCanFail(t *testing.T) {
	t.Run("a wrong recipient does not render", func(t *testing.T) {
		w := newFSKWorld(t)
		w.putConfig("away", "sk_live_example") // sealed to a key home's box does not hold
		b := w.box("home", "home")
		if err := b.admit(); err == nil {
			t.Error("admitted a config sealed to another key")
		}
		if got := b.sync(t); got != "" {
			t.Errorf("rendered %q for an envelope sealed to another key", got)
		}
	})
	t.Run("the deployment key's holder renders what was sealed to it", func(t *testing.T) {
		w := newFSKWorld(t)
		w.putConfig("deployment", "sk_live_example")
		b := w.box("home", "deployment")
		if err := b.admit(); err != nil {
			t.Errorf("a box holding the key it was sealed to refused: %v", err)
		}
		if got := b.sync(t); !strings.Contains(got, "STRIPE_KEY=sk_live_example") {
			t.Errorf("a box holding the key it was sealed to rendered %q", got)
		}
	})
	t.Run("the matching key opens another fleet's app", func(t *testing.T) {
		w := newFSKWorld(t)
		w.putConfig("home", "sk_live_example")
		b := w.box("away", "home") // away's box holding home's key
		if err := b.admit(); err != nil {
			t.Errorf("a box holding the matching key refused: %v", err)
		}
		if got := b.sync(t); !strings.Contains(got, "STRIPE_KEY=sk_live_example") {
			t.Errorf("a box holding the matching key rendered %q", got)
		}
	})
}

// §6: the platform's candidate sets read only control/edges/, which fleet
// boxes never write. A fleet-mode agent's edges publisher loop exits at once,
// before it opens a store or writes a key. (TestShouldSkipPublisherElection
// pins the predicate; this runs the loop itself.)
func TestFleetBoxWritesNoEdgesFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	t.Setenv("CARLOS_FLEET", "home")
	t.Setenv("CARLOS_REGION", "fleet/home")

	done := make(chan struct{})
	go func() {
		defer close(done)
		edgesFileLoop(nil, false, nil, "")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("edgesFileLoop did not return on a fleet box")
	}
	if _, err := os.Stat(filepath.Join(dir, "control", "edges")); !os.IsNotExist(err) {
		t.Errorf("a fleet box wrote under control/edges/ (stat err %v)", err)
	}
}
