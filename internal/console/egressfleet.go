// The grant-time fleet check (instance sizes and egress spec §4.2, ruling
// 8, #328): an egress allow may not open an address a box of this fleet
// holds. Each box publishes its addresses as its edges file's addrs
// (internal/edgesfile); the policy door checks the addresses a grant adds
// against every readable file under control/edges/, whatever its age, so a
// retired box's retained file keeps excluding its addresses until an
// operator removes it.
//
// The check fails closed on what it cannot see: a file it cannot read, a
// box whose file has no addrs (an older box), or a listing that failed
// refuses the grant. Boxes that publish no edges file at all (bucketless
// fleet boxes) cannot be checked; the grant goes through and the door's
// reply names them as not_checked.
//
// Only additions are checked (ruling C5): a revoke, a re-send of the same
// list or a size-only change reads nothing, so a store outage never holds
// one up. A grant reads the edges files through the console's AddrCache,
// so an unchanged control/edges/ costs one listing and no Gets.
package console

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// Door copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan2.md).
const (
	egressFleetHeldMsg       = "%s is an address of box %s. an egress allow cannot open a box of this fleet"
	egressFleetUnreadableMsg = "box %s's address list could not be read. try again in a minute"
	egressFleetOlderBoxMsg   = "box %s does not publish its addresses yet. upgrade it before granting an egress allow"
	egressFleetListMsg       = "the fleet's address lists could not be read. try again in a minute"
	egressFleetBoxesMsg      = "the fleet's list of boxes could not be read. try again in a minute"
)

// egressGrantCheck checks the addresses a grant adds (new minus old) against
// every readable edges file, whatever its age. notChecked: labels of
// non-stale boxes in systemBoxes that publish no edges file.
//
// The refusals, in order: an added address a file lists (409, naming the
// box); a listed file that could not be read (503, naming it); a file with
// no addrs (409, naming its box); a failed listing of control/edges/ or of
// the boxes (503). With nothing added it reads nothing.
func (s *Server) egressGrantCheck(ctx context.Context, added []netip.Addr) (notChecked []string, ref *doorRefusal) {
	if len(added) == 0 {
		return []string{}, nil
	}
	if s.cfg.Releases == nil {
		return nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: egressFleetListMsg}
	}
	inv, err := edgesfile.ReadAddrsCached(ctx, s.cfg.Releases, &s.egressAddrs)
	if err != nil {
		s.policyLogf("console: egress grant check: list %s: %v", edgesfile.Prefix, err)
		return nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: egressFleetListMsg}
	}
	for _, a := range added {
		if box, ok := inv.Holder(a); ok {
			return nil, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(egressFleetHeldMsg, a, box)}
		}
	}
	if len(inv.Unreadable) > 0 {
		s.policyLogf("console: egress grant check: unreadable edges files: %s", strings.Join(inv.Unreadable, ", "))
		return nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: fmt.Sprintf(egressFleetUnreadableMsg, edgesKeyBox(inv.Unreadable[0]))}
	}
	if len(inv.Missing) > 0 {
		return nil, &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(egressFleetOlderBoxMsg, inv.Missing[0])}
	}

	// Not checked: live boxes with no file. A partial box list would name
	// fewer boxes than cannot be checked, so it refuses like a failed one.
	boxes, partial, err := s.systemBoxes(ctx, false)
	if err != nil || partial {
		s.policyLogf("console: egress grant check: boxes (partial %t): %v", partial, err)
		return nil, &doorRefusal{Status: http.StatusServiceUnavailable, Msg: egressFleetBoxesMsg}
	}
	published := make(map[string]bool, len(inv.Boxes))
	for b := range inv.Boxes {
		published[b] = true
	}
	now := time.Now()
	notChecked = []string{}
	for _, b := range boxes {
		if published[b.Label] || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		notChecked = append(notChecked, b.Label)
	}
	slices.Sort(notChecked)
	return slices.Compact(notChecked), nil
}

// edgesKeyBox is the box an edges file's key names: control/edges/<box>.json.
func edgesKeyBox(key string) string {
	return strings.TrimSuffix(strings.TrimPrefix(key, edgesfile.Prefix), ".json")
}

// grantAdded is next minus old, as addresses: what a grant opens that the
// stored allow did not. next is the normalized list, so an entry that does
// not parse is refused with egressaddr's reason; an old entry that does not
// parse matches nothing.
func grantAdded(old, next []string) ([]netip.Addr, error) {
	had := make(map[netip.Addr]bool, len(old))
	for _, o := range old {
		if a, err := egressaddr.Parse(o); err == nil {
			had[a] = true
		}
	}
	var added []netip.Addr
	for _, n := range next {
		a, err := egressaddr.Parse(n)
		if err != nil {
			return nil, err
		}
		if !had[a] {
			had[a] = true
			added = append(added, a)
		}
	}
	return added, nil
}

// ---- the fleet-address report (spec §3a and §4.2, rulings 8 and 11) -------
//
// A grant is checked once, when it is made. A box can take an allowed
// address later, so the report checks every live allow again, on an edges
// change and on the backstop, and tells the operator. It changes nothing:
// the allow stays in force (ruling 8) until an operator removes it or moves
// the address.

const (
	// egressReportTick is how often StartEgressReport asks egressReportDue:
	// an in-memory check, plus a read of the console's own database when a
	// pass would otherwise be due. No store request.
	egressReportTick = 30 * time.Second
	// egressAlertEvery is how often one app's alert for one address may
	// repeat, per console process.
	egressAlertEvery = 24 * time.Hour
	// egressAlertTimeout bounds one alert send.
	egressAlertTimeout = 30 * time.Second
	// egressEdgesScope is the change-index scope every write under
	// control/edges/ bumps (release.ChangeScope).
	egressEdgesScope = "control/edges"
)

// pageEgressConflict sends the report's alert; a server's
// egressReport.page stands in for it in tests.
var pageEgressConflict = alerting.Page

// The report's alert (approved by delegation, Luna pass 2026-10-26): the
// subject names the address; the body names the app, the account's sqid, the
// address, the box and the app again.
const (
	egressConflictSubject = "Egress allow %s is now a fleet box's address."
	egressConflictBody    = "App %s in account id %s may reach %s, and box %s now holds that address. The allow is still in force. Set the whole list again without that address by running carlos apps set %s --egress-allow, or move the address off the box."
)

// egressConflictAlert is the report's alert.
func egressConflictAlert(sqid, app string, addr netip.Addr, box string) (subject, body string) {
	return fmt.Sprintf(egressConflictSubject, addr),
		fmt.Sprintf(egressConflictBody, app, sqid, addr, box, app)
}

// egressReportState is the report's memory. Every field after mu is guarded
// by it; now and page are set once, before the report starts.
type egressReportState struct {
	mu sync.Mutex
	// ran is whether a pass has run in this process; next is when the
	// backstop makes the next one due.
	ran  bool
	next time.Time
	// gen is the control/edges generation marked by the last pass, when
	// genOK (the watch could vouch for it then).
	gen   uint64
	genOK bool
	// conflicts is the last pass's findings, address -> box; nil before
	// the first pass.
	conflicts map[string]string
	// alerted is when each "<sqid>/<app> <addr>" alert was last sent.
	alerted map[string]time.Time

	now  func() time.Time                                             // nil: time.Now
	page func(ctx context.Context, level, subject, body string) error // nil: pageEgressConflict
}

func (s *Server) egressClock() time.Time {
	if f := s.egressReport.now; f != nil {
		return f()
	}
	return time.Now()
}

// egressEdgesGen is control/edges's generation as the record view's watch
// last observed it, or ok false with no view or a watch that cannot vouch.
func (s *Server) egressEdgesGen() (uint64, bool) {
	w := s.recordView.Watch()
	if w == nil {
		return 0, false
	}
	return w.Gen(egressEdgesScope)
}

// egressAllowed is one address of one app's allow.
type egressAllowed struct {
	sqid, app string
	addr      netip.Addr
}

// egressLiveAllows is every address of every live allow, read from the
// console's own policy rows (AppPolicyRowsContext) and opened with the key
// they were signed with. unopened names the rows that do not open (or hold
// an entry that does not parse): their allows are not checked.
func (s *Server) egressLiveAllows(ctx context.Context) (allows []egressAllowed, unopened []string, err error) {
	rows, err := s.store.AppPolicyRowsContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	pub := s.policyPub()
	for _, r := range rows {
		p, err := apppolicy.OpenKey(pub, r.Wire, r.Sqid, r.App)
		if err != nil {
			unopened = append(unopened, r.Sqid+"/"+r.App)
			continue
		}
		for _, e := range p.EgressAllow {
			a, err := egressaddr.Parse(e)
			if err != nil {
				unopened = append(unopened, r.Sqid+"/"+r.App)
				continue
			}
			allows = append(allows, egressAllowed{sqid: r.Sqid, app: r.App, addr: a})
		}
	}
	return allows, unopened, nil
}

// StartEgressReport is the fleet-address report's loop (spec §4.2): every
// egressReportTick it asks egressReportDue and runs egressReportPass when a
// pass is due. It returns at once without a deployment bucket.
//
// Ruling 11: no timer here reads the store. The tick reads memory and, when
// a pass would be due, the console's own database. A pass is due on a
// control/edges generation change, which it reads from the record view's
// watch (kept current by the run sweep's refresh with CARLOS_CHANGE_INDEX=read;
// the report never polls control/changes.json itself), and on the backstop,
// 30 to 33 minutes after the last pass: at most 48 a day, each one ETag
// listing of control/edges/ and a Get only of a file that changed.
//
// Every console reports, not only the policy writer (ruling C6): the report
// is read-only and takes no lease, and tying it to the writer lease, which
// is taken lazily, would leave it dark for hours after a roll. A deployment
// with two consoles may send each alert twice.
//
// The allows come from the console's own policy rows, not the bucket: the
// rows are the signed records this console wrote or adopted, and reading
// them costs no store request, where listing control/app-policy/ and
// fetching each object would cost a LIST and a GET per policy every pass.
func (s *Server) StartEgressReport(ctx context.Context) {
	if s.cfg.Releases == nil {
		return
	}
	t := time.NewTicker(egressReportTick)
	defer t.Stop()
	for {
		if s.egressReportDue(s.egressClock()) {
			if err := s.jobs.Run(ctx, "StartEgressReport", s.egressReportPass); err != nil {
				s.policyLogf("console: egress report: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// egressReportDue reports whether a pass should run at now. It makes no
// store request: it reads the report's memory, the watch's last
// observation, and (only when one of those makes a pass due) the console's
// own policy rows. A pass is due when one of these holds and at least one
// live allow exists, a row does not open (the pass logs it and requests
// nothing), or the last pass left findings to clear:
//
//   - no pass has run in this process;
//   - the backstop deadline has passed;
//   - the watch's control/edges generation differs from the one the last
//     pass marked, or the watch vouches for one now and the last pass
//     marked none (it ran while the watch could not vouch, so a write in
//     between is not known to have been read).
//
// A nil or unusable watch leaves only the first pass and the backstop. The
// pass marks the generation before it reads, so recovery costs one pass.
func (s *Server) egressReportDue(now time.Time) bool {
	st := &s.egressReport
	st.mu.Lock()
	due := !st.ran || !now.Before(st.next)
	if !due {
		if gen, ok := s.egressEdgesGen(); ok {
			due = !st.genOK || gen != st.gen
		}
	}
	findings := len(st.conflicts) > 0
	st.mu.Unlock()
	if !due {
		return false
	}
	if findings {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), egressReportTick)
	defer cancel()
	allows, unopened, err := s.egressLiveAllows(ctx)
	// A failed read, or a row that does not open, is due, so the pass says
	// why (and marks the schedule); with no allow it requests nothing.
	return err != nil || len(allows) > 0 || len(unopened) > 0
}

// egressReportPass checks every live allow against every box's published
// addresses. It marks the schedule and the edges generation first, so a
// write that lands during the read is caught by the next pass and a failed
// pass is not retried before the next change or backstop. Each allowed
// address a box holds goes into the findings, and raises an alert at most
// once per egressAlertEvery per app and address, in this console process;
// a send that fails gives its slot back. The findings replace the last
// pass's at the end; a pass that fails leaves them as they were. With no
// live allow it reads no store and clears the findings.
//
// A finding is cleared only when this pass establishes that it ended
// (final review F4): its address is no longer allowed, or the box was read
// in full and does not hold it (its file read with an address list, or the
// file gone from a listing with nothing unreadable). Where the box's file
// could not be read this time, or publishes no address list, the last
// finding is kept as it was, with no new alert, and the log says so.
func (s *Server) egressReportPass(ctx context.Context) error {
	now := s.egressClock()
	gen, genOK := s.egressEdgesGen()
	b := release.ChangeIndexBackstop
	st := &s.egressReport
	st.mu.Lock()
	st.ran, st.next = true, now.Add(b+rand.N(b/10))
	st.gen, st.genOK = gen, genOK
	st.mu.Unlock()

	allows, unopened, err := s.egressLiveAllows(ctx)
	if err != nil {
		return fmt.Errorf("app policy rows: %w", err)
	}
	if len(unopened) > 0 {
		slices.Sort(unopened)
		s.policyLogf("console: egress report: not checked, the recorded policy does not open: %s",
			strings.Join(slices.Compact(unopened), ", "))
	}
	conflicts := map[string]string{}
	if len(allows) > 0 {
		inv, err := edgesfile.ReadAddrsCached(ctx, s.cfg.Releases, &s.egressAddrs)
		if err != nil {
			return fmt.Errorf("list %s: %w", edgesfile.Prefix, err)
		}
		if len(inv.Unreadable) > 0 {
			s.policyLogf("console: egress report: unreadable edges files, their addresses not checked: %s", strings.Join(inv.Unreadable, ", "))
		}
		allowed := map[string]bool{}
		for _, a := range allows {
			allowed[a.addr.String()] = true
			box, ok := inv.Holder(a.addr)
			if !ok {
				continue
			}
			conflicts[a.addr.String()] = box
			s.egressAlert(ctx, a, box, now)
		}
		st.mu.Lock()
		last := maps.Clone(st.conflicts)
		st.mu.Unlock()
		var kept []string
		for addr, box := range last {
			if _, found := conflicts[addr]; found || !allowed[addr] || egressBoxReadInFull(inv, box) {
				continue
			}
			conflicts[addr] = box
			kept = append(kept, addr+" on "+box)
		}
		if len(kept) > 0 {
			slices.Sort(kept)
			s.policyLogf("console: egress report: kept, the box's addresses were not read in full: %s", strings.Join(kept, ", "))
		}
	}
	st.mu.Lock()
	st.conflicts = conflicts
	st.mu.Unlock()
	return nil
}

// egressBoxReadInFull is whether inv establishes box's whole address list:
// its file read with an address list, and no file of it unreadable or
// without one; or no file of it listed at all while every listed file was
// read (an unreadable file might be its). An unreadable file is matched to
// its box by its key (control/edges/<box>.json).
func egressBoxReadInFull(inv edgesfile.AddrInventory, box string) bool {
	if slices.Contains(inv.Missing, box) {
		return false
	}
	for _, key := range inv.Unreadable {
		if edgesKeyBox(key) == box {
			return false
		}
	}
	if _, ok := inv.Boxes[box]; ok {
		return true
	}
	return len(inv.Unreadable) == 0
}

// egressAlert sends a's alert unless one went out for the same app and
// address within egressAlertEvery. The slot is taken before the send and
// given back if it fails, so the next pass tries again.
func (s *Server) egressAlert(ctx context.Context, a egressAllowed, box string, now time.Time) {
	key := a.sqid + "/" + a.app + " " + a.addr.String()
	st := &s.egressReport
	st.mu.Lock()
	if at, ok := st.alerted[key]; ok && now.Sub(at) < egressAlertEvery {
		st.mu.Unlock()
		return
	}
	if st.alerted == nil {
		st.alerted = map[string]time.Time{}
	}
	st.alerted[key] = now
	page := st.page
	st.mu.Unlock()
	if page == nil {
		page = pageEgressConflict
	}
	subject, body := egressConflictAlert(a.sqid, a.app, a.addr, box)
	sctx, cancel := context.WithTimeout(ctx, egressAlertTimeout)
	defer cancel()
	if err := page(sctx, alerting.LevelWarning, subject, body); err != nil {
		st.mu.Lock()
		if at, ok := st.alerted[key]; ok && at.Equal(now) {
			delete(st.alerted, key)
		}
		st.mu.Unlock()
		s.policyLogf("console: egress report: alert for %s on box %s: %v", key, box, err)
	}
}

// egressConflicts is the last pass's findings, allowed address -> the box
// that holds it, or nil before the first pass. The map is a copy.
func (s *Server) egressConflicts() map[string]string {
	st := &s.egressReport
	st.mu.Lock()
	defer st.mu.Unlock()
	return maps.Clone(st.conflicts)
}
