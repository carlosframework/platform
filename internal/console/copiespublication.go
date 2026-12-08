package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Admission is bound to the app found by the authenticated request, before
// uploads or lock waits. An app recreated under the same name is different.
type copiesAdmissionKey struct{}
type copiesAdmission struct {
	account     int64
	app         string
	incarnation AppIncarnation
	valid       bool
	captureErr  error
}

type copiesHeldKey struct{}

// The prospective release participates in destination readiness before its
// first record exists in the app inventory.
type copiesRootfsCreateKey struct{}
type copiesHeld struct {
	account int64
	app     string
}

func (s *Server) captureCopiesAdmission(r *http.Request, acct *Account, app string) {
	if readOnlyMethod(r.Method) {
		return
	}
	inc, ok, err := s.store.AppIncarnationContext(r.Context(), acct.ID, app)
	*r = *r.WithContext(context.WithValue(r.Context(), copiesAdmissionKey{}, copiesAdmission{acct.ID, app, inc, ok, err}))
}

func copiesUnavailable() *doorRefusal {
	return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: copiesUnread}
}

// copiesRetryAfter is the seconds a copies 503 asks a client to wait.
const copiesRetryAfter = 5

// writeDoorRefusal writes ref, with Retry-After on a 503: its own wait, or
// copiesRetryAfter.
func writeDoorRefusal(w http.ResponseWriter, ref *doorRefusal) {
	if ref.Status == http.StatusServiceUnavailable {
		after := ref.haCapacityRetryAfter
		if after <= 0 {
			after = copiesRetryAfter
		}
		w.Header().Set("Retry-After", strconv.Itoa(after))
	}
	jsonError(w, ref.Status, ref.Msg)
}

func (s *Server) copiesStillApp(ctx context.Context, acct *Account, app string) *doorRefusal {
	admitted, present := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	if !present {
		return nil
	} // Internal callers capture at their mutation boundary.
	if admitted.captureErr != nil {
		return copiesUnavailable()
	}
	inc, ok, err := s.store.AppIncarnationContext(ctx, acct.ID, app)
	if err != nil {
		return copiesUnavailable()
	}
	if !admitted.valid || admitted.account != acct.ID || admitted.app != app || !ok || inc != admitted.incarnation {
		return &doorRefusal{Status: http.StatusConflict, Msg: copiesUnread}
	}
	return nil
}

// beginCopiesMutation takes the existing app lock. A nested publication may
// join only through this context, whose lifetime ends before unlock.
func (s *Server) beginCopiesMutation(ctx context.Context, acct *Account, app string) (context.Context, func(), *doorRefusal) {
	if held, ok := ctx.Value(copiesHeldKey{}).(copiesHeld); ok && held == (copiesHeld{acct.ID, app}) {
		return ctx, func() {}, s.copiesStillApp(ctx, acct, app)
	}
	if _, ok := ctx.Value(copiesAdmissionKey{}).(copiesAdmission); !ok {
		inc, live, err := s.store.AppIncarnationContext(ctx, acct.ID, app)
		ctx = context.WithValue(ctx, copiesAdmissionKey{}, copiesAdmission{acct.ID, app, inc, live, err})
	}
	unlockApp := s.lockApp(acct.Sqid, app)
	unlockName := s.store.lockAppNames(appNameKey{acct.ID, app})
	unlock := func() { unlockName(); unlockApp() }
	if ref := s.copiesStillApp(ctx, acct, app); ref != nil {
		unlock()
		return ctx, func() {}, ref
	}
	if memoOf(ctx, "copies-config:"+acct.Sqid+"/"+app) == nil {
		ctx = withWriteMemo(ctx)
	}
	return context.WithValue(ctx, copiesHeldKey{}, copiesHeld{acct.ID, app}), unlock, nil
}

type copiesConfig struct {
	manifest appconfig.Manifest
	explicit bool
}

// P7: one default-bundle GET, under the app lock, shared by all checks in
// this mutation. Explicit copies:1 preserves the retirement obligation.
func (s *Server) copiesDefault(ctx context.Context, acct, app string) (copiesConfig, error) {
	return memoize(ctx, "copies-config:"+acct+"/"+app, func() (copiesConfig, error) {
		var out copiesConfig
		if s.cfg.Releases == nil {
			return out, os.ErrNotExist
		}
		raw, _, err := s.cfg.Releases.Get(ctx, appconfig.Key(acct, app))
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if err = json.Unmarshal(raw, &out.manifest); err != nil {
			return out, err
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(raw, &fields); err != nil {
			return out, err
		}
		_, out.explicit = fields["copies"]
		if out.manifest.Schema > appconfig.MaxSchema {
			return out, errors.New(copiesUnread)
		}
		return out, nil
	})
}

func safeCopiesTarget(m *release.Manifest) bool { return m != nil && m.Stateless && !m.Hibernate }

// target is a canonical manifest already read by the door; otherwise load
// the named version only for opted-in apps. Ship retains stateful artifacts.
func (s *Server) copiesPublicationRefusal(ctx context.Context, acct *Account, app string, target *release.Manifest, ver string, ship bool) *doorRefusal {
	if ship && target != nil && !target.Hibernate {
		return nil
	}
	cfg, err := s.copiesDefault(ctx, acct.Sqid, app)
	if err == nil && !cfg.explicit {
		return nil
	}
	if target == nil && ver != "" {
		target, _ = memoize(ctx, "stateless-manifest:"+release.ManifestKey(acct.Sqid, app, ver), func() (*release.Manifest, error) {
			return release.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app, ver)
		})
	}
	if err != nil {
		if safeCopiesTarget(target) {
			return nil
		}
		return copiesUnavailable()
	}
	if target == nil {
		return copiesUnavailable()
	}
	return s.copiesRefusal(ctx, acct, app, appconfig.CopiesOf(&cfg.manifest), target)
}

// The caller already holds the record writer's app lock. The proposed
// record is checked before a create allocation or any record write.
func (s *Server) copiesRecordRefusal(ctx context.Context, acct *Account, rec provision.Record, create bool) *doorRefusal {
	if ref := s.copiesStillApp(ctx, acct, rec.App); ref != nil {
		return ref
	}
	cfg, err := s.copiesDefault(ctx, rec.Account, rec.App)
	if err == nil && !cfg.explicit {
		return nil
	}
	configErr := err
	n := appconfig.CopiesOf(&cfg.manifest)
	if create && configErr != nil {
		// R13 closed up front fails closed: a create that cannot read the
		// app's count might be one into copies above 1 (503, Retry-After).
		return copiesUnavailable()
	}
	if create && n > 1 {
		// R13 closed up front: an instance born into copies above 1 would
		// have no successful deploy behind it (SR-4-C78).
		return &doorRefusal{Status: http.StatusConflict, Msg: copiesCreateAtCopies}
	}
	if n > 1 {
		if rec.Demo != nil || (s.cfg.Demo.Fleet != "" && rec.Region == registry.PlacementTarget(s.cfg.Demo.Fleet)) || !rec.DerivesPaths() || rec.HA || rec.Role != "" || rec.Pool != "" || len(rec.Replicas) != 0 {
			return &doorRefusal{Status: http.StatusConflict, Msg: copiesManaged}
		}
		if rec.Move != nil || rec.Seed.BlocksRun() {
			return &doorRefusal{Status: http.StatusConflict, Msg: copiesMoving}
		}
	}
	ver := rec.Pin
	if ver == "" {
		head, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, rec.Account, rec.App, rec.Channel)
		if err != nil || head == nil {
			return copiesUnavailable()
		}
		ver = head.Version
	}
	target, err := release.AuthorizedManifest(ctx, s.cfg.Releases, s.cfg.ReleasePub, rec.Account, rec.App, ver)
	if err != nil {
		return copiesUnavailable()
	}
	if rec.Runtime != provision.RuntimeRootfsV1 && (rec.Hibernate == nil || *rec.Hibernate) {
		cp := *target
		cp.Hibernate = true
		target = &cp
	}
	if configErr != nil {
		if safeCopiesTarget(target) {
			return nil
		}
		return copiesUnavailable()
	}
	return s.copiesRefusal(ctx, acct, rec.App, n, target)
}

// copiesCreateCheck is every create door's admission (copiesCreateChecked),
// plus the floor barrier for an app with a fleet-size requirement (web's
// fleet size or any process size, appFleetSizeAnswer.required) created on
// a fleet (#892 S2 P3, R11, review round 1; #1743): replicaFloorMu
// (lockFleetSizes) is taken after the caller's app, hostname and name
// locks, the barrier runs over the target fleet's boxes under it, and on
// success the returned unlock keeps it held until the caller has written
// the record, so a system publication below the floor and this create
// never both pass. The caller defers unlock; it is a no-op when nothing was
// locked, and nothing is held on an error.
func (s *Server) copiesCreateCheck(ctx context.Context, rec *provision.Record) (unlock func(), err error) {
	noop := func() {}
	admitted, ok := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	if !ok {
		return noop, nil
	}
	ctx = withAppPolicyMemo(ctx)
	acct := &Account{ID: admitted.account, Sqid: rec.Account}
	unlock = noop
	need, ref := s.appFleetRequirement(ctx, acct, rec.App)
	if ref != nil {
		return noop, &statelessSelectionError{ref}
	}
	sized := need.required()
	if _, toFleet := registry.FleetPlacement(rec.Region); sized && toFleet {
		unlock = s.lockFleetSizes()
	}
	if err := s.copiesCreateChecked(ctx, rec); err != nil {
		unlock()
		return noop, err
	}
	if ref := s.appTargetFloorBarrier(ctx, acct, rec.App, rec.Region); ref != nil {
		unlock()
		return noop, &statelessSelectionError{ref}
	}
	if hook := s.replicaFloorHooks.sizeLocked; hook != nil && sized {
		hook()
	}
	return unlock, nil
}

// copiesCreateCheckHolding is copiesCreateCheck for a door that already
// holds *hold (the host-claim create's copies mutation): on success the
// barrier's unlock joins it, released before it (the reverse of the order
// taken); on an error *hold is unchanged.
func (s *Server) copiesCreateCheckHolding(ctx context.Context, rec *provision.Record, hold *func()) error {
	unlockFloor, err := s.copiesCreateCheck(ctx, rec)
	if err != nil {
		return err
	}
	// An app with a process size (#1743, sizedCreate), under the same hold
	// as the serving judgement that follows. A host-claim console refuses
	// the process-size door, so its table is empty and this reads one row.
	if ref := s.sizedCreateRecord(ctx, rec); ref != nil {
		unlockFloor()
		return &statelessSelectionError{ref}
	}
	unlockCreate := *hold
	*hold = func() { unlockFloor(); unlockCreate() }
	return nil
}

func (s *Server) copiesCreateChecked(ctx context.Context, rec *provision.Record) error {
	// Only authenticated create contexts participate; internal recovery keeps
	// the admission attached to its durable allocation.
	admitted, ok := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	if !ok {
		return nil
	}
	// Every create door: an app with a fleet size gets a new instance only
	// where each box it can run on has room for that size (#892 S2 P7,
	// PS-2-C14), under the app lock the caller holds.
	if ref := s.appTargetRefusal(ctx, &Account{ID: admitted.account, Sqid: rec.Account}, rec.App, rec.Region); ref != nil {
		return &statelessSelectionError{ref}
	}
	cfg, err := s.copiesDefault(ctx, rec.Account, rec.App)
	if err == nil && !cfg.explicit {
		if ref := s.copiesStillApp(ctx, &Account{ID: admitted.account, Sqid: rec.Account}, rec.App); ref != nil {
			return &statelessSelectionError{ref}
		}
		return nil
	}
	configErr := err
	acct := &Account{ID: admitted.account, Sqid: rec.Account}
	if configErr == nil {
		acct, err = s.store.AccountBySqid(rec.Account)
		if err != nil || acct == nil {
			return &statelessSelectionError{copiesUnavailable()}
		}
	}
	if ref := s.copiesRecordRefusal(ctx, acct, *rec, true); ref != nil {
		return &statelessSelectionError{ref}
	}
	return nil
}

// Swap's existing CAS read supplies the count; no second config GET is needed.
//
// A born-HA app swaps one instance at a time (G6 Task 4): a concurrency
// above 1 is refused, from the ROW. 0 is "unchanged" and is not. ha_pool is
// fixed at the row's insert, and a name recreated since the door admitted
// it is refused by beginCopiesMutation's incarnation pin, so no store
// condition is needed.
func (s *Server) setCopiesSwapPolicy(ctx context.Context, acct *Account, app, swap string, concurrency int) (appconfig.SwapPolicy, error) {
	if concurrency > 1 {
		pool, _, err := s.store.AppHAPool(ctx, acct.ID, app)
		if err != nil {
			return appconfig.SwapPolicy{}, err
		}
		if pool != "" {
			return appconfig.SwapPolicy{}, &statelessSelectionError{&doorRefusal{Status: http.StatusBadRequest, Msg: haCopySwapConcurrency}}
		}
	}
	ctx, unlock, ref := s.beginCopiesMutation(ctx, acct, app)
	if ref != nil {
		return appconfig.SwapPolicy{}, &statelessSelectionError{ref}
	}
	defer unlock()
	return appconfig.SetSwapPolicy(ctx, s.cfg.Releases, acct.Sqid, app, swap, concurrency, func(m *appconfig.Manifest) error {
		if swap == appconfig.SwapHold {
			if ref := s.copiesRefusal(ctx, acct, app, appconfig.CopiesOf(m), &release.Manifest{Stateless: true, Swap: release.DemandHold}); ref != nil {
				return &statelessSelectionError{ref}
			}
		}
		return nil
	})
}

// A create already holds its app lock. Keep the name pinned through the
// record write too, in the same app-then-name order as publication.
func (s *Server) copiesCreateNameLock(ctx context.Context) func() {
	a, ok := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	if !ok {
		return func() {}
	}
	return s.store.lockAppNames(appNameKey{a.account, a.app})
}

func (s *Server) copiesChannelRefusal(ctx context.Context, acct *Account, app, channel string) *doorRefusal {
	cfg, err := s.copiesDefault(ctx, acct.Sqid, app)
	if err == nil && !cfg.explicit {
		return nil
	}
	head, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, channel)
	if err != nil || head == nil {
		return copiesUnavailable()
	}
	return s.copiesPublicationRefusal(ctx, acct, app, nil, head.Version, false)
}

// A sidecar cannot be introduced after the app passed the no-sidecars gate.
func (s *Server) copiesSidecarRefusal(ctx context.Context, account, app string) *doorRefusal {
	admitted, ok := ctx.Value(copiesAdmissionKey{}).(copiesAdmission)
	if !ok {
		return nil
	}
	cfg, err := s.copiesDefault(ctx, account, app)
	if err != nil {
		return copiesUnavailable()
	}
	if !cfg.explicit {
		return s.copiesStillApp(ctx, &Account{ID: admitted.account, Sqid: account}, app)
	}
	acct, err := s.store.AccountBySqid(account)
	if err != nil || acct == nil {
		return copiesUnavailable()
	}
	if ref := s.copiesStillApp(ctx, acct, app); ref != nil {
		return ref
	}
	return s.copiesRefusal(ctx, acct, app, appconfig.CopiesOf(&cfg.manifest), &release.Manifest{Stateless: true, Kind: "sidecar"})
}

func writeCopiesRefusal(w http.ResponseWriter, err error) bool {
	var selection *statelessSelectionError
	if !errors.As(err, &selection) {
		return false
	}
	jsonError(w, selection.ref.Status, selection.ref.Msg)
	return true
}

// No lock or config read for a non-hibernating artifact. The gate for a
// hibernating one runs after streaming and holds only validation + manifest.
func (s *Server) copiesShipManifestGate(acct *Account) release.ManifestGate {
	return func(ctx context.Context, target *release.Manifest) (context.Context, func(), error) {
		if !target.Hibernate {
			return ctx, func() {}, nil
		}
		held, unlock, ref := s.beginCopiesMutation(withWriteMemo(ctx), acct, target.App)
		if ref != nil {
			unlock()
			return ctx, func() {}, &statelessSelectionError{ref}
		}
		// Waiting for the app lock must not spend the publication budget.
		held, cancel := context.WithTimeout(held, configStoreTimeout)
		ref = s.copiesPublicationRefusal(held, acct, target.App, target, "", true)
		if ref != nil {
			unlock()
			cancel()
			return ctx, func() {}, &statelessSelectionError{ref}
		}
		return held, func() { unlock(); cancel() }, nil
	}
}

// The storage walk runs without an app/name lock or a live held-lock token.
// Re-read the count in a new memo and validate the already-prepared record;
// do not change its registered body while completing the claim.
func (s *Server) finishCopiesClaimCreate(w http.ResponseWriter, q *claimCreateRequest, acct *Account, app string) bool {
	defer objstore.TraceFrom(q.Context).Step("record")() // a private create's timing (#1653 Step 0)
	ctx, cancel := context.WithTimeout(withWriteMemo(q.Context), instanceStoreTimeout)
	defer cancel()
	ctx, unlock, ref := s.beginCopiesMutation(ctx, acct, app)
	if ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return false
	}
	defer unlock()
	var rec provision.Record
	if err := json.Unmarshal(q.Record.Body, &rec); err != nil {
		jsonError(w, http.StatusServiceUnavailable, copiesUnread)
		return false
	}
	if ref := s.judgeServing(ctx, acct.Sqid, app, servingChange{record: &rec}); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return false
	}
	if ref := s.copiesRecordRefusal(ctx, acct, rec, true); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return false
	}
	// The registered body is not changed here, so this only refuses: a
	// host-claim console labels nothing for a process size (sizedCreate).
	if ref := s.sizedCreate(ctx, acct, app, &rec, ""); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return false
	}
	previous := q.Context
	q.Context = ctx
	defer func() { q.Context = previous }()
	return s.finishClaimCreate(w, q)
}
