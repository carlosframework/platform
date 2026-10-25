package edgesfile

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// getFailStore fails GET of one key and nothing else: a transient bucket
// error on one box's edges file.
type getFailStore struct {
	release.Store
	key string
}

func (g getFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == g.key {
		return nil, "", errors.New("synthetic read failure")
	}
	return g.Store.Get(ctx, key)
}

// Two boxes are live; the second one's edges file is the one that goes wrong.
// DeploymentRoutes (best-effort, other callers) keeps returning the partial
// map. DeploymentRoutesComplete says it is partial, because the skipped file
// may be the one that names the conflicting route. Real fold, real
// status.WriteBox snapshots, real parser: no stand-in for the code under test.
func TestDeploymentRoutesCompleteSaysSoWhenALiveBoxFileIsUnusable(t *testing.T) {
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	setup := func(t *testing.T) release.Store {
		s := foldTestStore(t)
		putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.example.com":{"role":"home"}}}`)
		putEdgesFile(t, s, "bert", `{"v":1,"box":"bert","eip":"2.2.2.2","hosts":{"api.example.com":{"role":"home"}}}`)
		putFreshBox(t, s, "annie", now)
		putFreshBox(t, s, "bert", now)
		return s
	}

	t.Run("control: both files fine", func(t *testing.T) {
		got, complete := DeploymentRoutesComplete(context.Background(), setup(t), now)
		if !complete || !got["shop.example.com"] || !got["api.example.com"] {
			t.Fatalf("routes=%v complete=%v, want both routes and complete", got, complete)
		}
	})

	cases := []struct {
		name string
		make func(t *testing.T) release.Store
	}{
		{"unreadable file", func(t *testing.T) release.Store {
			return getFailStore{setup(t), Key("bert")}
		}},
		{"malformed file", func(t *testing.T) release.Store {
			s := setup(t)
			if err := s.Delete(context.Background(), Key("bert")); err != nil {
				t.Fatal(err)
			}
			putEdgesFile(t, s, "bert", `{not json`)
			return s
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := c.make(t)
			got, complete := DeploymentRoutesComplete(context.Background(), s, now)
			if complete {
				t.Fatalf("routes=%v: a partial read was reported complete", got)
			}
			if !got["shop.example.com"] || got["api.example.com"] {
				t.Fatalf("routes=%v, want the readable box's route only", got)
			}
			// The existing function is unchanged for its other callers: the
			// same partial, non-nil map.
			if old := DeploymentRoutes(context.Background(), s, now); !old["shop.example.com"] || len(old) != 1 {
				t.Fatalf("DeploymentRoutes = %v, want the unchanged best-effort map", old)
			}
		})
	}
}

// A retired box's unusable file is not evidence of anything, so it does not
// make the read partial: the fold would have thrown that file away unread.
func TestDeploymentRoutesCompleteIgnoresAnUnusableFileOfARetiredBox(t *testing.T) {
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	s := foldTestStore(t)
	putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.example.com":{"role":"home"}}}`)
	putEdgesFile(t, s, "retired", `{not json`)
	putFreshBox(t, s, "annie", now)
	putFreshBox(t, s, "retired", now.Add(-72*time.Hour))
	got, complete := DeploymentRoutesComplete(context.Background(), s, now)
	if !complete || !got["shop.example.com"] {
		t.Fatalf("routes=%v complete=%v, want complete", got, complete)
	}
}

// Nothing readable at all is incomplete too (and nil), as before.
func TestDeploymentRoutesCompleteIsFalseWhenNothingCanBeRead(t *testing.T) {
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	for name, s := range map[string]release.Store{"nil store": nil, "broken store": brokenStore{}} {
		got, complete := DeploymentRoutesComplete(context.Background(), s, now)
		if got != nil || complete {
			t.Errorf("%s: routes=%v complete=%v, want nil and false", name, got, complete)
		}
	}
}

// A box-status snapshot that cannot be read, or reads as garbage, is a box
// whose liveness is UNKNOWN: its edges file is dropped as unproven, so the
// one route it names (the possible conflict) is missing from the set. The
// answer must say it is partial (edge asset cache design §4.2), while
// DeploymentRoutes keeps its best-effort map for its other callers. Real
// fold, real status.WriteBox snapshots, real parser.
func TestDeploymentRoutesCompleteSaysSoWhenAStatusSnapshotIsUnusable(t *testing.T) {
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	setup := func(t *testing.T) release.Store {
		s := foldTestStore(t)
		putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{"shop.example.com":{"role":"home"}}}`)
		putEdgesFile(t, s, "bert", `{"v":1,"box":"bert","eip":"2.2.2.2","hosts":{"api.example.com":{"role":"home"}}}`)
		putFreshBox(t, s, "annie", now)
		putFreshBox(t, s, "bert", now)
		return s
	}
	const bertStatus = "status/boxes/bert.json"
	cases := []struct {
		name string
		make func(t *testing.T) release.Store
	}{
		{"failed status read", func(t *testing.T) release.Store {
			return getFailStore{setup(t), bertStatus}
		}},
		{"corrupt status snapshot", func(t *testing.T) release.Store {
			s := setup(t)
			if err := s.Delete(context.Background(), bertStatus); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Put(context.Background(), bertStatus, []byte(`{not json`), ""); err != nil {
				t.Fatal(err)
			}
			return s
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := c.make(t)
			got, complete := DeploymentRoutesComplete(context.Background(), s, now)
			if complete {
				t.Fatalf("routes=%v: a set missing an unreadable box's routes was reported complete", got)
			}
			if !got["shop.example.com"] || got["api.example.com"] {
				t.Fatalf("routes=%v, want the readable box's route only", got)
			}
			if old := DeploymentRoutes(context.Background(), s, now); !old["shop.example.com"] || len(old) != 1 {
				t.Fatalf("DeploymentRoutes = %v, want the unchanged best-effort map", old)
			}
		})
	}
}
