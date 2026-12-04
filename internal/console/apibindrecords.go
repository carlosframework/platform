package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/updatewords"
)

// The results of one unbound-record line. "bind" is the dry run's "would
// bind"; "bound" and "already" are a POST's. Every other line is "skip", with
// its reason: one of release's Skip* codes, or one of the reasons below.
const (
	unboundBind    = "bind"
	unboundBound   = "bound"
	unboundAlready = "already"
	unboundSkip    = "skip"

	// unboundNotDeployCredential is a grant that is not `deploy.<name>`, or
	// whose <name> is no deploy credential of this account that was live
	// when the grant was minted (#1684, rule 4). Never bound here: the
	// operator checks it by hand and authorizes the version alone.
	unboundNotDeployCredential = "not-deploy-credential"
	// unboundNotConsoleGrant is a deploy.<name> grant that does not have the
	// shape a console mints for a deploy credential: deployGrantTTL long.
	// An operator-minted builder key may carry any name, deploy.ci
	// included, and lives far longer (Fable, review round 1, P2-1).
	unboundNotConsoleGrant = "not-console-grant"
	// unboundNoConsoleRecord is a grant whose promote this console's audit
	// trail does not hold (Store.DeployPromoteAudited): the credential and
	// the name match, but nothing here shows this account made that
	// promote (Astra, review round 1, P1-1). The operator checks it.
	unboundNoConsoleRecord = "no-console-record"
	// unboundNotRequested is a line whose grant the operator did not name.
	unboundNotRequested = "not-requested"
	// unboundChanged is a record or build that changed since this request
	// planned it (release.ErrBindChanged). Nothing was written.
	unboundChanged = "changed"
	// unboundError is a store error, on the credential check or the bind.
	// The console's log has it; running the command again retries.
	unboundError = "error"
)

// unboundPageDeadline bounds one page's work, inside the CLI client's 30
// seconds. A variable so a test need not wait it out.
var unboundPageDeadline = 25 * time.Second

// unboundDefaultLimit is a page's size when the request names none: well
// inside the console's request time for a page of binds.
const unboundDefaultLimit = 200

// unboundLine is one RecordBindLine with what this request did about it.
type unboundLine struct {
	release.RecordBindLine
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
	// AuditMatch says this console's audit trail holds the promote the
	// line's grant was minted for (Store.DeployPromoteAudited). The dry
	// run shows it on every line so the operator sees the evidence before
	// naming the grants to bind (Paul's ruling A, 2026-12-04).
	AuditMatch bool `json:"audit_match"`
}

// handleAPIUnboundRecords is `carlos releases authorize --all` (#1684, hunt
// H3-M2 option B; spec docs/superpowers/specs/2026-12-04-bind-unbound-
// records-design.md). A console before v0.44.2 signed each deploy-credential
// promote's record under a `deploy.<credential>` key grant that names no
// account, and v0.44.2+ readers refuse those records. This door binds them:
// it re-signs each record's own payload, byte for byte, with the root key
// the console holds (release.Signer.BindRecord). The record keeps its
// channel, time, actor and digest, so it says what it said before; nothing
// new is authorized.
//
// GET is the dry run, POST binds. Both take one page: `after`, a version
// cursor, and `limit` (default 200, at most release.MaxRecordBindLimit), and
// answer the page's lines and the next cursor ("" at the end). The dry run
// takes an optional grant filter as `grant` query parameters. A POST must
// name the grants to bind in its "grants" list: the operator decides what
// is bound, after reading the dry run (Paul's ruling A on #1684, after
// review round 2), and the console's checks only narrow that.
//
// What is bound. release.PlanRecordBinds lists only records that verify
// apart from their account binding and whose build still hashes to the
// record's digest; every other record it lists with a skip reason, passed
// through. On top of that the console binds a line only when all of these
// hold, and lists it with the first that fails:
//
//   - the grant is `deploy.<name>` and this account held a deploy credential
//     <name>, for this app or account-wide, live at the grant's mint
//     (Store.DeployCredentialLiveAt; else not-deploy-credential);
//   - the grant lives exactly deployGrantTTL, as every console deploy grant
//     has (else not-console-grant);
//   - the console's own audit trail holds the CLI promote door's row for
//     this version and channel under `service:<sqid>/<name>`, inside the
//     grant's lifetime (Store.DeployPromoteAudited; else no-console-record).
//     audit_match is true only on a line whose row was found; a line that
//     failed an earlier check was never looked up and shows false;
//   - the operator named the grant (else not-requested).
//
// A grant's name alone proves nothing: an operator may have minted a
// builder key called deploy.ci for any account. The lifetime and the
// audit row are evidence only this console holds. They still cannot name
// the exact record a promote wrote; the operator's naming of the grant,
// after the dry run, is what carries that.
//
// The bind names the record by the digest of the bytes this request's plan
// read, the same read whose grant mint time the credential check used. A
// record replaced in between is not bound (release.ErrBindChanged: skipped
// as "changed"); one bound in between reads as already bound.
//
// The doors are handleAPIAuthorize's: operator-only (R19) through
// apiSystemRoller, whose refusal is its own bare 404 (R20), then account
// membership (apiAccountApp); person-only (the route's Allow is empty), so
// no credential, the app's own deploy credential included, binds what it
// signed. The POST draws once on the write budget, before any store work.
// A POST that binds anything writes one activity line for the page, naming
// every version it bound (review round 1, Astra P2-3).
func (s *Server) handleAPIUnboundRecords(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.apiSystemRoller(w, r); !ok {
		return
	}
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	post := r.Method == http.MethodPost
	if post {
		p, _ := principalFrom(r.Context())
		if !s.allowWrite(p, time.Now()) {
			jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
			return
		}
	}
	q := r.URL.Query()
	after := q.Get("after")
	if after != "" && !release.ValidVersion(after) {
		jsonError(w, http.StatusBadRequest, "invalid after: not a version")
		return
	}
	limit := unboundDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > release.MaxRecordBindLimit {
			jsonError(w, http.StatusBadRequest, fmt.Sprintf("invalid limit: 1-%d", release.MaxRecordBindLimit))
			return
		}
		limit = n
	}
	grants := q["grant"]
	if post {
		var req struct {
			Grants []string `json:"grants"`
		}
		// An empty body decodes as no grants, which is refused below.
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			jsonError(w, http.StatusBadRequest, "invalid body: want {\"grants\": [...]}")
			return
		}
		grants = req.Grants
		// The operator names what is bound (Paul's ruling A): the console's
		// checks narrow it, they never decide it alone.
		if len(grants) == 0 {
			jsonError(w, http.StatusBadRequest, "name the grants to bind: {\"grants\": [\"deploy.<name>\", ...]}")
			return
		}
		if len(s.cfg.Key) == 0 {
			jsonError(w, http.StatusServiceUnavailable, updatewords.Text("settings.authorize.no-key"))
			return
		}
	}
	// Inside the CLI's 30-second console client (auth.go), so a slow page
	// ends here, with its unreached lines answered as "error" and left
	// alone, rather than in a client timeout that hides what the page did
	// (review round 3, Astra P2-1).
	ctx, cancel := context.WithTimeout(r.Context(), unboundPageDeadline)
	defer cancel()
	plan, next, err := release.PlanRecordBinds(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, after, limit)
	if err != nil {
		log.Printf("console: api unbound records %s/%s after %q: %v", acct.Sqid, app, after, err)
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	// One lookup per grant: a page of records is mostly a handful of
	// grants, each minted once.
	type credKey struct {
		name   string
		minted int64
	}
	live := map[credKey]bool{}
	ownCredential := func(l release.RecordBindLine) (bool, error) {
		name, ok := strings.CutPrefix(l.Grant, "deploy.")
		if !ok || name == "" {
			return false, nil
		}
		k := credKey{name, l.GrantMintedAt.Unix()}
		if v, seen := live[k]; seen {
			return v, nil
		}
		v, err := s.store.DeployCredentialLiveAt(ctx, acct.ID, app, name, l.GrantMintedAt)
		if err != nil {
			return false, err
		}
		live[k] = v
		return v, nil
	}
	// audited is the provenance check: the console's own audit row for
	// the promote this grant was minted for. One query a line; a page is
	// at most MaxRecordBindLimit lines.
	audited := func(l release.RecordBindLine) (bool, error) {
		name := strings.TrimPrefix(l.Grant, "deploy.")
		return s.store.DeployPromoteAudited(ctx, acct.ID, acct.Sqid, app, name, l.Version, l.Channel, l.GrantMintedAt, l.GrantExpiresAt)
	}
	lines := make([]unboundLine, 0, len(plan))
	var toBind []int // indexes into lines, for a POST
	for _, l := range plan {
		lines = append(lines, unboundLine{RecordBindLine: l, Result: unboundSkip})
		o := &lines[len(lines)-1]
		if l.Skip != "" {
			o.Reason = l.Skip
			continue
		}
		own, err := ownCredential(l)
		if err != nil {
			log.Printf("console: api unbound records %s/%s %s: %v", acct.Sqid, app, l.Version, err)
			o.Reason = unboundError
			continue
		}
		if !own {
			o.Reason = unboundNotDeployCredential
			continue
		}
		if l.GrantExpiresAt.Sub(l.GrantMintedAt) != deployGrantTTL {
			o.Reason = unboundNotConsoleGrant
			continue
		}
		seen, err := audited(l)
		if err != nil {
			log.Printf("console: api unbound records %s/%s %s: %v", acct.Sqid, app, l.Version, err)
			o.Reason = unboundError
			continue
		}
		o.AuditMatch = seen
		if !seen {
			o.Reason = unboundNoConsoleRecord
			continue
		}
		if len(grants) > 0 && !slices.Contains(grants, l.Grant) {
			o.Reason = unboundNotRequested
			continue
		}
		if !post {
			o.Result = unboundBind
			continue
		}
		toBind = append(toBind, len(lines)-1)
	}
	// The page's binds are one app mutation (claim_route_writes.go), as
	// release.Signer.Authorize's single write is: each is a conditional
	// write of the app's bucket, and with HostClaim on a write outside the
	// app's admitted operation is refused. The checks above are reads and
	// stay outside it. A line the mutation never reached (it was refused
	// before running, or ran out of time) is an "error" line, left alone.
	bound, boundGrants, boundVersions, done := 0, []string{}, []string{}, 0
	if len(toBind) > 0 {
		signer := release.RootSigner(s.cfg.Key)
		err := s.appMutation(ctx, acct, app, "promotion-record-bind", func(ctx context.Context) error {
			for _, i := range toBind {
				o := &lines[i]
				already, err := signer.BindRecord(ctx, s.cfg.Releases, acct.Sqid, app, o.Version, o.RecordDigest)
				done++
				switch {
				case errors.Is(err, release.ErrBindChanged):
					o.Reason = unboundChanged
				case err != nil:
					log.Printf("console: api unbound records %s/%s %s: bind: %v", acct.Sqid, app, o.Version, err)
					o.Reason = unboundError
				case already:
					o.Result = unboundAlready
				default:
					o.Result = unboundBound
					bound++
					boundVersions = append(boundVersions, o.Version)
					if !slices.Contains(boundGrants, o.Grant) {
						boundGrants = append(boundGrants, o.Grant)
					}
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("console: api unbound records %s/%s: the bind mutation: %v", acct.Sqid, app, err)
			for _, i := range toBind[done:] {
				lines[i].Reason = unboundError
			}
		}
	}
	if bound > 0 {
		slices.Sort(boundGrants)
		s.auditActivity(acct, app, addr, Activity{
			Action: "authorize", TargetType: "release", Target: "unbound records",
			Detail: fmt.Sprintf("bound %d promotion records signed under %s with the root key: %s (cli)",
				bound, strings.Join(boundGrants, ", "), strings.Join(boundVersions, ", ")),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines, "next": next})
}
