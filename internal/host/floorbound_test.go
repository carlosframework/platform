package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The transition the round 2 review found open (Astra R2 P1): root arms a
// floor and keeps its copy, a same-uid tenant removes /data's mirrors, the
// box's census is turned on with an older census floor and no signed seeds
// publication. Guarded selection under the census (rootFloorBootCandidate,
// the judge, rootFloorPrevVerdict) must still refuse a carlos.prev below
// root's retained copy, and the seeds bound must still be root's seeds copy.
func TestCensusTransitionKeepsTheRetainedBound(t *testing.T) {
	runningRelease(t, "v0.40.0")
	ctx := context.Background()
	opt, dd := t.TempDir(), t.TempDir()
	s := release.NewDirStore(t.TempDir())
	putFloor(t, s, "v0.30.0")
	body, _ := json.Marshal(seeds.Floor{Min: seeds.ProtocolVersion, MinRelease: "v0.30.0"})
	if _, err := s.Put(ctx, seeds.FloorKey, body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := armMovesFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if _, err := armSeedsFloorFromStore(ctx, s, opt, dd); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dd, ".moves")); err != nil {
		t.Fatal(err)
	}

	// The census comes up with an older floor of its own.
	census := func(t *testing.T) rootMovesFloors {
		f := rootMovesFloors{private: &rollbackMemory{files: map[string][]byte{}}, public: &rollbackMemory{files: map[string][]byte{}}, identity: rootFloorIdentity{Deployment: "d", Box: "b", Enrollment: "e"}}
		old := moves.Floor{Min: 1, MinRelease: "v0.25.0"}
		if err := f.reconstruct(ctx, rootFloorReconstruction{Identity: f.identity, Floor: &old, Source: "history", Digest: floorTestDigest, Authorization: floorTestAuthorization(t, f)}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	current := rootFloorBinary{Version: "v0.30.0", Protocol: 1, SeedsProtocol: seeds.ProtocolVersion, Digest: floorTestDigest}
	prev := rootFloorBinary{Version: "v0.29.0", Protocol: 1, SeedsProtocol: seeds.ProtocolVersion, Digest: floorTestDigest}
	binary := func(path string) (rootFloorBinary, error) {
		if path == "prev" {
			return prev, nil
		}
		return current, nil
	}
	ok := func(context.Context, string) error { return nil }
	idle := func(context.Context) error { return nil }

	// Control: a judge with no bound set sees the census floor alone, and
	// picks the below-floor carlos.prev. That was every production judge
	// before this round.
	bare := rootFloorJudge{floors: census(t), current: "current", prev: "prev", binary: binary, idle: idle}
	if err := bare.judge(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := rootFloorBootCandidate(ctx, bare, true, ok, idle); err != nil || got != "prev" {
		t.Fatalf("control: census alone = %q, %v; want prev (the hole)", got, err)
	}

	// Production: the judge carries the one bound.
	j := rootFloorJudge{floors: census(t), current: "current", prev: "prev", binary: binary, idle: idle, bound: movesJudgeBound(opt)}
	if err := j.judge(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rootFloorPrevVerdict(j); err == nil {
		t.Fatal("the census verdict let a carlos.prev below root's retained copy through")
	}
	if got, err := rootFloorBootCandidate(ctx, j, true, ok, idle); err != nil || got != "current" {
		t.Fatalf("guarded selection = %q, %v; want current (carlos.prev v0.29.0 is below root's copy v0.30.0)", got, err)
	}

	// Seeds, with no signed publication (Astra R3 P2-4): the production
	// decision, rootSeedsAllowsBinary, with the root-only census seeds state
	// standing in as "no publication" and the signed identities as the two
	// fixtures above, which carry a real seeds protocol.
	prevCensus, prevBinary, prevAvail := rootSeedsCensusBound, rootSeedsBinaryOf, rootSeedsAvailable
	t.Cleanup(func() {
		rootSeedsCensusBound, rootSeedsBinaryOf, rootSeedsAvailable = prevCensus, prevBinary, prevAvail
	})
	rootSeedsCensusBound = func(string, rootFloorIdentity) (*moves.Floor, error) { return nil, nil }
	rootSeedsBinaryOf = func(_, path string) (rootFloorBinary, error) { return binary(path) }
	rootSeedsAvailable = func(_ string, fl *moves.Floor, _ bool, _ string) bool { return current.forSeeds().supports(fl) }
	id := rootFloorIdentity{Deployment: "d", Box: "b", Enrollment: "e"}
	if err := rootSeedsAllowsBinary(opt, id, "prev"); err == nil {
		t.Fatal("rootSeedsAllowsBinary allowed a carlos.prev below root's retained seeds copy with no signed publication")
	}
	if err := rootSeedsAllowsBinary(opt, id, "current"); err != nil {
		t.Fatalf("positive control: the current binary meets the retained seeds floor: %v", err)
	}
	// Control: without root's seeds copy there is no seeds floor at all,
	// and the same carlos.prev is allowed.
	if err := os.Remove(filepath.Join(opt, seeds.RootFloorMinReleaseFile)); err != nil {
		t.Fatal(err)
	}
	if err := rootSeedsAllowsBinary(opt, id, "prev"); err != nil {
		t.Fatalf("control: no retained seeds copy and no publication refused carlos.prev: %v", err)
	}
}

// Astra R3 P2-2: the census edges report re-checks the recorded verdict
// against the one effective bound before it advertises. The fixture is a
// verdict persisted before root's copy rose (an older build's judge, which
// judged the projection's floor alone): carlos.prev v0.29.0 eligible at
// v0.25.0. With root's copy at v0.30.0 the box is still accepted (current
// v0.30.0 meets it) but carlos.prev is not advertised as eligible; with a
// copy above current too, the state is not accepted at all.
func TestCensusAdvertisementRechecksAnOlderVerdict(t *testing.T) {
	id := rootFloorIdentity{Deployment: "d", Box: "b", Enrollment: "e"}
	old := moves.Floor{Min: 1, MinRelease: "v0.25.0"}
	p := rootFloorProjection{rootFloorRecord: rootFloorRecord{Identity: id, Generation: 3, Floor: &old}}
	public := &rollbackMemory{files: map[string][]byte{}}
	v := rootFloorVerdict{Identity: id, Generation: 3,
		Current: rootFloorBinary{Version: "v0.30.0", Protocol: 1, Digest: floorTestDigest}, CurrentOK: true,
		Prev: rootFloorBinary{Version: "v0.29.0", Protocol: 1, Digest: floorTestDigest}, PrevOK: true}
	raw, _ := json.Marshal(v)
	if err := public.Write("prev.json", raw); err != nil {
		t.Fatal(err)
	}
	// Control: against the projection alone the old verdict advertises
	// carlos.prev eligible; round 3's report then rewrote that to v0.30.0.
	if ad, err := rootFloorAdvertisementFor(public, p, p.Floor); err != nil || ad.PrevAllowedFor != "v0.25.0" {
		t.Fatalf("control: %+v, %v", ad, err)
	}
	ad, err := rootFloorAdvertisementFor(public, p, &moves.Floor{Min: 1, MinRelease: "v0.30.0"})
	if err != nil || ad.State != "accepted" || ad.MinRelease != "v0.30.0" || ad.PrevRelease != "v0.29.0" || ad.PrevAllowedFor != "" {
		t.Fatalf("bound v0.30.0: %+v, %v; want accepted at v0.30.0 with carlos.prev v0.29.0 not eligible", ad, err)
	}
	if ad, err := rootFloorAdvertisementFor(public, p, &moves.Floor{Min: 1, MinRelease: "v0.31.0"}); err == nil || ad.State == "accepted" {
		t.Fatalf("bound above the current binary: %+v, %v; want not accepted", ad, err)
	}
}
