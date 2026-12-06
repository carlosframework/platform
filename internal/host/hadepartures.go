package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/awsterminations"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

var errDepartureScope = errors.New("ha_departure_scope_invalid")

// departuresPerStep bounds the scan passes one step runs (DR-5).
const departuresPerStep = 8

type LocalPolicy struct {
	Scope   hadeparture.Scope
	Pools   []string
	Denied  bool
	Inbound string
}

func CanAdopt(h provision.DepartureHost, p LocalPolicy) bool {
	if p.Denied || (h.Kind != "instance" && h.Kind != provision.SidecarKind) || !h.HA || h.Lifetime == "" || h.Placement != p.Scope.Placement {
		return false
	}
	if h.Kind == provision.SidecarKind {
		if h.SidecarPlacement != provision.PlacementAny && !(h.SidecarPlacement == provision.PlacementNoInbound && p.Inbound == provision.InboundNone) {
			return false
		}
	}
	if len(p.Pools) == 0 {
		return h.Pool == ""
	}
	return slices.Contains(p.Pools, h.Pool)
}

type RescanResult struct {
	Inventory           provision.InventorySnapshot
	EvidenceAt          time.Time
	Finished            bool
	Matches, Unresolved int
}

func CanCompleteDeparture(r RescanResult) bool {
	return r.Finished && r.Matches == 0 && r.Unresolved == 0 && r.Inventory.FreshAfter(r.EvidenceAt)
}
func departureCoverageGap(h provision.DepartureHost, s hadeparture.Scope) bool {
	return h.Kind == "sidecar" && !h.HA && h.Placement == s.Placement
}

// DepartureConfig wires the HA departure controller. Its Inventory's Records
// from an incomplete snapshot (a filtered Reconcile judged only some
// instance records) may still hold hosts seen since the last full pass that
// have since gone: step's read with no NewReader looks only at sidecar
// hosts, and any other consumer of Records must gate on FreshAfter /
// Complete first.
type DepartureConfig struct {
	Admitted          func() bool
	BeginWork         func(context.Context) (context.Context, func(), bool)
	Registry          *registry.Registry
	OpenStore         func(context.Context) (release.Store, error)
	NewReader         func(context.Context, string) (DepartureLockReader, error)
	Prefix            func(string) string
	Adopt             func(context.Context, provision.DepartureHost, registry.HADeparture, hafresh.View) (activator.AdoptResult, error)
	ValidateSuccessor func(context.Context, string, string) (bool, error)
	Identities        *departureIdentities
	Confirmer         *termfence.Confirmer
	Cache             *termfence.ProofCache
	ProofStore        func(context.Context, string, string) (termfence.ProofStore, error)
	Self              hadeparture.Box
	DeploymentBucket  string
	Inventory         func() provision.InventorySnapshot
	RequestInventory  func(context.Context, time.Time)
	Policy            func() LocalPolicy
	Invalidate        func(string, string)
	Now               func() time.Time
	Logf              func(string, ...any)
	// Pending is the B4 scan-page entry. A nil entry retains all work.
	Pending      func(context.Context, registry.HADeparture, provision.InventorySnapshot) error
	Page         func(context.Context, registry.HADeparture, []provision.DepartureHost) error
	PageIdentity func(context.Context, registry.HAPendingTermination, string) error
	// TrashRetired is release.TrashRetired over the deployment bucket with
	// this box's release key (#1192). Nil never discharges a host.
	TrashRetired func(ctx context.Context, account, app string) (bool, error)
}
type Controller struct {
	telemetry  departureTelemetry
	cfg        DepartureConfig
	consumer   *hadeparture.Consumer
	mu         sync.Mutex
	view       hadeparture.DepartureView
	wake       chan struct{}
	peerOffset int
	scanMu     sync.Mutex
	receiptMu  sync.Mutex
	receipts   map[string]string
	evidence   map[string]bool
	suspects   map[string]bool
	notices    map[string]time.Time

	lockListings map[string]departureLockListing
}

func NewController(cfg DepartureConfig) (*Controller, error) {
	if cfg.Registry == nil || cfg.Identities == nil || cfg.Confirmer == nil || cfg.Cache == nil || cfg.Inventory == nil || cfg.Policy == nil || cfg.DeploymentBucket == "" || !boxid.ValidBox(cfg.Self.Ref) || !departureCloud(cfg.Self).Complete() {
		return nil, &hadeparture.InitError{Stage: "dependencies", Err: errDepartureScope}
	}
	c := &Controller{cfg: cfg, wake: make(chan struct{}, 1), evidence: map[string]bool{}}
	c.consumer = hadeparture.NewConsumer(func(ctx context.Context) error { _, err := cfg.Registry.TerminationInbox(ctx, c.now(), 1); return err }, c.record, c.work)
	c.consumer.OnRetry = func() { c.notice("receive", "Termination recovery is retrying after a queue error.") }
	c.consumer.OnInitRetry = func(stage string) { c.notice("init", "Termination recovery has not started: %s.", stage) }
	c.consumer.OnRecordRetry = func() { c.notice("record", "ha_departure_retry code=record") }
	c.consumer.OnStopped = func() {
		c.logf("Termination recovery has stopped. Pending recovery will resume when the box starts again.")
	}
	return c, nil
}
func (c *Controller) notice(code, format string, args ...any) {
	c.telemetry.mu.Lock()
	c.telemetry.sample.Error = code
	c.telemetry.mu.Unlock()
	c.mu.Lock()
	if c.notices == nil {
		c.notices = map[string]time.Time{}
	}
	now := c.now()
	last, ok := c.notices[code]
	if ok && now.Sub(last) < time.Hour {
		c.mu.Unlock()
		return
	}
	c.notices[code] = now
	c.mu.Unlock()
	c.logf(format, args...)
}

func departureCloud(b hadeparture.Box) boxid.Cloud {
	return boxid.Cloud{Provider: "aws", Account: b.Account, Region: b.Scope.CloudRegion, InstanceID: b.InstanceID}
}
func (c *Controller) now() time.Time {
	if c.cfg.Now != nil {
		return c.cfg.Now()
	}
	return time.Now()
}
func (c *Controller) logf(f string, args ...any) {
	if c.cfg.Logf != nil {
		c.cfg.Logf(f, args...)
	} else {
		log.Printf(f, args...)
	}
}
func (c *Controller) Start(ctx context.Context, makeQueue func(context.Context) (hadeparture.Queue, error)) (hadeparture.Lifecycle, error) {
	life, err := c.consumer.Start(ctx, makeQueue)
	if err != nil {
		c.logf("Termination recovery has not started: %s.", "initialization")
		return life, err
	}
	return life, nil
}
func (c *Controller) record(ctx context.Context, m hadeparture.Message) error {
	iid, err := awsterminations.Hint(m.Body, departureCloud(c.cfg.Self))
	if err != nil {
		if !c.admitted() {
			return c.cfg.Registry.RecordTermination(ctx, m.ID, m.Body, c.now())
		}
		if m.Receipt != "" {
			ctx, done, ok := c.beginWork(ctx)
			if !ok {
				return nil
			}
			defer done()
			return c.consumer.DeleteReceipt(ctx, m.Receipt)
		}
		return nil
	}
	c.receiptMu.Lock()
	if c.receipts == nil {
		c.receipts = map[string]string{}
	}
	if len(c.receipts) >= 1024 {
		for k := range c.receipts {
			delete(c.receipts, k)
			break
		}
	}
	if m.Receipt != "" {
		c.receipts[iid] = m.Receipt
	}
	c.receiptMu.Unlock()
	if c.admitted() && c.cfg.Identities != nil {
		if o, ok, e := c.cfg.Identities.Resolve(ctx, "", iid); e == nil && ok {
			if d, e := c.cfg.Registry.Departure(ctx, departureID(c.cfg.DeploymentBucket, o.Box)); e == nil && d.Phase == "complete" {
				return c.ackDeparture(ctx, d)
			}
		}
	}
	return c.cfg.Registry.ParkTermination(ctx, registry.HAPendingTermination{Account: c.cfg.Self.Account, Region: c.cfg.Self.Scope.CloudRegion, IID: iid, ReceivedAt: c.now()}, "")
}
func departureID(bucket string, b hadeparture.Box) string {
	raw, _ := json.Marshal([]string{bucket, b.Account, b.Scope.CloudRegion, b.Ref, b.InstanceID, b.RecordSHA256})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}
func (c *Controller) Enqueue(ctx context.Context, box hadeparture.BoxObservation) error {
	return c.enqueue(ctx, box, "")
}
func (c *Controller) enqueue(ctx context.Context, box hadeparture.BoxObservation, inbox string) (result error) {
	began := time.Now()
	defer func() {
		code := "enrolled"
		if result != nil {
			code = "deferred"
		}
		c.telemetry.confirmation(c, box.Box.Ref, box.Box.InstanceID, departureID(c.cfg.DeploymentBucket, box.Box), code, time.Since(began))
	}()

	bound, ok, err := c.cfg.Identities.Resolve(ctx, box.Box.Ref, box.Box.InstanceID)
	if err != nil {
		return err
	}
	if !ok || !bound.Known || bound.PlacementNull || !box.Known || box.PlacementNull || bound.Box != box.Box || bound.Box.Scope != c.cfg.Self.Scope || bound.Box.Account != c.cfg.Self.Account || bound.Box.InstanceID == c.cfg.Self.InstanceID {
		return errDepartureScope
	}
	identity, err := c.cfg.Identities.Proof(ctx, bound.Box.Ref, bound.Box.InstanceID)
	if err != nil {
		return err
	}
	if c.cfg.ProofStore == nil {
		return errDepartureScope
	}
	api, err := c.cfg.ProofStore(ctx, identity.Bucket(), identity.Evidence().Cloud.Region)
	if err != nil {
		return err
	}
	proof, found, readErr := c.cfg.Cache.Load(ctx, api, identity)
	if !found || readErr != nil {
		proof, err = c.cfg.Confirmer.PersistTermination(ctx, api, identity, c.cfg.Self.Ref, c.cfg.Cache)
		if err != nil {
			return errors.Join(readErr, err)
		}
	}
	raw, _ := json.Marshal(proof)
	d := registry.HADeparture{Departure: hadeparture.Departure{ID: departureID(c.cfg.DeploymentBucket, bound.Box), Box: bound.Box, EdgesKey: bound.EdgesKey, EdgesETag: bound.EdgesETag, ObservedAt: c.now()}, ProofKey: identity.Key(), ProofDigest: fmt.Sprintf("%x", sha256.Sum256(raw))}
	if err = c.cfg.Registry.EnrollDeparture(ctx, d, inbox); err != nil {
		return err
	}
	if c.cfg.Invalidate != nil {
		c.cfg.Invalidate(bound.Box.Ref, bound.Box.InstanceID)
	}
	return nil
}
func (c *Controller) confirmed(ctx context.Context, iid string) error {
	box, ok, err := c.cfg.Identities.Resolve(ctx, "", iid)
	// Unbound peers retain live-EC2 takeover without departure enrollment.
	if errors.Is(err, errDepartureIdentity) || (err == nil && (!ok || !box.Known || box.PlacementNull)) {
		return nil
	}
	if err != nil {
		return err
	}
	return c.Enqueue(ctx, box)
}
func (c *Controller) Suspect(ref string) {
	if !boxid.ValidBox(ref) || ref == c.cfg.Self.Ref {
		return
	}
	c.mu.Lock()
	if c.suspects == nil {
		c.suspects = map[string]bool{}
	}
	if len(c.suspects) < 1024 {
		c.suspects[ref] = true
	}
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}
func (c *Controller) Tick(_ context.Context, v hadeparture.DepartureView) error {
	v.Peers = slices.Clone(v.Peers)
	c.mu.Lock()
	c.view = v
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return nil
}
func (c *Controller) work(ctx context.Context) error {
	started := c.consumer.Started()
	timer := time.NewTicker(30 * time.Second)
	defer timer.Stop()
	lastStep := time.Time{}
	for {
		// Replay is independent of the edge's first usable snapshot.
		if time.Since(lastStep) >= 30*time.Second {
			lastStep = time.Now()
			if err := c.step(ctx); err != nil && ctx.Err() == nil {
				c.notice("journal", "ha_departure_retry code=journal")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-started:
			c.telemetry.mu.Lock()
			c.telemetry.sample.Error = ""
			c.telemetry.mu.Unlock()
			c.logf("Termination recovery is running.")
			started = nil
		case <-timer.C:
		case <-c.wake:
		}
	}
}
func (c *Controller) step(ctx context.Context) error {
	ctx, done, ok := c.beginWork(ctx)
	if !ok {
		return nil
	}
	defer done()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	c.mu.Lock()
	v := c.view
	c.mu.Unlock()
	c.mu.Lock()
	refs := make([]string, 0, len(c.suspects))
	for ref := range c.suspects {
		refs = append(refs, ref)
	}
	slices.Sort(refs)
	if len(refs) > 32 {
		refs = refs[:32]
	}
	for _, ref := range refs {
		delete(c.suspects, ref)
	}
	c.mu.Unlock()
	for _, ref := range refs {
		o, known, e := c.cfg.Identities.Resolve(ctx, ref, "")
		if e == nil && known {
			if due, e := c.cfg.Registry.ClaimHAConfirmation(ctx, ref, c.now()); e == nil && due {
				_, _ = c.cfg.Confirmer.Terminated(ctx, o.Box.InstanceID)
			}
		}
	}
	observations := append([]hadeparture.BoxObservation{v.Self}, v.Peers...)
	// Rotate the bounded identity/suspicion page; no fold lock spans I/O.
	if len(observations) > 0 {
		for n := 0; n < min(32, len(observations)); n++ {
			o := observations[(c.peerOffset+n)%len(observations)]
			if !o.Known || o.PlacementNull {
				continue
			}
			bound, err := c.cfg.Identities.Observe(ctx, o)
			if err != nil {
				continue
			}
			if bound.Box.Ref == c.cfg.Self.Ref || o.PublishedAt.IsZero() || o.PublishedAt.After(c.now().Add(time.Minute)) {
				continue
			}
			if v.Self.Known && !v.Self.PlacementNull && v.Self.Box.Scope == c.cfg.Self.Scope && c.now().Sub(o.PublishedAt) > 15*time.Minute {
				if due, err := c.cfg.Registry.ClaimHAConfirmation(ctx, bound.Box.Ref, c.now()); err == nil && due {
					_, _ = c.cfg.Confirmer.Terminated(ctx, bound.Box.InstanceID)
				}
			}
		}
		c.peerOffset = (c.peerOffset + min(32, len(observations))) % len(observations)
	}
	rows, err := c.cfg.Registry.TerminationInbox(ctx, time.Unix(0, 1<<63-1), 32)
	if err != nil {
		return err
	}
	// Normalize old inboxes in bounded pages, including rows whose retry is later.
	for _, row := range rows {
		iid, e := awsterminations.Hint(row.Body, departureCloud(c.cfg.Self))
		if e != nil {
			if e = c.cfg.Registry.RejectTermination(ctx, row.Key); e != nil {
				return e
			}
			continue
		}
		if e = c.cfg.Registry.ParkTermination(ctx, registry.HAPendingTermination{Account: c.cfg.Self.Account, Region: c.cfg.Self.Scope.CloudRegion, IID: iid, ReceivedAt: row.ReceivedAt}, row.Key); e != nil {
			return e
		}
	}
	hints, err := c.cfg.Registry.PendingTerminations(ctx, c.now(), 32)
	if err != nil {
		return err
	}
	unknown := false
	for _, h := range hints {
		_, known, e := c.cfg.Identities.Resolve(ctx, "", h.IID)
		if e != nil || !known {
			unknown = true
		}
	}
	complete := false
	var started time.Time
	var blocked []string
	if unknown {
		complete, started, err = c.cfg.Identities.Walk(ctx)
		if err == nil && complete {
			w, e := c.cfg.Registry.LoadHAIdentityWalk(ctx)
			if e != nil {
				return e
			}
			blocked = w.LastBlocked
		}
	}
	for _, h := range hints {
		o, known, e := c.cfg.Identities.Resolve(ctx, "", h.IID)
		code := "identity_unbound"
		once := false
		if e == nil && known && (!o.Known || o.PlacementNull) {
			// The identity is bound but this box never observed the member's
			// edges record (it was gone before the observation was saved).
			// Only an observation can change that, so page once, not hourly.
			// The member is not declared gone here; see ops ha-departures forget.
			code, once = "evidence_no_observation", true
			e = errDepartureScope
		} else if e == nil && known {
			e = c.enqueue(ctx, o, "")
			code = "evidence"
		}
		if e == nil && known {
			if e = c.cfg.Registry.RemovePendingTermination(ctx, h); e != nil {
				return e
			}
			continue
		}
		if e == nil && !known && complete && !h.ReceivedAt.After(started) && !c.cfg.Identities.walkBlocks(blocked, h.IID) {
			if e = c.ackIID(ctx, h.IID); e != nil {
				return e
			}
			if e = c.cfg.Registry.RemovePendingTermination(ctx, h); e != nil {
				return e
			}
			continue
		}
		onceCode := ""
		var page bool
		if once {
			// Only an older registry server's refusal (ErrHAJournal) falls back
			// to the hourly retry; any other failure must not overwrite a
			// delivered marker, so it fails the pass.
			page, e = c.cfg.Registry.RetryPendingTerminationOnce(ctx, h, c.now(), code)
			switch {
			case e == nil:
				onceCode = code
			case !errors.Is(e, registry.ErrHAJournal):
				return e
			}
		}
		if onceCode == "" {
			if page, e = c.cfg.Registry.RetryPendingTermination(ctx, h, c.now(), code); e != nil {
				return e
			}
		}
		if page {
			count, e := c.cfg.Registry.PendingTerminationCount(ctx)
			if e != nil {
				return e
			}
			code = fmt.Sprintf("%s count=%d", code, count)
			if ref, iid, replacements := c.cfg.Identities.pendingReplacement(); replacements > 0 {
				code += fmt.Sprintf(" identity_replacement_ref=%s replacement_iid=%s replacement_count=%d", ref, iid, replacements)
			}
			c.logf("ha_departure_pending code=%s sample_iid=%s", code, h.IID)
			if c.cfg.PageIdentity != nil {
				if e = c.cfg.PageIdentity(ctx, h, code); e != nil {
					c.logf("ha_departure_page code=failed iid=%s error=%v", h.IID, e)
				} else if onceCode != "" {
					if e = c.cfg.Registry.MarkPendingTerminationPaged(ctx, h, onceCode); e != nil {
						return e
					}
				}
			}
		}
	}
	if ref, iid, count := c.cfg.Identities.pendingReplacement(); count > 0 {
		page, e := c.cfg.Registry.ClaimHAIdentityPage(ctx, c.now())
		if e != nil {
			return e
		}
		if page {
			code := fmt.Sprintf("identity_replacement ref=%s count=%d", ref, count)
			h := registry.HAPendingTermination{Account: c.cfg.Self.Account, Region: c.cfg.Self.Scope.CloudRegion, IID: iid}
			c.logf("ha_departure_pending code=%s sample_iid=%s", code, iid)
			if c.cfg.PageIdentity != nil {
				if e = c.cfg.PageIdentity(ctx, h, code); e != nil {
					c.logf("ha_departure_page code=failed ref=%s iid=%s error=%v", ref, iid, e)
				}
			}
		}
	}
	if c.cfg.NewReader != nil {
		// DR-5: scan every due departure in this step (at most
		// departuresPerStep), so departures never take turns across steps.
		// Each pass reserves its departure first, so the loop advances.
		// One departure's error does not hold the others. A pass that
		// reserved its departure (even one that then waits, say for
		// inventory) moves its next attempt; a pass that did not reserve
		// (not admitted) leaves the same row due, and the loop stops.
		var errs error
		var last registry.HADeparture
		for i := range departuresPerStep {
			due, err := c.cfg.Registry.PendingDepartures(ctx, c.now(), 1)
			if err != nil || len(due) == 0 || ctx.Err() != nil {
				return errors.Join(errs, err)
			}
			if i > 0 && due[0].ID == last.ID && due[0].NextAttempt.Equal(last.NextAttempt) {
				break
			}
			last = due[0]
			_, err = c.ScanPass(ctx)
			errs = errors.Join(errs, err)
		}
		return errs
	}
	pending, err := c.cfg.Registry.PendingDepartures(ctx, c.now(), 1)
	if err != nil {
		return err
	}
	for _, d := range pending {
		if !c.evidence[d.ID] {
			o, known, e := c.cfg.Identities.Resolve(ctx, d.Box.Ref, d.Box.InstanceID)
			if e == nil && !known {
				e = errDepartureIdentity
			}
			if e == nil {
				e = c.Enqueue(ctx, o)
			}
			if e == nil {
				d.ObservedAt = c.now()
				e = c.cfg.Registry.ReobserveDeparture(ctx, d.ID, d.ObservedAt)
			}
			if e != nil {
				_, e = c.cfg.Registry.RetryDeparture(ctx, d.ID, c.now(), c.now().Add(30*time.Second), "resume_evidence", false)
				if e != nil {
					return e
				}
				continue
			}
			c.evidence[d.ID] = true
		}
		inv := c.cfg.Inventory()
		gap := false
		var blockers []provision.DepartureHost
		for _, h := range inv.Records {
			if departureCoverageGap(h, d.Box.Scope) {
				gap = true
				blockers = append(blockers, h)
			}
		}
		code := "pending"
		if gap {
			code = "blocked_host"
		}
		// B4 may still import supported hosts from an incomplete departure.
		if c.cfg.Pending != nil {
			if err = c.cfg.Pending(ctx, d, inv); err != nil {
				code = "scan_retry"
			}
		}
		page, e := c.cfg.Registry.RetryDeparture(ctx, d.ID, c.now(), c.now().Add(30*time.Second), code, gap)
		if e != nil {
			return e
		}
		if page {
			c.logf("ha_departure_blocked id=%s code=legacy_sidecar", d.ID)
			if c.cfg.Page != nil {
				if err = c.cfg.Page(ctx, d, blockers); err != nil {
					c.logf("ha_departure_page code=failed id=%s iid=%s error=%v", d.ID, d.Box.InstanceID, err)
				}
			}
		}
	}
	return nil
}

func (c *Controller) ackIID(ctx context.Context, iid string) error {
	ctx, done, ok := c.beginWork(ctx)
	if !ok {
		return errDeparturePending
	}
	defer done()
	c.receiptMu.Lock()
	receipt := c.receipts[iid]
	c.receiptMu.Unlock()
	if receipt == "" {
		return nil
	}
	if c.consumer == nil {
		return errDeparturePending
	}
	if err := c.consumer.DeleteReceipt(ctx, receipt); err != nil {
		return err
	}
	c.receiptMu.Lock()
	if c.receipts[iid] == receipt {
		delete(c.receipts, iid)
	}
	c.receiptMu.Unlock()
	return nil
}
func (c *Controller) ackDeparture(ctx context.Context, d registry.HADeparture) error {
	current, err := c.cfg.Registry.Departure(ctx, d.ID)
	if err != nil {
		return err
	}
	if current.Phase != "complete" {
		return errDeparturePending
	}
	return c.ackIID(ctx, d.Box.InstanceID)
}

func (c *Controller) admitted() bool { return c.cfg.Admitted == nil || c.cfg.Admitted() }
func (c *Controller) beginWork(ctx context.Context) (context.Context, func(), bool) {
	if ctx.Err() != nil || !c.admitted() {
		return ctx, func() {}, false
	}
	if c.cfg.BeginWork != nil {
		return c.cfg.BeginWork(ctx)
	}
	return ctx, func() {}, true
}
