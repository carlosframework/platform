package host

import (
	"github.com/carlosframework/platform/internal/moves"
)

// The one effective bound per floor (Paul, 2026-11-30, H2 flat-tier review
// round 3). Every root decision that lets an executable run, or judges
// whether carlos.prev may, reads the moves floor through movesFloorBound and
// the seeds floor through seedsFloorBound, and nothing else:
//
//   - the activation rule and recovery (readEffectiveMovesFloor,
//     readEffectiveSeedsFloor, used by systemapply and guardtransaction);
//   - the non-census judges (judgePrevWith, judgeSeedsPrev);
//   - the census boot selection under the guard (withRootFloorGuardCandidate,
//     rootFloorBootCandidate, rootFloorPrevVerdict, the census judge through
//     rootFloorJudge.bound), the census binary checks (rootSeedsAllowsBinary,
//     rootProtocolAllowsBinary, judgeRootSeedsPrev) and the guard's arming
//     and migration checks.
//
// The bound is the higher of root's own retained copy (<optDir>/
// moves-floor.min-release or seeds-floor.min-release, written only by root's
// apply from the published floor it read itself) and the mode's other
// source: the census's root protocol state (census, a reader of the
// projection or signed publication) on a census box, else /data's mirror
// (dd). On a census box /data's mirror is not an input: the census imports
// it only capped (capLegacy), and reading it uncapped here would let a
// same-uid tenant wedge updates, which the census exists to prevent.
//
// TestOneFloorBoundPerFloor (floorbound_guard_test.go) fails if a function
// outside the floor bookkeeping reads a floor any other way.

// movesFloorBound is the effective moves floor. census nil: no census; dd
// names /data. A source that cannot be read is an error, which every
// caller treats as armed and unknown.
func movesFloorBound(opt, dd string, census func() (*moves.Floor, error)) (*moves.Floor, error) {
	var bound *moves.Floor
	var err error
	if census != nil {
		bound, err = census()
	} else {
		bound, err = readLocalFloor(dd)
	}
	if err != nil {
		return nil, err
	}
	own, err := readRootFloorCopy(opt)
	if err != nil {
		return nil, err
	}
	return floorMaximum(bound, own), nil
}

// seedsFloorBound is the effective seeds floor, as movesFloorBound.
func seedsFloorBound(opt, dd string, census func() (*moves.Floor, error)) (*moves.Floor, error) {
	var bound *moves.Floor
	if census != nil {
		b, err := census()
		if err != nil {
			return nil, err
		}
		bound = b
	} else {
		local, err := readLocalSeedsFloor(dd)
		if err != nil {
			return nil, err
		}
		bound = seedsAsMoves(local)
	}
	own, err := readRootSeedsCopy(opt)
	if err != nil {
		return nil, err
	}
	return floorMaximum(bound, seedsAsMoves(own)), nil
}

// movesJudgeBound and seedsJudgeBound are rootFloorJudge.bound for a judge
// of the moves or the seeds floor under opt.
func movesJudgeBound(opt string) func(func() (*moves.Floor, error)) (*moves.Floor, error) {
	return func(census func() (*moves.Floor, error)) (*moves.Floor, error) {
		return movesFloorBound(opt, "", census)
	}
}

func seedsJudgeBound(opt string) func(func() (*moves.Floor, error)) (*moves.Floor, error) {
	return func(census func() (*moves.Floor, error)) (*moves.Floor, error) {
		return seedsFloorBound(opt, "", census)
	}
}

// effective is the judge's bound over the census floor census reads. With
// no bound set (unit tests that build a judge over in-memory state only)
// it is the census floor; every production judge sets bound
// (TestOneFloorBoundPerFloor checks the literals).
func (j rootFloorJudge) effective(census func() (*moves.Floor, error)) (*moves.Floor, error) {
	if j.bound == nil {
		return census()
	}
	return j.bound(census)
}
