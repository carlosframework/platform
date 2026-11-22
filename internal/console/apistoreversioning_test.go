package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/svcrole"
)

// versioningFixture is a console that can version stores, with app
// titogo's store granted, and alice's CLI token (a member, a person).
type versioningFixture struct {
	*consoleFixture
	t      *testing.T
	prov   *objstore.MemProvisioner
	token  string
	bucket string
}

func newVersioningFixture(t *testing.T, code string, grant bool) *versioningFixture {
	t.Helper()
	fx, prov, token, _ := storeArmed(t, code)
	fx.srv.cfg.StoreDeployment.Versioning = true
	if grant {
		grantStore(t, fx, token)
	}
	return &versioningFixture{consoleFixture: fx, t: t, prov: prov, token: token,
		bucket: objstore.MintedBucketIn(fx.srv.cfg.StoreDeployment, fx.sqid, "titogo", "")}
}

type versioningReply struct {
	status int
	raw    string
	ans    versioningAnswer
	err    struct{ Error, Code string }
}

func (v *versioningFixture) call(method, path, token, body string) versioningReply {
	v.t.Helper()
	status, _, raw := rawReq(v.t, method, storeURL(v.consoleFixture, "titogo")+path, token, body)
	r := versioningReply{status: status, raw: raw}
	if status == http.StatusOK {
		_ = json.Unmarshal([]byte(raw), &r.ans)
	} else {
		_ = json.Unmarshal([]byte(raw), &r.err)
	}
	return r
}

func (v *versioningFixture) set(body string) versioningReply {
	v.t.Helper()
	return v.call(http.MethodPost, "/versioning", v.token, body)
}

func (v *versioningFixture) wantOK(r versioningReply) versioningAnswer {
	v.t.Helper()
	if r.status != http.StatusOK {
		v.t.Fatalf("status %d %s", r.status, r.raw)
	}
	return r.ans
}

func (v *versioningFixture) wantRefused(r versioningReply, status int, code string) {
	v.t.Helper()
	if r.status != status || r.err.Code != code {
		v.t.Fatalf("got %d %s, want %d %s", r.status, r.raw, status, code)
	}
}

func (v *versioningFixture) record() *objstore.Record {
	v.t.Helper()
	return storedRecord(v.t, v.consoleFixture, "titogo")
}

func TestVersioningDoorsRefuseWhenNotSwitchedOn(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-off", true)
	v.srv.cfg.StoreDeployment.Versioning = false
	for _, r := range []versioningReply{
		v.set(`{"enabled":true}`),
		v.call(http.MethodGet, "/versioning", v.token, ""),
		v.call(http.MethodGet, "/versions?key=k", v.token, ""),
		v.call(http.MethodPost, "/restore", v.token, `{"key":"k","version_id":"v"}`),
		v.call(http.MethodPost, "", v.token, `{"versioning":{}}`),
	} {
		v.wantRefused(r, http.StatusServiceUnavailable, versioningCodeNotConfigured)
	}
	if v.record().Versioning != nil {
		t.Fatal("a refused door wrote a versioning block")
	}
}

// On, the bucket is versioned with the platform's rule at once, and status
// reads it back as in place. Off suspends it and keeps the rule.
func TestVersioningOnProvisionedStoreAndNoOff(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-on", true)
	got := v.wantOK(v.set(`{"enabled":true}`))
	if got.Versioning != "on" || got.KeepDays != 30 || got.Bucket != versioningBucketInPlace {
		t.Fatalf("on = %+v", got)
	}
	if b := v.prov.VersioningOf(v.bucket); b.Status != "Enabled" || b.KeepDays != 30 {
		t.Fatalf("bucket = %+v", b)
	}
	rec := v.record()
	if rec.Versioning == nil || !rec.Versioning.Enabled || rec.Versioning.KeepDays != 30 || rec.Versioning.By != "alice@keymail.dev" {
		t.Fatalf("record = %+v", rec.Versioning)
	}
	if st := v.wantOK(v.call(http.MethodGet, "/versioning", v.token, "")); st.Bucket != versioningBucketInPlace {
		t.Fatalf("status = %+v", st)
	}
	// The plain store status carries the block too.
	_, _, raw := rawReq(t, http.MethodGet, storeURL(v.consoleFixture, "titogo"), v.token, "")
	if !strings.Contains(raw, `"versioning":{"enabled":true,"keep_days":30`) {
		t.Fatalf("store status lacks the block: %s", raw)
	}

	// There is no off (Astra round 1 P1): a suspended bucket lets the app's
	// own writes replace null versions. The bucket stays Enabled.
	v.wantRefused(v.set(`{"enabled":false}`), http.StatusBadRequest, versioningCodePermanent)
	if b := v.prov.VersioningOf(v.bucket); b.Status != "Enabled" || b.KeepDays != 30 {
		t.Fatalf("after a refused off: bucket = %+v", b)
	}
	if rec := v.record(); rec.Versioning == nil || !rec.Versioning.Enabled {
		t.Fatalf("after a refused off: record = %+v", rec.Versioning)
	}
}

// Off is refused on any store, and writes nothing.
func TestVersioningOffNeverOnWritesNothing(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-never", true)
	before, beforeTag := rawStoreRecord(t, v.consoleFixture)
	v.wantRefused(v.set(`{"enabled":false}`), http.StatusBadRequest, versioningCodePermanent)
	after, afterTag := rawStoreRecord(t, v.consoleFixture)
	if string(before) != string(after) || beforeTag != afterTag {
		t.Fatal("off on a never-versioned store wrote the record")
	}
	if b := v.prov.VersioningOf(v.bucket); b.Status != "" {
		t.Fatalf("bucket = %+v", b)
	}
}

// keep_days is 30 to 365 and can be raised, never lowered.
func TestVersioningKeepDays(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-days", true)
	v.wantRefused(v.set(`{"enabled":true,"keep_days":7}`), http.StatusBadRequest, versioningCodeBadKeepDays)
	v.wantRefused(v.set(`{"enabled":true,"keep_days":400}`), http.StatusBadRequest, versioningCodeBadKeepDays)
	if v.record().Versioning != nil {
		t.Fatal("a refused keep_days wrote the block")
	}
	if got := v.wantOK(v.set(`{"enabled":true,"keep_days":90}`)); got.KeepDays != 90 {
		t.Fatalf("raised = %+v", got)
	}
	v.wantRefused(v.set(`{"enabled":true,"keep_days":60}`), http.StatusConflict, versioningCodeKeepDaysLower)
	v.wantRefused(v.set(`{"enabled":false,"keep_days":30}`), http.StatusBadRequest, versioningCodePermanent)
	// Omitted keeps the store's own.
	if got := v.wantOK(v.set(`{"enabled":true}`)); got.KeepDays != 90 {
		t.Fatalf("omitted = %+v", got)
	}
	if b := v.prov.VersioningOf(v.bucket); b.KeepDays != 90 {
		t.Fatalf("bucket = %+v", b)
	}
}

// The setter takes no service credential, even an Admin one: an app must
// not be able to weaken its own store's history. Reads take Admin.
func TestVersioningSetterIsPersonOnly(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-svc", true)
	admin := serviceToken(t, v.st, OpsAccountID, "ops-bot", "titogo", svcrole.Admin)
	if r := v.call(http.MethodPost, "/versioning", admin, `{"enabled":true}`); r.status == http.StatusOK {
		t.Fatalf("an Admin service credential turned versioning on: %s", r.raw)
	}
	if v.record().Versioning != nil {
		t.Fatal("the refused service credential wrote the block")
	}
	if r := v.call(http.MethodGet, "/versioning", admin, ""); r.status != http.StatusOK {
		t.Fatalf("an Admin service credential could not read status: %d %s", r.status, r.raw)
	}
}

// A store set up for media conversion or browser uploads is refused.
func TestVersioningRefusesAMediaStore(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-media", true)
	rec := v.record()
	at := time.Now().UTC()
	rec.Conversion = &objstore.Conversion{Incarnation: "0123456789abcdef0123456789abcdef", VerifiedAt: &at}
	_, etag := rawStoreRecord(t, v.consoleFixture)
	if _, err := objstore.Put(context.Background(), v.rel, v.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	v.wantRefused(v.set(`{"enabled":true}`), http.StatusConflict, versioningCodeInUseByMedia)
	if v.record().Versioning != nil || v.prov.VersioningOf(v.bucket).Status != "" {
		t.Fatal("the refusal changed the record or the bucket")
	}
}

// A lifecycle rule the platform did not write is refused before anything is
// recorded.
func TestVersioningRefusesAForeignLifecycleRule(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-foreign", true)
	v.prov.SetForeignRule(v.bucket, true)
	before, _ := rawStoreRecord(t, v.consoleFixture)
	v.wantRefused(v.set(`{"enabled":true}`), http.StatusConflict, versioningCodeLifecycleInUse)
	if after, _ := rawStoreRecord(t, v.consoleFixture); string(after) != string(before) {
		t.Fatal("the refusal wrote the record")
	}
}

// A store declared but not yet granted records the wish; the grant that
// makes its bucket versions it.
func TestVersioningDeclaredStoreAppliedAtGrant(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-declared", false)
	v.wantRefused(v.set(`{"enabled":true}`), http.StatusNotFound, versioningCodeNoStore)
	declareStore(t, v.consoleFixture, v.token)
	if got := v.wantOK(v.set(`{"enabled":true}`)); got.Bucket != versioningBucketPending {
		t.Fatalf("declared = %+v", got)
	}
	grantStore(t, v.consoleFixture, v.token)
	if b := v.prov.VersioningOf(v.bucket); b.Status != "Enabled" || b.KeepDays != 30 {
		t.Fatalf("bucket after grant = %+v", b)
	}
}

// `carlos store create --versioning` declares a store born versioned; an
// existing store is refused and pointed at the versioning door.
func TestStoreCreateWithVersioning(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-create", false)
	v.wantRefused(v.call(http.MethodPost, "", v.token, `{"versioning":{"keep_days":7}}`), http.StatusBadRequest, versioningCodeBadKeepDays)
	if status, _, raw := rawReq(t, http.MethodPost, storeURL(v.consoleFixture, "titogo"), v.token, `{"versioning":{"keep_days":60}}`); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, raw)
	}
	rec := v.record()
	if rec.Declared == nil || rec.Versioning == nil || !rec.Versioning.Enabled || rec.Versioning.KeepDays != 60 {
		t.Fatalf("record = %+v", rec)
	}
	grantStore(t, v.consoleFixture, v.token)
	if b := v.prov.VersioningOf(v.bucket); b.Status != "Enabled" || b.KeepDays != 60 {
		t.Fatalf("bucket after grant = %+v", b)
	}
	v.wantRefused(v.call(http.MethodPost, "", v.token, `{"versioning":{}}`), http.StatusConflict, versioningCodeExisting)
}

// Create follows the setter's retention rule on a declared store: omitted
// keeps the record's retention, lower is refused (Astra round 1 P2).
func TestStoreCreateNeverLowersRetention(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-create-lower", false)
	declareStore(t, v.consoleFixture, v.token)
	v.wantOK(v.set(`{"enabled":true,"keep_days":90}`))
	v.wantRefused(v.call(http.MethodPost, "", v.token, `{"versioning":{"keep_days":60}}`), http.StatusConflict, versioningCodeKeepDaysLower)
	if status, _, raw := rawReq(t, http.MethodPost, storeURL(v.consoleFixture, "titogo"), v.token, `{"versioning":{}}`); status != http.StatusOK {
		t.Fatalf("create with retention omitted = %d %s", status, raw)
	}
	if rec := v.record(); rec.Versioning == nil || rec.Versioning.KeepDays != 90 {
		t.Fatalf("record = %+v, want 90 days kept", rec.Versioning)
	}
}

// Create with versioning takes a person, even though an ordinary create
// admits an Admin service credential (Astra round 1 P2).
func TestStoreCreateVersioningIsPersonOnly(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-create-svc", false)
	admin := serviceToken(t, v.st, OpsAccountID, "ops-bot", "titogo", svcrole.Admin)
	v.wantRefused(v.call(http.MethodPost, "", admin, `{"versioning":{}}`), http.StatusForbidden, versioningCodePersonOnly)
	if rec := v.record(); rec != nil {
		t.Fatalf("the refused create wrote %+v", rec)
	}
	if status, _, raw := rawReq(t, http.MethodPost, storeURL(v.consoleFixture, "titogo"), admin, `{}`); status != http.StatusOK {
		t.Fatalf("an ordinary create by the same credential = %d %s", status, raw)
	}
}

type versionsReply struct {
	Key      string                   `json:"key"`
	Versions []objstore.ObjectVersion `json:"versions"`
}

// The listing, and a restore that copies an old version back without
// deleting anything, with every refusal on the way.
func TestVersionsAndRestore(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-restore", true)
	v.wantRefused(v.call(http.MethodGet, "/versions?key=k", v.token, ""), http.StatusConflict, versionsCodeNotVersioned)
	v.wantOK(v.set(`{"enabled":true}`))
	v.prov.PutObject(v.bucket, "blobs/a", []byte("good"))
	v.prov.PutObject(v.bucket, "blobs/a", []byte("garbage"))

	v.wantRefused(v.call(http.MethodGet, "/versions", v.token, ""), http.StatusBadRequest, versionsCodeNoKey)
	r := v.call(http.MethodGet, "/versions?key="+url.QueryEscape("blobs/a"), v.token, "")
	if r.status != http.StatusOK {
		t.Fatalf("versions = %d %s", r.status, r.raw)
	}
	var list versionsReply
	if err := json.Unmarshal([]byte(r.raw), &list); err != nil || len(list.Versions) != 2 || !list.Versions[0].Current {
		t.Fatalf("versions = %s", r.raw)
	}
	current, old := list.Versions[0].VersionID, list.Versions[1].VersionID

	restore := func(key, version string) versioningReply {
		b, _ := json.Marshal(map[string]string{"key": key, "version_id": version})
		return v.call(http.MethodPost, "/restore", v.token, string(b))
	}
	v.wantRefused(restore("", old), http.StatusBadRequest, versionsCodeNoKey)
	v.wantRefused(restore("blobs/a", "nope"), http.StatusConflict, restoreCodeNoVersion)
	v.wantRefused(restore("blobs/a", current), http.StatusConflict, restoreCodeAlreadyCurrent)
	if r := restore("blobs/a", old); r.status != http.StatusOK {
		t.Fatalf("restore = %d %s", r.status, r.raw)
	}
	if got := string(v.prov.Buckets[v.bucket]["blobs/a"]); got != "good" {
		t.Fatalf("current after restore = %q", got)
	}
	if h := v.prov.VersioningOf(v.bucket).History["blobs/a"]; len(h) != 3 {
		t.Fatalf("restore changed the history: %d versions", len(h))
	}

	v.prov.DeleteObject(v.bucket, "blobs/a")
	marker := v.prov.VersioningOf(v.bucket).History["blobs/a"][3].ID
	v.wantRefused(restore("blobs/a", marker), http.StatusConflict, restoreCodeDeleteMarker)
	// A deleted object comes back by restoring the version before the delete.
	if r := restore("blobs/a", old); r.status != http.StatusOK {
		t.Fatalf("restore after delete = %d %s", r.status, r.raw)
	}
	if got := string(v.prov.Buckets[v.bucket]["blobs/a"]); got != "good" {
		t.Fatalf("current after undelete = %q", got)
	}

	// A bucket that is not Enabled (suspended by hand) is refused: a copy
	// there would replace the current null version (Astra round 1 P1).
	v.prov.SetStatus(v.bucket, "Suspended")
	v.wantRefused(restore("blobs/a", old), http.StatusConflict, restoreCodeNotEnabled)
	v.prov.SetStatus(v.bucket, "Enabled")

	// A store refusing uploads for its plan refuses a restore too.
	rec := v.record()
	rec.WritesDenied = &objstore.WritesDenied{Reason: "plan storage", At: time.Now().UTC()}
	_, etag := rawStoreRecord(t, v.consoleFixture)
	if _, err := objstore.Put(context.Background(), v.rel, v.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	v.wantRefused(restore("blobs/a", old), http.StatusConflict, restoreCodeWritesDenied)
}

// A writer piling more than a page of versions on a key cannot hide the old
// ones: the listing pages with after/next, and restore finds a version by
// its id however deep it is (Astra round 1 P1).
func TestRestoreReachesAVersionPastThePage(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-deep", true)
	v.wantOK(v.set(`{"enabled":true}`))
	v.prov.PutObject(v.bucket, "k", []byte("good"))
	for i := 0; i < objstore.MaxListedVersions+3; i++ {
		v.prov.PutObject(v.bucket, "k", []byte("garbage"))
	}
	good := v.prov.VersioningOf(v.bucket).History["k"][0].ID
	var page struct {
		Versions []objstore.ObjectVersion `json:"versions"`
		Next     string                   `json:"next"`
	}
	r := v.call(http.MethodGet, "/versions?key=k", v.token, "")
	if err := json.Unmarshal([]byte(r.raw), &page); err != nil || len(page.Versions) != objstore.MaxListedVersions || page.Next == "" {
		t.Fatalf("first page = %d versions, next %q (%d)", len(page.Versions), page.Next, r.status)
	}
	r = v.call(http.MethodGet, "/versions?key=k&after="+url.QueryEscape(page.Next), v.token, "")
	page.Versions, page.Next = nil, ""
	if err := json.Unmarshal([]byte(r.raw), &page); err != nil || len(page.Versions) != 4 || page.Next != "" || page.Versions[3].VersionID != good {
		t.Fatalf("second page = %s", r.raw)
	}
	b, _ := json.Marshal(map[string]string{"key": "k", "version_id": good})
	if r := v.call(http.MethodPost, "/restore", v.token, string(b)); r.status != http.StatusOK {
		t.Fatalf("restore of the oldest = %d %s", r.status, r.raw)
	}
	if got := string(v.prov.Buckets[v.bucket]["k"]); got != "good" {
		t.Fatalf("current after restore = %q", got)
	}
}

// Media conversion and browser uploads never trust a versioned store, even
// one with a verification on record.
func TestMediaStoreCheckRefusesAVersionedStore(t *testing.T) {
	fx, _, _, token := grantedMediaStore(t, "code-ver-mediacheck")
	rec := storedRecord(t, fx, "titogo")
	at := time.Now().UTC()
	rec.Conversion = &objstore.Conversion{Incarnation: "0123456789abcdef0123456789abcdef", VerifiedAt: &at}
	rec.Versioning = &objstore.Versioning{Enabled: true, KeepDays: 30, At: at, By: "alice@keymail.dev"}
	_, etag := rawStoreRecord(t, fx)
	if _, err := objstore.Put(context.Background(), fx.rel, fx.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	_ = token
	_, code, check, err := fx.srv.mediaStoreEligible(context.Background(), mediaAcct(fx), "titogo")
	if err != nil || code != mediaCodeStoreUnverified || check != "versioning" {
		t.Fatalf("eligible = %q %q %v, want store_unverified versioning", code, check, err)
	}
}

// stubVersionLister pages a fixed listing.
type stubVersionLister struct {
	pages []*awss3.ListObjectVersionsOutput
}

func (s *stubVersionLister) ListObjectVersions(_ context.Context, in *awss3.ListObjectVersionsInput, _ ...func(*awss3.Options)) (*awss3.ListObjectVersionsOutput, error) {
	if in.EncodingType != s3types.EncodingTypeUrl {
		panic("the sizing sweep listed versions without URL-encoded keys (objstore.ListObjectVersionsPage)")
	}
	out := s.pages[0]
	s.pages = s.pages[1:]
	return out, nil
}

// A versioned store is sized by every version, current and not; delete
// markers hold nothing.
func TestSumVersionBytesCountsEveryVersion(t *testing.T) {
	api := &stubVersionLister{pages: []*awss3.ListObjectVersionsOutput{
		{IsTruncated: aws.Bool(true), NextKeyMarker: aws.String("a"), NextVersionIdMarker: aws.String("2"),
			Versions:      []s3types.ObjectVersion{{Size: aws.Int64(10), IsLatest: aws.Bool(true)}, {Size: aws.Int64(20)}},
			DeleteMarkers: []s3types.DeleteMarkerEntry{{Key: aws.String("b")}}},
		{Versions: []s3types.ObjectVersion{{Size: aws.Int64(5)}}},
	}}
	n, err := sumVersionBytes(context.Background(), api, "b")
	if err != nil || n != 35 {
		t.Fatalf("sum = %d, %v, want 35", n, err)
	}
}

// The storage sweep asks for a versioned sizing exactly for a store with a
// versioning block.
func TestStorageSweepSizesVersionedStoresByVersion(t *testing.T) {
	v := newVersioningFixture(t, "code-ver-size", true)
	var asked []bool
	v.srv.storeSizer = func(_ context.Context, _ *objstore.Provisioned, versioned bool) (int64, error) {
		asked = append(asked, versioned)
		return 1, nil
	}
	if _, err := v.srv.sizeStore(context.Background(), v.record().Provisioned, v.record().Versioning != nil); err != nil {
		t.Fatal(err)
	}
	v.wantOK(v.set(`{"enabled":true}`))
	if _, err := v.srv.sizeStore(context.Background(), v.record().Provisioned, v.record().Versioning != nil); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || asked[0] || !asked[1] {
		t.Fatalf("asked = %v", asked)
	}
}
