package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// localDemoLease retains the renewing single-writer lease without opening a
// replicator. The service still proves termination before closing its Rep.
type localDemoLease interface {
	KeepLocal(context.Context) (Rep, error)
}

var errDemoData = errors.New("DEMO-DATA")

// localDemoRep deliberately exposes no HA publisher or snapshot capability.
// Held continues renewing from Acquire until Close, including during a stop.
type localDemoRep struct{ held *lease.Held }

func (r *localDemoRep) Err() error                             { return r.held.Err() }
func (r *localDemoRep) Close(ctx context.Context) error        { return r.held.Release(ctx) }
func (r *localDemoRep) RetryRelease(ctx context.Context) error { return r.held.RetryRelease(ctx) }
func (r *localDemoRep) SafeUntil() (time.Time, error)          { return r.held.SafeUntil() }
func (r *localDemoRep) Lost() <-chan struct{}                  { return r.held.Lost() }

func (l *execLease) KeepLocal(ctx context.Context) (Rep, error) {
	l.localMu.Lock()
	defer l.localMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if l.held == nil || l.held.HA() || l.rep.Load() != nil {
		return nil, errDemoData
	}
	if err := l.held.Err(); err != nil {
		return nil, err
	}
	if l.local {
		return nil, lease.ErrSpent
	}
	l.local = true
	return &localDemoRep{held: l.held}, nil
}

// demoDataShape supplements Task 3's verified policy gate with durability
// restrictions. IsDemo includes partial descriptors; none can fall back to
// ordinary replication. This is not a substitute for policy verification.
func demoDataShape(rt registry.Route) error {
	fleet, ok := registry.FleetPlacement(rt.Region)
	if !ok || !rt.IsDemo() || !rt.Provisioned || !rt.Hibernate || rt.Kind != "instance" ||
		rt.Runtime != "" || rt.Backing != "" || rt.Unit != "" || rt.Tunnel != "" ||
		rt.HA || rt.Stateless || rt.Replica || rt.Replicas != "" || rt.Seed != "" ||
		rt.SeedSource != "" || rt.Moved || rt.Assigned == "" || rt.DemoExpiresAt <= time.Now().Unix() {
		return errDemoData
	}
	return demo.ValidateBinding(demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt}, rt.Account, rt.App, rt.Host, rt.DemoLifetime, fleet)
}

func (a *Service) demoWakeRefusal(rt registry.Route) error {
	if !rt.IsDemo() {
		return nil
	}
	if err := demoDataShape(rt); err != nil {
		return err
	}
	// Every demo spawn must traverse Task 3's agent policy hook, and every
	// wake must check the assigned box against its current instance record.
	fleet, _ := registry.FleetPlacement(rt.Region)
	if a.cfg.HostWrites.Enabled || a.BeforeExec == nil || identityFor(a.backend, rt) == nil ||
		a.Fleet.Mode != FleetWakeCheck || a.Fleet.Fleet != fleet || a.Fleet.Label == "" || a.Fleet.Record == nil {
		return errDemoData
	}
	return nil
}

func demoRecordMatches(rt registry.Route, rec *provision.Record) bool {
	return rec != nil && rec.Demo != nil && rec.Host == rt.Host && rec.Account == rt.Account &&
		rec.App == rt.App && rec.Region == rt.Region && !rec.Retired && !rec.HA && !rec.FleetBoxMoved &&
		rec.Move == nil && rec.Seed == nil && rec.Runtime == "" && rec.KindOrDefault() == "instance" &&
		rec.HibernateOrDefault() && rec.Role == "" && len(rec.Replicas) == 0 &&
		*rec.Demo == (demo.Descriptor{ID: rt.DemoID, Host: rt.DemoHost, Lifetime: rt.DemoLifetime, ExpiresAt: rt.DemoExpiresAt})
}

func retainDatabase(ctx context.Context, rt registry.Route, l Lease) (Rep, error) {
	if rt.IsDemo() {
		local, ok := l.(localDemoLease)
		if !ok {
			return nil, errDemoData
		}
		return local.KeepLocal(ctx)
	}
	return l.Replicate(ctx, rt.DBPath, replicationSyncInterval(rt.Replication))
}

// restoreDemoLocal never reads a replica. A create-only metadata marker in
// the existing files store records first initialization by demo ID. It has
// no database bytes or secrets. Missing local data after that marker is a
// failure unless a durable local pending file proves initialization can
// resume. Losing the disk also loses that proof, so replacement disks refuse.
func (b *ExecBackend) restoreDemoLocal(ctx context.Context, rt registry.Route) (bool, error) {
	if err := demoDataShape(rt); err != nil {
		return false, err
	}
	p := b.pathsFor(rt)
	if p.layout != LayoutNested || rt.DBPath != p.dbPath || b.FilesStore == nil {
		return false, errDemoData
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	dir, base, err := splitDBPath(p.dbPath)
	if err != nil {
		return false, err
	}
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	pendingName := base + ".demo-init-pending"
	proof := rt.DemoID + "\n" + rt.Assigned + "\n"
	pending, absent, err := instancefs.ReadBeneathLimitOrAbsent(dir, pendingName, int64(len(proof)))
	if err != nil {
		return false, err
	}
	ready := !absent && string(pending) == proof
	if !absent && len(pending) != 0 && !ready {
		return false, errDemoData
	}
	f, err := instancefs.OpenBeneath(dir, base, os.O_RDONLY, 0)
	if err == nil {
		st, serr := f.Stat()
		f.Close()
		if serr != nil {
			return false, serr
		}
		if !st.Mode().IsRegular() || st.Size() == 0 {
			return false, errDemoData
		}
		if err = b.startAllowed(rt, true, false); err != nil {
			return false, err
		}
		if !absent {
			if !ready {
				return false, errDemoData
			}
			if err = finishDemoInit(dir, pendingName); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Served data and a different assignment still refuse before any bucket
	// request. A matching pending initialization may resume its own assignment.
	if rt.GoodVersion != "" {
		return false, errDemoData
	}
	if marker, missing, merr := readAssignedMarker(dir, base); merr != nil {
		return false, merr
	} else if !missing && (!ready || marker != rt.Assigned) {
		return false, errDemoData
	}
	if err = b.startAllowed(rt, false, false); err != nil {
		return false, err
	}
	// An empty pending file precedes the first GET, but grants no retry.
	// Only a confirmed missing remote marker grants the proof saved before
	// PUT. Otherwise a failed GET after disk loss could authorize reseeding.
	if absent {
		if err = writeDurable(dir, pendingName, nil); err != nil {
			return false, err
		}
	}
	key := path.Join(b.Cfg.hibernatePrefix(rt.Host), "demo-initialized", rt.DemoID+".json")
	if _, _, err = b.FilesStore.Get(ctx, key); err == nil {
		if !ready {
			return false, errDemoData
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	} else {
		if err = writeDurable(dir, pendingName, []byte(proof)); err != nil {
			return false, err
		}
		// Read back before placement. An ambiguous PUT or failed read-back
		// leaves the local proof for a later wake under the same assignment.
		if _, err = b.FilesStore.Put(ctx, key, []byte(`{"initialized":true}`), ""); err != nil {
			return false, err
		}
		if _, _, err = b.FilesStore.Get(ctx, key); err != nil {
			return false, err
		}
	}
	if err = b.establishAssignment(rt, p.dbPath); err != nil {
		return false, err
	}
	if err = b.placeEmptyDB(ctx, rt); err != nil {
		return false, fmt.Errorf("%w: %v", errDemoData, err)
	}
	if err = finishDemoInit(dir, pendingName); err != nil {
		return false, err
	}
	return true, nil
}

// finishDemoInit syncs the placed database's directory before removing the
// pending proof, then syncs the removal before any process may start.
func finishDemoInit(dir, pendingName string) error {
	if err := durableSync(dir); err != nil {
		return err
	}
	if err := instancefs.RemoveBeneath(dir, pendingName); err != nil {
		return err
	}
	return durableSync(dir)
}
