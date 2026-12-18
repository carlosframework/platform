package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/storecfg"
)

// Browser uploads (media conversion spec §5.6, §11 A1, A4): `carlos store
// uploads enable|status|disable`. A member verb on the app's own store.
// Enabling writes the platform's one CORS rule (the origins the member
// names) and its one lifecycle rule (abort incomplete multipart uploads
// after a day) onto the store's bucket, records both by hash in the store
// record's conversion block (objstore.Uploads), and converges the store
// user's policy so it carries the two multipart actions
// (objstore.ConvergePolicyIn, storePolicyJSON).
//
// Ownership (spec §11 A4): the one-time verification of §5.2 (A3) refuses a
// bucket carrying CORS or lifecycle rules the platform did not write. Once
// a store has passed it, the platform owns that store's CORS rule and
// multipart-abort lifecycle rule outright: enable writes them and disable
// removes them, with no per-write ownership proof, and an operator's hand
// edit is overwritten by the next enable or disable. The recorded hashes
// stay so a later re-verification can tell the platform's rules from a
// hand edit, and so status can say the rules changed.
//
// Every refusal is jsonErrorCode with the copy deck's message by key
// (media_copy.go). No SQLite transaction is opened here.

// uploadsMaxOrigins is the most origins one CORS rule carries (spec §5.6).
const uploadsMaxOrigins = 8

// uploadsBodyLimit caps the POST body: eight origins of at most a 253-byte
// host each fit several times over.
const uploadsBodyLimit = 8 << 10

// The codes these doors answer beyond the media door's no_store and
// store_unverified.
const (
	uploadsCodeNotConfigured  = "uploads_not_configured"
	uploadsCodeBadOrigin      = "bad_origin"
	uploadsCodeTooManyOrigins = "too_many_origins"
	uploadsCodeNoHosts        = "no_hosts"
)

// uploadsBody is the POST body, decoded strictly. Origins is read only when
// Enabled; none given means the app's ready platform hostnames.
type uploadsBody struct {
	Enabled bool     `json:"enabled"`
	Origins []string `json:"origins"`
}

// uploadsAnswer is both doors' answer. Origins are the recorded ones,
// sorted. BucketMatches says the bucket holds exactly the rules the record
// says the platform wrote; Mismatch names the first that differs, in
// storecfg.Verify's order ("lifecycle", then "cors"), "" when none does.
type uploadsAnswer struct {
	Enabled       bool     `json:"enabled"`
	Origins       []string `json:"origins"`
	BucketMatches bool     `json:"bucket_matches"`
	Mismatch      string   `json:"mismatch"`
}

// uploadsConfigured: this console can read and write its stores' bucket
// settings (CARLOS_STORE_CONVERSION and its adapter).
func (s *Server) uploadsConfigured() bool {
	return s.mediaCfg().StoreConversion && s.mediaCfg().StoreBuckets != nil
}

// uploadsOrigin is raw as the one form an origin takes in the rule, and
// whether it is one uploads accept: https:// and a DNS host name (no port,
// path, query, fragment, user or wildcard), or http://localhost: and a port
// from 1 to 65535 written without leading zeros. Letters are lowercased
// first, as browsers send them; nothing else is rewritten, so a trailing
// slash or a default port is refused rather than dropped.
func uploadsOrigin(raw string) (string, bool) {
	o := strings.ToLower(raw)
	if host, ok := strings.CutPrefix(o, "https://"); ok {
		return o, uploadsHost(host)
	}
	if port, ok := strings.CutPrefix(o, "http://localhost:"); ok {
		n, err := strconv.Atoi(port)
		return o, err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
	}
	return o, false
}

// uploadsHost is a DNS host name in lowercase ASCII: dot-separated labels of
// letters, digits and hyphens, each 1 to 63 bytes and not starting or ending
// with a hyphen, at most 253 bytes in all. That leaves no room for a port,
// a path, a query, credentials or a wildcard.
func uploadsHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// uploadsOrigins checks every origin given, then drops repeats and counts
// what is left. It answers them sorted, or the refusal's code and message.
func uploadsOrigins(raw []string) (origins []string, code, msg string) {
	for _, r := range raw {
		o, ok := uploadsOrigin(r)
		if !ok {
			return nil, uploadsCodeBadOrigin, mediaText("uploads.bad_origin", r)
		}
		origins = append(origins, o)
	}
	slices.Sort(origins)
	origins = slices.Compact(origins)
	if len(origins) > uploadsMaxOrigins {
		return nil, uploadsCodeTooManyOrigins, mediaText("uploads.too_many_origins")
	}
	return origins, "", ""
}

// uploadsMismatch compares a bucket with uploads that are on: the check
// whose configuration is not exactly the recorded one, "" when both are. An
// absent configuration differs too (browsers cannot upload through a CORS
// rule that is gone): a recorded hash is always of a non-empty rule set.
func uploadsMismatch(f storecfg.Facts, up *objstore.Uploads) string {
	if storecfg.Hash(f.Lifecycle) != up.LifecycleHash {
		return storecfg.CheckLifecycle
	}
	if storecfg.Hash(f.CORS) != up.CORSHash {
		return storecfg.CheckCORS
	}
	return ""
}

// recordedUploads is the uploads block of a store record, nil when it has
// none.
func recordedUploads(rec *objstore.Record) *objstore.Uploads {
	if rec == nil || rec.Provisioned == nil || rec.Conversion == nil {
		return nil
	}
	return rec.Conversion.Uploads
}

// uploadsOff is the answer for uploads that are off.
func uploadsOff() uploadsAnswer {
	return uploadsAnswer{Origins: []string{}, BucketMatches: true}
}

// uploadsOn is the answer for a recorded uploads block and the bucket's
// state against it.
func uploadsOn(up *objstore.Uploads, mismatch string) uploadsAnswer {
	return uploadsAnswer{Enabled: true, Origins: append([]string{}, up.Origins...),
		BucketMatches: mismatch == "", Mismatch: mismatch}
}

// errUploadsStoreMoved: the store record changed under the walk lock in a
// way the uploads write cannot follow (another bucket, or another
// incarnation). Nothing is recorded.
var errUploadsStoreMoved = errors.New("console: uploads: the store record changed while uploads were written")

// writeUploadsRecord sets the record's uploads block to up (nil clears it),
// in a write conditional on the record as read, retried on a lost race with
// another writer of the record (a scan or plan-storage write, which do not
// take the walk lock). It refuses, with errUploadsStoreMoved, a record
// whose bucket is no longer bucket or whose verified incarnation is no
// longer inc.
func (s *Server) writeUploadsRecord(ctx context.Context, sqid, app, bucket, inc string, up *objstore.Uploads) error {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		rec, etag, err := objstore.GetIn(ctx, s.cfg.Releases, sqid, app, "")
		if err != nil {
			return err
		}
		if rec == nil || rec.Provisioned == nil || rec.Provisioned.Bucket != bucket ||
			rec.Conversion == nil || rec.Conversion.VerifiedAt == nil || rec.Conversion.Incarnation != inc {
			return errUploadsStoreMoved
		}
		rec.Conversion.Uploads = up
		if _, err := objstore.PutIn(ctx, s.cfg.Releases, sqid, app, "", rec, etag); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				lastErr = err
				continue
			}
			return err
		}
		return nil
	}
	return lastErr
}

// uploadsInternal logs err and answers the console's plain 500.
func uploadsInternal(w http.ResponseWriter, what string, err error) {
	log.Printf("console: store uploads %s: %v", what, err)
	jsonError(w, http.StatusInternalServerError, "internal error")
}

// uploadsEligible is mediaStoreEligible answered as the uploads doors
// answer it: the record of an eligible store, or false with the refusal
// written (409 no_store, 409 store_unverified with the failing check's
// phrase, or the plain 500).
func (s *Server) uploadsEligible(ctx context.Context, w http.ResponseWriter, acct *Account, app string) (*objstore.Record, bool) {
	rec, code, check, err := s.mediaStoreEligible(ctx, acct, app)
	if err != nil {
		uploadsInternal(w, "store check "+acct.Sqid+"/"+app, err)
		return nil, false
	}
	switch code {
	case "":
		return rec, true
	case mediaCodeNoStore:
		mediaRefuse(w, http.StatusConflict, mediaCodeNoStore, mediaText("media.no_store", app, app))
	case mediaCodeStoreUnverified:
		mediaRefuse(w, http.StatusConflict, mediaCodeStoreUnverified, mediaText("media.store_unverified", mediaText("media.check."+check)))
	case mediaCodeStoreRegion:
		mediaRefuseStoreRegion(w, check)
	default:
		uploadsInternal(w, "store check "+acct.Sqid+"/"+app, errors.New("unknown code "+code))
	}
	return nil, false
}

// handleAPIStoreUploadsGet is GET /api/cli/apps/{account}/{app}/store/uploads:
// `carlos store uploads status`. It reads the record and, for a provisioned
// store, Inspects the bucket and compares it with the rules the record says
// the platform wrote (none, when uploads are off), so an operator sees a
// hand edit or an unrecorded write (`rules changed`). It writes nothing and
// takes no lock.
func (s *Server) handleAPIStoreUploadsGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		mediaRefuse(w, http.StatusServiceUnavailable, "claims_console", mediaText("media.claims_console"))
		return
	}
	if !s.uploadsConfigured() {
		mediaRefuse(w, http.StatusServiceUnavailable, uploadsCodeNotConfigured, mediaText("uploads.not_configured"))
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, "")
	if err != nil {
		uploadsInternal(w, "status "+acct.Sqid+"/"+app, err)
		return
	}
	if rec == nil || rec.Provisioned == nil {
		writeJSON(w, http.StatusOK, uploadsOff())
		return
	}
	// The same refusal as mediaStoreCheck's, before the Inspect below
	// reaches the deployment's own region for a bucket elsewhere.
	if region, foreign := objstore.ForeignRegion(rec, s.cfg.StoreDeployment); foreign {
		mediaRefuseStoreRegion(w, region)
		return
	}
	facts, err := s.mediaCfg().StoreBuckets.Inspect(ctx, rec.Provisioned.Bucket)
	if err != nil {
		uploadsInternal(w, "status inspect "+acct.Sqid+"/"+app, err)
		return
	}
	up := recordedUploads(rec)
	if up == nil {
		writeJSON(w, http.StatusOK, uploadsOffAgainst(facts))
		return
	}
	writeJSON(w, http.StatusOK, uploadsOn(up, uploadsMismatch(facts, up)))
}

// uploadsOffAgainst is the answer for uploads that are off on a bucket as it
// is: a rule the bucket holds with no hash recorded (a first enable that
// wrote the bucket and failed before its record, or a hand edit) is a
// mismatch, in storecfg.Verify's order, so status says the rules changed
// while the platform's own CORS rule may still be letting browsers in.
func uploadsOffAgainst(f storecfg.Facts) uploadsAnswer {
	a := uploadsOff()
	switch {
	case len(f.Lifecycle) > 0:
		a.BucketMatches, a.Mismatch = false, storecfg.CheckLifecycle
	case len(f.CORS) > 0:
		a.BucketMatches, a.Mismatch = false, storecfg.CheckCORS
	}
	return a
}

// handleAPIStoreUploadsSet is POST /api/cli/apps/{account}/{app}/store/uploads:
// `carlos store uploads enable` ({"enabled": true}) and `disable`
// ({"enabled": false}). After apiAccountApp (a stranger meets its 404
// first), its checks run in this order and stop at the first failure:
//
//  1. host-claim console: 503 claims_console (spec §11 A1)
//  2. no bucket settings adapter: 503 uploads_not_configured
//  3. the store walk gates (write budget, deployment bucket, backend)
//  4. body not strict JSON of at most 8 KiB: readJSONStrictLimit's refusal
//  5. enable: an origin that is not one: 400 bad_origin; more than 8
//     after repeats are dropped: 400 too_many_origins
//
// Then disable is handleUploadsDisable, and enable runs under the account
// lock and then the app's store walk lock. The account lock serialises it
// with every other writer of the store user's policy (scan enforcement,
// storage-limit convergence), so the policy it writes is computed from a
// record no Deny has changed since:
//
//  6. no origins given: the app's ready platform hostnames as https://
//     origins; none: 409 no_hosts; more than 8: 400 too_many_origins
//  7. mediaStoreEligible: 409 no_store, 409 store_unverified. Its §5.2
//     verification refuses, at first use, a bucket carrying CORS or
//     lifecycle rules the platform did not write; after it, the platform
//     owns the store's CORS rule and its multipart-abort lifecycle rule
//     (spec §11 A4), so nothing below checks who wrote what is there
//  8. the store user's policy converges (objstore.ConvergePolicyIn: the
//     multipart actions; no key, no config, no record written)
//  9. PutUploads replaces both rules, an operator's hand edit included
//  10. the record's uploads block, by hash: what re-verification compares
//     the bucket with, and status reports against.
//
// A failure after 9 leaves the bucket holding the platform's rules with the
// record naming earlier ones or none. Status then says the rules changed,
// and a re-verification of the store would refuse them, until the next
// enable or disable, which converge.
func (s *Server) handleAPIStoreUploadsSet(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		mediaRefuse(w, http.StatusServiceUnavailable, "claims_console", mediaText("media.claims_console"))
		return
	}
	if !s.uploadsConfigured() {
		mediaRefuse(w, http.StatusServiceUnavailable, uploadsCodeNotConfigured, mediaText("uploads.not_configured"))
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	var body uploadsBody
	if !readJSONStrictLimit(w, r, &body, uploadsBodyLimit) {
		return
	}
	if !body.Enabled {
		s.handleUploadsDisable(w, r, addr, acct, app)
		return
	}
	origins, code, msg := uploadsOrigins(body.Origins)
	if code != "" {
		mediaRefuse(w, http.StatusBadRequest, code, msg)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, "")()

	if len(origins) == 0 {
		hosts, err := s.appReadyPlatformHosts(objstore.AppRef{Account: acct.Sqid, App: app})
		if err != nil {
			uploadsInternal(w, "hosts "+acct.Sqid+"/"+app, err)
			return
		}
		for _, h := range hosts {
			if o, ok := uploadsOrigin("https://" + h); ok {
				origins = append(origins, o)
			}
		}
		if len(origins) == 0 {
			mediaRefuse(w, http.StatusConflict, uploadsCodeNoHosts, mediaText("uploads.no_hosts"))
			return
		}
		if len(origins) > uploadsMaxOrigins {
			mediaRefuse(w, http.StatusBadRequest, uploadsCodeTooManyOrigins, mediaText("uploads.too_many_origins"))
			return
		}
	}

	rec, ok := s.uploadsEligible(ctx, w, acct, app)
	if !ok {
		return
	}
	bucket, inc := rec.Provisioned.Bucket, rec.Conversion.Incarnation

	if _, err := claimAppCall(s, ctx, acct, app, "store-uploads", func(ctx context.Context) (*objstore.Record, error) {
		return objstore.ConvergePolicyIn(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app, "")
	}); err != nil {
		uploadsInternal(w, "policy "+acct.Sqid+"/"+app, err)
		return
	}
	if err := s.mediaCfg().StoreBuckets.PutUploads(ctx, bucket, origins); err != nil {
		uploadsInternal(w, "put rules "+acct.Sqid+"/"+app, err)
		return
	}
	up := &objstore.Uploads{
		Origins:       origins,
		CORSHash:      storecfg.Hash(storecfg.UploadsCORS(origins)),
		LifecycleHash: storecfg.Hash(storecfg.UploadsLifecycle()),
		At:            s.now().UTC(),
		By:            addr,
	}
	if err := s.writeUploadsRecord(ctx, acct.Sqid, app, bucket, inc, up); err != nil {
		uploadsInternal(w, "record "+acct.Sqid+"/"+app, err)
		return
	}
	s.audit(acct, app, addr, "store-uploads-enable", mediaText("audit.uploads_enable", strings.Join(origins, ", ")))
	writeJSON(w, http.StatusOK, uploadsOn(up, ""))
}

// handleUploadsDisable is `carlos store uploads disable`, under the account
// lock and then the app's store walk lock. With no provisioned store it
// writes nothing and reads no bucket. Otherwise the store must be eligible
// (mediaStoreEligible: a store never verified, or a recreated bucket, is
// verified now, and one carrying rules other than the recorded ones is
// refused store_unverified, since they are not this store's platform
// rules). Then DeleteUploads removes both rules whether or not any hashes
// are recorded (spec §11 A4: a first enable that wrote the bucket and failed
// before its record leaves rules no record names, and an operator's hand
// edit goes too), and the uploads block is cleared. A failure between the
// two leaves the record naming rules that are gone; the next disable clears
// it.
func (s *Server) handleUploadsDisable(w http.ResponseWriter, r *http.Request, addr string, acct *Account, app string) {
	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, "")()
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, "")
	if err != nil {
		uploadsInternal(w, "disable "+acct.Sqid+"/"+app, err)
		return
	}
	if rec == nil || rec.Provisioned == nil {
		writeJSON(w, http.StatusOK, uploadsOff())
		return
	}
	rec, ok := s.uploadsEligible(ctx, w, acct, app)
	if !ok {
		return
	}
	bucket, inc := rec.Provisioned.Bucket, rec.Conversion.Incarnation
	if err := s.mediaCfg().StoreBuckets.DeleteUploads(ctx, bucket); err != nil {
		uploadsInternal(w, "delete rules "+acct.Sqid+"/"+app, err)
		return
	}
	if err := s.writeUploadsRecord(ctx, acct.Sqid, app, bucket, inc, nil); err != nil {
		uploadsInternal(w, "disable record "+acct.Sqid+"/"+app, err)
		return
	}
	s.audit(acct, app, addr, "store-uploads-disable", mediaText("audit.uploads_disable"))
	writeJSON(w, http.StatusOK, uploadsOff())
}
