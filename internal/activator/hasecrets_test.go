package activator

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// haLaunchBackend is haBackend with a short run directory, so the launch
// path's unix sockets fit whatever the test's name.
func haLaunchBackend(t *testing.T, host string) (*ExecBackend, registry.Route) {
	t.Helper()
	b, rt := haBackend(t, host)
	run, err := os.MkdirTemp("", "ha")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	b.RunDirOverride = run
	rt.Socket = nestedRoute(b, host).Socket
	if err := b.Registry.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	return b, rt
}

// launchForTest is the nested launch path's preparation for the run role,
// the step every nested start takes before root starts the unit: the mint
// gate, the admin token, the instance key and the secrets' publish.
func (b *ExecBackend) launchForTest(rt registry.Route) error {
	_, ctl, logs, _, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, rt.Socket, 0, nil)
	if ctl != nil {
		ctl.Close()
	}
	if logs != nil {
		logs.Close()
	}
	return err
}

func writeEnv(t *testing.T, b *ExecBackend, rt registry.Route, body string) {
	t.Helper()
	p := b.pathsFor(rt)
	if err := os.MkdirAll(filepath.Dir(p.envFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func envFileHas(t *testing.T, b *ExecBackend, rt registry.Route, name string) bool {
	t.Helper()
	raw, err := os.ReadFile(b.pathsFor(rt).envFile)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return parseEnvBytes(raw)[name] != ""
}

func envValues(t *testing.T, b *ExecBackend, rt registry.Route, names ...string) []string {
	t.Helper()
	raw, err := os.ReadFile(b.pathsFor(rt).envFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	env := parseEnvBytes(raw)
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = env[n]
	}
	return out
}

// platformEnv is the sealed env item of the host's files manifest as
// stored now, opened, "" when there is none.
func platformEnv(t *testing.T, b *ExecBackend, rt registry.Route) string {
	t.Helper()
	ctx := context.Background()
	prefix := b.filesPrefix(rt.Host)
	m, found, err := hostfiles.Load(ctx, b.FilesStore, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		return ""
	}
	if _, ok := m.Platform[hostfiles.SealedEnvItem]; !ok {
		return ""
	}
	env, err := hostfiles.ReadSealed(ctx, b.FilesStore, prefix, m, hostfiles.SealedEnvItem, nil, sealerOf(t, b, rt))
	if err != nil {
		t.Fatal(err)
	}
	return string(env)
}

// publishSealedEnv publishes env as the host's sealed env item, through the
// host's own publisher, as a launch before this one did.
func publishSealedEnv(t *testing.T, b *ExecBackend, rt registry.Route, env string) {
	t.Helper()
	writeEnv(t, b, rt, env)
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// failingCommits is a files store whose next n manifest writes fail.
type failingCommits struct {
	release.Store
	mu sync.Mutex
	n  int
}

func (s *failingCommits) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.HasSuffix(key, "manifest.json") {
		s.mu.Lock()
		fail := s.n > 0
		if fail {
			s.n--
		}
		s.mu.Unlock()
		if fail {
			return "", errors.New("store unavailable")
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func failFilesCommitOnce(t *testing.T, b *ExecBackend) {
	t.Helper()
	b.FilesStore = &failingCommits{Store: b.FilesStore, n: 1}
}

// r2.3: beside an existing manifest, an env missing a secret is a lost env,
// and nothing is minted into it.
func TestHATokenNotMintedBesideAManifest(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	publishManifest(t, b, rt, nil, "CARLOS_INSTANCE_KEY=k1\n")
	writeEnv(t, b, rt, "CARLOS_INSTANCE_KEY=k1\n")
	if err := b.launchForTest(rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("launch: %v; token minted: %v", err, envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN"))
	}
	// The key alone missing defers the same way.
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n")
	if err := b.launchForTest(rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, InstanceKeyVar) {
		t.Fatalf("launch: %v; key minted: %v", err, envFileHas(t, b, rt, InstanceKeyVar))
	}
}

// Every other instance-key producer goes through the same gate: the
// backfill defers beside a manifest and writes nothing.
func TestHABackfillNotMintedBesideAManifest(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	publishManifest(t, b, rt, nil, "CARLOS_ADMIN_TOKEN=t1\n")
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n")
	if _, err := b.BackfillInstanceKey(context.Background(), rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, InstanceKeyVar) {
		t.Fatalf("backfill: %v; key minted: %v", err, envFileHas(t, b, rt, InstanceKeyVar))
	}
}

// The first launch's publish fails: the launch fails, and its retry
// publishes the secrets it minted before it succeeds.
func TestHALaunchRetryPublishesPendingSecretFirst(t *testing.T) {
	b, rt := haLaunchBackend(t, "fresh.example.com")
	failFilesCommitOnce(t, b)
	if err := b.launchForTest(rt); err == nil {
		t.Fatal("launched without an acknowledged publish")
	}
	minted := envValues(t, b, rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar)
	if minted[0] == "" || minted[1] == "" {
		t.Fatalf("the first launch minted %v", minted)
	}
	if err := b.launchForTest(rt); err != nil {
		t.Fatal(err)
	}
	pub := platformEnv(t, b, rt)
	if !strings.Contains(pub, "CARLOS_ADMIN_TOKEN="+minted[0]) || !strings.Contains(pub, InstanceKeyVar+"="+minted[1]) {
		t.Fatalf("published env %q, want the pair the first launch minted", pub)
	}
}

// A launch whose env already matches the manifest publishes nothing: a
// restore wake costs no manifest write.
func TestHALaunchAcknowledgedEnvWritesNothing(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	env := "CARLOS_ADMIN_TOKEN=t1\n" + InstanceKeyVar + "=k1\n"
	publishSealedEnv(t, b, rt, env)
	failFilesCommitOnce(t, b) // a write would fail the launch
	if err := b.launchForTest(rt); err != nil {
		t.Fatal(err)
	}
}

// A box whose CARLOS_SECRETS_KEY did not parse publishes nothing: its
// publisher does not open, a launch's publish fails, and nothing is
// written under the prefix.
func TestHAPublicationRefusesWithoutAKey(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, "shop.example.com")
	b.EscrowKeys = appconfig.Keys{}
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n")
	writeFiles(t, b, rt, map[string]string{"instance.key": "k1"})
	if _, err := b.openHostFiles(ctx, rt); err == nil {
		t.Fatal("a publisher opened with no escrow key")
	}
	if err := b.haSecretsReady(ctx, rt, []byte("CARLOS_ADMIN_TOKEN=t1\n")); err == nil {
		t.Fatal("a launch's secrets were acknowledged with no escrow key")
	}
	b.stageWakeFiles(rt, hostfiles.Baseline{})
	if _, ok := b.wakeFiles(rt.Host); ok {
		t.Fatal("a wake publisher was staged with no escrow key")
	}
	if objs := prefixObjects(t, b, rt); len(objs) != 0 {
		t.Fatalf("written under the prefix with no escrow key: %d object(s)", len(objs))
	}
}

// A launch while the host is awake publishes through the entry's own
// publisher, never a second one (which would supersede it).
func TestHALaunchUsesTheEntryPublisher(t *testing.T) {
	ctx := context.Background()
	b, rt := haLaunchBackend(t, "shop.example.com")
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := b.newHostFiles(rt, pub)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	b.useEntryFiles(func(host string) *hostFiles { asked++; return entry })
	if err := b.launchForTest(rt); err != nil {
		t.Fatal(err)
	}
	if asked == 0 || !strings.Contains(platformEnv(t, b, rt), "CARLOS_ADMIN_TOKEN=") {
		t.Fatalf("asked %d; published %q", asked, platformEnv(t, b, rt))
	}
	// The entry's publisher is still the manifest's writer: it commits on.
	writeEnv(t, b, rt, envFileBytes(t, b, rt)+"SHOP_MODE=b\n")
	if err := entry.PublishPlatformNow(ctx); err != nil {
		t.Fatalf("the entry's publisher was superseded: %v", err)
	}
}

// Neither HA nor escrowed (a row with no app a sealer could bind): no
// gate, no publish, nothing read from the files store. A host that is not
// HA but is eligible is escrowed instead (escrow_test.go).
func TestLegacyLaunchPublishesNothing(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	h := haFixOf(b)
	h.mu.Lock()
	h.records[rt.Host] = haRecord(rt.Host, false)
	h.mu.Unlock()
	b.Lifetimes = nil
	rt.App = ""
	if b.escrowEligible(rt) {
		t.Fatal("fixture: the row is eligible for escrow")
	}
	publishManifest(t, b, rt, nil, "CARLOS_INSTANCE_KEY=k1\n")
	writeEnv(t, b, rt, "CARLOS_INSTANCE_KEY=k1\n")
	if err := b.launchForTest(rt); err != nil || !envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("launch: %v", err)
	}
	rt.App = "shop"
	if strings.Contains(platformEnv(t, b, rt), "CARLOS_ADMIN_TOKEN") {
		t.Fatal("a legacy host's env was published")
	}
}

// G7: a tick for an HA or an escrowed host carries the token of the env
// its wake restored, whatever the runner read before the wake; any other
// host's tick is left alone.
func TestFillScheduledToken(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	a := newTrackedService(t, Config{Bucket: b.Cfg.Bucket, Idle: time.Hour}, b, b.Registry)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=restored\n")
	r := httptest.NewRequest(http.MethodPost, "http://shop.example.com/tick", nil)
	r.Header.Set("Authorization", "Bearer ")
	if err := a.fillScheduledToken(r, rt); err != nil || r.Header.Get("Authorization") != "Bearer restored" {
		t.Fatalf("fill: %v, header %q", err, r.Header.Get("Authorization"))
	}
	writeEnv(t, b, rt, "OTHER=1\n")
	if err := a.fillScheduledToken(r, rt); err == nil {
		t.Fatal("no token after the wake should fail the tick")
	}
	// Not HA but escrowed: the token is filled the same way.
	h := haFixOf(b)
	h.mu.Lock()
	h.records[rt.Host] = haRecord(rt.Host, false)
	h.mu.Unlock()
	b.Lifetimes = nil
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=escrowed\n")
	if err := a.fillScheduledToken(r, rt); err != nil || r.Header.Get("Authorization") != "Bearer escrowed" {
		t.Fatalf("escrowed: %v, header %q", err, r.Header.Get("Authorization"))
	}
	// Neither: the runner's token is left alone.
	rt.App = ""
	r.Header.Set("Authorization", "Bearer runner")
	if err := a.fillScheduledToken(r, rt); err != nil || r.Header.Get("Authorization") != "Bearer runner" {
		t.Fatalf("legacy: %v, header %q", err, r.Header.Get("Authorization"))
	}
}

// G7, through ServeScheduled: the tick the app receives carries the
// restored token.
func TestServeScheduledFillsTheTokenAfterTheWake(t *testing.T) {
	s, _ := haServiceEntry(t, "shop.example.com")
	tok := envValues(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN")[0]
	if tok == "" {
		t.Fatal("the wake minted no token")
	}
	var got string
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") })
	r := httptest.NewRequest(http.MethodPost, "http://shop.example.com/tick", nil)
	r.Header.Set("Authorization", "Bearer ")
	if !s.a.ServeScheduled(httptest.NewRecorder(), r, s.rt, proxy) || got != "Bearer "+tok {
		t.Fatalf("the app got %q, want the restored token", got)
	}
}

// Review Focus 4, r3.8: the first wake mints, and the agent dies before
// the files commit lands. The same box, restarted, takes its own expired
// lock on the startup sweep's proof; the unpublished pair is set aside,
// a new one is minted, and the app starts only once the manifest holds it.
// Another box stays refused throughout.
func TestFirstWakeCrashBeforePublishRemints(t *testing.T) {
	s := haService(t, "fresh.example.com")
	manifestKey := hostfiles.ManifestKey(s.b.filesPrefix(s.rt.Host))
	// The crash: the first manifest write never lands, and the agent that
	// sent it never runs again.
	stuck, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.fx.BeforeWrite(func(method, key string) {
		if key != manifestKey {
			return
		}
		blocked := false
		once.Do(func() { blocked = true })
		if blocked {
			close(stuck)
			<-release
		}
	})
	dead := make(chan struct{})
	goTracked(func() {
		defer close(dead)
		_, _ = s.wakeForTest(context.Background())
	})
	t.Cleanup(func() {
		close(release)
		select {
		case <-dead:
		case <-time.After(time.Minute):
			t.Error("the dead agent's wake never returned")
		}
	})
	select {
	case <-stuck:
	case <-time.After(30 * time.Second):
		t.Fatal("crash not simulated: the wake never reached its publish")
	}
	lost := envValues(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar)
	if lost[0] == "" || lost[1] == "" {
		t.Fatalf("the first wake minted %v", lost)
	}
	if platformEnv(t, s.b, s.rt) != "" {
		t.Fatal("the pair was published before the crash")
	}
	// Its TTL passes: the dead agent's HA lock, expired.
	v := s.lockView(t)
	if v.Absent || v.Lock.Release != nil || !v.HAOn() {
		t.Fatalf("the dead agent left %+v", v)
	}
	expired := v.Lock
	expired.ExpiresAt = time.Now().Add(-time.Minute).UTC()
	body, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	s.fx.PutLock(s.b.Cfg.hibernatePrefix(s.rt.Host), body)

	// Another box is refused the expired lease.
	other := s.restart(t)
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"})
	_, err = other.wakeForTest(context.Background())
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonOtherExpired) {
		t.Fatalf("another box took it: %v", err)
	}

	// The same box restarts; its startup sweep proved every unit stopped
	// (the fixture's StartupSwept), and the host's slice and flat cgroup
	// read empty: the real proof, sameBoxEmpty.
	a2 := s.restart(t)
	a2.b.sameBox.flatEvents = noFlatCgroup
	var atSpawn string
	start := s.ctl.onStart
	s.ctl.onStart = func() {
		atSpawn = platformEnv(t, a2.b, a2.rt) // read from the manifest at the spawn
		start()
	}
	if _, err := a2.wakeForTest(context.Background()); err != nil {
		t.Fatalf("the same box could not wake its own host: %v", err)
	}
	got := envValues(t, a2.b, a2.rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar)
	if got[0] == "" || got[1] == "" || got[0] == lost[0] || got[1] == lost[1] {
		t.Fatalf("secrets not reminted: %v after %v", got, lost)
	}
	if !strings.Contains(atSpawn, "CARLOS_ADMIN_TOKEN="+got[0]) || !strings.Contains(atSpawn, InstanceKeyVar+"="+got[1]) {
		t.Fatalf("the app started before its secrets were acknowledged: the manifest held %q", atSpawn)
	}
	// Another box is still refused: the host is held.
	lease.SetSelf(hafresh.Self{Ref: "b", IID: "i-b", Account: "111122223333", Region: "eu-west-1"})
	_, err = other.b.Acquire(context.Background(), other.rt)
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	var held *errLeaseHeld
	if !errors.As(err, &held) {
		t.Fatalf("another box acquired the woken host: %v", err)
	}
}

// The claim launch source's mint goes through the same gate.
func TestHAClaimTokenNotMintedBesideAManifest(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	publishManifest(t, b, rt, nil, "CARLOS_INSTANCE_KEY=k1\n")
	writeEnv(t, b, rt, "CARLOS_INSTANCE_KEY=k1\n")
	authorize := func(ctx context.Context, write func() error) error { return write() }
	if err := b.EnsureClaimAdminToken(context.Background(), rt, authorize); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("claim ensure: %v; token minted: %v", err, envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN"))
	}
}

// The flat launch path's producers go through the gate too (an HA host
// never launches flat: haSpawnGate refuses one acquired HA first).
func TestHAFlatLaunchNotMintedBesideAManifest(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	flattenRoute(t, b, &rt)
	stageLive(t, b, rt.Host, "v1")
	publishManifest(t, b, rt, nil, "CARLOS_INSTANCE_KEY=k1\n")
	writeEnv(t, b, rt, "CARLOS_INSTANCE_KEY=k1\n")
	if _, _, err := b.Start(context.Background(), rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("start: %v; token minted: %v", err, envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN"))
	}
	rt.Seed = `["seed"]`
	if err := b.Seed(context.Background(), rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("seed: %v; token minted: %v", err, envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN"))
	}
}

// setLaunchHook installs one of haLaunchHooks for the test.
func setLaunchHook(t *testing.T, hook *func(), f func()) {
	t.Helper()
	*hook = f
	t.Cleanup(func() { *hook = nil })
}

// launchEnvForTest is launchForTest returning the env the launch would
// hand the app.
func (b *ExecBackend) launchEnvForTest(rt registry.Route) (map[string]string, error) {
	_, ctl, logs, env, _, err := b.prepareKeyedAt(rt, instancectl.RoleRun, rt.Socket, 0, nil)
	if ctl != nil {
		ctl.Close()
	}
	if logs != nil {
		logs.Close()
	}
	return env, err
}

// F2 (spec §7.3): the env holds both secrets when the launch decides, and
// is replaced by one without the token before the token's producer runs.
// A manifest exists, so the producer mints nothing.
func TestHATokenNotMintedAfterAReplacementPastTheGate(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	env := "CARLOS_ADMIN_TOKEN=t1\n" + InstanceKeyVar + "=k1\n"
	publishManifest(t, b, rt, nil, env)
	writeEnv(t, b, rt, env)
	setLaunchHook(t, &haLaunchHooks.afterGate, func() { writeEnv(t, b, rt, InstanceKeyVar+"=k1\n") })
	err := b.launchForTest(rt)
	if !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
		t.Fatalf("launch: %v; token minted beside the manifest: %v", err, envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN"))
	}
}

// F2: the same for the instance key's producer.
func TestHAKeyNotMintedAfterAReplacementPastTheGate(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	env := "CARLOS_ADMIN_TOKEN=t1\n" + InstanceKeyVar + "=k1\n"
	publishManifest(t, b, rt, nil, env)
	writeEnv(t, b, rt, env)
	setLaunchHook(t, &haLaunchHooks.afterGate, func() { writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n") })
	err := b.launchForTest(rt)
	if !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, InstanceKeyVar) {
		t.Fatalf("launch: %v; key minted beside the manifest: %v", err, envFileHas(t, b, rt, InstanceKeyVar))
	}
}

// F2: the env is replaced after its publish was acknowledged. The launch
// is handed the acknowledged bytes, never the replacement.
func TestHALaunchEnvIsTheAcknowledgedOne(t *testing.T) {
	b, rt := haLaunchBackend(t, "shop.example.com")
	env := "CARLOS_ADMIN_TOKEN=t1\n" + InstanceKeyVar + "=k1\n"
	publishManifest(t, b, rt, nil, env)
	writeEnv(t, b, rt, env)
	setLaunchHook(t, &haLaunchHooks.afterPublish, func() {
		writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t2\n"+InstanceKeyVar+"=k2\n")
	})
	got, err := b.launchEnvForTest(rt)
	if err != nil {
		t.Fatal(err)
	}
	if got["CARLOS_ADMIN_TOKEN"] != "t1" || got[InstanceKeyVar] != "k1" {
		t.Fatalf("the launch was handed %q / %q, not the acknowledged t1 / k1", got["CARLOS_ADMIN_TOKEN"], got[InstanceKeyVar])
	}
}

// The HA mint guard and the storage generations files fence (Task 5 fix
// round 1). A placeholder a fence created over an empty tree (seq 0, no
// entry, platform item or origin) is no manifest: the mint goes ahead,
// also after a second take re-stamps it, on the store path and the wake
// publisher's path alike. Any manifest a publisher ever committed to
// refuses, fenced or not.
func TestHAMintGuardFencePlaceholder(t *testing.T) {
	ctx := context.Background()
	// verdicts is the guard's answer on the store path, then on the path
	// of a wake publisher staged on the stored manifest.
	verdicts := func(t *testing.T, b *ExecBackend, rt registry.Route) [2]error {
		t.Helper()
		var out [2]error
		out[0] = b.haMintGuard(ctx, rt)("CARLOS_ADMIN_TOKEN")
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		b.stageWakeFiles(rt, pub.Baseline())
		if _, ok := b.wakeFiles(rt.Host); !ok {
			t.Fatal("no wake publisher staged")
		}
		out[1] = b.haMintGuard(ctx, rt)("CARLOS_ADMIN_TOKEN")
		b.haWakes.takeFiles(rt.Host)
		return out
	}
	fence := func(t *testing.T, b *ExecBackend, rt registry.Route, gen int64) {
		t.Helper()
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := hostfiles.FenceManifest(ctx, b.FilesStore, b.filesPrefix(rt.Host), pub.Baseline(), gen); err != nil {
			t.Fatal(err)
		}
	}
	refuses := func(t *testing.T, v [2]error) {
		t.Helper()
		for i, err := range v {
			if !errors.Is(err, ErrInstanceKeyDeferred) {
				t.Fatalf("path %d: %v, want ErrInstanceKeyDeferred", i, err)
			}
		}
	}

	t.Run("fence placeholder mints, re-stamped too, then a lost env refuses", func(t *testing.T) {
		b, rt := haLaunchBackend(t, "shop.example.com")
		fence(t, b, rt, 3)
		if v := verdicts(t, b, rt); v[0] != nil || v[1] != nil {
			t.Fatalf("placeholder: %v", v)
		}
		fence(t, b, rt, 4) // a second take, before any publish
		if v := verdicts(t, b, rt); v[0] != nil || v[1] != nil {
			t.Fatalf("re-stamped placeholder: %v", v)
		}
		if err := b.launchForTest(rt); err != nil {
			t.Fatalf("first launch over the placeholder: %v", err)
		}
		if env := platformEnv(t, b, rt); !strings.Contains(env, "CARLOS_ADMIN_TOKEN=") || !strings.Contains(env, InstanceKeyVar+"=") {
			t.Fatalf("the minted pair was not published: %q", env)
		}
		writeEnv(t, b, rt, "") // the env is lost after the acknowledged publish
		if err := b.launchForTest(rt); !errors.Is(err, ErrInstanceKeyDeferred) || envFileHas(t, b, rt, "CARLOS_ADMIN_TOKEN") {
			t.Fatalf("launch after a lost env: %v", err)
		}
		fence(t, b, rt, 5)
		refuses(t, verdicts(t, b, rt))
	})

	t.Run("a real manifest, fenced, refuses", func(t *testing.T) {
		b, rt := haLaunchBackend(t, "shop.example.com")
		publishSealedEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t1\n"+InstanceKeyVar+"=k1\n")
		fence(t, b, rt, 6)
		refuses(t, verdicts(t, b, rt))
	})

	t.Run("seq above 0 with its platform emptied, fenced, refuses", func(t *testing.T) {
		b, rt := haLaunchBackend(t, "shop.example.com")
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		if err := pub.StagePlatform(ctx, "item", []byte("x")); err != nil {
			t.Fatal(err)
		}
		if _, err := pub.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := pub.StagePlatformDelete("item"); err != nil {
			t.Fatal(err)
		}
		if seq, err := pub.Commit(ctx); err != nil || seq == 0 {
			t.Fatalf("commit %d %v", seq, err)
		}
		if m, _, _ := hostfiles.Load(ctx, b.FilesStore, b.filesPrefix(rt.Host)); len(m.Platform) != 0 || len(m.Entries) != 0 || m.Seq == 0 {
			t.Fatalf("fixture: %+v", m)
		}
		fence(t, b, rt, 7)
		refuses(t, verdicts(t, b, rt))
	})

	t.Run("an origins-only manifest, fenced, refuses", func(t *testing.T) {
		b, rt := haLaunchBackend(t, "shop.example.com")
		pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		pub.SetOrigins([]string{b.filesPrefix(rt.Host)})
		if seq, err := pub.Commit(ctx); err != nil || seq != 0 {
			t.Fatalf("commit %d %v", seq, err)
		}
		fence(t, b, rt, 8)
		refuses(t, verdicts(t, b, rt))
	})

	// A stored body without a version, or with a null one, is not this
	// binary's manifest: it never reads as the placeholder (the guard
	// fills no default version in).
	for name, body := range map[string]string{
		"no version":   `{"lock_generation":9}`,
		"null version": `{"v":null,"seq":0,"entries":{},"platform":{},"lock_generation":9}`,
		"version 1":    `{"v":1,"seq":0,"entries":{},"platform":{},"lock_generation":9}`,
	} {
		t.Run("a stamp with "+name+" refuses", func(t *testing.T) {
			b, rt := haLaunchBackend(t, "shop.example.com")
			if _, err := b.FilesStore.Put(ctx, hostfiles.ManifestKey(b.filesPrefix(rt.Host)), []byte(body), ""); err != nil {
				t.Fatal(err)
			}
			if err := b.haMintGuard(ctx, rt)("CARLOS_ADMIN_TOKEN"); !errors.Is(err, ErrInstanceKeyDeferred) {
				t.Fatalf("store path: %v, want ErrInstanceKeyDeferred", err)
			}
		})
	}

	t.Run("a crafted stamp on a published seq refuses", func(t *testing.T) {
		b, rt := haLaunchBackend(t, "shop.example.com")
		if _, err := b.FilesStore.Put(ctx, hostfiles.ManifestKey(b.filesPrefix(rt.Host)), []byte(`{"v":2,"seq":12,"entries":{},"platform":{},"lock_generation":9}`), ""); err != nil {
			t.Fatal(err)
		}
		refuses(t, verdicts(t, b, rt))
	})
}
