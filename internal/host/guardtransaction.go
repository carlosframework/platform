package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"path/filepath"
	"slices"
	"time"
)

type guardTransaction struct {
	Roster     json.RawMessage `json:"roster"`
	ID         string          `json:"id"`
	Actor      string          `json:"actor"`
	Enrollment string          `json:"enrollment"`
}

func (a *systemApplier) guarded() bool { return a.floor != nil }
func (a *systemApplier) activeFloor() (bool, error) {
	if !a.guarded() {
		return false, nil
	}
	p, _, err := a.floor.Load()
	return p.Mode != "unpublished", err
}
func (a *systemApplier) guardImage(path string) error {
	if !a.guarded() {
		return nil
	}
	open := hostfloor.OpenProtected
	if a.guardOpen != nil {
		open = a.guardOpen
	}
	f, err := open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	hash, err := a.floor.VerifyFile(f, a.platform)
	if err != nil {
		return err
	}
	p, _, err := a.floor.Load()
	if err != nil || p.Mode == "unpublished" {
		return err
	}
	tx, err := a.guardTransaction()
	if err != nil {
		if os.IsNotExist(err) {
			if j, e := readSystemJournal(a.optDir); e == nil && j == nil && path == systemBinaryPath(a.optDir) {
				return nil
			}
		}
		return err
	}
	var roster hostactors.Roster
	if release.VerifyRootEnvelope(a.floor.PublicKey, tx.Roster, &roster) != nil || roster.Validate(a.floor.Bucket) != nil {
		return hostfloor.ErrFloor
	}
	reservation, ok := roster.Activations[tx.ID]
	_, floor, err := a.floor.Load()
	if err != nil {
		return err
	}
	if !ok || reservation.FloorSHA256 != floor.Digest || reservation.Actors[tx.Actor] != tx.Enrollment || !slices.Contains(reservation.Hashes[tx.Actor], hash) {
		return hostfloor.ErrFloor
	}
	return nil
}
func (a *systemApplier) guardTransaction() (guardTransaction, error) {
	raw, err := os.ReadFile(filepath.Join(a.floor.Dir, "activation.json"))
	if err != nil {
		return guardTransaction{}, err
	}
	var tx guardTransaction
	if json.Unmarshal(raw, &tx) != nil || tx.ID == "" || tx.Enrollment == "" || tx.Actor == "" {
		return guardTransaction{}, hostfloor.ErrFloor
	}
	return tx, nil
}
func (a *systemApplier) beginGuard(ctx context.Context, target *release.SystemPointer) error {
	if !a.guarded() {
		return nil
	}
	p, _, err := a.floor.Load()
	if err != nil {
		return err
	}
	if p.Mode == "unpublished" {
		return nil
	}
	if err := a.prepareGuard(ctx, target); err != nil {
		return err
	}
	tx, err := a.guardTransaction()
	if err != nil {
		return err
	}
	// The signed reservation is persisted by the root approval step, never by
	// the worker's request. A new transaction must still find it in the roster.
	store, pub, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	_, local, err := a.floor.Load()
	if err != nil {
		return err
	}
	remote, err := hostfloor.Read(ctx, store, pub, a.floor.Bucket)
	if err != nil || remote.Digest != local.Digest {
		return hostfloor.ErrFloor
	}
	d := hostactors.Directory{Store: store, PublicKey: pub, Bucket: a.floor.Bucket}
	live, err := d.Read(ctx)
	if err != nil {
		return err
	}
	h, ok := live.Roster.Activations[tx.ID]
	if !ok || h.Actors[tx.Actor] != tx.Enrollment {
		return hostfloor.ErrFloor
	}
	var saved hostactors.Roster
	if release.VerifyRootEnvelope(pub, tx.Roster, &saved) != nil {
		return hostfloor.ErrFloor
	}
	x, _ := json.Marshal(h)
	y, _ := json.Marshal(saved.Activations[tx.ID])
	if string(x) != string(y) {
		return hostfloor.ErrFloor
	}
	return a.floor.Begin(tx.ID, a.dataDir)
}

// checkGuardRecovery runs with the apply lock held. No-journal markers can
// only precede the first destructive step or follow durable journal removal.
// Both are terminal after the selected current image has been verified.
func (a *systemApplier) checkGuardRecovery() error {
	if !a.guarded() {
		return nil
	}
	p, _, err := a.floor.Load()
	if err != nil || p.Mode == "unpublished" {
		return err
	}
	j, err := readSystemJournal(a.optDir)
	if err != nil {
		return err
	}
	marker := filepath.Join(a.floor.Dir, "update-begun.json")
	raw, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) && j == nil {
		tx, txErr := a.guardTransaction()
		if errors.Is(txErr, os.ErrNotExist) {
			return nil
		}
		if txErr != nil {
			return txErr
		}
		completed, readErr := os.ReadFile(filepath.Join(a.floor.Dir, "completed.json"))
		if readErr == nil && string(completed) == tx.ID {
			return nil
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		if err := hostfloor.CheckControllersIdle(a.dataDir); err != nil {
			return err
		}
		return a.endGuard()
	}
	if err != nil {
		return err
	}
	if err := hostfloor.CheckControllersIdle(a.dataDir); err != nil {
		return err
	}
	tx, err := a.guardTransaction()
	if err != nil {
		return err
	}
	var begun struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &begun) != nil || begun.ID != tx.ID {
		return hostfloor.ErrFloor
	}
	if j == nil {
		return a.endGuard()
	}
	if j.Phase == systemPhaseBackingUp {
		return a.guardImage(systemBinaryPath(a.optDir))
	}
	return a.guardImage(systemPrevPath(a.optDir))
}
func (a *systemApplier) endGuard() error {
	if !a.guarded() {
		return nil
	}
	p, _, err := a.floor.Load()
	if err != nil || p.Mode == "unpublished" {
		return err
	}
	tx, err := a.guardTransaction()
	if err != nil {
		return err
	}
	if j, err := readSystemJournal(a.optDir); err != nil {
		return err
	} else if j != nil {
		return hostfloor.ErrFloor
	}
	if err = a.guardImage(systemBinaryPath(a.optDir)); err != nil {
		return err
	}
	// Completion is durable before the marker disappears. Replaying either
	// write is harmless; readers never report completion with a marker present.
	if err = hostfloor.Durable(filepath.Join(a.floor.Dir, "completed.json"), []byte(tx.ID), 0644); err != nil {
		return err
	}
	return hostfloor.RemoveDurable(filepath.Join(a.floor.Dir, "update-begun.json"))
}
func (a *systemApplier) closeGuardJournal() error {
	if !a.guarded() {
		a.removeJournal()
		return nil
	}
	if err := hostfloor.RemoveDurable(a.file("journal.json")); err != nil {
		return err
	}
	return a.endGuard()
}
func (a *systemApplier) guardRun(ctx context.Context, wait time.Duration, name string, args ...string) (string, error) {
	if !a.guarded() {
		return a.ops.run(ctx, wait, name, args...)
	}
	if err := a.guardImage(name); err != nil {
		return "", err
	}
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return a.floor.Run(bounded, name, a.platform, args...)
}
func installFloorHook(a *systemApplier) error {
	dir := systemGuardDir(a.optDir)
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return hostfloor.ErrFloor
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// Main's participation marker predates floor arming, is written through
	// update-begun.json.tmp, and leaves an empty directory after completion.
	// A torn or leftover write of it is still legacy state; only a marker
	// naming a floor transaction ("id") or a floor artifact needs a policy.
	if legacyGuardEntries(dir, entries) {
		return nil
	}
	d, err := floorDisk(a.optDir)
	if err != nil {
		return err
	}
	a.floor = &d
	_, _, err = d.Load()
	return err
}

func (a *systemApplier) prepareGuard(ctx context.Context, target *release.SystemPointer) error {
	enrollment, err := hostfloor.ReadEnrollment(filepath.Join(a.etcDir, "carlos", "host-actor.json"))
	if err != nil {
		return err
	}
	store, pub, err := a.openStore(ctx)
	if err != nil {
		return err
	}
	raw, _, err := store.Get(ctx, hostactors.Key)
	if err != nil {
		return err
	}
	var roster hostactors.Roster
	if release.VerifyRootEnvelope(pub, raw, &roster) != nil || roster.Validate(a.floor.Bucket) != nil {
		return hostfloor.ErrFloor
	}
	b, ok := roster.Boxes[enrollment.Box]
	if !ok || b.Enrollment != enrollment.Enrollment || b.Cloud.InstanceID != enrollment.InstanceID {
		return hostfloor.ErrFloor
	}
	actor := "box:" + enrollment.Box
	id := ""
	for name, h := range roster.Activations {
		if h.Publication != nil && target.ActivationID != name {
			continue
		}
		hashes := h.Hashes[actor]
		if h.Actors[actor] == enrollment.Enrollment && len(hashes) == 3 && hashes[1] == target.Current.Artifacts[a.platform].SHA256 {
			if id != "" {
				return hostfloor.ErrFloor
			}
			id = name
		}
	}
	if id == "" {
		return hostfloor.ErrFloor
	}
	identityKey, err := release.IdentityKey(target.Current.ReleaseTag)
	if err != nil {
		return err
	}
	identity, _, err := store.Get(ctx, identityKey)
	if err != nil {
		return err
	}
	_, floor, err := a.floor.Load()
	if err != nil {
		return err
	}
	if err = hostfloor.CheckImage(pub, floor, identity, target.Current.Version, a.platform, target.Current.Artifacts[a.platform].SHA256); err != nil {
		return err
	}
	if err = hostfloor.Durable(filepath.Join(a.floor.Dir, "identities", target.Current.ReleaseTag+".json"), identity, 0644); err != nil {
		return err
	}
	txRaw, _ := json.Marshal(guardTransaction{raw, id, actor, enrollment.Enrollment})
	return hostfloor.Durable(filepath.Join(a.floor.Dir, "activation.json"), txRaw, 0644)
}

// legacyGuardEntries reports whether the guard directory holds nothing but
// main's region participation marker, its temporary file, or both, with no
// floor transaction ID in the marker.
func legacyGuardEntries(dir string, entries []os.DirEntry) bool {
	for _, e := range entries {
		if !e.Type().IsRegular() || (e.Name() != updateBegunFile && e.Name() != updateBegunFile+".tmp") {
			return false
		}
		if e.Name() == updateBegunFile {
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return false
			}
			var marker map[string]json.RawMessage
			if json.Unmarshal(raw, &marker) == nil {
				if _, ok := marker["id"]; ok {
					return false
				}
			}
		}
	}
	return true
}
