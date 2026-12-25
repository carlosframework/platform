package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/carlosframework/platform/internal/mediajobs"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/storecfg"
)

// The door codes mediaStoreEligible answers (media conversion spec §5.2).
// Their messages are the copy deck's media.no_store and
// media.store_unverified, the latter filled with the media.check.<check>
// phrase; the doors that call this own the wording.
const (
	mediaCodeNoStore         = "no_store"
	mediaCodeStoreUnverified = "store_unverified"
	// mediaCodeStoreRegion: a store in another region (objstore
	// ForeignRegion). Its check is the store's region.
	mediaCodeStoreRegion = "store_in_another_region"
)

// mediaRefuseStoreRegion answers mediaCodeStoreRegion: browser uploads and
// conversion are not supported yet for a store in another region.
func mediaRefuseStoreRegion(w http.ResponseWriter, region string) {
	mediaRefuse(w, http.StatusConflict, mediaCodeStoreRegion, mediaText("media.store_region", region))
}

// errStoreBucketsUnset: a console with no way to read bucket settings or
// tags. A deployment fault, not the member's.
var errStoreBucketsUnset = errors.New("console: store verification is not configured (no StoreBuckets)")

// mediaStoreEligible is mediaStoreCheck for the door: the app's own store,
// for an account in hand.
func (s *Server) mediaStoreEligible(ctx context.Context, acct *Account, app string) (rec *objstore.Record, code, check string, err error) {
	return s.mediaStoreCheck(ctx, acct.Sqid, app)
}

// mediaStoreCheck says whether the app's own store may be used for media
// conversion and browser uploads (spec §5.2, amendment A3), and answers its
// record when it may. The submission door (through mediaStoreEligible) and
// dispatch (through mediaStoreFacts) both call it, so the two can never
// disagree about a store.
//
// The caller holds the app's store walk lock (storeWalks.lock(acct, app,
// "")), so a teardown cannot run between this check and what the caller
// does next. No SQLite transaction may be open: every step below but the
// first is a network call.
//
//   - no record, or no Provisioned block: code no_store.
//   - a store in another region: code store_in_another_region, check its
//     region, nothing read from the bucket. The console's bucket settings
//     client reaches the deployment's own region only, so this is the one
//     place browser uploads and conversion refuse such a store before any
//     S3 call; supporting it is later work.
//   - a versioning block (store versioning spec §7): code store_unverified,
//     check versioning, nothing read from the bucket.
//   - the bucket's incarnation tag is read on every call. A Conversion block
//     that is verified and whose incarnation equals the tag: eligible, with
//     nothing else read from the bucket.
//   - otherwise (no block, no tag, a tag that differs: a recreated bucket
//     carries none) the bucket's settings are checked (storecfg.Verify). A
//     failure is code store_unverified with the failing check, and writes
//     nothing. A pass mints a fresh incarnation, tags the bucket with it
//     (keeping the bucket's other tags), then records Conversion{that
//     incarnation, VerifiedAt now} keeping any Uploads block, in a write
//     conditional on the record as read.
//
// Either write failing leaves the tag and the record disagreeing, or the
// record unchanged, so the store stays ineligible and the next call checks
// it again. code is "" when eligible. err is a failure to find out (a
// record or tags that cannot be read, a bucket that cannot be inspected, a
// lost write); the caller answers it as an internal error, never as a
// refusal, and never as eligible.
func (s *Server) mediaStoreCheck(ctx context.Context, sqid, app string) (rec *objstore.Record, code, check string, err error) {
	rec, etag, err := objstore.GetIn(ctx, s.cfg.Releases, sqid, app, "")
	if err != nil {
		return nil, "", "", fmt.Errorf("console: media store %s/%s: read record: %w", sqid, app, err)
	}
	if rec == nil || rec.Provisioned == nil {
		return rec, mediaCodeNoStore, "", nil
	}
	// A store that was ever asked to be versioned is never eligible, even
	// with a verification on record (store versioning spec §7): conversion
	// and browser uploads need versioning off and own the bucket's lifecycle
	// configuration. A fresh verification would refuse its bucket anyway
	// (storecfg.Verify's versioning check); this also covers a verification
	// recorded before the block, which the versioning door refuses but a
	// race could still leave behind.
	if rec.Versioning != nil {
		return rec, mediaCodeStoreUnverified, storecfg.CheckVersioning, nil
	}
	if region, foreign := objstore.ForeignRegion(rec, s.cfg.StoreDeployment); foreign {
		return rec, mediaCodeStoreRegion, region, nil
	}
	b := s.mediaCfg().StoreBuckets
	if b == nil {
		return nil, "", "", errStoreBucketsUnset
	}
	bucket := rec.Provisioned.Bucket
	tag, err := storecfg.ReadIncarnation(ctx, b, bucket)
	if err != nil {
		return nil, "", "", fmt.Errorf("console: media store %s/%s: %w", sqid, app, err)
	}
	if c := rec.Conversion; c != nil && c.VerifiedAt != nil && storecfg.ValidIncarnation(c.Incarnation) && tag == c.Incarnation {
		return rec, "", "", nil
	}
	facts, err := b.Inspect(ctx, bucket)
	if err != nil {
		return nil, "", "", fmt.Errorf("console: media store %s/%s: inspect bucket %s: %w", sqid, app, bucket, err)
	}
	want := storecfg.Want{
		Bucket:     bucket,
		MintedName: objstore.MintedBucketIn(s.cfg.StoreDeployment, sqid, app, ""),
		Account:    s.mediaCfg().StoreAccountID,
		Region:     rec.Provisioned.Region,
	}
	var uploads *objstore.Uploads
	if rec.Conversion != nil {
		uploads = rec.Conversion.Uploads
	}
	if uploads != nil {
		want.LifecycleHash, want.CORSHash = uploads.LifecycleHash, uploads.CORSHash
	}
	if failed := storecfg.Verify(facts, want); failed != "" {
		return rec, mediaCodeStoreUnverified, failed, nil
	}
	inc, err := storecfg.NewIncarnation()
	if err != nil {
		return nil, "", "", err
	}
	// The tag first: a record naming an incarnation the bucket never carried
	// would be as untrusted as none, but a bucket tagged and never recorded
	// is simply verified again next time. Either order fails closed; this one
	// never leaves a record that looks verified on its own.
	if err := storecfg.WriteIncarnation(ctx, b, bucket, inc); err != nil {
		return nil, "", "", fmt.Errorf("console: media store %s/%s: %w", sqid, app, err)
	}
	now := s.now().UTC()
	rec.Conversion = &objstore.Conversion{Incarnation: inc, VerifiedAt: &now, Uploads: uploads}
	if _, err := objstore.PutIn(ctx, s.cfg.Releases, sqid, app, "", rec, etag); err != nil {
		return nil, "", "", fmt.Errorf("console: media store %s/%s: record verification: %w", sqid, app, err)
	}
	return rec, "", "", nil
}

// mediaStoreFacts is mediaStoreCheck in the shape dispatch re-checks
// (mediajobs.StoreGuard.Current): the console's StoreGuard answers Current
// with this, under the same walk lock, outside any transaction. A store
// that is not eligible answers no incarnation, so every queued row of it
// fails store_changed; a store verified afresh answers its new one, which
// no queued row carries. An error leaves the row queued.
func (s *Server) mediaStoreFacts(ctx context.Context, sqid, app string) (mediajobs.StoreFacts, error) {
	rec, code, _, err := s.mediaStoreCheck(ctx, sqid, app)
	if err != nil {
		return mediajobs.StoreFacts{}, err
	}
	if code == mediaCodeNoStore {
		return mediajobs.StoreFacts{}, nil
	}
	f := mediajobs.StoreFacts{
		Exists:       true,
		Bucket:       rec.Provisioned.Bucket,
		Region:       rec.Provisioned.Region,
		WritesDenied: rec.DenyMode() != objstore.DenyNone,
	}
	if code == "" {
		f.Incarnation = rec.Conversion.Incarnation
	}
	return f, nil
}
