// The CLI's read-only console API: GET routes under /api/cli/ that let a
// terminal list its own accounts/apps and read a channel ladder by talking
// to the console over HTTP, rather than opening the deployment bucket
// directly. Auth and account/app resolution are ONE helper (apiAccountApp)
// for every route below that names an account and an app, because
// resolution and membership proof are deliberately the same lookup: an
// unknown account and an account you don't belong to must be the identical
// 404, or a token holder learns something by probing names.
package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// apiAccountApp resolves and authorizes one CLI API request. The account
// segment accepts a sqid or a name, resolved against the caller's OWN
// memberships — resolution and membership proof are deliberately the same
// lookup, so an unknown account and someone else's account are the same 404.
//
// Resolution follows the same doctrine as the CLI's own resolveAccount
// (accounts.go): an exact SQID match wins outright, and only when none
// matches does a NAME match apply, case-insensitively (EqualFold) — and an
// ambiguous name (two of the caller's own accounts sharing it) is refused
// rather than guessed at, because picking the wrong account here would list
// or promote against the wrong tenant.
func (s *Server) apiAccountApp(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return "", nil, "", false
	}
	seg := r.PathValue("account")
	app := r.PathValue("app")
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, "could not load accounts")
		return "", nil, "", false
	}
	var acct *Account
	for i := range accts {
		if accts[i].Sqid == seg {
			acct = &accts[i]
			break
		}
	}
	if acct == nil {
		var matches []*Account
		for i := range accts {
			if strings.EqualFold(accts[i].Name, seg) {
				matches = append(matches, &accts[i])
			}
		}
		switch len(matches) {
		case 1:
			acct = matches[0]
		case 0:
			// acct stays nil — the same 404 an unknown or someone-else's
			// account gets, below.
		default:
			sqids := make([]string, len(matches))
			for i, m := range matches {
				sqids[i] = m.Sqid
			}
			jsonError(w, http.StatusConflict,
				fmt.Sprintf("account name %q is ambiguous between %s — use a sqid", seg, strings.Join(sqids, ", ")))
			return "", nil, "", false
		}
	}
	if acct == nil {
		http.NotFound(w, r)
		return "", nil, "", false
	}
	has, err := s.store.HasAppIn(acct.ID, app)
	if err != nil {
		log.Printf("console: api has-app %s/%s: %v", acct.Sqid, app, err)
	}
	if err != nil || !has {
		http.NotFound(w, r)
		return "", nil, "", false
	}
	return addr, acct, app, true
}

// handleAPIApps answers `carlos apps`: every account the token's holder
// belongs to, and the app names each one has claimed. Scoped to the caller's
// OWN memberships — there is no "list every account" verb here, on the same
// principle apiAccountApp enforces one call at a time.
func (s *Server) handleAPIApps(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	accts, err := s.store.AccountsFor(addr)
	if err != nil {
		log.Printf("console: api apps for %s: %v", addr, err)
		jsonError(w, http.StatusInternalServerError, "could not load accounts")
		return
	}
	out := make([]map[string]any, 0, len(accts))
	for _, a := range accts {
		apps, err := s.store.AppsIn(a.ID)
		if err != nil {
			log.Printf("console: api apps in %s: %v", a.Sqid, err)
			jsonError(w, http.StatusInternalServerError, "could not load apps")
			return
		}
		if apps == nil {
			apps = []string{}
		}
		out = append(out, map[string]any{
			"sqid": a.Sqid, "name": a.Name, "role": a.Role, "apps": apps,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// handleAPIChannels answers `carlos channels`: every channel pointer under
// one app, verified the same way the CLI verifies them itself. A pointer
// that fails verification becomes one erroring ROW rather than a failed
// response — mirroring runChannels' per-row ERROR behaviour (cli.go), since
// one bad pointer must not hide every other channel's answer from the
// caller.
func (s *Server) handleAPIChannels(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	prefix := release.ChannelsPrefix(acct.Sqid, app)
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: api channels list %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not list channels")
		return
	}
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), ".json")
		cp, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, name)
		if err != nil {
			out = append(out, map[string]any{"channel": name, "error": err.Error()})
			continue
		}
		// rung is always present, "" when the channel name isn't one of the
		// ladder's rungs — a typed client (later tasks) can rely on the key
		// existing rather than testing for its absence.
		rung, _ := release.Rung(name)
		out = append(out, map[string]any{
			"channel":     name,
			"version":     cp.Version,
			"promoted_at": cp.PromotedAt.UTC().Format(time.RFC3339),
			"rung":        rung,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out})
}

// handleAPIPromote answers `carlos promote`: the CLI's write door onto the
// SAME ladder the console's own promote button enforces (handlePromote,
// server.go), doors in the same order minus two the browser needs and this
// caller cannot present: CSRF (a bearer request carries no session cookie to
// forge in the first place — readJSON's JSON-content-type insistence is
// already this door's cross-site defence) and the passkey step-up (there is
// no browser here to redirect into Keymail).
//
// Stable's gate does not soften into a step-up here — it simply refuses,
// pointing at the console, which DOES have a passkey to ask for. Refusing
// before ever consulting role is what keeps a member's 403 and an owner's 403
// byte-identical: a token holder must not learn their own role, let alone
// anyone else's, from a door that isn't the one stable actually goes through.
//
// The request struct below has no hotfix field, and nowhere in this handler
// is PromoteOptions.Hotfix ever set — encoding/json ignores an unknown
// "hotfix" key rather than erroring on it, so there is no way to bypass the
// ladder from this door at all.
func (s *Server) handleAPIPromote(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	// Keyed on the ADDRESS, not the token: the principal a write budget
	// belongs to is the PERSON, not the terminal they happen to be typing on
	// — the same key handleCLINewAccount already uses on this limiter.
	// Keying by token instead would give someone with several live tokens an
	// independent budget per token, which is the limit doing less than it
	// should, not more.
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no signing key on this host — the console is running read-only")
		return
	}
	var req struct {
		Version string `json:"version"`
		Channel string `json:"channel"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	channel := strings.TrimSpace(req.Channel)
	if !release.ValidChannel(channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	version := strings.TrimSpace(req.Version)
	if !release.ValidVersion(version) {
		jsonError(w, http.StatusBadRequest, "invalid version")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if _, err := release.GetManifest(ctx, s.cfg.Releases, acct.Sqid, app, version); err != nil {
		jsonError(w, http.StatusNotFound, "Version "+version+" is not a shipped release of "+app+".")
		return
	}
	// The rung's own gate, LAST — after auth, after the account/app 404, after
	// the key check, and after every refusal that costs nothing to answer.
	// Same load-bearing order handlePromote's comment explains: a non-member
	// meets the byte-identical 404 in apiAccountApp before stable is ever
	// mentioned. Below stable, membership (already proved) is the gate;
	// PromoteOnLadder enforces the ladder itself.
	if rung, _ := release.Rung(channel); rung == release.RungStable {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error":       "stable needs a passkey — finish in the console",
			"console_url": s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app),
		})
		return
	}
	res, err := release.PromoteOnLadder(ctx, s.cfg.Releases, s.cfg.Key, acct.Sqid, app, channel, version,
		release.PromoteOptions{Actor: addr})
	if err != nil {
		log.Printf("console: api promote %s %s -> %s: %v", app, version, channel, err)
		// The ladder's own refusal text names the rungs — as useful over the
		// API as it is on the app page.
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	if res.NoOp {
		writeJSON(w, http.StatusOK, map[string]any{"result": "noop"})
		return
	}
	s.audit(acct, app, addr, "promote", "promoted "+version+" to "+channel+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{
		"result": "promoted", "from": res.From, "to": res.To, "noop": false,
	})
}

// handleAPIRollback answers `carlos rollback`: the CLI's write door onto the
// same swap-to-previous-version primitive as the console's own rollback
// button (handleRollback, server.go). Below stable there is no rung gate,
// matching the browser door — rolling back never climbs the ladder, so
// nothing about maturity has a say over it.
//
// Stable is the one exception, and it is Paul's ruling (2026-08-03): a
// rollback that lands on stable puts a build in front of every user of the
// app exactly as a promotion onto it would (§8's no-stable blast radius
// governs regardless of which verb got there), so it is refused with the
// SAME byte-identical 403 handleAPIPromote gives stable — before
// release.Rollback is ever called, and before the channel's current pointer
// is even read, so the refusal cannot vary with what that pointer contains.
func (s *Server) handleAPIRollback(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	// Keyed on the ADDRESS, not the token: the principal a write budget
	// belongs to is the PERSON, not the terminal they happen to be typing on
	// — the same key handleCLINewAccount already uses on this limiter.
	// Keying by token instead would give someone with several live tokens an
	// independent budget per token, which is the limit doing less than it
	// should, not more.
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no signing key on this host — the console is running read-only")
		return
	}
	var req struct {
		Channel string `json:"channel"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	channel := strings.TrimSpace(req.Channel)
	if !release.ValidChannel(channel) {
		jsonError(w, http.StatusBadRequest, "invalid channel name")
		return
	}
	if rung, _ := release.Rung(channel); rung == release.RungStable {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error":       "stable needs a passkey — finish in the console",
			"console_url": s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app),
		})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cur, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, acct.Sqid, app, channel)
	if err != nil {
		jsonError(w, http.StatusNotFound, "could not read channel "+channel)
		return
	}
	if len(cur.History) == 0 {
		jsonError(w, http.StatusConflict, "channel "+channel+" has no previous version to roll back to")
		return
	}
	target := cur.History[0]
	if err := release.Rollback(ctx, s.cfg.Releases, s.cfg.Key, acct.Sqid, app, channel); err != nil {
		log.Printf("console: api rollback %s %s: %v", app, channel, err)
		jsonError(w, http.StatusConflict, err.Error())
		return
	}
	s.audit(acct, app, addr, "rollback", "rolled back "+channel+" to "+target+" (cli)")
	writeJSON(w, http.StatusOK, map[string]string{"result": "rolled back"})
}

// ---- ship (multipart upload) ------------------------------------------------

// apiShipMaxBytes bounds one ship request across every part TOGETHER — meta
// plus all artifacts — not any single part on its own. A var, not a const,
// so a test can lower it without rebuilding the fixture. 256MiB comfortably
// covers today's binaries and a static site tarball in one request.
var apiShipMaxBytes int64 = 256 << 20

// targetRe validates a binary artifact's part NAME before it is used to
// build a bucket key: release.ArtifactKey joins it straight into the object
// path, so this check is path-traversal defense, not tidiness — a part
// named "../../etc/passwd" must never reach release.Ship as a file name.
var targetRe = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)

// shipMaxBytesRefused answers 413 if err is the http.MaxBytesReader wrapped
// around the request body cutting a read short, and reports whether it did
// — the caller returns immediately when this is true, and falls through to
// its own (more specific) 400 otherwise.
func shipMaxBytesRefused(w http.ResponseWriter, err error) bool {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		jsonError(w, http.StatusRequestEntityTooLarge, "upload too large")
		return true
	}
	return false
}

// handleAPIShip answers `carlos ship`: a multipart upload of one release's
// artifacts. Hashes and sizes are computed HERE, from the bytes that
// actually arrived on the wire, and handed to release.Ship as
// already-filled Artifact{SHA256,Size} — Ship itself recomputes and
// cross-checks them (release.go), so there is no way for a caller to lie
// about either even in principle: the wire shape below has no field to lie
// in (the meta part carries only version and kind).
//
// Streamed, never buffered to disk: r.MultipartReader() reads one part at a
// time. ParseMultipartForm was ruled out on purpose — it spills whatever
// doesn't fit its own in-memory threshold to a temp file under an
// INDEPENDENT size limit, one that would sit alongside apiShipMaxBytes
// rather than being governed by it. Each part is still read fully into
// memory here, because release.Ship's own shape (map[string][]byte) leaves
// no smaller option — the same buffering the CLI's own direct-ship path
// already does with os.ReadFile — but the MaxBytesReader wrapped around the
// whole request body below is what actually caps the total.
func (s *Server) handleAPIShip(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	// Keyed on the TOKEN, not the address: ships are rare and heavy — bytes
	// on the wire, an object written per artifact — so a token is the
	// natural principal for an upload, unlike a write budget. Keying by
	// address instead would make a laptop and a CI runner sharing one
	// human's identity share one shipping budget between them, which is the
	// limit doing less than it should, not more.
	if !s.cli.ship.allow(hashToken(bearer(r)), time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many uploads — wait a while and try again")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, apiShipMaxBytes)
	mr, err := r.MultipartReader()
	if err != nil {
		jsonError(w, http.StatusBadRequest, "expected a multipart/form-data body")
		return
	}

	first, err := mr.NextPart()
	if err != nil {
		if shipMaxBytesRefused(w, err) {
			return
		}
		jsonError(w, http.StatusBadRequest, "empty upload")
		return
	}
	if first.FormName() != "meta" {
		jsonError(w, http.StatusBadRequest, `the first part must be named "meta"`)
		return
	}
	var meta struct {
		Version string `json:"version"`
		Kind    string `json:"kind"`
	}
	if err := json.NewDecoder(io.LimitReader(first, 8<<10)).Decode(&meta); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed meta part")
		return
	}
	ver := strings.TrimSpace(meta.Version)
	if !release.ValidVersion(ver) || ver == "dev" {
		jsonError(w, http.StatusBadRequest, "invalid version")
		return
	}
	if meta.Kind != "binary" && meta.Kind != "static" {
		jsonError(w, http.StatusBadRequest, `invalid kind (want "binary" or "static")`)
		return
	}

	files := make(map[string][]byte)
	artifacts := make(map[string]release.Artifact)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if shipMaxBytesRefused(w, err) {
				return
			}
			jsonError(w, http.StatusBadRequest, "malformed multipart body")
			return
		}
		name := part.FormName()
		if meta.Kind == "static" {
			if name != "site.tar.gz" {
				jsonError(w, http.StatusBadRequest, `a static release ships exactly one file part, named "site.tar.gz"`)
				return
			}
		} else if !targetRe.MatchString(name) {
			jsonError(w, http.StatusBadRequest, "invalid artifact name "+name)
			return
		}
		b, err := io.ReadAll(part)
		if err != nil {
			if shipMaxBytesRefused(w, err) {
				return
			}
			jsonError(w, http.StatusBadRequest, "could not read part "+name)
			return
		}
		sum := sha256.Sum256(b)
		files[name] = b
		artifacts[name] = release.Artifact{
			File:   name,
			SHA256: hex.EncodeToString(sum[:]),
			Size:   int64(len(b)),
		}
	}
	if len(files) == 0 {
		jsonError(w, http.StatusBadRequest, "no artifact parts in the upload")
		return
	}

	m := release.Manifest{
		Schema:    1,
		App:       app,
		Version:   ver,
		Kind:      meta.Kind,
		BuiltBy:   "console-api " + version.Build,
		BuiltAt:   time.Now().UTC().Format(time.RFC3339),
		Artifacts: artifacts,
	}
	// Longer than the other CLI doors' 15-20s: this one moves real bytes —
	// up to apiShipMaxBytes of them — into the bucket, not a handful of
	// short strings.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := release.Ship(ctx, s.cfg.Releases, acct.Sqid, m, files); err != nil {
		log.Printf("console: api ship %s %s: %v", app, ver, err)
		// The store failed, not the caller: a 502, matching the other doors'
		// convention that a bucket-side error is never described to the
		// caller in bucket-side terms.
		jsonError(w, http.StatusBadGateway, "could not store the release — try again")
		return
	}
	s.audit(acct, app, addr, "ship", "shipped "+ver+" (cli)")

	out := make(map[string]any, len(artifacts))
	for name, a := range artifacts {
		out[name] = map[string]any{"sha256": a.SHA256, "size": a.Size}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"result": "shipped", "version": ver, "artifacts": out,
	})
}
