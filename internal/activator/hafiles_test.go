package activator

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"os"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/registry"
)

// testEscrowKeys is a test box's keys: a fresh CARLOS_SECRETS_KEY, loaded
// as a box loads it (appconfig.LoadKeys, through appconfigtest).
func testEscrowKeys(t *testing.T) appconfig.Keys {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return appconfigtest.Keys(t, k, nil)
}

// sealerOf is the sealer b publishes and restores rt's secrets with.
func sealerOf(t *testing.T, b *ExecBackend, rt registry.Route) *hostfiles.ItemSealer {
	t.Helper()
	s, err := b.sealerFor(rt)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func loadManifest(t *testing.T, b *ExecBackend, rt registry.Route) hostfiles.Manifest {
	t.Helper()
	m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// prefixObjects is every object under rt's files prefix, by key.
func prefixObjects(t *testing.T, b *ExecBackend, rt registry.Route) map[string][]byte {
	t.Helper()
	ctx := context.Background()
	keys, err := b.FilesStore.List(ctx, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, k := range keys {
		body, _, err := b.FilesStore.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = body
	}
	return out
}

// liveEntries is the manifest's live file entries.
func liveEntries(m hostfiles.Manifest) []string {
	var out []string
	for p, e := range m.Entries {
		if !e.Deleted {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// seedRawManifest publishes the shape a box before 3a wrote: the env as
// the raw EnvItem and the trio as raw file entries.
func seedRawManifest(t *testing.T, b *ExecBackend, rt registry.Route, env string, files map[string]string) hostfiles.Manifest {
	t.Helper()
	ctx := context.Background()
	p, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := p.Stage(ctx, name, []byte(body), 0o600, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.StagePlatform(ctx, hostfiles.EnvItem, []byte(env)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return loadManifest(t, b, rt)
}

// The trio and the wake state publish within about a second, sealed: the
// env and the instance key as sealed platform items, no raw entry, and no
// object under the prefix holding a secret's bytes. The app's files wait
// for the snapshot interval.
func TestTrioPublishedWithinOneSecond(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.snapshotEvery = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	goTracked(func() { f.Run(ctx) })
	p := b.pathsFor(rt)
	const env = "CARLOS_ADMIN_TOKEN=tok-5f2e9c\nCARLOS_INSTANCE_KEY=k1\n"
	writeFiles(t, b, rt, map[string]string{"a.txt": "app", "instance.key": "key-8b41d7"})
	if err := os.WriteFile(p.envFile, []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m := loadManifest(t, b, rt)
		_, senv := m.Platform[hostfiles.SealedEnvItem]
		_, skey := m.Platform["instance.key.sealed"]
		_, wake := m.Platform[hostfiles.WakeItem]
		if senv && skey && wake {
			if _, ok := m.Entries["instance.key"]; ok {
				t.Fatal("the instance key was published as a raw entry")
			}
			if _, ok := m.Platform[hostfiles.EnvItem]; ok {
				t.Fatal("the env was published as the raw env item")
			}
			body, err := hostfiles.ReadSealed(context.Background(), b.FilesStore, b.filesPrefix(rt.Host), m, hostfiles.SealedEnvItem, nil, sealerOf(t, b, rt))
			if err != nil || string(body) != env {
				t.Fatalf("sealed env item %q, %v", body, err)
			}
			if _, ok := m.Entries["a.txt"]; ok {
				t.Fatal("an app file published on the trio's cadence")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the sealed trio and wake state were not published within the deadline: %+v", m)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for k, body := range prefixObjects(t, b, rt) {
		if bytes.Contains(body, []byte("tok-5f2e9c")) || bytes.Contains(body, []byte("key-8b41d7")) {
			t.Fatalf("object %s holds a secret's plaintext", k)
		}
	}

	// The snapshot cadence publishes the app's files.
	f2, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	f2.platformEvery, f2.snapshotEvery = time.Hour, 200*time.Millisecond
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	goTracked(func() { f2.Run(ctx2) })
	waitFor(t, "the snapshot of a.txt", func() bool { return loadManifest(t, b, rt).Entries["a.txt"].Object != "" })
}

// #477: the release's final publish carries the trio sealed, never raw.
// A directory at a trio name is not published either (the classifier
// judges by name).
func TestFinalNeverPublishesTheTrioRaw(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	writeFiles(t, b, rt, map[string]string{"a.txt": "app", "instance.key": "k1", "report.token": "r1"})
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	if _, complete, err := f.Final(context.Background()); err != nil || !complete {
		t.Fatalf("final: complete %v, %v", complete, err)
	}
	m := loadManifest(t, b, rt)
	if got := liveEntries(m); len(got) != 1 || got[0] != "a.txt" {
		t.Fatalf("live entries %v, want [a.txt]", got)
	}
	for _, item := range []string{"instance.key.sealed", "report.token.sealed"} {
		if _, ok := m.Platform[item]; !ok {
			t.Fatalf("%s not published", item)
		}
	}
}

// A publisher over a manifest an older box wrote drops the raw secrets in
// its first commit, in the manifest only: both old objects are still there.
func TestFirstSealedCommitDropsRawSecretsAndDeletesNothing(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	const env = "CARLOS_ADMIN_TOKEN=t1\n"
	old := seedRawManifest(t, b, rt, env, map[string]string{"instance.key": "k1"})
	writeEnv(t, b, rt, env)
	writeFiles(t, b, rt, map[string]string{"instance.key": "k1"})
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	m := loadManifest(t, b, rt)
	if _, ok := m.Platform[hostfiles.EnvItem]; ok {
		t.Fatal("the raw env item survived the first sealed commit")
	}
	if !m.Entries["instance.key"].Deleted {
		t.Fatalf("the raw instance key entry is %+v, want a tombstone", m.Entries["instance.key"])
	}
	for _, item := range []string{hostfiles.SealedEnvItem, "instance.key.sealed", hostfiles.CutoverItem} {
		if _, ok := m.Platform[item]; !ok {
			t.Fatalf("%s not in the first sealed commit", item)
		}
	}
	for _, key := range []string{old.Platform[hostfiles.EnvItem].Object, old.Entries["instance.key"].Object} {
		if _, _, err := b.FilesStore.Get(ctx, key); err != nil {
			t.Fatalf("old object %s: %v (3a deletes no object)", key, err)
		}
	}
}

// A snapshot that was not complete records no digest: the next one runs
// again even though no metadata changed, and publishes the file.
func TestIncompleteSnapshotRunsAgainOverAnUnchangedTree(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	writeFiles(t, b, rt, map[string]string{"a.txt": "app"})
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.platformEvery, f.snapshotEvery = time.Hour, 100*time.Millisecond
	var calls atomic.Int32
	prev := syncFilesAt
	setKnob(t, &syncFilesAt, func(ctx context.Context, p *hostfiles.Publisher, dir *os.File, skip func(string, bool) bool) (hostfiles.SyncStats, error) {
		if calls.Add(1) == 1 { // a transient read failure: nothing staged, the file reported unreadable
			return hostfiles.SyncStats{Unreadable: []string{"a.txt"}}, nil
		}
		return prev(ctx, p, dir, skip)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	goTracked(func() { f.Run(ctx) })
	waitFor(t, "a.txt published by a later snapshot", func() bool {
		m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
		return err == nil && m.Entries["a.txt"].Object != ""
	})
	if calls.Load() < 2 {
		t.Fatalf("%d syncs", calls.Load())
	}
}

// The platform cadence holds while an app snapshot runs: with a snapshot
// blocked mid-read, a changed env file still publishes within the second,
// and Run waits for the snapshot before it returns.
func TestPlatformPublishesDuringASnapshot(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	writeFiles(t, b, rt, map[string]string{"a.txt": "app"})
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.platformEvery, f.snapshotEvery = 100*time.Millisecond, 50*time.Millisecond
	blocked, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	prev := syncFilesAt
	setKnob(t, &syncFilesAt, func(ctx context.Context, p *hostfiles.Publisher, dir *os.File, skip func(string, bool) bool) (hostfiles.SyncStats, error) {
		if skip != nil && !skip("a.txt", false) { // the snapshot's read (the platform pass syncs no tree)
			once.Do(func() { close(blocked) })
			<-unblock
		}
		return prev(ctx, p, dir, skip)
	})
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	goTracked(func() { defer close(ran); f.Run(ctx) })
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("no snapshot started")
	}
	if err := os.WriteFile(b.pathsFor(rt).envFile, []byte("CARLOS_INSTANCE_KEY=k2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
		if err == nil {
			if _, ok := m.Platform[hostfiles.SealedEnvItem]; ok {
				body, err := hostfiles.ReadSealed(context.Background(), b.FilesStore, b.filesPrefix(rt.Host), m, hostfiles.SealedEnvItem, nil, sealerOf(t, b, rt))
				if err == nil && string(body) == "CARLOS_INSTANCE_KEY=k2\n" {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			close(unblock)
			t.Fatal("the env did not publish while a snapshot ran")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case <-ran:
		t.Fatal("Run returned with its snapshot still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(unblock)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return once its snapshot finished")
	}
}

// A kept wake continues from the manifest its release kept beside the
// record only when that is the revision the marker names: a file whose
// bytes are not (the tenant can write it), or none at all, is passed over,
// and the bucket's is read and compared instead.
func TestKeptFilesNeedTheMarkersManifest(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	p := b.pathsFor(rt)
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	publishManifest(t, b, rt, map[string]string{"a.txt": "1"}, "")
	pub, err := hostfiles.Open(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	base, gen := pub.Baseline(), pub.Gen()
	forged := base
	forged.Body = append([]byte(nil), base.Body...)
	forged.Body[len(forged.Body)-2] = ' '
	for name, kept := range map[string]hostfiles.Baseline{"forged": forged, "none": {}} {
		if err := writeFilesBaseline(p, kept); err != nil {
			t.Fatal(err)
		}
		got, ok, err := b.keptBaseline(context.Background(), rt, gen)
		if err != nil || !ok || !bytes.Equal(got.Body, base.Body) {
			t.Fatalf("%s: a kept manifest that is not the marker's: ok %v, err %v, body %q", name, ok, err, got.Body)
		}
	}
	if err := writeFilesBaseline(p, base); err != nil {
		t.Fatal(err)
	}
	kept, ok, err := b.keptBaseline(context.Background(), rt, gen)
	if err != nil || !ok {
		t.Fatalf("the marker's own manifest: ok %v, err %v", ok, err)
	}
	b.stageWakeFiles(rt, kept)
	if f, ok := b.wakeFiles(rt.Host); !ok || f.pub.Gen() != gen {
		t.Fatal("the marker's own manifest was not staged")
	}
}
