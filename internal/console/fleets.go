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
//
// ONE HONEST EXCEPTION to that closed-probing posture: POST .../new's 409
// ("that name is taken") is unavoidably a cross-account existence oracle.
// Fleet names are that same flat, global namespace, and CreateFleet's
// insert-only uniqueness check (registry/fleets.go) has to answer "already
// exists" the same way whether the existing owner is you or a stranger —
// there is no way to make "is this name free" account-scoped when the
// thing being asked about is a single shared channel-identity namespace. No
// other door in this file leaks anything through it: the 409 says a name is
// taken, never by whom.
package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"regexp"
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

// bucketNameRe is the S3 bucket-name shape: 3-63 characters, lowercase
// letters/digits/dot/hyphen, starting and ending with a letter or digit.
// (The real S3 rules also forbid a few extra things — adjacent dots,
// IP-address-shaped names — that this simplified check does not chase;
// those still fail cleanly when the customer's tofu tries to use the
// bucket, which is a world away from THIS value's actual exposure: it ends
// up verbatim in a fleet box's env file, on hardware this console does not
// control, so a value that is not even bucket-name-shaped must never reach
// that far only to fail somewhere with no error message at all.)
var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// handleAPIFleetNew answers `carlos fleets create`: mints the account-owned
// fleet record. The data bucket is taken on trust that it already exists
// (customer tofu, spec §"Surfaces") — this door only checks its NAME is
// bucket-shaped and records it.
//
// CreateFleet (registry/fleets.go) is insert-only — ON CONFLICT DO NOTHING,
// RowsAffected is the atomic "did I win" answer — so there is no
// read-then-write window here for a second account to silently take over a
// name a first caller just created (an earlier revision of this handler did
// a GetFleet pre-check before UpsertFleet, which had exactly that race;
// CreateFleet replaces both calls with the one atomic one).
func (s *Server) handleAPIFleetNew(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	// The fleets namespace is flat and global with no delete door (see this
	// file's package doc comment) — the same "a claimed name is a permanent
	// row, not a pointer the next call overwrites" shape apps' create budget
	// exists for, so this spends the SAME scarce per-day budget
	// (handleAPICreateApp), not the ordinary per-minute write budget every
	// other fleet door here uses.
	if !s.cli.create.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests,
			"fleet creation limit reached for today — try again tomorrow")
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
	if !bucketNameRe.MatchString(bucket) {
		jsonError(w, http.StatusBadRequest,
			"invalid bucket name — 3-63 characters of lowercase letters, digits, dot and hyphen, "+
				"starting and ending with a letter or digit (S3 bucket-name shape)")
		return
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: fleet new %s/%s: open registry: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not reach the fleet registry")
		return
	}
	created, err := reg.CreateFleet(registry.Fleet{Name: name, Account: acct.Sqid, Bucket: bucket})
	if err != nil {
		log.Printf("console: fleet new %s/%s: %v", acct.Sqid, name, err)
		jsonError(w, http.StatusInternalServerError, "could not create the fleet — try again")
		return
	}
	if !created {
		jsonError(w, http.StatusConflict, "that name is taken")
		return
	}
	s.audit(acct, name, addr, "fleet-create", "created fleet "+name+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{
		"fleet": fleetView{Name: name, Bucket: bucket, Boxes: []fleetBoxView{}},
	})
}

// handleAPIFleetList answers `carlos fleets ls`: every fleet the caller's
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

// handleAPIFleetAddBox answers `carlos fleets add-box`: mints a box row and its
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
	// The fleet is already proven to exist (apiFleet), so AddFleetBox's own
	// "no fleet" case is unreachable here — but a tx/busy/disk failure is
	// not, and must not be rendered as the ordinary duplicate-box 409:
	// errors.Is against the sentinel is what tells the two apart, rather
	// than assuming every failure here is the uniqueness guard.
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: fleet.Name, Label: label, TokenHash: hash, Status: "active"}); err != nil {
		if errors.Is(err, registry.ErrFleetBoxActive) {
			jsonError(w, http.StatusConflict, "fleet "+fleet.Name+" already has an active box "+label)
			return
		}
		log.Printf("console: fleet add-box %s/%s/%s: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not add the box — try again")
		return
	}
	s.audit(acct, fleet.Name, addr, "fleet-add-box", "added box "+label+" to fleet "+fleet.Name+" (cli)")
	writeJSON(w, http.StatusOK, map[string]any{"label": label, "token": plaintext})
}

// handleAPIFleetRotateBox answers `carlos fleets rotate-token`: a fresh token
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

// handleAPIFleetDetachBox answers `carlos fleets detach-box`: flips a box to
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

// appPlacement reports an app's fleet placement target ("fleet/<name>"), or
// "" for none.
//
// 2026-08-06 ruling: the STORE's placement column (Store.AppPlacement) is
// consulted FIRST — the fact `carlos apps place` and `carlos apps create
// -place` both write (handleAPIPlace, handleAPICreateApp) — because it is
// the only source that exists the instant an app is placed with zero
// routes yet, which a route-derived reading structurally cannot answer (see
// the KNOWN LIMITATION this comment used to carry, below). Only when the
// store has never recorded a placement for this app (an app placed by an
// OLDER build, before this column existed, still carries its placement
// only in its routes) does this fall back to the original route-derived
// reading: handleAPIPlace stamps every one of an app's routes with the SAME
// target in one call, so by construction they are uniform once placed, and
// the first fleet-shaped Region found among them is authoritative.
//
// The one caller outside this file is handleAPIInstanceCreate
// (apiinstances.go): a fleet-placed app's NEW instances must inherit its
// placement uniformly (spec's "one flag on the app, all its instances
// follow") rather than trusting whatever region a create request's body
// happens to send — see handleAPIPlace's doc comment for why that
// inheritance has to be a separate mechanism from the route/record stamping
// below, not the same one.
func (s *Server) appPlacement(reg *registry.Registry, acct *Account, app string) (string, error) {
	stored, err := s.store.AppPlacement(acct.ID, app)
	if err != nil {
		return "", err
	}
	if stored != "" {
		return stored, nil
	}
	// Fallback: route-derived placement, for an app placed before the store
	// column existed (see the doc comment above).
	routes, err := reg.List()
	if err != nil {
		return "", err
	}
	for _, rt := range routes {
		if rt.Account != acct.Sqid || rt.App != app {
			continue
		}
		if _, ok := registry.FleetPlacement(rt.Region); ok {
			return rt.Region, nil
		}
	}
	return "", nil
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
// CARLOS_REGION=fleet/<name>. Stamping routes here does NOT, by itself,
// repoint where a NEW instance provisions — instance-create validates its
// Region from the REQUEST BODY (handleAPIInstanceCreate, apiinstances.go),
// and provision.ValidRegion's shape (no "/") would refuse a "fleet/<name>"
// value outright if it somehow arrived that way. A new instance inheriting
// placement is a SEPARATE mechanism (appPlacement, below, consulted by
// handleAPIInstanceCreate directly) — spec's "one flag on the app, all its
// instances follow". What THIS handler's record write closes is the gap
// that inheritance cannot: every instance that ALREADY EXISTS at the moment
// placement changes. Inheritance only ever applies going forward, at
// create time, so without the write below an already-provisioned record
// would stay filed under its old region forever — silently exempt from a
// placement change the caller was just told succeeded.
//
// ORDER MATTERS: routes are stamped BEFORE records, never the reverse.
// provision.Reconcile's adoption pass (reconcile.go:265) retires a route
// whose Region no longer matches what it minted the route from; a
// records-first ordering would open a window in which a reconcile pass —
// running concurrently, on either the OLD or the NEW fleet's box — could
// see a record already repointed to the new target while the route still
// names the old one, and read that route as no longer wanted, deleting a
// route that is still live. Stamping routes first means the route is
// always ahead of (or equal to) any record a concurrent reconcile pass
// would compare it against, never behind.
//
// A console with no deployment bucket configured (cfg.Releases == nil)
// refuses the whole request rather than silently doing the routes-only
// half.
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

	// The store-of-record write (2026-08-06 ruling): appPlacement consults
	// THIS before it ever walks a route. It has to land before routes/records
	// are stamped below, not after — the same "never observe an app in a
	// getting-placed state that some OTHER path already trusts" reasoning
	// the ORDER MATTERS paragraph below applies to routes-before-records, one
	// step earlier: a concurrent instance-create must never inherit a target
	// this request has not actually committed to.
	if err := s.store.SetAppPlacement(acct.ID, app, target); err != nil {
		log.Printf("console: place %s/%s: set placement: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, "could not record placement — try again")
		return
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
