// The per-app switch to platform mail submission (design decision 10; plan
// Task 6): `carlos email submission on|off`. On, an app's instances send
// by POST /v1/mail on their own control socket and hold no SMTP
// credential; off, the credential is minted and delivered again.
//
// The switch is ORDERED: the door refuses it until every route of the app
// runs, and every channel it follows heads, a build that declares
// `--mail submit`, every box hosting the app has its mailer armed (gap G6),
// and the deployment can count what is sent (an SES event destination and a
// configuration set per sending domain). While it is on, every door that
// changes what a route serves refuses an undeclared build (judgeServing,
// submissiongate.go, under the app lock). A route with no instance
// record cannot submit (gap G10, ruled: accepted, with the operator check).
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// submissionRecordMax bounds the instance records the door reads.
const submissionRecordMax = 10000

// apiSubmissionReply is the door's answer.
type apiSubmissionReply struct {
	App              string     `json:"app"`
	On               bool       `json:"on"`
	At               time.Time  `json:"at"`
	By               string     `json:"by,omitempty"`
	AppUserReapedAt  *time.Time `json:"app_user_reaped_at,omitempty"`
	RestartRequested bool       `json:"restart_requested"`
	Warning          string     `json:"warning,omitempty"`
}

// handleAPIEmailSubmission answers POST .../email/submission {"on": bool}.
func (s *Server) handleAPIEmailSubmission(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.mailWriteGates(w, addr) {
		return
	}
	var req struct {
		On *bool `json:"on"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.On == nil {
		jsonError(w, http.StatusBadRequest, submissionCopy.SayOnOrOff)
		return
	}
	// The account lock before any app lock (fleet secrets key spec §5.2.1),
	// as the enable door holds it.
	defer s.lockAccount(acct.Sqid)()
	ctx, cancel := context.WithTimeout(r.Context(), mailEnableTimeout)
	defer cancel()
	now := time.Now()

	// The app lock every serve door holds (beginCopiesMutation), taken
	// after the account lock and held from the preconditions through the
	// switch's writes (ruled by Paul, 2026-11-14, P2-1): no promote,
	// rollback, pin or channel move can land between the check that every
	// route declares --mail submit and the switch itself. Released before
	// the restart, which takes it again.
	answered := false
	err := func() error {
		lctx, unlockApp, lockRef := s.beginCopiesMutation(ctx, acct, app)
		if lockRef != nil {
			writeDoorRefusalJSON(w, r, lockRef)
			answered = true
			return nil
		}
		defer unlockApp()
		if s.submissionSwitchHook != nil {
			s.submissionSwitchHook(*req.On, "locked")
		}
		envs, err := s.ownedEnvironmentNames(lctx, acct.Sqid, app)
		if err != nil {
			log.Printf("console: api email submission %s/%s: owned environments: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, submissionCopy.SwitchFailed)
			answered = true
			return nil
		}
		if *req.On {
			if ref := s.submissionPreconditions(lctx, acct.Sqid, app, now); ref != nil {
				writeDoorRefusalJSON(w, r, ref)
				answered = true
				return nil
			}
			if s.submissionSwitchHook != nil {
				s.submissionSwitchHook(true, "checked")
			}
			_, err = mail.SwitchOn(lctx, s.claimMailStore(), s.cfg.MailProvisioner, acct.Sqid, app, envs, addr, now)
			return err
		}
		sealer, ok := s.mailSealKey(w, lctx, acct, app)
		if !ok {
			answered = true
			return nil
		}
		_, err = mail.SwitchOff(lctx, s.claimMailStore(), s.cfg.MailProvisioner, sealer, s.cfg.MailDeployment, acct.Sqid, app, envs, addr, now)
		return err
	}()
	if answered {
		return
	}
	switch {
	case errors.Is(err, mail.ErrNotDeclared):
		jsonError(w, http.StatusConflict, submissionCopy.NotDeclared)
		return
	case errors.Is(err, mail.ErrPrefixNotSMTP):
		jsonError(w, http.StatusConflict, fmt.Sprintf(submissionCopy.PrefixNotSMTP, s.mailEnvPrefix(ctx, acct.Sqid, app)))
		return
	case err != nil:
		log.Printf("console: api email submission %s/%s on=%v: %v", acct.Sqid, app, *req.On, err)
		jsonError(w, http.StatusBadGateway, submissionCopy.SwitchFailed)
		return
	}
	verb, detail := "email-submission-off", "switched email submission off (cli)"
	if *req.On {
		verb, detail = "email-submission-on", "switched email submission on (cli)"
	}
	s.audit(acct, app, addr, verb, detail)
	// The bundles changed: boxes read config, and the agent re-reads the
	// switch, only when the serial moves.
	s.bumpSerial(ctx)
	reply := apiSubmissionReply{App: app, On: *req.On, At: now, By: addr}
	if sn, _, err := mail.GetSender(ctx, s.claimMailStore(), acct.Sqid, app, mail.SenderAppID); err == nil && sn != nil && sn.Submission != nil {
		reply.At, reply.By, reply.AppUserReapedAt = sn.Submission.At, sn.Submission.By, sn.Submission.AppUserReapedAt
	}
	// Running instances respawn with (or without) CARLOS_MAIL. Until they
	// do they keep the channel they started with: the kept app-level key
	// on the way on, the mailer's 403 SUBMISSION_OFF on the way off, which
	// is why off restarts too.
	rctx, rcancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer rcancel()
	rctx, unlock, ref := s.lockRestartCopies(rctx, acct, app)
	if ref != nil {
		reply.Warning = fmt.Sprintf(submissionCopy.RestartNotRequested, ref.Msg, app)
	} else {
		if err := s.requestAppRestart(rctx, acct.Sqid, app); err != nil {
			log.Printf("console: api email submission %s/%s: restart: %v", acct.Sqid, app, err)
			reply.Warning = fmt.Sprintf(submissionCopy.RestartNotRequested, submissionCopy.RestartWriteFailed, app)
		} else {
			reply.RestartRequested = true
			s.bumpSerial(rctx)
		}
		unlock()
	}
	writeJSON(w, http.StatusOK, reply)
}

// mailEnvPrefix is the app's declared env prefix, for a refusal's words.
func (s *Server) mailEnvPrefix(ctx context.Context, acct, app string) string {
	if rec, _, err := mail.Get(ctx, s.claimMailStore(), acct, app); err == nil && rec != nil && rec.Declared != nil {
		return rec.Declared.EnvPrefix
	}
	return mail.DefaultEnvPrefix
}

// submissionPreconditions is the switch's order (decision 10, §5 Tenants,
// gaps G6 and G8), checked before anything is written. Each refusal is a
// 409 naming its remedy. A flat route is not a refusal (decision 7, ruled).
func (s *Server) submissionPreconditions(ctx context.Context, acct, app string, now time.Time) *doorRefusal {
	conflict := func(msg string) *doorRefusal {
		return &doorRefusal{Status: http.StatusConflict, Msg: msg}
	}
	if s.cfg.Releases == nil || s.cfg.MailProvisioner == nil {
		return &doorRefusal{Status: http.StatusServiceUnavailable, Msg: submissionCopy.NotConfigured}
	}

	// 1. Declared and enabled, with a prefix the transport can name.
	sn, _, err := mail.GetSender(ctx, s.claimMailStore(), acct, app, mail.SenderAppID)
	if err != nil {
		log.Printf("console: email submission %s/%s: read sender: %v", acct, app, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.SwitchFailed}
	}
	if sn == nil || sn.Declared == nil {
		return conflict(submissionCopy.NotDeclared)
	}
	if sn.Provisioned == nil && !mail.Switched(sn) {
		return conflict(fmt.Sprintf(submissionCopy.NotEnabled, app))
	}
	if _, err := mail.MailFromName(sn.Declared.EnvPrefix); err != nil {
		return conflict(fmt.Sprintf(submissionCopy.PrefixNotSMTP, sn.Declared.EnvPrefix))
	}

	// 1b. The deployment can count and cap what the mailer sends (an SES
	// event destination), and the mailer would send from the app's declared
	// From: the mailer's own rule, mailwire.CheckFromDomain (review P3), on
	// the domain record as the mailer reads it.
	region := s.cfg.MailDeployment.Region
	if s.cfg.MailDeployment.SNSTopicARN == "" {
		return conflict(submissionCopy.NoEventIngest)
	}
	from := sn.Declared.From
	domain := strings.ToLower(from[strings.LastIndexByte(from, '@')+1:])
	var granted []string
	if sn.Grant != nil {
		granted = sn.Grant.Domains
	}
	dv, err := s.submissionDomainView(ctx, acct, domain)
	if err != nil {
		log.Printf("console: email submission %s/%s: domain %s: %v", acct, app, domain, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.SwitchFailed}
	}
	switch mailwire.CheckFromDomain(granted, domain, app, region, dv) {
	case mailwire.FromSendable:
	case mailwire.FromNoConfigSet:
		return conflict(fmt.Sprintf(submissionCopy.DomainNoConfigSet, domain, region))
	default:
		return conflict(fmt.Sprintf(submissionCopy.FromNotSendable, from, domain, region))
	}
	st := dv.Regions[region]
	csARN, ok := mail.ConfigSetARN(st.IdentityARN, st.ConfigSet)
	if !ok {
		// A set the door cannot name is a set the tenant check cannot
		// confirm (review P3): refuse rather than drop it.
		return conflict(fmt.Sprintf(submissionCopy.ConfigSetUnbuildable, domain))
	}
	identities, configSets := []string{st.IdentityARN}, []string{csARN}
	// Every other granted domain the mailer would send from (review P3):
	// a From the app changes at run time may name any of them, so each
	// one's configuration set must be nameable and, below, associated
	// with the tenant. A domain the mailer would refuse is not checked:
	// nothing can be sent from it.
	for _, d := range slices.Sorted(slices.Values(granted)) {
		d = strings.ToLower(d)
		if d == domain {
			continue
		}
		odv, err := s.submissionDomainView(ctx, acct, d)
		if err != nil {
			log.Printf("console: email submission %s/%s: domain %s: %v", acct, app, d, err)
			return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.SwitchFailed}
		}
		if mailwire.CheckFromDomain(granted, d, app, region, odv) != mailwire.FromSendable {
			continue
		}
		ost := odv.Regions[region]
		oARN, ok := mail.ConfigSetARN(ost.IdentityARN, ost.ConfigSet)
		if !ok {
			return conflict(fmt.Sprintf(submissionCopy.ConfigSetUnbuildable, d))
		}
		identities, configSets = append(identities, ost.IdentityARN), append(configSets, oARN)
	}

	// 2. Every route runs a build that declares the transport, read from
	// the boxes' fresh reports; a route no fresh box reports is refused,
	// by name, as unconfirmed.
	recs, unreadable, err := s.listRecordsStrict(ctx, acct, app, submissionRecordMax)
	if err != nil || len(unreadable) > 0 {
		if err != nil {
			log.Printf("console: email submission %s/%s: records: %v", acct, app, err)
		}
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.RoutesUnreadable}
	}
	boxes, err := s.submissionBoxes(ctx, acct)
	if err != nil {
		log.Printf("console: email submission %s/%s: boxes: %v", acct, app, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.BoxesUnreadable}
	}
	hosts := map[string]bool{}
	for _, rec := range recs {
		hosts[rec.Host] = true
	}
	versions, hosting := submissionBoxJoin(boxes, hosts, now)
	declared := map[string]bool{} // version -> declares
	isDeclared := func(version string) (bool, error) {
		if d, ok := declared[version]; ok {
			return d, nil
		}
		m, err := release.GetManifest(ctx, s.cfg.Releases, acct, app, version)
		if err != nil {
			return false, err
		}
		declared[version] = m.Mail == "submit"
		return declared[version], nil
	}
	sorted := slices.Sorted(func(yield func(string) bool) {
		for h := range hosts {
			if !yield(h) {
				return
			}
		}
	})
	// P2-2 (ruled 2026-11-14): what each record's pin would serve, the pin
	// half of submissionRecordRefusal's rule, judged before the switch: a
	// box adopts a pin it has not reported yet, so the reports alone do not
	// show it. An unpinned record serves its channel's head, judged below.
	for _, rec := range recs {
		if rec.Pin == "" {
			continue
		}
		if ok, err := isDeclared(rec.Pin); err != nil || !ok {
			return conflict(fmt.Sprintf(submissionCopy.RoutePinUndeclared, rec.Host, rec.Pin))
		}
	}
	for _, host := range sorted {
		vs := versions[host]
		if len(vs) == 0 {
			return conflict(fmt.Sprintf(submissionCopy.RouteUnreported, host))
		}
		for _, v := range vs {
			ok, err := isDeclared(v)
			if err != nil || !ok {
				return conflict(fmt.Sprintf(submissionCopy.RouteUndeclared, host, v))
			}
		}
	}

	// 3. Every channel those routes follow heads a declared build, so a
	// wake cannot adopt an undeclared head.
	channels := map[string]bool{}
	for _, rec := range recs {
		if rec.Channel != "" {
			channels[rec.Channel] = true
		}
	}
	for _, ch := range slices.Sorted(func(yield func(string) bool) {
		for c := range channels {
			if !yield(c) {
				return
			}
		}
	}) {
		cp, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct, app, ch)
		if err != nil {
			return conflict(fmt.Sprintf(submissionCopy.ChannelUnreadable, ch))
		}
		ok, err := isDeclared(cp.Version)
		if err != nil {
			return conflict(fmt.Sprintf(submissionCopy.ChannelUnreadable, ch))
		}
		if !ok {
			return conflict(fmt.Sprintf(submissionCopy.ChannelUndeclared, ch, cp.Version))
		}
	}

	// 4. G8: a sender that sends as a tenant needs its identities and
	// configuration sets associated with it, or every send fails.
	if sn.TenantARN != "" {
		tenant := mail.TenantName(acct)
		lister, ok := s.cfg.MailProvisioner.(tenantResourceLister)
		if !ok {
			return conflict(submissionCopy.TenantUnconfirmed)
		}
		have, err := lister.ListTenantResources(ctx, tenant)
		if err != nil {
			log.Printf("console: email submission %s/%s: tenant resources: %v", acct, app, err)
			return conflict(submissionCopy.TenantUnconfirmed)
		}
		for _, arn := range append(identities, configSets...) {
			if !slices.Contains(have, arn) {
				return conflict(fmt.Sprintf(submissionCopy.TenantUnassociated, tenant, arn))
			}
		}
	}

	// 5. G6 (b), ruled: every box hosting one of the app's routes has its
	// mailer armed.
	for _, label := range hosting {
		if !label.armed {
			return conflict(fmt.Sprintf(submissionCopy.BoxUnarmed, label.label))
		}
	}
	return nil
}

// submissionBox is one fresh box that reports a route of the app.
type submissionBox struct {
	label string
	armed bool
}

// submissionBoxJoin folds fresh box reports: per host of the app, the
// builds the boxes report (installed and serving), and the boxes that host
// any of them, sorted by label. A stale box says nothing.
func submissionBoxJoin(boxes []status.Box, hosts map[string]bool, now time.Time) (map[string][]string, []submissionBox) {
	versions := map[string][]string{}
	var hosting []submissionBox
	for _, b := range boxes {
		if b.Metrics == nil || status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		hosts1 := false
		add := func(host, v string) {
			if !hosts[host] || v == "" {
				return
			}
			hosts1 = true
			if !slices.Contains(versions[host], v) {
				versions[host] = append(versions[host], v)
			}
		}
		for host, v := range b.Metrics.RouteVersions {
			add(host, v)
		}
		for host, v := range b.Metrics.RouteServing {
			add(host, v)
		}
		if hosts1 {
			hosting = append(hosting, submissionBox{label: b.Label, armed: b.Metrics.MailerArmed})
		}
	}
	for h := range versions {
		sort.Strings(versions[h])
	}
	sort.Slice(hosting, func(i, j int) bool { return hosting[i].label < hosting[j].label })
	return versions, hosting
}

// submissionBoxes is every box report that could host the account's
// routes: the platform's, and each of the account's own fleets'.
func (s *Server) submissionBoxes(ctx context.Context, acct string) ([]status.Box, error) {
	boxes, _, err := s.loadBoxes(ctx, s.cfg.Releases, "")
	if err != nil {
		return nil, err
	}
	if s.cfg.Registry == "" {
		return boxes, nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, err
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return nil, err
	}
	for _, f := range fleets {
		if f.Account != acct {
			continue
		}
		fb, _, err := s.loadBoxes(ctx, s.cfg.Releases, "fleets/"+f.Name+"/")
		if err != nil {
			return nil, err
		}
		boxes = append(boxes, fb...)
	}
	return boxes, nil
}

// reapSubmittedAppUsers runs the §7.4 reap (gap G4, ruled) for every app of
// acct switched to submission: the app-level IAM user goes once its SMTP
// key has been unused for a week and the mailer has sent for the app.
func (s *Server) reapSubmittedAppUsers(ctx context.Context, acct *Account, now time.Time) error {
	if s.store == nil || s.cfg.Releases == nil || s.cfg.MailProvisioner == nil {
		return nil
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		return err
	}
	var errs []error
	for _, app := range apps {
		if err := s.reapSubmittedAppUser(ctx, acct, app, now); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", app, err))
		}
	}
	return errors.Join(errs...)
}

// reapSubmittedAppUser is one app's reap, under the switch door's locks:
// the account lock, then the app lock (beginCopiesMutation), the door's own
// order (Fable's final review, P2-3, ruled 2026-11-14). The reap reads the
// sender record, deletes the app-level user's keys and the user, and only
// then writes the record. A switch-off that ran in between re-delivered
// SMTP from that same user and turned the switch off; the reap went on to
// delete the user it had just delivered, and only its last write, refused
// by the record's changed etag, noticed. Holding both locks for the whole
// reap means the switch door runs before it or after it, never inside it.
func (s *Server) reapSubmittedAppUser(ctx context.Context, acct *Account, app string, now time.Time) error {
	defer s.lockAccount(acct.Sqid)()
	lctx, unlockApp, ref := s.beginCopiesMutation(ctx, acct, app)
	if ref != nil {
		if ref.Status == http.StatusConflict {
			// The app went, or was renamed, since the listing: the next
			// pass sees it as it is.
			return nil
		}
		return fmt.Errorf("app lock: %s", ref.Msg)
	}
	defer unlockApp()
	sn, _, err := mail.GetSender(lctx, s.claimMailStore(), acct.Sqid, app, mail.SenderAppID)
	if err != nil {
		return err
	}
	if !mail.Switched(sn) || sn.Provisioned == nil {
		return nil
	}
	counts := func(a, b, day string) (map[string]int64, error) {
		return s.mailCallerCounts(lctx, a, b, day, s.store.RecordMailCallerSend)
	}
	reaped, err := mail.ReapAppUserAfterSubmission(lctx, s.claimMailStore(), s.cfg.MailProvisioner, acct.Sqid, app, counts, now)
	if err != nil {
		return err
	}
	if reaped {
		s.audit(acct, app, "", "email-submission-reap", "reaped the app-level mail user after a week of submission")
		s.bumpSerial(lctx)
	}
	return nil
}

// tenantResourceLister is the provisioner's live read of a tenant's
// associations (gap G8): the ARNs of the identities and configuration sets
// associated with the SES tenant named. The AWS provisioner and the
// in-memory one implement it; a provisioner that does not leaves a
// tenant-attributed sender unconfirmed, and the switch refused.
type tenantResourceLister interface {
	ListTenantResources(ctx context.Context, tenant string) ([]string, error)
}

// mailCallerGapSet is the caller-class sends the console failed to record
// (review P3): a day of an app whose Send could not be counted. The reap
// reads such a day as unclean. A gap is kept here until a write succeeds,
// then written as an "unrecorded" row of mail_caller_sends, so it outlives
// a restart from then on; until it is written, the reap's counts refuse.
// A gap only in memory is lost if the console restarts before the store
// recovers: the window in which the reap could miss it is that outage.
type mailCallerGapSet struct {
	mu   sync.Mutex
	gaps map[[3]string]bool // account, app, day
}

func (g *mailCallerGapSet) note(acct, app, day string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gaps == nil {
		g.gaps = map[[3]string]bool{}
	}
	g.gaps[[3]string{acct, app, day}] = true
}

// flush writes every pending gap as an unrecorded row, keeping those whose
// write fails.
func (g *mailCallerGapSet) flush(ctx context.Context, record func(ctx context.Context, acct, app, day, class string) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.gaps {
		if err := record(ctx, k[0], k[1], k[2], mail.CallerClassUnrecorded); err == nil {
			delete(g.gaps, k)
		}
	}
}

// pending reports a gap of acct/app on or after sinceDay not yet written.
func (g *mailCallerGapSet) pending(acct, app, sinceDay string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.gaps {
		if k[0] == acct && k[1] == app && k[2] >= sinceDay {
			return true
		}
	}
	return false
}

// mailCallerCounts is the reap's read of acct/app's caller-class sends
// since day: the gaps are written first, through record, and a gap still
// unwritten refuses the read, so the reap waits.
func (s *Server) mailCallerCounts(ctx context.Context, acct, app, day string, record func(ctx context.Context, acct, app, day, class string) error) (map[string]int64, error) {
	s.mailCallerGaps.flush(ctx, record)
	if s.mailCallerGaps.pending(acct, app, day) {
		return nil, fmt.Errorf("a send for %s/%s since %s could not be recorded yet", acct, app, day)
	}
	return s.store.MailCallerSends(ctx, acct, app, day)
}

// submissionFromRefusal is the box mailer's own rule for a From, as the
// switch door applies it (mailwire.CheckFromDomain): nil when the mailer
// would send as from for acct/app.
func (s *Server) submissionFromRefusal(ctx context.Context, acct, app, from string) *doorRefusal {
	region := s.cfg.MailDeployment.Region
	domain := strings.ToLower(from[strings.LastIndexByte(from, '@')+1:])
	sn, _, err := mail.GetSender(ctx, s.claimMailStore(), acct, app, mail.SenderAppID)
	if err != nil {
		log.Printf("console: email from %s/%s: read sender: %v", acct, app, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.SwitchFailed}
	}
	var granted []string
	if sn != nil && sn.Grant != nil {
		granted = sn.Grant.Domains
	}
	dv, err := s.submissionDomainView(ctx, acct, domain)
	if err != nil {
		log.Printf("console: email from %s/%s: domain %s: %v", acct, app, domain, err)
		return &doorRefusal{Status: http.StatusBadGateway, Msg: submissionCopy.SwitchFailed}
	}
	if mailwire.CheckFromDomain(granted, domain, app, region, dv) != mailwire.FromSendable {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(submissionCopy.FromNotSendable, from, domain, region)}
	}
	return nil
}

// submissionDomainView reads a domain record as the mailer does
// (mailwire.DomainView, by key): nil when absent.
func (s *Server) submissionDomainView(ctx context.Context, acct, domain string) (*mailwire.DomainView, error) {
	body, _, err := s.cfg.Releases.Get(ctx, mailwire.DomainKey(acct, domain))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dv mailwire.DomainView
	if err := json.Unmarshal(body, &dv); err != nil {
		return nil, err
	}
	return &dv, nil
}
