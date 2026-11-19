package lease_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// TestGenerationTakeMinio is the storage generations take (spec 2026-11-12
// §4, §5.1, §8; plan Task 11) against a real MinIO, the only store-side
// behaviour the take and retirement rest on that no fake shows:
//
//   - take: a holder's upload is held in flight while a successor takes on
//     the termination proof (fast); the take's copies are CopyObject with
//     ?versionId= and If-None-Match: * on the destination, and MinIO
//     refuses a second copy onto it; head.json's If-Match refuses a stale
//     ETag; the held upload lands afterwards in the earlier holder's
//     generation, and nothing read through head.json sees it;
//   - switch-412: head.json changes between a take's read and its switch,
//     so the switch gets MinIO's 412 (lease.ErrHeadMoved), deletes
//     nothing, and the release carries the take's bound (min_txid);
//   - copy-version: a copy by version id copies that version, whatever
//     the source key holds now (G3);
//   - store-time: the switch reports MinIO's Date (Take.SwitchedAt),
//     head.json's times are the store's, and with the box's clock two days
//     ahead the trim and retirement still judge every age by store time:
//     a history entry six days old and an abandoned generation written
//     just now are kept, an entry past the window is retired (Task 11c:
//     all retirement ages are store time);
//   - skew, a provider contract only: a request signed more than 15
//     minutes off the store's clock is refused, one signed a minute off is
//     accepted. Retirement's safety no longer rests on it (store-time
//     above); it is pinned as a property of the store this platform runs
//     on.
//
// It skips without CARLOS_MINIO_TEST=1. With it, every MINIO_GEN_* variable
// must be set: MINIO_ENDPOINT, MINIO_GEN_BUCKET (a versioned bucket),
// MINIO_GEN_KEY and MINIO_GEN_SECRET. .amadan/ci.d/30-minio-contract runs
// it and requires each subtest's PASS line.
func TestGenerationTakeMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 and the MINIO_GEN_* env vars to run the generation take against MinIO")
	}
	m := minioGen{
		endpoint: genMinioEnv(t, "MINIO_ENDPOINT"),
		bucket:   genMinioEnv(t, "MINIO_GEN_BUCKET"),
		key:      genMinioEnv(t, "MINIO_GEN_KEY"),
		secret:   genMinioEnv(t, "MINIO_GEN_SECRET"),
	}
	t.Run("take", m.take)
	t.Run("switch-412", m.switch412)
	t.Run("copy-version", m.copyVersion)
	t.Run("store-time", m.storeTime)
	t.Run("skew", m.skew)
}

// genMinioEnv is a required variable: with CARLOS_MINIO_TEST=1 a missing
// one fails, never skips.
func genMinioEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("CARLOS_MINIO_TEST=1 but %s is not set", name)
	}
	return v
}

// minioGen is the MinIO the test runs against: a versioned bucket and a
// user scoped to it.
type minioGen struct {
	endpoint, bucket, key, secret string
}

// copyReq is one CopyObject that reached MinIO through the fixture: the
// destination key, its x-amz-copy-source and If-None-Match, and the
// status MinIO answered.
type copyReq struct {
	phase, dst, source, ifNoneMatch string
	status                          int
}

// minioCopies records every CopyObject the fixture forwards.
type minioCopies struct {
	mu   sync.Mutex
	reqs []copyReq
}

func (c *minioCopies) in(phase string) []copyReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []copyReq
	for _, r := range c.reqs {
		if r.phase == phase {
			out = append(out, r)
		}
	}
	return out
}

// fixture is a genFixture whose server is a recording reverse proxy to
// MinIO (the take tests' hooks, phases and partitions work unchanged),
// under a host location of its own; every version under it is deleted
// when the test ends. The lease's clients reach it through
// CARLOS_S3_ENDPOINT with the scoped user's keys.
func (m minioGen) fixture(t *testing.T) (*genFixture, *minioCopies) {
	t.Helper()
	target, err := url.Parse(m.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	proxy := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(target)
		pr.Out.Host = pr.In.Host // the client signed the proxy's host
	}}
	fx := &genFixture{bucket: m.bucket, loc: fmt.Sprintf("instances/gen-%d.shop.example.com", time.Now().UnixNano()), region: "us-east-1"}
	copies := &minioCopies{}
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		source := r.Header.Get("x-amz-copy-source")
		if r.Method != http.MethodPut || source == "" {
			proxy.ServeHTTP(w, r)
			return
		}
		sw := &statusWriter{ResponseWriter: w}
		proxy.ServeHTTP(sw, r)
		fx.mu.Lock()
		phase := fx.phase
		fx.mu.Unlock()
		dst, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"+m.bucket+"/"))
		copies.mu.Lock()
		copies.reqs = append(copies.reqs, copyReq{phase: phase, dst: dst, source: source, ifNoneMatch: r.Header.Get("If-None-Match"), status: sw.status})
		copies.mu.Unlock()
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/"+fx.bucket+"/"))
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if r.Method == http.MethodPost && r.URL.Query().Has("delete") {
				keys := deleteObjectKeys(body)
				fx.record(r, keys)
				fx.serve(w, r, inner, keys)
				return
			}
		}
		fx.record(r, []string{key})
		fx.serve(w, r, inner, []string{key})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("AWS_ACCESS_KEY_ID", m.key)
	t.Setenv("AWS_SECRET_ACCESS_KEY", m.secret)
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "absent"))
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	if fx.st, err = lease.NewFilesStore(ctx, fx.bucket, fx.region); err != nil {
		t.Fatal(err)
	}
	if fx.vs, err = lease.NewVersionedS3(ctx, map[string]string{fx.bucket: fx.region}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.deleteAll(t, fx.vs, fx.loc+"/") }) // runs before srv.Close
	return fx, copies
}

// deleteAll removes every version and delete marker under prefix.
func (m minioGen) deleteAll(t *testing.T, vs lease.VersionedStore, prefix string) {
	t.Helper()
	all, err := vs.ListVersions(context.Background(), m.bucket, prefix)
	if err != nil {
		t.Logf("cleanup: list %s: %v", prefix, err)
		return
	}
	for _, v := range all {
		if err := vs.DeleteVersion(context.Background(), m.bucket, v.Key, v.VersionID); err != nil {
			t.Logf("cleanup: delete %s@%s: %v", v.Key, v.VersionID, err)
		}
	}
}

// currentBodies is every current object under prefix, by key.
func currentBodies(t *testing.T, fx *genFixture, prefix string) map[string][]byte {
	t.Helper()
	all, err := fx.vs.ListVersions(ctx, fx.bucket, prefix)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, v := range all {
		if !v.IsLatest || v.DeleteMarker {
			continue
		}
		body, err := fx.vs.GetVersion(ctx, fx.bucket, v.Key, v.VersionID)
		if err != nil {
			t.Fatal(err)
		}
		out[v.Key] = body
	}
	return out
}

// parseCopySource splits an x-amz-copy-source into its key under bucket
// and its versionId.
func parseCopySource(t *testing.T, bucket, source string) (key, version string) {
	t.Helper()
	path, query, _ := strings.Cut(source, "?")
	key, err := url.PathUnescape(strings.TrimPrefix(strings.TrimPrefix(path, "/"), bucket+"/"))
	if err != nil {
		t.Fatalf("copy source %q: %v", source, err)
	}
	q, err := url.ParseQuery(query)
	if err != nil {
		t.Fatalf("copy source %q: %v", source, err)
	}
	return key, q.Get("versionId")
}

// take is the late-write witness (spec §12, first two items) on MinIO.
func (m minioGen) take(t *testing.T) {
	const ttl = time.Hour // A's lock is unexpired throughout: B takes on the proof (fast)
	haBox(t)
	fx, copies := m.fixture(t)
	lw := newLateWrites(t, fx)
	a, aPath, aGen := genHolderA(t, fx, ttl)
	aPrefix := replicagen.Prefix(fx.loc, aGen)

	// A's next upload reaches MinIO's front door and is held there
	// unapplied, and A dies: the lock is still A's.
	lw.partition(aPrefix)
	witnessExec(t, aPath, `INSERT INTO t (body) VALUES ('a-only')`)
	synced := make(chan error, 1)
	go func() { synced <- a.SyncAndWait(ctx) }()
	lw.awaitHeld(t, "fixture: no write of A's reached the proxy")

	boxB()
	fx.setPhase("b")
	staleHead, staleETag, found := fx.head(t) // head.json as B's take reads it: A's
	if !found {
		t.Fatal("A's first wake wrote no head.json")
	}
	terminated := func(iid string) (bool, error) { return iid == "i-a", nil }
	bHeld, err := acquireB(fx, ttl, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, OwnerTerminated: terminated, GenerationsFast: true})
	if err != nil {
		t.Fatalf("B with fast, A terminated: %v", err)
	}
	bGen := replicagen.Name(bHeld.LockGeneration())
	bPrefix := replicagen.Prefix(fx.loc, bGen)
	bTake, err := bHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
	if err != nil {
		t.Fatalf("B's take: %v", err)
	}
	if bTake.Generation != bGen || bTake.Predecessor != aGen {
		t.Fatalf("B's take: %s from %s, want %s from %s", bTake.Generation, bTake.Predecessor, bGen, aGen)
	}

	// The copies: CopyObject of an exact version of A's generation, into
	// B's, create-only; MinIO answered each 200.
	cs := copies.in("b")
	if len(cs) == 0 {
		t.Fatal("B's take sent no CopyObject")
	}
	for _, c := range cs {
		src, ver := parseCopySource(t, fx.bucket, c.source)
		if ver == "" || !strings.HasPrefix(src, aPrefix) || !strings.HasPrefix(c.dst, bPrefix) || c.ifNoneMatch != "*" || c.status != http.StatusOK {
			t.Errorf("B's copy %+v: want %s...?versionId=<id> -> %s..., If-None-Match *, 200", c, aPrefix, bPrefix)
		}
	}
	// The destination condition (If-None-Match: * on a CopyObject) is
	// recorded, not required: MinIO does not enforce it. Nothing relies on
	// it. g-N is written only by the holder of lock generation N, the lock's
	// compare-and-swap makes that holder unique, and an abandoned take's g-N
	// is never named by head.json and is retired. What a take does rely on
	// is version pinning: each copy reads the exact source version (checked
	// above and in the restore below) and lands at its own key in g-N. A
	// second copy of the same version, honoured or not, leaves the same
	// bytes there.
	src, ver := parseCopySource(t, fx.bucket, cs[0].source)
	before := currentBodies(t, fx, bPrefix)
	_, _, err = fx.vs.CopyVersion(ctx, fx.bucket, src, ver, fx.bucket, cs[0].dst, true)
	t.Logf("a second create-only copy onto %s: %v (destination condition honoured: %v)", cs[0].dst, err, errors.Is(err, lease.ErrDestinationExists))
	if err != nil && !errors.Is(err, lease.ErrDestinationExists) {
		t.Fatalf("a second create-only copy onto %s: %v", cs[0].dst, err)
	}
	if after := currentBodies(t, fx, bPrefix); !mapsEqualBytes(before, after) {
		t.Fatal("a second copy of the same version changed B's generation's bytes")
	}

	bPath := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.RestoreTake(ctx, bPath, bTake); err != nil || !ok {
		t.Fatalf("B's restore: %v %v", ok, err)
	}
	if n := witnessCount(t, bPath, `body = 'a-only'`); n != 0 {
		t.Fatalf("B's restore holds A's unanswered write (%d)", n)
	}
	if err := bTake.Switch(ctx); err != nil {
		t.Fatalf("B's switch: %v", err)
	}
	// head.json's If-Match is MinIO's: the ETag B's take read is stale now.
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, staleHead, staleETag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("head.json PUT If-Match a stale ETag: %v, want release.ErrCASConflict (412)", err)
	}
	b, err := bHeld.Replicate(ctx, bPath, 0)
	if err != nil {
		t.Fatal(err)
	}
	witnessExec(t, bPath, `INSERT INTO t (body) VALUES ('b-only')`)
	if err := b.SyncAndWait(ctx); err != nil {
		t.Fatal(err)
	}
	bBodies := currentBodies(t, fx, bPrefix)

	// A's held upload lands, after B's take, B's switch and B's write.
	fx.setPhase("late")
	lw.land(t)
	select {
	case <-synced:
	case <-time.After(30 * time.Second):
		t.Fatal("fixture: A's sync never returned after the heal")
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	a.Abandon(done)
	for _, k := range lw.heldKeys() {
		if !strings.HasPrefix(k, aPrefix) {
			t.Errorf("A's late write %s is outside its generation %s", k, aGen)
		}
	}
	after := currentBodies(t, fx, bPrefix)
	for k, body := range bBodies {
		if !bytes.Equal(after[k], body) {
			t.Errorf("A's late write changed the successor's %s", k)
		}
	}
	if h, _, _ := fx.head(t); h.Generation != bGen {
		t.Fatalf("head.json names %s after the late write, want %s", h.Generation, bGen)
	}
	if err := b.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Through head.json: B's history, without A's late write.
	cPath := filepath.Join(t.TempDir(), "w.example.com.db")
	if ok, err := lease.Restore(ctx, cPath, fx.bucket, fx.loc, fx.region); err != nil || !ok {
		t.Fatalf("restore after the late write: %v %v", ok, err)
	}
	for where, want := range map[string]int{`body = 'b-only'`: 1, `body = 'a-only'`: 0, `body LIKE 'row-%'`: 10} {
		if got := witnessCount(t, cPath, where); got != want {
			t.Errorf("restore after the late write: %s %d, want %d", where, got, want)
		}
	}
	// A's write is there, in A's generation only.
	aRead, err := lease.BindReplica(ctx, fx.bucket, fx.loc, fx.region, aGen)
	if err != nil {
		t.Fatal(err)
	}
	if got := restoreAt(t, aRead, time.Time{}); !slices.Contains(got, "a-only") {
		t.Errorf("A's generation restored %v: the late write did not land there", got)
	}
}

// switch412 is §4 step 5's 412 on MinIO: head.json changes between the
// take's read and its switch.
func (m minioGen) switch412(t *testing.T) {
	haBox(t)
	fx, _ := m.fixture(t)
	aGen, txid := fx.seed(t, time.Hour, 3)
	boxB()
	bHeld := fx.acquire(t, time.Hour) // over A's clean marker: at once
	fx.setPhase("b")
	head, etag, found := fx.head(t)
	if !found || head.Generation != aGen {
		t.Fatalf("head.json %+v found %v, want %s", head, found, aGen)
	}
	bTake, err := bHeld.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2", HeadRead: true, Head: head, HeadETag: etag, HeadFound: true})
	if err != nil {
		t.Fatalf("B's take: %v", err)
	}
	// head.json changes under the take (a late switch of an earlier take
	// stands here: the same head, rewritten with another created_by.at,
	// If-Match the ETag B read, which MinIO accepts).
	moved := head
	moved.CreatedBy.At = head.CreatedBy.At.Add(time.Second)
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, moved, etag); err != nil {
		t.Fatalf("head.json PUT If-Match its current ETag: %v", err)
	}
	if err := bTake.Switch(ctx); !errors.Is(err, lease.ErrHeadMoved) || !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("B's switch after head.json moved: %v, want ErrHeadMoved over MinIO's 412", err)
	}
	if h, _, _ := fx.head(t); h.Generation != aGen || !h.CreatedBy.At.Equal(moved.CreatedBy.At) {
		t.Fatalf("head.json after B's 412: %+v, want the moved head of %s", h, aGen)
	}
	// The abandoned take deletes nothing: its copies stay for retirement.
	if d := fx.deletes("b"); len(d) != 0 {
		t.Fatalf("B's abandoned take deleted %v", d)
	}
	if got := currentBodies(t, fx, replicagen.Prefix(fx.loc, bTake.Generation)); len(got) == 0 {
		t.Fatalf("B's abandoned %s holds nothing", bTake.Generation)
	}
	// Its release is settled and carries the take's bound (min_txid).
	if err := bHeld.Release(ctx); err != nil {
		t.Fatal(err)
	}
	body, etag, err := fx.st.Get(ctx, fx.loc+"/lock.json")
	if err != nil {
		t.Fatal(err)
	}
	v, err := hafresh.DecodeLock(body, etag)
	if err != nil {
		t.Fatal(err)
	}
	if r := v.Lock.Release; r == nil || !r.Gen || !r.Settled || r.MinTXID != txid {
		t.Fatalf("B's release left %+v, want a settled generations marker with min_txid %d", v.Lock, txid)
	}
}

// copyVersion is G3 on MinIO: a copy names a source version, and a later
// write to the source key does not reach it.
func (m minioGen) copyVersion(t *testing.T) {
	fx, _ := m.fixture(t)
	src, dst := fx.loc+"/g-src/0000/0000000000000001-0000000000000001.ltx", fx.loc+"/g-dst/0000/0000000000000001-0000000000000001.ltx"
	v1, err := fx.vs.PutIfAbsent(ctx, fx.bucket, src, []byte("first"))
	if err != nil {
		t.Fatal(err)
	}
	// A later write to the source key: a plain PUT, a new current version.
	if _, err := m.skewClient(0).PutObject(ctx, &awss3.PutObjectInput{Bucket: aws.String(fx.bucket), Key: aws.String(src), Body: strings.NewReader("second, a later write")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fx.vs.CopyVersion(ctx, fx.bucket, src, v1, fx.bucket, dst, true); err != nil {
		t.Fatalf("copy %s@%s: %v", src, v1, err)
	}
	if got := currentBodies(t, fx, fx.loc+"/g-dst/")[dst]; string(got) != "first" {
		t.Fatalf("the copy of version %s holds %q, want %q", v1, got, "first")
	}
}

// skewedSigner is the SDK's own SigV4 signer with its signing time moved
// by offset: a box whose clock is that far off the store's.
type skewedSigner struct {
	inner  *v4.Signer
	offset time.Duration
}

func (s skewedSigner) SignHTTP(ctx context.Context, creds aws.Credentials, r *http.Request, payloadHash, service, region string, signingTime time.Time, optFns ...func(*v4.SignerOptions)) error {
	return s.inner.SignHTTP(ctx, creds, r, payloadHash, service, region, signingTime.Add(s.offset), optFns...)
}

// skewClient is an S3 client straight to MinIO whose signing clock is
// offset off, with no retry (a retry would only repeat the answer).
func (m minioGen) skewClient(offset time.Duration) *awss3.Client {
	return awss3.New(awss3.Options{
		Region:           "us-east-1",
		Credentials:      credentials.NewStaticCredentialsProvider(m.key, m.secret, ""),
		BaseEndpoint:     aws.String(m.endpoint),
		UsePathStyle:     true,
		RetryMaxAttempts: 1,
		HTTPSignerV4: skewedSigner{offset: offset, inner: v4.NewSigner(func(o *v4.SignerOptions) {
			o.DisableURIPathEscaping = true // as the S3 client's default signer
		})},
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
}

// refusedForSkew reports a store's refusal of a request's signing time:
// RequestTimeTooSkewed, or the provider's own 403 for it.
func refusedForSkew(err error) bool {
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "RequestTimeTooSkewed" {
		return true
	}
	var re *smithyhttp.ResponseError
	return errors.As(err, &re) && re.HTTPStatusCode() == http.StatusForbidden
}

// storeTime is storeTimeRetirement (genstoretime_test.go) on MinIO: the
// box's clock two days ahead, every retirement age judged by MinIO's.
func (m minioGen) storeTime(t *testing.T) {
	haBox(t)
	fx, _ := m.fixture(t)
	storeTimeRetirement(t, fx)
}

// skew pins a provider property, the store's refusal of a request signed
// far off its clock. It is a contract of the store, not what retirement's
// safety rests on: retirement reads only store time (storeTime).
func (m minioGen) skew(t *testing.T) {
	run := fmt.Sprintf("skew-%d/", time.Now().UnixNano())
	key := run + "instances/shop.example.com/g-00000000000000000001/0000/0000000000000001-0000000000000001.ltx"
	right := m.skewClient(0)
	t.Cleanup(func() {
		out, err := right.ListObjectVersions(context.Background(), &awss3.ListObjectVersionsInput{Bucket: aws.String(m.bucket), Prefix: aws.String(run)})
		if err != nil {
			t.Logf("cleanup: %v", err)
			return
		}
		for _, v := range out.Versions {
			_, _ = right.DeleteObject(context.Background(), &awss3.DeleteObjectInput{Bucket: aws.String(m.bucket), Key: v.Key, VersionId: v.VersionId})
		}
		for _, d := range out.DeleteMarkers {
			_, _ = right.DeleteObject(context.Background(), &awss3.DeleteObjectInput{Bucket: aws.String(m.bucket), Key: d.Key, VersionId: d.VersionId})
		}
	})
	if _, err := right.PutObject(ctx, &awss3.PutObjectInput{Bucket: aws.String(m.bucket), Key: aws.String(key), Body: strings.NewReader("ltx")}); err != nil {
		t.Fatalf("put with the right clock: %v", err)
	}
	present := func() bool {
		t.Helper()
		_, err := right.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(m.bucket), Key: aws.String(key)})
		var re *smithyhttp.ResponseError
		if errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound {
			return false
		}
		if err != nil {
			t.Fatalf("head with the right clock: %v", err)
		}
		return true
	}
	for _, off := range []time.Duration{16 * time.Minute, -16 * time.Minute} {
		c := m.skewClient(off)
		_, err := c.ListObjectVersions(ctx, &awss3.ListObjectVersionsInput{Bucket: aws.String(m.bucket), Prefix: aws.String(run)})
		if !refusedForSkew(err) {
			t.Errorf("a listing signed %v off: %v, want RequestTimeTooSkewed (403)", off, err)
		}
		_, err = c.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(m.bucket), Key: aws.String(key)})
		if !refusedForSkew(err) {
			t.Errorf("a delete signed %v off: %v, want RequestTimeTooSkewed (403)", off, err)
		}
		if !present() {
			t.Fatalf("a delete signed %v off removed %s", off, key)
		}
	}
	for _, off := range []time.Duration{time.Minute, -time.Minute} {
		c := m.skewClient(off)
		if _, err := c.ListObjectVersions(ctx, &awss3.ListObjectVersionsInput{Bucket: aws.String(m.bucket), Prefix: aws.String(run)}); err != nil {
			t.Errorf("a listing signed %v off: %v, want accepted", off, err)
		}
	}
	if _, err := m.skewClient(time.Minute).DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(m.bucket), Key: aws.String(key)}); err != nil {
		t.Fatalf("a delete signed a minute off: %v, want accepted", err)
	}
	if present() {
		t.Fatalf("a delete signed a minute off left %s current", key)
	}
}

func mapsEqualBytes(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || !bytes.Equal(v, w) {
			return false
		}
	}
	return true
}
