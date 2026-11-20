package host

import (
	"os"
	"sync"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// movesFloorContext is the part of the moves floor the seeds floor's writer
// depends on: withSeedsFields picks the root path from a non-empty state
// (seedsfloor.go:58) and the report carries both fields. It is filled first,
// exactly as the edges file's loop fills it (withMovesFields, then
// withSeedsFields), never left zero by a caller that only wants the seeds
// half.
type movesFloorContext struct {
	State      string
	Generation uint64
}

// seedsFloorFields is withSeedsFields' (and withRootSeedsFields') logic as
// one value, so the edges file and the heartbeat are filled by the same
// code. box is the identity withRootSeedsFields compares the root
// projection's box against, and moves is the moves-floor context; both are
// inputs the writers depend on, so the report is never derived from an
// empty edgesFile (plan R3-2).
func seedsFloorFields(dataDir, optDir, box string, moves movesFloorContext) status.SeedsFloorReport {
	f := withSeedsFields(edgesFile{Box: box, MovesFloorState: moves.State, MovesFloorGeneration: moves.Generation}, dataDir, optDir)
	return status.SeedsFloorReport{
		Protocol:             f.SeedsProtocol,
		MinRelease:           f.SeedsFloorMinRelease,
		PrevAllowedFor:       f.PrevSeedsAllowedFor,
		FloorState:           f.SeedsFloorState,
		FloorGeneration:      f.SeedsFloorGeneration,
		MovesFloorState:      f.MovesFloorState,
		MovesFloorGeneration: f.MovesFloorGeneration,
	}
}

// seedsFloorProbeBox is this box's label, resolved once for the process:
// metricsBoxLabel logs when a fleet identity does not resolve, and the
// status tick would repeat that line every tick. The label is the
// environment's and the machine id's, which do not change under an agent.
var seedsFloorProbeBox = sync.OnceValue(func() string { return metricsBoxLabel(os.Getenv, readMachineID()) })

// fillSeedsFloorProbe sets the status tick's seeds-floor block from this
// box's own files. The moves context is read the way the edges file loop
// reads it (withMovesFields first), under the same box label the loop uses.
func fillSeedsFloorProbe(p *status.Probes) {
	dd, opt := dataDir(), release.OptDir()
	box := seedsFloorProbeBox()
	m := withMovesFields(edgesFile{Box: box}, dd, opt)
	r := seedsFloorFields(dd, opt, box, movesFloorContext{State: m.MovesFloorState, Generation: m.MovesFloorGeneration})
	p.SeedsFloor = &r
}
