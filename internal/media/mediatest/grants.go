package mediatest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// Object is one object FakeGrants holds.
type Object struct {
	Size     int64
	ETag     string // unquoted
	Infected bool
}

// FakeToken is the session token FakeGrants signs with, as the SDK puts it
// in a query: base64 with "+", "/" and "=", percent-encoded.
const FakeToken = "IQoJb3JpZ2luX2VjEFAKE%2Btoken%2Fwith%2Bplus%2Fslash%3D%3D"

// FakeGrants is an in-memory media.Grants, safe for concurrent use. Its
// maps are exported for a test to seed and inspect; a test writes them
// directly only while nothing else calls the fake. Keys of Objects,
// Granted and Deleted are "bucket/key".
//
// Grant presigns on https://<bucket>.s3.test/ the way the AWS SDK does
// (path escaped, the four shared parameters among the rest), compacts each
// URL with media.SplitPresigned, and answers an expiry of
// Now()+GrantLifetime. Fetch resolves a URL built from those transfers.
type FakeGrants struct {
	Now func() time.Time
	// DeploymentBucket holds the result objects; "carlos-deployment" when
	// empty.
	DeploymentBucket string

	Objects        map[string]Object
	Results        map[string][]byte   // execution → result object bytes
	Progress       map[string][]byte   // execution → progress object bytes
	Granted        map[string][]string // output "bucket/key" → executions ever granted a PUT on it
	Deleted        []string            // "bucket/key" of every delete, in order
	ResultTooLarge map[string]bool     // executions whose ReadResult answers ErrResultTooLarge

	mu     sync.Mutex
	issued map[string][]issued // base URL → what was presigned on it
}

type issued struct {
	query  string
	expiry time.Time
	etag   string // the source's If-Match, for a GET
}

// NewFakeGrants is a FakeGrants on the clock now.
func NewFakeGrants(now func() time.Time) *FakeGrants {
	g := &FakeGrants{Now: now}
	g.init()
	return g
}

func (g *FakeGrants) init() {
	if g.Objects == nil {
		g.Objects = map[string]Object{}
	}
	if g.Results == nil {
		g.Results = map[string][]byte{}
	}
	if g.Progress == nil {
		g.Progress = map[string][]byte{}
	}
	if g.Granted == nil {
		g.Granted = map[string][]string{}
	}
	if g.ResultTooLarge == nil {
		g.ResultTooLarge = map[string]bool{}
	}
	if g.issued == nil {
		g.issued = map[string][]issued{}
	}
}

func (g *FakeGrants) now() time.Time {
	if g.Now == nil {
		return time.Time{}
	}
	return g.Now()
}

func (g *FakeGrants) deploymentBucket() string {
	if g.DeploymentBucket == "" {
		return "carlos-deployment"
	}
	return g.DeploymentBucket
}

// Head answers an object's size and ETag: ErrNotFound when absent,
// ErrDenied when infected.
func (g *FakeGrants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	return g.head(bucket, key)
}

func (g *FakeGrants) head(bucket, key string) (media.ObjectHead, error) {
	o, ok := g.Objects[bucket+"/"+key]
	if !ok {
		return media.ObjectHead{}, media.ErrNotFound
	}
	if o.Infected {
		return media.ObjectHead{}, media.ErrDenied
	}
	return media.ObjectHead{Size: o.Size, ETag: o.ETag}, nil
}

// Grant presigns the transfers and records each output key as
// granted to r.Execution.
func (g *FakeGrants) Grant(ctx context.Context, r media.GrantRequest) (media.Transfers, time.Time, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	if r.Bucket == "" || r.SourceKey == "" || r.SourceETag == "" || r.OutputPrefix == "" || r.Execution == "" {
		return media.Transfers{}, time.Time{}, errors.New("mediatest: incomplete grant request")
	}
	now := g.now()
	expiry := now.Add(media.GrantLifetime)
	var t media.Transfers
	split := func(method, bucket, key, xid, signed, etag string) (base, rest string, err error) {
		raw := presign(method, bucket, key, xid, signed, r.Execution, now)
		b, shared, rest, err := media.SplitPresigned(raw)
		if err != nil {
			return "", "", err
		}
		if t.Shared == "" {
			t.Shared = shared
		} else if shared != t.Shared {
			return "", "", errors.New("mediatest: shared parameters differ between transfers")
		}
		g.issued[b] = append(g.issued[b], issued{query: strings.SplitN(raw, "?", 2)[1], expiry: expiry, etag: etag})
		return b, rest, nil
	}
	base, rest, err := split("GET", r.Bucket, r.SourceKey, "GetObject", "host%3Bif-match", r.SourceETag)
	if err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	t.Source = media.Transfer{URL: base, Method: "GET", Query: rest, Header: map[string]string{"If-Match": `"` + r.SourceETag + `"`}}
	t.OutPrefix = "https://" + r.Bucket + ".s3.test/" + EscapePath(r.OutputPrefix)
	for _, o := range r.Outputs {
		base, rest, err := split("PUT", r.Bucket, r.OutputPrefix+o.Name, "PutObject", "content-type%3Bhost%3Bif-none-match", "")
		if err != nil {
			return media.Transfers{}, time.Time{}, err
		}
		if base != t.OutPrefix+o.Name {
			return media.Transfers{}, time.Time{}, fmt.Errorf("mediatest: output %q is not under the prefix", o.Name)
		}
		t.Outputs = append(t.Outputs, media.Transfer{Name: o.Name, Method: "PUT", Query: rest, Header: map[string]string{"Content-Type": o.ContentType, "If-None-Match": "*"}})
		k := r.Bucket + "/" + r.OutputPrefix + o.Name
		g.Granted[k] = append(g.Granted[k], r.Execution)
	}
	base, rest, err = split("PUT", g.deploymentBucket(), media.ResultKey(r.Execution), "PutObject", "content-type%3Bhost%3Bif-none-match", "")
	if err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	t.Result = media.Transfer{URL: base, Method: "PUT", Query: rest, Header: map[string]string{"Content-Type": "application/json", "If-None-Match": "*"}}
	if _, t.Progress, err = split("PUT", g.deploymentBucket(), media.ProgressKey(r.Execution), "PutObject", "content-type%3Bhost", ""); err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	return t, expiry, nil
}

// presign builds a URL the shape the AWS SDK's v4 presigner gives,
// sorted parameters with X-Amz-Signature last.
func presign(method, bucket, key, xid, signed, execution string, now time.Time) string {
	date := now.UTC().Format("20060102T150405Z")
	base := "https://" + bucket + ".s3.test/" + EscapePath(key)
	sum := sha256.Sum256([]byte(method + "\x00" + base + "\x00" + execution + "\x00" + date))
	return base + "?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=ASIAFAKEFAKEFAKEFAKE%2F" + date[:8] + "%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=" + date +
		"&X-Amz-Expires=3600" +
		"&X-Amz-Security-Token=" + FakeToken +
		"&X-Amz-SignedHeaders=" + signed +
		"&x-id=" + xid +
		"&X-Amz-Signature=" + hex.EncodeToString(sum[:])
}

// EscapePath escapes an object key for a URL path as the AWS SDK does:
// every byte but A-Z, a-z, 0-9, "-", ".", "_", "~" and "/" as %XX.
func EscapePath(key string) string {
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// Fetch resolves a URL built from Grant's transfers (Transfers.URL) as S3
// would: its base must be one Grant presigned, its query the same
// parameters, unexpired; the path is unescaped to the object key. A GET's
// If-Match is checked against the object's current ETag.
func (g *FakeGrants) Fetch(rawURL string) (media.ObjectHead, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	bucket, key, iss, err := g.resolve(rawURL)
	if err != nil {
		return media.ObjectHead{}, err
	}
	h, err := g.head(bucket, key)
	if err != nil {
		return h, err
	}
	if iss.etag != "" && h.ETag != iss.etag {
		return media.ObjectHead{}, errors.New("mediatest: precondition failed")
	}
	return h, nil
}

// resolve finds the transfer a URL built from Grant's transfers names, as
// Fetch describes: ErrDenied for one never presigned, or expired.
func (g *FakeGrants) resolve(rawURL string) (bucket, key string, iss issued, err error) {
	base, query, ok := strings.Cut(rawURL, "?")
	if !ok {
		return "", "", issued{}, media.ErrDenied
	}
	found := false
	for _, i := range g.issued[base] {
		if sameQuery(query, i.query) && !g.now().After(i.expiry) {
			iss, found = i, true
			break
		}
	}
	if !found {
		return "", "", issued{}, media.ErrDenied
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", "", issued{}, err
	}
	bucket, ok = strings.CutSuffix(u.Host, ".s3.test")
	if !ok {
		return "", "", issued{}, media.ErrDenied
	}
	key, err = url.PathUnescape(strings.TrimPrefix(u.EscapedPath(), "/"))
	if err != nil {
		return "", "", issued{}, err
	}
	return bucket, key, iss, nil
}

// ErrPreconditionFailed is a create-only PUT over an object that exists.
var ErrPreconditionFailed = errors.New("mediatest: precondition failed")

// Put is a create-only PUT (If-None-Match: *) of body through a URL built
// from Grant's transfers, as S3 answers it: ErrDenied for a URL never
// presigned, or expired; ErrPreconditionFailed when the object exists;
// otherwise the object is written, a result object into Results. A progress
// object's PUT is not create-only: it goes into Progress each time. An object
// that was deleted is absent here, as it is in S3 once every version of
// it is gone; in a versioned bucket a PUT also succeeds over a delete
// marker, so it is absent to a create-only PUT either way. It is how a test
// plays a leaked transfer (drills F1).
func (g *FakeGrants) Put(rawURL string, body []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	bucket, key, iss, err := g.resolve(rawURL)
	if err != nil {
		return err
	}
	if iss.etag != "" {
		return media.ErrDenied // the source's GET: its signature is for GET
	}
	if bucket == g.deploymentBucket() {
		if execution, ok := strings.CutSuffix(strings.TrimPrefix(key, "media-results/"), ".progress.json"); ok {
			g.Progress[execution] = append([]byte(nil), body...)
			return nil
		}
		execution := strings.TrimSuffix(strings.TrimPrefix(key, "media-results/"), ".json")
		if media.ResultKey(execution) != key {
			return media.ErrDenied
		}
		if _, ok := g.Results[execution]; ok {
			return ErrPreconditionFailed
		}
		g.Results[execution] = append([]byte(nil), body...)
		return nil
	}
	if _, ok := g.Objects[bucket+"/"+key]; ok {
		return ErrPreconditionFailed
	}
	sum := sha256.Sum256(body)
	g.Objects[bucket+"/"+key] = Object{Size: int64(len(body)), ETag: hex.EncodeToString(sum[:16])}
	return nil
}

// sameQuery compares two raw queries as multisets of decoded pairs.
func sameQuery(a, b string) bool {
	qa, err1 := url.ParseQuery(a)
	qb, err2 := url.ParseQuery(b)
	if err1 != nil || err2 != nil || len(qa) != len(qb) {
		return false
	}
	for k, va := range qa {
		vb := qb[k]
		if len(va) != len(vb) {
			return false
		}
		va, vb = append([]string(nil), va...), append([]string(nil), vb...)
		sort.Strings(va)
		sort.Strings(vb)
		for i := range va {
			if va[i] != vb[i] {
				return false
			}
		}
	}
	return true
}

// ReadResult answers the execution's result object: ErrResultTooLarge for
// an execution in ResultTooLarge or bytes over MaxResultBytes,
// ErrNotFound when absent.
func (g *FakeGrants) ReadResult(ctx context.Context, execution string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	if g.ResultTooLarge[execution] {
		return nil, media.ErrResultTooLarge
	}
	b, ok := g.Results[execution]
	if !ok {
		return nil, media.ErrNotFound
	}
	if len(b) > media.MaxResultBytes {
		return nil, media.ErrResultTooLarge
	}
	return append([]byte(nil), b...), nil
}

// ReadProgress answers the execution's progress object: ErrNotFound when
// absent.
func (g *FakeGrants) ReadProgress(ctx context.Context, execution string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	b, ok := g.Progress[execution]
	if !ok {
		return nil, media.ErrNotFound
	}
	return append([]byte(nil), b...), nil
}

// DeleteResult deletes the execution's result object.
func (g *FakeGrants) DeleteResult(ctx context.Context, execution string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	delete(g.Results, execution)
	g.Deleted = append(g.Deleted, g.deploymentBucket()+"/"+media.ResultKey(execution))
	return nil
}

// DeleteOutputs deletes the keys from bucket.
func (g *FakeGrants) DeleteOutputs(ctx context.Context, bucket string, keys []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.init()
	for _, k := range keys {
		delete(g.Objects, bucket+"/"+k)
		g.Deleted = append(g.Deleted, bucket+"/"+k)
	}
	return nil
}
