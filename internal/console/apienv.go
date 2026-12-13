// The owner's doors onto owned environments (team-scoped credentials §5):
// adopt, release and fork. All three change what a credential reaches, and
// fork moves sealed secrets into a scope's reach, so each is owner-gated
// (apiOwnerAccountFor, the gate services create uses) and closed to every
// service role (svcrole.Set{}). Each runs under the app's record lock, so
// no record can bind into or out of the environment while it decides, and
// each refuses while any record is bound: adopt would silently drop a
// running instance's inherited keys, release would silently hand it the
// owner's defaults (round 2, D).
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

// environmentOwnerGate is the three doors' shared front: the account for
// this principal (the membership-hiding 404), the owner check (403), the
// app (404), the write budget, and a console with a bucket.
func (s *Server) environmentOwnerGate(w http.ResponseWriter, r *http.Request, purpose string) (Principal, *Account, string, bool) {
	p, acct, ok := s.apiOwnerAccountFor(w, r, purpose)
	if !ok {
		return Principal{}, nil, "", false
	}
	app := r.PathValue("app")
	found, err := s.store.HasAppIn(acct.ID, app)
	if err != nil {
		log.Printf("console: api environments %s/%s: has-app: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, "could not check the app — try again")
		return Principal{}, nil, "", false
	}
	if !found {
		http.NotFound(w, r)
		return Principal{}, nil, "", false
	}
	if s.refuseLinkedJSON(w, r, acct, app) {
		return Principal{}, nil, "", false
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return Principal{}, nil, "", false
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, mainGateCopy().noBucket)
		return Principal{}, nil, "", false
	}
	return p, acct, app, true
}

// environmentBoundHosts is the hosts of the app's records bound to env,
// sorted, with the truncation flag of the listing: a listing that holds
// more than instanceListMax records cannot say the environment is unbound.
func (s *Server) environmentBoundHosts(ctx context.Context, acct, app, env string) ([]string, bool, error) {
	recs, truncated, err := s.listRecords(ctx, acct, app, instanceListMax)
	if err != nil {
		return nil, false, err
	}
	var hosts []string
	for _, rec := range recs {
		if rec.Environment == env {
			hosts = append(hosts, rec.Host)
		}
	}
	return hosts, truncated, nil
}

// boundRefusal is the refusal adopt and release share for an environment
// a record is still bound to, naming the first host so the owner knows
// what to rebind or delete first.
func (s *Server) boundRefusal(w http.ResponseWriter, ctx context.Context, acct, app, env, verb string) (refused bool) {
	hosts, truncated, err := s.environmentBoundHosts(ctx, acct, app, env)
	if err != nil {
		log.Printf("console: api environments %s %s/%s (%s): list records: %v", verb, acct, app, env, err)
		jsonError(w, http.StatusBadGateway, "could not read this app's instances — try again")
		return true
	}
	if truncated {
		jsonError(w, http.StatusConflict, fmt.Sprintf("%s has more than %d instances, so whether any is bound to environment %s cannot be checked", app, instanceListMax, env))
		return true
	}
	if len(hosts) > 0 {
		jsonError(w, http.StatusConflict, fmt.Sprintf("environment %s is bound to %d instance(s), such as %s. rebind or delete them, then %s it",
			env, len(hosts), hosts[0], verb))
		return true
	}
	return false
}

// handleAPIEnvironmentAdopt answers `carlos env adopt`: marks an existing,
// unbound environment as owned by a scope, stripping the platform-managed
// keys it holds (the walks then mint the environment's own, §3a).
func (s *Server) handleAPIEnvironmentAdopt(w http.ResponseWriter, r *http.Request) {
	p, acct, app, ok := s.environmentOwnerGate(w, r, "adopt an environment into a team scope")
	if !ok {
		return
	}
	env := r.PathValue("name")
	if env == "" || !validAPIEnvironment(w, env) {
		if env == "" {
			http.NotFound(w, r)
		}
		return
	}
	var req struct {
		Scope   string `json:"scope"`
		Message string `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	if !ValidTeamScope(req.Scope) {
		jsonError(w, http.StatusBadRequest, "invalid scope: 3-32 characters, a letter first, then letters, digits and hyphens, a letter or digit last")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	var stripped []string
	err := func() error {
		defer s.lockApp(acct.Sqid, app)()
		if s.boundRefusal(w, ctx, acct.Sqid, app, env, "adopt") {
			return errAnswered
		}
		m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, env)
		if err != nil {
			return err
		}
		if !found {
			jsonError(w, http.StatusNotFound, "no such environment")
			return errAnswered
		}
		if m.OwnerScope != "" && m.OwnerScope != req.Scope {
			jsonError(w, http.StatusConflict, "environment "+env+" is owned by team scope "+m.OwnerScope+". release it first")
			return errAnswered
		}
		if m.OwnerScope == req.Scope {
			// Already that scope's: idempotent, and the keys the walks
			// minted for it stay (whole-branch review P3).
			return errAlreadyOwned
		}
		managed, err := s.platformManagedKeys(ctx, acct.Sqid, app, env)
		if err != nil {
			return err
		}
		stripped = platformManagedList(managed, m.SortedKeys())
		return appconfig.SetEnvironmentOwner(ctx, s.cfg.Releases, acct.Sqid, app, env, req.Scope, stripped)
	}()
	if errors.Is(err, errAnswered) {
		return
	}
	if errors.Is(err, errAlreadyOwned) {
		writeJSON(w, http.StatusOK, map[string]any{"environment": env, "scope": req.Scope, "stripped": []string{}})
		return
	}
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api environments adopt %s/%s (%s)", acct.Sqid, app, env), err)
		return
	}
	actor := auditActor(p, acct)
	s.auditActivity(acct, app, actor, Activity{
		Action: "env-adopt", TargetType: "environment", Target: env, Message: message,
		Detail: fmt.Sprintf("adopted environment %s into team scope %s, platform-managed keys left out: %s (cli)", env, req.Scope, noneOr(stripped)),
	})
	s.bumpSerial(ctx)
	// The mint seals to the key sealKeyFor chooses, under the account lock
	// (fleet secrets key spec §5.2.1). Taken here, after the app lock above
	// was released, so the lock order holds.
	unlockAcct := s.lockAccount(acct.Sqid)
	mintErr := s.mintOwnedEnvironment(ctx, acct, app, env)
	unlockAcct()
	if fe := (*envFromError)(nil); errors.As(mintErr, &fe) {
		// Adopted, but a switched app's From did not land (P2-4).
		jsonError(w, http.StatusBadGateway, fe.msg())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"environment": env, "scope": req.Scope, "stripped": stripped})
}

// handleAPIEnvironmentRelease answers `carlos env release`: clears an
// unbound environment's owner, writing it back as schema 1, after reaping
// the platform credentials minted for it (§3a). A reap that fails refuses
// the release, so an environment never reads as unowned while it still
// holds credentials minted for a scope.
func (s *Server) handleAPIEnvironmentRelease(w http.ResponseWriter, r *http.Request) {
	p, acct, app, ok := s.environmentOwnerGate(w, r, "release an environment from a team scope")
	if !ok {
		return
	}
	env := r.PathValue("name")
	if env == "" || !validAPIEnvironment(w, env) {
		if env == "" {
			http.NotFound(w, r)
		}
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if !readJSONAllowEmpty(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	scope := ""
	err := func() error {
		defer s.lockApp(acct.Sqid, app)()
		if s.boundRefusal(w, ctx, acct.Sqid, app, env, "release") {
			return errAnswered
		}
		m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, env)
		if err != nil {
			return err
		}
		if !found {
			jsonError(w, http.StatusNotFound, "no such environment")
			return errAnswered
		}
		if m.OwnerScope == "" {
			jsonError(w, http.StatusConflict, "environment "+env+" is not owned by a team scope")
			return errAnswered
		}
		scope = m.OwnerScope
		if err := s.reapOwnedEnvironmentCredentials(ctx, acct, app, env); err != nil {
			log.Printf("console: api environments release %s/%s (%s): reap credentials: %v", acct.Sqid, app, env, err)
			jsonError(w, http.StatusBadGateway, "could not revoke the environment's platform credentials — nothing was released; try again")
			return errAnswered
		}
		return appconfig.SetEnvironmentOwner(ctx, s.cfg.Releases, acct.Sqid, app, env, "", nil)
	}()
	if errors.Is(err, errAnswered) {
		return
	}
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api environments release %s/%s (%s)", acct.Sqid, app, env), err)
		return
	}
	s.auditActivity(acct, app, auditActor(p, acct), Activity{
		Action: "env-release", TargetType: "environment", Target: env, Message: message,
		Detail: fmt.Sprintf("released environment %s from team scope %s, its platform credentials revoked (cli)", env, scope),
	})
	// The relay's identity is withdrawn by the converge, now that the
	// bundle no longer reads as owned.
	s.withdrawOwnedEnvironmentRelay(ctx, acct, app, env)
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"environment": env, "scope": scope})
}

// handleAPIEnvironmentFork answers `carlos env fork`: a new environment
// owned by a scope, holding the source's own keys only (never the default
// bundle's, never a platform-managed key), envelopes copied verbatim. The
// target meets §3's capture rules under the record lock: no record may
// reference it, and no bundle may hold it.
func (s *Server) handleAPIEnvironmentFork(w http.ResponseWriter, r *http.Request) {
	p, acct, app, ok := s.environmentOwnerGate(w, r, "fork an environment for a team scope")
	if !ok {
		return
	}
	var req struct {
		From    string `json:"from"`
		To      string `json:"to"`
		Scope   string `json:"scope"`
		Message string `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	from, to := strings.TrimSpace(req.From), strings.TrimSpace(req.To)
	if from == "" {
		jsonError(w, http.StatusBadRequest, "the default bundle cannot be forked into a team scope — name a source environment (--from)")
		return
	}
	if !validAPIEnvironment(w, from) || !validAPIEnvironment(w, to) {
		return
	}
	if to == "" {
		jsonError(w, http.StatusBadRequest, "name the environment to create (--to)")
		return
	}
	if !ValidTeamScope(req.Scope) {
		jsonError(w, http.StatusBadRequest, "invalid scope: 3-32 characters, a letter first, then letters, digits and hyphens, a letter or digit last")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	// The mint below seals to the key sealKeyFor chooses, so the fork holds
	// the account lock a key replacement holds (fleet secrets key spec
	// §5.2.1), from before the app lock to the end of the mint: account
	// first, then app. Released once, on every path, so the answer is
	// written without it.
	unlockAcct := s.lockAccount(acct.Sqid)
	var releaseAcct sync.Once
	defer releaseAcct.Do(unlockAcct)
	var stripped []string
	err := func() error {
		defer s.lockApp(acct.Sqid, app)()
		hosts, truncated, err := s.environmentBoundHosts(ctx, acct.Sqid, app, to)
		if err != nil {
			return err
		}
		if truncated {
			jsonError(w, http.StatusConflict, fmt.Sprintf("%s has more than %d instances, so whether any references environment %s cannot be checked", app, instanceListMax, to))
			return errAnswered
		}
		if len(hosts) > 0 {
			jsonError(w, http.StatusConflict, fmt.Sprintf("environment %s is referenced by %d instance(s), such as %s — choose another name", to, len(hosts), hosts[0]))
			return errAnswered
		}
		src, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, from)
		if err != nil {
			return err
		}
		if !found {
			jsonError(w, http.StatusNotFound, "no such environment")
			return errAnswered
		}
		managed, err := s.platformManagedKeys(ctx, acct.Sqid, app, from)
		if err != nil {
			return err
		}
		stripped = platformManagedList(managed, src.SortedKeys())
		err = appconfig.ForkEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, from, to, req.Scope, stripped)
		var formatErr *appconfig.ForkFormatError
		switch {
		case errors.As(err, &formatErr):
			// Nothing was created. The sentence names only vars whose
			// stored names pass ValidVarName (Names), and nothing is
			// logged: a stored name that fails it never reaches a response
			// or a log line. With no valid name there is no list, so the
			// refusal counts them instead.
			msg := envFill(copyForkSealedFormat, "env", from, "names", formatErr.Names())
			if len(formatErr.Vars) == 0 {
				msg = envFill(copyForkSealedFormatAllBadNames, "env", from, "count", strconv.Itoa(formatErr.Invalid))
			}
			jsonError(w, http.StatusConflict, msg)
			return errAnswered
		case errors.Is(err, appconfig.ErrEnvironmentMissing):
			jsonError(w, http.StatusNotFound, "no such environment")
			return errAnswered
		case errors.Is(err, appconfig.ErrOwnedElsewhere):
			jsonError(w, http.StatusConflict, "environment "+from+" is owned by another team scope; cross-scope transfer is not a thing this door does")
			return errAnswered
		case errors.Is(err, appconfig.ErrEnvironmentExists):
			jsonError(w, http.StatusConflict, "environment "+to+" already exists — choose another name")
			return errAnswered
		}
		return err
	}()
	if errors.Is(err, errAnswered) {
		return
	}
	if err != nil {
		s.configStoreError(w, fmt.Sprintf("api environments fork %s/%s (%s -> %s)", acct.Sqid, app, from, to), err)
		return
	}
	s.auditActivity(acct, app, auditActor(p, acct), Activity{
		Action: "env-fork", TargetType: "environment", Target: to, Message: message,
		Detail: fmt.Sprintf("forked environment %s into %s for team scope %s, platform-managed keys left out: %s (cli)", from, to, req.Scope, noneOr(stripped)),
	})
	s.bumpSerial(ctx)
	mintErr := s.mintOwnedEnvironment(ctx, acct, app, to)
	releaseAcct.Do(unlockAcct)
	if fe := (*envFromError)(nil); errors.As(mintErr, &fe) {
		// Forked, but a switched app's From did not land (P2-4).
		jsonError(w, http.StatusBadGateway, fe.msg())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "scope": req.Scope, "stripped": stripped})
}

// copyForkSealedFormat is the fork door's refusal of a fork that would
// retain a CSB3 secret. {env} is the source environment; {names} is
// appconfig.ForkFormatError.Names, which carries only names that pass
// ValidVarName.
//
// fork.sealedformat (approved by Paul, review eqi3vvcitroy2gbx5rotjn7nee)
const copyForkSealedFormat = "Environment {env} holds secrets sealed with the post-quantum format (CSB3), which this deployment doesn't accept yet: {names}. Nothing was forked."

// copyForkSealedFormatAllBadNames is the same refusal when no retained
// CSB3 var has a stored name that passes ValidVarName, so there is no name
// to list. {env} is the source environment; {count} is
// appconfig.ForkFormatError.Invalid.
//
// fork.sealedformat.allbadnames (approved by Paul, review
// eqi3vvcitroy2gbx5rotjn7nee)
const copyForkSealedFormatAllBadNames = "Environment {env} holds {count} secrets sealed with the post-quantum format (CSB3), which this deployment doesn't accept yet. Their stored names aren't valid variable names, so they aren't listed. Nothing was forked."

// errAnswered marks a refusal the door has already written.
var errAnswered = errors.New("console: answered")

// errAlreadyOwned is an adopt by the scope that already owns the
// environment: nothing to change.
var errAlreadyOwned = errors.New("console: already owned by that scope")

// noneOr renders a key list for an audit row, "none" when empty.
func noneOr(keys []string) string {
	if len(keys) == 0 {
		return "none"
	}
	return strings.Join(keys, ", ")
}

// readJSONAllowEmpty is readJSON for a door whose body may be absent: an
// empty body decodes as the zero request.
func readJSONAllowEmpty(w http.ResponseWriter, r *http.Request, into any) bool {
	if r.ContentLength == 0 {
		return true
	}
	return readJSON(w, r, into)
}
