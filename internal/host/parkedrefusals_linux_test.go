//go:build linux

package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Durability 3a, Task 5: the parked publishers (moves' prepared manifest,
// a claim's establishment, its release flush and its files seed) refuse
// any path the classifier puts in a secret class before their first
// write, each through its production entry point, each witnessed by a
// store that counts the writes.

// putCounter is a release.Store that counts every write.
type putCounter struct {
	release.Store
	puts atomic.Int64
}

func (s *putCounter) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.puts.Add(1)
	return s.Store.Put(ctx, key, body, ifMatch)
}

// A moves install's prepared manifest (CARLOS_MOVES_PHASE1): an install
// that placed an env file, and a tree holding the instance key or the
// report token at its root, refuse before any object is written. A tree
// whose only secret-like names are the app's own, deeper down, builds,
// and carries no env item.
func TestPreparedManifestRefusesSecretsBeforeAnyWrite(t *testing.T) {
	t.Setenv("CARLOS_MOVES_PHASE1", "1")
	ctx := context.Background()
	x := newFilesFixture(t)
	dir := filepath.Join(x.dir, filesHost)
	wake := hostfiles.WakeState{V: 1, Host: filesHost, Timers: []hostfiles.WakeTimer{}}
	written := func() int {
		vs, err := x.bucket.ListVersions(ctx, "data", strings.TrimSuffix(filesLoc, "/")+"/files/")
		if err != nil {
			t.Fatal(err)
		}
		return len(vs)
	}
	mkTree(t, dir, map[string]string{"a.txt": "A", "sub/instance.key": "the app's own"})

	// The install placed an env file.
	x.writeEnv("CARLOS_INSTANCE_KEY=k1\n")
	if _, err := x.f.BuildPrepared(ctx, filesLoc, "g1", "g1", 7, dir, x.envPath(), true, wake); !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("an env file the install placed: %v, want ErrSecretPath", err)
	}
	if err := os.Remove(x.envPath()); err != nil {
		t.Fatal(err)
	}
	// The trio at the files directory's root.
	for _, name := range []string{"instance.key", "report.token"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := x.f.BuildPrepared(ctx, filesLoc, "g1", "g1", 7, dir, x.envPath(), false, wake)
		if !errors.Is(err, pubclass.ErrSecretPath) || !strings.Contains(err.Error(), filesHost+"/"+name) {
			t.Fatalf("a tree holding %s: %v, want ErrSecretPath naming it", name, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if n := written(); n != 0 {
		t.Fatalf("%d object(s) written by refused builds", n)
	}

	// Clean: it builds, with the app's own files and no env item.
	if _, err := x.f.BuildPrepared(ctx, filesLoc, "g1", "g1", 7, dir, x.envPath(), false, wake); err != nil {
		t.Fatal(err)
	}
	m, found := x.manifest("g1")
	if !found || m.Entries["a.txt"].Object == "" || m.Entries["sub/instance.key"].Object == "" {
		t.Fatalf("the clean build: %+v %v", m, found)
	}
	if _, has := m.Platform[hostfiles.EnvItem]; has {
		t.Fatal("a prepared manifest carries the env item")
	}
}

// A claim's establishment (host claims): a present env file refuses
// before any bucket write, and leaves the adoption record alone. With no
// env file it establishes. A clean baseline lets that check stand alone.
func TestEstablishRefusesAPresentEnvBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	x := newFilesFixture(t)
	x.publish("g1", func(p *hostfiles.Publisher) {
		if err := p.StagePlatform(ctx, instancekey.AdoptionItem, []byte(`{"v":2}`)); err != nil {
			t.Fatal(err)
		}
	})
	o := x.observe(servingObserved("g2", "g1:uk:@root:uk", "g2:uk:g1:uk"), "g1", "g2")
	counted := &putCounter{Store: x.files}
	x.f.Files = counted
	x.writeEnv("K=new\nCARLOS_INSTANCE_KEY=abc\n")
	adoption := filepath.Join(x.dir, filesHost+instancekey.AdoptionSuffix)
	if err := os.WriteFile(adoption, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := x.f.Establish(ctx, o, launchInputs("g2"), x); !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("a present env file: %v, want ErrSecretPath", err)
	}
	if n := counted.puts.Load(); n != 0 {
		t.Fatalf("%d write(s) before the refusal", n)
	}
	if _, found := x.manifest("g2"); found {
		t.Fatal("the refused establishment wrote a manifest")
	}
	if _, err := os.Stat(adoption); err != nil {
		t.Fatal("the refused establishment removed the adoption record")
	}

	// No env file: it establishes, carrying no env item forward.
	if err := os.Remove(x.envPath()); err != nil {
		t.Fatal(err)
	}
	if err := x.f.Establish(ctx, o, launchInputs("g2"), x); err != nil {
		t.Fatal(err)
	}
	m, found := x.manifest("g2")
	if !found {
		t.Fatal("no manifest under g2")
	}
	if _, has := m.Platform[hostfiles.EnvItem]; has {
		t.Fatal("the baseline's raw env item was carried into the new generation")
	}
	if _, has := m.Platform[instancekey.AdoptionItem]; has {
		t.Fatal("the adoption item was carried into the new generation")
	}
}

// A claim's release flush: a present env file, and a files directory
// holding the instance key at its root, refuse before any write. With
// neither it flushes, with no env item.
func TestReleaseFlushRefusesSecretsBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	const host = "shop.example"
	data := &putCounter{Store: release.NewDirStore(t.TempDir())}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	dir, envPath := filepath.Join(base, host), filepath.Join(base, host+".env")
	mkTree(t, dir, map[string]string{"a.txt": "A"})
	f := ReleaseFlushFiles{Data: data, Registry: reg, FilesDir: func(string) string { return dir }, EnvPath: func(string) string { return envPath }}
	obs := hostclaim.Observed{Host: host, Claim: &hostclaim.Claim{Host: host, Holder: &hostclaim.Holder{Location: "instances/" + host + "/inc", Incarnation: "inc-1", Session: 6, Generation: "g6"}}}
	prefix := "instances/" + host + "/inc/files/g-g6/"

	if err := os.WriteFile(envPath, []byte("CARLOS_INSTANCE_KEY=k1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Flush(ctx, obs); !errors.Is(err, pubclass.ErrSecretPath) {
		t.Fatalf("a present env file: %v, want ErrSecretPath", err)
	}
	if err := os.Remove(envPath); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "instance.key")
	if err := os.WriteFile(key, []byte("k1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Flush(ctx, obs); !errors.Is(err, pubclass.ErrSecretPath) || !strings.Contains(err.Error(), host+"/instance.key") {
		t.Fatalf("a files directory holding instance.key: %v, want ErrSecretPath naming it", err)
	}
	if n := data.puts.Load(); n != 0 {
		t.Fatalf("%d write(s) before the refusals", n)
	}
	if _, ok, err := hostfiles.Load(ctx, data, prefix); ok || err != nil {
		t.Fatalf("a refused flush committed a manifest: %v %v", ok, err)
	}

	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Flush(ctx, obs); err != nil {
		t.Fatal(err)
	}
	m, ok, err := hostfiles.Load(ctx, data, prefix)
	if err != nil || !ok || m.Entries["a.txt"].Object == "" {
		t.Fatalf("the clean flush: %+v %v %v", m, ok, err)
	}
	if _, has := m.Platform[hostfiles.EnvItem]; has {
		t.Fatal("the flush carries an env item")
	}
}

// A claim's files seed, through the private provider's establishment: a
// files directory holding the instance key at its root refuses the seed
// before any write.
func TestClaimFilesSeedRefusesSecretsBeforeAnyWrite(t *testing.T) {
	f, private, _, in := filesSeedPrivateFixture(t)
	instDir := filepath.Dir(f.route.DBPath) // the fixture places no env file
	if err := os.WriteFile(filepath.Join(instDir, filesHost, "instance.key"), []byte("k1"), 0o600); err != nil {
		t.Fatal(err)
	}
	counted := &putCounter{Store: private.Files}
	private.Files = counted
	err := private.Establish(t.Context(), f.observed, in, &filesFixture{t: t})
	if !errors.Is(err, pubclass.ErrSecretPath) || !strings.Contains(err.Error(), filesHost+"/instance.key") {
		t.Fatalf("a seed over a tree holding instance.key: %v, want ErrSecretPath naming it", err)
	}
	if n := counted.puts.Load(); n != 0 {
		t.Fatalf("%d write(s) before the refusal", n)
	}
	prefix := movesFilesPrefix(f.observed.Claim.Holder.Location, "seed")
	if _, found, err := hostfiles.Load(t.Context(), counted, prefix); found || err != nil {
		t.Fatalf("a refused seed committed a manifest: %v %v", found, err)
	}
}

// mkTree writes files (rel -> body) beneath dir, making parents.
func mkTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
