package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/compute"
)

// The report-only orphan sweep (managed fleets 2c-lite Task 8, rule 14,
// spec §6): once an hour, scheduled from its persisted last run
// (StartManagedOrphanSweep), one
// ListDeployment per distinct region (the configured regions and those of
// every box not terminated), compared with every
// managed_boxes row. It reports what disagrees and acts on nothing: it
// never launches, terminates, looks up or finds a machine, and its only
// SQL is Task 7's suspicion stamp (noteManagedLostFromSweep) on a ready
// box whose machine it saw terminated or could not find, which the
// worker's exact-ID lookup then confirms or clears. A region whose listing
// fails reports nothing and stamps nothing. Auto-terminating orphans with
// a grace period stays deferred.

// managedOrphanSweepEvery is the sweep's period.
const managedOrphanSweepEvery = time.Hour

// The kinds of finding (managedSweepFinding.Kind).
const (
	managedSweepUntracked         = "untracked"
	managedSweepCloudIDDiffers    = "cloud_id_differs"
	managedSweepTerminatedButLive = "terminated_but_live"
	managedSweepLiveButTerminated = "live_but_terminated"
	managedSweepLiveButMissing    = "live_but_missing"
	managedSweepAccountDeleted    = "account_deleted"
)

// managedSweepMissing is a live_but_missing finding's State: the box's
// machine is absent from a complete listing of its region.
const managedSweepMissing = "missing"

// managedSweepFinding is one disagreement between a region's listing and
// the box records. CloudID and State are the listed machine's (for
// live_but_missing, the box's recorded cloud ID and "missing"); Op is the
// machine's operation tag (the box's operation for live_but_missing).
type managedSweepFinding struct {
	Kind, Region, CloudID, State, Fleet, Label, Op string
}

// managedSweepReport is one sweep: the regions listed whole, the machines
// they listed and what disagreed.
type managedSweepReport struct {
	Regions, Machines int
	Findings          []managedSweepFinding
}

var errManagedSweepNoCompute = errors.New("managed orphan sweep: no managed compute provider")

// StartManagedOrphanSweep is the ManagedOrphanSweep claim worker: a sweep
// every hour, scheduled from the last sweep's start, which the console
// keeps in SQL (managed_sweep_state, sweep bookkeeping only). A console
// that starts within the hour after the last sweep waits until that hour
// is up; one that finds no sweep, or an older one, sweeps at once. So
// restarts add no listing and never postpone the sweep (branch review r1,
// superseding Task 8's wait after every start). Bookkeeping that cannot be
// read or written lists nothing (managedOrphanSweepLoop). It is off, with a log
// line, on a host-claim console (rule 7) and with no managed compute
// provider.
func (s *Server) StartManagedOrphanSweep(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Print("console: managed orphan sweep: off on a host-claim console")
		return
	}
	if s.cfg.ManagedCompute == nil {
		log.Print("console: managed orphan sweep: off, no managed compute provider")
		return
	}
	s.managedOrphanSweepLoop(ctx, time.Now, managedSleep)
}

// managedSleep waits d; false when ctx ended first.
func managedSleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// managedOrphanSweepLoop sweeps whenever the last sweep is an hour old,
// until ctx is done or sleep says so (a test's clock). It lists nothing
// unless the last run was read and this run's start written, both
// successfully (Paul 2026-11-30, refuse up front): the start is recorded
// before any listing, so neither a sweep cut short by a restart nor a
// restart after a failed record adds a listing within the hour. A failed
// read or write is retried after 1, 2 and 5 minutes, then hourly, with
// nothing listed meanwhile.
func (s *Server) managedOrphanSweepLoop(ctx context.Context, now func() time.Time, sleep func(context.Context, time.Duration) bool) {
	failures := 0
	retry := func(what string, err error) bool {
		d := managedSweepRetryDelay(failures)
		failures++
		log.Printf("console: managed orphan sweep: %s: %v; nothing listed, trying again in %s", what, err, d)
		return sleep(ctx, d) && ctx.Err() == nil
	}
	for {
		last, err := s.store.ManagedOrphanSweepLastRun(ctx)
		if err != nil {
			if !retry("read the last run", err) {
				return
			}
			continue
		}
		if !sleep(ctx, managedOrphanSweepWait(last, now())) || ctx.Err() != nil {
			return
		}
		at := now()
		if err := s.store.SetManagedOrphanSweepLastRun(ctx, at); err != nil {
			if !retry("record the run", err) {
				return
			}
			continue
		}
		failures = 0
		_, _ = s.RunManagedOrphanSweep(ctx, at)
	}
}

// managedSweepRetryDelay is the wait after the n-th failed read or write
// of the sweep's last run in a row (from 0): 1, 2, 5 minutes, then hourly.
func managedSweepRetryDelay(n int) time.Duration {
	if n >= 0 && n < len(managedSweepRetrySteps) {
		return managedSweepRetrySteps[n]
	}
	return managedOrphanSweepEvery
}

var managedSweepRetrySteps = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute}

// managedOrphanSweepWait is how long to wait at now before the next sweep:
// none when there was no sweep or the last is an hour old, otherwise until
// it is, and never more than an hour (a clock that stepped back).
func managedOrphanSweepWait(last, now time.Time) time.Duration {
	if last.IsZero() {
		return 0
	}
	return min(max(last.Add(managedOrphanSweepEvery).Sub(now), 0), managedOrphanSweepEvery)
}

// RunManagedOrphanSweep is one sweep as of now, a run of the
// ManagedOrphanSweep job. Its answer is the pass's own error (host claim,
// no provider, the box rows unreadable); a region whose listing fails is
// logged (O11) and fails the job, and the other regions are still swept.
// The one ListDeployment call in the console is here (TestManaged2B1Budget).
func (s *Server) RunManagedOrphanSweep(ctx context.Context, now time.Time) (managedSweepReport, error) {
	var rep managedSweepReport
	if s.cfg.HostClaim {
		return rep, errManagedHostClaim
	}
	if s.cfg.ManagedCompute == nil {
		return rep, errManagedSweepNoCompute
	}
	err := s.jobs.Run(ctx, "ManagedOrphanSweep", func(ctx context.Context) error {
		boxes, regions, err := s.managedSweepInputs(ctx)
		if err != nil {
			return err
		}
		for _, region := range regions {
			if err := ctx.Err(); err != nil {
				return err
			}
			listed, err := s.cfg.ManagedCompute.ListDeployment(ctx, region, s.cfg.ManagedDeployment)
			if err != nil {
				log.Printf("console: managed orphan sweep: could not list %s: %v", region, err)
				jobFailed(ctx, fmt.Errorf("list %s: %w", region, err))
				continue
			}
			rep.Regions++
			rep.Machines += len(listed)
			rep.Findings = append(rep.Findings, managedSweepRegion(region, listed, boxes)...)
		}
		s.managedSweepStamp(ctx, rep.Findings, boxes, now)
		rep.Findings = append(rep.Findings, s.managedSweepAccounts(ctx, boxes)...)
		jobNoteOn(ctx, fmt.Sprintf("managed orphan sweep: %d regions, %d machines, %d findings", rep.Regions, rep.Machines, len(rep.Findings)))
		return nil
	})
	return rep, err
}

// managedSweepInputs is every box row and the regions to list, sorted: the
// configured regions and those of the boxes not terminated. A
// configuration that cannot be read fails the job; the boxes' regions are
// still listed.
func (s *Server) managedSweepInputs(ctx context.Context) ([]managedBox, []string, error) {
	boxes, err := managedLoadBoxes(ctx, s.store.db, ``)
	if err != nil {
		log.Printf("console: managed orphan sweep: read boxes: %v", err)
		return nil, nil, err
	}
	set := map[string]bool{}
	if snap, err := s.managedSnapshot(ctx); err != nil {
		log.Printf("console: managed orphan sweep: read configuration: %v", err)
		jobFailed(ctx, err)
	} else {
		for r := range snap.Config.Regions {
			set[r] = true
		}
	}
	for _, b := range boxes {
		if b.State != "terminated" && b.Region != "" {
			set[b.Region] = true
		}
	}
	regions := make([]string, 0, len(set))
	for r := range set {
		regions = append(regions, r)
	}
	sort.Strings(regions)
	return boxes, regions, nil
}

// managedSweepAccounts reports, once for each fleet, the boxes not
// terminated whose account this console has marked deleted. The console's own
// deletion refuses while there are any, but an account retired in the bucket
// some other way, or a database restored from before its deletion, still
// leaves them running with no member to remove them.
func (s *Server) managedSweepAccounts(ctx context.Context, boxes []managedBox) []managedSweepFinding {
	var out []managedSweepFinding
	judged := map[string]bool{}
	for _, b := range boxes {
		if b.State == "terminated" || judged[b.Fleet] {
			continue
		}
		judged[b.Fleet] = true
		deleted, err := s.store.managedAccountDeleted(ctx, b.Account)
		if err != nil {
			log.Printf("console: managed orphan sweep: account of %s: %v", b.Fleet, err)
			jobFailed(ctx, err)
			continue
		}
		if deleted {
			log.Printf("console: ERROR managed orphan sweep: fleet %s has boxes not terminated and its account %s is deleted; an operator must remove them", b.Fleet, b.Account)
			out = append(out, managedSweepFinding{Kind: managedSweepAccountDeleted, Region: b.Region, CloudID: b.CloudID, State: b.State, Fleet: b.Fleet, Label: b.Label, Op: b.OpID})
		}
	}
	return out
}

// managedSweepRegion compares region's complete listing with the box rows
// and logs each finding (O07-O10). A box not terminated whose cloud ID is
// not yet recorded is in flight (the worker's Find owns it) and is not
// compared.
func managedSweepRegion(region string, listed []compute.Instance, boxes []managedBox) []managedSweepFinding {
	listed = slices.Clone(listed)
	sort.Slice(listed, func(i, j int) bool { return listed[i].CloudID < listed[j].CloudID })
	rows := make(map[[2]string]managedBox, len(boxes))
	for _, b := range boxes {
		rows[[2]string{b.Fleet, b.Label}] = b
	}
	var out []managedSweepFinding
	seen := make(map[string]bool, len(listed))
	for _, m := range listed {
		seen[m.CloudID] = true
		id := m.Identity
		f := managedSweepFinding{Region: region, CloudID: m.CloudID, State: string(m.State), Fleet: id.Fleet, Label: id.Label, Op: id.Operation}
		b, ok := rows[[2]string{id.Fleet, id.Label}]
		live := m.State != compute.StateTerminated
		switch {
		case !ok:
			f.Kind = managedSweepUntracked
			log.Printf("console: ERROR managed orphan sweep: %s in %s carries this deployment's tags and no box record (fleet %s, label %s, op %s)", m.CloudID, region, id.Fleet, id.Label, id.Operation)
		case b.CloudID != "" && b.CloudID != m.CloudID:
			f.Kind = managedSweepCloudIDDiffers
			log.Printf("console: ERROR managed orphan sweep: %s/%s records machine %s but %s in %s carries its tags", b.Fleet, b.Label, b.CloudID, m.CloudID, region)
		case b.State == "terminated" && live:
			f.Kind = managedSweepTerminatedButLive
			log.Printf("console: ERROR managed orphan sweep: %s/%s is terminated here but machine %s is %s in %s", b.Fleet, b.Label, m.CloudID, m.State, region)
		case b.State != "terminated" && b.CloudID != "" && !live:
			f.Kind = managedSweepLiveButTerminated
			log.Printf("console: managed orphan sweep: %s/%s is %s here but machine %s is terminated in %s", b.Fleet, b.Label, b.State, m.CloudID, region)
		default:
			continue
		}
		out = append(out, f)
	}
	for _, b := range boxes {
		if b.State == "terminated" || b.CloudID == "" || b.Region != region || seen[b.CloudID] {
			continue
		}
		log.Printf("console: managed orphan sweep: %s/%s is %s here but machine %s is %s in %s", b.Fleet, b.Label, b.State, b.CloudID, managedSweepMissing, region)
		out = append(out, managedSweepFinding{Kind: managedSweepLiveButMissing, Region: region, CloudID: b.CloudID, State: managedSweepMissing, Fleet: b.Fleet, Label: b.Label, Op: b.OpID})
	}
	return out
}

// managedSweepStamp hands each live_but_terminated and live_but_missing
// finding on a suspectable ready box to Task 7 (noteManagedLostFromSweep,
// which re-reads the box under its fleet's lock): a suspicion only, the
// exact-ID lookup still decides.
func (s *Server) managedSweepStamp(ctx context.Context, findings []managedSweepFinding, boxes []managedBox, now time.Time) {
	rows := make(map[[2]string]managedBox, len(boxes))
	for _, b := range boxes {
		rows[[2]string{b.Fleet, b.Label}] = b
	}
	for _, f := range findings {
		if f.Kind != managedSweepLiveButTerminated && f.Kind != managedSweepLiveButMissing {
			continue
		}
		if b := rows[[2]string{f.Fleet, f.Label}]; b.CloudID == f.CloudID && managedSuspectable(b) {
			s.noteManagedLostFromSweep(ctx, b, now)
		}
	}
}
