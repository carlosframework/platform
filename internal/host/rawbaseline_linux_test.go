//go:build linux

package host

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type baselinePUTStore struct {
	release.Store
	puts int
}

func (s *baselinePUTStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, match)
}

func baselineLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })
	return &out
}

func TestEstablishRefusesRawSecretBaselineBeforeAnyPUT(t *testing.T) {
	for _, name := range []string{"instance.key", "report.token", hostfiles.EnvItem, "tenant.txt"} {
		t.Run(name, func(t *testing.T) {
			x := newFilesFixture(t)
			x.publish("g1", func(p *hostfiles.Publisher) {
				var err error
				if name == hostfiles.EnvItem {
					err = p.StagePlatform(t.Context(), name, []byte("historical"))
				} else {
					err = p.Stage(t.Context(), name, []byte("historical"), 0600, false)
				}
				if err != nil {
					t.Fatal(err)
				}
			})
			prefix := movesFilesPrefix(filesLoc, "g1")
			before, _, err := x.files.Get(t.Context(), hostfiles.ManifestKey(prefix))
			if err != nil {
				t.Fatal(err)
			}
			o := x.observe(servingObserved("g2", "g1:uk:@root:uk", "g2:uk:g1:uk"), "g1", "g2")
			store := &baselinePUTStore{Store: x.files}
			x.f.Files = store
			out := baselineLog(t)
			err = x.f.Establish(t.Context(), o, launchInputs("g2"), x)
			if name == "tenant.txt" {
				if err != nil || store.puts == 0 {
					t.Fatalf("clean baseline: puts=%d err=%v", store.puts, err)
				}
				return
			}
			if !errors.Is(err, pubclass.ErrSecretPath) {
				t.Errorf("raw baseline admitted: %v", err)
			}
			if store.puts != 0 {
				t.Errorf("refusal made %d PUTs", store.puts)
			}
			if !strings.Contains(out.String(), name) {
				t.Errorf("no operator log for %s: %s", name, out)
			}
			after, _, err := x.files.Get(t.Context(), hostfiles.ManifestKey(prefix))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("historical manifest changed: %v", err)
			}
			if _, found := x.manifest("g2"); found {
				t.Error("refusal committed a successor")
			}
		})
	}
}

func TestReleaseFlushRefusesRawSecretBaselineBeforeAnyPUT(t *testing.T) {
	for _, name := range []string{"report.token", "instance.key", hostfiles.EnvItem, "tenant.txt"} {
		t.Run(name, func(t *testing.T) {
			const host = "shop.example"
			store := &baselinePUTStore{Store: release.NewDirStore(t.TempDir())}
			const prefix = "instances/shop.example/inc/files/g-g6/"
			p, err := hostfiles.Open(t.Context(), store, prefix)
			if err != nil {
				t.Fatal(err)
			}
			if name == hostfiles.EnvItem {
				err = p.StagePlatform(t.Context(), name, []byte("historical"))
			} else {
				err = p.Stage(t.Context(), name, []byte("historical"), 0600, false)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			before, _, err := store.Get(t.Context(), hostfiles.ManifestKey(prefix))
			if err != nil {
				t.Fatal(err)
			}
			store.puts = 0
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			if err = reg.Upsert(registry.Route{Host: host, Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Hibernate: true}); err != nil {
				t.Fatal(err)
			}
			dir, envDir := t.TempDir(), t.TempDir()
			mkTree(t, dir, map[string]string{"tenant.txt": "current"})
			flush := ReleaseFlushFiles{Data: store, Registry: reg, FilesDir: func(string) string { return dir }, EnvPath: func(string) string { return filepath.Join(envDir, host+".env") }}
			obs := hostclaim.Observed{Host: host, Claim: &hostclaim.Claim{Host: host, Holder: &hostclaim.Holder{Location: "instances/" + host + "/inc", Generation: "g6"}}}
			out := baselineLog(t)
			_, err = flush.Flush(t.Context(), obs)
			if name == "tenant.txt" {
				if err != nil || store.puts == 0 {
					t.Fatalf("clean baseline: puts=%d err=%v", store.puts, err)
				}
				return
			}
			if !errors.Is(err, pubclass.ErrSecretPath) {
				t.Errorf("raw baseline admitted: %v", err)
			}
			if store.puts != 0 {
				t.Errorf("refusal made %d PUTs", store.puts)
			}
			if !strings.Contains(out.String(), name) {
				t.Errorf("no operator log for %s: %s", name, out)
			}
			after, _, err := store.Get(t.Context(), hostfiles.ManifestKey(prefix))
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("historical manifest changed: %v", err)
			}
		})
	}
}

func TestPreparedEstablishRefusesRawSecretBaselineBeforeAnyPUT(t *testing.T) {
	for _, name := range []string{"instance.key", "report.token", hostfiles.EnvItem} {
		t.Run(name, func(t *testing.T) {
			x, pm, obs, in := preparedFixture(t, name)
			store := &baselinePUTStore{Store: x.files}
			x.f.Files = store
			out := baselineLog(t)
			err := x.f.Establish(t.Context(), obs, in, x)
			if !errors.Is(err, pubclass.ErrSecretPath) {
				t.Errorf("raw prepared baseline admitted: %v", err)
			}
			if store.puts != 0 {
				t.Errorf("refusal made %d PUTs", store.puts)
			}
			if !strings.Contains(out.String(), name) {
				t.Errorf("no operator log for %s: %s", name, out)
			}
			if x.bucket.LatestID("data", pm.Key) != pm.Version {
				t.Error("historical prepared manifest replaced")
			}
		})
	}
}
