package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// edgeRulesBodyLimit caps a PUT body: 32 headers and 16 paths of at most
// 128 bytes each, JSON-quoted, fit with room to spare.
const edgeRulesBodyLimit = 16 << 10

// edgeRulesObjectMax caps the GET's read of the stored object. Any writer
// under the app's prefix can store it, so it is read through this cap, never
// whole, and a larger object answers as one that does not parse.
const edgeRulesObjectMax = 64 << 10

// The door's words, each named by its approved copy id (copy record
// docs/superpowers/plans/2026-12-04-edge-reserved-rules-copy.md, ER-22 and
// ER-24 to ER-26). edgeRulesAuditDetail fills the {headers} and {paths}
// words.
const (
	// api.reserved.ownerOnly
	msgEdgeRulesOwnerOnly = "only an account owner can read or change an app's reserved headers and private paths"
	// audit.reserved.set
	auditEdgeRulesSet = "set reserved headers to {headers}, private paths to {paths} and CDN address headers to {cdn} (cli)"
	// audit.reserved.cdnPassed
	auditEdgeRulesCDNPassed = "passed"
	// audit.reserved.cdnRemoved
	auditEdgeRulesCDNRemoved = "removed"
	// audit.reserved.clear
	auditEdgeRulesClear = "removed all reserved headers and private paths, and stopped passing CDN address headers (cli)"
	// audit.reserved.none
	auditEdgeRulesNone = "none"
	// api.reserved.fleet
	msgEdgeRulesFleet = "{app} runs on a fleet, and reserved headers, private paths and CDN address headers don't work on fleets yet"
)

// errEdgeRulesOnFleet is the PUT's refusal of rules for an app with an
// instance on a fleet (edgeRulesOnFleet), answered in msgEdgeRulesFleet.
var errEdgeRulesOnFleet = errors.New("console: edge rules: the app has an instance on a fleet")

// edgeRulesOnFleet reports whether app runs on one of the account's fleets.
// Fleet boxes do not read edge rules in v1 (R2 dispositions C2), so rules
// set for such an app would not hold there. Two representations count:
//
//   - an instance record, not retired, whose region is a fleet placement
//     (registry.FleetPlacement), read as the copies door reads them
//     (placeRecords);
//   - the app's placement as appPlacement reads it (Astra R3 P1-5): the
//     store's column, else the app's own non-forward registry rows, which
//     is all an instance placed by an older build carries. A forward row is
//     skipped there (legacyFleetFromRoutes), and a born-HA app has none.
//
// A console with no registry has no rows to read, so it reads the stored
// column alone, as sizeAppPlacement does (Astra R4 P1-5): an app placed on a
// fleet before its first instance exists is refused there too.
func (s *Server) edgeRulesOnFleet(ctx context.Context, acct *Account, app string) (bool, error) {
	recs, err := placeRecords(ctx, s.cfg.Releases, provision.JudgeFrom(ctx), acct.Sqid, app)
	if err != nil {
		return false, err
	}
	for _, rec := range recs {
		if _, onFleet := registry.FleetPlacement(rec.Region); onFleet && !rec.Retired {
			return true, nil
		}
	}
	var placed string
	if s.cfg.Registry == "" {
		placed, err = s.store.AppPlacement(acct.ID, app)
	} else {
		var reg consoleRegistry
		if reg, err = openRegistry(s.cfg.Registry); err == nil {
			placed, err = s.appPlacementContext(ctx, reg, acct, app)
		}
	}
	if err != nil {
		return false, err
	}
	_, onFleet := registry.FleetPlacement(placed)
	return onFleet, nil
}

// edgeRulesGate is telemetryGate, refusing in the edge rules' own words:
// the same instance gate and owner rule, so what an app reserves is the
// owner's, as its telemetry settings are.
func (s *Server) edgeRulesGate(w http.ResponseWriter, r *http.Request) (string, *Account, string, bool) {
	return s.ownerGateSaying(w, r, msgEdgeRulesOwnerOnly)
}

// edgeRulesAuditDetail is the audit row for a stored setting n: the clear
// sentence when both lists are empty, else both lists, ", " between
// entries (as the other audit rows that list things write them) and
// "none" for an empty one. The words are filled in one pass, so an entry
// is never read as a {name} word.
func edgeRulesAuditDetail(n edgerules.Rules) string {
	if n.Empty() {
		return auditEdgeRulesClear
	}
	list := func(xs []string) string {
		if len(xs) == 0 {
			return auditEdgeRulesNone
		}
		return strings.Join(xs, ", ")
	}
	cdn := auditEdgeRulesCDNRemoved
	if n.CDNClientIP {
		cdn = auditEdgeRulesCDNPassed
	}
	return strings.NewReplacer("{headers}", list(n.Headers), "{paths}", list(n.Paths), "{cdn}", cdn).Replace(auditEdgeRulesSet)
}

// handleAPIEdgeRulesGet answers an app's edge rules (#1689) as stored, with
// the object's ETag for the PUT's If-Match. An absent object is the empty
// setting with no ETag, which a create (If-None-Match: *) answers. Gated
// as the PUT is (edgeRulesGate): what an app reserves is the owner's.
//
// A stored object that does not parse (another writer can write under the
// app's prefix, spec §1 B4), or whose stored form is not valid (the host's
// own check, edgerules.NormalizeValid), is not shown: it answers 502 with
// the error, and the ETag still, so the owner can replace it. The CLI
// says so in its own approved words rather than relaying Parse's. An object
// over edgeRulesObjectMax is read no further and answers the same way.
func (s *Server) handleAPIEdgeRulesGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.edgeRulesGate(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	b, etag, tooBig, err := readEdgeRulesObject(ctx, s.cfg.Releases, edgerules.Key(acct.Sqid, app))
	if errors.Is(err, os.ErrNotExist) {
		writeJSON(w, http.StatusOK, edgerules.Normalize(edgerules.Rules{}))
		return
	}
	if err != nil {
		log.Printf("console: api edge-rules read %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
		return
	}
	w.Header().Set("ETag", etag)
	if tooBig {
		log.Printf("console: api edge-rules %s/%s: stored object over %d bytes", acct.Sqid, app, edgeRulesObjectMax)
		jsonError(w, http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
		return
	}
	rules, err := edgerules.Parse(b)
	if err == nil {
		// The host checks the stored form too (edgerules.NormalizeValid),
		// and keeps its old row for an object that fails it: shown valid
		// here, it would be rules no box applies.
		_, err = edgerules.NormalizeValid(rules)
	}
	if err != nil {
		// %q: the error holds a stored entry as written, which any writer
		// under the app's prefix chooses, control bytes included.
		log.Printf("console: api edge-rules %s/%s: stored object: %q", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, err.Error())
		return
	}
	if rules.Headers == nil {
		rules.Headers = []string{}
	}
	if rules.Paths == nil {
		rules.Paths = []string{}
	}
	writeJSON(w, http.StatusOK, rules)
}

// handleAPIEdgeRulesPut replaces an app's edge rules: compare-and-swap on
// the object's ETag, If-Match to replace or If-None-Match: * to create, and
// 428 with neither, so two edits never silently overwrite each other. A
// missing list is an empty one (the CLI merges client-side and sends both),
// and an empty body is the empty setting (readEdgeRulesBody). Clearing
// writes the empty object
// and never deletes it: some store roles may not delete, and an empty
// object reads as an absent one at the host.
//
// What is checked is what is stored (Normalize, then Valid): lower-casing
// can lengthen a non-ASCII path past the byte limit, and the host would
// then refuse the object it reads.
//
// If-Match: * is refused as no precondition at all (428): the store would
// read it as "replace whatever is there", which is the silent overwrite
// the compare exists to stop. A successful write is audited
// (edgeRulesAuditDetail), after the store took it.
func (s *Server) handleAPIEdgeRulesPut(w http.ResponseWriter, r *http.Request) {
	// The app this request is for: its lifetime and link, read by the gate
	// in the read that admits it and applies the door's linked policy
	// (withAppAdmission). The write below checks them again under the app
	// lock (appSettingMutationAs).
	var adm appAdmission
	r = withAppAdmission(r, &adm)
	principal, acct, app, ok := s.edgeRulesGate(w, r)
	if !ok {
		return
	}
	if s.edgeRulesGateHook != nil {
		s.edgeRulesGateHook(acct.Sqid, app)
	}
	want, ok := policyPrecondition(r)
	if !ok || want == "*" {
		jsonError(w, http.StatusPreconditionRequired, http.StatusText(http.StatusPreconditionRequired))
		return
	}
	body, ok := readEdgeRulesBody(w, r)
	if !ok {
		return
	}
	if body.Schema != 0 && body.Schema != edgerules.Schema {
		jsonError(w, http.StatusBadRequest, fmt.Errorf("%w: %d", edgerules.ErrSchema, body.Schema).Error())
		return
	}
	n := edgerules.Normalize(body)
	if err := edgerules.Valid(n); err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	raw, err := json.Marshal(n)
	if err != nil {
		log.Printf("console: api edge-rules %s/%s: marshal: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusInternalServerError, http.StatusText(http.StatusInternalServerError))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	var etag string
	var putErr error
	// The app's own setting, so written as the other setting writers write
	// theirs (appSettingMutationAs): under the app lock, and only while the
	// app is the one this request was admitted for (adm, taken by the gate
	// before the body was read). A PUT admitted just before a removal either lands
	// first (and goes with the app's other objects) or writes nothing, so no
	// rules object outlives its app or lands on a new app of the same name.
	// The compare-and-swap is inside, after the fleet check: rules (not a
	// clear) for an app with an instance on a fleet are refused, in the
	// approved words.
	err = s.appSettingMutationAs(ctx, acct, app, adm, "edge-rules", func(ctx context.Context) error {
		if !n.Empty() {
			onFleet, err := s.edgeRulesOnFleet(ctx, acct, app)
			if err != nil {
				return err
			}
			if onFleet {
				return errEdgeRulesOnFleet
			}
		}
		etag, putErr = s.cfg.Releases.Put(ctx, edgerules.Key(acct.Sqid, app), raw, want)
		return putErr
	})
	if errors.Is(err, errSettingAppGone) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, errEdgeRulesOnFleet) {
		jsonError(w, http.StatusConflict, strings.ReplaceAll(msgEdgeRulesFleet, "{app}", app))
		return
	}
	if errors.Is(putErr, release.ErrCASConflict) {
		jsonError(w, http.StatusPreconditionFailed, http.StatusText(http.StatusPreconditionFailed))
		return
	}
	if err != nil {
		log.Printf("console: api edge-rules write %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
		return
	}
	s.audit(acct, app, principal, "edge-rules", edgeRulesAuditDetail(n))
	w.Header().Set("ETag", etag)
	writeJSON(w, http.StatusOK, n)
}

// errEdgeRulesTrailing is readEdgeRulesBody's refusal of anything after the
// body's one JSON value: refuseJSONBody answers it as a malformed body.
var errEdgeRulesTrailing = errors.New("console: edge rules: data after the JSON value")

// errEdgeRulesNotObject is readEdgeRulesBody's refusal of a body that is
// not empty and not a JSON object (null among them): a malformed body.
var errEdgeRulesNotObject = errors.New("console: edge rules: the body is not a JSON object")

// readEdgeRulesBody reads the PUT's whole body under edgeRulesBodyLimit
// before anything is decided, so trailing data past the cap is refused as
// the cap, never ignored. No bytes at all is the empty setting, whatever the
// transport's framing (a chunked empty body as well as Content-Length: 0).
// Anything else must be exactly one JSON object and then the end of the body,
// decoded strictly: a misspelt list name must not read as an empty list,
// which would lift the rules it meant to set, and a valid setting followed
// by a second value or junk is not the setting the caller sent. ok=false
// means the refusal is written, in decodeJSONBody's words.
func readEdgeRulesBody(w http.ResponseWriter, r *http.Request) (edgerules.Rules, bool) {
	var body edgerules.Rules
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, edgeRulesBodyLimit))
	if err != nil {
		refuseJSONBody(w, err, true)
		return body, false
	}
	if len(raw) == 0 {
		return body, true
	}
	if !jsonContentType(w, r) {
		return body, false
	}
	// Only an object is a setting: null decodes into the empty one, and
	// would clear both lists for a client that sent an unset value.
	if v := bytes.TrimLeft(raw, " \t\r\n"); len(v) == 0 || v[0] != '{' {
		refuseJSONBody(w, errEdgeRulesNotObject, true)
		return body, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		refuseJSONBody(w, err, true)
		return body, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		refuseJSONBody(w, errEdgeRulesTrailing, true)
		return body, false
	}
	return body, true
}

// readEdgeRulesObject reads the app's stored edge rules through
// edgeRulesObjectMax: tooBig means the object is larger and was not kept
// whole. It is read once, through Open (release.OpenObjectStreaming: never
// a whole-object Get, which a store that cannot stream would fall back to),
// and only the capped prefix is kept. A store that streams with the
// object's ETag (S3, a prefix over it) names the version it streamed. One
// that streams with none (DirStore, whose ETag is the content's sha256) is
// hashed from the same stream, the rest of it read into the hash and not
// kept, as the store door does (internal/edge storedoor.go openGET), so the
// bytes and the ETag are always of the same version.
func readEdgeRulesObject(ctx context.Context, st release.Store, key string) (b []byte, etag string, tooBig bool, err error) {
	rc, etag, err := release.OpenObjectStreaming(ctx, st, key)
	if err != nil {
		return nil, "", false, err
	}
	defer rc.Close()
	var sum hash.Hash
	src := io.Reader(rc)
	if etag == "" {
		sum = sha256.New()
		src = io.TeeReader(rc, sum)
	}
	if b, err = io.ReadAll(io.LimitReader(src, edgeRulesObjectMax+1)); err != nil {
		return nil, "", false, err
	}
	if sum != nil {
		if _, err = io.Copy(sum, rc); err != nil {
			return nil, "", false, err
		}
		etag = hex.EncodeToString(sum.Sum(nil))
	}
	return b, etag, len(b) > edgeRulesObjectMax, nil
}
