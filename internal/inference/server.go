package inference

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// Retry-After on the server's own 503s ("Readiness"): a gateway that is
// starting or whose authority is stale will be a while; a draining one is
// about to be replaced.
const (
	retryNotReady = 60 * time.Second
	retryDraining = 5 * time.Second
	retryStale    = 60 * time.Second
)

// Server is the gateway. Handler serves both planes.
type Server struct {
	cfg     Config // limits filled in; Logf and Now are in logf and clock
	auth    Authority
	ledger  ledger
	vendors map[string]vendor.Vendor
	clock   clock
	hooks   *hooks // test pause points; nil in production
	logf    func(format string, args ...any)

	reg       registry
	recoverMu sync.Mutex // held through recoverOnce, so recovery runs once at a time
	slots     *slots     // account in-flight slots

	// restorePending is the store's restore flag as the last recovery
	// attempt read it, true when that read failed (F8). RestorePending
	// reports it without I/O; ConfirmRestore clears it.
	restorePending atomic.Bool

	gatesMu sync.Mutex
	gates   map[string]*gate // grant id -> its gate; gatesMu is a leaf lock
	mints   mintLimiter

	curMu    sync.Mutex
	currency map[string]string // account -> inference currency; only set ones (immutable once set, §8.1)

	// life is the server's lifetime: pumps settle under it and the vendor
	// requests and queue retries derive from it, never from a client's
	// request. Drain (Task 13) calls stopLife on return.
	life     context.Context
	stopLife context.CancelFunc
	bg       sync.WaitGroup // pumps and queue retries in progress

	pumpsMu      sync.Mutex
	pumps        map[string]*pumpEntry // request id -> its upstream, from the hold's commit to the settlement's
	pumpsChanged chan struct{}         // closed and replaced, under pumpsMu, whenever an entry or an admission goes: Drain's wait
	// admitting is every registered request whose admission has not yet
	// published a hold into pumps or given up, by request id: Drain waits
	// for them as for pumps (D3), and GET counts the holding ones as
	// settling. decided is set, once, by Drain's decision: from then no
	// entry joins pumps (D2).
	admitting map[string]*admission
	decided   bool
	queue     settleQueue // settlements that failed to commit, retried until one does
}

// ledger is the store methods the server calls: *store.Store in
// production, wrapped by the tests' faultLedger. Later tasks add the
// methods they call.
type ledger interface {
	Currency(ctx context.Context, account string) (string, bool, error)
	RestorePending(ctx context.Context) (bool, error)
	LiveGrants(ctx context.Context, now time.Time) ([]store.GrantState, error)
	CreateGrant(ctx context.Context, g store.Grant, first store.Token, maxOpen int) error
	AddToken(ctx context.Context, t store.Token, retireHash string) error
	RevokeGrant(ctx context.Context, id string, at time.Time) (time.Time, error)
	Grant(ctx context.Context, id string) (store.GrantState, store.OpenHolds, bool, error)
	OpenHold(ctx context.Context, h store.Hold) error
	MarkFirstByte(ctx context.Context, requestID string, at time.Time) error
	Settle(ctx context.Context, o store.Outcome) (store.Settlement, bool, error)
	RequestState(ctx context.Context, requestID string) (held, settled bool, err error)
	OpenHolds(ctx context.Context) ([]store.OpenHoldRow, error)
	ExpiredHolds(ctx context.Context, now time.Time) ([]store.OpenHoldRow, error)
	SweepGrants(ctx context.Context, now time.Time) (store.SweepCounts, error)
	ConfirmRestore(ctx context.Context) error
	Usage(ctx context.Context, q store.UsageQuery) ([]store.UsageRow, error)
}

// clock is the server's time: every deadline and timer goes through it
// (F10), so tests run on a fake one.
type clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) stopper
}

// stopper is a timer AfterFunc started.
type stopper interface{ Stop() bool }

type realClock struct{ now func() time.Time }

func (c realClock) Now() time.Time                            { return c.now() }
func (realClock) AfterFunc(d time.Duration, f func()) stopper { return time.AfterFunc(d, f) }

// hooks are pause points the race tests block on. Each is nil unless a
// test sets it.
type hooks struct {
	// Readiness ("Readiness"). beforeRecoverLock runs in recoverOnce
	// before it takes recoverMu; duringRecover in recovering, before
	// recovery's steps, so once per pass that runs them;
	// afterConfirmCommit in ConfirmRestore, after the store's confirm and
	// before recoverOnce.
	beforeRecoverLock  func()
	duringRecover      func()
	afterConfirmCommit func()

	// afterDrainWait runs in Drain once its wait for the pumps is over,
	// before it selects exit for what is left.
	afterDrainWait func()
	// afterTick runs in RunSweeper after each tick, its bound stopped.
	afterTick func()

	// The request lifecycle's pause points ("The request lifecycle").
	afterAuth       func() // the credential authenticated, before the handler
	beforeRegister  func() // register called, before any mutex
	afterRevalidate func() // inside register, under g.mu (a token) and reg.mu, checks passed
	beforeOpenHold  func() // after the cutCh check, before ledger.OpenHold
	afterOpenHold   func() // OpenHold committed, before the hold joins s.pumps
	beforeSend      func() // the pump, before its cut check and the dial
	afterFirstByte  func() // the pump, MarkFirstByte committed, before any byte is relayed
	beforeSettle    func() // settle, before ledger.Settle
	afterSettle     func() // settle, after the commit and its releases

	// beforeCutWhereLock runs in CutWhere before it takes reg.mu (F16).
	beforeCutWhereLock func()

	// afterGrantRead runs in grant GET once it has read what it answers
	// from, before it builds the answer.
	afterGrantRead func()

	// Revocation and renewal.
	beforeRevokeClose func() // revoke past authentication, about to take g.mu
	afterRevokeClose  func() // the gate set closing and g.mu released, before the commit
	afterRevokeCommit func() // the commit returned, before the cuts
	beforeRenewCommit func() // under g.mu, before AddToken

	// noDeadlineTimer leaves the relay's deadline timer unarmed, so the
	// writer alone enforces the flight's deadline (Review Focus 2).
	noDeadlineTimer bool
}

// pause runs the hook pick selects, if a test set one.
func (s *Server) pause(pick func(*hooks) func()) {
	if s.hooks == nil {
		return
	}
	if f := pick(s.hooks); f != nil {
		f()
	}
}

// NewServer checks cfg and builds a server in the starting state: it
// answers 503 until Recover has run.
func NewServer(cfg Config) (*Server, error) {
	if cfg.Authority == nil {
		return nil, errors.New("inference: Config.Authority is required")
	}
	if a, ok := cfg.Authority.(*StaticAuthority); ok && a == nil {
		return nil, errors.New("inference: Config.Authority is a nil *StaticAuthority")
	}
	if cfg.Store == nil {
		return nil, errors.New("inference: Config.Store is required")
	}
	if err := fillLimits(&cfg); err != nil {
		return nil, err
	}
	logf := cfg.Logf
	if logf == nil {
		logf = log.Printf
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	cfg.Vendors = maps.Clone(cfg.Vendors)
	life, stopLife := context.WithCancel(context.Background())
	s := &Server{
		cfg:      cfg,
		auth:     cfg.Authority,
		ledger:   cfg.Store,
		vendors:  cfg.Vendors,
		clock:    realClock{now: now},
		logf:     logf,
		currency: map[string]string{},
		slots:    newSlots(),
		gates:    map[string]*gate{},
		life:     life,
		stopLife: stopLife,
		pumps:    map[string]*pumpEntry{},
		queue:    settleQueue{pending: map[string]*queued{}, retrying: map[string]int{}, won: map[string]bool{}},

		pumpsChanged: make(chan struct{}),
		admitting:    map[string]*admission{},
	}
	s.reg.state = starting
	s.reg.flights = map[*flight]struct{}{}
	s.logMissingVendors()
	return s, nil
}

// fillLimits sets each zero limit to the spec's value and refuses a
// negative one.
func fillLimits(cfg *Config) error {
	return errors.Join(
		limit("AccountInflight", &cfg.AccountInflight, DefaultAccountInflight),
		limit("MintsPerSecond", &cfg.MintsPerSecond, DefaultMintsPerSecond),
		limit("OpenGrantsPerApp", &cfg.OpenGrantsPerApp, DefaultOpenGrantsPerApp),
		limit("FirstByte", &cfg.FirstByte, DefaultFirstByte),
		limit("IdleGap", &cfg.IdleGap, DefaultIdleGap),
		limit("MaxStream", &cfg.MaxStream, DefaultMaxStream),
		limit("HoldTTL", &cfg.HoldTTL, DefaultHoldTTL),
		limit("MaxBody", &cfg.MaxBody, DefaultMaxBody),
	)
}

func limit[T ~int | ~int64](name string, v *T, def T) error {
	switch {
	case *v < 0:
		return fmt.Errorf("inference: Config.%s is negative", name)
	case *v == 0:
		*v = def
	}
	return nil
}

// logMissingVendors logs each alias whose vendor is not configured. Such an
// alias is not refused here: the authority may change, so admission answers
// 503 when one is used.
func (s *Server) logMissingVendors() {
	for _, name := range s.auth.AliasNames() {
		al, ok := s.auth.Alias(name)
		if ok && s.vendors[al.Vendor] == nil {
			s.logf("inference: alias %s names vendor %s, which is not configured; it answers 503", name, al.Vendor)
		}
	}
}

// Handler serves the model plane and the /carlos/v1/ management plane.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serveHTTP) }

// route is one served method and path. Routing is an exact match on both,
// never http.ServeMux, which answers 301 to clean a path: no path on this
// host answers 3xx (§3).
type route int

const (
	routeNone route = iota
	routeCompletions
	routeModels
	routeMint
	routeGrantGet
	routeGrantDelete
	routeRenew
	routeUsage
)

// modelPlane reports whether a task token may be presented on rt.
func (rt route) modelPlane() bool { return rt == routeCompletions || rt == routeModels }

// grantRead is grant GET and DELETE, which still work while Serving errors
// (reading 9): revocation only makes things safer.
func (rt route) grantRead() bool { return rt == routeGrantGet || rt == routeGrantDelete }

const grantsPrefix = "/carlos/v1/grants/"

// match finds r's route and, for the grant paths, the grant id. A path
// with any percent-escape is no route: none of ours needs one, and an
// escaped path would let a request reach a path class a proxy's plain
// string match did not see.
func match(r *http.Request) (route, string) {
	if r.URL.RawPath != "" {
		return routeNone, ""
	}
	m, p := r.Method, r.URL.Path
	switch p {
	case "/v1/chat/completions":
		return only(m == http.MethodPost, routeCompletions), ""
	case "/v1/models":
		return only(m == http.MethodGet, routeModels), ""
	case "/carlos/v1/grants":
		return only(m == http.MethodPost, routeMint), ""
	case "/carlos/v1/usage":
		return only(m == http.MethodGet, routeUsage), ""
	}
	rest, ok := strings.CutPrefix(p, grantsPrefix)
	if !ok {
		return routeNone, ""
	}
	id, tail, slash := strings.Cut(rest, "/")
	if !isGrantID(id) {
		return routeNone, ""
	}
	switch {
	case !slash && m == http.MethodGet:
		return routeGrantGet, id
	case !slash && m == http.MethodDelete:
		return routeGrantDelete, id
	case slash && tail == "tokens" && m == http.MethodPost:
		return routeRenew, id
	}
	return routeNone, ""
}

func only(ok bool, rt route) route {
	if ok {
		return rt
	}
	return routeNone
}

// isGrantID is creds' grant id shape: 16 lower-case hex.
func isGrantID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// taskTokenPrefix marks a task token, refused off the model plane before
// any lookup.
const taskTokenPrefix = "cit1."

// caller is who a credential authenticated as. For an app key it keeps
// the generation and the stored hash; for a task token, the grant's gate
// and the token's hash. Never a secret (F22).
type caller struct {
	parent              Parent
	generation, hashHex string
	gate                *gate
	tokenHash           string
}

// serveHTTP is the one entry point. The order is the security contract:
// readiness, then the authority, then the bearer, then a task token off
// the model plane, then the path, then the app key, then the handler.
// Besides Authorization, only Content-Type and Accept are ever read.
func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	rt, id := match(r)
	if e := s.notReadyFor(rt); e != nil {
		wire.WriteError(w, *e)
		return
	}
	if !rt.grantRead() {
		if err := s.auth.Serving(); err != nil {
			e := wire.MsgAuthorityStale.Err("")
			e.RetryAfter = retryStale
			wire.WriteError(w, e)
			return
		}
	}
	tok, e := bearer(r)
	if e != nil {
		wire.WriteError(w, *e)
		return
	}
	if strings.HasPrefix(tok, taskTokenPrefix) && !rt.modelPlane() {
		wire.WriteError(w, wire.MsgPermissionTaskToken.Err(""))
		return
	}
	if rt == routeNone {
		wire.WriteError(w, wire.MsgNotFoundPath.Err(""))
		return
	}
	c, e := s.authenticate(tok)
	if e != nil {
		wire.WriteError(w, *e)
		return
	}
	s.pause(func(h *hooks) func() { return h.afterAuth })
	switch rt {
	case routeCompletions:
		s.serveCompletions(w, r, c)
	case routeModels:
		s.serveModels(w, r, c)
	case routeMint:
		s.serveMint(w, r, c)
	case routeRenew:
		s.serveRenew(w, r, c, id)
	case routeGrantGet:
		s.serveGrant(w, r, c, id)
	case routeGrantDelete:
		s.serveRevoke(w, r, c, id)
	case routeUsage:
		s.serveUsage(w, r, c)
	}
}

// notReadyFor is the readiness refusal for rt, or nil in ready
// ("Readiness"). While draining, grant GET and DELETE are still served
// (D5): revocation only makes things safer, and a roll must not stop an
// app cutting a sandbox's stream. In starting and recovering they are
// refused too, since the gates are not loaded yet.
func (s *Server) notReadyFor(rt route) *wire.Error {
	s.reg.mu.Lock()
	defer s.reg.mu.Unlock()
	if s.reg.state == draining && rt.grantRead() {
		return nil
	}
	return s.notReadyLocked()
}

// notReadyLocked is the readiness refusal under reg.mu, or nil in ready.
func (s *Server) notReadyLocked() *wire.Error {
	var e wire.Error
	switch s.reg.state {
	case ready:
		return nil
	case draining:
		e = drainingRefusal()
	default: // starting, recovering
		e = wire.MsgNotReady.Err("")
		e.RetryAfter = retryNotReady
	}
	return &e
}

// drainingRefusal is a draining server's 503, Retry-After 5.
func drainingRefusal() wire.Error {
	e := wire.MsgNotReady.Err("")
	e.RetryAfter = retryDraining
	return e
}

// bearer reads the one Authorization header's bearer credential. No
// header, or a scheme other than Bearer, or no credential after it, is
// invalid_api_key.missing; two headers are an unusable credential.
func bearer(r *http.Request) (string, *wire.Error) {
	vals := r.Header.Values("Authorization")
	if len(vals) > 1 {
		e := wire.MsgKeyInvalid.Err("")
		return "", &e
	}
	if len(vals) == 0 {
		e := wire.MsgKeyMissing.Err("")
		return "", &e
	}
	scheme, tok, _ := strings.Cut(vals[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || tok == "" {
		e := wire.MsgKeyMissing.Err("")
		return "", &e
	}
	return tok, nil
}

// authenticate checks the bearer against the authority. Every failure is
// the same 401, so a caller learns nothing about which check failed.
func (s *Server) authenticate(tok string) (caller, *wire.Error) {
	invalid := wire.MsgKeyInvalid.Err("")
	if strings.HasPrefix(tok, taskTokenPrefix) {
		// Only the model plane reaches here with a task token.
		tt, err := creds.ParseTaskToken(tok)
		if err != nil {
			return caller{}, &invalid
		}
		g, hash, e := s.tokenAuth(tt)
		if e != nil {
			return caller{}, e
		}
		return caller{parent: g.parent(), gate: g, tokenHash: hash}, nil
	}
	k, err := creds.ParseAppKey(tok)
	if err != nil {
		return caller{}, &invalid
	}
	c, ok := s.auth.AppCredential(k.Account, k.App, k.Generation)
	if !ok || c.Parent.Account != k.Account || c.Parent.App != k.App || c.Generation != k.Generation {
		return caller{}, &invalid
	}
	if !creds.Equal(c.HashHex, k.Secret) {
		return caller{}, &invalid
	}
	if !s.auth.ParentLive(c.Parent) {
		return caller{}, &invalid
	}
	return caller{parent: c.Parent, generation: c.Generation, hashHex: c.HashHex}, nil
}

// model is one /v1/models entry, OpenAI's shape.
type model struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

type modelList struct {
	Object string  `json:"object"`
	Data   []model `json:"data"`
}

// serveModels lists the aliases priced in the caller's account currency
// (§2.2), sorted. An account with no currency sees none (reading 12).
func (s *Server) serveModels(w http.ResponseWriter, r *http.Request, c caller) {
	cur, ok, err := s.accountCurrency(r.Context(), c.parent.Account)
	if err != nil {
		s.logf("inference: models: account %s: currency: %v", c.parent.Account, err)
		wire.WriteError(w, wire.MsgRetry.Err(""))
		return
	}
	data := []model{}
	if ok {
		names := slices.Sorted(slices.Values(s.auth.AliasNames()))
		for _, name := range slices.Compact(names) {
			if _, ok := s.auth.Alias(name); !ok {
				continue
			}
			if _, ok := s.auth.SellPrice(name, cur); !ok {
				continue
			}
			data = append(data, model{ID: name, Object: "model", OwnedBy: "carlos"})
		}
	}
	writeJSON(w, http.StatusOK, modelList{Object: "list", Data: data})
}

// accountCurrency is account's inference currency. A set currency never
// changes (§8.1), so it is cached; an unset one is read again each time.
func (s *Server) accountCurrency(ctx context.Context, account string) (string, bool, error) {
	s.curMu.Lock()
	cur, ok := s.currency[account]
	s.curMu.Unlock()
	if ok {
		return cur, true, nil
	}
	cur, ok, err := s.ledger.Currency(ctx, account)
	if err != nil || !ok {
		return "", false, err
	}
	s.curMu.Lock()
	s.currency[account] = cur
	s.curMu.Unlock()
	return cur, true, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		wire.WriteError(w, wire.MsgRetry.Err(""))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
