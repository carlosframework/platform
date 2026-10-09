package lease

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/rootaws"
)

// The staging mirror (moves spec §7.3, model 14): the writer of a move's
// staging area, whose every mutation is signed at a timestamp the caller
// passes and sent exactly once.
//
// Why it signs by hand. A SigV4 signature stays valid for 15 minutes, and
// the SDK signs when its middleware runs, after any retry, backoff or
// pause the caller cannot see. The moves guard (moves.Guarded) proves the
// staging lease is safe for a signature's whole life at one instant and
// hands that instant to the mutation as signAt. This type signs AT signAt
// and reads no clock of its own, so a pause of any length between the
// check and the send (a frozen VM, a stalled goroutine) yields a request
// dated at the check, which S3 refuses once that date is 15 minutes old:
// exactly the life the guard required of the lease. There is no retry and
// no re-signing; a caller that wants another attempt goes back through
// the guard and gets a new timestamp. The one gap left is between the
// signing and the socket write, bounded by the request timeout and the
// guard's skew allowance (§7.3).
//
// *StagingMirror deliberately satisfies none of MirrorStore's mutations,
// VersionedCopier or VersionedPutter: each of those lacks a signAt, and
// only the guard hands one out, so no code path can sign outside a
// check. Callers hold it as a StagingWriter behind a guard adapter.

// StagingWriter is what the move lane needs of its staging store: the
// four guarded mutations and the two reads. *StagingMirror is the
// production implementation; the lane's tests supply a fake.
type StagingWriter interface {
	// CopyVersionedAt is a server-side copy into the staging bucket,
	// conditional on srcETag when it is set (ErrCopySourceChanged when the
	// source no longer carries it). It returns the destination's ETag
	// (unquoted) and version id.
	CopyVersionedAt(ctx context.Context, signAt time.Time, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (etag, versionID string, err error)
	// PutVersionedAt writes body over key and returns the new version id.
	PutVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, body []byte) (versionID string, err error)
	// PutReaderVersionedAt is PutVersionedAt streaming size bytes from r,
	// signed with the sha256 the caller computed while writing them.
	PutReaderVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, r io.Reader, size int64, sha256Hex string) (versionID string, err error)
	// PutIfAbsentVersionedAt is PutVersionedAt with If-None-Match: *; an
	// existing object gives ErrExists.
	PutIfAbsentVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, body []byte) (versionID string, err error)
	// DeleteAt removes key (on a versioned bucket, adds a delete marker).
	DeleteAt(ctx context.Context, signAt time.Time, bucket, key string) error
	List(ctx context.Context, bucket, prefix string) (map[string]MirrorObject, error)
	Get(ctx context.Context, bucket, key string) ([]byte, error)
}

var _ StagingWriter = (*StagingMirror)(nil)

const (
	stagingRequestTimeout = 120 * time.Second
	unsignedPayload       = "UNSIGNED-PAYLOAD"
	// stagingMaxResponse caps what is read of any response: the bodies
	// that matter (a CopyObjectResult, an error document) are tiny.
	stagingMaxResponse = 1 << 20
)

// StagingMirror signs and sends staging mutations itself. See the package
// comment above. Build it with NewStagingMirror (production) or
// NewStagingMirrorAt (tests, an endpoint override).
type StagingMirror struct {
	reads    MirrorStore // List and Get: ordinary reads, no guard needed
	endpoint string      // base URL override (path-style); "" is AWS
	region   string      // the destination bucket's region: where requests go and what they are signed for
	creds    aws.CredentialsProvider
	signer   *v4.Signer
	client   *http.Client
}

// newStagingClient never follows a redirect: a 307/308 would resend the
// mutation and a 301/302/303 would turn it into a GET, and a mutation is
// sent once. The 3xx answer comes back as the response and is an error.
func newStagingClient() *http.Client {
	return &http.Client{
		Timeout:       stagingRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// versionIDOf is the version id a 2xx answer carries. A staging bucket
// must be versioned, since every artifact is sealed by version (§7.3), so
// an answer without one, or with the suspended bucket's "null"
// (UsableVersionID), fails closed: the write may have landed, and the
// caller learns it cannot be sealed.
func versionIDOf(op string, h http.Header) (string, error) {
	v := h.Get("X-Amz-Version-Id")
	if !UsableVersionID(v) {
		return "", fmt.Errorf("staging mirror: %s: no usable version id in the response (%q; the staging bucket must be versioned)", op, v)
	}
	return v, nil
}

func newStagingSigner() *v4.Signer {
	// S3 canonicalizes the path as sent, never double-escaped.
	return v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
}

// NewStagingMirror builds the production mirror: reads through the same
// two-region pair NewS3Mirror uses, mutations signed with the default
// credential chain for dstRegion (the staging bucket's region).
// CARLOS_S3_ENDPOINT, when set, replaces the AWS endpoint, path-style.
func NewStagingMirror(ctx context.Context, srcRegion, dstRegion string) (*StagingMirror, error) {
	reads, err := NewS3Mirror(ctx, srcRegion, dstRegion)
	if err != nil {
		return nil, err
	}
	var opts []func(*awsconfig.LoadOptions) error
	if dstRegion != "" {
		opts = append(opts, awsconfig.WithRegion(dstRegion))
	}
	cfg, err := rootaws.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load aws config: %w", err)
	}
	if cfg.Credentials == nil {
		return nil, errors.New("staging mirror: no AWS credentials to sign with")
	}
	return &StagingMirror{
		reads:    reads,
		endpoint: s3Endpoint(),
		region:   regionFor(dstRegion, cfg.Region),
		creds:    cfg.Credentials,
		signer:   newStagingSigner(),
		client:   newStagingClient(),
	}, nil
}

// NewStagingMirrorAt is the constructor with the endpoint and credentials
// given, path-style, for tests against a local S3 (leasetest.NewS3Server).
// Reads go to the same endpoint.
func NewStagingMirrorAt(endpoint, region string, creds aws.CredentialsProvider) *StagingMirror {
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	c := awss3.New(awss3.Options{
		Region:                     region,
		Credentials:                creds,
		BaseEndpoint:               &endpoint,
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &StagingMirror{
		reads:    &s3Mirror{src: c, dst: c, byBucket: map[string]*awss3.Client{}},
		endpoint: endpoint,
		region:   region,
		creds:    creds,
		signer:   newStagingSigner(),
		client:   newStagingClient(),
	}
}

func (m *StagingMirror) List(ctx context.Context, bucket, prefix string) (map[string]MirrorObject, error) {
	return m.reads.List(ctx, bucket, prefix)
}

func (m *StagingMirror) Get(ctx context.Context, bucket, key string) ([]byte, error) {
	return m.reads.Get(ctx, bucket, key)
}

// s3Escape percent-encodes everything but the RFC 3986 unreserved set and
// "/", which is what S3 canonicalizes object paths (and the copy-source
// header) to.
func s3Escape(s string) string {
	const hexdigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~', c == '/':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexdigits[c>>4])
			b.WriteByte(hexdigits[c&15])
		}
	}
	return b.String()
}

// objectURL addresses bucket/key: the override path-style, else AWS
// virtual-hosted (path-style for a dotted bucket name, whose name the
// wildcard certificate does not cover).
func (m *StagingMirror) objectURL(bucket, key string) (*url.URL, error) {
	var u *url.URL
	var path string
	switch {
	case m.endpoint != "":
		base, err := url.Parse(m.endpoint)
		if err != nil {
			return nil, fmt.Errorf("staging mirror: endpoint %q: %w", m.endpoint, err)
		}
		u, path = base, strings.TrimSuffix(base.Path, "/")+"/"+bucket+"/"+key
	case strings.Contains(bucket, "."):
		u, path = &url.URL{Scheme: "https", Host: "s3." + m.region + ".amazonaws.com"}, "/"+bucket+"/"+key
	default:
		u, path = &url.URL{Scheme: "https", Host: bucket + ".s3." + m.region + ".amazonaws.com"}, "/"+key
	}
	raw := s3Escape(path)
	dec, err := url.PathUnescape(raw)
	if err != nil {
		return nil, err
	}
	out := *u
	out.Path, out.RawPath, out.RawQuery = dec, raw, ""
	return &out, nil
}

// send signs one request at signAt and sends it once. Nothing here reads a
// clock, retries, or re-signs. It returns the status, headers and (capped)
// body of whatever S3 answered.
func (m *StagingMirror) send(ctx context.Context, signAt time.Time, method, bucket, key string, hdr http.Header, body []byte) (int, http.Header, []byte, error) {
	if body == nil {
		return m.sendBody(ctx, signAt, method, bucket, key, hdr, nil, 0, unsignedPayload)
	}
	sum := sha256.Sum256(body)
	return m.sendBody(ctx, signAt, method, bucket, key, hdr, bytes.NewReader(body), int64(len(body)), hex.EncodeToString(sum[:]))
}

// sendBody is send with the body as a reader of a declared size whose
// sha256 (hex) the caller already knows: it is the signed payload hash, so
// S3 refuses a body that does not match it, and a reader that ends short of
// size fails the request rather than landing a truncated object.
func (m *StagingMirror) sendBody(ctx context.Context, signAt time.Time, method, bucket, key string, hdr http.Header, rd io.Reader, size int64, payloadHash string) (int, http.Header, []byte, error) {
	if signAt.IsZero() {
		return 0, nil, nil, errors.New("staging mirror: no signing time (a mutation signs at a Guarded.Before check)")
	}
	u, err := m.objectURL(bucket, key)
	if err != nil {
		return 0, nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if rd != nil {
		req.ContentLength = size
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	creds, err := m.creds.Retrieve(ctx)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("staging mirror: credentials: %w", err)
	}
	if err := m.signer.SignHTTP(ctx, creds, req, payloadHash, "s3", m.region, signAt); err != nil {
		return 0, nil, nil, fmt.Errorf("staging mirror: sign: %w", err)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("staging mirror: %s %s/%s: %w", method, bucket, key, err)
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, stagingMaxResponse))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, fmt.Errorf("staging mirror: %s %s/%s: read response: %w", method, bucket, key, err)
	}
	return resp.StatusCode, resp.Header, rb, nil
}

// s3ErrorBody is the document S3 puts in an error response, and in the
// body of a 200 copy that failed after the headers went out.
type s3ErrorBody struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
}

// s3Code is the error document's Code, or "" if the body is not one.
func s3Code(body []byte) string {
	var e s3ErrorBody
	if xml.Unmarshal(body, &e) != nil {
		return ""
	}
	return e.Code
}

func stagingFailure(op string, status int, body []byte) error {
	code := s3Code(body)
	if code == "" {
		code = http.StatusText(status)
	}
	return fmt.Errorf("staging mirror: %s: %s (HTTP %d)", op, code, status)
}

func (m *StagingMirror) CopyVersionedAt(ctx context.Context, signAt time.Time, srcBucket, srcKey, srcETag, dstBucket, dstKey string) (string, string, error) {
	hdr := http.Header{}
	hdr.Set("X-Amz-Copy-Source", "/"+srcBucket+"/"+s3Escape(srcKey))
	if srcETag != "" {
		hdr.Set("X-Amz-Copy-Source-If-Match", `"`+normalizeETag(srcETag)+`"`)
	}
	op := "copy " + srcBucket + "/" + srcKey
	status, h, body, err := m.send(ctx, signAt, http.MethodPut, dstBucket, dstKey, hdr, nil)
	if err != nil {
		return "", "", err
	}
	if status == http.StatusPreconditionFailed && srcETag != "" && s3Code(body) == "PreconditionFailed" {
		return "", "", ErrCopySourceChanged
	}
	if status/100 != 2 {
		return "", "", stagingFailure(op, status, body)
	}
	// S3 may answer 200 and then fail the copy, putting an <Error> document
	// where the result belongs.
	if code := s3Code(body); code != "" {
		return "", "", fmt.Errorf("staging mirror: %s: %s (HTTP %d, late failure)", op, code, status)
	}
	var res struct {
		XMLName xml.Name `xml:"CopyObjectResult"`
		ETag    string   `xml:"ETag"`
	}
	if err := xml.Unmarshal(body, &res); err != nil || res.ETag == "" {
		return "", "", fmt.Errorf("staging mirror: %s: no CopyObjectResult in a 200 response", op)
	}
	ver, err := versionIDOf(op, h)
	if err != nil {
		return "", "", err
	}
	return normalizeETag(res.ETag), ver, nil
}

func (m *StagingMirror) put(ctx context.Context, signAt time.Time, bucket, key string, body []byte, createOnly bool) (string, error) {
	if body == nil {
		body = []byte{}
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/json")
	if createOnly {
		hdr.Set("If-None-Match", "*")
	}
	status, h, rb, err := m.send(ctx, signAt, http.MethodPut, bucket, key, hdr, body)
	if err != nil {
		return "", err
	}
	if createOnly && status == http.StatusPreconditionFailed {
		return "", ErrExists
	}
	if status/100 != 2 {
		return "", stagingFailure("put "+bucket+"/"+key, status, rb)
	}
	return versionIDOf("put "+bucket+"/"+key, h)
}

func (m *StagingMirror) PutVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, body []byte) (string, error) {
	return m.put(ctx, signAt, bucket, key, body, false)
}

// PutReaderVersionedAt is PutVersionedAt for a body read from r: size bytes
// whose sha256 is sha256Hex. The archive is staged this way from its file,
// so a 256 MiB archive is never held in memory.
func (m *StagingMirror) PutReaderVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, r io.Reader, size int64, sha256Hex string) (string, error) {
	if size < 0 {
		return "", fmt.Errorf("staging mirror: put %s/%s: negative size", bucket, key)
	}
	if b, err := hex.DecodeString(sha256Hex); err != nil || len(b) != sha256.Size {
		return "", fmt.Errorf("staging mirror: put %s/%s: not a sha256", bucket, key)
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/octet-stream")
	status, h, rb, err := m.sendBody(ctx, signAt, http.MethodPut, bucket, key, hdr, io.LimitReader(r, size), size, sha256Hex)
	if err != nil {
		return "", err
	}
	if status/100 != 2 {
		return "", stagingFailure("put "+bucket+"/"+key, status, rb)
	}
	return versionIDOf("put "+bucket+"/"+key, h)
}

func (m *StagingMirror) PutIfAbsentVersionedAt(ctx context.Context, signAt time.Time, bucket, key string, body []byte) (string, error) {
	return m.put(ctx, signAt, bucket, key, body, true)
}

func (m *StagingMirror) DeleteAt(ctx context.Context, signAt time.Time, bucket, key string) error {
	status, _, body, err := m.send(ctx, signAt, http.MethodDelete, bucket, key, nil, nil)
	if err != nil {
		return err
	}
	if status/100 != 2 {
		return stagingFailure("delete "+bucket+"/"+key, status, body)
	}
	return nil
}

// UsableVersionID reports whether v names one immutable object version. ""
// is no version at all. "null" is what a versioning-suspended (or never
// versioned) bucket answers: the next write to the key overwrites that very
// version, so it pins nothing and a seal by it is no seal (final review
// finding 4; AWS, "Adding objects to versioning-suspended buckets").
func UsableVersionID(v string) bool { return v != "" && v != "null" }
