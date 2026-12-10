// The deployment-wide `carlos system` doors. Today that is antivirus; the
// shape is meant to carry the next one.
//
// THESE HAVE NO {account} SEGMENT, which is the thing that makes them
// different from every other CLI door. apiPrincipalAccount resolves a caller
// against an account named in the path, and there is no account here to name:
// the question is about the deployment. So they resolve a PERSON only, the way
// GET /api/cli/apps already does, and they are registered with an empty
// svcrole.Set — no service credential reaches them at all. That registration
// is pinned by closedDoors in svcroutes_test.go, so a later hand cannot open
// them by accident.
//
// AUTHORITY IS AN ADDRESS, not a role. Operators are the addresses on
// CARLOS_STORE_OPERATORS (server.go), the same list that governs `store grant`
// and every scan operator verb. The read-only status doors (`system pdf
// status`, `system antivirus status`) also answer an address on
// CARLOS_SYSTEM_OPERATORS (apiSystemStatusReader): the people who run the
// deployment need to see whether its services work, and reading that changes
// nothing. A service actor renders as "service:"/"app:"
// (apicli.go) and can never match one, so the empty role set and the operator
// check are belt and braces pointing the same way: enabling this starts
// reading tenant bytes across the whole deployment, and that is the
// deployment owner's decision rather than any admin's.
package console

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// apiSystemOperator resolves the caller as a person and checks the store
// operator list. It is the whole gate for the doors that change scanning;
// the read-only status doors use apiSystemStatusReader.
//
// A non-person gets the same 404 a stranger gets, not a 403: these doors do
// not confirm the shape of the caller any more than the store doors confirm
// which apps exist.
func (s *Server) apiSystemOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return "", false
	}
	if !s.storeOperator(p.Address) {
		jsonError(w, http.StatusForbidden,
			"changing deployment-wide scanning needs a deployment operator (CARLOS_STORE_OPERATORS)")
		return "", false
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return "", false
	}
	return p.Address, true
}

// apiSystemStatusReader is the gate for the read-only status doors. It
// admits a store operator, as apiSystemOperator does, and also a deployment
// system operator (CARLOS_SYSTEM_OPERATORS), who runs the platform but may
// not hold the store list. refusal names the door, so a member is not told
// they tried to change something.
//
// A non-person gets the same 404 a stranger gets, exactly as at
// apiSystemOperator. No deployment bucket is required here: a door that
// reads one checks for it itself.
func (s *Server) apiSystemStatusReader(w http.ResponseWriter, r *http.Request, refusal string) bool {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		http.NotFound(w, r)
		return false
	}
	if !s.storeOperator(p.Address) && !s.systemOperator(p.Address) {
		jsonError(w, http.StatusForbidden, refusal)
		return false
	}
	return true
}

// handleAPISystemWebhookRotate spends one sweep-sized request budget sealing
// the current master for scanning-enabled apps. Progress needs no cursor: the
// non-secret key id is the cursor, so a retry skips everything already done.
func (s *Server) handleAPISystemWebhookRotate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.apiSystemOperator(w, r); !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	// No seal key here: each app's comes from sealKeyFor inside the pass,
	// under that app's account lock, and an app whose key cannot be chosen
	// is skipped and stays in remaining.
	if s.cfg.CallbackSigner == nil {
		scanUnavailable(w, http.StatusServiceUnavailable, "callbacks_not_configured", "scan callbacks are not configured for this deployment (CARLOS_SCAN_WEBHOOK_KEY)")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), scanSweepTimeout)
	defer cancel()
	remaining, changed, err := s.rotateWebhookBudget(ctx)
	if err != nil {
		log.Printf("console: rotate scan webhook key: %v", err)
		jsonError(w, http.StatusBadGateway, "callback-key rotation stopped — re-run to resume")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"rotated": changed, "remaining": remaining})
}

// rotateWebhookBudget delivers the current master's derived secret to every
// scanning-enabled app that lacks it, each sealed to that app's own key
// (sealKeyFor via convergeCallbackKey), each under its account's lock (fleet
// secrets key spec §5.2.1; the caller holds none). An app whose key cannot
// be chosen, such as one on a keyless fleet, is logged and skipped: it is
// left in remaining and the next run tries it again.
func (s *Server) rotateWebhookBudget(ctx context.Context) (remaining, changed int, err error) {
	accounts, err := s.cfg.Releases.ListDirs(ctx, "apps/")
	if err != nil {
		return 0, 0, err
	}
	type target struct{ acct, app string }
	var targets []target
	for _, accountPrefix := range accounts {
		acct := strings.TrimSuffix(strings.TrimPrefix(accountPrefix, "apps/"), "/")
		apps, lerr := s.cfg.Releases.ListDirs(ctx, accountPrefix)
		if lerr != nil {
			return 0, changed, lerr
		}
		for _, appPrefix := range apps {
			app := strings.TrimSuffix(strings.TrimPrefix(appPrefix, accountPrefix), "/")
			tomb, err := release.ReadAppTombstone(ctx, s.cfg.Releases, acct, app)
			if err != nil {
				return 0, changed, err
			}
			if tomb != nil {
				continue
			}
			rec, _, gerr := objstore.Get(ctx, s.cfg.Releases, acct, app)
			if gerr != nil {
				return 0, changed, gerr
			}
			if rec != nil && rec.Scanning != nil && rec.Scanning.Enabled != nil {
				current, err := s.callbackKeyCurrent(ctx, acct, app, rec)
				if err != nil {
					return 0, changed, err
				}
				if !current {
					targets = append(targets, target{acct, app})
				}
			}
		}
	}
	remaining = len(targets)
	for _, target := range targets {
		if ctx.Err() != nil {
			return remaining, changed, nil
		}
		account := &Account{Sqid: target.acct}
		var delivered bool
		unlock := s.lockAccount(target.acct)
		err := s.appMutation(ctx, account, target.app, "scan-webhook-rotate", func(ctx context.Context) error {
			var err error
			delivered, _, err = s.convergeCallbackKey(ctx, account, target.app)
			if errors.Is(err, objstore.ErrQueueNotPermitted) {
				delivered = false
				return nil
			}
			return err
		})
		unlock()
		var keyErr errCallbackSealKey
		if errors.As(err, &keyErr) {
			log.Printf("console: rotate scan webhook key %s/%s: skipped, tried again next run: %v", target.acct, target.app, keyErr.err)
			continue
		}
		if err != nil {
			if !delivered && errors.Is(err, hostops.ErrPending) {
				continue
			}
			if !delivered && ctx.Err() != nil {
				return remaining, changed, nil
			}
			return remaining, changed, err
		}
		remaining--
		if delivered {
			changed++
		}
	}
	return remaining, changed, nil
}

// systemAntivirusReply is the one shape all three doors answer with, so
// status and the mutating doors cannot describe the deployment differently.
//
// It reports WIRING and POLICY as separate facts, because they fail
// separately: an engine can be wired with scanning off, and scanning can be on
// with the engine unreachable. Collapsing them into one "healthy" boolean is
// how an operator ends up debugging the wrong half.
func (s *Server) systemAntivirusReply(ctx context.Context) map[string]any {
	out := map[string]any{
		"wired":                s.cfg.StoreScanner != nil,
		"enabled":              false,
		"queue_apps_with_work": s.ScanQueueDepth(),
	}
	av, _, err := release.GetAntivirus(ctx, s.cfg.Releases)
	if err != nil {
		// A record we cannot read is its own state. Reporting it as disabled
		// would be a guess, and this is the door an operator uses to find out
		// what is actually true.
		out["record_error"] = err.Error()
	} else if av != nil {
		out["enabled"] = av.Enabled
		out["engine"] = av.Engine
		out["at"] = av.At.UTC().Format(time.RFC3339)
		out["by"] = av.By
	}

	if s.cfg.StoreScanner == nil {
		return out
	}
	engine, version, perr := s.cfg.StoreScanner.Provenance(ctx)
	out["engine_wired"] = engine
	if perr != nil {
		out["engine_error"] = perr.Error()
		return out
	}
	out["signature"] = version
	out["max_signature_age_seconds"] = int64(s.scanMaxSigAge() / time.Second)
	return out
}

// handleAPISystemAntivirusGet answers `carlos system antivirus status`.
func (s *Server) handleAPISystemAntivirusGet(w http.ResponseWriter, r *http.Request) {
	if !s.apiSystemStatusReader(w, r,
		"antivirus status needs a deployment operator (CARLOS_SYSTEM_OPERATORS or CARLOS_STORE_OPERATORS)") {
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	writeJSON(w, http.StatusOK, s.systemAntivirusReply(ctx))
}

// handleAPISystemPDFGet answers `carlos system pdf status`.
func (s *Server) handleAPISystemPDFGet(w http.ResponseWriter, r *http.Request) {
	if !s.apiSystemStatusReader(w, r,
		"pdf status needs a deployment operator (CARLOS_SYSTEM_OPERATORS or CARLOS_STORE_OPERATORS)") {
		return
	}
	stats, err := s.store.PDFRenderStats(r.Context(), time.Now().Add(-24*time.Hour))
	if err != nil {
		log.Printf("console: system pdf summary: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := map[string]any{
		"configured":   s.cfg.PDFEngine != "",
		"addr":         s.cfg.PDFEngine,
		"healthy":      false,
		"version":      "",
		"error":        "",
		"rendered_24h": stats.Rendered,
		"refused_24h":  stats.Refused,
		"failed_24h":   stats.Failed,
		// #1870: the refused_24h rows by reason, and the largest groups by
		// app, credential, reason and route.
		"refused_by_reason_24h": stats.ByReason,
		"refused_by_app_24h":    stats.BySource,
		"limits": map[string]int{
			"app_inflight":     s.pdfLimiter.limits.AppInflight,
			"account_inflight": s.pdfLimiter.limits.AccountInflight,
			"per_minute":       s.pdfLimiter.limits.PerMinute,
			"burst":            s.pdfLimiter.limits.Burst,
			"total_inflight":   s.pdfLimiter.limits.TotalInflight,
		},
		"running": s.pdfLimiter.inflight(),
	}
	if s.cfg.PDFEngine != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		version, err := systemPDFEngineStatus(ctx, s.cfg.PDFEngine)
		if err != nil {
			out["error"] = err.Error()
		} else {
			out["healthy"], out["version"] = true, version
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPISystemMediaGet answers `carlos system media status` (spec §5.5,
// §9): whether the conversion engine is set up and in which region, the
// image it runs and that image's age in days (null when its build date is
// missing or unreadable, which with an engine configured fails the
// "image" check), each class's revision check, the queue, the running
// tasks and the last 24 hours' results. A person on either operator list
// reads it; it writes nothing.
func (s *Server) handleAPISystemMediaGet(w http.ResponseWriter, r *http.Request) {
	if !s.apiSystemStatusReader(w, r, mediaText("system_media.forbidden")) {
		return
	}
	now := s.now()
	sum, err := s.mediaJobs().Summary(r.Context(), now)
	if err != nil {
		log.Printf("console: system media summary: %v", err)
		jsonError(w, http.StatusInternalServerError, "internal error")
		return
	}
	img := s.mediaCfg().MediaImage
	checks := s.mediaChecks(r.Context())
	var ageDays any // null when the build date is unknown, never 0
	if days, ok := mediaImageAgeDays(img.BuiltAt, now); ok {
		ageDays = days
	} else if s.mediaCfg().MediaEngine != nil {
		checks[mediaImageCheck] = mediaNoBuildDate
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": s.mediaConfigured(),
		"region":     s.mediaCfg().MediaRegion,
		"image": map[string]any{
			"digest":   img.Digest,
			"built_at": img.BuiltAt,
			"ffmpeg":   img.FFmpeg,
			"age_days": ageDays,
		},
		"checks":             checks,
		"queued":             sum.Queued,
		"running":            sum.Running,
		"done_24h":           sum.Done24h,
		"failed_24h":         sum.Failed24h,
		"failed_by_code_24h": sum.FailedByCode,
	})
}

func systemPDFEngineStatus(ctx context.Context, addr string) (string, error) {
	engine, err := url.Parse(addr)
	if err != nil || engine.Scheme != "http" || engine.Hostname() == "" {
		return "", errors.New(pdfText("pdf.engine_down"))
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	var version string
	for _, path := range []string{"/health", "/version"} {
		target := url.URL{Scheme: engine.Scheme, Host: engine.Host, Path: path}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return "", errors.New(resp.Status)
		}
		if path == "/version" {
			body, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
			resp.Body.Close()
			if err != nil {
				return "", err
			}
			version = strings.TrimSpace(string(body))
			if version == "" || len(body) > 4096 {
				return "", errors.New(pdfText("pdf.engine_down"))
			}
		} else {
			resp.Body.Close()
		}
	}
	return version, nil
}

// handleAPISystemAntivirusSet answers `enable` and `disable`.
//
// `enable` refuses when no engine is wired: a record claiming enabled with
// nothing behind it would make `scan status` report health for a deployment
// where no sweep can run, which is the class of lie this whole feature is
// careful about.
func (s *Server) handleAPISystemAntivirusSet(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.apiSystemOperator(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		jsonError(w, http.StatusBadRequest,
			"say which: `carlos system antivirus enable` or `... disable`")
		return
	}
	if *req.Enabled && s.cfg.StoreScanner == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no scanning engine is wired on this deployment (CARLOS_CLAMD_ADDR) — "+
				"enabling would record a control that cannot run")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()

	av, etag, err := release.GetAntivirus(ctx, s.cfg.Releases)
	if err != nil {
		if *req.Enabled {
			log.Printf("console: api system antivirus: read: %v", err)
			jsonError(w, http.StatusBadGateway, "could not read the scanning state — try again")
			return
		}
		// DISABLE REPAIRS, and this is the same deadlock argument apiscan.go
		// makes for revoke and enforce-off. A record this build cannot parse
		// already stops every sweep — GetAntivirus errors, so the tick returns
		// early and both doors refuse — but it also leaves the operator with
		// no door that can put the deployment back into a state it can read.
		// The one verb whose whole job is "stop" must not be the verb that
		// refuses for the very reason it is needed.
		//
		// The CAS is still honest: the etag comes from a raw read, so a
		// concurrent writer still wins. Only the CONTENT is being replaced.
		_, raw, gerr := s.cfg.Releases.Get(ctx, release.SystemKey(release.AntivirusName))
		if gerr != nil && !errors.Is(gerr, os.ErrNotExist) {
			log.Printf("console: api system antivirus: raw read: %v", gerr)
			jsonError(w, http.StatusBadGateway, "could not read the scanning state — try again")
			return
		}
		log.Printf("console: api system antivirus: replacing an unreadable record on disable: %v", err)
		av, etag = &release.AntivirusSettings{}, raw
	}
	if av == nil {
		av = &release.AntivirusSettings{}
	}
	av.Enabled = *req.Enabled
	av.Engine = "clamav"
	av.At = time.Now().UTC()
	av.By = addr
	if _, err := release.PutAntivirus(ctx, s.cfg.Releases, av, etag); err != nil {
		log.Printf("console: api system antivirus: write: %v", err)
		jsonError(w, http.StatusBadGateway, "could not record the change — try again")
		return
	}

	what := "disabled"
	if *req.Enabled {
		what = "enabled"
	}
	// Logged, not audited into the events table: RecordEvent is keyed on an
	// account and this action has none — it is about the deployment. The
	// durable trail is the record itself, which carries who did it and when,
	// and which `carlos system antivirus status` reads back. That is a better
	// answer than an event row anyway: an audit asks what the state IS and who
	// set it, not what was attempted.
	log.Printf("console: object scanning %s deployment-wide by %s", what, addr)
	writeJSON(w, http.StatusOK, s.systemAntivirusReply(ctx))
}
