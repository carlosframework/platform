package edgesfile

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The fold can only WIDEN: a box the deployment can see adds its EIP, and the
// operator's env list is always included. That is the safe direction —
// nothing here deletes, and a short fold must degrade to today's behaviour
// (env only), never below it.
func TestEdgeIPsUnionsTheFoldWithTheEnvList(t *testing.T) {
	s := foldTestStore(t)
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{}}`)
	putEdgesFile(t, s, "betty", `{"v":1,"box":"betty","eip":"2.2.2.2","hosts":{}}`)
	putFreshBox(t, s, "annie", now)
	putFreshBox(t, s, "betty", now)

	got := EdgeIPs(context.Background(), s, []string{"9.9.9.9"}, now)
	slices.Sort(got)
	want := []string{"1.1.1.1", "2.2.2.2", "9.9.9.9"}
	if !slices.Equal(got, want) {
		t.Fatalf("EdgeIPs = %v, want %v", got, want)
	}
}

// A box whose STATUS SNAPSHOT has gone stale drops out — that is what keeps a
// retired box's lingering edges file from holding a dead customer domain at
// "pointing" forever (a lying green). Generation is NOT the signal: an
// unchanged file is never republished, so a healthy box's Generation is
// arbitrarily old.
func TestEdgeIPsDropsABoxWhoseSnapshotIsStale(t *testing.T) {
	s := foldTestStore(t)
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"1.1.1.1","hosts":{}}`)
	putEdgesFile(t, s, "retired", `{"v":1,"box":"retired","eip":"3.3.3.3","hosts":{}}`)
	putFreshBox(t, s, "annie", now)
	putFreshBox(t, s, "retired", now.Add(-72*time.Hour))

	got := EdgeIPs(context.Background(), s, nil, now)
	if slices.Contains(got, "3.3.3.3") {
		t.Fatalf("EdgeIPs = %v, want the retired box's EIP dropped", got)
	}
	if !slices.Contains(got, "1.1.1.1") {
		t.Fatalf("EdgeIPs = %v, want the live box kept", got)
	}
}

// An edges file with no matching status snapshot at all is not evidence of
// liveness. Same treatment as a stale one.
func TestEdgeIPsDropsABoxWithNoSnapshot(t *testing.T) {
	s := foldTestStore(t)
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	putEdgesFile(t, s, "ghost", `{"v":1,"box":"ghost","eip":"4.4.4.4","hosts":{}}`)
	if got := EdgeIPs(context.Background(), s, []string{"9.9.9.9"}, now); !slices.Equal(got, []string{"9.9.9.9"}) {
		t.Fatalf("EdgeIPs = %v, want env only", got)
	}
}

// A store that cannot be listed degrades to the env list — never to empty. An
// empty edge set would stamp every custom domain "elsewhere" at once.
func TestEdgeIPsFallsBackToEnvWhenTheStoreFails(t *testing.T) {
	s := brokenStore{}
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	if got := EdgeIPs(context.Background(), s, []string{"9.9.9.9"}, now); !slices.Equal(got, []string{"9.9.9.9"}) {
		t.Fatalf("EdgeIPs = %v, want the env list on a store failure", got)
	}
}

// The fixtures above call now "fresh" and now-72h "stale" in their own
// words; this asserts the RULE agrees, so a change to status.SnapshotPeriod
// or to BoxStale's factor turns this test red rather than quietly turning
// the two tests above into assertions about nothing.
func TestFoldFixtureAgreesWithTheStalenessRule(t *testing.T) {
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	if status.BoxStale(status.Box{GeneratedAt: now}, now, status.SnapshotPeriod) {
		t.Error("a snapshot written this instant must read as fresh")
	}
	if !status.BoxStale(status.Box{GeneratedAt: now.Add(-72 * time.Hour)}, now, status.SnapshotPeriod) {
		t.Error("a snapshot 72h old must read as stale — the retired-box fixture depends on it")
	}
}

// A box publishing no EIP at all (readPublicIP never answered) contributes
// nothing rather than an empty string, which would match no resolution and
// only pollute the guidance strings the console builds from the same set.
func TestEdgeIPsSkipsABoxWithNoAddress(t *testing.T) {
	s := foldTestStore(t)
	now := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	putEdgesFile(t, s, "annie", `{"v":1,"box":"annie","eip":"","hosts":{}}`)
	putFreshBox(t, s, "annie", now)
	if got := EdgeIPs(context.Background(), s, nil, now); len(got) != 0 {
		t.Fatalf("EdgeIPs = %v, want nothing — a blank EIP is not an address", got)
	}
}

// ---- fixtures ---------------------------------------------------------------

// foldTestStore is a real DirStore over a temp dir: the fold reads through
// release.Store and status.LoadBoxes, and a hand-rolled fake would have to
// re-implement both prefixes' listing semantics to say anything true.
func foldTestStore(t *testing.T) release.Store {
	t.Helper()
	return release.NewDirStore(t.TempDir())
}

func putEdgesFile(t *testing.T, s release.Store, box, body string) {
	t.Helper()
	if _, err := s.Put(context.Background(), Key(box), []byte(body), ""); err != nil {
		t.Fatalf("put edges file for %s: %v", box, err)
	}
}

// putFreshBox writes one box snapshot through status.WriteBox — the SAME
// writer statusTick uses — so the key derivation and the Label field the
// fold joins on cannot drift from production. at is the snapshot's
// GeneratedAt: the caller decides whether that reads as fresh or stale, and
// TestFoldFixtureAgreesWithTheStalenessRule pins both readings.
func putFreshBox(t *testing.T, s release.Store, label string, at time.Time) {
	t.Helper()
	if err := status.WriteBox(context.Background(), s, status.Box{Label: label, GeneratedAt: at}); err != nil {
		t.Fatalf("write box snapshot for %s: %v", label, err)
	}
}

// brokenStore is a store whose every read fails — the bucket-is-down case.
type brokenStore struct{}

var errBrokenStore = errors.New("store is down")

func (brokenStore) Get(context.Context, string) ([]byte, string, error) {
	return nil, "", errBrokenStore
}
func (brokenStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", errBrokenStore
}
func (brokenStore) List(context.Context, string) ([]string, error)     { return nil, errBrokenStore }
func (brokenStore) ListDirs(context.Context, string) ([]string, error) { return nil, errBrokenStore }
func (brokenStore) Delete(context.Context, string) error               { return errBrokenStore }
