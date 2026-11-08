package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

// Initial copy approved by delegation: Luna copy pass, 2026-11-03 (R22).
// DEMO-LIVE-LIMIT uses a read-only pre-check before spending an attempt and
// a five-minute retry; ReserveDemo still enforces the ceiling transactionally.
var demoCopy = map[string]string{
	"DEMO-EXPIRED-CLEANUP": "cleanup failed. its place stays reserved until cleanup succeeds",
	"DEMO-EXPIRED-WAITING": "cleanup is waiting for its box. if the box is offline, cleanup resumes when it reconnects. its place stays reserved",
	"DEMO-EXPIRED-PURGED":  "The expired demo has been permanently removed.",
	"DEMO-EXPIRED":         "This demo has expired and will be removed permanently.",
	"DEMO-POLICY":          "Anonymous demos cannot use this operation. Their restrictions and 24-hour expiry cannot be changed.",
	"DEMO-CONFIG":          "Anonymous demos are not available right now. Try again later.",
	"DEMO-CREATE-LIMIT":    "The daily limit for creating demos has been reached. Try again after 24 hours.",
	"DEMO-LIVE-LIMIT":      "The maximum number of live demos has been reached. Try again later. Existing demos will keep running.",
	"DEMO-TOKEN":           "This demo token is invalid or no longer available.",
	"DEMO-UPDATE":          "This demo is already being updated or has reached its update limit. Updates do not extend its expiry.",
	"DEMO-BUILD":           "Demo builds are unavailable right now. Try again shortly.",
	"DEMO-BUILD-STARTING":  "The demo is starting.",
	"DEMO-BUILD-FINISHING": "The update is finishing. Try again shortly.",
	"DEMO-SUPERSEDED":      "A newer update replaced this job. Follow the newer update's status URL.",
	"DEMO-BUILD-LIVE":      "The demo is live.",
	"DEMO-BUILD-FAILED":    "The demo could not start. Send another update with the same token.",
	"DEMO-ROLLED-BACK":     "The update failed, but the previous version is still running. Send another update with the same token.",
	"DEMO-CHECK-FAILED":    "Could not check this demo. Try again shortly.",
	"DEMO-COMPILE-FAILED":  "The demo build failed. Send another update with the same token.",
	"DEMO-BUILD-TIMEOUT":   "The demo was not ready within 60 seconds. Send another update with the same token.",
	"DEMO-SOURCE":          "Send a gzip tar archive no larger than 5,000,000 bytes within 30 seconds.",
	"DEMO-CLAIM-LATER":     "Claiming is not available in this release.",
	"DEMO-STATUS-LIMIT":    "Status requests are too frequent. Try again in two seconds.",
	"DEMO-NOT-FOUND":       "This demo job is no longer available.",
}

// DemoConfigError is shared with console startup so operator copy stays here.
func DemoConfigError() error { return errors.New("DEMO-CONFIG: " + demoCopy["DEMO-CONFIG"]) }

func demoOverlap(a, b string) bool {
	return a != "" && b != "" && (a == b || strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a))
}

// demoConfigFailure keeps detailed checks in the operator log, never in HTTP
// responses. Static failures also return the shared startup refusal.
func demoConfigFailure(check string, err error) error {
	if err != nil {
		log.Printf("console: DEMO-CONFIG: %s: %v", check, err)
	} else {
		log.Printf("console: DEMO-CONFIG: %s", check)
	}
	return DemoConfigError()
}

func validateDemoConfig(cfg Config, st *Store) error {
	if !cfg.Demo.Enabled {
		return nil
	}
	if err := cfg.Demo.Validate(); err != nil {
		return demoConfigFailure("settings", err)
	}
	if cfg.HostClaim || st.claimGated() {
		return demoConfigFailure("claims mode is incompatible", nil)
	}
	if cfg.Releases == nil {
		return demoConfigFailure("release store is missing", nil)
	}
	if cfg.Registry == "" {
		return demoConfigFailure("registry is missing", nil)
	}
	origin, err := url.Parse(cfg.Origin)
	if err != nil || origin.Hostname() == "" || (origin.Scheme != "https" && origin.Scheme != "http") {
		return demoConfigFailure("console origin", err)
	}
	if demoOverlap(cfg.Demo.Domain, strings.ToLower(origin.Hostname())) {
		return demoConfigFailure("console host overlap", nil)
	}
	if demoOverlap(cfg.Demo.Domain, strings.ToLower(cfg.AppsDomain)) {
		return demoConfigFailure("primary apps zone overlap", nil)
	}
	acct, err := st.AccountBySqid(cfg.Demo.Account)
	if err != nil || acct == nil || acct.ID == OpsAccountID {
		return demoConfigFailure("holding account", err)
	}
	for _, check := range []struct{ name, query string }{
		{"holding account memberships", `SELECT count(*) FROM memberships WHERE account_id=?`},
		{"holding account credentials", `SELECT count(*) FROM cli_tokens WHERE account_id=? AND revoked_at=0`},
		{"holding account ordinary apps", `SELECT count(*) FROM apps WHERE account_id=? AND demo_id=''`},
	} {
		var n int
		if err := st.db.QueryRow(check.query, acct.ID).Scan(&n); err != nil || n != 0 {
			return demoConfigFailure(check.name, err)
		}
	}
	return nil
}

func validateDemoLiveConfig(ctx context.Context, cfg Config, acct *Account) error {
	reg, err := openRegistry(cfg.Registry)
	if err != nil {
		return demoConfigFailure("registry open", err)
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return demoConfigFailure("fleet listing", err)
	}
	found := false
	for _, f := range fleets {
		if f.Account == acct.Sqid {
			if f.Name != cfg.Demo.Fleet {
				return demoConfigFailure("fleet ownership: holding account owns another fleet", nil)
			}
			found = true
		}
	}
	if !found {
		return demoConfigFailure("fleet ownership", nil)
	}
	// Check keys rather than the forgiving ListClaims fold: an unreadable claim
	// must still reserve its domain, including a parent or child of the demo zone.
	keys, err := cfg.Releases.List(ctx, domains.ClaimsPrefix)
	if err != nil {
		return demoConfigFailure("domain claims listing", err)
	}
	for _, key := range keys {
		host := strings.TrimSuffix(strings.TrimPrefix(key, domains.ClaimsPrefix), ".json")
		if parent, ok := domains.ParseInstanceCatchallHost(host); ok {
			host = parent
		}
		if !demo.ValidDomain(host) {
			return demoConfigFailure("domain claims key is invalid", nil)
		}
		if demoOverlap(cfg.Demo.Domain, host) {
			return demoConfigFailure("domain claims overlap", nil)
		}
	}
	return nil
}

func validateDemoAdmissionState(ctx context.Context, cfg Config, st *Store) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	acct, err := st.AccountBySqid(cfg.Demo.Account)
	if err != nil {
		return fmt.Errorf("holding account: %w", err)
	}
	if acct == nil || acct.ID == OpsAccountID {
		return errors.New("holding account is unavailable")
	}
	if cfg.Registry == "" || cfg.Releases == nil {
		return errors.New("admission registry or release store is missing")
	}
	if err := validateDemoLiveConfig(ctx, cfg, acct); err != nil {
		return err
	}
	reg, err := openRegistry(cfg.Registry)
	if err != nil {
		return fmt.Errorf("fleet routes registry: %w", err)
	}
	routes, err := reg.List()
	if err != nil {
		return fmt.Errorf("fleet routes listing: %w", err)
	}
	for _, rt := range routes {
		if rt.Region == "fleet/"+cfg.Demo.Fleet || release.RouteAccount(rt) == acct.Sqid {
			life, err := st.AppLife(acct.ID, rt.App)
			if err != nil {
				return fmt.Errorf("fleet routes lifecycle: %w", err)
			}
			if life == nil || life.DemoID == "" || release.RouteAccount(rt) != acct.Sqid {
				return errors.New("fleet routes include a non-demo or orphan route")
			}
		}
	}
	// An empty holding account must not adopt orphaned release/instance objects.
	keys, err := cfg.Releases.List(ctx, "apps/"+acct.Sqid+"/")
	if err != nil {
		return fmt.Errorf("orphan list failure: %w", err)
	}
	for _, key := range keys {
		rest := strings.TrimPrefix(key, "apps/"+acct.Sqid+"/")
		app, path, ok := strings.Cut(rest, "/")
		if !ok {
			return errors.New("orphan objects: invalid app key")
		}
		life, err := st.AppLife(acct.ID, app)
		if err != nil {
			return fmt.Errorf("orphan objects lifecycle: %w", err)
		}
		if life == nil || life.DemoID == "" {
			if life == nil && demoStrayPath(path) {
				purged, err := st.purgedDemoApp(ctx, cfg.Demo, app)
				if err != nil {
					return err
				}
				if purged {
					continue
				}
			}
			return errors.New("orphan objects lack a demo app")
		}
	}
	return nil
}

const demoAdmissionTTL = 45 * time.Second

type demoAdmissionCache struct {
	mu        sync.Mutex
	expiresAt time.Time
	checked   bool
	err       error
}

func (s *Server) demoAdmissionReady(ctx context.Context) error {
	c := &s.demoAdmission
	// Hold the lock through refresh so concurrent requests share one verdict.
	// Cache failures too; a store outage must not turn retries into more LISTs.
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.checked || !time.Now().Before(c.expiresAt) {
		// The shared verdict must not cache a caller's cancellation or deadline.
		// Validation retains its own ten-second timeout.
		err := validateDemoAdmissionState(context.WithoutCancel(ctx), s.cfg, s.store)
		previous, current := "", ""
		if c.err != nil {
			previous = c.err.Error()
		}
		if err != nil {
			current = err.Error()
		}
		if !c.checked || previous != current {
			if err != nil {
				demoConfigFailure("admission refused", err)
			} else if c.checked {
				log.Printf("console: demo admission ready")
			}
		}
		c.err, c.checked = err, true
		c.expiresAt = time.Now().Add(demoAdmissionTTL)
	}
	if c.err != nil {
		return DemoConfigError()
	}
	return nil
}

func (s *Server) registerDemoRoutes() {
	if !s.cfg.Demo.Enabled && !s.cfg.Demo.BoxMode() {
		return
	}
	s.registerRoute("GET /demo/report", s.handleDemoReport)
	s.registerRoute("POST /demo/report", s.handleDemoReport)
	s.registerRoute("POST /api/box/demo-retirements/ack", s.handleDemoRetirementAck)
	s.registerRoute("POST /api/demo/apps", s.handleDemoPublish)
	s.registerRoute("GET /api/box/demo-builds", s.handleDemoBuildStream)
	s.registerRoute("POST /api/box/demo-builds/{jobID}/pickup", s.handleDemoPickup)
	s.registerRoute("POST /api/box/demo-builds/{jobID}/result", s.handleDemoResult)
	s.registerRoute("GET /api/demo/jobs/{jobID}", s.handleDemoStatus)
	s.registerRoute("POST /api/demo/claims", s.handleDemoClaimStart)
	s.registerRoute("POST /api/demo/claims/verify", s.handleDemoClaimVerify)
	s.registerRoute("POST /api/demo/claims/select", s.handleDemoClaimSelect)
	s.registerRoute("GET /api/demo/claims/status", s.handleDemoClaimStatus)
	s.registerRoute("POST /api/box/demo-claims/{operationID}/pickup", s.handleDemoClaimPickup)
	s.registerRoute("POST /api/box/demo-claims/{operationID}/snapshot", s.handleDemoClaimSnapshot)
	s.registerRoute("POST /api/box/demo-claims/{operationID}/ack", s.handleDemoClaimAck)
	s.registerRoute("GET /demo/claim", s.handleDemoClaimPage)
	s.registerRoute("GET /demo/claim/kept", s.handleDemoClaimKeptPage)
	s.registerRoute("POST /demo/claim/kept", s.handleDemoClaimKept)
	s.registerRoute("GET /demo/claim/status", s.handleDemoClaimBrowserStatus)
	s.registerRoute("POST /demo/claim/intent", s.handleDemoClaimBrowserIntent)
	s.registerRoute("POST /demo/claim/prove", s.handleDemoClaimBrowserProof)
	s.registerRoute("POST /demo/claim/select", s.handleDemoClaimBrowserSelect)
}
func demoTokenRefusal(err error) (reason, message string) {
	switch {
	case errors.Is(err, ErrDemoExpired):
		return "expired", demoClaimExpired
	case errors.Is(err, ErrDemoKept):
		return "kept", demoClaimAlreadyKept
	case errors.Is(err, ErrDemoTakenDown):
		return "taken-down", demoClaimTakenDown
	default:
		return "invalid", demoCopy["DEMO-TOKEN"]
	}
}

func demoTokenError(w http.ResponseWriter, err error) {
	if !errors.Is(err, ErrDemoToken) {
		demoError(w, err)
		return
	}
	reason, message := demoTokenRefusal(err)
	demoClaimReply(w, http.StatusUnauthorized, map[string]string{"error": message, "reason": reason})
}

func demoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDemoCreateLimit):
		w.Header().Set("Retry-After", "86400")
		jsonError(w, 429, demoCopy["DEMO-CREATE-LIMIT"])
	case errors.Is(err, ErrDemoLiveLimit):
		w.Header().Set("Retry-After", "300")
		jsonError(w, 429, demoCopy["DEMO-LIVE-LIMIT"])
	case errors.Is(err, ErrDemoToken):
		jsonError(w, 401, demoCopy["DEMO-TOKEN"])
	case errors.Is(err, ErrDemoBusy):
		jsonError(w, 409, demoCopy["DEMO-UPDATE"])
	case errors.Is(err, ErrDemoUpdateLimit):
		jsonError(w, 429, demoCopy["DEMO-UPDATE"])
	default:
		w.Header().Set("Retry-After", "15")
		jsonError(w, 503, demoCopy["DEMO-BUILD"])
	}
}

func (s *Server) handleDemoPublish(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	clientIP := func() string { return s.clientIP(r) }
	if s.cfg.DemoAPIOrigin != "" {
		// Uploads can outlive the proof. Keep attribution fixed after admission.
		ip := s.clientIP(r)
		clientIP = func() string { return ip }
	}
	w.Header().Set("Cache-Control", "no-store")
	// Rejected uploads do not need a reusable connection. Keep the deadline
	// through Body.Close too, since net/http may drain unread request bytes.
	w.Header().Set("Connection", "close")
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		demoError(w, err)
		return
	}
	if !s.cfg.Demo.Enabled {
		http.NotFound(w, r)
		return
	}
	setting, settingErr := s.demoServingSetting(r.Context())
	if settingErr != nil || !setting.Enabled || !s.cfg.Demo.EdgeProtections || s.cfg.HostClaim {
		if _, isUpdate := r.Header["Authorization"]; !isUpdate {
			s.recordDemoAdmissionRefusal(r.Context())
		}
		jsonError(w, 503, demoCopy["DEMO-CONFIG"])
		return
	}
	var err error
	var update *DemoRow
	var expiresAt int64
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
			demoTokenError(w, lookupErr)
			return
		}
		if row.ActiveJobID != "" {
			demoError(w, ErrDemoBusy)
			return
		}
		if row.UpdateAttempts >= demo.MaxUpdateAttempts {
			demoError(w, ErrDemoUpdateLimit)
			return
		}
		if err := s.demoAdmissionReady(r.Context()); err != nil {
			jsonError(w, 503, demoCopy["DEMO-CONFIG"])
			return
		}
		if err := s.demoPublishReady(r.Context(), row.AssignedBox); err != nil {
			demoError(w, err)
			return
		}
		update = &row
		err = s.withDemoLocked(r.Context(), row.ID, func(row DemoRow, life AppLife) error {
			expiresAt = life.ExpiresAt
			return s.store.SpendDemoUpdate(r.Context(), row.ID, time.Now())
		})
	} else {
		if err := s.store.CheckDemoLiveCeiling(r.Context(), s.cfg.Demo); err != nil {
			s.recordDemoAdmissionRefusal(r.Context())
			demoError(w, err)
			return
		}
		if err := s.store.CheckDemoCreateBudget(r.Context(), clientIP(), time.Now(), s.cfg.Demo); err != nil {
			s.recordDemoAdmissionRefusal(r.Context())
			demoError(w, err)
			return
		}
		if err := s.demoAdmissionReady(r.Context()); err != nil {
			s.recordDemoAdmissionRefusal(r.Context())
			jsonError(w, 503, demoCopy["DEMO-CONFIG"])
			return
		}
		if err := s.demoPublishReady(r.Context(), ""); err != nil {
			s.recordDemoAdmissionRefusal(r.Context())
			demoError(w, err)
			return
		}
		err = s.store.SpendDemoCreate(r.Context(), clientIP(), time.Now(), s.cfg.Demo)
	}
	if err != nil {
		if update == nil {
			s.recordDemoAdmissionRefusal(r.Context())
		}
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
	lock, err := demobuild.DefaultLock()
	if err != nil {
		demoError(w, err)
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, 413, demoCopy["DEMO-SOURCE"])
		} else {
			jsonError(w, 400, demoCopy["DEMO-SOURCE"])
		}
		return
	}
	src, diagnostics, err := demobuild.ValidateSource(bytes.NewReader(raw), lock)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": demoCopy["DEMO-SOURCE"], "diagnostics": diagnostics})
		return
	}
	// Check writer authority and a connected, root-ready worker before reserving
	// the anonymous name. No weaker fallback is available.
	if len(s.demoEligiblePeers()) == 0 {
		if update == nil {
			s.recordDemoAdmissionRefusal(r.Context())
		}
		demoError(w, errDemoJob)
		return
	}
	if _, ref := s.policyWriter(r.Context()); ref != nil {
		if update == nil {
			s.recordDemoAdmissionRefusal(r.Context())
		}
		demoError(w, errDemoJob)
		return
	}
	var row DemoRow
	var identity demo.Identity
	if update == nil {
		sum := sha256.Sum256(src.Archive)
		in := DemoAdmission{Config: s.cfg.Demo, IP: clientIP(), Now: time.Now(), SourceSHA256: sum, Client: r.Header.Get("X-Carlos-Client")}
		in.job = func(ctx context.Context, tx *sql.Tx, d DemoRow, life AppLife) error {
			expiresAt = life.ExpiresAt
			_, err := s.insertDemoJob(ctx, tx, d, life, src)
			return err
		}
		row, identity, err = s.reserveFreshDemo(r.Context(), in)
	} else {
		row = *update
	}
	if err != nil {
		if update == nil && (errors.Is(err, ErrDemoLiveLimit) || errors.Is(err, ErrDemoCreateLimit)) {
			s.recordDemoAdmissionRefusal(r.Context())
		}
		demoError(w, err)
		return
	}
	job, err := s.enqueueDemo(r.Context(), row, src)
	if err != nil {
		demoError(w, err)
		return
	}
	response := map[string]any{"jobId": job.ID, "name": row.Name, "statusUrl": strings.TrimRight(s.demoAPIOrigin(), "/") + "/api/demo/jobs/" + job.ID, "expiresAt": expiresAt}
	if update == nil {
		response["claimAvailable"] = s.demoClaimEnabled()
		response["claimToken"] = identity.Token
		response["claimUrl"] = strings.TrimRight(s.cfg.Origin, "/") + "/demo/claim#" + identity.Token
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(response)

}

type demoStatusEntry struct {
	at    time.Time
	count int
}
type demoStatusLimiter struct {
	mu       sync.Mutex
	entries  map[string]demoStatusEntry
	overflow demoStatusEntry
}

func (l *demoStatusLimiter) allow(ip string, now time.Time) bool {
	key, err := demo.BudgetIP(ip)
	if err != nil {
		return false
	}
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
	e, ok := l.entries[key]
	if !ok {
		if len(l.entries) >= 8192 {
			// Keep the map bounded while allowing unseen callers a shared budget.
			if !now.Before(l.overflow.at.Add(time.Minute)) {
				l.overflow = demoStatusEntry{at: now}
			}
			if l.overflow.count >= 60 {
				return false
			}
			l.overflow.count++
			return true
		}
		e.at = now
	}
	if e.count >= 60 {
		return false
	}
	e.count++
	l.entries[key] = e
	return true
}
func (s *Server) handleDemoStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireDemoAPIProof(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "2")
	ip, err := demo.CanonicalIP(s.clientIP(r))
	if err != nil {
		jsonError(w, 400, demoCopy["DEMO-NOT-FOUND"])
		return
	}
	if !s.demoStatus.allow(ip, time.Now()) {
		jsonError(w, 429, demoCopy["DEMO-STATUS-LIMIT"])
		return
	}
	id := r.PathValue("jobID")
	if !demobuild.ValidJobID(id) {
		jsonError(w, 404, demoCopy["DEMO-NOT-FOUND"])
		return
	}
	row, err := s.readDemoJob(r.Context(), id)
	if err != nil {
		jsonError(w, 404, demoCopy["DEMO-NOT-FOUND"])
		return
	}
	d, err := s.store.demoByID(r.Context(), row.Job.DemoID)
	if err == nil && d.State != "anonymous" {
		jsonError(w, 410, demoCopy["DEMO-EXPIRED"])
		return
	}
	state := "failed"
	currentJob := false
	if err := s.withDemoLocked(r.Context(), row.Job.DemoID, func(d DemoRow, life AppLife) error {
		if life.Lifetime != row.Job.Lifetime || d.Generation < int64(row.Job.Generation) {
			return errDemoJob
		}
		if d.Generation > int64(row.Job.Generation) {
			state = "superseded"
			return nil
		}
		currentJob = true
		if row.State == "queued" || row.State == "picked" {
			state = "building"
		} else if row.State == "ready" {
			state = "starting"
		} else if row.State == "published" {
			state = "live"
		}
		return nil
	}); err != nil {
		state = "failed"
	}
	w.Header().Set("Content-Type", "application/json")
	diagnostics, truncated := demoResultDiagnosticStatus(row.Result)
	var stage string
	if err := s.store.db.QueryRowContext(r.Context(), `SELECT publish_stage FROM demo_jobs WHERE id=?`, id).Scan(&stage); err != nil {
		jsonError(w, http.StatusServiceUnavailable, demoCopy["DEMO-BUILD"])
		return
	}
	if currentJob {
		if demoSettlementPending(stage) {
			state = "starting"
		} else if stage == "rolled-back" || stage == "settlement-failed" {
			state = "failed"
		}
	}
	response := map[string]any{"jobId": id, "state": state, "diagnostics": diagnostics, "diagnosticsTruncated": truncated}
	publishedStage := strings.TrimPrefix(stage, "timeout:")
	shipped := publishedStage == "shipped" || publishedStage == "promoted" || publishedStage == "starting"
	if shipped {
		response["version"] = demoVersion(row.Job)
	}
	switch state {
	case "superseded":
		response["message"] = demoCopy["DEMO-SUPERSEDED"]
	case "starting":
		response["message"] = demoCopy["DEMO-BUILD-STARTING"]
		if demoSettlementPending(stage) {
			response["message"] = demoCopy["DEMO-BUILD-FINISHING"]
		}
	case "live":
		response["message"] = demoCopy["DEMO-BUILD-LIVE"]
	case "failed":
		response["message"] = demoCopy["DEMO-BUILD-FAILED"]
		var result demobuild.Result
		if json.Unmarshal(row.Result, &result) == nil && result.BinarySize == 0 {
			response["message"] = demoCopy["DEMO-COMPILE-FAILED"]
		}
		if stage == "timeout" || strings.HasPrefix(stage, "timeout:") {
			response["message"] = demoCopy["DEMO-BUILD-TIMEOUT"]
		}
		if stage == "rolled-back" && currentJob {
			response["message"] = demoCopy["DEMO-ROLLED-BACK"]
		}
	}
	if state == "live" {
		response["url"] = "https://" + row.Job.Host + "/"
	}
	_ = json.NewEncoder(w).Encode(response)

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

// reserveFreshDemo retries collisions under the account/app locks. ReserveDemo
// writes the job and its outbox in the admission transaction.
func (s *Server) reserveFreshDemo(ctx context.Context, in DemoAdmission) (DemoRow, demo.Identity, error) {
	return s.reserveFreshDemoWith(ctx, in, func() (demo.Identity, error) { return demo.NewIdentity(rand.Reader) })
}
func (s *Server) reserveFreshDemoWith(ctx context.Context, in DemoAdmission, generate func() (demo.Identity, error)) (DemoRow, demo.Identity, error) {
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
		id, err := generate()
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
	return zero, demo.Identity{}, ErrDemoLiveLimit
}

// demoPublishReady observes availability before charging an attempt. The
// writer still acquires and checks its lease after source validation.
func (s *Server) demoPublishReady(ctx context.Context, assigned string) error {
	found := false
	for _, p := range s.demoEligiblePeers() {
		if assigned == "" || p.box() == assigned {
			found = true
			break
		}
	}
	if !found {
		return errDemoJob
	}
	if s.cfg.Bucket == "" {
		return nil
	}
	if s.cfg.PolicyLease == nil {
		return errDemoJob
	}
	s.policyStateMu.Lock()
	stopping := s.policyStopping
	cur := s.policyCur

	healthy := false
	if cur != nil {
		_, err := policyLeaseHealth(cur.h.lease, time.Now())
		healthy = err == nil
	}
	s.policyStateMu.Unlock()
	if stopping {
		return errDemoJob
	}
	if healthy {
		return nil
	}

	read := s.demoLeaseState
	if read == nil {
		read = lease.LockState
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	held, _, _, err := read(ctx, s.cfg.Bucket, appPolicyLeasePrefix, "")
	if err != nil {
		return err
	}
	if held {
		return errDemoJob
	}
	return nil
}
