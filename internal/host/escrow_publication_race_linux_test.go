//go:build linux

package host

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type secretDuringWakeStore struct {
	release.Store
	t            *testing.T
	dir, wakeKey string
}

func (s *secretDuringWakeStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if s.wakeKey == "" && strings.Contains(key, "/objects/") {
		s.wakeKey = key
		for _, name := range []string{"instance.key", "report.token"} {
			if err := os.WriteFile(filepath.Join(s.dir, name), []byte("late-secret-"+name), 0o600); err != nil {
				s.t.Fatal(err)
			}
		}
	}
	return s.Store.Put(ctx, key, body, match)
}

func checkLateSecretsNotUploaded(t *testing.T, s *secretDuringWakeStore, prefix string) {
	t.Helper()
	m, found, err := hostfiles.Load(t.Context(), s, prefix)
	if err != nil || !found {
		t.Fatalf("manifest: %v %v", found, err)
	}
	if m.Platform[hostfiles.WakeItem].Object != s.wakeKey {
		t.Fatal("hook did not run during wake-state PUT")
	}
	for _, name := range []string{"instance.key", "report.token"} {
		if e := m.Entries[name]; e.Object != "" {
			t.Errorf("late %s uploaded raw: %+v", name, e)
		}
	}
	keys, err := s.Store.List(t.Context(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys {
		body, _, err := s.Store.Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("late-secret-")) {
			t.Errorf("raw secret in %s", key)
		}
	}
	if m.Entries["tenant.txt"].Object == "" {
		t.Fatal("ordinary file not uploaded")
	}
}

func TestClaimSeedClassifiesSecretsCreatedDuringWakePUT(t *testing.T) {
	f, private, _, in := filesSeedPrivateFixture(t)
	dir := filepath.Join(filepath.Dir(f.route.DBPath), filesHost)
	mkTree(t, dir, map[string]string{"tenant.txt": "ordinary"})
	store := &secretDuringWakeStore{Store: private.Files, t: t, dir: dir}
	private.Files = store
	if err := private.Establish(t.Context(), f.observed, in, &filesFixture{t: t}); err != nil {
		t.Fatal(err)
	}
	checkLateSecretsNotUploaded(t, store, movesFilesPrefix(f.observed.Claim.Holder.Location, "seed"))
}

func TestReleaseFlushClassifiesSecretsCreatedDuringWakePUT(t *testing.T) {
	const host = "shop.example"
	dir, envDir := t.TempDir(), t.TempDir()
	mkTree(t, dir, map[string]string{"tenant.txt": "ordinary"})
	store := &secretDuringWakeStore{Store: release.NewDirStore(t.TempDir()), t: t, dir: dir}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	flush := ReleaseFlushFiles{Data: store, Registry: reg, FilesDir: func(string) string { return dir }, EnvPath: func(string) string { return filepath.Join(envDir, host+".env") }}
	obs := hostclaim.Observed{Host: host, Claim: &hostclaim.Claim{Host: host, Holder: &hostclaim.Holder{Location: "instances/" + host + "/inc", Generation: "g6"}}}
	if _, err := flush.Flush(t.Context(), obs); err != nil {
		t.Fatal(err)
	}
	checkLateSecretsNotUploaded(t, store, "instances/"+host+"/inc/files/g-g6/")
}
