// The host-retry door (zero-downtime spec §8.4, §9.1): `carlos instances
// retry <host>` clears one instance's failure hold, and its next attempt
// runs as a canary. The app-wide retry is `carlos promote --retry`, which
// re-signs the channel pointer.
//
// The request rides the narrowed-restart log as selector kind "retry"
// (release.RestartScopeRetry). A box built before that kind steps over it;
// one built after hands it to its rollout manager. Every box can write that
// log (Astra impl-6 finding 5), so the entry carries a grant the root key
// signs here (release.HostRetryGrant, spec §11; Paul's ruling on plan 6 Q4,
// amadan #272), naming the held build and its restriction's epoch as the
// box reported them, and a box clears nothing on an entry without one. A
// console with no key (read-only) answers 503 and writes nothing. ROLE:
// operate, as `carlos restart` is.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

const (
	apiRetryStore     = "could not write the retry request. Try again"
	apiRetryHostAudit = "requested a retry of %s on %s (%s)"
	apiRetryNotHeld   = "%s is not held back by a failed build, as far as its box last reported, so there is nothing to retry"
	// apiRetryNoKey is a read-only console's answer: a retry is a grant the
	// root key signs (spec §11), and there is no key here to sign it.
	apiRetryNoKey = "no signing key on this host. this console cannot request a retry"
)

var (
	errRetryNoRecord = errors.New("retry: no such instance")
	errRetryNotHeld  = errors.New("retry: not held")
	errRetryNoKey    = errors.New("retry: no signing key on this console")
)

// retryHostBuild is the build holding host back, and the epoch of that
// restriction and the failure book it counts in (plan review finding 13;
// final review round 1, finding 3), as its box reports them. The record
// must exist in this account and app (the instance family's 404), and the
// report must be this app's own (boxJoin.rollout), read through the same
// loader as the list and the instance page (loadRolloutJoin). A box that
// could not arm its scheduler is not held, except one that declined the
// flag (a decline code, rolloutwords.UnavailableDeclines) and reports the
// host held by the failure book it still honours: that box verifies and
// applies a signed retry too (Task 10, plan review #5). A refusing box, or
// one whose code this console does not know, is never retried here. A box
// older than the epoch reports 0, and one older than the book reports "":
// each is signed as it is, and no box accepts it.
func (s *Server) retryHostBuild(ctx context.Context, acct *Account, app, host string) (heldRestriction, error) {
	if _, err := provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, host); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return heldRestriction{}, errRetryNoRecord
		}
		return heldRestriction{}, err
	}
	join, _ := s.loadRolloutJoin(ctx, acct.Sqid, time.Now(), nil)
	ro := join.rollout(host, acct.Sqid, app)
	if ro == nil || ro.HeldBy == "" || (ro.Unavailable != "" && !rolloutwords.UnavailableDeclines(ro.Unavailable)) {
		return heldRestriction{}, errRetryNotHeld
	}
	return heldRestriction{build: ro.HeldBy, book: ro.heldBook, epoch: ro.heldEpoch}, nil
}

// heldRestriction is what a retry grant names: the build holding the host
// back, and that restriction's epoch and book as its box reported them.
type heldRestriction struct {
	build, book string
	epoch       uint64
}

// requestHostRetry signs the retry grant for held (its build, book and
// epoch) with the root key, appends it as a retry request, by the same
// append the narrowed-restart door uses, and announces it on the serial. With no key
// it writes nothing (errRetryNoKey): an unsigned entry is one every box
// drops.
func (s *Server) requestHostRetry(ctx context.Context, acct, app, host string, held heldRestriction) (release.RestartRequest, error) {
	if s.cfg.Key == nil {
		return release.RestartRequest{}, errRetryNoKey
	}
	signed, err := release.SignHostRetry(release.RootSigner(s.cfg.Key), acct, app, host, held.build, held.book, held.epoch, time.Now())
	if err != nil {
		return release.RestartRequest{}, err
	}
	req, err := release.AppendRestartScope(ctx, s.cfg.Releases, acct, app,
		release.RestartScope{Kind: release.RestartScopeRetry, Value: host, Signed: signed})
	if err != nil {
		return release.RestartRequest{}, err
	}
	s.bumpSerial(ctx)
	return req, nil
}

func (s *Server) handleAPIInstanceRetry(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	host := r.PathValue("host")
	if !provision.ValidHostShape(host) {
		http.NotFound(w, r)
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests. wait a minute and try again")
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no deployment bucket on this host. this console cannot request a retry")
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable, apiRetryNoKey)
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	held, err := s.retryHostBuild(ctx, acct, app, host)
	switch {
	case errors.Is(err, errRetryNoRecord):
		http.NotFound(w, r)
		return
	case errors.Is(err, errRetryNotHeld):
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiRetryNotHeld, host))
		return
	case err != nil:
		log.Printf("console: api instance retry %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, "could not read the instance")
		return
	}
	build := held.build
	rr, err := s.requestHostRetry(ctx, acct.Sqid, app, host, held)
	if err != nil {
		log.Printf("console: api instance retry %s/%s/%s: %v", acct.Sqid, app, host, err)
		jsonError(w, http.StatusBadGateway, apiRetryStore)
		return
	}
	s.auditActivity(acct, app, addr, Activity{Action: "retry", TargetType: "instance", Target: host,
		Message: message, Detail: fmt.Sprintf(apiRetryHostAudit, build, host, "cli")})
	writeJSON(w, http.StatusOK, map[string]any{"result": "requested", "id": rr.ID, "version": build, "host": host})
}
