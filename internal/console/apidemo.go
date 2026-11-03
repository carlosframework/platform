package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// DRAFT pending copy review. Keep this surface's human-facing text here.
var demoCopy = map[string]string{
	"DEMO-CONFIG":       "Demo settings are incomplete or inconsistent. Check the holding account, fleet and domain.",
	"DEMO-CREATE-LIMIT": "The daily demo creation limit has been reached. Try again after 24 hours.",
	"DEMO-LIVE-LIMIT":   "All demo places are in use. Existing demos are kept. Try again later.",
	"DEMO-TOKEN":        "This demo credential is invalid or no longer available.",
	"DEMO-UPDATE":       "A build is already active or this demo has used its update limit. Updates do not extend expiry.",
	"DEMO-BUILD":        "Demo builds are unavailable. Try again later.",
	"DEMO-SOURCE":       "Send a gzip tarball no larger than 5,000,000 bytes within 30 seconds.",
	"DEMO-CLAIM-LATER":  "Claiming is not available yet.",
	"DEMO-STATUS-LIMIT": "Status requests are too frequent. Try again in two seconds.",
	"DEMO-NOT-FOUND":    "This demo job is not available.",
}

// DemoConfigError is shared with console startup so operator copy stays here.
func DemoConfigError() error { return errors.New("DEMO-CONFIG: " + demoCopy["DEMO-CONFIG"]) }

func demoOverlap(a, b string) bool {
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a))
}
func validateDemoConfig(cfg Config, st *Store) error {
	if !cfg.Demo.Enabled {
		return nil
	}
	if cfg.Demo.Validate() != nil || cfg.HostClaim || st.claimGated() || cfg.Releases == nil || cfg.Registry == "" {
		return DemoConfigError()
	}
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Hostname() == "" || (origin.Scheme != "https" && origin.Scheme != "http") || demoOverlap(cfg.Demo.Domain, strings.ToLower(origin.Hostname())) || demoOverlap(cfg.Demo.Domain, strings.ToLower(cfg.AppsDomain)) {
		return DemoConfigError()
	}
	acct, err := st.AccountBySqid(cfg.Demo.Account)
	if err != nil || acct == nil || acct.ID == OpsAccountID {
		return DemoConfigError()
	}
	var n int
	for _, query := range []string{
		`SELECT count(*) FROM memberships WHERE account_id=?`,
		`SELECT count(*) FROM cli_tokens WHERE account_id=? AND revoked_at=0`,
		`SELECT count(*) FROM apps WHERE account_id=? AND demo_id=''`,
	} {
		if err = st.db.QueryRow(query, acct.ID).Scan(&n); err != nil || n != 0 {
			return DemoConfigError()
		}
	}
	reg, err := openRegistry(cfg.Registry)
	if err != nil {
		return DemoConfigError()
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return DemoConfigError()
	}
	found := false
	for _, f := range fleets {
		if f.Account == acct.Sqid {
			if f.Name != cfg.Demo.Fleet {
				return DemoConfigError()
			}
			found = true
		}
	}
	if !found {
		return DemoConfigError()
	}
	routes, err := reg.List()
	if err != nil {
		return DemoConfigError()
	}
	for _, rt := range routes {
		if rt.Region == "fleet/"+cfg.Demo.Fleet || release.RouteAccount(rt) == acct.Sqid {
			life, err := st.AppLife(acct.ID, rt.App)
			if err != nil || life == nil || life.DemoID == "" || release.RouteAccount(rt) != acct.Sqid {
				return DemoConfigError()
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Check keys rather than the forgiving ListClaims fold: an unreadable claim
	// must still reserve its domain, including a parent or child of the demo zone.
	keys, err := cfg.Releases.List(ctx, domains.ClaimsPrefix)
	if err != nil {
		return DemoConfigError()
	}
	for _, key := range keys {
		host := strings.TrimSuffix(strings.TrimPrefix(key, domains.ClaimsPrefix), ".json")
		if !demo.ValidDomain(host) || demoOverlap(cfg.Demo.Domain, host) {
			return DemoConfigError()
		}
	}
	// An empty holding account must not adopt orphaned release/instance objects.
	keys, err = cfg.Releases.List(ctx, "apps/"+acct.Sqid+"/")
	if err != nil {
		return DemoConfigError()
	}
	for _, key := range keys {
		rest := strings.TrimPrefix(key, "apps/"+acct.Sqid+"/")
		app, _, ok := strings.Cut(rest, "/")
		if !ok {
			return DemoConfigError()
		}
		life, err := st.AppLife(acct.ID, app)
		if err != nil || life == nil || life.DemoID == "" {
			return DemoConfigError()
		}
	}
	return validateDemoBuildReadinessPending(cfg)
}

// Task 5 replaces this hook with capability, worker, bundle and policy-writer
// readiness checks. Until then publish always refuses before reservation.
func validateDemoBuildReadinessPending(Config) error { return nil }

func (s *Server) registerDemoRoutes() {
	if !s.cfg.Demo.Enabled {
		return
	}
	s.registerRoute("POST /api/demo/apps", s.handleDemoPublish)
	s.registerRoute("GET /api/demo/jobs/{jobID}", s.handleDemoStatus)
	s.registerRoute("GET /demo/claim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		jsonError(w, http.StatusServiceUnavailable, demoCopy["DEMO-CLAIM-LATER"])
	})
}
func demoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDemoCreateLimit):
		w.Header().Set("Retry-After", "86400")
		jsonError(w, 429, demoCopy["DEMO-CREATE-LIMIT"])
	case errors.Is(err, ErrDemoLiveLimit):
		w.Header().Set("Retry-After", "2")
		jsonError(w, 429, demoCopy["DEMO-LIVE-LIMIT"])
	case errors.Is(err, ErrDemoToken):
		jsonError(w, 401, demoCopy["DEMO-TOKEN"])
	case errors.Is(err, ErrDemoBusy):
		jsonError(w, 409, demoCopy["DEMO-UPDATE"])
	case errors.Is(err, ErrDemoUpdateLimit):
		jsonError(w, 429, demoCopy["DEMO-UPDATE"])
	default:
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
	}
}

func (s *Server) handleDemoPublish(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.cfg.Demo.Enabled {
		http.NotFound(w, r)
		return
	}
	// Rejected uploads do not need a reusable connection. Keep the deadline
	// through Body.Close too, since net/http may drain unread request bytes.
	w.Header().Set("Connection", "close")
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		demoError(w, err)
		return
	}
	var err error
	// Presence, not validity, selects update. Duplicate or empty credentials
	// cannot fall through to anonymous create.
	if auth, present := r.Header["Authorization"]; present {
		if len(auth) != 1 {
			demoError(w, ErrDemoToken)
			return
		}
		parts := strings.Fields(auth[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			demoError(w, ErrDemoToken)
			return
		}
		row, lookupErr := s.store.LookupDemoToken(r.Context(), parts[1])
		if lookupErr != nil {
			demoError(w, lookupErr)
			return
		}
		err = s.withDemoLocked(r.Context(), row.ID, func(row DemoRow, _ AppLife) error { return s.store.SpendDemoUpdate(r.Context(), row.ID, time.Now()) })
	} else {
		err = s.store.SpendDemoCreate(r.Context(), s.clientIP(r), time.Now(), s.cfg.Demo)
	}
	if err != nil {
		demoError(w, err)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/gzip" {
		jsonError(w, 415, demoCopy["DEMO-SOURCE"])
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, demo.SourceMaxBytes)
	defer r.Body.Close()
	if r.ContentLength > demo.SourceMaxBytes {
		jsonError(w, 413, demoCopy["DEMO-SOURCE"])
		return
	}
	// Task 2 will validate a bounded spool. Task 1 retains no archive and never
	// creates a job, but still consumes the bounded request as controller R2 asks.
	hash := sha256.New()
	if _, err = io.Copy(hash, r.Body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, 413, demoCopy["DEMO-SOURCE"])
		} else {
			jsonError(w, 400, demoCopy["DEMO-SOURCE"])
		}
		return
	}
	jsonError(w, 503, demoCopy["DEMO-BUILD"])
}

type demoStatusEntry struct {
	at    time.Time
	count int
}
type demoStatusLimiter struct {
	mu      sync.Mutex
	entries map[string]demoStatusEntry
}

func (l *demoStatusLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]demoStatusEntry)
	}
	for key, e := range l.entries {
		if !now.Before(e.at.Add(time.Minute)) {
			delete(l.entries, key)
		}
	}
	e, ok := l.entries[ip]
	if !ok {
		if len(l.entries) >= 8192 {
			return false
		}
		e.at = now
	}
	if e.count >= 60 {
		return false
	}
	e.count++
	l.entries[ip] = e
	return true
}
func (s *Server) handleDemoStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "2")
	if !s.cfg.Demo.Enabled {
		http.NotFound(w, r)
		return
	}
	ip, err := demo.CanonicalIP(s.clientIP(r))
	if err != nil {
		jsonError(w, 400, demoCopy["DEMO-NOT-FOUND"])
		return
	}
	if !s.demoStatus.allow(ip, time.Now()) {
		jsonError(w, 429, demoCopy["DEMO-STATUS-LIMIT"])
		return
	}
	// Task 5 supplies the DB job read and state mapping. There are no jobs yet;
	// an unknown ID must never disclose app rows, credentials or bucket state.
	jsonError(w, 404, demoCopy["DEMO-NOT-FOUND"])
}

// checkDemoFreshName shares the ordinary claim's prefix occupancy check and
// also refuses a pre-existing row, route or apex hold. It never adopts a name.
func (s *Server) checkDemoFreshName(ctx context.Context, acct *Account, name string) error {
	if !strings.HasPrefix(name, demo.AppPrefix) || !demo.ValidPublicName(strings.TrimPrefix(name, demo.AppPrefix)) {
		return demo.ErrConfig
	}
	has, err := s.store.HasAppIn(acct.ID, name)
	if err != nil {
		return err
	}
	if has {
		return ErrDemoNameTaken
	}
	wired, err := s.accountAppHasRoutes(acct.Sqid, name)
	if err != nil {
		return err
	}
	if wired {
		return ErrDemoNameTaken
	}
	hold, err := s.apexHolder(ctx, acct, name)
	if err != nil {
		return err
	}
	if hold != nil {
		return ErrDemoNameTaken
	}
	// Refuse stale policy instead of adopting or clearing another lifetime's
	// authority. A collision retry can choose another random name.
	present, err := s.appPolicyPresent(ctx, acct, name)
	if err != nil {
		return err
	}
	if present {
		return ErrDemoNameTaken
	}
	outcome, _ := s.claimNamePrefixes(ctx, acct, name, false)
	if outcome == claimTaken {
		return ErrDemoNameTaken
	}
	if outcome != claimOK {
		return demo.ErrConfig
	}
	return nil
}

// reserveFreshDemo is the internal workflow's bounded collision retry. Task 5
// adds its outbox write inside ReserveDemo before wiring this to the HTTP door.
func (s *Server) reserveFreshDemo(ctx context.Context, in DemoAdmission) (DemoRow, demo.Identity, error) {
	var zero DemoRow
	acct, err := s.store.AccountBySqid(in.Config.Account)
	if err != nil {
		return zero, demo.Identity{}, err
	}
	if acct == nil {
		return zero, demo.Identity{}, demo.ErrConfig
	}
	defer s.lockAccount(acct.Sqid)()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for range demo.NameAttempts {
		id, err := demo.NewIdentity(rand.Reader)
		if err != nil {
			return zero, demo.Identity{}, err
		}
		in.Identity = id
		in.AccountID = acct.ID
		in.AccountSqid = acct.Sqid
		in.Host = id.Name + "." + in.Config.Domain
		in.Fleet = in.Config.Fleet
		var row DemoRow
		func() {
			defer s.lockApp(acct.Sqid, id.App)()
			err = s.checkDemoFreshName(ctx, acct, id.App)
			if err == nil {
				row, err = s.store.ReserveDemo(ctx, in)
			}
		}()
		if errors.Is(err, ErrDemoNameTaken) {
			continue
		}
		return row, id, err
	}
	return zero, demo.Identity{}, ErrDemoNameTaken
}
