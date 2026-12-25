package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// Store versioning (spec docs/superpowers/specs/2026-11-22-store-versioning-design.md
// §10.2): `carlos store versioning on|status`, `carlos store versions`
// and `carlos store restore`, on any store of an app (?environment= as
// every store door).
//
// Who may do what (spec decision 5):
//
//	POST .../store/versioning  a person only (route Allow svcrole.Set{}):
//	                           an app holding an Admin service token must not
//	                           be able to weaken its own store's history.
//	GET  .../store/versioning  Admin, like every store read.
//	GET  .../store/versions    Admin: a listing removes nothing.
//	POST .../store/restore     Admin: a restore copies an old version onto
//	                           the key as a new current version, and the one
//	                           it replaced is kept like any other. It never
//	                           deletes.
//
// Every door refuses on a host-claim console (claimUnsupported) after
// apiAccountApp and before it reads the record. No SQLite transaction is
// opened here: every step past the record read is a network call.

// versioningBodyLimit caps both POST bodies: a 1,024-byte key and a version
// id fit several times over.
const versioningBodyLimit = 4 << 10

// The refusal codes these doors answer, beside the copy deck's sentence.
const (
	versioningCodeNotConfigured  = "versioning_not_configured"
	versioningCodeUnsupported    = "versioning_unsupported"
	versioningCodeNoStore        = "no_store"
	versioningCodeNoBucket       = "no_bucket"
	versioningCodeBadKeepDays    = "bad_keep_days"
	versioningCodeKeepDaysLower  = "keep_days_lowered"
	versioningCodeInUseByMedia   = "store_in_use_by_media"
	versioningCodeLifecycleInUse = "lifecycle_in_use"
	versioningCodeExisting       = "store_exists"
	versioningCodePermanent      = "versioning_permanent"
	versioningCodePersonOnly     = "person_only"
	restoreCodeNotEnabled        = "not_enabled"
	versionsCodeNoKey            = "no_key"
	versionsCodeBadKey           = "bad_key"
	versionsCodeNotVersioned     = "not_versioned"
	restoreCodeNoVersion         = "no_version"
	restoreCodeDeleteMarker      = "delete_marker"
	restoreCodeAlreadyCurrent    = "already_current"
	restoreCodeTooLarge          = "too_large"
	restoreCodeWritesDenied      = "writes_denied"
)

// claimStoreVersioningUnsupportedMsg is the host-claim console's refusal of
// the two versioning write doors (claimUnsupported).
var claimStoreVersioningUnsupportedMsg = versioningText("versioning.claims_console")

// The bucket states the status door reports.
const (
	versioningBucketInPlace    = "in_place"     // the bucket is exactly what the record asks for
	versioningBucketNotApplied = "not_applied"  // it is not, and a re-run of `on`/`off` would make it so
	versioningBucketForeign    = "rule_changed" // a lifecycle rule the platform did not write is on it
	versioningBucketPending    = "pending"      // no bucket yet: the grant applies the record when it makes one
)

// versioningAnswer is the setter's and the status door's answer. Versioning
// is "on", "off" (a hand-edited block only: no door writes one, and the
// walks refuse it) or "never". Bucket is one of the versioningBucket states,
// "" for a store that was never versioned.
type versioningAnswer struct {
	Environment string `json:"environment"`
	Versioning  string `json:"versioning"`
	KeepDays    int    `json:"keep_days,omitempty"`
	Bucket      string `json:"bucket,omitempty"`
}

// versioningBody is the setter's body. KeepDays 0 keeps the store's current
// retention, or takes the default for a store that has none. Enabled must be
// true: versioning cannot be turned off (objstore.ErrVersioningPermanent).
type versioningBody struct {
	Enabled  bool `json:"enabled"`
	KeepDays int  `json:"keep_days"`
}

// storeRestoreBody is the restore door's body.
type storeRestoreBody struct {
	Key       string `json:"key"`
	VersionID string `json:"version_id"`
}

// storeVersioner is this console's Versioner, nil when versioning is not
// switched on (StoreDeployment.Versioning, CARLOS_STORE_VERSIONING) or the
// backend has none.
func (s *Server) storeVersioner() objstore.Versioner {
	if !s.cfg.StoreDeployment.Versioning || s.cfg.StoreProvisioner == nil {
		return nil
	}
	v, _ := s.cfg.StoreProvisioner.(objstore.Versioner)
	return v
}

// storeVersionerFor is storeVersioner for the store of sqid/app/env, whose
// record is rec: the one for the region its bucket is recorded in, listed
// or not (objstore.StoreProvisioner). A region this console cannot reach,
// or a record naming no region code, answers every call with that refusal,
// which the doors report as the backend failing, with nothing changed.
func (s *Server) storeVersionerFor(sqid, app, env string, rec *objstore.Record) objstore.Versioner {
	v := s.storeVersioner()
	if v == nil {
		return nil
	}
	p, err := objstore.StoreProvisioner(s.cfg.StoreProvisioner, rec, sqid, app, env)
	if err != nil {
		return refusedVersioner{err}
	}
	if rv, ok := p.(objstore.Versioner); ok {
		return rv
	}
	return refusedVersioner{objstore.ErrVersioningUnsupported}
}

// refusedVersioner answers err to every call.
type refusedVersioner struct{ err error }

func (r refusedVersioner) EnsureVersioning(context.Context, string, objstore.VersioningWant) error {
	return r.err
}
func (r refusedVersioner) ReadVersioning(context.Context, string) (objstore.BucketVersioning, error) {
	return objstore.BucketVersioning{}, r.err
}
func (r refusedVersioner) ListVersions(context.Context, string, string, string, int) ([]objstore.ObjectVersion, string, error) {
	return nil, "", r.err
}
func (r refusedVersioner) StatVersion(context.Context, string, string, string) (objstore.ObjectVersion, error) {
	return objstore.ObjectVersion{}, r.err
}
func (r refusedVersioner) RestoreVersion(context.Context, string, string, string) (string, error) {
	return "", r.err
}
func (r refusedVersioner) EmptyVersions(context.Context, string) error { return r.err }

// versioningConfiguredOr answers the configuration refusal and false when
// this console cannot version stores.
func (s *Server) versioningConfiguredOr(w http.ResponseWriter) bool {
	if !s.cfg.StoreDeployment.Versioning {
		jsonErrorCode(w, http.StatusServiceUnavailable, versioningCodeNotConfigured, versioningText("versioning.not_configured"))
		return false
	}
	if s.storeVersioner() == nil {
		jsonErrorCode(w, http.StatusServiceUnavailable, versioningCodeUnsupported, versioningText("versioning.unsupported"))
		return false
	}
	return true
}

// versioningNoStore is the 404 for a store nobody declared.
func versioningNoStore(w http.ResponseWriter, app string) {
	jsonErrorCode(w, http.StatusNotFound, versioningCodeNoStore, versioningText("versioning.no_store", app, app))
}

// versioningInternal logs err and answers the plain 502 a store door gives a
// backend or bucket failure: the details carry bucket names and request ids.
func versioningInternal(w http.ResponseWriter, what string, err error, msg string) {
	log.Printf("console: store versioning %s: %v", what, err)
	jsonError(w, http.StatusBadGateway, msg)
}

// nextKeepDays is the retention a request for keepDays (0: keep the
// store's, or the default) gives a store whose block is cur, or the refusal
// (spec §5.2): keep_days is 30 to 365 and never lowered. The setter and the
// create door both use it, so neither can lower what the other set.
func nextKeepDays(cur *objstore.Versioning, keepDays int) (days int, code, msg string) {
	if keepDays != 0 && !objstore.ValidKeepDays(keepDays) {
		return 0, versioningCodeBadKeepDays, versioningText("versioning.bad_keep_days")
	}
	days = keepDays
	if days == 0 {
		days = objstore.DefaultKeepDays
		if cur != nil {
			days = cur.KeepDays
		}
	}
	if cur != nil && days < cur.KeepDays {
		return 0, versioningCodeKeepDaysLower, versioningText("versioning.keep_days_lowered", cur.KeepDays)
	}
	return days, "", ""
}

// versioningState is a record's block as the answer names it.
func versioningState(v *objstore.Versioning) (state string, keepDays int) {
	switch {
	case v == nil:
		return "never", 0
	case v.Enabled:
		return "on", v.KeepDays
	default:
		return "off", v.KeepDays
	}
}

// versioningAnswerFor reads the bucket of a provisioned store and compares
// it with the record, which is what status reports: the record says what is
// wanted, the bucket what is true (spec §5.1).
func (s *Server) versioningAnswerFor(ctx context.Context, sqid, app, env string, rec *objstore.Record) (versioningAnswer, error) {
	state, days := versioningState(rec.Versioning)
	out := versioningAnswer{Environment: env, Versioning: state, KeepDays: days}
	if rec.Versioning == nil {
		return out, nil
	}
	if rec.Provisioned == nil {
		out.Bucket = versioningBucketPending
		return out, nil
	}
	got, err := s.storeVersionerFor(sqid, app, env, rec).ReadVersioning(ctx, rec.Provisioned.Bucket)
	if err != nil {
		return versioningAnswer{}, err
	}
	switch {
	case got.Matches(rec.Versioning):
		out.Bucket = versioningBucketInPlace
	case got.Rule == objstore.RuleForeign:
		out.Bucket = versioningBucketForeign
	default:
		out.Bucket = versioningBucketNotApplied
	}
	return out, nil
}

// handleAPIStoreVersioningGet is GET .../store/versioning: `carlos store
// versioning status`. It writes nothing and takes no lock.
func (s *Server) handleAPIStoreVersioningGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimStoreVersioningUnsupportedMsg)
		return
	}
	if !s.versioningConfiguredOr(w) {
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
	if err != nil {
		versioningInternal(w, "status "+acct.Sqid+"/"+app, err, "could not read the store record — try again")
		return
	}
	if rec == nil || rec.Declared == nil {
		versioningNoStore(w, app)
		return
	}
	out, err := s.versioningAnswerFor(ctx, acct.Sqid, app, env, rec)
	if err != nil {
		versioningInternal(w, "status read bucket "+acct.Sqid+"/"+app, err, "could not read the store's bucket — try again")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPIStoreVersioningSet is POST .../store/versioning: `carlos store
// versioning on` ({"enabled": true}). There is no off: {"enabled": false} is
// refused, because a suspended bucket lets the app's own writes replace
// null versions (spec decision 3, Astra round 1 P1). A person only (the route
// admits no service credential). After apiAccountApp, in order, stopping at
// the first failure:
//
//  1. host-claim console: 409 (claimUnsupported)
//  2. not switched on, or no Versioner: 503
//  3. the store walk gates (write budget, deployment bucket, backend)
//  4. ?environment= and the body (strict JSON, at most 4 KiB)
//  5. enabled false: 400 versioning_permanent
//  6. keep_days, when given, from 30 to 365: 400 bad_keep_days
//
// Then, under the account lock and the store's walk lock:
//
//  7. no declared store: 404 no_store
//  8. a conversion block (verified for media, or browser uploads):
//     409 store_in_use_by_media (spec §7)
//  9. keep_days lower than the store's: 409 keep_days_lowered (§5.2)
//  10. a provisioned store whose bucket holds a lifecycle rule the
//     platform did not write: 409 lifecycle_in_use, nothing written
//  11. the record's block, when it changed
//  12. a provisioned store's bucket converged (objstore.ConvergeVersioningIn).
//     A declared store's is converged by the grant that makes its bucket.
//
// A failure at 12 leaves the record asking for what the bucket is not;
// status says "not applied", and running the same command again converges.
func (s *Server) handleAPIStoreVersioningSet(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimStoreVersioningUnsupportedMsg)
		return
	}
	if !s.versioningConfiguredOr(w) {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	var body versioningBody
	if !readJSONStrictLimit(w, r, &body, versioningBodyLimit) {
		return
	}
	if !body.Enabled {
		jsonErrorCode(w, http.StatusBadRequest, versioningCodePermanent, versioningText("versioning.permanent"))
		return
	}
	if body.KeepDays != 0 && !objstore.ValidKeepDays(body.KeepDays) {
		jsonErrorCode(w, http.StatusBadRequest, versioningCodeBadKeepDays, versioningText("versioning.bad_keep_days"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, env)()

	rec, etag, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
	if err != nil {
		versioningInternal(w, "set read "+acct.Sqid+"/"+app, err, "could not read the store record — try again")
		return
	}
	if rec == nil || rec.Declared == nil {
		versioningNoStore(w, app)
		return
	}
	if rec.Conversion != nil {
		jsonErrorCode(w, http.StatusConflict, versioningCodeInUseByMedia, versioningText("versioning.in_use_by_media"))
		return
	}
	days, code, msg := nextKeepDays(rec.Versioning, body.KeepDays)
	if code != "" {
		jsonErrorCode(w, http.StatusConflict, code, msg)
		return
	}
	if rec.Provisioned != nil {
		got, err := s.storeVersionerFor(acct.Sqid, app, env, rec).ReadVersioning(ctx, rec.Provisioned.Bucket)
		if err != nil {
			versioningInternal(w, "set read bucket "+acct.Sqid+"/"+app, err, "could not read the store's bucket — nothing was changed; try again")
			return
		}
		if got.Rule == objstore.RuleForeign {
			jsonErrorCode(w, http.StatusConflict, versioningCodeLifecycleInUse, versioningText("versioning.lifecycle_in_use"))
			return
		}
	}
	if v := rec.Versioning; v == nil || !v.Enabled || v.KeepDays != days {
		rec.Versioning = &objstore.Versioning{Enabled: true, KeepDays: days, At: s.now().UTC(), By: addr}
		if _, err := claimAppCall(s, ctx, acct, app, "store-versioning", func(ctx context.Context) (string, error) {
			return objstore.PutIn(ctx, s.cfg.Releases, acct.Sqid, app, env, rec, etag)
		}); err != nil {
			if errors.Is(err, release.ErrCASConflict) {
				jsonError(w, http.StatusConflict, "the store record changed underneath you. try again")
				return
			}
			versioningInternal(w, "set write "+acct.Sqid+"/"+app, err, "could not record the setting. nothing was changed; try again")
			return
		}
		s.audit(acct, app, addr, "store-versioning-on", versioningText("audit.versioning_on", storeEnvSuffix(env), days))
	}
	if rec.Provisioned != nil {
		if _, err := claimAppCall(s, ctx, acct, app, "store-versioning", func(ctx context.Context) (*objstore.Record, error) {
			return objstore.ConvergeVersioningIn(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app, env)
		}); err != nil {
			if errors.Is(err, objstore.ErrLifecycleInUse) {
				jsonErrorCode(w, http.StatusConflict, versioningCodeLifecycleInUse, versioningText("versioning.lifecycle_in_use"))
				return
			}
			versioningInternal(w, "set converge "+acct.Sqid+"/"+app, err, versioningText("versioning.bucket_failed"))
			return
		}
	}
	out, err := s.versioningAnswerFor(ctx, acct.Sqid, app, env, rec)
	if err != nil {
		versioningInternal(w, "set read back "+acct.Sqid+"/"+app, err, "versioning is set, but the bucket could not be read back — run carlos store versioning status")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// versionedStore reads the record a listing or a restore acts on and answers
// the refusal itself when it has none to act on: no store (404), no bucket
// yet (409), never versioned (409).
func (s *Server) versionedStore(ctx context.Context, w http.ResponseWriter, acct *Account, app, env string) (*objstore.Record, bool) {
	rec, _, err := objstore.GetIn(ctx, s.cfg.Releases, acct.Sqid, app, env)
	if err != nil {
		versioningInternal(w, "read "+acct.Sqid+"/"+app, err, "could not read the store record — try again")
		return nil, false
	}
	switch {
	case rec == nil || rec.Declared == nil:
		versioningNoStore(w, app)
	case rec.Provisioned == nil:
		jsonErrorCode(w, http.StatusConflict, versioningCodeNoBucket, versioningText("versioning.no_bucket"))
	case rec.Versioning == nil:
		jsonErrorCode(w, http.StatusConflict, versionsCodeNotVersioned, versioningText("versions.not_versioned"))
	default:
		return rec, true
	}
	return nil, false
}

// validObjectKey is a key S3 can hold: 1 to 1,024 bytes of UTF-8.
func validObjectKey(k string) bool {
	return k != "" && len(k) <= 1024 && utf8.ValidString(k) && !strings.ContainsRune(k, 0)
}

// handleAPIStoreVersions is GET .../store/versions?key=[&after=]: `carlos
// store versions`. One page of a key's versions, newest first, at most 100,
// and "next", the after for the following page ("" when there is none), so
// every retained version can be listed however many a writer piled on top
// (Astra round 1 P1). It writes nothing and takes no lock.
func (s *Server) handleAPIStoreVersions(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimStoreVersioningUnsupportedMsg)
		return
	}
	if !s.versioningConfiguredOr(w) {
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	key := r.URL.Query().Get("key")
	if key == "" {
		jsonErrorCode(w, http.StatusBadRequest, versionsCodeNoKey, versioningText("versions.no_key"))
		return
	}
	if !validObjectKey(key) {
		jsonErrorCode(w, http.StatusBadRequest, versionsCodeBadKey, versioningText("versions.bad_key", key))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, ok := s.versionedStore(ctx, w, acct, app, env)
	if !ok {
		return
	}
	versions, next, err := s.storeVersionerFor(acct.Sqid, app, env, rec).ListVersions(ctx, rec.Provisioned.Bucket, key,
		r.URL.Query().Get("after"), objstore.MaxListedVersions)
	if err != nil {
		versioningInternal(w, "list "+acct.Sqid+"/"+app, err, "could not list this object's versions — try again")
		return
	}
	if versions == nil {
		versions = []objstore.ObjectVersion{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"environment": env, "key": key, "versions": versions, "next": next})
}

// handleAPIStoreRestore is POST .../store/restore: `carlos store restore`.
// After apiAccountApp, in order: a host-claim console (409), not switched
// on (503), the walk gates, ?environment=, the body, the key. Then under the
// store's walk lock, so a teardown cannot run between the lookup and the
// copy: the store must be provisioned and versioned, must not be refusing
// uploads for its plan (409 writes_denied), its bucket must really be
// Enabled (409 not_enabled), and the version, looked up by its id, must be
// one of the key's (409 no_version), hold bytes (409 delete_marker), not
// already be current (409 already_current), and be at most 5 GiB (409
// too_large). Then the copy (spec §6.4), which makes a new current version
// and removes nothing.
func (s *Server) handleAPIStoreRestore(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimStoreVersioningUnsupportedMsg)
		return
	}
	if !s.versioningConfiguredOr(w) {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	var body storeRestoreBody
	if !readJSONStrictLimit(w, r, &body, versioningBodyLimit) {
		return
	}
	if body.Key == "" {
		jsonErrorCode(w, http.StatusBadRequest, versionsCodeNoKey, versioningText("versions.no_key"))
		return
	}
	if !validObjectKey(body.Key) {
		jsonErrorCode(w, http.StatusBadRequest, versionsCodeBadKey, versioningText("versions.bad_key", body.Key))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	defer s.storeWalks.lock(acct.Sqid, app, env)()
	rec, ok := s.versionedStore(ctx, w, acct, app, env)
	if !ok {
		return
	}
	if rec.DenyMode() != objstore.DenyNone {
		jsonErrorCode(w, http.StatusConflict, restoreCodeWritesDenied, versioningText("restore.writes_denied"))
		return
	}
	bucket := rec.Provisioned.Bucket
	// The bucket must really be Enabled: a copy into a bucket that is not
	// (versioning not applied yet, or suspended by hand) writes a null
	// version, which replaces the key's current null version for good.
	state, err := s.storeVersionerFor(acct.Sqid, app, env, rec).ReadVersioning(ctx, bucket)
	if err != nil {
		versioningInternal(w, "restore read bucket "+acct.Sqid+"/"+app, err, versioningText("restore.failed", body.Key))
		return
	}
	if state.Status != "Enabled" {
		jsonErrorCode(w, http.StatusConflict, restoreCodeNotEnabled, versioningText("restore.not_enabled"))
		return
	}
	// Found by its id, however many newer versions there are.
	v, err := s.storeVersionerFor(acct.Sqid, app, env, rec).StatVersion(ctx, bucket, body.Key, body.VersionID)
	if errors.Is(err, objstore.ErrNoSuchVersion) || body.VersionID == "" {
		jsonErrorCode(w, http.StatusConflict, restoreCodeNoVersion, versioningText("restore.no_version", body.Key, body.VersionID))
		return
	}
	if err != nil {
		versioningInternal(w, "restore stat "+acct.Sqid+"/"+app, err, versioningText("restore.failed", body.Key))
		return
	}
	found := &v
	switch {
	case found.DeleteMarker:
		jsonErrorCode(w, http.StatusConflict, restoreCodeDeleteMarker, versioningText("restore.delete_marker", body.VersionID))
		return
	case found.Current:
		jsonErrorCode(w, http.StatusConflict, restoreCodeAlreadyCurrent, versioningText("restore.already_current", body.VersionID))
		return
	case found.Size > objstore.MaxRestoreBytes:
		jsonErrorCode(w, http.StatusConflict, restoreCodeTooLarge, versioningText("restore.too_large", body.VersionID))
		return
	}
	newID, err := claimAppCall(s, ctx, acct, app, "store-restore", func(ctx context.Context) (string, error) {
		return s.storeVersionerFor(acct.Sqid, app, env, rec).RestoreVersion(ctx, bucket, body.Key, body.VersionID)
	})
	if err != nil {
		versioningInternal(w, "restore copy "+acct.Sqid+"/"+app, err, versioningText("restore.failed", body.Key))
		return
	}
	s.audit(acct, app, addr, "store-restore", versioningText("audit.restore", body.Key, body.VersionID, storeEnvSuffix(env)))
	writeJSON(w, http.StatusOK, map[string]any{
		"environment": env, "key": body.Key, "restored_from": body.VersionID, "version_id": newID,
	})
}
