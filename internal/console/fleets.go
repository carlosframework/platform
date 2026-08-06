// Customer fleets (2026-08-05-customer-fleets-design.md): the console-API
// door onto internal/registry's account-owned Fleet/FleetBox rows and onto
// an app's placement — where its routes (and its already-provisioned
// instances) should run. Every route below is bearer-authenticated and
// account-scoped, the same apiAccount/apiAccountApp resolution the rest of
// the CLI API uses, for the same reason: an unknown account, someone else's
// account, and — new here — someone else's FLEET must be one indistinguishable
// 404, because fleet names live in one flat, cross-account namespace
// (fleets.name is the registry's primary key, not scoped per account), so a
// caller's own valid {account} segment could otherwise be used to probe
// which fleet names exist elsewhere.
package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// fleetBoxView and fleetView are the wire shapes for GET .../fleets and the
// "fleet" field POST .../new returns — deliberately NOT registry.Fleet /
// registry.FleetBox: those carry TokenHash, which this door must never echo
// back (the plaintext is shown once, at mint/rotate, and nowhere else).
type fleetBoxView struct {
	Label  string `json:"label"`
	Status string `json:"status"`
}

type fleetView struct {
	Name   string         `json:"name"`
	Bucket string         `json:"bucket"`
	Boxes  []fleetBoxView `json:"boxes"`
}

// apiFleet resolves and authorizes one {account}/{fleet} CLI API request:
// the account half is apiAccount's own resolution (bearer -> address ->
// caller's own memberships), and the fleet half is GetFleet — with a fleet
// that does not exist and a fleet owned by a DIFFERENT account answering the
// exact same 404, mirroring apiAccountAppBy's "unknown and not-yours are one
// answer" rule for apps. It also hands back the registry handle it opened,
// since every caller needs one for whatever it does next.
func (s *Server) apiFleet(w http.ResponseWriter, r *http.Request) (addr string, acct *Account, fleet *registry.Fleet, reg *registry.Registry, ok bool) {
	addr, acct, ok = s.apiAccount(w, r)
	if !ok {
		return "", nil, nil, nil, false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: api fleet: open registry: %v", err)
		jsonError(w, http.StatusInternalServerError, "could not reach the fleet registry")
		return "", nil, nil, nil, false
	}
	name := r.PathValue("fleet")
	f, err := reg.GetFleet(name)
	if err != nil {
		log.Printf("console: api fleet %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not read the fleet")
		return "", nil, nil, nil, false
	}
	if f == nil || f.Account != acct.Sqid {
		http.NotFound(w, r)
		return "", nil, nil, nil, false
	}
	return addr, acct, f, reg, true
}

// findFleetBox looks up one box by label within a fleet already proven to
// exist and be owned by the caller — a plain scan of ListFleetBoxes rather
// than a new registry method, since this door is the only caller and a
// fleet's box count is small. (nil, nil) means no such label; that answers
// its own refusal (404, "no such box") rather than the fleet-ownership 404
// above, because within an ALREADY-OWNED fleet a bad label is an ordinary
// not-found, not a cross-tenant probe.
func findFleetBox(reg *registry.Registry, fleet, label string) (*registry.FleetBox, error) {
	boxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		return nil, err
	}
	for i := range boxes {
		if boxes[i].Label == label {
			return &boxes[i], nil
		}
	}
	return nil, nil
}

// mintFleetToken mints one bearer credential the way every token-bearing
// door in this console does: hex(32 bytes of crypto/rand) as the plaintext,
// sha256 hex of THAT STRING (not the raw bytes) as what gets stored — the
// exact convention hashToken already applies to CLI/app tokens, and the one
// internal/edge's tunnel listener assumes when it hashes a presented bearer
// token to check against FleetChannelAuth's table (tunnel.go). Reusing
// hashToken here, rather than hashing the raw bytes directly, is what keeps
// mint and verify agreeing on what "the token" means.
func mintFleetToken() (plaintext, hash string, err error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", "", err
	}
	plaintext = hex.EncodeToString(raw[:])
	return plaintext, hashToken(plaintext), nil
}

// handleFleetNew answers `carlos fleets create`: mints the account-owned
// fleet record. The data bucket is taken on trust — it must already exist
// (customer tofu, spec §"Surfaces") — this door only records its name.
//
// The existence check and the write below are two calls, not one atomic
// insert: UpsertFleet (Task 1) is a plain upsert keyed on name, with no
// insert-only mode to lose a race against — so two concurrent creates of the
// same brand-new name from two different accounts could, in the narrow
// window between them, have the second one silently take over the first's
// row. Accepted for v1 under the same operator-trust posture the whole
// feature ships under (design doc, "Trust boundaries"): fleet creation is a
// deliberate, rare, human-typed act, not a surface under adversarial load.
func (s *Server) handleAPIFleetNew(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Name   string `json:"name"`
		Bucket string `json:"bucket"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if !registry.ValidTunnelName(name) {
		jsonError(w, http.StatusBadRequest,
			"invalid fleet name — 1-32 characters of a-z, 0-9 and hyphen")
		return
	}
	bucket := strings.TrimSpace(req.Bucket)
	if bucket == "" {
		jsonError(w, http.StatusBadRequest, "bucket is required — the data bucket must already exist")
		return
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: fleet new %s/%s: open registry: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not reach the fleet registry")
		return
	}
	if existing, err := reg.GetFleet(name); err != nil {
		log.Printf("console: fleet new %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not check the fleet name")
		return
	} else if existing != nil {
		jsonError(w, http.StatusConflict, "that name is taken")
		return
	}
	f := registry.Fleet{Name: name, Account: acct.Sqid, Bucket: bucket, CreatedAt: time.Now().Unix()}
	if err := reg.UpsertFleet(f); err != nil {
		log.Printf("console: fleet new %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not create the fleet — try again")
		return
	}
	s.audit(acct, name, addr, "fleet-create", "created fleet "+name+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{
		"fleet": fleetView{Name: f.Name, Bucket: f.Bucket, Boxes: []fleetBoxView{}},
	})
}

// handleFleetList answers `carlos fleets ls`: every fleet the caller's
// account owns, each with its boxes' label and status — never a token hash.
func (s *Server) handleAPIFleetList(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: fleet list %s: open registry: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not reach the fleet registry")
		return
	}
	all, err := reg.ListFleets()
	if err != nil {
		log.Printf("console: fleet list %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not list fleets")
		return
	}
	out := make([]fleetView, 0)
	for _, f := range all {
		if f.Account != acct.Sqid {
			continue
		}
		boxes, err := reg.ListFleetBoxes(f.Name)
		if err != nil {
			log.Printf("console: fleet list %s: boxes of %s: %v", acct.Sqid, f.Name, err)
			jsonError(w, http.StatusInternalServerError, "could not list fleets")
			return
		}
		bv := make([]fleetBoxView, 0, len(boxes))
		for _, b := range boxes {
			bv = append(bv, fleetBoxView{Label: b.Label, Status: b.Status})
		}
		out = append(out, fleetView{Name: f.Name, Bucket: f.Bucket, Boxes: bv})
	}
	writeJSON(w, http.StatusOK, map[string]any{"fleets": out})
}

// handleFleetAddBox answers `carlos fleets add-box`: mints a box row and its
// bearer token. The plaintext appears exactly once, in this response body —
// only its sha256 hex reaches the registry (AddFleetBox), and it is never
// logged.
func (s *Server) handleAPIFleetAddBox(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Label string `json:"label"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	label := strings.TrimSpace(req.Label)
	if !registry.ValidTunnelName(label) {
		jsonError(w, http.StatusBadRequest,
			"invalid box label — 1-32 characters of a-z, 0-9 and hyphen")
		return
	}
	plaintext, hash, err := mintFleetToken()
	if err != nil {
		log.Printf("console: fleet add-box %s/%s: mint token: %v", acct.Sqid, fleet.Name, err)
		jsonError(w, http.StatusInternalServerError, "could not mint a token — try again")
		return
	}
	// The fleet is already proven to exist (apiFleet), so the only reachable
	// failure from here is AddFleetBox's own uniqueness guard: an ACTIVE box
	// already registered under this label.
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: fleet.Name, Label: label, TokenHash: hash, Status: "active"}); err != nil {
		jsonError(w, http.StatusConflict, "fleet "+fleet.Name+" already has an active box "+label)
		return
	}
	s.audit(acct, fleet.Name, addr, "fleet-add-box", "added box "+label+" to fleet "+fleet.Name+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{"label": label, "token": plaintext})
}

// handleFleetRotateBox answers `carlos fleets rotate-token`: a fresh token
// for a box that already exists, its hash replacing the stored one.
//
// ROTATION IS NOT REVOCATION. It refuses the box's NEXT dial-in attempt with
// the OLD token — the edge's tunnel listener checks a presented token's hash
// against the registry on every new connection, and the old hash simply
// stops matching once this write lands (spec's "Edge: dynamic fleet
// channels", within the console's usual convergence window; carried from
// Task 3's own rotation contract for the platform's own tunnel clients). It
// does NOT evict a channel that is already connected: a box mid-session
// keeps talking on the connection it already holds, because rotation only
// changes what is checked when a NEW connection is authenticated. A box
// whose credential may be compromised needs DETACH (handleAPIFleetDetachBox),
// which the edge honours by closing the live channel outright — rotation
// alone is the wrong tool for "get this box off the network right now".
func (s *Server) handleAPIFleetRotateBox(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct{}
	if !readJSON(w, r, &req) {
		return
	}
	label := r.PathValue("label")
	box, err := findFleetBox(reg, fleet.Name, label)
	if err != nil {
		log.Printf("console: fleet rotate %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not read the box")
		return
	}
	if box == nil {
		jsonError(w, http.StatusNotFound, "no such box")
		return
	}
	plaintext, hash, err := mintFleetToken()
	if err != nil {
		log.Printf("console: fleet rotate %s/%s/%s: mint token: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not mint a token — try again")
		return
	}
	if err := reg.SetFleetBoxToken(fleet.Name, label, hash); err != nil {
		log.Printf("console: fleet rotate %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not rotate the token — try again")
		return
	}
	s.audit(acct, fleet.Name, addr, "fleet-rotate-box",
		"rotated the token for "+fleet.Name+"/"+label+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{"token": plaintext})
}

// handleFleetDetachBox answers `carlos fleets detach-box`: flips a box to
// "detached", which the edge treats as an outright refusal (a dial-in is
// refused, and — unlike rotation — an already-connected channel is closed).
// This is the hard revocation rotation is not.
func (s *Server) handleAPIFleetDetachBox(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct{}
	if !readJSON(w, r, &req) {
		return
	}
	label := r.PathValue("label")
	box, err := findFleetBox(reg, fleet.Name, label)
	if err != nil {
		log.Printf("console: fleet detach %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not read the box")
		return
	}
	if box == nil {
		jsonError(w, http.StatusNotFound, "no such box")
		return
	}
	if err := reg.SetFleetBoxStatus(fleet.Name, label, "detached"); err != nil {
		log.Printf("console: fleet detach %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not detach the box — try again")
		return
	}
	s.audit(acct, fleet.Name, addr, "fleet-detach-box", "detached "+fleet.Name+"/"+label+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{})
}

// handleAPIPlace answers `carlos apps place`: repoints where an app's routes
// (and its already-provisioned instances) should run. target "" clears
// placement back to platform-served/unconstrained; any other value must
// parse as "fleet/<name>" (registry.FleetPlacement) naming a fleet the
// CALLER'S OWN account owns — placing onto another account's fleet is
// refused with the same byte-identical 404 apiFleet gives an unowned one,
// since fleet names are a flat, cross-account namespace (see this file's
// package doc comment).
//
// THE TRIPWIRE this handler exists to close: placement is stored in
// Route.Region (SetPlacement) AND, separately, in every one of the app's
// already-provisioned instance records' Region field
// (provision.SetRecordRegion) — both are read by provision.Reconcile's
// filter (rec.Region != cfg.Region) on a fleet box running
// CARLOS_REGION=fleet/<name>. Stamping routes alone would repoint where a
// BRAND NEW instance provisions but leave every instance that already
// exists filed under its old region forever — silently exempt from a
// placement change the caller was just told succeeded. Both writes happen
// here, in this order (routes, then records); a console with no deployment
// bucket configured (cfg.Releases == nil) refuses the whole request rather
// than silently doing the routes-only half.
func (s *Server) handleAPIPlace(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	if s.cfg.Releases == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"no deployment bucket on this host — placement needs it to stamp this app's instances")
		return
	}
	var req struct {
		Target string `json:"target"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	target := strings.TrimSpace(req.Target)

	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: place %s/%s: open registry: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, "could not reach the registry")
		return
	}

	if target != "" {
		fleetName, validShape := registry.FleetPlacement(target)
		if !validShape {
			jsonError(w, http.StatusBadRequest, `invalid target — want "" or "fleet/<name>"`)
			return
		}
		f, err := reg.GetFleet(fleetName)
		if err != nil {
			log.Printf("console: place %s/%s: get fleet %s: %v", acct.Sqid, app, fleetName, err)
			jsonError(w, http.StatusInternalServerError, "could not check the fleet")
			return
		}
		if f == nil || f.Account != acct.Sqid {
			// Unknown and not-yours are the same refusal everywhere else in
			// this file (apiFleet); place's target check is no exception —
			// this door must not become a way to learn which fleet names
			// exist in someone else's account.
			http.NotFound(w, r)
			return
		}
	}

	routes, err := reg.List()
	if err != nil {
		log.Printf("console: place %s/%s: list routes: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the app's routes — try again")
		return
	}
	for _, rt := range routes {
		if rt.Account != acct.Sqid || rt.App != app {
			continue
		}
		if err := reg.SetPlacement(rt.Host, target); err != nil {
			log.Printf("console: place %s/%s: set placement on %s: %v", acct.Sqid, app, rt.Host, err)
			jsonError(w, http.StatusBadGateway, "could not update every route — try again")
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	prefix := provision.RecordsPrefix(acct.Sqid, app)
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: place %s/%s: list instances: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not update this app's instances — try again")
		return
	}
	for _, key := range keys {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok || rest == "" || strings.Contains(rest, "/") {
			continue // not a record at this level
		}
		host, ok := strings.CutSuffix(rest, ".json")
		if !ok || host == "" {
			continue
		}
		if err := provision.SetRecordRegion(ctx, s.cfg.Releases, acct.Sqid, app, host, target); err != nil {
			log.Printf("console: place %s/%s: stamp instance %s: %v", acct.Sqid, app, host, err)
			jsonError(w, http.StatusBadGateway, "could not update every instance — try again")
			return
		}
	}

	detail := "cleared placement for " + app + " (cli)"
	if target != "" {
		detail = "placed " + app + " on " + target + " (cli)"
	}
	s.audit(acct, app, addr, "place", detail)
	writeJSON(w, http.StatusOK, map[string]any{})
}
