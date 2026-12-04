package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Copy Paul approved for pointer digests (#253), recorded in
// docs/superpowers/plans/2026-10-07-instance-settings-1-copy.json and pinned
// by approved_copy_digests_test.go.
const (
	textNoReleaseKey     = "this console has no release key"
	textPointerWrite     = "could not write the pointer"
	textMarkerWrite      = "could not write the marker for %s"
	textActivityResigned = "re-signed %s at %s with manifest digests (cli)"
)

// The repair listing's inventory refusals (fix round 2). Not yet through
// copy review.
const (
	textBucketList     = "could not list the accounts in the deployment bucket, so there is no report"
	textBucketListApps = "could not list the apps of %s in the deployment bucket: %v"
)

// handleAPIChannelResign answers `carlos channels resign` (#253, spec §4.6).
// A body naming only the channel gets the plan; a body that also carries
// the digests the operator confirmed signs them, if a plan made now is
// exactly that plan. The console signs with its root key for an app member,
// as it does for a promotion.
//
// Member-level, like rollback, and on the same write budget, drawn before
// any store work. It is closed to service credentials (the zero Set): the
// confirmation is a person's.
//
// The plan is any member's to read. Signing it takes the channel's release
// authority, the rollback door's (Astra r1 #2): resign binds bytes to a
// version name, so a member who could not roll stable back cannot resign it
// either. Stable is refused before the bucket is read, with the rollback
// door's refusal; a pipelined channel's rules are asked inside the admitted
// mutation (ResignAuthorized). A channel demanding approvals refuses as one
// demanding a passkey does, since a resign has no proposal to make.
func (s *Server) handleAPIChannelResign(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	var req struct {
		Channel        string   `json:"channel"`
		Digest         string   `json:"digest"`
		HistoryDigests []string `json:"history_digests"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !release.ValidChannel(req.Channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	if len(s.cfg.Key) == 0 {
		jsonError(w, http.StatusServiceUnavailable, textNoReleaseKey)
		return
	}
	if req.Digest != "" && s.refuseStableOverAPI(w, p, acct, app, req.Channel) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sg := release.RootSigner(s.cfg.Key)
	plan, err := sg.PlanResign(ctx, s.cfg.Releases, acct.Sqid, app, req.Channel)
	if err != nil {
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	if req.Digest == "" {
		body := map[string]any{
			"channel": plan.Channel, "version": plan.Version, "digest": plan.Digest,
			"history": plan.History, "history_digests": plan.HistoryDigests, "computed": plan.Computed,
		}
		// A head signed under a grant that names no account: the CLI
		// names it before asking (hunt H3-M2, fix round 2).
		if plan.Grant != "" {
			body["grant"], body["grant_minted_at"] = plan.Grant, grantMinted(plan.Grant, plan.GrantMintedAt)
		}
		writeJSON(w, http.StatusOK, body)
		return
	}
	if req.Digest != plan.Digest || !slices.Equal(req.HistoryDigests, plan.HistoryDigests) {
		jsonError(w, http.StatusConflict, fmtResignChanged(req.Channel))
		return
	}
	if err := sg.ResignAuthorized(ctx, s.cfg.Releases, plan, addr, resignAuthorize(p, req.Channel)); err != nil {
		if errors.Is(err, release.ErrResignChanged) {
			jsonError(w, http.StatusConflict, fmtResignChanged(req.Channel))
			return
		}
		var ae *release.AuthorizationError
		if errors.As(err, &ae) {
			var pr *passkeyRequired
			if errors.As(ae.Err, &pr) {
				s.writePasskeyRefusal(w, acct, app, pr.channel)
				return
			}
			s.writeDeployRefusal(w, ae.Err)
			return
		}
		log.Printf("console: api resign %s/%s %s: %v", acct.Sqid, app, req.Channel, err)
		jsonError(w, http.StatusBadGateway, textPointerWrite)
		return
	}
	s.auditActivity(acct, app, addr, Activity{
		Action: "resign", TargetType: "channel", Target: req.Channel,
		Detail: fmt.Sprintf(textActivityResigned, req.Channel, plan.Version),
	})
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, map[string]string{"result": "resigned"})
}

// passkeyRequired is resignAuthorize's refusal: the channel's release
// authority is a passkey in the browser. The door answers it with
// writePasskeyRefusal; its Error text is never shown.
type passkeyRequired struct{ channel string }

func (e *passkeyRequired) Error() string { return e.channel + ": passkey required" }

// resignAuthorize is the rollback door's channel authority, asked inside the
// resign's admitted mutation of the pipeline read there: deploy scope as
// rollback asks it, stable unconditionally, and a pipelined channel whose
// rules demand a passkey or approvals.
func resignAuthorize(p Principal, channel string) func(*release.Pipeline) error {
	scope := deployScopeAuthorize(p, channel)
	return func(pp *release.Pipeline) error {
		if err := scope(pp); err != nil {
			return err
		}
		if rung, _ := release.Rung(channel); rung == release.RungStable {
			return &passkeyRequired{channel: release.RungStable}
		}
		if rules := channelRules(pp, channel); rules.Passkey || rules.PromoteApprovals >= 1 {
			return &passkeyRequired{channel: channel}
		}
		return nil
	}
}

func fmtResignChanged(channel string) string {
	return fmt.Sprintf(release.TextResignChanged, channel)
}

// handleAPISystemPointerDigests is GET and POST /api/cli/system/pointer-digests:
// the emission marker per account and the channels still without digests
// (spec §4.6 "Watch for stragglers", "The fleet-wide switch"). A POST turns
// the marker on or off for the accounts it names, or every account the
// console knows, and answers the report as the GET does.
func (s *Server) handleAPISystemPointerDigests(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	if r.Method == http.MethodPost {
		p, _ := principalFrom(r.Context())
		if !s.allowWrite(p, time.Now()) {
			jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
			return
		}
		var req struct {
			On       bool     `json:"on"`
			Accounts []string `json:"accounts"`
		}
		if !readJSON(w, r, &req) {
			return
		}
		if len(s.cfg.Key) == 0 {
			jsonError(w, http.StatusServiceUnavailable, textNoReleaseKey)
			return
		}
		accts, err := s.store.Accounts()
		if err != nil {
			jsonError(w, http.StatusInternalServerError, "could not load accounts")
			return
		}
		for _, a := range accts {
			if len(req.Accounts) > 0 && !slices.Contains(req.Accounts, a.Sqid) {
				continue
			}
			action := "pointer-digests-on"
			if req.On {
				err = release.WriteDigestMarker(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), a.Sqid, addr)
			} else {
				action = "pointer-digests-off"
				err = release.RemoveDigestMarker(ctx, s.cfg.Releases, a.Sqid)
			}
			if err != nil {
				log.Printf("console: pointer digests %s: %v", a.Sqid, err)
				jsonError(w, http.StatusBadGateway, fmt.Sprintf(textMarkerWrite, a.Sqid))
				return
			}
			s.auditSystem(addr, action, "account "+a.Sqid+" (cli)")
		}
	}
	accts, err := s.store.Accounts()
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "could not load accounts")
		return
	}
	// The bucket is the inventory, not this console's database (Astra
	// round 2, finding 2): every account and app directory in it, the
	// console's own accounts first, then any only the bucket holds. A
	// listing that fails answers no report at all, since a shorter one
	// could read as "no channel needs a repair".
	sqids := make([]string, 0, len(accts))
	known := map[string]bool{}
	for _, a := range accts {
		sqids = append(sqids, a.Sqid)
		known[a.Sqid] = true
	}
	inBucket, err := release.BucketAccounts(ctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: pointer digests: listing the bucket's accounts: %v", err)
		jsonError(w, http.StatusBadGateway, textBucketList)
		return
	}
	for _, sqid := range inBucket {
		if !known[sqid] {
			sqids = append(sqids, sqid)
		}
	}
	// Accounts are walked digestWalkers at a time, each into its own slot,
	// so the report keeps the sequential walk's order under the deadline
	// (Fable R3 P2-1).
	// The box reports are folded once, and only if some account lists an
	// app with no row (#1634).
	facts := sync.OnceValue(func() func(acct, app string) appFacts { return s.remoteFactsFold(ctx) })
	walks := make([]digestAccountWalk, len(sqids))
	sem := make(chan struct{}, digestWalkers)
	var wg sync.WaitGroup
	for i, sqid := range sqids {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			walks[i] = s.walkDigestAccount(ctx, sqid, !known[sqid], facts)
		})
	}
	wg.Wait()
	acctRows, chRows, repRows, noAppRows := []digestAcctRow{}, []digestChRow{}, []digestRepRow{}, []digestNoAppRow{}
	for _, wk := range walks {
		acctRows = append(acctRows, wk.row)
		chRows = append(chRows, wk.channels...)
		repRows = append(repRows, wk.repairs...)
		noAppRows = append(noAppRows, wk.noApp...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": acctRows, "channels": chRows, "repairs": repRows, "no_app": noAppRows})
}

// digestWalkers is how many accounts the pointer digests report walks at once.
const digestWalkers = 4

type digestAcctRow struct {
	Account string `json:"account"`
	On      bool   `json:"on"`
	Since   string `json:"since,omitempty"`
	Error   string `json:"error,omitempty"`
	// BucketOnly is an account the bucket holds and this console does
	// not: listed for its heads; a marker request never names it.
	BucketOnly bool `json:"bucket_only,omitempty"`
}

type digestChRow struct {
	Account   string `json:"account"`
	App       string `json:"app"`
	Channel   string `json:"channel"`
	Version   string `json:"version"`
	Straggler bool   `json:"straggler"`
}

// digestRepRow is a channel whose head a fresh or replaced box would refuse
// (release.ChannelDigestState.NeedsRepair), or with Record a promotion
// record one refuses (release.RecordReport: no channel; Error when refused
// for a reason other than an account-less grant, Unread when it was not
// read at all, NoBuild when its build is gone), listed whatever the
// account's marker says: the account
// binding's rollout waits on none. Grant and GrantMintedAt name a key grant
// that names no account the line was signed under.
type digestRepRow struct {
	Account       string `json:"account"`
	App           string `json:"app"`
	Channel       string `json:"channel"`
	Version       string `json:"version"`
	Unbound       bool   `json:"unbound,omitempty"`
	NoRecord      bool   `json:"no_record,omitempty"`
	Record        bool   `json:"record,omitempty"`
	Error         string `json:"error,omitempty"`
	Unread        bool   `json:"unread,omitempty"`
	NoBuild       bool   `json:"no_build,omitempty"`
	Grant         string `json:"grant,omitempty"`
	GrantMintedAt string `json:"grant_minted_at,omitempty"`
	// NoApp is a line of an app this console has no row for, live or in
	// the trash, under an account it has: shipped straight to the bucket
	// and never adopted, or left by a purge that did not finish (#1634).
	// The CLI says so beside the repair, since no member door reaches it.
	NoApp bool `json:"no_app,omitempty"`
}

// grantMinted is a grant's mint time on the wire, or "" for no grant.
func grantMinted(grant string, at time.Time) string {
	if grant == "" {
		return ""
	}
	return at.UTC().Format(time.RFC3339)
}

// digestAccountWalk is one account's part of the pointer digests report.
type digestAccountWalk struct {
	row      digestAcctRow
	channels []digestChRow
	repairs  []digestRepRow
	noApp    []digestNoAppRow
}

// digestNoAppRow is what the box reports say about one app the console has
// no row for and the repair listing names (#1634): read-only evidence for
// the operator, never a verdict. Boxes is how many reports were read and
// Complete whether all were; Running is each report naming a route of the
// app; Silent each report that cannot say which apps its box runs. A box
// that stopped reporting counts by its last report until the status
// listing drops it a day later; At says how old each report is.
type digestNoAppRow struct {
	Account  string            `json:"account"`
	App      string            `json:"app"`
	Complete bool              `json:"complete"`
	Boxes    int               `json:"boxes"`
	Running  []digestBoxReport `json:"running,omitempty"`
	Silent   []digestBoxReport `json:"silent,omitempty"`
}

// digestBoxReport is one box's report in a digestNoAppRow.
type digestBoxReport struct {
	Box     string `json:"box"`
	Channel string `json:"channel,omitempty"`
	At      string `json:"at"`
}

// digestNoAppEvidence is digestNoAppRow for acct/app from the box reports
// (one fold per request of the pages' cached read: this is a report, not a
// decision).
func digestNoAppEvidence(facts func(acct, app string) appFacts, acct, app string) digestNoAppRow {
	r := facts(acct, app).running()
	row := digestNoAppRow{Account: acct, App: app, Complete: r.complete, Boxes: r.boxes}
	for _, br := range r.running {
		row.Running = append(row.Running, digestBoxReport{Box: br.box, Channel: br.rc.Channel, At: br.at.UTC().Format(time.RFC3339)})
	}
	for _, b := range r.silent {
		row.Silent = append(row.Silent, digestBoxReport{Box: b.box, At: b.at.UTC().Format(time.RFC3339)})
	}
	return row
}

// walkDigestAccount reads one account's marker and every app's channels
// for handleAPISystemPointerDigests. A read that fails is the row's error,
// never a shorter listing.
func (s *Server) walkDigestAccount(ctx context.Context, sqid string, bucketOnly bool, facts func() func(acct, app string) appFacts) digestAccountWalk {
	wk := digestAccountWalk{row: digestAcctRow{Account: sqid, BucketOnly: bucketOnly}}
	row := &wk.row
	m, err := release.ReadDigestMarker(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid)
	if err != nil {
		row.Error = err.Error()
		return wk
	}
	if m != nil {
		row.On, row.Since = true, m.At.UTC().Format(time.RFC3339)
	}
	apps, err := release.BucketApps(ctx, s.cfg.Releases, sqid)
	if err != nil {
		row.Error = fmt.Sprintf(textBucketListApps, sqid, err)
		return wk
	}
	noApp := s.digestNoApp(ctx, sqid, bucketOnly)
	for _, app := range apps {
		orphan := noApp(app)
		listed := len(wk.repairs)
		states, _, err := release.DigestReport(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app)
		if err != nil {
			row.Error = err.Error()
			break
		}
		for _, st := range states {
			switch {
			case st.Err != "":
				// Unknown, not "has digests": the account's report is
				// incomplete, so the CLI never calls the fleet ready.
				if row.Error == "" {
					row.Error = st.Err
				}
			case !st.HeadDigest:
				wk.channels = append(wk.channels, digestChRow{Account: sqid, App: app, Channel: st.Channel, Version: st.Version, Straggler: st.Straggler})
			}
			if st.Err == "" && st.RecordErr != "" && row.Error == "" {
				row.Error = st.RecordErr // unknown whether it needs a repair
			}
			if st.Err == "" && st.NeedsRepair() {
				wk.repairs = append(wk.repairs, digestRepRow{Account: sqid, App: app, Channel: st.Channel, Version: st.Version, Unbound: st.Unbound, NoRecord: st.NoRecord,
					Grant: st.Grant, GrantMintedAt: grantMinted(st.Grant, st.GrantMintedAt), NoApp: orphan})
			}
		}
		// Every record a box refuses, whichever head names its version: one
		// that was not read at all is a line and leaves the account
		// unknown, so the gate never reads clean over it.
		recs, err := release.RecordReport(ctx, s.cfg.Releases, s.cfg.ReleasePub, sqid, app)
		if err != nil {
			row.Error = err.Error()
			// The heads already listed keep their evidence line.
			if orphan && len(wk.repairs) > listed {
				wk.noApp = append(wk.noApp, digestNoAppEvidence(facts(), sqid, app))
			}
			break
		}
		for _, rec := range recs {
			if rec.Unread && row.Error == "" {
				row.Error = rec.Err
			}
			wk.repairs = append(wk.repairs, digestRepRow{Account: sqid, App: app, Version: rec.Version, Record: true, Error: rec.Err,
				Unread: rec.Unread, NoBuild: rec.NoBuild, Grant: rec.Grant, GrantMintedAt: grantMinted(rec.Grant, rec.GrantMintedAt), NoApp: orphan})
		}
		if orphan && len(wk.repairs) > listed {
			wk.noApp = append(wk.noApp, digestNoAppEvidence(facts(), sqid, app))
		}
	}
	return wk
}

// digestNoApp answers, per app of the account sqid, whether this console
// has no row for it, live or trashed (digestRepRow.NoApp). Only an account
// the console has is labelled: a bucket-only account's row already says so
// (BucketOnly), and the console can tell nothing about its apps. A lookup
// that fails answers false: the label only adds a hint.
func (s *Server) digestNoApp(ctx context.Context, sqid string, bucketOnly bool) func(app string) bool {
	if bucketOnly {
		return func(string) bool { return false }
	}
	a, err := s.store.AccountBySqid(sqid)
	if err != nil || a == nil {
		if err != nil {
			log.Printf("console: pointer digests: account %s: %v", sqid, err)
		}
		return func(string) bool { return false }
	}
	return func(app string) bool {
		live, err := s.store.HasAppInContext(ctx, a.ID, app)
		if err != nil || live {
			return false
		}
		trashed, err := s.store.HasTrashedAppInContext(ctx, a.ID, app)
		return err == nil && !trashed
	}
}
