package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/seeds"
)

func rootSeedsFloorDir(opt string) string           { return filepath.Join(opt, "system", "guard", "seeds") }
func (b rootFloorBinary) forSeeds() rootFloorBinary { b.Protocol = b.SeedsProtocol; return b }
func readRootSeedsBinary(opt, path string) (rootFloorBinary, error) {
	b, err := readRootFloorBinary(opt, path)
	return b.forSeeds(), err
}
func readEffectiveSeedsFloor(source rootFloorIdentitySource, opt, dd string) (*moves.Floor, error) {
	id, required, err := source.read()
	if err != nil {
		return nil, err
	}
	if required {
		return seedsFloorBound(opt, dd, func() (*moves.Floor, error) { return readRootSeedsBound(opt, id) })
	}
	return seedsFloorBound(opt, dd, nil)
}
func refreshRootSeedsFloor(ctx context.Context, store release.Store, opt, dd string, id rootFloorIdentity) error {
	f, err := openRootProtocolFloors(rootSeedsFloorDir(opt), id, true)
	if err != nil {
		return err
	}
	defer f.close()
	raw, _, rerr := store.Get(ctx, seeds.FloorKey)
	var bound *moves.Floor
	if rerr == nil {
		// Unsigned legacy publication cannot arm a root seeds floor.
		if verified, err := verifyRootSeedsPublication(raw, id); err == nil {
			if err := acceptRootSeedsPublication(ctx, f, raw); err != nil {
				return err
			}
			bound = verified
		}
	}
	published, err := readRootSeedsBound(opt, id)
	if err != nil {
		return err
	}
	if published == nil {
		return nil
	}
	legacy, lerr := rootProtocolLegacy(dd, seeds.FloorFile, seeds.FloorMinReleaseFile)
	// Root's own seeds copy is one of the pre-census floors (review round 2).
	if own, oerr := readRootSeedsCopy(opt); own != nil {
		legacy = append(legacy, seedsAsMoves(own))
	} else {
		lerr = errors.Join(lerr, oerr)
	}
	if errors.Is(rerr, os.ErrNotExist) {
		rerr = nil
	}
	unlock, err := f.private.Lock(ctx, "floor.lock")
	if err != nil {
		return err
	}
	defer unlock()
	capped, err := f.capLegacy(legacy)
	if err != nil {
		return err
	}
	local := floorMaximum(published, bound)
	for _, fl := range capped {
		local = floorMaximum(local, fl)
	}
	generation := uint64(1)
	if r, e := f.record(rootFloorAccepted); e == nil {
		generation = r.Generation + 1
	}
	r := rootFloorRecord{Schema: 1, Identity: id, Generation: generation, Floor: local}
	failure := errors.Join(rerr, lerr)
	return errors.Join(failure, f.persist(r, local, failure == nil))
}
func judgeRootSeedsPrev(ctx context.Context, opt string, id rootFloorIdentity) error {
	bound, err := seedsFloorBound(opt, "", func() (*moves.Floor, error) { return readRootSeedsBound(opt, id) })
	if err != nil || bound == nil {
		return err
	}
	f, err := openRootProtocolFloors(rootSeedsFloorDir(opt), id, true)
	if err != nil {
		return err
	}
	defer f.close()
	return (rootFloorJudge{floors: f, current: systemBinaryPath(opt), prev: systemPrevPath(opt), binary: func(path string) (rootFloorBinary, error) { return readRootSeedsBinary(opt, path) }, idle: rootFloorDowngradeIdle, bound: seedsJudgeBound(opt)}).judge(ctx)
}
func rootRefreshAndJudgeSeedsPrev(id rootFloorIdentity) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	opt, dd := release.OptDir(), dataDir()
	return withPrevLock(opt, func() error {
		store, err := openDeployStore(ctx)
		if err != nil {
			return err
		}
		if err := refreshRootSeedsFloor(ctx, store, opt, dd, id); err != nil {
			return err
		}
		return judgeRootSeedsPrev(ctx, opt, id)
	})
}
func (a *systemApplier) seedsActivationRefusal(version string) error {
	floor, err := readEffectiveSeedsFloor(a.rootMoves, a.optDir, a.dataDir)
	if err != nil {
		return refuse("seeds protocol floor: the floor on this box cannot be read: %v", err)
	}
	floor = a.activationFloor(floor, true)
	if floor == nil {
		return nil
	}
	if ok, _ := seeds.ReleaseAtOrAbove(version, floor.MinRelease); !ok {
		return refuse("seeds protocol floor: %s is below %s", version, floor.MinRelease)
	}
	return nil
}

// rootSeedsAllowsBinary's root-only inputs: the census seeds state, the
// signed identity of a binary, and whether another installed binary meets
// a bound. Vars so a test can stand in for state only root can open; the
// guard (TestOneFloorBoundPerFloor) counts rootSeedsCensusBound as a raw
// floor read like readRootSeedsBound itself.
var (
	rootSeedsCensusBound = readRootSeedsBound
	rootSeedsBinaryOf    = readRootSeedsBinary
	rootSeedsAvailable   = rootFloorAvailable
)

func rootSeedsAllowsBinary(opt string, id rootFloorIdentity, path string) error {
	// The one effective seeds bound: with no signed publication the census
	// seeds floor is nil, and root's retained copy still applies.
	floor, err := seedsFloorBound(opt, "", func() (*moves.Floor, error) { return rootSeedsCensusBound(opt, id) })
	if err != nil {
		return err
	}
	if floor == nil {
		return nil
	}
	b, err := rootSeedsBinaryOf(opt, path)
	if err != nil {
		return err
	}
	if !b.supports(floor) && rootSeedsAvailable(opt, floor, true, path) {
		return errRootFloorHistory
	}
	return nil
}
func withRootSeedsFields(f edgesFile, opt string) edgesFile {
	f.SeedsProtocol = seeds.ProtocolVersion
	f.SeedsFloorState = "quarantined"
	f.SeedsFloorMinRelease, f.PrevSeedsAllowedFor = "", ""
	// Root's retained seeds copy is named whatever the projection says
	// (review round 3).
	f.SeedsFloorRootCopy = ""
	if own, err := readRootSeedsCopy(opt); err == nil && own != nil {
		f.SeedsFloorRootCopy = own.MinRelease
	}
	p, err := readRootProtocolProjection(rootSeedsFloorDir(opt))
	if err != nil {
		return f
	}
	if p.Identity.Deployment != os.Getenv("CARLOS_DEPLOYMENT_BUCKET") || p.Identity.Box != f.Box {
		return f
	}
	public, err := rootstate.Open(rootSeedsFloorDir(opt), false, true)
	if err != nil {
		return f
	}
	defer public.Close()
	raw, err := public.Read("publication.json")
	if err != nil {
		return f
	}
	if _, err := verifyRootSeedsPublication(raw, p.Identity); err != nil {
		return f
	}
	// The validated projection's floor raised to root's retained seeds copy,
	// with the recorded verdict re-checked against it, as for the moves
	// floor (withRootMovesFields).
	bound, err := seedsFloorBound(opt, "", func() (*moves.Floor, error) { return p.Floor, nil })
	if err != nil {
		return f
	}
	ad, err := rootFloorAdvertisementFor(public, p, bound)
	if err != nil || rootstate.Sync(public) != nil {
		return f
	}
	f.SeedsFloorState, f.SeedsFloorGeneration = ad.State, ad.Generation
	f.SeedsFloorMinRelease, f.PrevSeedsAllowedFor = ad.MinRelease, ad.PrevAllowedFor
	return f
}

func (a *systemApplier) rootProtocolAllowsBinary(path string) error {
	id, required, err := a.rootMoves.read()
	if err != nil || !required {
		return err
	}
	b, err := readRootFloorBinary(a.optDir, path)
	if err != nil {
		return err
	}
	floor, err := movesFloorBound(a.optDir, "", func() (*moves.Floor, error) { return readRootProtocolBound(rootFloorDir(a.optDir), id) })
	if err != nil {
		return err
	}
	if !b.supports(floor) && rootFloorAvailable(a.optDir, floor, false, path) {
		return errRootFloorHistory
	}
	return rootSeedsAllowsBinary(a.optDir, id, path)
}
