// The store door: release.Store spoken over HTTPS on the edge's reserved
// tunnel hostname, so a fleet box needs no AWS credentials on the platform's
// deployment bucket at all (spec 2026-08-11-fleet-api-surface-design.md,
// F1-F4; issue #73).
//
// One mechanism, not N endpoints: the five Store operations, authenticated
// per request by the credential the box already holds (its fleet tunnel
// token, verified through TunnelHub.VerifyDynamic — the same hash table
// detach/rotate already converge in seconds), and ACL'd server-side from the
// fleet's registry row. The box's own loops — adoption, fast-converge,
// config, status, metrics, bindings — run unchanged against the client half
// (Task 3).
//
// Everything a caller is not entitled to is a byte-identical 404: wrong
// token, static (non-fleet) name, another tenant's key, a key that does not
// exist, a key shaped like a traversal. The keyspace must never be an
// oracle, so no response distinguishes them, and no refusal ever costs more
// than one constant-time verify. The one exception is an absent key of two
// shapes the caller may read, its own app policy or its own app's edge rules,
// whose 404 says so (aclRead, storeAbsentHeader): that tells the caller
// nothing about a key it is not entitled to.
package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

const (
	// storeDoorPrefix is what edge.go routes to this handler on the reserved
	// tunnel hostname; /register (the tunnel handshake) stays with the hub.
	storeDoorPrefix   = "/store/"
	storeObjectPrefix = "/store/o/"
	storeListPath     = "/store/list"
	storeDirsPath     = "/store/dirs"
	// storeETagsPath is the policy ETag listing (serveETagListing).
	storeETagsPath = "/store/etags"

	// storeAbsentHeader marks the one 404 that means "absent" rather than
	// "refused": a GET of a key that appPolicyRead or edgeRulesRead names and
	// the store does not have. internal/fleetapi reads it under the same name.
	storeAbsentHeader = "Carlos-Store-Absent"

	// storeMarksHeader says, on every 2xx object answer to an authenticated
	// box (markCapable), that this door marks the absence of the box's own
	// edge-rules keys. A box that has seen it knows an unmarked 404 on such
	// a key is a refusal, not an old hub's absence (#1689, internal/fleetapi
	// reads it under the same name). Never on a refusal or a 404, so it
	// tells a caller nothing a 2xx did not already.
	storeMarksHeader = "Carlos-Store-Marks"
	storeMarksValue  = "edge-rules"

	// maxStoreKeyBytes is the pre-ACL key ceiling (spec: keys >1024 bytes are
	// refused before the ACL runs). S3's own limit.
	maxStoreKeyBytes = 1024
	// maxStoreBodyBytes bounds one PUT. Everything a box may write lives
	// under fleets/<own>/ — heartbeats, metrics, alerts, bindings, shipped
	// logs — none of which approach this; the ceiling exists so a
	// compromised box cannot make the edge buffer arbitrary memory.
	maxStoreBodyBytes = 32 << 20

	// The 2026-11-03 sophie OOM came from repeated 483 MB fleet GETs.
	maxStoreGETsPerBox     = 2
	maxStoreGETsPerAccount = 4
	maxStoreGETs           = 8
	smallGETBypass         = 1 << 20
	storeGETWriteTimeout   = 60 * time.Second
	storeGETRetry          = "5"
	maxStoreGETBuffer      = release.PutFromFallbackMax
)

// storeDoor serves release.Store over HTTPS for fleet boxes (spec F1-F4).
//
// It holds the deployment-store handle the edge ALREADY has (EnableStatic's,
// shared with the static and status serving classes) — never a second S3
// client, and never anything the request can influence: no client-supplied
// AWS header is read, and no bucket identity is ever exposed (F8: artifact
// bytes stream through the edge rather than being redirected to a presigned
// URL).
type storeDoor struct {
	hub   *TunnelHub    // VerifyDynamic: the one auth path, called once per request
	store release.Store // the deployment bucket, edge's own handle
	// fleetAccount maps an authenticated fleet name to its owning account's
	// sqid — the whole basis of the read ACL. Backed by the edge's
	// reload-time snapshot (Edge.fleetAccount), refreshed on the same pass
	// that feeds the hub's FleetChannelAuth table, so a fleet's identity and
	// its credentials can never come from two different reads of the
	// registry.
	fleetAccount func(fleet string) (sqid string, ok bool)

	getMu                  sync.Mutex
	gets                   map[storeGETIdentity]int
	getTotal               int
	getAccounts            map[string]int
	getDeadlineUnsupported sync.Once

	// claims folds the claim bodies serveClaimListing scopes by
	// (claimOwnerCache). The zero value is ready.
	claims claimOwnerCache
}

type storeGETIdentity struct {
	sqid, fleet, channel string
}

func (d *storeDoor) acquireGET(id storeGETIdentity) bool {
	d.getMu.Lock()
	defer d.getMu.Unlock()
	if d.getTotal >= maxStoreGETs || d.gets[id] >= maxStoreGETsPerBox || d.getAccounts[id.sqid] >= maxStoreGETsPerAccount {
		return false
	}
	if d.gets == nil {
		d.gets = make(map[storeGETIdentity]int)
	}
	if d.getAccounts == nil {
		d.getAccounts = make(map[string]int)
	}
	d.getAccounts[id.sqid]++
	d.gets[id]++
	d.getTotal++
	return true
}

func (d *storeDoor) releaseGET(id storeGETIdentity) {
	d.getMu.Lock()
	defer d.getMu.Unlock()
	d.getAccounts[id.sqid]--
	if d.getAccounts[id.sqid] == 0 {
		delete(d.getAccounts, id.sqid)
	}
	d.getTotal--
	d.gets[id]--
	if d.gets[id] == 0 {
		delete(d.gets, id)
	}
}

// ServeHTTP is the whole door. The order is load-bearing:
//
//  1. auth — exactly once, before anything else, for every path and method;
//  2. fleet → account (the ACL's identity);
//  3. key canonicalization (traversal, empty segments, oversize);
//  4. the ACL;
//  5. only then the request's own well-formedness (a PUT's precondition) and
//     the store.
//
// Steps 1-4 all answer http.NotFound, so a caller cannot learn from a
// response which of them refused it — in particular a 400 for a missing
// precondition is only ever reachable on a key this fleet may actually
// write, never as a probe for whether such a key exists.
//
// The CAS mapping onto release.Store's contract (store.go), exactly:
//
//	If-None-Match: *   → Put(ifMatch: "")      create-only
//	If-Match: <etag>   → Put(ifMatch: <etag>)  replace-only
//	neither            → 400 (there is no unconditional Put in the contract)
//	ErrCASConflict     → 412
//	Get not-found      → 404 (os.ErrNotExist-wrapped, per the contract)
//	Delete             → 204, always, for an in-scope key (idempotent)
//
// Etags are opaque strings on this wire, passed through in both directions
// exactly as the backing store produced them (DirStore's bare sha256 hex,
// S3's quoted tag): the door never parses or rewrites one, so the client's
// If-Match always carries the same bytes its Get was handed.
func (d *storeDoor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Auth, once. Same two headers as the tunnel dial (F1), same table (F2):
	// only fleet channels ("<fleet>/<label>") can pass — VerifyDynamic
	// refuses slash-less static names outright, so a CARLOS_TUNNEL_CLIENTS
	// credential can never open this door. The token is never logged, never
	// echoed, and never compared in the clear.
	name := r.Header.Get("Carlos-Tunnel-Name")
	token, hasBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if name == "" || !hasBearer {
		http.NotFound(w, r)
		return
	}
	// A link's channel (linked deployments spec §6.2) is never a fleet box:
	// refused here by name, before any credential or tenancy is read, as
	// well as by VerifyDynamic. Same 404 as every other refusal.
	if _, isLink := registry.LinkOfChannel(name); isLink {
		http.NotFound(w, r)
		return
	}
	fleet, ok := d.hub.VerifyDynamic(name, token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	sqid, ok := d.fleetAccount(fleet)
	if !ok || sqid == "" {
		// Authenticated, but the fleet's registry row is not in the edge's
		// current snapshot (a fleet deleted between reloads, or a hub whose
		// auth table was set by hand). No identity, no ACL, no answer.
		http.NotFound(w, r)
		return
	}
	switch {
	case strings.HasPrefix(r.URL.Path, storeObjectPrefix):
		d.serveObject(w, r, sqid, fleet, strings.TrimPrefix(r.URL.Path, storeObjectPrefix))
	case r.URL.Path == storeListPath:
		d.serveListing(w, r, sqid, fleet, false)
	case r.URL.Path == storeDirsPath:
		d.serveListing(w, r, sqid, fleet, true)
	case r.URL.Path == storeETagsPath:
		d.serveETagListing(w, r, sqid, fleet)
	default:
		http.NotFound(w, r)
	}
}

// serveObject is Get/Put/Delete on one key. rawKey is the path remainder,
// already percent-decoded by net/http — which is exactly what must be
// canonicalized: an encoded "%2e%2e" arrives here as a real ".." segment.
func (d *storeDoor) serveObject(w http.ResponseWriter, r *http.Request, sqid, fleet, rawKey string) {
	key, ok := canonicalKey(rawKey)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		if strings.HasPrefix(key, domains.ClaimsPrefix) {
			d.serveClaim(w, r, sqid, key)
			return
		}
		if !aclRead(sqid, fleet, key) {
			http.NotFound(w, r)
			return
		}
		body, etag, size, err := d.openGET(ctx, key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// Byte-identical to every refusal above, except for a policy
				// or edge-rules key the box may read: there the store's
				// "absent" is marked, so the box can tell "no policy" or "no
				// rules" from a refusal (aclRead, edgeRulesRead).
				if appPolicyRead(sqid, key) || edgeRulesRead(sqid, key) {
					w.Header().Set(storeAbsentHeader, "1")
				}
				http.NotFound(w, r)
				return
			}
			d.storeFailed(w, r, "get", key, err)
			return
		}
		defer body.Close()
		var dst io.Writer = w
		var src io.Reader = body
		if size < 0 || size > smallGETBypass {
			id := storeGETIdentity{sqid, fleet, r.Header.Get("Carlos-Tunnel-Name")}
			if !d.acquireGET(id) {
				w.Header().Set("Retry-After", storeGETRetry)
				http.Error(w, http.StatusText(http.StatusTooManyRequests), http.StatusTooManyRequests)
				return
			}
			defer d.releaseGET(id)
			rc := http.NewResponseController(w)
			defer rc.SetWriteDeadline(time.Time{})
			dst = &storeGETWriter{writer: w, controller: rc, door: d}
			src = struct{ io.Reader }{body}
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		if size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		}
		markCapable(w)
		w.WriteHeader(http.StatusOK)
		if _, err := io.Copy(dst, src); err != nil {
			// Abort an incomplete response, including one with no length.
			// net/http suppresses logging for ErrAbortHandler.
			panic(http.ErrAbortHandler)
		}
	case http.MethodPut:
		if !aclWrite(sqid, fleet, key) {
			http.NotFound(w, r)
			return
		}
		// Precondition parsing is AFTER the ACL on purpose: a 400 here must
		// never be reachable for a key the caller may not write, or the
		// difference between 400 and 404 would map the keyspace.
		ifMatch, ok := putPrecondition(r)
		if !ok {
			http.Error(w, "want If-Match: <etag> or If-None-Match: *", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStoreBodyBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}
		etag, err := d.store.Put(ctx, key, body, ifMatch)
		if err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				// The client maps this back to release.ErrCASConflict, so a
				// heartbeat or binding takeover keeps its exact semantics
				// through the proxy (F4).
				http.Error(w, "precondition failed", http.StatusPreconditionFailed)
				return
			}
			d.storeFailed(w, r, "put", key, err)
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
		}
		markCapable(w)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		if !aclWrite(sqid, fleet, key) {
			http.NotFound(w, r)
			return
		}
		if err := d.store.Delete(ctx, key); err != nil {
			d.storeFailed(w, r, "delete", key, err)
			return
		}
		markCapable(w)
		w.WriteHeader(http.StatusNoContent) // idempotent, per the Store contract
	default:
		http.NotFound(w, r)
	}
}

// markCapable sets storeMarksHeader on a 2xx object answer about to be
// written. Every caller is past auth and the ACL, and calls it only on its
// success path, so no refusal or 404 ever carries it.
func markCapable(w http.ResponseWriter) {
	w.Header().Set(storeMarksHeader, storeMarksValue)
}

type storeGETWriter struct {
	writer      io.Writer
	controller  *http.ResponseController
	door        *storeDoor
	unsupported bool
}

func (w *storeGETWriter) Write(p []byte) (int, error) {
	if !w.unsupported {
		if err := w.controller.SetWriteDeadline(time.Now().Add(storeGETWriteTimeout)); err != nil {
			if !errors.Is(err, http.ErrNotSupported) {
				return 0, err
			}
			w.unsupported = true
			w.door.getDeadlineUnsupported.Do(func() {
				slog.Debug("edge: store door: response writer does not support write deadlines")
			})
		}
	}
	return w.writer.Write(p)
}

func (d *storeDoor) openGET(ctx context.Context, key string) (io.ReadCloser, string, int64, error) {
	body, etag, err := release.OpenObjectStreaming(ctx, d.store, key)
	if errors.Is(err, errors.ErrUnsupported) {
		// Legacy stores expose no bounded Get: check the returned body before
		// serving it. Production stores implement Opener and never come here.
		b, tag, getErr := d.store.Get(ctx, key)
		if getErr != nil {
			return nil, "", 0, getErr
		}
		if len(b) > maxStoreGETBuffer {
			return nil, "", 0, fmt.Errorf("object exceeds buffered GET limit of %d bytes", maxStoreGETBuffer)
		}
		return io.NopCloser(bytes.NewReader(b)), tag, int64(len(b)), nil
	}
	if err != nil {
		return nil, "", 0, err
	}
	size := int64(-1)
	if sized, ok := body.(interface{ Size() int64 }); ok {
		size = sized.Size()
	}
	if f, ok := body.(*os.File); ok {
		info, statErr := f.Stat()
		if statErr != nil {
			f.Close()
			return nil, "", 0, statErr
		}
		size = info.Size()
		if etag == "" {
			// DirStore.Get uses the content hash as its CAS tag. Hash the
			// opened inode, then rewind it, keeping memory bounded.
			hash := sha256.New()
			if _, err = io.Copy(hash, f); err == nil {
				_, err = f.Seek(0, io.SeekStart)
			}
			if err != nil {
				f.Close()
				return nil, "", 0, err
			}
			etag = fmt.Sprintf("%x", hash.Sum(nil))
		}
	}
	return body, etag, size, nil
}

// serveListing is List (dirs=false) and ListDirs (dirs=true). The requested
// prefix is scope-MAPPED rather than merely checked (aclListScope): a caller
// asking for "apps/" gets its own account's subtree, which is what lets an
// unmodified release.Store caller work through the door. Every returned entry
// is then re-checked per tenant — aclRead for objects, aclDir for child
// prefixes — so the answer is in scope even if a future mapping rule is ever
// wrong, and so the one scope that IS shared (accounts/) can only ever answer
// with this caller's own record.
func (d *storeDoor) serveListing(w http.ResponseWriter, r *http.Request, sqid, fleet string, dirs bool) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	prefix, ok := canonicalPrefix(r.URL.Query().Get("prefix"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	scope, ok := aclListScope(sqid, fleet, prefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if scope == domains.ClaimsPrefix {
		d.serveClaimListing(w, r, sqid, dirs)
		return
	}
	out := []string{} // never null on the wire: an empty listing is []
	if dirs {
		got, err := d.store.ListDirs(r.Context(), scope)
		if err != nil {
			d.storeFailed(w, r, "listdirs", scope, err)
			return
		}
		for _, dir := range got {
			// Judged per TENANT, never "is it under the prefix we listed":
			// under the shared accounts/ scope that test is a tautology and
			// would enumerate every account on the platform (aclDir).
			if aclDir(sqid, fleet, dir) {
				out = append(out, dir)
			}
		}
	} else {
		got, err := d.store.List(r.Context(), scope)
		if err != nil {
			d.storeFailed(w, r, "list", scope, err)
			return
		}
		for _, key := range got {
			if aclRead(sqid, fleet, key) {
				out = append(out, key)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// keyETag is one /store/etags entry on the wire. internal/fleetapi decodes
// the same two fields.
type keyETag struct {
	Key  string `json:"key"`
	ETag string `json:"etag"`
}

// serveETagListing is GET /store/etags?prefix=<p>: the box's own account's
// operator policies with their ETags, sorted by key, [] when there are none.
//
// It exists for the request budget (instance sizes and egress spec §3a,
// Astra plan R3-4): a fleet box's policy backstop is one LIST, and it GETs
// only the policies whose ETag changed, so with nothing written a box costs
// one listing per pass and no GETs. A plain /store/list cannot serve that:
// it carries no ETags, and it refuses every control/ prefix.
//
// It is the one listing under control/, so it is narrow on purpose. It is
// policy-only: aclETagListScope maps exactly the policy root or the box's
// own account's policy directory, and every returned entry is re-checked per
// key with appPolicyRead, as serveListing re-checks with aclRead, so the
// answer is in scope even if the mapping were ever wrong. It is read-only:
// anything but GET is the bare 404, and nothing here writes. ETags pass
// through exactly as the backing store produced them, as Get's do, so a
// listed ETag compares equal to one a GET returned.
//
// A backing store that cannot list ETags gets the bare 404, the answer an
// older door gives, and a store failure is storeFailed's 502, never an empty
// listing a box would read as "no policies". The listing is account-scoped,
// so fleet plays no part in it.
func (d *storeDoor) serveETagListing(w http.ResponseWriter, r *http.Request, sqid, fleet string) {
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	prefix, ok := canonicalPrefix(r.URL.Query().Get("prefix"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	scope, ok := aclETagListScope(sqid, prefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	lister, ok := d.store.(release.ETagLister)
	if !ok {
		http.NotFound(w, r)
		return
	}
	got, err := lister.ListETags(r.Context(), scope)
	if err != nil {
		d.storeFailed(w, r, "listetags", scope, err)
		return
	}
	out := []keyETag{} // never null on the wire: an empty listing is []
	for _, ke := range got {
		if appPolicyRead(sqid, ke.Key) {
			out = append(out, keyETag{Key: ke.Key, ETag: ke.ETag})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// storeFailed answers a genuine backing-store failure. It is deliberately NOT
// folded into the 404 shape: a bucket outage that looked like "the object is
// gone" would make a box act on absence (a missing channel pointer, an empty
// listing) instead of retrying. It is no keyspace oracle either — it is only
// reachable once the key has already passed canonicalization and the ACL, so
// the caller learns nothing it was not already entitled to. The log line
// carries the key and the error; never the token, never the auth header.
func (d *storeDoor) storeFailed(w http.ResponseWriter, r *http.Request, op, key string, err error) {
	log.Printf("edge: store door: %s %s: %v", op, key, err)
	http.Error(w, "store error", http.StatusBadGateway)
}

// putPrecondition maps the request's conditional headers onto release.Store's
// ifMatch argument. The Store contract has no unconditional Put — "" is
// create-only (If-None-Match: *) and non-empty is replace-only — so a PUT
// carrying neither header is a client bug, refused rather than silently
// turned into a create. Both headers together is equally ill-defined.
// If-None-Match is honoured only as the literal "*": an etag list there would
// mean something this wire does not implement.
func putPrecondition(r *http.Request) (ifMatch string, ok bool) {
	im := strings.TrimSpace(r.Header.Get("If-Match"))
	inm := strings.TrimSpace(r.Header.Get("If-None-Match"))
	switch {
	case im != "" && inm != "":
		return "", false
	case inm == "*":
		return "", true
	case inm != "":
		return "", false
	case im != "":
		return im, true
	default:
		return "", false
	}
}

// canonicalKey is the pre-ACL gate: it refuses, rather than cleans, anything
// that could re-point a prefix — "..", "." and empty segments (which covers a
// leading "/", a trailing "/" and any "//"), an empty key, control bytes, and
// anything over maxStoreKeyBytes. Refusing rather than normalizing is the
// point: the ACL below is prefix-string exact, and a key that had to be
// rewritten to be safe is a key whose author meant something else.
//
// It runs BEFORE the ACL, so "apps/<own>/../<other>/x" never reaches a prefix
// comparison that would have approved its first segment.
func canonicalKey(raw string) (string, bool) {
	if raw == "" || len(raw) > maxStoreKeyBytes {
		return "", false
	}
	if strings.HasPrefix(raw, "/") || strings.HasSuffix(raw, "/") {
		return "", false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return "", false
		}
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	return raw, true
}

// canonicalPrefix is canonicalKey for a LISTING prefix: same refusals, except
// that a prefix may end in "/" (and usually does — "apps/", "fleets/pi/").
// The trailing slash is preserved, because aclListScope's mapping rules are
// exact string matches and "apps" must not be allowed to stand in for a
// prefix that would also match "appsomething/".
func canonicalPrefix(raw string) (string, bool) {
	if _, ok := canonicalKey(strings.TrimSuffix(raw, "/")); !ok {
		return "", false
	}
	return raw, true
}

// aclRead is the read half of F3, prefix-string exact against the
// authenticated fleet's own identity:
//
//	control/serial                    the convergence poll
//	bootstrap/carlos                  the sanctioned self-update path (F7);
//	                                  stays until update-platform-binary.sh
//	                                  is retired (spec §10)
//	control/layout.json               the fleet's layout intent (isolated-exec
//	                                  design §8.2) — see release.LayoutIntentKey()
//	control/system/<c>/<ch>.json      its platform channel pointer (system
//	                                  update spec §3) — see systemReadKey
//	bootstrap/router/<v>/<asset>      a mirrored platform artifact — see
//	                                  systemReadKey
//	accounts/<sqid>/**    its owning account's record — the manifest lives at
//	                      accounts/<sqid>/account.json (domains.AccountManifestKey),
//	                      NOT accounts/<sqid>.json: a box that cannot read it
//	                      sees an empty account set, and provision.Reconcile's
//	                      removal phase then retires every provisioned route on
//	                      the box (knownAccounts -> ParseRecordKey)
//	apps/<sqid>/**        its owning account's whole app estate
//	fleets/<fleet>/**     its own corner
//	releases/<sqid>/<app>/promoted/<version>
//	                      a promotion record of its owning account's
//	                      build — see promotionRecordRead
//	control/app-policy/<sqid>/<app>.json
//	                      its owning account's operator policy for one
//	                      app — see appPolicyRead
//
// domains/ is NOT here, and is served by its own two paths instead
// (serveClaim, serveClaimListing): a box lists its own account's claimed
// hostnames and no other account's (H5-M8), and reads only its own account's verified claims, with the person who made
// each one stripped out (#215).
//
// The fleets/<fleet>/** line is not in F3's enumeration and is not a
// widening of it: the fleet's own prefix is the only place it may WRITE, and
// every write on this wire is a CAS (read the etag, then Put with If-Match).
// A write scope you cannot read is a write scope you cannot use — the
// binding takeover guard and the heartbeat both read their own object first.
// It grants access to nothing beyond what aclWrite already grants, with one
// deliberate exception: a managed box's ready object, which the box reads
// and only the console writes (managedReadyObjectKey).
//
// control/layout.json is not in F3's enumeration either, and is granted for
// the same reason control/serial is: every box needs the fleet's layout
// intent to converge (isolated-exec design §8.2), and the object holds
// nothing more than a mode and a box label, never tenant data. Write stays
// console-only: aclWrite never answers true for it.
//
// domains/ was once readable here whole (#151), on the reasoning that a
// claim says no more than DNS does. It says more: who made it (a person's
// address), the account and app behind it, its path map, and names that do
// not resolve yet or that nobody has proved they control. Anyone can create
// an account and a fleet, so that was every tenant's claims for the asking.
// What a box actually needs is narrower. ReconcileAliases only ever
// materializes a claim whose route is a local route of the claim's own
// account, and a fleet box's routes are all its own account's, so those are
// the only bodies the door serves (serveClaim). It also needs to know which
// NAMES were claimed, whoever by, since a derived name yields to any claim
// on it; the listing was whole for that reason until H5-M8 cut it to the
// account's own claims (serveClaimListing says why that is safe). Write stays
// console-only: aclWrite never answers true for a domains/ key.
//
// A promotion record (settings spec §4.1, release.PromotionRecordKey) is
// granted because a box needs it and it holds nothing secret: it is the
// root-signed digest of one of the account's own builds, readable by anyone
// holding the public key it verifies under. HeldAuthorized reads it before
// staging a held release, and AuthorizedManifest before any install the
// settings add. Without the grant every record reads as absent through the
// door, so a build authorized by record alone could never stage on a fleet
// box, and one a legacy pointer still names would fall back to that
// pointer's weaker word. The grant is one object shape, not the prefix the
// records sit under: releases/ also holds the account's pointer digest
// marker, which a box has no use for. Listing is not granted (aclDir and
// aclListScope are unchanged), and write stays console-only: aclWrite never
// answers true for a releases/ key.
//
// An app's operator policy (instance sizes and egress spec §4.3,
// release.AppPolicyKey) is granted because the box converges from it: the
// private addresses the app's instances may reach and the sizes they run at.
// It is signed by the console and holds nothing about any other account. The
// grant is one object shape, the box's own account only (appPolicyRead),
// never the control/app-policy/ prefix. Plain listing is not granted (aclDir
// and aclListScope are unchanged); the one listing is serveETagListing's,
// policy-only. Write stays console-only: aclWrite never answers true for a
// policy key. Two 404s carry storeAbsentHeader. The first is a GET of a
// granted policy key that the store does not have: a box that read a
// refusal as absence would drop the app's policy, so it must be able to
// tell the two apart, and it may already read the key, so the mark is no
// oracle. The second is a GET of the box's own app edge rules
// (edgerules.Key, #1689) that the store does not have, for the same reason:
// a refusal read as absence would clear the app's rules. Edge rules need no
// grant of their own: they sit under apps/<sqid>/, which is already the
// box's (edgeRulesRead). Every 2xx object answer also carries
// storeMarksHeader, so a box learns this door marks absence at all and
// stops reading an unmarked edge-rules 404 as an old hub's.
//
// The seeds floor (seeds.FloorKey, fleet seeded create design §3.4) is
// granted because a fleet box must arm it before it can place a seed file:
// the agent syncs it to the box (syncLocalSeedsFloor), and root reads it
// for its floor guard (rootseedsfloor.go). It is one deployment-wide control object, the
// operator's protocol number and minimum release, with no account data in
// it. The grant is that one exact key, never a prefix of control/: listing
// is not granted (aclDir and aclListScope are unchanged), and write stays
// console-only: aclWrite never answers true for it.
func aclRead(sqid, fleet, key string) bool {
	if sqid == "" || fleet == "" {
		return false
	}
	switch key {
	case "control/serial", "bootstrap/carlos", release.LayoutIntentKey(), plans.MarkerKey(), seeds.FloorKey:
		return true
	}
	if systemReadKey(key) || promotionRecordRead(sqid, key) || appPolicyRead(sqid, key) {
		return true
	}
	return strings.HasPrefix(key, "accounts/"+sqid+"/") ||
		strings.HasPrefix(key, "apps/"+sqid+"/") ||
		strings.HasPrefix(key, "fleets/"+fleet+"/")
}

// promotionRecordRead is the one releases/ shape aclRead grants: exactly
// releases/<sqid>/<app>/promoted/<version>, five segments, the box's own
// account, and a valid app and version name (release.PromotionRecordKey's
// inputs). canonicalKey has already refused any "." or ".." segment.
func promotionRecordRead(sqid, key string) bool {
	seg := strings.Split(key, "/")
	return len(seg) == 5 && seg[0] == "releases" && seg[1] == sqid &&
		release.ValidApp(seg[2]) && seg[3] == "promoted" && release.ValidVersion(seg[4])
}

// appPolicyRead is the one control/app-policy/ shape aclRead grants:
// exactly release.AppPolicyKey(sqid, app), three segments under the prefix,
// the box's own account, and a valid app name. canonicalKey has already
// refused any "." or ".." segment.
func appPolicyRead(sqid, key string) bool {
	if sqid == "" {
		return false
	}
	file, ok := strings.CutPrefix(key, release.AppPolicyPrefix+sqid+"/")
	if !ok {
		return false
	}
	app, ok := strings.CutSuffix(file, ".json")
	return ok && release.ValidApp(app) && key == release.AppPolicyKey(sqid, app)
}

// edgeRulesRead is the one apps/ shape whose absence the door marks:
// exactly edgerules.Key(sqid, app), the box's own account and a valid app
// name. It grants nothing, since aclRead already grants all of apps/<sqid>/;
// it only names the key a box must be able to confirm absent, so a refusal
// never reads as "this app has no rules".
func edgeRulesRead(sqid, key string) bool {
	if sqid == "" {
		return false
	}
	acct, app, ok := edgerules.KeyFor(key)
	return ok && acct == sqid && key == edgerules.Key(sqid, app)
}

// systemReadKey is the two shapes the system-update spec (§3) grants every
// fleet box: its platform channel pointer and a mirrored platform artifact.
// Shapes, not prefixes — exactly three segments each, so nothing else that
// ever lands under control/ or bootstrap/ is readable by a box. Listing is
// not granted (aclDir is unchanged), and canonicalKey has already refused
// any "." or ".." segment before this runs.
func systemReadKey(key string) bool {
	if rest, ok := strings.CutPrefix(key, "control/system/"); ok {
		comp, file, ok := strings.Cut(rest, "/")
		return ok && comp != "" && file != "" && !strings.Contains(file, "/") &&
			strings.HasSuffix(file, ".json") && len(file) > len(".json")
	}
	if rest, ok := strings.CutPrefix(key, "bootstrap/router/"); ok {
		ver, asset, ok := strings.Cut(rest, "/")
		return ok && ver != "" && asset != "" && !strings.Contains(asset, "/")
	}
	return false
}

// aclDir is aclRead for a LISTING's child prefixes (ListDirs), which are
// directories rather than objects and so cannot be judged by it: a returned
// prefix is in scope exactly when it lies inside one of this tenant's own
// subtrees, or IS its own account directory.
//
// It exists because "the prefix we listed under" is not a sufficient filter
// for the one shared scope: accounts/ must be listable (it is how a box
// discovers its own account record) but ListDirs("accounts/") returns
// accounts/<sqid>/ for EVERY tenant on the platform, and a HasPrefix check
// against the scope we just used is a tautology that would hand all of them
// back.
func aclDir(sqid, fleet, dir string) bool {
	if sqid == "" || fleet == "" {
		return false
	}
	if dir == "accounts/"+sqid+"/" {
		return true
	}
	return strings.HasPrefix(dir, "apps/"+sqid+"/") ||
		strings.HasPrefix(dir, "fleets/"+fleet+"/")
}

// aclWrite is the write half of F3 — and DELETE's half too. Two scopes, and
// only two:
//
//	fleets/<fleet>/**                  its own corner, less its boxes' ready objects
//	apps/<sqid>/<app>/<family>/**      its own account's app logs, errors, analytics (applog.Prefix)
//
// The one hole in the first scope is fleets/<fleet>/boxes/<label>/ready.json
// (managedReadyObjectKey), refused before the prefix grant is consulted: it
// is the console's word that a managed box may run workloads, published
// through the console's own store handle, never this door.
//
// It can never write a release artifact, a channel pointer, or an instance
// record, which is the tamper surface the whole spec exists to close (F6:
// retention does not arm on a fleet box either). It can never write a
// domains/ claim either (#151): the door only ever reads claims to a box
// (serveClaim, serveClaimListing). A claim is a console-mediated hostname
// reservation, and a box that could write one could mint or steal any
// hostname on the platform, not just its own account's.
//
// The family scope is SEGMENT-EXACT on purpose, and the exactness is the
// security property: the grant is apps/<sqid>/<ONE app segment>/<ONE family>/**, where
// family is one of [logs, errors, analytics], never apps/<sqid>/** and never
// a "family appears somewhere in the key" test. A blanket own-account write
// would let a box pin its own channels/*.json (self-promoting any build it
// likes) or mint instances/*.json records (self-authorizing routes) —
// precisely the writes this door exists to prevent. Chunks and day files are
// the one thing a box legitimately produces about its own tenant's apps
// (applog.ChunkKey), and they are write-once objects under a per-box subtree.
//
// HONEST LIMIT: the <box> segment inside that subtree is an unverifiable
// pseudonym (status.Label of a machine id the box chose), so one box of an
// account can in principle delete a same-account sibling box's chunks. The
// blast radius is inside a single account's own logs — no other tenant, no
// release data — and pruning its own subtree is exactly what logship must do
// every hour; verifying the segment would need a per-box identity the door
// does not have today.
func aclWrite(sqid, fleet, key string) bool {
	if fleet == "" {
		return false
	}
	if managedReadyObjectKey(fleet, key) {
		return false
	}
	if strings.HasPrefix(key, "fleets/"+fleet+"/") {
		return true
	}
	return aclWriteAppFamily(sqid, key)
}

// managedReadyObjectKey reports whether key is a managed box's readiness
// authority in fleet: exactly fleets/<fleet>/boxes/<label>/ready.json, five
// segments, any non-empty label (internal/console's managedReadyKey). The
// console publishes it create-only once the box passes its readiness checks,
// and the box runs no workloads until it exists, so a box that could write
// it would vouch for itself and one that could delete it could unseat a
// sibling. Every label is matched, the caller's own included: aclWrite has
// no authenticated label, and none is needed to refuse them all. Shape only,
// no registry read. The key has already been through canonicalKey, so no
// dot, empty or encoded segment reaches here, and a near name
// ("ready.jsonx", a sixth segment) is an ordinary own-fleet object.
func managedReadyObjectKey(fleet, key string) bool {
	seg := strings.Split(key, "/")
	return len(seg) == 5 && seg[0] == "fleets" && seg[1] == fleet &&
		seg[2] == "boxes" && seg[3] != "" && seg[4] == "ready.json"
}

// chunkFamilies is the allow-list of app subtrees a box may write: the
// chunk and day-file families it produces about its own tenant's apps
// (applog.Family). Exact segment names — "logs" is not "logsx".
var chunkFamilies = map[string]bool{"logs": true, "errors": true, "analytics": true}

// aclWriteAppFamily implements aclWrite's second scope: exactly
// apps/<sqid>/<app>/<family>/<something>, with <app> a single non-empty
// segment, <family> one of chunkFamilies, and at least one key component
// below the family. Anything else — a shorter key, a second path shape,
// a family name as the app segment — is refused, so the grant can never be
// widened by a key that merely contains the word.
func aclWriteAppFamily(sqid, key string) bool {
	if sqid == "" {
		return false
	}
	rest, ok := strings.CutPrefix(key, "apps/"+sqid+"/")
	if !ok {
		return false
	}
	app, tail, ok := strings.Cut(rest, "/")
	if !ok || app == "" {
		return false
	}
	fam, below, ok := strings.Cut(tail, "/")
	return ok && chunkFamilies[fam] && below != ""
}

// aclListScope maps a requested listing prefix onto the prefix the door will
// actually list, or refuses. Mapping rather than refusing is what keeps
// unmodified release.Store callers working: "apps/" is what platform code
// asks for, and a fleet box asking it gets its own account's subtree back
// (spec F3: "list of accounts/ and apps/ answers only the own-account
// subset"). A bare "apps"/"fleets"/"accounts" (no trailing slash) maps the
// same way; anything narrower must already be inside the caller's own
// subtree, and a partial sqid or fleet name ("apps/ab1", "fleets/pix/") is
// refused rather than widened, since S3 prefix matching would otherwise reach
// a sibling tenant.
//
// accounts/ is the one scope that maps to a SHARED prefix — it has to be
// listable, since that is how a box finds its own account manifest
// (provision.knownAccounts lists accounts/ and parses
// accounts/<sqid>/account.json). The caller may see only its own record
// there, which serveListing enforces by re-checking every returned entry
// (aclRead for objects, aclDir for the child prefixes ListDirs returns —
// there is one per account on the platform).
func aclListScope(sqid, fleet, prefix string) (string, bool) {
	if sqid == "" || fleet == "" || prefix == "" {
		return "", false
	}
	ownApps := "apps/" + sqid + "/"
	ownFleet := "fleets/" + fleet + "/"
	switch {
	case prefix == "apps" || prefix == "apps/" || prefix == "apps/"+sqid:
		return ownApps, true
	case strings.HasPrefix(prefix, ownApps):
		return prefix, true
	case strings.HasPrefix(prefix, "apps/"):
		return "", false
	case prefix == "accounts" || prefix == "accounts/":
		return "accounts/", true
	case prefix == "domains" || prefix == "domains/":
		// #151: the OTHER shared scope. Claims are keyed by hostname, not
		// tenant, so there is no subtree to narrow into: serveClaimListing
		// filters per claim instead (its own account's only, H5-M8), and
		// serveClaim withholds every body but this
		// account's verified ones (#215). ReconcileAliases always
		// lists the whole prefix; a narrower ask (e.g.
		// "domains/x.example.json") is refused rather than widened, matching accounts/'s deliberate refusal of
		// "accounts/<sqid>/" — see that case's comment.
		return "domains/", true
	case prefix == "fleets" || prefix == "fleets/" || prefix == "fleets/"+fleet:
		return ownFleet, true
	case strings.HasPrefix(prefix, ownFleet):
		return prefix, true
	default:
		return "", false
	}
}

// aclETagListScope maps a requested ETag-listing prefix onto the box's own
// account's policy directory, or refuses. It accepts exactly two prefixes:
// the policy root (what apppolicy.ListETags asks for, unmodified, the way
// "apps/" maps for List) and the box's own policy directory. Every other
// prefix is refused rather than narrowed: another account's directory, a
// sqid that only prefix-matches, control/, apps/, or empty.
func aclETagListScope(sqid, prefix string) (string, bool) {
	if sqid == "" {
		return "", false
	}
	own := release.AppPolicyPrefix + sqid + "/"
	if prefix == release.AppPolicyPrefix || prefix == own {
		return own, true
	}
	return "", false
}

// serveClaim answers a GET of one hostname claim. A box gets a claim only
// when it is its own account's and verified — the only claims its
// ReconcileAliases could ever act on — and never its created_by, which is a
// person's address the box has no use for. Everything else is the door's
// byte-identical 404, so a fleet credential cannot probe which hostnames
// other tenants hold.
//
// The body is redacted as a generic JSON object rather than through
// domains.Claim, so a field a newer console wrote survives the trip to a
// box that understands it even if this edge does not.
func (d *storeDoor) serveClaim(w http.ResponseWriter, r *http.Request, sqid, key string) {
	body, etag, err := d.store.Get(r.Context(), key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		d.storeFailed(w, r, "get", key, err)
		return
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil {
		http.NotFound(w, r)
		return
	}
	var account string
	var pending bool
	_ = json.Unmarshal(obj["account"], &account)
	_ = json.Unmarshal(obj["pending"], &pending)
	if account != sqid || pending {
		http.NotFound(w, r)
		return
	}
	delete(obj, "created_by")
	out, err := json.Marshal(obj)
	if err != nil {
		d.storeFailed(w, r, "get", key, err)
		return
	}
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	markCapable(w)
	w.Write(out)
}

// serveClaimListing lists the claim KEYS under domains/ that are this
// fleet's own account's, pending ones included, and no others (H5-M8).
//
// The listing was once whole, on the reasoning that a hostname alone says
// no more than DNS. It said more: names that do not resolve yet, names
// nobody has proved (pending reservations), and names a wildcard
// certificate keeps out of CT logs, for every tenant on the platform, to
// anyone holding a fleet token, which any account that runs its own fleet
// does.
//
// It was whole for one reason: ReconcileAliases yields a name it would
// DERIVE (an instance catch-all's <label>.<parent>, an account namespace's
// <prefix>.<name>.<apps>) to a claim on that name, whoever holds it, and it
// learns of claims from this listing. A fleet box now never sees another
// account's claim, so it may derive such a name over it. That is safe
// because of where a fleet box's rows can be served:
//
//   - Its rows never reach a platform edge. Edges files are a platform-box
//     job, skipped on a fleet box (internal/host edgesFileLoop,
//     shouldSkipPublisherElection: CARLOS_FLEET set), and a fleet token
//     cannot write control/edges/ anyway (aclWrite). A platform edge serves
//     its own registry and the edges files under control/edges/ (Reload's
//     alias fold; homeMap's edgesPrefix), so nothing a fleet box derives is
//     among them.
//   - The platform edge sends a request to a fleet only for a name a
//     platform box's rows route there (FleetArmVerdict over its registry),
//     and a platform box's alias pass reads every claim straight from the
//     bucket (internal/host aliasPassReporting over the deploy store), so
//     those rows still yield.
//   - So the names a fleet box derives give it no new cross-account routing
//     authority: they decide only which of its own apps answers traffic
//     that already reaches it. That is traffic the name's DNS sends to the
//     fleet's own ingress, which whoever controls that DNS decides, or
//     traffic the platform already delegates to the fleet through a
//     platform row. One such row is a "*.<parent>" catch-all star, which
//     the edge falls back to for a child with no exact serving row
//     (edgesfile.ResolveNameAuthority), such as another account's pending
//     claim; the forwarded request keeps the child's Host, so the fleet's
//     derived alias can pick which of its apps answers it. The platform had
//     already sent that request to the fleet.
//
// A claim the door had to read and could not has unknown ownership and
// fails the listing (502, ownClaims), so the box's pass changes nothing.
// Listings are admitted globally and per account before any work and hold
// their slot until the response is written (503 with Retry-After past
// either bound), and share one claim refresh at a time (claimOwnerCache),
// whose steady state is one listing and no GETs. Child directories: none,
// claims are flat.
func (d *storeDoor) serveClaimListing(w http.ResponseWriter, r *http.Request, sqid string, dirs bool) {
	out := []string{}
	if !dirs {
		release, ok := d.claims.admit(sqid)
		if !ok {
			Unavailable(w, "claim-listing-busy", "store busy", claimListingRetryAfter)
			return
		}
		defer release() // after the response is written
		entries, err := d.claims.snapshot(r.Context(), d.store)
		if err == nil {
			out, err = ownClaims(sqid, entries)
		}
		if err != nil {
			d.storeFailed(w, r, "list", domains.ClaimsPrefix, err)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
