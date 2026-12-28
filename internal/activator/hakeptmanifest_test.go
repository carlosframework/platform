package activator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/release"
)

// #2179: a wake keeps the local files only beside the manifest its release
// marker names. Here the copy the release kept is gone and the bucket holds
// another valid revision, so the local tree is not what that manifest
// describes: the wake restores, in both layouts.
func TestAWakeKeepsNoFilesTheMarkersManifestDoesNotDescribe(t *testing.T) {
	for _, gens := range []bool{true, false} {
		name := "root layout"
		if gens {
			name = "generations"
		}
		t.Run(name, func(t *testing.T) {
			if gens {
				generationsBox(t, "on")
			}
			s, e := haServiceEntry(t, "shop.example.com")
			writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "old"})
			s.stopForTest(e)
			if err := os.Remove(filesBaselinePath(s.b.pathsFor(s.rt))); err != nil {
				t.Fatal(err)
			}
			publishManifest(t, s.b, s.rt, map[string]string{"a.txt": "new"}, "")

			e, err := s.wakeForTest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer s.stopForTest(e)
			got, err := os.ReadFile(filepath.Join(filesDirOf(s.b, s.rt), "a.txt"))
			if err != nil || string(got) != "new" {
				t.Fatalf("a.txt = %q, %v; want the bucket's revision restored", got, err)
			}
		})
	}
}

// With the kept copy gone but the bucket still at the marker's revision, the
// wake keeps the local files: one more read, no restore.
func TestAWakeKeepsItsFilesWhenTheBucketHoldsTheMarkersManifest(t *testing.T) {
	for _, gens := range []bool{true, false} {
		name := "root layout"
		if gens {
			name = "generations"
		}
		t.Run(name, func(t *testing.T) {
			if gens {
				generationsBox(t, "on")
			}
			s, e := haServiceEntry(t, "shop.example.com")
			writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "kept"})
			s.stopForTest(e)
			if err := os.Remove(filesBaselinePath(s.b.pathsFor(s.rt))); err != nil {
				t.Fatal(err)
			}
			logs := captureLogLines(t)
			e, err := s.wakeForTest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer s.stopForTest(e)
			if n := logs.matching("shop.example.com: kept local"); n != 1 {
				t.Fatalf("%d \"kept local\" lines, want 1 (reason %q would mean a restore)", n, hafresh.KeepFilesGen)
			}
		})
	}
}

// replacingStore runs replace once, after the first read of the files
// manifest: a write of the last holder's that arrives late.
type replacingStore struct {
	release.Store
	once    sync.Once
	replace func()
}

func (s *replacingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.Store.Get(ctx, key)
	if strings.HasSuffix(key, "/manifest.json") {
		s.once.Do(s.replace)
	}
	return body, etag, err
}

// The manifest the keep was decided on is the one the wake publishes from.
// One that replaces it afterwards is not read as if it described the local
// files: the wake's next commit meets it and is refused.
func TestAKeptWakePublishesFromTheManifestItCompared(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	writeFiles(t, s.b, s.rt, map[string]string{"a.txt": "kept"})
	s.stopForTest(e)
	if err := os.Remove(filesBaselinePath(s.b.pathsFor(s.rt))); err != nil {
		t.Fatal(err)
	}
	real := s.b.FilesStore
	before, err := hostfiles.Open(context.Background(), real, s.b.filesPrefix(s.rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	s.b.FilesStore = &replacingStore{Store: real, replace: func() {
		p, err := hostfiles.Open(context.Background(), real, s.b.filesPrefix(s.rt.Host))
		if err == nil {
			err = p.Stage(context.Background(), "a.txt", []byte("late"), 0o644, false)
		}
		if err == nil {
			_, err = p.Commit(context.Background())
		}
		if err != nil {
			t.Error(err)
		}
	}}
	e, err = s.wakeForTest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.stopForTest(e)
	if got := e.files.pub.Gen(); got != before.Gen() {
		t.Fatalf("the wake publishes from revision %s, kept the files of %s", got, before.Gen())
	}
}
