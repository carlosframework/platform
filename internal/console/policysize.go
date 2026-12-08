// The console's size check (instance sizes and egress spec §5.5, #329,
// plan 3 Task 9): a size may not exceed a quarter of the memory of the
// smallest box the app or instance can be placed on, and a size above
// standard needs every such box's memory total to be known.
//
// The boxes come from the box listings, not from edges files (Astra plan
// R2-5): the platform's status reports and the account's fleet rosters.
// The totals come from the edges files, joined on the file's box, and
// otherwise from the box's own fresh status report. Fleet boxes publish no
// edges file, so theirs come from their fleet's status reports; a box with
// neither is unknown, and only small and standard can be set while it can
// take the app.
//
// Request budget (spec §3a, ruling 11): everything here is read only by a
// policy PUT that changes a size, never on an egress-only change and never
// on a timer.
package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Door copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan3.md IP3-01 to IP3-03).
const (
	sizeQuarterMsg = "%s is more than a quarter of the memory on %s (%d MiB). choose a smaller size"
	sizeNoTotalMsg = "%s does not publish its memory total, so only small and standard can be set. upgrade the box, then try again"
	sizeUnreadMsg  = "could not read every box's memory total, so only small and standard can be set. try again in a minute"
)

// sizeBox is one box a size may land on. TotalMiB 0 is unknown. fleet is
// the fleet a fleet box belongs to ("" for a platform box); report is the
// box's own status report as sizeBoxes read it (status/boxes/<box>.json, or
// fleets/<fleet>/status/boxes/<box>.json for a fleet box), nil when it has
// none or it could not be read.
type sizeBox struct {
	Box, Region string
	TotalMiB    int64
	fleet       string
	report      *status.Box
	// atFleetFloor: the box's heartbeat says it can read a fleet size
	// (fleetSizesBoxAtFloor; #892 S2 P3).
	atFleetFloor bool
	// atProcessFloor: the box's heartbeat says it runs a sized worker in a
	// slice of its own (processSizesBoxAtFloor; #1743, spec §6.8).
	// hostClaims, gvisor and sandboxKnown are fleetBoxView's HostClaims,
	// GVisor and SandboxKnown: the box modes in which no worker runs, and
	// whether the box said which sandbox it runs. Ask processSizeAdmissible,
	// which fails closed on an unknown sandbox, not the flags one by one.
	atProcessFloor, hostClaims, gvisor, sandboxKnown bool
	// draining: a fleet box's roster row is draining (DrainingSince set).
	draining bool
}

// sizeCommittedBox is one box's committed figure for the door's reply:
// information, never a gate.
type sizeCommittedBox struct {
	Box          string `json:"box"`
	CommittedMiB int64  `json:"committed_mib"`
	TotalMiB     int64  `json:"total_mib"`
	FreeMiB      int64  `json:"free_mib"`
}

// sizeBoxes is the boxes recs can be placed on, sorted by label, with each
// one's memory total.
//
// A record placed on a fleet (registry.FleetPlacement of its Region) runs
// on that fleet's boxes and nowhere else (#875): it makes no platform box
// eligible. With no records, appFleet is the fleet the app is placed on
// ("" for none) and stands in for them. When every record, or the app, is
// placed on a fleet, the eligible boxes are the active roster rows of those
// fleets alone, and no platform listing is read.
//
// Otherwise eligible are the platform boxes of status.LoadBoxesComplete and
// the active roster rows of every fleet the account owns. With records, a
// platform box counts when it is not stale and in the region of one of
// them (homeRegionIn on both sides) and its known served_pools do not
// exclude that record, or when its edges file lists one of their hosts.
// Both paths require fresh status. With no records, defaultPool applies
// across regions; nil means the pool is unknown and excludes no box.
// Every active fleet box of the account counts.
//
// A placed fleet the account does not own, or that is gone, leaves the
// read incomplete.
//
// A box's total is, in order: its edges file's box_mem_total_mib; region
// HA's headroom mem_total_mib (ruling C3); its own status report's
// mem_total_bytes, when that report is not stale. None of them is 0.
//
// complete is false when a status report could not be read, the registry
// or a fleet's roster could not be read, or an edges file could not be read
// or parsed. A failed listing of the status reports or of control/edges/ is
// the error, and no boxes.
//
// fleetOnly (#892 S2, the fleet sizes' first condition) reports that every
// box recs can be placed on is a box of a fleet the account owns: every
// record (or, with none, the app) is placed on a fleet, every such fleet
// is one of the account's, and no record routes to an address the
// platform does not run (Addr, Addrs).
func (s *Server) sizeBoxes(ctx context.Context, acct *Account, recs []provision.Record, defaultPool *string, appFleet string) (boxes []sizeBox, complete, fleetOnly bool, err error) {
	if s.cfg.Releases == nil {
		return nil, false, false, errors.New("no deployment bucket")
	}
	placed := map[string]bool{}
	var platformRecs []provision.Record
	external := false
	for _, r := range recs {
		if f, ok := registry.FleetPlacement(r.Region); ok {
			placed[f] = true
		} else {
			platformRecs = append(platformRecs, r)
		}
		external = external || r.Addr != "" || len(r.Addrs) > 0
	}
	if len(recs) == 0 && appFleet != "" {
		placed[appFleet] = true
	}
	fleetOnly = len(placed) > 0 && len(platformRecs) == 0
	onlyPlaced := fleetOnly
	complete = true
	if !onlyPlaced {
		boxes, complete, err = s.sizePlatformBoxes(ctx, platformRecs, defaultPool)
		if err != nil {
			return nil, false, false, err
		}
	}

	reg, fleets, err := s.systemFleets()
	if err != nil {
		s.policyLogf("console: size check: fleets: %v", err)
		complete = false
	}
	found := map[string]bool{}
	for _, f := range fleets {
		if f.Account != acct.Sqid || (onlyPlaced && !placed[f.Name]) {
			continue
		}
		found[f.Name] = true
		roster, err := reg.ListFleetBoxes(f.Name)
		if err != nil {
			s.policyLogf("console: size check: fleet %s roster: %v", f.Name, err)
			complete = false
			continue
		}
		// The fleet's own status reports, the prefix systemBoxes reads.
		// Read only when the fleet has an active box.
		active := slices.IndexFunc(roster, func(fb registry.FleetBox) bool { return fb.Status == "active" }) >= 0
		var fleetReports map[string]*status.Box
		if active {
			fr, frComplete, err := status.LoadBoxesComplete(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+f.Name+"/"))
			if err != nil || !frComplete {
				s.policyLogf("console: size check: fleet %s status reports (complete %t): %v", f.Name, frComplete, err)
				complete = false
			}
			fleetReports = make(map[string]*status.Box, len(fr))
			for i := range fr {
				if _, dup := fleetReports[fr[i].Label]; !dup {
					fleetReports[fr[i].Label] = &fr[i]
				}
			}
		}
		for _, fb := range roster {
			if fb.Status != "active" {
				continue
			}
			sb := sizeBox{Box: fb.Label, fleet: f.Name, report: fleetReports[fb.Label], draining: fb.DrainingSince != 0}
			if sb.report != nil {
				sb.Region = sb.report.Region
				sb.atFleetFloor = fleetSizesBoxAtFloor(sb.report.Metrics)
				sb.setProcessFacts(sb.report.Metrics)
			}
			boxes = append(boxes, sb)
		}
	}
	for f := range placed {
		if !found[f] && err == nil {
			s.policyLogf("console: size check: placed fleet %s is not one of the account's fleets", f)
			complete = false
			fleetOnly = false
		}
	}
	fleetOnly = fleetOnly && !external
	// A box with no total in an edges file falls back to its own status
	// report's memory total, when the report is fresh (ruling, Task 9
	// review): fleet boxes publish no edges file, so this is their total.
	now := time.Now()
	for i := range boxes {
		b := &boxes[i]
		if b.TotalMiB > 0 || b.report == nil || status.BoxStale(*b.report, now, status.SnapshotPeriod) {
			continue
		}
		if m := b.report.Metrics; m != nil && m.MemTotalBytes != nil && *m.MemTotalBytes > 0 {
			b.TotalMiB = *m.MemTotalBytes >> 20
		}
	}
	slices.SortStableFunc(boxes, func(a, b sizeBox) int { return strings.Compare(a.Box, b.Box) })
	return boxes, complete, fleetOnly, nil
}

// sizePlatformBoxes is sizeBoxes's platform half: the eligible platform
// boxes for recs (none of them fleet-placed), or for defaultPool with no
// records, each with its edges file total.
func (s *Server) sizePlatformBoxes(ctx context.Context, recs []provision.Record, defaultPool *string) (boxes []sizeBox, complete bool, err error) {
	reports, complete, err := status.LoadBoxesComplete(ctx, s.cfg.Releases)
	if err != nil {
		return nil, false, fmt.Errorf("status reports: %w", err)
	}
	snap, err := readEdgesSnapshot(ctx, s.cfg.Releases)
	if err != nil {
		return nil, false, fmt.Errorf("list %s: %w", edgesfile.Prefix, err)
	}
	complete = complete && snap.Complete

	files := map[string]sizeEdges{}
	for _, f := range snap.Files {
		files[f.Box] = files[f.Box].join(f)
	}
	hosts := map[string]bool{}
	regions := map[string][]string{}
	for _, r := range recs {
		hosts[r.Host] = true
		region := s.homeRegionIn(r.Region)
		regions[region] = append(regions[region], r.Pool)
	}
	now := time.Now()
	seen := map[string]bool{}
	for i, b := range reports {
		if b.Label == "" || seen[b.Label] {
			continue
		}
		stale := status.BoxStale(b, now, status.SnapshotPeriod)
		f := files[b.Label]
		if stale {
			continue
		}
		if len(recs) == 0 {
			if defaultPool != nil && !f.mayServe(*defaultPool) {
				continue
			}
		} else {
			eligible := f.servesAny(hosts)
			for _, pool := range regions[s.homeRegionIn(b.Region)] {
				eligible = eligible || f.mayServe(pool)
			}
			if !eligible {
				continue
			}
		}
		seen[b.Label] = true
		sb := sizeBox{Box: b.Label, Region: b.Region, TotalMiB: f.total, report: &reports[i], atFleetFloor: fleetSizesBoxAtFloor(b.Metrics)}
		sb.setProcessFacts(b.Metrics)
		boxes = append(boxes, sb)
	}
	return boxes, complete, nil
}

// sizeEdges is what the size check takes from a box's edges files: its
// total, served pools and the hosts it serves. Two files naming one box
// join conservatively: an unknown total, or the smaller one; either file
// may keep the box eligible for a pool.
type sizeEdges struct {
	listed bool
	total  int64
	hosts  map[string]bool
	pools  []edgesfile.PoolEvidence
}

func (e sizeEdges) join(f edgesfile.PlacementView) sizeEdges {
	t := f.BoxMemTotalMiB
	if t <= 0 && f.Headroom != nil {
		t = f.Headroom.MemTotalMiB
	}
	t = max(t, 0)
	switch {
	case !e.listed:
		e.total = t
	case e.total == 0 || t == 0:
		e.total = 0
	default:
		e.total = min(e.total, t)
	}
	e.pools = append(e.pools, f.ServedPools)
	e.listed = true
	if e.hosts == nil {
		e.hosts = map[string]bool{}
	}
	for h := range f.Hosts {
		e.hosts[h] = true
	}
	return e
}

// Unknown or conflicting files keep a box eligible. Only unanimous positive
// pool exclusions can remove a box from a size check.
func (e sizeEdges) mayServe(pool string) bool {
	if !e.listed {
		return true
	}
	for _, evidence := range e.pools {
		pools, known := evidence.Pools()
		if !known || slices.Contains(pools, pool) {
			return true
		}
	}
	return false
}

func (e sizeEdges) servesAny(hosts map[string]bool) bool {
	for h := range e.hosts {
		if hosts[h] {
			return true
		}
	}
	return false
}

// sizeCapacityCheck refuses size for recs's boxes (sizeBoxes), and returns
// the boxes it checked. Above standard: 503 (string 3) when the read is not
// complete, as plan 2's egressFleetBoxesMsg path does (ruling C7), then 409
// (string 2) naming the first box, by label, whose total is unknown. For
// any size: 409 (string 1) when the size's MemoryMax is more than a quarter
// of the smallest known total, naming that box. small and standard are
// never refused for an unknown total or an incomplete read.
//
// A fleet size is judged by fleetSizeRefusal instead (#892 S2): the quarter
// rule never applies to it. For the policy door (ov, nil elsewhere) the
// overlap rule (policyOverlapCheck, #892) runs first, over the same read.
func (s *Server) sizeCapacityCheck(ctx context.Context, acct *Account, recs []provision.Record, size cgroup.Size, defaultPool *string, appFleet string, ov *policyOverlap) ([]sizeBox, *doorRefusal) {
	boxes, complete, fleetOnly, err := s.sizeBoxes(ctx, acct, recs, defaultPool, appFleet)
	if err != nil {
		s.policyLogf("console: size check: %v", err)
		complete = false
	}
	if cgroup.FleetSize(size.Name) {
		if ref := s.policyOverlapCheck(ctx, acct, ov, recs, boxes, complete, fleetOnly, err); ref != nil {
			return boxes, ref
		}
		if ref := fleetSizeRefusal(boxes, complete, fleetOnly, size); ref != nil {
			return boxes, ref
		}
		return boxes, s.fleetSizesFloorRefusal(boxes)
	}
	return boxes, sizeRefusal(boxes, complete, size)
}

// sizeRefusal is sizeCapacityCheck's rule over one read; boxes are sorted
// by label.
func sizeRefusal(boxes []sizeBox, complete bool, size cgroup.Size) *doorRefusal {
	if sizeAboveStandard(size) {
		if !complete {
			return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
		}
		for _, b := range boxes {
			if b.TotalMiB == 0 {
				return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(sizeNoTotalMsg, b.Box)}
			}
		}
	}
	var smallest *sizeBox
	for i := range boxes {
		if b := &boxes[i]; b.TotalMiB > 0 && (smallest == nil || b.TotalMiB < smallest.TotalMiB) {
			smallest = b
		}
	}
	if smallest != nil && !sizeFits(smallest.TotalMiB, size) {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(sizeQuarterMsg, size.Name, smallest.Box, smallest.TotalMiB)}
	}
	return nil
}

func sizeAboveStandard(size cgroup.Size) bool {
	std, _ := cgroup.SizeByName("standard")
	return size.Limit.MemoryMax > std.Limit.MemoryMax
}

// sizeCommitted is each box's committed figure from the status report
// sizeBoxes read for it (a fleet box's under its fleet's prefix): the sum
// of its awake instances' sizes, its memory total and its available memory,
// in MiB. A box with no report, or a report lacking one of the three, is
// left out. It reads nothing: the reports are the size check's own.
func sizeCommitted(boxes []sizeBox) []sizeCommittedBox {
	var out []sizeCommittedBox
	for _, b := range boxes {
		if b.report == nil {
			continue
		}
		m := b.report.Metrics
		if m == nil || m.SizeCommittedMiB == nil || m.MemTotalBytes == nil || m.MemAvailBytes == nil {
			continue
		}
		out = append(out, sizeCommittedBox{Box: b.Box, CommittedMiB: *m.SizeCommittedMiB,
			TotalMiB: *m.MemTotalBytes >> 20, FreeMiB: *m.MemAvailBytes >> 20})
	}
	return out
}

// policySizeCheck is the door's size check (handleAPIPolicyPut, after
// applyPolicyChange and before checkEgressGrant and the audit). It runs only
// for a PUT that changes a size: a default_size set to a size other than
// the stored one, checked against every record of the app; a size override
// set or replaced on a host, checked against that host's record. Clearing a
// size (except one that exposes a larger fleet-size default), re-sending
// the one in force and an egress-only change read nothing. On success it
// answers each checked box's committed figure.
//
// A change to a fleet size (#892 S2) is checked app-wide instead, whichever
// instance's size changes: the largest fleet size of next (appFleetSize)
// against every possible destination of every record of the app
// (fleetSizeRefusal), and it answers PS-2-C03 warnings (fleetSizeWarnings,
// P8), never a refusal. Before that room check, over the same read, every
// instance whose size goes up to a fleet size is judged by the overlap rule
// at the app's copies (policyOverlapRefusal, PS-2-C16).
//
// The fleet-size branch also passes the FleetSizesFloor barrier
// (replicaPolicyBarrier). Its caller holds replicaFloorMu (lockFleetSizes)
// whenever policyChecksFleetSize says a fleet size is checked, from here
// through the publication.
func (s *Server) policySizeCheck(ctx context.Context, acct *Account, app string, old, next apppolicy.Policy, req policyPutReq) ([]sizeCommittedBox, []string, *doorRefusal) {
	checks := policySizeChecks(old, next, req)
	if len(checks) == 0 {
		return nil, nil, nil
	}
	var checked []sizeBox
	var warnings []string
	seen := map[[2]string]bool{}
	fleetChecked := false
	for _, c := range checks {
		if cgroup.FleetSize(c.size.Name) {
			if fleetChecked {
				continue
			}
			fleetChecked = true
			// The whole app, at its largest fleet size, which is at least
			// this one.
			c = policySizeCheckItem{size: c.size}
			if fs, ok := appFleetSize(next); ok {
				c.size = fs
			}
		}
		recs, ok := s.policySizeRecords(ctx, acct, app, c.host)
		if !ok && sizeAboveStandard(c.size) {
			return nil, nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
		}
		// Only a complete empty record set may use the app's default pool.
		// Unread records or manifests retain the conservative all-box check.
		var defaultPool *string
		appFleet := ""
		if ok && len(recs) == 0 {
			// An app placed on a fleet is sized against that fleet's boxes
			// alone (#875), whatever its default pool.
			placement, err := s.sizeAppPlacement(acct, app)
			switch {
			case err == nil:
				appFleet, _ = registry.FleetPlacement(placement)
			case sizeAboveStandard(c.size):
				s.policyLogf("console: size check %s/%s: placement: %v", acct.Sqid, app, err)
				return nil, nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
			}
		}
		if ok && len(recs) == 0 && appFleet == "" {
			manifest, err := provision.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app)
			switch {
			case err == nil:
				defaultPool = &manifest.Pool
			case errors.Is(err, os.ErrNotExist):
				pool := ""
				defaultPool = &pool
			case sizeAboveStandard(c.size):
				return nil, nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: sizeUnreadMsg}
			}
		}
		boxes, ref := s.sizeCapacityCheck(ctx, acct, recs, c.size, defaultPool, appFleet, &policyOverlap{app: app, old: old, next: next})
		if ref != nil {
			return nil, nil, ref
		}
		if cgroup.FleetSize(c.size.Name) {
			if ref := s.replicaPolicyBarrier(ctx, acct, app, release.FleetSizesFloor); ref != nil {
				return nil, nil, ref
			}
			if hook := s.replicaFloorHooks.sizeLocked; hook != nil {
				hook()
			}
			warnings = append(warnings, fleetSizeWarnings(boxes, recs, next)...)
		}
		for _, b := range boxes {
			if k := [2]string{b.fleet, b.Box}; !seen[k] {
				seen[k] = true
				checked = append(checked, b)
			}
		}
	}
	slices.SortStableFunc(checked, func(a, b sizeBox) int { return strings.Compare(a.Box, b.Box) })
	return sizeCommitted(checked), warnings, nil
}

// policySizeCheckItem is one size policySizeCheck judges: for host, or
// for the whole app when host is "".
type policySizeCheckItem struct {
	size cgroup.Size
	host string
}

// policySizeChecks is the sizes a PUT changes: a default_size set to a
// size other than the stored one, and a size override set or replaced on
// a host. Clearing an override that exposes a larger fleet-size default
// gives that default (policyClearedOverrideChecks, #892). Any other clear,
// re-sending the size in force and an egress-only change give none.
func policySizeChecks(old, next apppolicy.Policy, req policyPutReq) []policySizeCheckItem {
	var checks []policySizeCheckItem
	if req.DefaultSize != nil && next.DefaultSize != "" && next.DefaultSize != old.DefaultSize {
		if sz, ok := cgroup.SizeByName(next.DefaultSize); ok {
			checks = append(checks, policySizeCheckItem{size: sz})
		}
	}
	checks = append(checks, policyClearedOverrideChecks(old, next, req)...)
	if req.Size != nil && req.Size.Value != policySizeValueDefault {
		host := strings.ToLower(req.Size.Host)
		o, had := old.Sizes[host]
		n, has := next.Sizes[host]
		if has && (!had || o.Size != n.Size || !o.CreatedAt.Equal(n.CreatedAt)) {
			if sz, ok := cgroup.SizeByName(n.Size); ok {
				checks = append(checks, policySizeCheckItem{size: sz, host: host})
			}
		}
	}
	return checks
}

// policyChecksFleetSize: policySizeCheck will judge a fleet size for this
// PUT, so its caller takes replicaFloorMu first (#892 S2 P3, R11).
func policyChecksFleetSize(old, next apppolicy.Policy, req policyPutReq) bool {
	for _, c := range policySizeChecks(old, next, req) {
		if cgroup.FleetSize(c.size.Name) {
			return true
		}
	}
	return false
}

// policySizeRecords is the records a size check covers: host's own, or
// every record of the app for host "". ok is false when they could not all
// be read (a failed read, too many, or one that does not decode).
func (s *Server) policySizeRecords(ctx context.Context, acct *Account, app, host string) ([]provision.Record, bool) {
	if host != "" {
		rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
		if err != nil {
			s.policyLogf("console: size check %s/%s: record %s: %v", acct.Sqid, app, host, err)
			return nil, false
		}
		return []provision.Record{*rec}, true
	}
	recs, unreadable, err := s.listRecordsStrict(ctx, acct.Sqid, app, instanceListMax)
	if err != nil || len(unreadable) > 0 {
		s.policyLogf("console: size check %s/%s: records (%d unreadable): %v", acct.Sqid, app, len(unreadable), err)
		return nil, false
	}
	return recs, true
}

// sizeAppPlacement is the app's placement as the change door reads it
// (appPlacement); with no registry, the stored column alone.
func (s *Server) sizeAppPlacement(acct *Account, app string) (string, error) {
	if s.cfg.Registry == "" {
		return s.store.AppPlacement(acct.ID, app)
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		return "", err
	}
	return s.appPlacement(reg, acct, app)
}
