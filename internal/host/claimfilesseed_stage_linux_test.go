//go:build linux

package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func filesSeedPrivateFixture(t *testing.T) (*filesSeedFixture, *movesFiles, *filesSeedOperation, ClaimLaunchInputs) {
	f := newFilesSeedFixture(t)
	selected, err := f.inspect()
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(f.route); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetNextDue(filesHost, 777); err != nil {
		t.Fatal(err)
	}
	f.actor.Cloud.Region = "eu-west-1"
	source := &movesFilesSource{DataDir: f.files.DataDir, Routes: testClaimRoutes{rows: map[string]registry.Route{filesHost: f.route}}, newFiles: func(context.Context, string, string) (release.Store, error) { return f.files.Files, nil }}
	private, op, err := newFilesSeedProvider(t.Context(), source, f.claims, f.data, f.actor, reg, selected)
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(t.Name(), "/origins-off") {
		t.Setenv("CARLOS_HOST_CLAIM_ORIGINS", "")
	}
	f.admit("seed")
	if err := op.admitted(t.Context(), f.observed); err != nil {
		t.Fatal(err)
	}
	in := ClaimLaunchInputs{Identity: hostwrite.Identity{Config: "config", Release: "release"}, DBPath: f.route.DBPath, Admission: hostclaim.Admission{Box: f.actor.Box, Region: f.actor.Region, Mode: "cold", NewGeneration: "seed"}}
	return f, private, op, in
}

func TestFilesSeedMaterializeUsesRealAdmittedPrefix(t *testing.T) {
	f, private, op, in := filesSeedPrivateFixture(t)
	path := filepath.Join(filepath.Dir(f.route.DBPath), filesHost, "tenant.txt")
	if err := os.WriteFile(path, []byte("tenant bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	owners := plan9D5Fixture(t).owners
	owners.Sources.Files = private
	work := &filesFixture{t: t}
	if err := owners.Materialize(t.Context(), f.observed, in, work); err != nil {
		t.Fatal(err)
	}
	prefix := movesFilesPrefix(f.observed.Claim.Holder.Location, "seed")
	m, found, err := hostfiles.Load(t.Context(), f.files.Files, prefix)
	if err != nil || !found || m.Entries["tenant.txt"].Object == "" || len(m.Origins) != 1 || m.Origins[0] != prefix || op.stats.Published != 1 {
		t.Fatal(m, err, op.stats)
	}
	ws, found, err := hostfiles.LoadWake(t.Context(), f.files.Files, prefix, m, m.Origins)
	if err != nil || !found || ws.NextDue != 777 {
		t.Fatal(ws, err)
	}
	env, err := hostfiles.ReadPlatform(t.Context(), f.files.Files, prefix, m, hostfiles.EnvItem, m.Origins)
	if err != nil || string(env) != "KEY=value\n" {
		t.Fatal(string(env), err)
	}
	version := f.data.LatestID("data", prefix+"manifest.json")
	if err := private.Establish(t.Context(), f.observed, in, work); !errors.Is(err, hostfiles.ErrManifestExists) {
		t.Fatal("armed replay", err)
	}
	if f.data.LatestID("data", prefix+"manifest.json") != version || f.files.Seed != nil {
		t.Fatal("replay or ordinary provider changed")
	}
	// An ordinary successor carries the committed manifest without a seed hook.
	f.admit("next")
	in.Admission.NewGeneration = "next"
	if err := f.files.Establish(t.Context(), f.observed, in, work); err != nil {
		t.Fatal("ordinary successor", err)
	}
	if f.files.Seed != nil {
		t.Fatal("seed escaped into ordinary provider")
	}
}

type filesSeedReadCounter struct {
	lease.VersionedStore
	reads int
}

func (s *filesSeedReadCounter) OpenVersion(ctx context.Context, bucket, key, version string) (io.ReadCloser, error) {
	if strings.Contains(key, "/objects/") {
		s.reads++
	}
	return s.VersionedStore.OpenVersion(ctx, bucket, key, version)
}

type filesSeedConflictStore struct {
	release.Store
	data     *leasetest.VersionedBucket
	poison   bool
	injected bool
}

func (s *filesSeedConflictStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	if !s.injected && strings.Contains(key, "/objects/") {
		s.injected = true
		actual := body
		if s.poison {
			actual = []byte("poisoned bytes")
		}
		s.data.Put("data", key, actual)
	}
	return s.Store.Put(ctx, key, body, etag)
}
func TestFilesSeedCreateConflictChecksBytesBeforeCommit(t *testing.T) {
	for _, kind := range []string{"created", "same", "poisoned"} {
		t.Run(kind, func(t *testing.T) {
			f, private, _, in := filesSeedPrivateFixture(t)
			counter := &filesSeedReadCounter{VersionedStore: f.data}
			private.Data = counter
			if kind != "created" {
				private.Files = &filesSeedConflictStore{Store: private.Files, data: f.data, poison: kind == "poisoned"}
			}
			err := private.Establish(t.Context(), f.observed, in, &filesFixture{t: t})
			prefix := movesFilesPrefix(f.observed.Claim.Holder.Location, "seed")
			if kind == "poisoned" {
				if !errors.Is(err, hostfiles.ErrSuperseded) || f.data.LatestID("data", prefix+"manifest.json") != "" {
					t.Fatal("poison committed", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			want := 1
			if kind == "created" {
				want = 0
			}
			if counter.reads != want {
				t.Fatal("object read count", counter.reads, want)
			}
		})
	}
}

func TestFilesSeedRefusesMissingOriginAndWrongTuple(t *testing.T) {
	for _, fault := range []string{"generation", "empty", "prepared", "source-gone", "origins-off"} {
		t.Run(fault, func(t *testing.T) {
			f, private, _, in := filesSeedPrivateFixture(t)
			switch fault {
			case "generation":
				in.Admission.NewGeneration = "foreign"
			case "empty":
				in.Empty = true
			case "prepared":
				in.Prepared = true
			case "source-gone":
				if err := os.Remove(filepath.Join(filepath.Dir(f.route.DBPath), filesHost)); err != nil {
					t.Fatal(err)
				}
			case "origins-off":
				if f.observed.Claim.Origins != nil {
					t.Fatal("fixture recorded origins")
				}

			}
			if err := private.Establish(t.Context(), f.observed, in, &filesFixture{t: t}); err == nil {
				t.Fatal("accepted", fault)
			}
			if f.data.LatestID("data", movesFilesPrefix(f.observed.Claim.Holder.Location, in.Admission.NewGeneration)+"manifest.json") != "" {
				t.Fatal("refusal committed")
			}
		})
	}
}
