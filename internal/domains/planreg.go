package domains

import (
	"context"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// appRegistry is every registry call the apps steps of a domains pass make
// (reconcileApps: 1c, 1b, 1d, 2, 3). *registry.Registry satisfies it; a
// recordingRegistry stands in for it when the steps run as a plan.
type appRegistry interface {
	List() ([]registry.Route, error)
	Upsert(registry.Route) error
	Delete(host string) error
	DeleteIfUnchanged(registry.Route) (bool, error)
	SetAccount(host, acct string) error
	ImportJournals() ([]registry.ImportJournal, error)
}

var _ appRegistry = (*registry.Registry)(nil)

// recordingRegistry answers reads from the registry it wraps and records
// every mutation instead of applying it. Each mutation reports success, so
// the steps go on exactly as the live pass would after a write that landed.
type recordingRegistry struct {
	reg       appRegistry
	mutations []string
}

func (r *recordingRegistry) List() ([]registry.Route, error) { return r.reg.List() }

func (r *recordingRegistry) ImportJournals() ([]registry.ImportJournal, error) {
	return r.reg.ImportJournals()
}

func (r *recordingRegistry) Upsert(rt registry.Route) error {
	r.mutations = append(r.mutations, "upsert "+rt.Host)
	return nil
}

func (r *recordingRegistry) Delete(host string) error {
	r.mutations = append(r.mutations, "delete "+host)
	return nil
}

func (r *recordingRegistry) DeleteIfUnchanged(rt registry.Route) (bool, error) {
	r.mutations = append(r.mutations, "delete-if-unchanged "+rt.Host)
	return true, nil
}

func (r *recordingRegistry) SetAccount(host, acct string) error {
	r.mutations = append(r.mutations, "set-account "+host+" "+acct)
	return nil
}

// Mutations is every mutation recorded so far, in the order the steps made
// them.
func (r *recordingRegistry) Mutations() []string { return slices.Clone(r.mutations) }

// planApps runs the apps steps as a plan: the same code as the live pass
// (reconcileApps) over a clone of routes, a recordingRegistry and a purge
// that records its request. It reads the registry and the bucket and writes
// neither, and it leaves the caller's routes as they were. No mutation means
// the live pass over the same inputs would change nothing. The steps change
// their slice in place, so a live pass after a plan lists the registry
// afresh rather than reusing anything the plan touched.
func planApps(ctx context.Context, s release.Store, reg appRegistry, cfg Config, keys []string, known map[string]bool, routes []registry.Route) (mutations []string, err error) {
	rec := &recordingRegistry{reg: reg}
	purge := func(_ context.Context, _ release.Store, acct, app string, _ time.Time) error {
		rec.mutations = append(rec.mutations, "purge "+acct+"/"+app)
		return nil
	}
	if err := reconcileApps(ctx, s, rec, cfg, keys, known, slices.Clone(routes), purge); err != nil {
		return nil, err
	}
	return rec.Mutations(), nil
}
