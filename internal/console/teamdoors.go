// The team credential's doors: one registration (cliScopedRoute) and one
// deciding function (teamInScope). A team credential reaches an instance
// only through its environment: an instance is in scope when the
// environment its record binds to is owned by the credential's scope, a
// hostname claim when its route is such an instance, an environment when
// its bundle carries the scope. The default bundle, an instance bound to it,
// and every app-wide verb are never in scope, and an out-of-scope target
// answers the same bytes as an unknown one.
//
// Design: implementation/team-scoped-credentials.md §3, §4. The order at a
// scoped door is fixed and the same as every other door's: the role gate
// (403, constant), then the app binding (the family's byte-identical 404),
// then the scope (the same 404), then the handler. A non-team principal
// skips the scope step and reaches the handler exactly as it did before.
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/svcrole"
)

// scopeTarget says what a scoped door's subject is, so teamInScope knows
// where to read the environment, host or route the request names.
type scopeTarget int

const (
	// scopeList is a list door: nothing is refused up front, and the
	// handler filters its rows through teamFrom.
	scopeList scopeTarget = iota + 1
	// scopeHost is a door whose {host} names an instance record.
	scopeHost
	// scopeEnvironmentQuery is GET /config: ?environment= names a bundle.
	scopeEnvironmentQuery
	// scopeEnvironmentBody is PUT /config: body.environment names a bundle
	// that may not exist yet (the capture rules in the handler decide).
	scopeEnvironmentBody
	// scopeCreateBody is POST /instances: body.environment must be owned.
	scopeCreateBody
	// scopeRestartBody is POST /restart/scope: body.host in scope, or
	// body.environment owned; neither is the whole app, which never is.
	scopeRestartBody
	// scopeDomainBody is POST /domains: body.route names an instance.
	scopeDomainBody
	// scopeDomainHost is a door whose {host} names a hostname claim.
	scopeDomainHost
)

// teamScopeBodyMax bounds how much of a body the scope step reads before
// handing it back to the handler: the largest limit any scoped door
// applies itself (configPutMaxBytes), plus one so the handler still sees an
// over-long body as over-long.
const teamScopeBodyMax = configPutMaxBytes + 1

// cliScopedRoute registers one door a TEAM credential may reach, beside
// the roles that reach it through cliRoute (allow, the non-team Set). It
// records allow ∪ {Team} in s.cliRoles — so doorsFor and the registration
// scan see the door's whole reach — and runs teamInScope for a team
// principal after the role gate and the app binding, before the handler.
// It is the only registration that admits Team: cliRoute panics on a Set
// that permits it, and svcrole.Allow and Exactly refuse to build one.
func (s *Server) cliScopedRoute(d routeDecl, h http.HandlerFunc) {
	pattern, allow, target := d.Pattern, d.Allow, d.Target
	if allow.Permits(svcrole.Team) {
		panic("console: cliScopedRoute " + pattern + ": allow already permits team; pass the non-team set")
	}
	set := svcrole.Scoped(allow)
	if s.cliRoles == nil {
		s.cliRoles = map[string]svcrole.Set{}
	}
	s.cliRoles[pattern] = set
	s.registerRoute(d, s.cliGate(set, func(w http.ResponseWriter, r *http.Request) {
		p, _ := principalFrom(r.Context())
		if p.Kind == PrincipalService && p.Role == svcrole.Team {
			tv, ok := s.teamInScope(w, r, p, target)
			if !ok {
				return
			}
			if h := teamScopedHook.Load(); h != nil {
				(*h)(r)
			}
			r = r.WithContext(context.WithValue(r.Context(), teamKey{}, tv))
		}
		h(w, r)
	}))
}

// teamScopedHook, when set, runs after a team request passes its scope
// step and before the handler. A TEST SEAM: the stale-authorization races
// (#447), where the target changes between the two.
var teamScopedHook atomic.Pointer[func(r *http.Request)]

// teamKey is the context key the scoped registration stashes the team's
// view under. Unexported, so nothing outside this package can forge one.
type teamKey struct{}

// teamFrom reads the team view a scoped door installed. ok is false for a
// request by any other principal, and for a request that did not come
// through cliScopedRoute: a handler that asks and gets false filters
// nothing, which is right for every non-team caller.
func teamFrom(ctx context.Context) (*teamView, bool) {
	tv, ok := ctx.Value(teamKey{}).(*teamView)
	return tv, ok
}

// teamView is what a scoped door's handler knows about the team principal
// it is serving: its scope, its binding, and a per-request cache of which
// environments the scope owns, so a list of fifty instances bound to three
// environments costs three bundle reads, not fifty.
type teamView struct {
	scope string
	acct  *Account
	app   string

	mu     sync.Mutex
	owners map[string]ownerRes
}

// ownerRes is one environment bundle's ownership as read for this request.
type ownerRes struct {
	scope string
	found bool
	err   error
}

// auditSuffix is what every team mutation appends to its activity Detail
// (§6): the role and the scope, so the row does not depend on a later
// `services list` to say what acted.
func (tv *teamView) auditSuffix() string { return " role=team scope=" + tv.scope }

// owner reads env's bundle once per request and reports its owner scope.
func (tv *teamView) owner(ctx context.Context, s *Server, env string) ownerRes {
	tv.mu.Lock()
	defer tv.mu.Unlock()
	if r, done := tv.owners[env]; done {
		return r
	}
	if tv.owners == nil {
		tv.owners = map[string]ownerRes{}
	}
	var r ownerRes
	if env == "" || !appconfig.ValidEnvironmentName(env) {
		// The default bundle and an unnameable bundle are never owned.
		r = ownerRes{}
	} else {
		m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, tv.acct.Sqid, tv.app, env)
		r = ownerRes{found: found, err: err}
		if found {
			r.scope = m.OwnerScope
		}
	}
	tv.owners[env] = r
	return r
}

// ownsEnvironment reports whether env is owned by this scope. A read
// failure is reported, never read as either answer.
func (tv *teamView) ownsEnvironment(ctx context.Context, s *Server, env string) (bool, error) {
	r := tv.owner(ctx, s, env)
	if r.err != nil {
		return false, r.err
	}
	return r.found && r.scope == tv.scope, nil
}

// ownsRecord reports whether rec is in scope: bound to an environment this
// scope owns. A record bound to nothing reads the default bundle and is
// never in scope (§3).
func (tv *teamView) ownsRecord(ctx context.Context, s *Server, rec provision.Record) (bool, error) {
	if rec.Environment == "" {
		return false, nil
	}
	return tv.ownsEnvironment(ctx, s, rec.Environment)
}

// ownedNames is every environment of the app this scope owns, sorted, as
// GET /config's `environments` lists it for a team (§4).
func (tv *teamView) ownedNames(ctx context.Context, s *Server) ([]string, error) {
	owners, err := appconfig.EnvironmentOwners(ctx, s.cfg.Releases, tv.acct.Sqid, tv.app)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for name, scope := range owners {
		tv.mu.Lock()
		if tv.owners == nil {
			tv.owners = map[string]ownerRes{}
		}
		tv.owners[name] = ownerRes{scope: scope, found: true}
		tv.mu.Unlock()
		if scope == tv.scope {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}

// inScopeHost reports whether host names an instance record in scope,
// reading the record under the request's judge. found is false for no
// record and for a record out of scope alike, which is what makes the
// door's two answers the same bytes.
func (tv *teamView) inScopeHost(ctx context.Context, s *Server, host string) (*provision.Record, bool, error) {
	if !provision.ValidHostShape(host) {
		return nil, false, nil
	}
	rec, _, err := s.readRecord(ctx, tv.acct.Sqid, tv.app, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	ok, err := tv.ownsRecord(ctx, s, *rec)
	if err != nil || !ok {
		return nil, false, err
	}
	return rec, true, nil
}

// inScopeClaim reports whether host names a hostname claim in scope: this
// account's and app's, with a non-empty Route that is an instance in
// scope. A claim with Route == "" (a first-route or static claim) is out of
// scope by definition (§3), so the alias door can never retire a record.
// A regional claim (#447, spec §6.4) is out of scope too, whichever of its
// bound hosts is in scope: it serves the app in every region at once.
func (tv *teamView) inScopeClaim(ctx context.Context, s *Server, host string) (*domains.Claim, bool, error) {
	c, _, ok, err := tv.inScopeClaimAt(ctx, s, host)
	return c, ok, err
}

// inScopeClaimAt is inScopeClaim with the ETag of the revision it judged,
// so a writer can act on exactly that revision (the team detach deletes
// only it, #447).
func (tv *teamView) inScopeClaimAt(ctx context.Context, s *Server, host string) (*domains.Claim, string, bool, error) {
	c, etag, err := domains.GetClaimETag(ctx, s.cfg.Releases, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	ok, err := tv.claimInScope(ctx, s, c)
	if err != nil || !ok {
		return nil, "", false, err
	}
	return c, etag, true, nil
}

// claimInScope is inScopeClaim's rule applied to a claim already read. The
// scope step judges the claim it reads before the handler runs; a handler
// that reads the claim again judges what it read here before answering
// with it, so the revision a team sees is the revision that was authorized
// (#447: a claim can turn regional in between).
func (tv *teamView) claimInScope(ctx context.Context, s *Server, c *domains.Claim) (bool, error) {
	if c == nil || c.Account != tv.acct.Sqid || c.App != tv.app || c.Route == "" || c.Instances || c.Regional() {
		return false, nil
	}
	_, ok, err := tv.inScopeHost(ctx, s, c.Route)
	if err != nil || !ok {
		return false, err
	}
	return true, nil
}

// teamInScope is THE deciding function (§4): for a team principal at a
// scoped door it resolves the credential's binding the way apiAccountApp
// does (the same 404 for an account or app that is not the credential's),
// then reads the target the request names and refuses, with the bytes an
// unknown target gets, anything the scope does not own. ok is false when
// it has answered. The view it returns is what the handler filters through.
//
// A read the console cannot make is answered 502 ("could not read"), never
// as either in or out of scope; a console with no bucket answers the
// instance family's 503 before any read.
func (s *Server) teamInScope(w http.ResponseWriter, r *http.Request, p Principal, target scopeTarget) (*teamView, bool) {
	acct, ok := s.serviceBinding(r.Context(), p)
	if !ok || r.PathValue("account") != acct.Sqid || p.App == "" || p.App != r.PathValue("app") {
		http.NotFound(w, r)
		return nil, false
	}
	if found, err := s.store.HasAppIn(acct.ID, p.App); err != nil || !found {
		if err != nil {
			log.Printf("console: team scope has-app %s/%s: %v", acct.Sqid, p.App, err)
		}
		http.NotFound(w, r)
		return nil, false
	}
	tv := &teamView{scope: p.Scope, acct: acct, app: p.App}
	if target == scopeList {
		return tv, true
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable, mainGateCopy().noBucket)
		return nil, false
	}
	ctx := r.Context()
	unavailable := func(what string, err error) (*teamView, bool) {
		log.Printf("console: team scope %s/%s (%s): %s: %v", acct.Sqid, p.App, p.Scope, what, err)
		jsonError(w, http.StatusBadGateway, "could not read the "+what+" — try again")
		return nil, false
	}
	switch target {
	case scopeHost:
		_, ok, err := tv.inScopeHost(ctx, s, r.PathValue("host"))
		if err != nil {
			return unavailable("instance", err)
		}
		if !ok {
			http.NotFound(w, r)
			return nil, false
		}
	case scopeEnvironmentQuery:
		env := strings.TrimSpace(r.URL.Query().Get("environment"))
		owned, err := tv.ownsEnvironment(ctx, s, env)
		if err != nil {
			return unavailable("config", err)
		}
		if !owned {
			http.NotFound(w, r)
			return nil, false
		}
	case scopeEnvironmentBody:
		var body struct {
			Environment string `json:"environment"`
		}
		if !s.teamPeekBody(w, r, &body) {
			return nil, false
		}
		env := strings.TrimSpace(body.Environment)
		if env == "" || !appconfig.ValidEnvironmentName(env) {
			http.NotFound(w, r)
			return nil, false
		}
		res := tv.owner(ctx, s, env)
		if res.err != nil {
			return unavailable("config", res.err)
		}
		// A bundle that exists must be the scope's; one that does not is
		// the handler's to create under the capture rules (§3).
		if res.found && res.scope != tv.scope {
			http.NotFound(w, r)
			return nil, false
		}
	case scopeCreateBody:
		var body struct {
			Environment string `json:"environment"`
		}
		if !s.teamPeekBody(w, r, &body) {
			return nil, false
		}
		owned, err := tv.ownsEnvironment(ctx, s, strings.TrimSpace(body.Environment))
		if err != nil {
			return unavailable("config", err)
		}
		if !owned {
			http.NotFound(w, r)
			return nil, false
		}
	case scopeRestartBody:
		var body struct {
			Host        string `json:"host"`
			Environment string `json:"environment"`
		}
		if !s.teamPeekBody(w, r, &body) {
			return nil, false
		}
		host, env := strings.TrimSpace(body.Host), strings.TrimSpace(body.Environment)
		switch {
		case host != "":
			_, ok, err := tv.inScopeHost(ctx, s, host)
			if err != nil {
				return unavailable("instance", err)
			}
			if !ok {
				http.NotFound(w, r)
				return nil, false
			}
		case env != "":
			owned, err := tv.ownsEnvironment(ctx, s, env)
			if err != nil {
				return unavailable("config", err)
			}
			if !owned {
				http.NotFound(w, r)
				return nil, false
			}
		default:
			// The whole app, dry run or not, is never in scope.
			http.NotFound(w, r)
			return nil, false
		}
	case scopeDomainBody:
		var body struct {
			Route string `json:"route"`
		}
		if !s.teamPeekBody(w, r, &body) {
			return nil, false
		}
		// An omitted route would default to the app's single record,
		// whatever its environment: a team names its route.
		_, ok, err := tv.inScopeHost(ctx, s, strings.ToLower(strings.TrimSpace(body.Route)))
		if err != nil {
			return unavailable("instance", err)
		}
		if !ok {
			http.NotFound(w, r)
			return nil, false
		}
	case scopeDomainHost:
		host, ok := domains.NormalizeAliasHost(r.PathValue("host"))
		if !ok {
			jsonError(w, http.StatusNotFound, "no such hostname")
			return nil, false
		}
		_, ok, err := tv.inScopeClaim(ctx, s, host)
		if err != nil {
			return unavailable("hostname", err)
		}
		if !ok {
			// The per-host door's own words for a hostname this app does
			// not hold, so an out-of-scope claim and an unknown one read
			// alike.
			jsonError(w, http.StatusNotFound, "no such hostname")
			return nil, false
		}
	default:
		http.NotFound(w, r)
		return nil, false
	}
	return tv, true
}

// teamPeekBody decodes the fields the scope step needs from a JSON body and
// hands the whole body back to the handler unread, so the handler's own
// decoding, limits and refusals run exactly as for every other caller. A
// body the scope step cannot decode is left to the handler, which refuses
// it in its own words; the scope step refuses nothing on shape.
func (s *Server) teamPeekBody(w http.ResponseWriter, r *http.Request, into any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, teamScopeBodyMax))
	r.Body.Close()
	if err != nil {
		jsonError(w, http.StatusBadRequest, "could not read the request body")
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	_ = json.Unmarshal(raw, into)
	return true
}

// teamRefuse is a scoped handler's own refusal of a request shape a team
// may not send (a field, a kind, a verb option): 400, in words that name
// the rule and nothing about what exists.
func teamRefuse(w http.ResponseWriter, msg string) {
	jsonError(w, http.StatusBadRequest, "a team credential "+msg)
}
