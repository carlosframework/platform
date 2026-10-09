package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/hostfloor"
)

// Region HA spec 1 §5.10 (H14), root's half. A box that takes part in a
// running claim operation never takes an executable update. Each side
// records its own intent durably, then checks the other's, so of two that
// race at least one sees the other:
//
//   - root writes its update-begun marker, then scans <DataDir>/.hostexec/
//     and refuses the update while any controller record is there, in any
//     state, or while it cannot tell;
//   - a participant writes its .hostexec record (claim D6), then reads the
//     marker and refuses to acknowledge while one exists. That half waits
//     for the claim's D6 controller and is not built here.
//
// The marker stays until the update finishes or is recovered. Dormant
// unless CARLOS_REGION_HA is on.

const (
	updateBegunFile = "update-begun.json"
	hostexecDir     = ".hostexec"
)

// systemGuardDir is /opt/carlos/system/guard, beside root's update state.
func systemGuardDir(optDir string) string { return filepath.Join(optDir, "system", "guard") }

func updateBegunPath(optDir string) string {
	return filepath.Join(systemGuardDir(optDir), updateBegunFile)
}

type updateBegun struct {
	Target     string    `json:"target"`
	PromotedAt time.Time `json:"promoted_at"`
	At         time.Time `json:"at"`
}

// hostexecParticipation reports why this box may still be a participant
// in a claim operation, or nil when it certainly is not. The directory
// absent is the only "not". Anything in it, whatever its name or state,
// and anything root cannot list or that is not a plain directory, is a
// refusal (spec §5.10, B1-5). Only names are read: root never opens a
// record here.
func hostexecParticipation(dataDir string) error {
	return hostfloor.CheckParticipation(dataDir, false)
}

// beginExecutableChange is §5.10's root side, run under the apply lock
// just before the first box-changing step: write the marker durably, then
// look for participation. On a refusal the marker is removed again and the
// error, wrapping errSystemDeferred, says why. The caller records it as
// "deferred", never "refused": a refusal is terminal for that promote, and
// this one must be retried once the operation ends (spec §5.10: the
// update is refused and retried later). The agent's leg re-requests a
// deferred apply on its backoff ladder, at most every five minutes.
func (a *systemApplier) beginExecutableChange(target string, promotedAt time.Time) error {
	if !a.regionHA {
		return nil
	}
	active, err := a.activeFloor()
	if err != nil {
		return err
	}
	if active {
		// beginGuard already persisted the reservation ID. Retain it until
		// authenticated completion, including when participation appears late.
		tx, err := a.guardTransaction()
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(filepath.Join(a.floor.Dir, updateBegunFile))
		if err != nil {
			return err
		}
		var begun struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &begun) != nil || begun.ID != tx.ID {
			return hostfloor.ErrFloor
		}
		if err := hostfloor.CheckControllersIdle(a.dataDir); err != nil {
			return fmt.Errorf("%w: %v", errSystemDeferred, err)
		}
		return nil
	}
	if err := os.MkdirAll(systemGuardDir(a.optDir), 0o755); err != nil {
		return err
	}
	if err := writeJSONDurable(updateBegunPath(a.optDir), updateBegun{Target: target, PromotedAt: promotedAt, At: a.ops.now().UTC()}, 0o644); err != nil {
		return err
	}
	if reason := hostexecParticipation(a.dataDir); reason != nil {
		if err := a.clearUpdateBegun(); err != nil {
			a.ops.logf("system apply: %v", err)
		}
		return fmt.Errorf("%w: %v", errSystemDeferred, reason)
	}
	return nil
}

// clearUpdateBegun removes the marker durably. A marker that is not there
// is already cleared.
func (a *systemApplier) clearUpdateBegun() error {
	err := os.Remove(updateBegunPath(a.optDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("remove %s: %w", updateBegunPath(a.optDir), err)
	}
	return syncDir(systemGuardDir(a.optDir))
}

// settleUpdateBegun clears the marker once no update is in progress: no
// journal means the update finished, rolled back, was recovered, or never
// got past its first step. A kept journal (a rollback that could not
// finish) keeps the marker with it. Run with or without CARLOS_REGION_HA,
// so a marker left behind after the flag is turned off still goes.
func (a *systemApplier) settleUpdateBegun() {
	if active, err := a.activeFloor(); err != nil || active {
		return
	}
	if j, err := readSystemJournal(a.optDir); err != nil || j != nil {
		return
	}
	if err := a.clearUpdateBegun(); err != nil {
		a.ops.logf("system apply: %v", err)
	}
}

// closeGuardRollback is closeGuardJournal for the backward paths: rollback
// and backward recovery. On a floor-armed box it first records in root's
// marker that the transaction rolled back, before the journal goes, so the
// completion that follows is recorded for an image that is not the target
// (Opus re-review M1-4). A marker for another transaction refuses and keeps
// the journal. With no armed floor this is closeGuardJournal, as on main.
func (a *systemApplier) closeGuardRollback() error {
	active, err := a.activeFloor()
	if err != nil {
		return err
	}
	if active {
		tx, err := a.guardTransaction()
		if err != nil {
			return err
		}
		// No marker means none was begun, and settleGuard then records no
		// completion: the reservation stays held, which is the safe side.
		if err := hostfloor.MarkRolledBack(a.floor.Dir, tx.ID); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return a.closeGuardJournal()
}
