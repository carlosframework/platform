package mediaaws

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/rootaws"
)

const (
	// headSessionName names the one session per bucket Head uses.
	headSessionName = "media-head"
	// headSessionMargin is how long before it expires a Head session is
	// replaced.
	headSessionMargin = 15 * time.Minute
	// outputsPerGrant is how many outputs every preset writes.
	outputsPerGrant = 3
	// derivedPrefix is where every output lives. It is the only place the
	// conversion role may write, and the only place DeleteOutputs deletes.
	derivedPrefix = "derived/"
)

// presignRequest is one transfer to presign.
type presignRequest struct {
	Method, Bucket, Key, IfMatch, IfNoneMatch, ContentType string
}

// presignFunc presigns one transfer with one session's credentials.
type presignFunc func(ctx context.Context, creds aws.Credentials, r presignRequest) (*v4.PresignedHTTPRequest, error)

// grants is media.Grants over STS and S3. It is safe for concurrent use.
type grants struct {
	c         Config
	assume    func(ctx context.Context, sessionName, policy string) (aws.Credentials, error)
	console   S3API
	presign   presignFunc
	sessionS3 func(creds aws.Credentials, bucket string) S3API
	now       func() time.Time

	mu    sync.Mutex
	heads map[string]*headSession // one per store bucket the console has asked about
}

// headSession is one bucket's Head session. refreshing is held while the
// session is replaced, so concurrent callers assume the role once; waiting
// for it honours each caller's own context.
type headSession struct {
	refreshing chan struct{}
	api        S3API
	expires    time.Time
}

// GrantsOption changes how NewGrants reaches S3.
type GrantsOption func(*grantsOptions)

type grantsOptions struct {
	endpoint  string
	wrapHTTP  func(s3.HTTPClient) s3.HTTPClient
	presign   presignFunc
	sessionS3 func(aws.Credentials, string) S3API
	now       func() time.Time
}

// WithS3Endpoint points presigned URLs and Head sessions at an S3-compatible
// server, path-style. Production never sets it: the local runner's end to end
// test and the MinIO contract test do.
func WithS3Endpoint(endpoint string) GrantsOption {
	return func(o *grantsOptions) { o.endpoint = endpoint }
}

// WithS3HTTP wraps the HTTP client of every S3 client that sends requests, so
// the console can count them: S3 requests cost money. Presigning sends none.
func WithS3HTTP(wrap func(s3.HTTPClient) s3.HTTPClient) GrantsOption {
	return func(o *grantsOptions) { o.wrapHTTP = wrap }
}

func withPresigner(f presignFunc) GrantsOption {
	return func(o *grantsOptions) { o.presign = f }
}

func withSessionS3(f func(aws.Credentials, string) S3API) GrantsOption {
	return func(o *grantsOptions) { o.sessionS3 = f }
}

func withClock(now func() time.Time) GrantsOption {
	return func(o *grantsOptions) { o.now = now }
}

// NewGrants is the grants on the console's own S3 client. assume returns a
// session on the conversion role narrowed by the given policy.
func NewGrants(c Config, assume func(ctx context.Context, sessionName, policy string) (aws.Credentials, error), console S3API, opts ...GrantsOption) media.Grants {
	var o grantsOptions
	for _, opt := range opts {
		opt(&o)
	}
	client := rootaws.BoundedHTTPClient()
	if o.presign == nil {
		o.presign = realPresigner(c.Region, o.endpoint, client)
	}
	if o.sessionS3 == nil {
		var sessionHTTP aws.HTTPClient = client
		if o.wrapHTTP != nil {
			sessionHTTP = o.wrapHTTP(client)
		}
		o.sessionS3 = func(creds aws.Credentials, bucket string) S3API {
			return s3.New(sessionOptions(c.Region, o.endpoint, sessionHTTP, creds, bucket))
		}
	}
	if o.now == nil {
		o.now = time.Now
	}
	return &grants{c: c, assume: assume, console: console, presign: o.presign, sessionS3: o.sessionS3, now: o.now, heads: map[string]*headSession{}}
}

// sessionOptions are an S3 client's options for one session and one bucket.
// A bucket name with a dot cannot use virtual-hosted style over TLS: the
// wildcard certificate covers one label.
func sessionOptions(region, endpoint string, client aws.HTTPClient, creds aws.Credentials, bucket string) s3.Options {
	o := s3.Options{
		Region:       region,
		Credentials:  credentials.StaticCredentialsProvider{Value: creds},
		HTTPClient:   client,
		UsePathStyle: strings.Contains(bucket, "."),
	}
	if endpoint != "" {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	}
	return o
}

// realPresigner presigns with the SDK. Nothing here touches the network.
func realPresigner(region, endpoint string, client aws.HTTPClient) presignFunc {
	return func(ctx context.Context, creds aws.Credentials, r presignRequest) (*v4.PresignedHTTPRequest, error) {
		pc := s3.NewPresignClient(s3.New(sessionOptions(region, endpoint, client, creds, r.Bucket)), s3.WithPresignExpires(media.GrantLifetime))
		if r.Method == http.MethodGet {
			return pc.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(r.Bucket), Key: aws.String(r.Key), IfMatch: aws.String(r.IfMatch)})
		}
		in := &s3.PutObjectInput{Bucket: aws.String(r.Bucket), Key: aws.String(r.Key), ContentType: aws.String(r.ContentType)}
		if r.IfNoneMatch != "" {
			in.IfNoneMatch = aws.String(r.IfNoneMatch) // "" would sign an empty header
		}
		return pc.PresignPutObject(ctx, in, func(o *s3.PresignOptions) {
			o.ClientOptions = append(o.ClientOptions, func(c *s3.Options) {
				c.APIOptions = append(c.APIOptions, func(stack *middleware.Stack) error {
					return stack.Build.Add(signContentType{r.ContentType}, middleware.After)
				})
			})
		})
	}
}

// signContentType puts the Content-Type back on a presigned PUT. The SDK's
// PresignPutObject removes it from the request before signing, which would
// let whoever holds the URL store an output under any type they like: a
// compromised codec could publish text/html from a tenant's bucket. Added
// after the SDK's own remover, so the header is there when the request is
// signed, and S3 then refuses any other value.
type signContentType struct{ value string }

func (signContentType) ID() string { return "MediaSignContentType" }

func (m signContentType) HandleBuild(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
	req, ok := in.Request.(*smithyhttp.Request)
	if !ok {
		return middleware.BuildOutput{}, middleware.Metadata{}, errors.New("media: presign: unexpected request type")
	}
	req.Header.Set("Content-Type", m.value)
	return next.HandleBuild(ctx, in)
}

// policyDocument is an IAM policy. Resource is a string or a list of them.
type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

type policyStatement struct {
	Effect   string `json:"Effect"`
	Action   string `json:"Action"`
	Resource any    `json:"Resource"`
}

func marshalPolicy(statements ...policyStatement) (string, error) {
	b, err := json.Marshal(policyDocument{Version: "2012-10-17", Statement: statements})
	return string(b), err
}

// grantPolicy narrows the conversion role to one execution: read the store's
// objects, write under its derived/ prefix, and write this execution's one
// result object and one progress object.
func grantPolicy(bucket, results, execution string) (string, error) {
	return marshalPolicy(
		policyStatement{Effect: "Allow", Action: "s3:GetObject", Resource: "arn:aws:s3:::" + bucket + "/*"},
		policyStatement{Effect: "Allow", Action: "s3:PutObject", Resource: []string{
			"arn:aws:s3:::" + bucket + "/" + derivedPrefix + "*",
			"arn:aws:s3:::" + results + "/" + media.ResultKey(execution),
			"arn:aws:s3:::" + results + "/" + media.ProgressKey(execution),
		}},
	)
}

// headPolicy narrows the conversion role to reading one bucket.
func headPolicy(bucket string) (string, error) {
	return marshalPolicy(policyStatement{Effect: "Allow", Action: "s3:GetObject", Resource: "arn:aws:s3:::" + bucket + "/*"})
}

// checkStoreBucket refuses a bucket that is not one of this deployment's
// stores, before any call or credential is made for it. The name is written
// into IAM policies, where "*" and "?" are wildcards, so its shape is part of
// the policy's meaning; the prefix keeps the console's own authority, and the
// conversion role's, on store buckets. A config with no prefix admits nothing.
func (g *grants) checkStoreBucket(bucket string) error {
	if !bucketPattern.MatchString(bucket) {
		return &adapterError{op: "store bucket", what: "the bucket is not a bucket name"}
	}
	if g.c.StorePrefix == "" || !strings.HasPrefix(bucket, g.c.StorePrefix) {
		return &adapterError{op: "store bucket", what: "the bucket is outside this deployment's store prefix"}
	}
	return nil
}

// checkGrantRequest refuses a request before any credential exists for it.
// The execution is written into an IAM policy, like the bucket.
func checkGrantRequest(r media.GrantRequest) error {
	switch {
	case !validExecution(r.Execution):
		return errors.New("the execution is not 32 hex characters")
	case !media.ValidKey(r.SourceKey):
		return errors.New("the source key is not valid")
	case !validETag(r.SourceETag):
		return errors.New("the source ETag is not valid")
	case !strings.HasPrefix(r.OutputPrefix, derivedPrefix) || !strings.HasSuffix(r.OutputPrefix, "/"):
		return errors.New("the output prefix is not a directory under derived/")
	case len(r.Outputs) != outputsPerGrant:
		return fmt.Errorf("the grant does not name %d outputs", outputsPerGrant)
	}
	for _, o := range r.Outputs {
		if want := media.ContentType(o.Name); want == "" || o.ContentType != want {
			return errors.New("an output's name or content type is not one the engine writes")
		}
	}
	return nil
}

func validExecution(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := range len(s) {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] >= 'a' && s[i] <= 'f') {
			return false
		}
	}
	return true
}

// validETag is an unquoted strong ETag's value: printable ASCII, no quote.
func validETag(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e || s[i] == '"' {
			return false
		}
	}
	return true
}

// Grant presigns one execution's transfers with a session narrowed to
// that execution, and answers them and the session's expiry.
func (g *grants) Grant(ctx context.Context, r media.GrantRequest) (media.Transfers, time.Time, error) {
	if err := g.checkStoreBucket(r.Bucket); err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	if err := checkGrantRequest(r); err != nil {
		return media.Transfers{}, time.Time{}, &adapterError{op: "grant", what: err.Error()}
	}
	policy, err := grantPolicy(r.Bucket, g.c.ResultsBucket, r.Execution)
	if err != nil {
		return media.Transfers{}, time.Time{}, &adapterError{op: "grant", what: "the session policy cannot be built"}
	}
	creds, err := g.assumeSession(ctx, "media-"+r.Execution, policy)
	if err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	t, err := g.presignAll(ctx, creds, r)
	if errors.Is(err, errCredentialMoved) {
		// The signatures straddled midnight UTC, the credential scope's
		// date. The next round is on one day.
		t, err = g.presignAll(ctx, creds, r)
	}
	if err != nil {
		return media.Transfers{}, time.Time{}, err
	}
	return t, creds.Expires, nil
}

// assumeSession assumes the role and refuses credentials with no expiry: the
// grant's expiry is the session's, and the payload carries it. An error the
// adapter already made safe keeps its API code; any other is sanitised here.
func (g *grants) assumeSession(ctx context.Context, name, policy string) (aws.Credentials, error) {
	creds, err := g.assume(ctx, name, policy)
	if err != nil {
		var safe *adapterError
		if errors.As(err, &safe) {
			return aws.Credentials{}, safe
		}
		return aws.Credentials{}, opError("assume the conversion role", err)
	}
	if !creds.CanExpire || creds.Expires.IsZero() {
		return aws.Credentials{}, &adapterError{op: "assume the conversion role", what: "the session has no expiry"}
	}
	return creds, nil
}

// errCredentialMoved is presigned URLs whose shared parameters differ.
var errCredentialMoved = &adapterError{op: "grant", what: "the presigned transfers do not share one credential"}

// presignAll presigns the five transfers and the progress object's, and
// compacts them. The progress PUT is the only one that may overwrite: the
// codec writes it again as the encode goes, and nothing is decided from it.
func (g *grants) presignAll(ctx context.Context, creds aws.Credentials, r media.GrantRequest) (media.Transfers, error) {
	var t media.Transfers
	sign := func(req presignRequest) (media.Transfer, error) {
		x, shared, err := g.signOne(ctx, creds, req)
		if err != nil {
			return media.Transfer{}, err
		}
		if t.Shared == "" {
			t.Shared = shared
		} else if shared != t.Shared {
			return media.Transfer{}, errCredentialMoved
		}
		return x, nil
	}
	source, err := sign(presignRequest{Method: http.MethodGet, Bucket: r.Bucket, Key: r.SourceKey, IfMatch: `"` + r.SourceETag + `"`})
	if err != nil {
		return media.Transfers{}, err
	}
	t.Source = source
	for i, o := range r.Outputs {
		x, err := sign(presignRequest{Method: http.MethodPut, Bucket: r.Bucket, Key: r.OutputPrefix + o.Name, IfNoneMatch: "*", ContentType: o.ContentType})
		if err != nil {
			return media.Transfers{}, err
		}
		if i == 0 {
			prefix, ok := strings.CutSuffix(x.URL, o.Name)
			if !ok {
				return media.Transfers{}, errOutputOffPrefix
			}
			t.OutPrefix = prefix
		}
		if x.URL != t.OutPrefix+o.Name {
			return media.Transfers{}, errOutputOffPrefix
		}
		x.URL, x.Name = "", o.Name
		t.Outputs = append(t.Outputs, x)
	}
	result, err := sign(presignRequest{Method: http.MethodPut, Bucket: g.c.ResultsBucket, Key: media.ResultKey(r.Execution), IfNoneMatch: "*", ContentType: "application/json"})
	if err != nil {
		return media.Transfers{}, err
	}
	t.Result = result
	progress, err := sign(presignRequest{Method: http.MethodPut, Bucket: g.c.ResultsBucket, Key: media.ProgressKey(r.Execution), ContentType: "application/json"})
	if err != nil {
		return media.Transfers{}, err
	}
	if t.ProgressTransfer("").URL != progress.URL {
		return media.Transfers{}, errPresignShape // the codec could not find it
	}
	t.Progress = progress.Query
	return t, nil
}

var (
	errOutputOffPrefix = &adapterError{op: "grant", what: "an output's URL is not under the output prefix"}
	errPresignShape    = &adapterError{op: "grant", what: "a presigned URL does not have the expected shape"}
	errPresignHeaders  = &adapterError{op: "grant", what: "a presigned URL does not sign the expected headers"}
)

// signOne presigns one transfer and splits it into its compact form.
func (g *grants) signOne(ctx context.Context, creds aws.Credentials, req presignRequest) (media.Transfer, string, error) {
	p, err := g.presign(ctx, creds, req)
	if err != nil {
		return media.Transfer{}, "", opError("presign a transfer", err)
	}
	if p.Method != req.Method {
		return media.Transfer{}, "", errPresignShape
	}
	base, shared, rest, err := media.SplitPresigned(p.URL)
	if err != nil {
		// SplitPresigned's error names query parameters: not repeated here.
		return media.Transfer{}, "", errPresignShape
	}
	header, err := signedHeaders(p, req, rest)
	if err != nil {
		return media.Transfer{}, "", err
	}
	return media.Transfer{URL: base, Method: p.Method, Query: rest, Header: header}, shared, nil
}

// signedHeaders is the transfer's headers less Host. They must be exactly the
// conditions this transfer was asked to carry, and the signature must cover
// each: a condition the store does not verify is no condition at all, and the
// create-only PUT and the source's If-Match are what the design rests on.
func signedHeaders(p *v4.PresignedHTTPRequest, req presignRequest, rawQuery string) (map[string]string, error) {
	want := map[string]string{}
	for name, value := range map[string]string{"If-Match": req.IfMatch, "If-None-Match": req.IfNoneMatch, "Content-Type": req.ContentType} {
		if value != "" {
			want[name] = value
		}
	}
	got := map[string]string{}
	for name, values := range p.SignedHeader {
		canonical := http.CanonicalHeaderKey(name)
		if canonical == "Host" {
			continue
		}
		if len(values) != 1 {
			return nil, errPresignHeaders
		}
		got[canonical] = values[0]
	}
	if !maps.Equal(got, want) {
		return nil, errPresignHeaders
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, errPresignShape
	}
	signed := strings.Split(q.Get("X-Amz-SignedHeaders"), ";")
	for name := range want {
		if !slices.Contains(signed, strings.ToLower(name)) {
			return nil, errPresignHeaders
		}
	}
	return got, nil
}

// Head answers an object's size and ETag as the conversion role sees it.
//
// The role has no s3:ListBucket, so S3 answers it 403 for an absent key and
// 403 alone cannot tell absent from denied. The console's own client, which
// can list, decides whether the key exists; the role's HEAD then decides
// whether conversion may read it. The listing is the first key at or after
// the prefix, so an exact match is always the one answered.
func (g *grants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	if err := g.checkStoreBucket(bucket); err != nil {
		return media.ObjectHead{}, err
	}
	exists, err := g.listed(ctx, bucket, key)
	if err != nil {
		return media.ObjectHead{}, err
	}
	if !exists {
		return media.ObjectHead{}, media.ErrNotFound
	}
	api, err := g.headClient(ctx, bucket)
	if err != nil {
		return media.ObjectHead{}, err
	}
	out, err := api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), ExpectedBucketOwner: aws.String(g.c.AccountID)})
	switch {
	case err == nil:
	case isForbidden(err):
		// The infected-tag Deny, or the object deleted since the listing.
		return media.ObjectHead{}, media.ErrDenied
	case httpStatus(err) == http.StatusNotFound:
		return media.ObjectHead{}, media.ErrNotFound
	default:
		return media.ObjectHead{}, opError("s3 HeadObject", err)
	}
	etag := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(out.ETag), `"`), `"`)
	if etag == "" {
		return media.ObjectHead{}, &adapterError{op: "s3 HeadObject", what: "the answer holds no ETag"}
	}
	return media.ObjectHead{Size: aws.ToInt64(out.ContentLength), ETag: etag}, nil
}

// isForbidden is a 403, by status or, with no response to read, by code.
func isForbidden(err error) bool {
	return httpStatus(err) == http.StatusForbidden || isCode(err, "AccessDenied") || isCode(err, "Forbidden")
}

// listed reports whether the bucket holds exactly key. Keys come back URL
// encoded, because XML 1.0 cannot carry every character a key may hold.
func (g *grants) listed(ctx context.Context, bucket, key string) (bool, error) {
	out, err := g.console.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:              aws.String(bucket),
		Prefix:              aws.String(key),
		MaxKeys:             aws.Int32(1),
		EncodingType:        s3types.EncodingTypeUrl,
		ExpectedBucketOwner: aws.String(g.c.AccountID),
	})
	if isCode(err, "NoSuchBucket") {
		return false, nil
	}
	if err != nil {
		return false, opError("s3 ListObjectsV2", err)
	}
	for _, o := range out.Contents {
		name, err := url.QueryUnescape(aws.ToString(o.Key))
		if err != nil {
			return false, &adapterError{op: "s3 ListObjectsV2", what: "a listed key is not URL encoded"}
		}
		if name == key {
			return true, nil
		}
	}
	return false, nil
}

// headClient is the bucket's Head session, assumed once however many callers
// want it, and replaced headSessionMargin before it expires. STS is called
// with no lock held, under the caller's context.
func (g *grants) headClient(ctx context.Context, bucket string) (S3API, error) {
	g.mu.Lock()
	s := g.heads[bucket]
	if s == nil {
		s = &headSession{refreshing: make(chan struct{}, 1)}
		g.heads[bucket] = s
	}
	api := g.freshHead(s)
	g.mu.Unlock()
	if api != nil {
		return api, nil
	}

	select {
	case s.refreshing <- struct{}{}:
		defer func() { <-s.refreshing }()
	case <-ctx.Done():
		return nil, opError("assume the conversion role", ctx.Err())
	}
	// Whoever held the slot may have just replaced the session.
	g.mu.Lock()
	api = g.freshHead(s)
	g.mu.Unlock()
	if api != nil {
		return api, nil
	}

	policy, err := headPolicy(bucket)
	if err != nil {
		return nil, &adapterError{op: "s3 HeadObject", what: "the session policy cannot be built"}
	}
	creds, err := g.assumeSession(ctx, headSessionName, policy)
	if err != nil {
		return nil, err
	}
	api = g.sessionS3(creds, bucket)
	g.mu.Lock()
	s.api, s.expires = api, creds.Expires
	g.mu.Unlock()
	return api, nil
}

// freshHead is s's client while it is in date, else nil. The caller holds mu.
func (g *grants) freshHead(s *headSession) S3API {
	if s.api != nil && g.now().Before(s.expires.Add(-headSessionMargin)) {
		return s.api
	}
	return nil
}

// ReadResult reads the result object with the console's role.
func (g *grants) ReadResult(ctx context.Context, execution string) ([]byte, error) {
	return g.readBounded(ctx, media.ResultKey(execution), media.MaxResultBytes)
}

// ReadProgress reads the progress object with the console's role. The key
// is written into no policy, but an execution that is not one names no
// object of this deployment's.
func (g *grants) ReadProgress(ctx context.Context, execution string) ([]byte, error) {
	if !validExecution(execution) {
		return nil, media.ErrNotFound
	}
	return g.readBounded(ctx, media.ProgressKey(execution), media.MaxProgressBytes)
}

// readBounded reads one object of the results bucket, at most one byte past
// limit, so an oversized object is recognised without being read. The range
// is not trusted to have been honoured.
func (g *grants) readBounded(ctx context.Context, key string, limit int64) ([]byte, error) {
	out, err := g.console.GetObject(ctx, &s3.GetObjectInput{
		Bucket:              aws.String(g.c.ResultsBucket),
		Key:                 aws.String(key),
		Range:               aws.String(fmt.Sprintf("bytes=0-%d", limit)),
		ExpectedBucketOwner: aws.String(g.c.AccountID),
	})
	switch {
	case err == nil:
	case isCode(err, "NoSuchKey"):
		return nil, media.ErrNotFound
	case isCode(err, "InvalidRange"):
		// S3's answer to any range over an empty object. The object exists
		// and holds nothing, which ParseResult refuses as a bad result.
		return []byte{}, nil
	default:
		return nil, opError("s3 GetObject", err)
	}
	defer out.Body.Close()
	b, err := io.ReadAll(io.LimitReader(out.Body, limit+1))
	if err != nil {
		return nil, opError("s3 GetObject", err)
	}
	if int64(len(b)) > limit {
		return nil, media.ErrResultTooLarge
	}
	return b, nil
}

// resultDeleteRounds bounds DeleteResult's listings. A result has one
// version, and a delete marker at most, so the first round deletes them
// all and the second sees none.
const resultDeleteRounds = 4

// DeleteResult deletes every version and every delete marker of the result
// object (spec §5.4, §11 A8); absent is success. A deployment bucket that is
// gone is not: that is a broken deployment, not a clean one.
//
// The deployment bucket is versioned, so a plain delete only puts a marker
// over the result: the result lives on as a noncurrent version (drills F2),
// and a create-only PUT succeeds over a marker as over nothing (F1). Each
// round lists the versions whose key starts with the result's key, deletes
// by version id those whose key is exactly it, and lists again, until a
// listing holds none. A key the listing matches only by prefix is another
// object and is never deleted. The exact key sorts before every longer key
// it prefixes, so a listing whose first page holds none of its versions
// means it has none, whatever follows. Keys come back URL encoded, as in
// listed.
func (g *grants) DeleteResult(ctx context.Context, execution string) error {
	if !validExecution(execution) {
		return &adapterError{op: "s3 DeleteObject", what: "the execution is not 32 hex characters"}
	}
	key := media.ResultKey(execution)
	for range resultDeleteRounds {
		out, err := g.console.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{
			Bucket:              aws.String(g.c.ResultsBucket),
			Prefix:              aws.String(key),
			EncodingType:        s3types.EncodingTypeUrl,
			ExpectedBucketOwner: aws.String(g.c.AccountID),
		})
		if err != nil {
			return opError("s3 ListObjectVersions", err)
		}
		var ids []*string
		match := func(k, id *string) error {
			name, err := url.QueryUnescape(aws.ToString(k))
			if err != nil {
				return &adapterError{op: "s3 ListObjectVersions", what: "a listed key is not URL encoded"}
			}
			if name == key {
				ids = append(ids, id)
			}
			return nil
		}
		for _, v := range out.Versions {
			if err := match(v.Key, v.VersionId); err != nil {
				return err
			}
		}
		for _, m := range out.DeleteMarkers {
			if err := match(m.Key, m.VersionId); err != nil {
				return err
			}
		}
		if len(ids) == 0 {
			return nil
		}
		for _, id := range ids {
			in := &s3.DeleteObjectInput{
				Bucket:              aws.String(g.c.ResultsBucket),
				Key:                 aws.String(key),
				ExpectedBucketOwner: aws.String(g.c.AccountID),
			}
			// A store that names no version for an entry keeps one version
			// of each key: a plain delete removes it.
			if aws.ToString(id) != "" {
				in.VersionId = id
			}
			if _, err := g.console.DeleteObject(ctx, in); err != nil && !isCode(err, "NoSuchKey") && !isCode(err, "NoSuchVersion") {
				return opError("s3 DeleteObject", err)
			}
		}
	}
	return &adapterError{op: "s3 DeleteObject", what: "the result object still has versions after every round"}
}

// DeleteOutputs deletes outputs with the console's role. An absent key is
// success, and so is an absent bucket: a destroyed store's retired rows must
// still clear their cleanup. Every key is checked before the first delete,
// because this runs with the console's own authority over tenant buckets.
func (g *grants) DeleteOutputs(ctx context.Context, bucket string, keys []string) error {
	if err := g.checkStoreBucket(bucket); err != nil {
		return err
	}
	for _, key := range keys {
		if !strings.HasPrefix(key, derivedPrefix) {
			return &adapterError{op: "s3 DeleteObject", what: "refused a key outside derived/"}
		}
	}
	for _, key := range keys {
		_, err := g.console.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket:              aws.String(bucket),
			Key:                 aws.String(key),
			ExpectedBucketOwner: aws.String(g.c.AccountID),
		})
		if isCode(err, "NoSuchBucket") {
			return nil
		}
		if err != nil && !isCode(err, "NoSuchKey") {
			return opError("s3 DeleteObject", err)
		}
	}
	return nil
}
