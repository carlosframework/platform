package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type DepartureLockReader interface {
	ReadLock(context.Context, string, string) (hafresh.View, error)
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
	// A process restart requires a new qualifying inventory and a new full scan.
	generation := departureInventoryDigest(inv)
	s.InventoryGeneration = inv.Generation
	if d.Phase == "pending" || s.Generation != generation {
		s.Generation = generation
		s.Cursor = 0
		s.Rescan = false
		s.Unresolved = 0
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
	blockers := []provision.DepartureHost{}
	count := 0
	for s.Cursor < len(inv.Records) && count < 32 && ctx.Err() == nil {
		h := inv.Records[s.Cursor]
		s.Cursor++
		count++
		old, seen := s.Hosts[h.Host]
		if seen && old.Lifetime != h.Lifetime {
			delete(s.Hosts, h.Host)
			seen = false
			old = registry.HADepartureHostScan{}
		}
		if h.Lifetime == "" || !provision.ValidHostShape(h.Host) || departureCoverageGap(h, d.Box.Scope) {
			s.Unresolved++
			blockers = append(blockers, h)
			continue
		}
		if !s.Rescan && seen && old.RecordDigest == scanDigest(h) && !old.NotBefore.IsZero() && !c.now().After(old.NotBefore) {
			s.Unresolved++
			continue
		}
		call, done := context.WithTimeout(ctx, 5*time.Second)
		readStarted := c.now()
		v, e := reader.ReadLock(call, d.Box.Scope.DataBucket, c.cfg.Prefix(h.Host))
		done()
		if e != nil {
			s.Unresolved++
			continue
		}
		if v.Absent {
			if seen {
				s.Unresolved++
			}
			continue
		}
		if !seen && unrelatedDepartureLock(v, d.Box.Ref, d.Box.InstanceID) {
			continue
		}
		ref, iid, valid := departureLockIdentity(v, h.Lifetime)
		if !valid {
			s.Unresolved++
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
					s.Unresolved++
					continue
				}
				if present && receipt.Phase != "adopted" {
					// Our marker cannot discharge our unfinished local commit.
					// Resume the one importer using its original departure view.
					if s.Rescan || c.cfg.Adopt == nil {
						s.Unresolved++
						continue
					}
					result, e := c.adoptMeasured(ctx, h, d, old.Observed)
					if e != nil || result == activator.Deferred {
						s.Unresolved++
						continue
					}
				}
			}
			if seen && v.Lock.Generation <= old.Observed.Lock.Generation {
				s.Unresolved++
				continue
			}
			if c.cfg.ValidateSuccessor == nil {
				s.Unresolved++
				continue
			}
			ok, e := c.cfg.ValidateSuccessor(ctx, ref, iid)
			if e != nil || !ok {
				s.Unresolved++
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
		if s.Rescan {
			s.Unresolved++
			continue
		}
		if !CanAdopt(h, c.cfg.Policy()) || !h.HA {
			s.Unresolved++
			blockers = append(blockers, h)
			continue
		}
		if v.Lock.Release == nil && !readStarted.After(v.Lock.ExpiresAt) {
			old.NotBefore = v.Lock.ExpiresAt
			s.Hosts[h.Host] = old
			s.Unresolved++
			continue
		}
		// Save the source authority before the importer may transfer it.
		if e = c.cfg.Registry.SaveDepartureScan(ctx, d.ID, "scanning", s); e != nil {
			return true, errors.Join(e, c.retryScan(ctx, d, nil, "journal", true))
		}
		s.Version++
		if c.cfg.Adopt == nil {
			s.Unresolved++
			continue
		}
		result, e := c.adoptMeasured(ctx, h, d, v)
		if e != nil || result == activator.Deferred {
			s.Unresolved++
			if errors.Is(e, registry.ErrHAWake) {
				blockers = append(blockers, h)
			}
			continue
		}
		old.Result = fmt.Sprint(result)
		s.Hosts[h.Host] = old
	}
	if ctx.Err() != nil {
		return true, errors.Join(ctx.Err(), c.retryScan(ctx, d, nil, "scan_timeout", true))
	}
	// A changed or incomplete published inventory invalidates the entire pass.
	if departureInventoryDigest(c.cfg.Inventory()) != generation {
		s.Generation = ""
		s.Cursor = 0
		s.Rescan = false
		s.Unresolved++
	}
	blocked := s.Unresolved > 0
	phase := "scanning"
	if s.Cursor == len(inv.Records) && s.Generation == generation {
		if s.Rescan && CanCompleteDeparture(RescanResult{Inventory: inv, EvidenceAt: d.ObservedAt, Finished: true, Unresolved: s.Unresolved}) {
			phase = "authority_complete"
		} else {
			// A clean adoption pass is followed by an independent full lock walk.
			s.Rescan = s.Unresolved == 0
			s.Cursor = 0
			s.Unresolved = 0
		}
	}
	if err = c.cfg.Registry.SaveDepartureScan(ctx, d.ID, phase, s); err != nil {
		return true, errors.Join(err, c.retryScan(ctx, d, nil, "journal", true))
	}
	if phase == "authority_complete" {
		return true, c.complete(ctx, d.ID)
	}
	return true, c.retryScan(ctx, d, blockers, "scan", len(blockers) > 0 || blocked)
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if code == "scan" && page {
		code = "blocked"
	}
	claimed, err := c.cfg.Registry.RetryDeparture(ctx, d.ID, c.now(), c.now().Add(30*time.Second), code, page)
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
		if !inv.FreshAfter(d.ObservedAt) || departureInventoryDigest(inv) != s.Generation {
			if !inv.FreshAfter(d.ObservedAt) {
				c.requestInventory(ctx, d.ObservedAt)
			}
			s.Cursor = 0
			s.Rescan = false
			s.Generation = ""
			return save("scanning")
		}
		s.InventoryGeneration = inv.Generation
		tag := d.EdgesETag
		fixed := d.Box.Ref != groupReferenceOf(d.Box.Account, d.Box.InstanceID)
		if fixed || s.DeleteUncertain || tag == "" {
			call, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, newTag, e := store.Get(call, d.EdgesKey)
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
					return errDepartureIdentity
				}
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

		if d.Phase == "authority_complete" {
			// Persist uncertainty before the call, including death after the remote effect.
			s.DeleteUncertain = true
			if err = save("authority_complete"); err != nil {
				return err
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
	if err = save("complete"); err != nil {
		return err
	}
	c.telemetry.mu.Lock()
	c.telemetry.sample.Completions++
	c.telemetry.mu.Unlock()
	c.logf("Recovered duties for %d instances from box %s.", len(s.Hosts), d.Box.Ref)
	return c.ackDeparture(ctx, d)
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
