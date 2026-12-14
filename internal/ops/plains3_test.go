package ops

// The S3 and STS double the plain-probe and plain-verify tests run against:
// two buckets on a loopback server, with the data bucket's plain/ denies and
// the deployment bucket's verdict deny enforced unless a test lifts them.
// Every request is logged, so a test can count them and name each key.

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/rootaws"
)

const (
	plainTestData = "data-ie"
	plainTestDep  = "dep"
	plainTestARN  = "arn:aws:sts::123456789012:assumed-role/operator-ann/ann"
)

// plainTestNow is the double's clock and every run's.
var plainTestNow = time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)

type plainObject struct {
	body    []byte
	version string
	mod     time.Time
}

// plainReq is one request the double answered.
type plainReq struct{ op, bucket, key, version string }

type plainS3 struct {
	url string

	mu      sync.Mutex
	objects map[string]plainObject // "<bucket>/<key>"
	reqs    []plainReq
	signed  map[string]bool // the access key ids requests were signed with
	seq     int

	// What the data bucket lets through that it should refuse.
	allowSecondCreate, allowOverwrite, allowDelete, allowVersionDelete bool
	// conflict answers a second create with a 409 instead of the 412.
	conflict bool
	// batch is how many of a DeleteObjects batch's keys it deletes.
	batch int
	// batchSilent leaves the batch's last key out of the answer.
	batchSilent bool
	// batchNoVersion answers for the key alone each time, never the version.
	batchNoVersion bool
	// headDenied answers HeadBucket 403, naming the region as S3 does.
	headDenied bool
	// garble changes what a GET of a copy returns.
	garble bool
	// noVersions answers every PUT without a version id.
	noVersions bool
	// verdictDenied refuses the verdict PUT, as for anyone but an operator.
	verdictDenied bool
	// fail answers an operation with a status and an S3 error code.
	fail map[string]plainFail
	// pageSize is the most keys one LIST answers.
	pageSize int

	region     string
	lifecycle  string
	versioning string
	// depVersioning is the deployment bucket's.
	depVersioning string
	lock          string
	policy        map[string]string
}

type plainFail struct {
	status int
	code   string
}

// The module's rendered rules and statements (plain_copies.tftest.hcl).
const (
	plainRuleNoncurrent = `<Rule><ID>expire-noncurrent</ID><Status>Enabled</Status><Filter></Filter>` +
		`<NoncurrentVersionExpiration><NoncurrentDays>7</NoncurrentDays></NoncurrentVersionExpiration>` +
		`<Expiration><ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker></Expiration>` +
		`<AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload></Rule>`
	plainRuleR7 = `<Rule><ID>expire-plain-r7</ID><Status>Enabled</Status><Filter><Prefix>plain/r7/</Prefix></Filter>` +
		`<Expiration><Days>7</Days></Expiration></Rule>`

	plainStCreateOnly = `{"Sid":"PlainCopiesAreCreateOnly","Effect":"Deny","Principal":"*","Action":"s3:PutObject",` +
		`"Resource":"arn:aws:s3:::data-ie/plain/*","Condition":{"Null":{"s3:if-none-match":"true"},"Bool":{"s3:ObjectCreationOperation":"true"}}}`
	plainStNeverDeleted = `{"Sid":"PlainCopiesAreNeverDeleted","Effect":"Deny","Principal":"*",` +
		`"Action":["s3:DeleteObject","s3:DeleteObjectVersion"],"Resource":"arn:aws:s3:::data-ie/plain/*"}`
	plainStOperators = `{"Sid":"OnlyOperatorsWritePlainVerdicts","Effect":"Deny","Principal":"*",` +
		`"Action":["s3:PutObject","s3:DeleteObject","s3:DeleteObjectVersion"],"Resource":"arn:aws:s3:::dep/control/plain-verdicts/*",` +
		`"Condition":{"ArnNotLike":{"aws:PrincipalArn":["arn:aws:iam::123456789012:role/operator-*"]}}}`
	plainStMovesFloor = `{"Sid":"OnlyOperatorsWriteMovesFloor","Effect":"Deny","Principal":"*",` +
		`"Action":["s3:PutObject","s3:DeleteObject","s3:DeleteObjectVersion"],` +
		`"Resource":["arn:aws:s3:::dep/control/moves-protocol.json","arn:aws:s3:::dep/control/moves-protocol-auth.json"],` +
		`"Condition":{"ArnNotLike":{"aws:PrincipalArn":["arn:aws:iam::123456789012:role/operator-*"]}}}`
	plainStOther = `{"Sid":"BoxRecordsAreNeverDeleted","Effect":"Deny","Principal":"*","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::dep/control/boxes/*"}`
)

func plainPolicy(statements ...string) string {
	return `{"Version":"2012-10-17","Statement":[` + strings.Join(statements, ",") + `]}`
}

// newPlainS3 is a double whose buckets are set up as the module sets them,
// with this process's AWS environment pointed at it.
func newPlainS3(t *testing.T) *plainS3 {
	t.Helper()
	d := &plainS3{
		objects: map[string]plainObject{}, fail: map[string]plainFail{}, pageSize: 1000,
		region: "eu-west-1", lifecycle: plainRuleNoncurrent + plainRuleR7, versioning: "Enabled", depVersioning: "Enabled",
		policy: map[string]string{
			plainTestData: plainPolicy(plainStCreateOnly, plainStNeverDeleted),
			plainTestDep:  plainPolicy(plainStOther, plainStMovesFloor, plainStOperators),
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(srv.Close)
	d.url = srv.URL
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_SESSION_TOKEN": "",
		"AWS_REGION": "eu-west-1", "AWS_DEFAULT_REGION": "", "AWS_PROFILE": "", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONFIG_FILE": "/dev/null", "AWS_SHARED_CREDENTIALS_FILE": "/dev/null",
		"CARLOS_S3_ENDPOINT": srv.URL, "CARLOS_S3_QUIRKS": "", "AWS_ENDPOINT_URL_STS": srv.URL,
	} {
		t.Setenv(k, v)
	}
	return d
}

func (d *plainS3) config(t *testing.T) aws.Config {
	t.Helper()
	cfg, err := rootaws.LoadDefaultConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// put stores an object as if written at mod.
func (d *plainS3) put(bucket, key string, body []byte, mod time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.store(bucket, key, body, mod)
}

func (d *plainS3) store(bucket, key string, body []byte, mod time.Time) string {
	d.seq++
	v := "v" + strconv.Itoa(d.seq)
	d.objects[bucket+"/"+key] = plainObject{body: body, version: v, mod: mod}
	return v
}

// keys are the bucket's keys under prefix, in order.
func (d *plainS3) keys(bucket, prefix string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, k := range slices.Sorted(maps.Keys(d.objects)) {
		if strings.HasPrefix(k, bucket+"/"+prefix) {
			out = append(out, strings.TrimPrefix(k, bucket+"/"))
		}
	}
	return out
}

func (d *plainS3) body(bucket, key string) []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.objects[bucket+"/"+key].body
}

// ops are the operations answered so far, in order.
func (d *plainS3) ops() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, r := range d.reqs {
		out = append(out, r.op)
	}
	return out
}

// signers are the access key ids requests were signed with, sorted.
func (d *plainS3) signers() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Sorted(maps.Keys(d.signed))
}

// writes are the requests that could change a bucket.
func (d *plainS3) writes() []plainReq {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []plainReq
	for _, r := range d.reqs {
		if strings.HasPrefix(r.op, "Put") || strings.HasPrefix(r.op, "Delete") {
			out = append(out, r)
		}
	}
	return out
}

func plainOp(r *http.Request, key string) string {
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && q.Has("delete"):
		return "DeleteObjects"
	case r.Method == http.MethodPost:
		return "GetCallerIdentity"
	case r.Method == http.MethodHead:
		return "HeadBucket"
	case r.Method == http.MethodPut:
		return "PutObject"
	case r.Method == http.MethodDelete && q.Get("versionId") != "":
		return "DeleteObjectVersion"
	case r.Method == http.MethodDelete:
		return "DeleteObject"
	case q.Has("lifecycle"):
		return "GetBucketLifecycleConfiguration"
	case q.Has("versioning"):
		return "GetBucketVersioning"
	case q.Has("object-lock"):
		return "GetObjectLockConfiguration"
	case q.Has("policy"):
		return "GetBucketPolicy"
	case key == "":
		return "ListObjectsV2"
	}
	return "GetObject"
}

func plainErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code><Message>%s</Message></Error>`, code, code)
}

func (d *plainS3) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	d.mu.Lock()
	defer d.mu.Unlock()
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	op := plainOp(r, key)
	d.reqs = append(d.reqs, plainReq{op, bucket, key, r.URL.Query().Get("versionId")})
	_, signer, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
	signer, _, _ = strings.Cut(signer, "/")
	if d.signed == nil {
		d.signed = map[string]bool{}
	}
	d.signed[signer] = true
	if f, ok := d.fail[op]; ok {
		plainErr(w, f.status, f.code)
		return
	}
	if f, ok := d.fail[op+" "+bucket]; ok {
		plainErr(w, f.status, f.code)
		return
	}
	id := bucket + "/" + key
	obj, there := d.objects[id]
	guarded := bucket == plainTestData && strings.HasPrefix(key, "plain/")
	switch op {
	case "GetCallerIdentity":
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>%s</Arn><UserId>U</UserId><Account>123456789012</Account></GetCallerIdentityResult></GetCallerIdentityResponse>`, plainTestARN)
	case "HeadBucket":
		w.Header().Set("X-Amz-Bucket-Region", d.region)
		if d.headDenied {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if !strings.Contains(r.Header.Get("Authorization"), "/"+d.region+"/s3/") {
			w.WriteHeader(http.StatusMovedPermanently)
		}
	case "PutObject":
		conditional := r.Header.Get("If-None-Match") == "*"
		switch {
		case bucket == plainTestDep && strings.HasPrefix(key, "control/plain-verdicts/") && d.verdictDenied,
			guarded && !conditional && !d.allowOverwrite:
			plainErr(w, http.StatusForbidden, "AccessDenied")
			return
		case conditional && there && d.conflict:
			plainErr(w, http.StatusConflict, "ConditionalRequestConflict")
			return
		case conditional && there && !d.allowSecondCreate:
			plainErr(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		v := d.store(bucket, key, body, plainTestNow)
		if !d.noVersions {
			w.Header().Set("X-Amz-Version-Id", v)
		}
		w.Header().Set("ETag", `"e"`)
	case "DeleteObject", "DeleteObjectVersion":
		if guarded && !(op == "DeleteObject" && d.allowDelete) && !(op == "DeleteObjectVersion" && d.allowVersionDelete) {
			plainErr(w, http.StatusForbidden, "AccessDenied")
			return
		}
		delete(d.objects, id)
		w.WriteHeader(http.StatusNoContent)
	case "DeleteObjects":
		var in struct {
			Object []struct{ Key, VersionId string }
		}
		_ = xml.Unmarshal(body, &in)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<DeleteResult>`)
		for i, o := range in.Object {
			d.reqs[len(d.reqs)-1].key += o.Key + " "
			if d.batchSilent && i == len(in.Object)-1 {
				continue
			}
			if i < d.batch {
				fmt.Fprintf(w, `<Deleted><Key>%s</Key></Deleted>`, o.Key)
				continue
			}
			if d.batchNoVersion {
				o.VersionId = ""
			}
			fmt.Fprintf(w, `<Error><Key>%s</Key><VersionId>%s</VersionId><Code>AccessDenied</Code><Message>Access Denied</Message></Error>`, o.Key, o.VersionId)
		}
		fmt.Fprint(w, `</DeleteResult>`)
	case "GetObject":
		if !there {
			plainErr(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		w.Header().Set("X-Amz-Version-Id", obj.version)
		if d.garble {
			fmt.Fprint(w, "other bytes")
			return
		}
		_, _ = w.Write(obj.body)
	case "ListObjectsV2":
		d.list(w, r, bucket)
	case "GetBucketLifecycleConfiguration":
		if d.lifecycle == "" {
			plainErr(w, http.StatusNotFound, "NoSuchLifecycleConfiguration")
			return
		}
		fmt.Fprintf(w, `<LifecycleConfiguration>%s</LifecycleConfiguration>`, d.lifecycle)
	case "GetBucketVersioning":
		status := d.versioning
		if bucket == plainTestDep {
			status = d.depVersioning
		}
		fmt.Fprintf(w, `<VersioningConfiguration><Status>%s</Status></VersioningConfiguration>`, status)
	case "GetObjectLockConfiguration":
		if d.lock == "" {
			plainErr(w, http.StatusNotFound, "ObjectLockConfigurationNotFoundError")
			return
		}
		fmt.Fprint(w, d.lock)
	case "GetBucketPolicy":
		if d.policy[bucket] == "" {
			plainErr(w, http.StatusNotFound, "NoSuchBucketPolicy")
			return
		}
		fmt.Fprint(w, d.policy[bucket])
	}
}

// list answers one page of at most pageSize keys.
func (d *plainS3) list(w http.ResponseWriter, r *http.Request, bucket string) {
	prefix, after := r.URL.Query().Get("prefix"), r.URL.Query().Get("continuation-token")
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(d.objects)) {
		k, ok := strings.CutPrefix(k, bucket+"/")
		if ok && strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	more := len(keys) > d.pageSize
	if more {
		keys = keys[:d.pageSize]
	}
	fmt.Fprintf(w, `<ListBucketResult><IsTruncated>%t</IsTruncated>`, more)
	if more {
		fmt.Fprintf(w, `<NextContinuationToken>%s</NextContinuationToken>`, keys[len(keys)-1])
	}
	for _, k := range keys {
		fmt.Fprintf(w, `<Contents><Key>%s</Key><LastModified>%s</LastModified></Contents>`, k, d.objects[bucket+"/"+k].mod.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	fmt.Fprint(w, `</ListBucketResult>`)
}
