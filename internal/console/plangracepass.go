package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// planGracePassInterval is how often the grace pass measures. The figures
// it reads move hourly (the economics pass) or daily (the storage sweep).
const planGracePassInterval = time.Hour

// planNoticeDeliveryTimeout bounds one owner email.
const planNoticeDeliveryTimeout = 15 * time.Second

// StartPlanGracePass measures every plan-governed account against its
// effective limits, keeps each cap's grace clock and warns owners (plans
// 4a, spec §6): now, then hourly. With no catalog it measures nothing, but
// still runs the email submission reap for every account (Fable P2-5).
func (s *Server) StartPlanGracePass(ctx context.Context) {
	if s.cfg.Releases == nil {
		return
	}
	t := time.NewTicker(planGracePassInterval)
	defer t.Stop()
	for {
		_ = s.jobs.Run(ctx, "StartPlanGracePass", func(ctx context.Context) error { s.planGracePass(ctx, time.Now()); return nil })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// planGracePass is one pass at the given clock. One account's failure
// never stops the others; a cap that cannot be measured keeps its row. The
// email submission reap (gap G4, ruled 2026-11-13) runs for every account,
// whether or not a catalog governs it or the account is exempt from plans
// (Fable P2-5): it is not a plan measure.
func (s *Server) planGracePass(ctx context.Context, now time.Time) {
	if s.cfg.Releases == nil {
		return
	}
	accts, err := s.store.Accounts()
	if err != nil {
		log.Printf("console: plan grace: accounts: %v", err)
		jobFailed(ctx, fmt.Errorf("plan grace: accounts: %w", err))
		return
	}
	for i := range accts {
		if ctx.Err() != nil {
			return
		}
		if s.cfg.PlanCatalog != nil {
			if err := s.planGraceAccount(ctx, &accts[i], now); err != nil {
				log.Printf("console: plan grace %s: %v", accts[i].Sqid, err)
				jobFailed(ctx, fmt.Errorf("plan grace %s: %w", accts[i].Sqid, err))
			}
		}
		// The app-level user of an app switched to submission goes once
		// its SMTP key has gone unused for a week (gap G4, ruled
		// 2026-11-13).
		if err := s.reapSubmittedAppUsers(ctx, &accts[i], now); err != nil {
			log.Printf("console: plan grace %s: submission reap: %v", accts[i].Sqid, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: submission reap: %w", accts[i].Sqid, err))
		}
	}
}

// planGraceAccount is one account's grace pass, under the account's lapse
// lock so it cannot interleave with a plan change or a keep save.
func (s *Server) planGraceAccount(ctx context.Context, acct *Account, now time.Time) error {
	defer s.lapseLock(acct.ID)()
	return s.planGraceAccountLocked(ctx, acct, now)
}

// lapseLock takes the account's lapse lock and returns its unlock.
func (s *Server) lapseLock(accountID int64) func() {
	m, _ := s.lapseLocks.LoadOrStore(accountID, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// planGraceAccountLocked is planGraceAccount for a caller holding the
// account's lapse lock.
func (s *Server) planGraceAccountLocked(ctx context.Context, acct *Account, now time.Time) error {
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		return err
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return err
	}
	prev, err := s.store.CapStates(acct.ID)
	if err != nil {
		return err
	}
	byCap := map[capID]*capState{}
	for i := range prev {
		byCap[prev[i].Cap] = &prev[i]
	}
	measures, errs := s.measureCaps(ctx, acct, l, now)
	// Plans 4d: an eligible account's leftovers. An inventory that cannot
	// be read keeps both leftover rows and changes nothing turned off.
	eligible := s.store.lapseEligible(row)
	var inv *lapseInventory
	if eligible {
		var invErr error
		if inv, invErr = s.lapseInventory(ctx, acct); invErr != nil {
			for c := range measureLeftovers(&lapseInventory{}, l) {
				errs[c] = invErr
			}
		} else {
			for c, m := range measureLeftovers(inv, l) {
				measures[c] = m
			}
		}
	}
	var states []capState
	for _, c := range capOrder {
		m, measured := measures[c]
		switch {
		case measured:
			before := byCap[c]
			if before != nil && before.FirstOver.Before(m.Since) {
				before = nil
			}
			if m.Since.After(now) {
				now = m.Since // read while this pass ran
			}
			st := evaluateCap(before, c, m.Used, m.Limit, now)
			st.AccountID = acct.ID
			if err := s.store.PutCapState(st); err != nil {
				return err
			}
			states = append(states, st)
			if c == capStorage {
				if err := s.convergeStorageDeny(ctx, acct, st, true, now); err != nil {
					log.Printf("console: plan grace %s: storage stage: %v", acct.Sqid, err)
					jobFailed(ctx, fmt.Errorf("plan grace %s: storage stage: %w", acct.Sqid, err))
				}
			}
		case errs[c] != nil:
			log.Printf("console: plan grace %s: %s: %v (row kept)", acct.Sqid, c, errs[c])
			jobFailed(ctx, fmt.Errorf("plan grace %s: %s: %w (row kept)", acct.Sqid, c, errs[c]))
			if p := byCap[c]; p != nil {
				states = append(states, *p)
			}
		case byCap[c] != nil:
			if err := s.store.DeleteCapState(acct.ID, c); err != nil {
				return err
			}
		}
	}
	byState := map[capID]capState{}
	measuredCaps, offeredCaps := map[capID]bool{}, map[capID]bool{}
	for _, st := range states {
		byState[st.Cap] = st
	}
	for _, c := range capOrder {
		_, m := measures[c]
		measuredCaps[c], offeredCaps[c] = m, m || errs[c] != nil
	}
	if err := s.convergeThrottle(ctx, acct, byState, measuredCaps, offeredCaps, now); err != nil {
		log.Printf("console: plan grace %s: throttle: %v", acct.Sqid, err)
		jobFailed(ctx, fmt.Errorf("plan grace %s: throttle: %w", acct.Sqid, err))
	}
	if _, measured := measures[capStorage]; !measured && errs[capStorage] == nil {
		// The plan sets no storage limit: nothing can be over it.
		if err := s.clearStorageDeny(ctx, acct, now); err != nil {
			log.Printf("console: plan grace %s: storage clear: %v", acct.Sqid, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: storage clear: %w", acct.Sqid, err))
		}
	}
	if s.lapseBeforeConverge != nil {
		s.lapseBeforeConverge()
	}
	switch {
	case eligible && inv != nil:
		if err := s.convergeLapse(ctx, acct, row, l, byState, inv, now); err != nil {
			log.Printf("console: plan grace %s: lapse: %v", acct.Sqid, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: lapse: %w", acct.Sqid, err))
		}
	case !eligible:
		if err := s.clearLapseOff(ctx, acct, row, now); err != nil {
			log.Printf("console: plan grace %s: lapse clear: %v", acct.Sqid, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: lapse clear: %w", acct.Sqid, err))
		}
	}
	if s.cfg.MailProvisioner != nil {
		if err := s.resumePlanMail(ctx, acct); err != nil {
			log.Printf("console: plan grace %s: mail resume: %v", acct.Sqid, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: mail resume: %w", acct.Sqid, err))
		}
	}
	return s.notifyPlanOwners(ctx, acct, states, now)
}

// noticeDue is whether st should go out in this pass's email: the first
// 80% warning of the period, the first over, then a reminder a day. Once a
// lapse has turned things off (stage "lapse_off", plans 4d) the reminder
// is weekly instead, and goes at once when something more is turned off
// (lastOff, the newest turned off of the cap's kind).
func noticeDue(st capState, now time.Time, stage string, lastOff time.Time) bool {
	if st.Cap == capUnpaidBoxes {
		return boxNoticeDue(st, now)
	}
	if stage == "lapse_off" && st.Level.over() {
		return st.RemindedAt.IsZero() || st.RemindedAt.Before(lastOff) || !now.Before(st.RemindedAt.Add(7*24*time.Hour))
	}
	switch {
	case st.Level == levelWarn:
		return st.WarnedAt.IsZero()
	case st.Level.over():
		return st.RemindedAt.IsZero() || st.RemindedAt.Before(st.FirstOver) || !now.Before(st.RemindedAt.Add(24*time.Hour))
	}
	return false
}

// notifyPlanOwners sends one email per owner listing every cap that is
// due, and one of its own about boxes nobody pays for, whose way out is
// another. Marks are set, and notice recorded, only when at least one
// owner's delivery was accepted; otherwise the next pass tries again. A
// linked account's owners are its platform's (planNoticeRecipients), so
// their notice counts for afterGraceDue as an owner's does.
func (s *Server) notifyPlanOwners(ctx context.Context, acct *Account, states []capState, now time.Time) error {
	stage := s.planStage(ctx, acct, now)
	lastOff := s.lapseLastOff(acct)
	var due, unpaid []capState
	for _, st := range s.withoutPaidBoxes(ctx, acct.ID, states) {
		stg := ""
		if stage != nil {
			stg = stage(st)
		}
		switch {
		case !noticeDue(st, now, stg, lastOff[st.Cap]):
		case st.Cap == capUnpaidBoxes:
			unpaid = append(unpaid, st)
		default:
			due = append(due, st)
		}
	}
	if len(due)+len(unpaid) == 0 || (s.consoleMail == nil && s.sendFederated == nil) {
		return nil
	}
	owners, platform, err := s.planNoticeRecipients(ctx, acct)
	if err != nil || len(owners) == 0 {
		return err
	}
	var boxErr error
	if len(unpaid) > 0 {
		subject, body, err := s.unpaidBoxesEmail(ctx, acct, unpaid[0], now)
		if err == nil {
			err = s.sendPlanNotice(ctx, acct, owners, subject, body, unpaid, now)
		}
		boxErr = err
	}
	if len(due) == 0 {
		return boxErr
	}
	var subject, body string
	if platform != nil {
		subject, body = s.platformPlanNoticeEmail(acct, platform, due, stage)
	} else {
		subject, body = s.planNoticeEmail(ctx, acct, due, stage)
	}
	return errors.Join(boxErr, s.sendPlanNotice(ctx, acct, owners, subject, body, due, now))
}

// sendPlanNotice sends one notice to every owner and, once one delivery is
// accepted, marks the caps it was about.
func (s *Server) sendPlanNotice(ctx context.Context, acct *Account, owners []string, subject, body string, due []capState, now time.Time) error {
	delivered := false
	for _, to := range owners {
		dctx, cancel := context.WithTimeout(ctx, planNoticeDeliveryTimeout)
		_, err := s.deliver(dctx, to, subject, body, planNoticeDeliveryTimeout*4/5)
		cancel()
		if err != nil {
			log.Printf("console: plan grace %s: notice to %s: %v", acct.Sqid, to, err)
			jobFailed(ctx, fmt.Errorf("plan grace %s: notice to %s: %w", acct.Sqid, to, err))
			continue
		}
		delivered = true
	}
	if !delivered {
		return nil
	}
	for _, st := range due {
		if st.WarnedAt.IsZero() {
			st.WarnedAt = now
		}
		if st.Level.over() {
			st.RemindedAt = now
		}
		if err := s.store.PutCapState(st); err != nil {
			return err
		}
	}
	return s.store.RecordCapNotice(ctx, acct.ID, due, now)
}

func (s *Server) planNoticeEmail(ctx context.Context, acct *Account, due []capState, stage func(capState) string) (string, string) {
	lines := []string{fmt.Sprintf(planNoticeCopy["email.intro"], acct.Sqid), ""}
	lapsed := false
	for _, n := range planNoticesOf(due, time.Now(), stage) {
		lines = append(lines, planNoticeText(n, "email"))
		lapsed = lapsed || n.Stage == "lapse_off"
	}
	if names := s.lapseOffNames(acct); lapsed && len(names) > 0 {
		keep := s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/plan/keep"
		lines = append(lines, "", fmt.Sprintf(planNoticeCopy["email.lapse_off_list"], strings.Join(names, ", "), keep))
	}
	if s.paidBoxesOutliveThePlan(ctx, acct) {
		lines = append(lines, "", planNoticeCopy["email.boxes_stay"])
	}
	settings := s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	lines = append(lines, "", fmt.Sprintf(planNoticeCopy["email.ways_out"], settings))
	return fmt.Sprintf(planNoticeCopy["email.subject"], acct.Sqid), strings.Join(lines, "\n") + "\n"
}

// planNotice is one cap worth telling someone about.
type planNotice struct {
	Cap         capID
	Level       capLevel
	Used, Limit int64
	GraceEnds   time.Time
	// Stage names an after-grace stage in force (plans 4b): "email_paused"
	// or "storage_denied"; "" when none.
	Stage string
}

// planNoticesOf is the caps at warn or over in the current period, in
// capOrder. A row left from an ended day or month is not shown.
// stage, when not nil, names the after-grace stage in force for a row.
func planNoticesOf(states []capState, now time.Time, stage func(capState) string) []planNotice {
	var out []planNotice
	for _, c := range capOrder {
		for _, st := range states {
			if st.Cap == c && st.Period == capPeriod(c, now) && (st.Level == levelWarn || st.Level.over()) {
				n := planNotice{Cap: st.Cap, Level: st.Level, Used: st.Used, Limit: st.Limit, GraceEnds: st.GraceEnds}
				if stage != nil {
					n.Stage = stage(st)
				}
				if c == capUnpaidBoxes {
					n.Stage = boxLapseStage(st, now)
				}
				out = append(out, n)
			}
		}
	}
	return out
}

// planNoticeText renders one notice for a surface: "banner", "cli" or
// "email".
func planNoticeText(n planNotice, surface string) string {
	if n.Cap == capUnpaidBoxes {
		return boxLapseText(n, surface)
	}
	use := usagePhrase(n)
	if n.Stage == "lapse_grace" {
		return fmt.Sprintf(planNoticeCopy[surface+".lapse_grace"], use, n.GraceEnds.UTC().Format("2 January 2006"))
	}
	if f, ok := planNoticeCopy[surface+"."+n.Stage]; ok && n.Stage != "" {
		if n.Stage == "pdf_refused" || n.Stage == "media_refused" {
			return f
		}
		return fmt.Sprintf(f, use)
	}
	if n.Level.over() {
		if f, ok := planNoticeCopy[surface+".pdf_over"]; ok && n.Cap == capPDF {
			return fmt.Sprintf(f, use, n.GraceEnds.UTC().Format("2 January 2006"))
		}
		if f, ok := planNoticeCopy[surface+".media_over"]; ok && n.Cap == capMedia {
			return fmt.Sprintf(f, use, n.GraceEnds.UTC().Format("2 January 2006"))
		}
		return fmt.Sprintf(planNoticeCopy[surface+".over"], use, n.GraceEnds.UTC().Format("2 January 2006"))
	}
	return fmt.Sprintf(planNoticeCopy[surface+".warn"], use)
}

func usagePhrase(n planNotice) string {
	f := planNoticeCopy["usage."+string(n.Cap)]
	switch n.Cap {
	case capStorage, capBandwidth:
		return fmt.Sprintf(f, humanGB(n.Used), humanGB(n.Limit))
	case capCustomDomains:
		return fmt.Sprintf(f, n.Used)
	case capMedia:
		// The deck groups the digits: plan values reach 12,000.
		return fmt.Sprintf(f, billingCount(n.Used), billingCount(n.Limit))
	}
	return fmt.Sprintf(f, n.Used, n.Limit)
}

// humanGB is bytes as gigabytes (1e9) to one decimal place, without a
// trailing ".0".
func humanGB(b int64) string {
	s := strconv.FormatFloat(float64(b)/1e9, 'f', 1, 64)
	return strings.TrimSuffix(s, ".0") + " GB"
}

// planBanner is the account page's plan warnings, one line per cap at warn
// or over, and the rows behind them when the viewer is an owner. It records
// nothing: notice is the banner actually served, so render records it once
// the page is written (Astra plans-4a finding 3). A store error shows no
// banner and never fails the page. Its reads run under the request's ctx.
func (s *Server) planBanner(ctx context.Context, acct *Account, role string, now time.Time) ([]string, []capState) {
	if s.cfg.PlanCatalog == nil || s.store.planExempt(acct.ID) {
		return nil, nil
	}
	states, err := s.currentCapStates(ctx, acct.ID)
	if err != nil {
		log.Printf("console: plan banner %s: %v", acct.Sqid, err)
		return nil, nil
	}
	var lines []string
	for _, n := range planNoticesOf(states, now, s.planStage(ctx, acct, now)) {
		lines = append(lines, planNoticeText(n, "banner"))
	}
	if s.paidBoxesOutliveThePlan(ctx, acct) {
		lines = append(lines, billingCopy["boxes.state_no_plan"])
	}
	if role != RoleOwner || len(lines) == 0 || !s.ownerNoticeCounts(ctx, acct) {
		return lines, nil
	}
	return lines, shownStates(states, now)
}

// shownStates is the rows planNoticesOf shows, for recording notice.
func shownStates(states []capState, now time.Time) []capState {
	var out []capState
	for _, st := range states {
		if st.Period == capPeriod(st.Cap, now) && st.Level.over() {
			out = append(out, st)
		}
	}
	return out
}

// bannerNotice is a page's plan banner as an owner was shown it: the
// account, the over rows behind it (planBanner's second answer) and the
// request it was served on, whose context the notice write runs under.
type bannerNotice struct {
	ctx       context.Context
	accountID int64
	seen      []capState
}

// recordBannerNotice records notice for a page whose banner was served to
// an owner, under that page's request context.
func (s *Server) recordBannerNotice(n bannerNotice, now time.Time) {
	if len(n.seen) == 0 {
		return
	}
	if err := s.store.RecordCapNotice(n.ctx, n.accountID, n.seen, now); err != nil {
		log.Printf("console: plan banner %d: notice: %v", n.accountID, err)
	}
}

// planWarningsAccept is the request header by which a CLI says it prints
// plan warnings; planWarningHeader carries one warning per value back.
const (
	planWarningsAccept = "X-Carlos-Plan-Warnings"
	planWarningHeader  = "X-Carlos-Plan-Warning"
)

// writePlanWarnings adds the account's plan warnings to a CLI reply, but
// only for a CLI that declared it prints them: an older one would drop the
// header, and must earn no notice. A person who owns the account receiving
// a cap that is over is notice received (spec §6); a service is not.
func (s *Server) writePlanWarnings(w http.ResponseWriter, r *http.Request, p Principal, acct *Account) {
	if s.cfg.PlanCatalog == nil || s.store.planExempt(acct.ID) || r.Header.Get(planWarningsAccept) != "1" {
		return
	}
	states, err := s.currentCapStates(r.Context(), acct.ID)
	if err != nil {
		log.Printf("console: plan warnings %s: %v", acct.Sqid, err)
		return
	}
	now := time.Now()
	for _, n := range planNoticesOf(states, now, s.planStage(r.Context(), acct, now)) {
		w.Header().Add(planWarningHeader, planNoticeText(n, "cli"))
	}
	seen := shownStates(states, now)
	if len(seen) == 0 || p.Kind != PrincipalUser || !s.isOwner(acct, p.Address) || !s.ownerNoticeCounts(r.Context(), acct) {
		return
	}
	if err := s.store.RecordCapNotice(r.Context(), acct.ID, seen, now); err != nil {
		log.Printf("console: plan warnings %s: notice: %v", acct.Sqid, err)
	}
}

// isOwner is whether addr owns acct. A lookup failure is "no". The address
// is compared exactly, as membership lookups are, never with a fold: an
// address that only case- or Unicode-folds to an owner's is someone else
// (H4-M11).
func (s *Server) isOwner(acct *Account, addr string) bool {
	members, err := s.store.Members(acct.ID)
	if err != nil {
		log.Printf("console: plan warnings %s: members: %v", acct.Sqid, err)
		return false
	}
	for _, m := range members {
		if m.Role == RoleOwner && m.Name == addr {
			return true
		}
	}
	return false
}

// planStage names the after-grace stage in force for a cap row, for the
// banner and CLI line (plans 4b): the same predicates enforcement uses.
// For an account on the lapse path (plans 4d) a lapse cap's row is
// "lapse_off" while something of its kind is turned off, otherwise
// "lapse_grace" while it is over.
// nil when the account's limits cannot be read.
func (s *Server) planStage(ctx context.Context, acct *Account, now time.Time) func(capState) string {
	l, err := s.EffectiveLimitsContext(ctx, acct)
	if err != nil || l == nil {
		return nil
	}
	pauseAt := planMailPauseAt(l, s.planCeilings(ctx, acct))
	lapse := s.lapseStages(ctx, acct)
	return func(st capState) string {
		if stage := lapse(st); stage != "" {
			return stage
		}
		switch {
		case st.Cap == capPDF && st.Period == capPeriod(capPDF, now) && l.PDFRendersMonth > 0 && st.Used/2 >= int64(l.PDFRendersMonth):
			return "pdf_refused"
		case st.Cap == capMedia && st.Period == capPeriod(capMedia, now) && l.MediaMinutesMonth > 0 && st.Used/2 >= int64(l.MediaMinutesMonth):
			return "media_refused"
		case st.Cap == capEmail && pauseAt > 0 && st.Used >= pauseAt:
			return "email_paused"
		case st.Cap == capStorage && storageDenyDue(st, now):
			return "storage_denied"
		case st.Cap == capBandwidth && bandwidthThrottleDue(st, now):
			return "bandwidth_throttled"
		case st.Cap == capAwakeHours && awakeThrottleDue(st, now):
			return "awake_throttled"
		}
		return ""
	}
}
