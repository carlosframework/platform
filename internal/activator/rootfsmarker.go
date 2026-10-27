// rootfsmarker.go is the cross-box half of "never boot empty after
// serving" for a rootfs instance (branch review r1 P1-1; r2 ruling,
// "refuse interrupted init"). The local good-build check (doWake step 2a,
// rt.GoodVersion) is registry state: a replacement box with a fresh
// registry has none, so it cannot tell a first boot from a lost database.
// The evidence that can is a marker in the bucket the replica lives in,
// beside the replica, scoped to the instance's lifetime:
//
//	<hibernate prefix>/rootfs-initialized/<incarnation>.json
//
// A fresh wake with no good build (no local database, no replica) reads it
// under the lease. Present, or unreadable, refuses. Absent: the marker is
// written create-only, then read back at the exact key, and only a
// successful read back confirms it (a write conflict proves nothing). Only
// then is the empty database placed and the instance started. A failed
// write or read back refuses with nothing placed. A warm wake does nothing
// with the marker.
//
// The request budget: one GET per fresh rootfs first boot, then one PUT
// and one confirming GET. Nothing on a warm wake, nothing periodic.
//
// Interrupted init is refused, by design. The marker is confirmed before
// the database is placed, so an agent that stops after the confirmation
// leaves a lifetime that reads as served whether or not it ever did: its
// next fresh wake, on any box, refuses with errRootfsReplicaMissing.
//
// Nothing the box or the bucket holds can tell that case from lost data.
// An empty replica prefix proves nothing: a first upload that fails only
// logs and the instance still serves (syncRootfsPlaceholder), and a replica
// that was uploaded can be lost later. So the operator's repair:
//
//  1. If a replica or any copy of the database exists, restore it. Never
//     delete the marker.
//  2. Otherwise treat the data as lost unless there is evidence from
//     outside the box and the bucket that the lifetime never served, such
//     as the instance's owner confirming it was just created and never
//     used. Without it, the way forward is the owner's: delete the
//     instance and create it again (a new lifetime, a new marker key).
//  3. With that evidence, delete the marker of the row's lifetime,
//     <hibernate prefix>/rootfs-initialized/<incarnation>.json (the
//     hibernate prefix is CARLOS_HIBERNATE_PREFIX joined with the host),
//     from the bucket in CARLOS_HIBERNATE_BUCKET. The next request wakes it
//     as a first boot.
//
// docs/superpowers/notes/rootfs-first-boot-marker.md has the same recipe.
package activator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// rootfsMarkerDir is the marker's directory under the instance's
// hibernate prefix, beside the replica's ltx/ and lock.json.
const rootfsMarkerDir = "rootfs-initialized"

// rootfsMarkerKey is rt's marker key: the instance's hibernate prefix (the
// replica's), then the lifetime. The lifetime is the row's Incarnation,
// the record's lifetime number (provision's host incarnation slot): a
// hostname deleted and created again gets a higher one, so the new
// lifetime never reads the old lifetime's marker. A row from before
// lifetimes has 0; two such lifetimes of one host share the key, and the
// later one is refused (it reads as served), the safe direction.
func (c Config) rootfsMarkerKey(rt registry.Route) string {
	return c.hibernatePrefix(rt.Host) + "/" + rootfsMarkerDir + "/" + strconv.FormatUint(rt.Incarnation, 10) + ".json"
}

// rootfsMarker is the marker's body. Nothing reads it: an object at the
// key, whatever it holds, is the evidence. It says what wrote it, for an
// operator.
type rootfsMarker struct {
	Host        string `json:"host"`
	Account     string `json:"account"`
	App         string `json:"app"`
	Incarnation uint64 `json:"incarnation"`
	At          string `json:"at"`
}

// rootfsFirstBootMarker is the backend's half: the bucket marker's read
// and its create-only write. ExecBackend has it; SplitBackend forwards it.
type rootfsFirstBootMarker interface {
	// RootfsInitialized reads rt's marker: true when an object is at the
	// key, false only on a definite not-found. Any other answer is an
	// error, and the wake refuses on it.
	RootfsInitialized(ctx context.Context, rt registry.Route) (bool, error)
	// WriteRootfsMarker writes rt's marker create-only and returns the
	// store's answer as it is (a conflict is release.ErrCASConflict). It
	// confirms nothing: the caller reads the key back.
	WriteRootfsMarker(ctx context.Context, rt registry.Route) error
}

// errNoRootfsMarker is a backend, or a box, that cannot read or write a
// rootfs instance's first-boot marker: a first boot refuses before it
// places anything.
var errNoRootfsMarker = errors.New("activator: this box cannot read or write a rootfs instance's first-boot marker")

// errRootfsMarkerUnconfirmed is a marker whose read back found nothing at
// the key after the write: the first boot refuses with nothing placed.
var errRootfsMarkerUnconfirmed = errors.New("activator: the first-boot marker was not there when read back")

// rootfsFirstBoot is doWake's step 2a for a fresh rootfs row with no good
// build, under the lease: the marker read (present or unreadable refuses,
// present as errRootfsReplicaMissing), the create-only write, the read
// back that alone confirms it, and only then the placeholder (D7). Every
// failure is a rootfs refusal with nothing placed: nothing of the build
// has run, so it is never the build's failure. The capabilities are
// checked before the bucket is asked.
func (a *Service) rootfsFirstBoot(ctx context.Context, rt registry.Route) error {
	if _, ok := a.backend.(rootfsDBPlacer); !ok {
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoRootfsDB))
	}
	m, ok := a.backend.(rootfsFirstBootMarker)
	if !ok {
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errNoRootfsMarker))
	}
	marked, err := m.RootfsInitialized(ctx, rt)
	if err != nil {
		return refuseRootfs(fmt.Errorf("%s: read the first-boot marker: %w", rt.Host, err))
	}
	if marked {
		log.Printf("activator: %s: no database and no replica, and lifetime %d has booted before (its first-boot marker is there): refusing an empty boot", rt.Host, rt.Incarnation)
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errRootfsReplicaMissing))
	}
	// A conflict is let through to the read back, never taken as the
	// marker: only an object read at the key confirms it.
	if err := m.WriteRootfsMarker(ctx, rt); err != nil && !errors.Is(err, release.ErrCASConflict) {
		return refuseRootfs(fmt.Errorf("%s: write the first-boot marker: %w", rt.Host, err))
	}
	confirmed, err := m.RootfsInitialized(ctx, rt)
	if err != nil {
		return refuseRootfs(fmt.Errorf("%s: confirm the first-boot marker: %w", rt.Host, err))
	}
	if !confirmed {
		return refuseRootfs(fmt.Errorf("%s: %w", rt.Host, errRootfsMarkerUnconfirmed))
	}
	return a.placeRootfsDB(ctx, rt)
}

// RootfsInitialized reads rt's marker from the hibernate bucket
// (FilesStore, the replica's bucket and credentials).
func (b *ExecBackend) RootfsInitialized(ctx context.Context, rt registry.Route) (bool, error) {
	if b.FilesStore == nil {
		return false, errNoRootfsMarker
	}
	_, _, err := b.FilesStore.Get(ctx, b.Cfg.rootfsMarkerKey(rt))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	}
	return false, err
}

// WriteRootfsMarker writes rt's marker to the hibernate bucket,
// create-only.
func (b *ExecBackend) WriteRootfsMarker(ctx context.Context, rt registry.Route) error {
	if b.FilesStore == nil {
		return errNoRootfsMarker
	}
	body, err := json.Marshal(rootfsMarker{Host: rt.Host, Account: rt.Account, App: rt.App, Incarnation: rt.Incarnation, At: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	_, err = b.FilesStore.Put(ctx, b.Cfg.rootfsMarkerKey(rt), body, "")
	return err
}

// RootfsInitialized and WriteRootfsMarker forward to the exec side. A
// unit-backed row, or an exec side without them, is errNoRootfsMarker.
func (b *SplitBackend) RootfsInitialized(ctx context.Context, rt registry.Route) (bool, error) {
	if m, ok := b.execMarker(rt); ok {
		return m.RootfsInitialized(ctx, rt)
	}
	return false, fmt.Errorf("%s: %w", rt.Host, errNoRootfsMarker)
}

func (b *SplitBackend) WriteRootfsMarker(ctx context.Context, rt registry.Route) error {
	if m, ok := b.execMarker(rt); ok {
		return m.WriteRootfsMarker(ctx, rt)
	}
	return fmt.Errorf("%s: %w", rt.Host, errNoRootfsMarker)
}

func (b *SplitBackend) execMarker(rt registry.Route) (rootfsFirstBootMarker, bool) {
	if rt.Backing == registry.BackingUnit {
		return nil, false
	}
	m, ok := b.Exec.(rootfsFirstBootMarker)
	return m, ok
}
