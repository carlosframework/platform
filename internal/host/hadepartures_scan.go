package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/boxid"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type DepartureLockReader interface {
	ReadLock(context.Context, string, string) (hafresh.View, error)
}

type departureLockLister interface {
	ListLocks(context.Context, string, string) (map[string]bool, error)
}

var errDeparturePending = errors.New("ha_departure_pending")

// MatchesDeparture never treats an unparsed owner or a partial marker as evidence.
func MatchesDeparture(v hafresh.View, deadRef, deadIID, life string) bool {
	ref, iid, ok := departureLockIdentity(v, life)
	return ok && ref == deadRef && iid == deadIID
}

func departureLockIdentity(v hafresh.View, life string) (string, string, bool) {
	if v.Absent || v.ETag == "" || v.Lock.Generation < 0 || v.Lock.ExpiresAt.IsZero() || life == "" {
		return "", "", false
	}
	if m := v.Lock.Release; m != nil {
		return m.Box, m.IID, m.V == 1 && m.Box != "" && m.IID != "" && m.Lifetime == life && v.Lock.Owner == hafresh.MarkerOwner(*m) && !v.Lock.ExpiresAt.After(time.Unix(0, 0))
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	return o.Ref, o.IID, ok && o.HA && o.IID != ""
}

// An unseen lock with a classified non-departed identity carries no duty for D.
// Previously matched hosts still require the strict successor checks below.
func unrelatedDepartureLock(v hafresh.View, ref, iid string) bool {
	if v.Absent || v.ETag == "" || v.Lock.Generation < 0 || v.Lock.ExpiresAt.IsZero() {
		return false
	}
	if m := v.Lock.Release; m != nil {
		valid := m.V == 1 && m.Box != "" && m.Lifetime != "" && v.Lock.Owner == hafresh.MarkerOwner(*m) && !v.Lock.ExpiresAt.After(time.Unix(0, 0))
		return valid && (m.Box != ref || m.IID != iid)
	}
	if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok {
		return !o.HA || o.IID == "" || o.Ref != ref || o.IID != iid
	}
	owner := v.Lock.Owner
	if strings.HasPrefix(owner, lease.TombstonePrefix) {
		return len(owner) > len(lease.TombstonePrefix)
	}
	if strings.HasPrefix(owner, "box/") || strings.HasPrefix(owner, "released/") || strings.Contains(owner, ";") {
		return false
	}
	pid, ok := strings.CutPrefix(owner, "pid-")
	if !ok {
		var host string
		host, pid, ok = strings.Cut(owner, ":")
		ok = ok && host != ""
	}
	n, err := strconv.Atoi(pid)
	return ok && err == nil && n > 0 && strconv.Itoa(n) == pid
}
func scanDigest(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func (c *Controller) ScanPass(ctx context.Context) (bool, error) {
	ctx, done, ok := c.beginWork(ctx)
	if !ok {
		return false, nil
	}
	defer done()
	c.scanMu.Lock()
	defer c.scanMu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, err := c.cfg.Registry.PendingDepartures(ctx, c.now(), 1)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	d := rows[0]
	// Reserve the next slot before I/O so one failing departure cannot starve peers.
	if _, err = c.cfg.Registry.RetryDeparture(ctx, d.ID, c.now(), c.now().Add(30*time.Second), "reserve", false); err != nil {
		return false, err
	}
	if d.Phase == "authority_complete" && c.evidence[d.ID] || d.Phase == "edges_deleted_or_absent" || d.Phase == "indexed" {
		return true, c.complete(ctx, d.ID)
	}
	if !c.evidence[d.ID] {
		if c.cfg.Identities == nil {
			return false, errors.Join(errDeparturePending, c.retryScan(ctx, d, nil, "identity", true))
		}
		o, ok, e := c.cfg.Identities.Resolve(ctx, d.Box.Ref, d.Box.InstanceID)
		if e != nil || !ok {
			return false, errors.Join(e, errDeparturePending, c.retryScan(ctx, d, nil, "identity", true))
		}
		if e = c.Enqueue(ctx, o); e != nil {
			return false, errors.Join(e, c.retryScan(ctx, d, nil, "evidence", true))
		}
		d.ObservedAt = c.now()
		if e = c.cfg.Registry.ReobserveDeparture(ctx, d.ID, d.ObservedAt); e != nil {
			return false, errors.Join(e, c.retryScan(ctx, d, nil, "evidence", true))
		}
		d.Phase = "pending"
		if c.evidence == nil {
			c.evidence = map[string]bool{}
		}
		c.evidence[d.ID] = true
	}
	inv := c.cfg.Inventory()
	s, err := c.cfg.Registry.DepartureScan(ctx, d.ID)
	if err != nil {
		return false, errors.Join(err, c.retryScan(ctx, d, nil, "journal", true))
	}
	// Reobserved departures start a fresh walk; inventory publications retain
	// visits for unchanged records within the current walk.
	generation := departureInventoryDigest(inv)
	s.InventoryGeneration = inv.Generation
	// Older binaries interpret Cursor as a prefix position, never a visit count.
	s.Cursor = 0
	if d.Phase == "pending" || s.Visited == nil {
		s.Generation = generation
		s.Cursor = 0
		s.Rescan = false
		s.Unresolved = 0
		s.Waiting = 0
		s.NotBefore = time.Time{}
		s.Visited = map[string]registry.HADepartureVisit{}
		delete(c.lockListings, d.ID)
		if s.Hosts == nil {
			s.Hosts = map[string]registry.HADepartureHostScan{}
		}
		d.Phase = "scanning"
	}
	if !inv.FreshAfter(d.ObservedAt) {
		c.requestInventory(ctx, d.ObservedAt)
		return false, c.retryScan(ctx, d, nil, "inventory", c.now().Sub(d.ObservedAt) > release.ChangeIndexBackstop+release.ChangeIndexBackstop/10)
	}
	if c.cfg.NewReader == nil || c.cfg.Prefix == nil {
		return false, c.retryScan(ctx, d, nil, "reader", true)
	}
	reader, err := c.cfg.NewReader(ctx, d.Box.Scope.CloudRegion)
	if err != nil {
		return false, errors.Join(err, c.retryScan(ctx, d, nil, "reader", true))
	}
	if d.LastError == "blocked" {
		delete(c.lockListings, d.ID)
	}
	prefixes := c.departureLockPrefixes(ctx, d, inv, reader)
	limit := 32
	if prefixes != nil {
		limit = 128
	}
	blockers := []provision.DepartureHost{}
	departed := map[string]bool{}
	trash := map[string]bool{}
	count := 0
	for _, h := range inv.Records {
		digest := scanDigest(h)
		if visit, ok := s.Visited[h.Host]; ok && visit.RecordDigest == digest {
			continue
		}
		_, previouslySeen := s.Hosts[h.Host]
		// After termination proof, the dead member cannot create another lock.
		// Keep reading known duties even if their lock disappears from the list.
		absent := prefixes != nil && !prefixes[c.cfg.Prefix(h.Host)] && !previouslySeen
		if count == limit && !absent || ctx.Err() != nil {
			break
		}
		if !absent {
			count++
		}
		visit := registry.HADepartureVisit{RecordDigest: digest}
		s.Visited[h.Host] = visit
		block := func() {
			visit.Unresolved = true
			s.Visited[h.Host] = visit
		}
		wait := func(until time.Time) {
			visit.NotBefore = until
			s.Visited[h.Host] = visit
		}
		old, seen := s.Hosts[h.Host]
		if seen && old.Lifetime != h.Lifetime {
			delete(s.Hosts, h.Host)
			seen = false
			old = registry.HADepartureHostScan{}
		}
		if h.Lifetime == "" || !provision.ValidHostShape(h.Host) || departureCoverageGap(h, d.Box.Scope) {
			block()
			blockers = append(blockers, h)
			continue
		}
		if absent {
			continue
		}
		if !s.Rescan && seen && old.RecordDigest == scanDigest(h) && !old.NotBefore.IsZero() && !c.now().After(old.NotBefore) {
			wait(old.NotBefore)
			continue
		}
		call, done := context.WithTimeout(ctx, 5*time.Second)
		readStarted := c.now()
		v, e := reader.ReadLock(call, d.Box.Scope.DataBucket, c.cfg.Prefix(h.Host))
		done()
		if e != nil {
			block()
			continue
		}
		if v.Absent {
			if seen {
				block()
			}
			continue
		}
		if !seen && unrelatedDepartureLock(v, d.Box.Ref, d.Box.InstanceID) {
			continue
		}
		ref, iid, valid := departureLockIdentity(v, h.Lifetime)
		if !valid {
			block()
			blockers = append(blockers, h)
			continue
		}
		match := MatchesDeparture(v, d.Box.Ref, d.Box.InstanceID, h.Lifetime)
		if !match {
			if !seen {
				continue
			}
			if seen && ref == c.cfg.Self.Ref && iid == c.cfg.Self.InstanceID {
				receipt, present, e := c.cfg.Registry.HAAdoption(ctx, h.Host, h.Lifetime, d.ID)
				if e != nil {
					block()
					continue
				}
				if present && receipt.Phase != "adopted" {
					// Our marker cannot discharge our unfinished local commit.
					// Resume the one importer using its original departure view.
					if s.Rescan || c.cfg.Adopt == nil {
						block()
						continue
					}
					result, e := c.adoptMeasured(ctx, h, d, old.Observed)
					if e != nil || result == activator.Deferred {
						block()
						continue
					}
				}
			}
			if seen && v.Lock.Generation <= old.Observed.Lock.Generation {
				block()
				continue
			}
			if c.cfg.ValidateSuccessor == nil {
				block()
				continue
			}
			ok, e := c.cfg.ValidateSuccessor(ctx, ref, iid)
			if e != nil || !ok {
				block()
				continue
			}
			if seen {
				old.Result = "superseded"
				old.NotBefore = time.Time{}
				s.Hosts[h.Host] = old
			}
			continue
		}
		if !seen {
			old = registry.HADepartureHostScan{Lifetime: h.Lifetime, Observed: v}
		}
		// Keep the strongest departure observation across retries and record changes.
		if v.Lock.Generation >= old.Observed.Lock.Generation {
			old.Observed = v
		}
		old.RecordDigest = scanDigest(h)
		old.Result = "pending"
		old.NotBefore = time.Time{}
		s.Hosts[h.Host] = old
		// #1192: a host of an app the boxes retired to the Trash is never
		// adopted (no box mints its route), so it does not hold the
		// departure either. Like unserved, it waits for rule 1 below.
		trashed := c.trashed(ctx, h, trash)
		unserved := false
		if !trashed && (!CanAdopt(h, c.cfg.Policy()) || !h.HA) {
			// DR-5 (spec §7.5): a host no surviving box could adopt does not
			// hold the departure. It is neither imported nor touched.
			if unserved = c.unserved(ctx, d, h, departed); !unserved {
				block()
				blockers = append(blockers, h)
				continue
			}
		}
		if v.Lock.Release == nil && !readStarted.After(v.Lock.ExpiresAt) {
			old.NotBefore = v.Lock.ExpiresAt
			s.Hosts[h.Host] = old
			wait(old.NotBefore)
			continue
		}
		if trashed {
			old.Result = departureTrashed
			s.Hosts[h.Host] = old
			c.logf("ha_departure_trashed departure=%s box=%s host=%s app=%s/%s generation=%d", d.ID, d.Box.Ref, h.Host, h.Account, h.App, v.Lock.Generation)
			continue
		}
		if unserved {
			old.Result = departureUnserved
			s.Hosts[h.Host] = old
			c.logf("ha_departure_unserved departure=%s box=%s host=%s pool=%q generation=%d", d.ID, d.Box.Ref, h.Host, h.Pool, v.Lock.Generation)
			continue
		}
		if s.Rescan {
			block()
			continue
		}
		// Save the source authority before the importer may transfer it.
		block()
		if e = c.cfg.Registry.SaveDepartureScan(ctx, d.ID, "scanning", s); e != nil {
			return true, errors.Join(e, c.retryScan(ctx, d, nil, "journal", true))
		}
		s.Version++
		if c.cfg.Adopt == nil {
			block()
			continue
		}
		result, e := c.adoptMeasured(ctx, h, d, v)
		if e != nil || result == activator.Deferred {
			block()
			if errors.Is(e, registry.ErrHAWake) {
				blockers = append(blockers, h)
			}
			continue
		}
		old.Result = fmt.Sprint(result)
		s.Hosts[h.Host] = old
		visit.Unresolved = false
		s.Visited[h.Host] = visit
	}
	if ctx.Err() != nil {
		return true, errors.Join(ctx.Err(), c.retryScan(ctx, d, nil, "scan_timeout", true))
	}
	// Finalize promptly after lease expiry unless blocked; retain edges until
	// all current dead-owned hosts are adopted or superseded.
	// Keep visits across inventory publications. A changed or added record must
	// be read at its current revision; unrelated writes cannot restart the walk.
	inv = c.cfg.Inventory()
	finished := departureScanCoverage(&s, inv)
	s.Generation = departureInventoryDigest(inv)
	blocked := s.Unresolved > 0
	phase := "scanning"
	next := c.now().Add(30 * time.Second)
	if finished && inv.FreshAfter(d.ObservedAt) {
		if s.Rescan && CanCompleteDeparture(RescanResult{Inventory: inv, EvidenceAt: d.ObservedAt, Finished: true, Unresolved: s.Unresolved + s.Waiting}) {
			phase = "authority_complete"
		} else {
			if !blocked && s.Waiting > 0 && s.NotBefore.Add(time.Second).After(next) {
				next = s.NotBefore.Add(time.Second)
			}
			// A clean adoption pass is followed by an independent full lock walk.
			s.Rescan = s.Unresolved == 0 && s.Waiting == 0
			if s.Rescan {
				// DR-5: the independent rescan is due at once, not a step later.
				next = c.now()
			}
			s.Cursor = 0
			s.Unresolved = 0
			s.Waiting = 0
			s.NotBefore = time.Time{}
			s.Visited = map[string]registry.HADepartureVisit{}
			delete(c.lockListings, d.ID)
		}
	}
	if err = c.cfg.Registry.SaveDepartureScan(ctx, d.ID, phase, s); err != nil {
		return true, errors.Join(err, c.retryScan(ctx, d, nil, "journal", true))
	}
	if phase == "authority_complete" {
		delete(c.lockListings, d.ID)
		return true, c.complete(ctx, d.ID)
	}
	return true, c.retryScanAt(ctx, d, blockers, "scan", blocked, next)
}

// departureUnserved marks a host discharged under spec §7.5: no box that
// could adopt it remains, so the departure finishes without an import.
const departureUnserved = "unserved"

// departureTrashed marks a host discharged because its app is in the Trash
// and the boxes have retired its routes (release.TrashRetired, #1192): no
// box will adopt it until a restore, so the departure finishes without an
// import. Rule 1 (a release marker or a passed expiry) still applies.
const departureTrashed = "trashed"

// trashed reports whether h's app is TrashRetired. It asks only when this
// box holds no route for the host: a host this box serves reads nothing.
// A matched host outside this box's pools (one DR-5 may find unserved) has
// no route here either, so it costs the marker read (and, when a marker is
// present, the flag read), once per app per pass, memoized in memo. Any
// read failure answers false: the host keeps the departure as before.
func (c *Controller) trashed(ctx context.Context, h provision.DepartureHost, memo map[string]bool) bool {
	if c.cfg.TrashRetired == nil || h.Account == "" || h.App == "" {
		return false
	}
	if rt, err := c.cfg.Registry.Get(h.Host); err != nil || (rt != nil && rt.Account == h.Account && rt.App == h.App) {
		return false
	}
	key := h.Account + "/" + h.App
	if known, ok := memo[key]; ok {
		return known
	}
	call, cancel := context.WithTimeout(ctx, 5*time.Second)
	retired, err := c.cfg.TrashRetired(call, h.Account, h.App)
	cancel()
	memo[key] = err == nil && retired
	return memo[key]
}

// unserved applies spec §7.5 rules 2 and 3 (rule 1, the release marker or
// the passed expiry, is the scan's own wait). It reads only this box's
// departure view and local journal: no S3 request. departed memoizes the
// proven-departure answer per reference for one pass.
func (c *Controller) unserved(ctx context.Context, d registry.HADeparture, h provision.DepartureHost, departed map[string]bool) bool {
	p := c.cfg.Policy()
	if !h.HA || p.Denied {
		return false
	}
	// Rule 2: this box would adopt the host if it served the host's pool.
	p.Pools = []string{h.Pool}
	if !CanAdopt(h, p) {
		return false
	}
	c.mu.Lock()
	v := c.view
	c.mu.Unlock()
	if !v.Complete || !v.Self.Known || v.Self.Box.Ref != c.cfg.Self.Ref {
		return false
	}
	// Rule 3: every other box in scope is a known non-server or proven gone.
	for _, o := range v.Peers {
		if o.Box.Ref == c.cfg.Self.Ref {
			continue
		}
		if !o.Known || o.PlacementNull {
			return false
		}
		if o.Box.Scope != c.cfg.Self.Scope {
			continue
		}
		if o.PoolsKnown && !o.Serves(h.Pool) {
			continue
		}
		if !c.provenDeparted(ctx, d, o.Box.Ref, departed) {
			return false
		}
	}
	return true
}

// unservedRevoked reports the first current host recorded unserved that no
// longer meets spec §7.5 (this box could now adopt it, or a possible server
// is in view), or recorded trashed whose app is no longer TrashRetired (a
// restore, #1192). Unserved reads only the view, the policy and the local
// journal; trashed reads the marker and flag again, once per app.
func (c *Controller) unservedRevoked(ctx context.Context, d registry.HADeparture, s registry.HADepartureScan, inv provision.InventorySnapshot) (string, bool) {
	departed := map[string]bool{}
	trash := map[string]bool{}
	for _, h := range inv.Records {
		hs, ok := s.Hosts[h.Host]
		if !ok || hs.Lifetime != h.Lifetime {
			continue
		}
		switch hs.Result {
		case departureTrashed:
			// #1192: a restore since the scan gives the host back to a box.
			if !c.trashed(ctx, h, trash) {
				return h.Host, true
			}
		case departureUnserved:
			if (CanAdopt(h, c.cfg.Policy()) && h.HA) || !c.unserved(ctx, d, h, departed) {
				return h.Host, true
			}
		}
	}
	return "", false
}

// provenDeparted reports a departure enrolled in this box's journal for the
// box named ref. Enrollment requires termination proof. Only a group
// reference qualifies: it names one account and instance forever, so its
// proof covers every edges file published under it. A fixed reference is
// reused by its replacement, which a proof about an earlier incarnation
// says nothing about (Astra DR-5 R1 P1), so a fixed box that may serve the
// pool always keeps the departure blocked.
func (c *Controller) provenDeparted(ctx context.Context, d registry.HADeparture, ref string, memo map[string]bool) bool {
	if known, ok := memo[ref]; ok {
		return known
	}
	memo[ref] = false
	if ref == d.Box.Ref {
		memo[ref] = ref == groupReferenceOf(d.Box.Account, d.Box.InstanceID)
		return memo[ref]
	}
	memo[ref] = c.PeerDeparted(ctx, ref)
	return memo[ref]
}

// PeerDeparted is provenDeparted's rule for any other box, and the drain's
// (#1192): ref is a group reference, bound to its one account and instance
// by a verified identity, whose departure this box's journal holds (any
// phase). Enrollment requires termination proof, so a true answer means
// the instance is terminated and nothing will publish under ref again.
// Any failure, an unknown ref, a fixed ref or this box answers false.
func (c *Controller) PeerDeparted(ctx context.Context, ref string) bool {
	if c == nil || !boxid.ValidBox(ref) || ref == c.cfg.Self.Ref {
		return false
	}
	o, ok, err := c.cfg.Identities.Resolve(ctx, ref, "")
	if err != nil || !ok || !o.Known || o.PlacementNull || o.Box.Ref != ref || ref != groupReferenceOf(o.Box.Account, o.Box.InstanceID) {
		return false
	}
	_, err = c.cfg.Registry.Departure(ctx, departureID(c.cfg.DeploymentBucket, o.Box))
	return err == nil
}

type departureLockListing struct {
	root     string
	prefixes map[string]bool
}

// Check every current record before using absence from the listing, including
// records added between pages. The cache belongs to this walk under scanMu.
func (c *Controller) departureLockPrefixes(ctx context.Context, d registry.HADeparture, inv provision.InventorySnapshot, reader DepartureLockReader) map[string]bool {
	lister, ok := reader.(departureLockLister)
	if !ok {
		return nil
	}
	root := path.Dir(c.cfg.Prefix("ha-departure-prefix-probe.invalid"))
	valid := root != "" && root != "."
	for _, h := range inv.Records {
		if c.cfg.Prefix(h.Host) != root+"/"+h.Host {
			valid = false
			break
		}
	}
	if !valid {
		root = ""
	}
	if cached, ok := c.lockListings[d.ID]; ok && cached.root == root {
		return cached.prefixes
	}
	var prefixes map[string]bool
	var err error
	if root == "" {
		err = errors.New("prefix_shape")
	} else {
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		prefixes, err = lister.ListLocks(call, d.Box.Scope.DataBucket, root)
		cancel()
	}
	if err != nil {
		prefixes = nil
		c.logf("ha_departure_lock_list_fallback departure=%s bucket=%s error=%v", d.ID, d.Box.Scope.DataBucket, err)
	}
	if c.lockListings == nil {
		c.lockListings = map[string]departureLockListing{}
	}
	c.lockListings[d.ID] = departureLockListing{root: root, prefixes: prefixes}
	return prefixes
}

// departureScanCoverage drops removed and changed revisions, retaining all other
// visits. Counts describe only the current inventory, including catch-up reads.
func departureScanCoverage(s *registry.HADepartureScan, inv provision.InventorySnapshot) bool {
	current := make(map[string]registry.HADepartureVisit, len(inv.Records))
	s.Cursor, s.Unresolved, s.Waiting = 0, 0, 0
	s.NotBefore = time.Time{}
	for _, h := range inv.Records {
		v, ok := s.Visited[h.Host]
		if !ok || v.RecordDigest != scanDigest(h) {
			continue
		}
		current[h.Host] = v
		if v.Unresolved {
			s.Unresolved++
		}
		if !v.NotBefore.IsZero() {
			s.Waiting++
			if s.NotBefore.IsZero() || v.NotBefore.Before(s.NotBefore) {
				s.NotBefore = v.NotBefore
			}
		}
	}
	s.Visited = current
	return len(current) == len(inv.Records)
}

// Operator text for two departure faults (copy approved by delegation, one
// Luna pass, 2026-11-03). Each journal line ends with its machine code in
// parentheses, so a search for the code still finds it.
const (
	departurePermissionNotice = "Termination recovery could not access %s. It will retry. Check that this box's role can read and delete edges files in the deployment bucket. (ha_departure_permission_fault)"
	departureRetainedNotice   = "The edges file %s for a terminated box is still in place. Termination recovery will finish when an operator deletes it. (ha_departure_edges_retained)"
	departureRetainedSubject  = "Remove box %s's edges file"
	departureRetainedBody     = "Box %s was terminated and its duties were recovered. Its edges file %s is still in place because a fixed box's edges file is never deleted automatically. Delete it after checking that no replacement box uses it. This page repeats every hour until then."
)

func (c *Controller) retryScan(ctx context.Context, d registry.HADeparture, hosts []provision.DepartureHost, code string, page bool) error {
	return c.retryScanAt(ctx, d, hosts, code, page, c.now().Add(30*time.Second))
}

func (c *Controller) retryScanAt(ctx context.Context, d registry.HADeparture, hosts []provision.DepartureHost, code string, page bool, next time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if code == "scan" && page {
		code = "blocked"
	}
	claimed, err := c.cfg.Registry.RetryDeparture(ctx, d.ID, c.now(), next, code, page)
	if err != nil {
		return err
	}
	if code == "permission_new" {
		c.logf(departurePermissionNotice, d.EdgesKey)
		return nil
	}
	if code == "permission" {
		return nil
	}
	if code == "ha_departure_edges_retained" {
		if claimed {
			c.logf(departureRetainedNotice, d.EdgesKey)
			return PageOperator(ctx, alerting.LevelWarning, fmt.Sprintf(departureRetainedSubject, d.Box.Ref), fmt.Sprintf(departureRetainedBody, d.Box.Ref, d.EdgesKey))
		}
		return nil
	}
	if claimed {
		c.logf("Duties from box %s have not been recovered. The scan will retry automatically. Check the box's wake state before removing its records.", d.Box.Ref)
		if c.cfg.Page != nil {
			return c.cfg.Page(ctx, d, hosts)
		}
	}
	return nil
}
func (c *Controller) Complete(ctx context.Context, id string) error {
	c.scanMu.Lock()
	defer c.scanMu.Unlock()
	return c.complete(ctx, id)
}
func (c *Controller) complete(ctx context.Context, id string) (result error) {
	ctx, done, allowed := c.beginWork(ctx)
	if !allowed {
		return errDeparturePending
	}
	defer done()
	d, err := c.cfg.Registry.Departure(ctx, id)
	if err != nil {
		return err
	}
	if d.Phase == "complete" {
		return c.ackDeparture(ctx, d)
	}
	code := "completion"
	defer func() {
		if result == nil {
			return
		}
		result = errors.Join(result, c.retryScan(ctx, d, nil, code, true))
	}()

	s, err := c.cfg.Registry.DepartureScan(ctx, id)
	if err != nil {
		return err
	}
	save := func(phase string) error {
		e := c.cfg.Registry.SaveDepartureScan(ctx, id, phase, s)
		if e == nil {
			s.Version++
			d.Phase = phase
		}
		return e
	}

	permission := func(opErr error) error {
		if !departurePermissionFault(opErr) {
			return nil
		}
		code = "permission"
		if s.PermissionAlerted {
			return nil
		}
		s.PermissionAlerted = true
		code = "permission_new"
		return save(d.Phase)
	}

	if d.Phase != "authority_complete" && d.Phase != "edges_deleted_or_absent" && d.Phase != "indexed" {
		return errDeparturePending
	}
	if c.cfg.OpenStore == nil {
		return errDeparturePending
	}
	store, err := c.cfg.OpenStore(ctx)
	if err != nil {
		code = "store"
		if pe := permission(err); pe != nil {
			return errors.Join(err, pe)
		}
		return err
	}
	indexed, ok := store.(release.IndexedDeleter)
	if !ok {
		return release.ErrConditionalDeleteUnsupported
	}
	if d.EdgesKey != "control/edges/"+d.Box.Ref+".json" {
		code = "edges_key"
		return errDepartureScope
	}
	if d.Phase == "authority_complete" {
		if !c.evidence[id] {
			return errDeparturePending
		}
		inv := c.cfg.Inventory()
		if !inv.FreshAfter(d.ObservedAt) || !departureScanCoverage(&s, inv) {
			if !inv.FreshAfter(d.ObservedAt) {
				c.requestInventory(ctx, d.ObservedAt)
			}
			return save("scanning")
		}
		s.InventoryGeneration = inv.Generation
		tag := s.EdgesETag
		if tag == "" {
			tag = d.EdgesETag
		}
		fixed := d.Box.Ref != groupReferenceOf(d.Box.Account, d.Box.InstanceID)
		// Re-read group revisions too: a late publication needs a verified
		// binding before delete, without first causing a paging CAS failure.
		{
			call, cancel := context.WithTimeout(ctx, 5*time.Second)
			raw, newTag, e := store.Get(call, d.EdgesKey)
			cancel()
			code = "edges_read"
			if pe := permission(e); pe != nil {
				return errors.Join(e, pe)
			}
			if errors.Is(e, os.ErrNotExist) {
				s.PermissionAlerted = false
				if err = save("edges_deleted_or_absent"); err != nil {
					return err
				}
			} else if e != nil {
				return e
			} else if fixed || tag == "" || newTag != tag {
				code = "replacement_binding"
				if !fixed {
					// A group ref names one account/iid forever. Rebind a late
					// publication only with that verified identity and exact scope.
					if e := c.bindDepartureEdges(ctx, d, raw, newTag); e != nil {
						return e
					}
					tag, s.EdgesETag = newTag, newTag
				} else {
					code = "ha_departure_edges_retained"
					if c.cfg.Identities == nil {
						return errDepartureIdentity
					}
					// P18: a reused fixed ref cannot attribute any edges ETag to an iid.
					// Only absence or a verified newer incarnation discharges this phase.
					o, known, e := c.cfg.Identities.Resolve(ctx, d.Box.Ref, "")
					if e != nil || !known || !o.Known || o.PlacementNull || o.Box.Ref != d.Box.Ref || o.Box.InstanceID == "" || o.Box.InstanceID == d.Box.InstanceID || o.Box.Account != d.Box.Account || o.Box.Scope != d.Box.Scope {
						return errors.Join(e, errDepartureIdentity)
					}
					s.PermissionAlerted = false
					if err = save("edges_deleted_or_absent"); err != nil {
						return err
					}
				}
			}
		}

		if d.Phase == "authority_complete" {
			// Persist uncertainty before the call, including death after the remote effect.
			s.DeleteUncertain = true
			if err = save("authority_complete"); err != nil {
				return err
			}
			// DR-5 finalization gate (spec §7.5, Astra R2/R3 P1, 8a3d302
			// option A): an unserved discharge is evidence only while it
			// still holds. This is the one recheck, against the current view
			// and policy, with nothing between it and the delete but the
			// call itself. One that no longer holds sends the departure back
			// to a fresh walk before anything is deleted. A server the view
			// has not folded yet is the publication race §7.5 accepts.
			if host, revoked := c.unservedRevoked(ctx, d, s, inv); revoked {
				c.logf("ha_departure_unserved_revoked departure=%s box=%s host=%s", d.ID, d.Box.Ref, host)
				s.DeleteUncertain = false
				s.Rescan = false
				s.Visited = map[string]registry.HADepartureVisit{}
				delete(c.lockListings, id)
				return save("scanning")
			}
			call, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = indexed.DeleteRevision(call, d.EdgesKey, tag)
			cancel()
			code = "delete"
			if pe := permission(err); pe != nil {
				return errors.Join(err, pe)
			}

			if err != nil {
				if departurePermissionFault(err) {
					s.DeleteUncertain = false
				}
				if e := save("authority_complete"); e != nil {
					return errors.Join(err, e)
				}
				return err
			}
			s.PermissionAlerted = false

			if err = save("edges_deleted_or_absent"); err != nil {
				return err
			}
		}
	}
	if d.Phase == "edges_deleted_or_absent" {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = indexed.IndexDeletion(call, d.EdgesKey)
		cancel()
		code = "index"
		if pe := permission(err); pe != nil {
			return errors.Join(err, pe)
		}
		if err != nil {
			return err
		}
		s.PermissionAlerted = false
		if err = save("indexed"); err != nil {
			return err
		}
	}
	c.retireStatusSnapshot(ctx, store, d)
	if err = save("complete"); err != nil {
		return err
	}
	c.telemetry.mu.Lock()
	c.telemetry.sample.Completions++
	c.telemetry.mu.Unlock()
	recovered := 0
	for _, h := range s.Hosts {
		if h.Result != departureUnserved && h.Result != departureTrashed {
			recovered++
		}
	}
	c.logf("Recovered duties for %d instances from box %s.", recovered, d.Box.Ref)
	return c.ackDeparture(ctx, d)
}

// retireStatusSnapshot deletes a departed group member's status snapshot once
// its edges file is gone (DR-2). The snapshot stays fresh for three status
// periods after the box's last write, and edgesfile.JoinLive reads a fresh
// snapshot with no edges file as incomplete evidence, which refuses every
// automatic create outside the home region until it ages out.
//
// Only a group reference qualifies: it names one account and instance
// forever, and that instance is proven terminated, so nothing else writes
// this key. A fixed reference is reused by its replacement, whose snapshot
// this must never take. The delete is conditional on the revision read here,
// and it is a cleanup: any failure leaves the snapshot to age out as before
// and never holds the departure.
// snapshotRetireReserve is the time retireStatusSnapshot leaves for the
// durable completion save that follows it.
const snapshotRetireReserve = 2 * time.Second

func (c *Controller) retireStatusSnapshot(ctx context.Context, store release.Store, d registry.HADeparture) {
	if d.Box.Ref != groupReferenceOf(d.Box.Account, d.Box.InstanceID) {
		return
	}
	key := "status/boxes/" + d.Box.Ref + ".json"
	// Leave the step the time it needs to record completion (Astra R1 P2):
	// a hung read here must not fail save("complete") and page.
	budget := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)-snapshotRetireReserve)
	}
	if budget <= 0 {
		c.logf("Box %s left its status report %s behind (no time left in this pass). It stops counting as fresh within 15 minutes.", d.Box.Ref, key)
		return
	}
	call, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	_, tag, err := store.Get(call, key)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = release.DeleteIfMatch(call, store, key, tag)
	}
	if err != nil {
		c.logf("Box %s left its status report %s behind (%v). It stops counting as fresh within 15 minutes.", d.Box.Ref, key, err)
	}
}

func (c *Controller) bindDepartureEdges(ctx context.Context, d registry.HADeparture, raw []byte, tag string) error {
	if tag == "" || c.cfg.Identities == nil || d.Box.Ref != groupReferenceOf(d.Box.Account, d.Box.InstanceID) {
		return errDepartureIdentity
	}
	o, known, err := c.cfg.Identities.Resolve(ctx, d.Box.Ref, d.Box.InstanceID)
	if err != nil || !known || !o.Known || o.PlacementNull || o.Box != d.Box {
		return errors.Join(err, errDepartureIdentity)
	}
	var view edgesfile.PlacementView
	var placement struct {
		Placement json.RawMessage `json:"placement"`
	}
	if json.Unmarshal(raw, &view) != nil || json.Unmarshal(raw, &placement) != nil || strings.TrimSpace(string(placement.Placement)) == "null" || view.V != 1 || view.Box != d.Box.Ref || view.BoxID != d.Box.Ref || view.Region != d.Box.Scope.CloudRegion || view.Placement != d.Box.Scope.Placement || view.DataBucket != d.Box.Scope.DataBucket || view.SecretsKeyFP != d.Box.Scope.SecretsKeyFP {
		return errDepartureIdentity
	}
	return nil
}

// requestInventory runs under scanMu; the hook only queues a backstop round.
// FreshAfter still requires the resulting full walk before scanning proceeds.
func (c *Controller) requestInventory(ctx context.Context, observed time.Time) {
	if c.cfg.RequestInventory != nil {
		c.cfg.RequestInventory(ctx, observed)
	}
}
func defaultDepartureReader(ctx context.Context, region string) (DepartureLockReader, error) {
	return lease.NewLockReader(ctx, region)
}

// A new walk of identical records does not invalidate completed lock reads.
// Freshness is checked separately on every page and before deletion.
func departureInventoryDigest(inv provision.InventorySnapshot) string {
	return scanDigest(struct {
		Complete bool
		Records  []provision.DepartureHost
	}{inv.Complete, inv.Records})
}

func departurePermissionFault(err error) bool {
	var ae smithy.APIError
	return errors.As(err, &ae) && ae.ErrorCode() == "AccessDenied"
}

func (c *Controller) adoptMeasured(ctx context.Context, h provision.DepartureHost, d registry.HADeparture, v hafresh.View) (activator.AdoptResult, error) {
	ctx, done, ok := c.beginWork(ctx)
	if !ok {
		return activator.Deferred, errDeparturePending
	}
	defer done()
	began := time.Now()
	result, err := c.cfg.Adopt(ctx, h, d, v)
	code := "deferred"
	if err == nil {
		switch result {
		case activator.Adopted:
			code = "adopted"
		case activator.AlreadyAdopted:
			code = "already_adopted"
		case activator.Superseded:
			code = "superseded"
		}
	}
	c.telemetry.transfer(c, h, d, code, time.Since(began))
	return result, err
}
