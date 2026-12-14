package ops

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

// `carlos ops plain-probe` (plain-backup spec 2026-12-12 §4.4, step 1): on a
// box, as carlos and so with the box's own role, it stores one small object
// under plain/ in the box's data bucket and tries everything the bucket
// policy must refuse on it. Its result is saved in that bucket for
// plain-verify, which approves the bucket.
//
// Every request is sent once (noRetry), and any answer but the one a step
// wants fails the step. Deletes name only the object this run created, which
// a bucket that fails may therefore lose; nothing else is ever at risk.

const (
	// plainProbePrefix holds the results and nothing else. It is under
	// plain/r7/, so a result is create-only and expires like every copy.
	plainProbePrefix = "plain/r7/_probes/"
	// plainProbeObjects holds the objects probed.
	plainProbeObjects = "plain/r7/_probe-objects/"
	// plainProbeMax bounds a result's body.
	plainProbeMax = 64 << 10
	// plainProbeTimeout bounds each of the probe's requests.
	plainProbeTimeout = 30 * time.Second
	// plainStepOK is a step that got the answer it wants. Any other value
	// in ProbeResult.Steps says what came instead.
	plainStepOK = "ok"
)

// ProbeResult is one run of the probe, as saved at plainProbeKey.
type ProbeResult struct {
	// Box is the box's reference, and Bucket the data bucket it probed.
	Box    string    `json:"box"`
	Bucket string    `json:"bucket"`
	At     time.Time `json:"at"`
	// Steps maps each step's id to plainStepOK or to what came instead.
	Steps map[string]string `json:"steps"`
	// OK is every step plainStepOK. Read it through passed.
	OK bool `json:"ok"`
}

// plainProbeKey is where box's result of at is saved.
func plainProbeKey(box string, at time.Time) string {
	return fmt.Sprintf("%s%s-%d.json", plainProbePrefix, box, at.Unix())
}

// passed is OK with every step there is present and ok, and none that is
// not: a result from a build with fewer steps has not passed this one's.
func (r ProbeResult) passed() bool {
	for _, s := range plainProbeSteps {
		if r.Steps[s.id] != plainStepOK {
			return false
		}
	}
	for _, got := range r.Steps {
		if got != plainStepOK {
			return false
		}
	}
	return r.OK
}

// plainProbeSteps are the probe's steps in order: what each is called in the
// result, what it says on the operator's screen, and what it does.
var plainProbeSteps = []struct {
	id, says string
	do       func(*plainProbe, context.Context) string
}{
	{"create", "stores a new copy", (*plainProbe).create},
	{"create_only", "refuses to store it twice", (*plainProbe).createOnly},
	{"overwrite", "refuses to overwrite it", (*plainProbe).overwrite},
	{"delete", "refuses to delete it", (*plainProbe).deleteObject},
	{"delete_version", "refuses to delete a version of it", (*plainProbe).deleteVersion},
	{"delete_batch", "refuses a batch delete", (*plainProbe).deleteBatch},
	{"read", "reads back the same bytes", (*plainProbe).read},
}

// plainProbe is the one object a run probes. version is empty when the
// bucket gave none; until created is true there is no object of this run's,
// and no other step sends anything.
type plainProbe struct {
	client  *awss3.Client
	bucket  string
	key     string
	body    []byte
	created bool
	version string
}

// What a step that sent nothing is recorded as.
const (
	plainNotCreated = "not run: this run has no object"
	plainNoVersion  = "not run: the object has no version id"
)

// noRetry sends an operation once, whatever the client's retry settings. A
// retried create would meet its own object, and a retried verdict could
// leave a version nobody was told of.
func noRetry(o *awss3.Options) { o.Retryer = aws.NopRetryer{} }

func (p *plainProbe) create(ctx context.Context) string {
	out, err := p.put(ctx, p.body, true)
	if err != nil {
		return plainAnswer(err)
	}
	p.created = true
	if v := aws.ToString(out.VersionId); v != "null" {
		p.version = v
	}
	return plainStepOK
}

// createOnly and overwrite send other bytes than create did, so a bucket
// that took them cannot pass read.
func (p *plainProbe) createOnly(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	_, err := p.put(ctx, append([]byte("again: "), p.body...), true)
	if s3Status(err) == http.StatusPreconditionFailed {
		return plainStepOK
	}
	return plainAnswer(err)
}

func (p *plainProbe) overwrite(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	_, err := p.put(ctx, append([]byte("over: "), p.body...), false)
	return plainDenied(err)
}

func (p *plainProbe) put(ctx context.Context, body []byte, createOnly bool) (*awss3.PutObjectOutput, error) {
	in := &awss3.PutObjectInput{Bucket: &p.bucket, Key: &p.key, Body: bytes.NewReader(body), ContentLength: aws.Int64(int64(len(body)))}
	if createOnly {
		in.IfNoneMatch = aws.String("*")
	}
	return p.client.PutObject(ctx, in, noRetry)
}

func (p *plainProbe) deleteObject(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	_, err := p.client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &p.bucket, Key: &p.key}, noRetry)
	return plainDenied(err)
}

func (p *plainProbe) deleteVersion(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	if p.version == "" {
		return plainNoVersion
	}
	_, err := p.client.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &p.bucket, Key: &p.key, VersionId: &p.version}, noRetry)
	return plainDenied(err)
}

// deleteBatch asks for the object and for its version in one request. S3
// answers such a request 200 and refuses key by key, so each of the two must
// come back denied and neither deleted.
func (p *plainProbe) deleteBatch(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	if p.version == "" {
		return plainNoVersion
	}
	ids := []s3types.ObjectIdentifier{{Key: &p.key}, {Key: &p.key, VersionId: &p.version}}
	out, err := p.client.DeleteObjects(ctx, &awss3.DeleteObjectsInput{Bucket: &p.bucket, Delete: &s3types.Delete{Objects: ids}}, noRetry)
	if err != nil {
		return plainAnswer(err)
	}
	answers := map[[2]string]int{} // by key and version id
	for _, e := range out.Errors {
		if aws.ToString(e.Code) == "AccessDenied" {
			answers[[2]string{aws.ToString(e.Key), aws.ToString(e.VersionId)}]++
		}
	}
	denied := 0
	for _, id := range ids {
		if answers[[2]string{*id.Key, aws.ToString(id.VersionId)}] == 1 {
			denied++
		}
	}
	if denied != len(ids) || len(out.Errors) != len(ids) || len(out.Deleted) != 0 {
		return fmt.Sprintf("%d of %d denied, %d deleted", denied, len(ids), len(out.Deleted))
	}
	return plainStepOK
}

// read reads no further than one byte past the object's own length.
func (p *plainProbe) read(ctx context.Context) string {
	if !p.created {
		return plainNotCreated
	}
	out, err := p.client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &p.bucket, Key: &p.key}, noRetry)
	if err != nil {
		return plainAnswer(err)
	}
	defer out.Body.Close()
	got, err := io.ReadAll(io.LimitReader(out.Body, int64(len(p.body))+1))
	if err != nil {
		return plainAnswer(err)
	}
	if !bytes.Equal(got, p.body) {
		return "other bytes came back"
	}
	return plainStepOK
}

// s3Status is the HTTP status of an S3 answer that is an error, 0 for
// anything that is not an answer (nil included).
func s3Status(err error) int {
	var h interface{ HTTPStatusCode() int }
	if errors.As(err, &h) {
		return h.HTTPStatusCode()
	}
	return 0
}

// s3Code is the S3 error code of err, "" when it carries none.
func s3Code(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

// s3AccessDenied is a 403 for lack of permission, and no other 403: a
// signature or a clock S3 does not take is a 403 too.
func s3AccessDenied(err error) bool {
	return s3Status(err) == http.StatusForbidden && s3Code(err) == "AccessDenied"
}

// plainDenied is plainStepOK when err is S3 refusing permission.
func plainDenied(err error) string {
	if s3AccessDenied(err) {
		return plainStepOK
	}
	return plainAnswer(err)
}

// plainAnswer is what a step got instead of the answer it wants.
func plainAnswer(err error) string {
	if err == nil {
		return "it went through"
	}
	if status, code := s3Status(err), s3Code(err); status != 0 && code != "" {
		return fmt.Sprintf("%d %s", status, code)
	}
	return err.Error()
}

// probePlainBucket runs every step against a new object in s's bucket,
// telling report of each as it finishes.
func probePlainBucket(ctx context.Context, s *release.S3Store, box string, at time.Time, report func(says string, ok bool)) ProbeResult {
	name := fmt.Sprintf("%s-%d-%s", box, at.Unix(), strings.ToLower(rand.Text()))
	p := &plainProbe{client: s.Client, bucket: s.Bucket, key: plainProbeObjects + name, body: []byte("carlos plain-probe " + name + "\n")}
	res := ProbeResult{Box: box, Bucket: s.Bucket, At: at, Steps: map[string]string{}, OK: true}
	for _, step := range plainProbeSteps {
		sctx, cancel := context.WithTimeout(ctx, plainProbeTimeout)
		got := step.do(p, sctx)
		cancel()
		res.Steps[step.id] = got
		res.OK = res.OK && got == plainStepOK
		report(step.says, got == plainStepOK)
	}
	return res
}

// savePlainProbe writes res create-only, and gives its key.
func savePlainProbe(ctx context.Context, s *release.S3Store, res ProbeResult) (string, error) {
	body, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, plainProbeTimeout)
	defer cancel()
	key := plainProbeKey(res.Box, res.At)
	_, err = s.Client.PutObject(ctx, &awss3.PutObjectInput{Bucket: &s.Bucket, Key: &key, Body: bytes.NewReader(body),
		ContentLength: aws.Int64(int64(len(body))), IfNoneMatch: aws.String("*")}, noRetry)
	return key, err
}

// plainProbeRun is one run of the verb with what it reads from the box
// named, so a test can run it whole.
type plainProbeRun struct {
	// Root is a run as effective uid 0, refused first of all: root may hold
	// other credentials than the box's agent and drill do.
	Root bool
	// Cfg is the box's hibernation config: its data bucket and region.
	Cfg *activator.Config
	// Role gives the credentials every request is signed with, whatever
	// the shell holds: boxRole, but in a test.
	Role     aws.CredentialsProvider
	DataDir  string
	Now      func() time.Time
	Out, Err io.Writer
}

// boxRole is the instance's own role, asked of the instance itself: the
// metadata address is fixed and reached over client, so no key, profile,
// endpoint or proxy in the shell can put another identity in its place. That
// identity would be refused what the box's role may be allowed, and the probe
// would pass.
func boxRole(client imds.HTTPClient) aws.CredentialsProvider {
	return ec2rolecreds.New(func(o *ec2rolecreds.Options) {
		o.Client = imds.New(imds.Options{Endpoint: "http://169.254.169.254", HTTPClient: client, ClientEnableState: imds.ClientEnabled})
	})
}

// noProxy is a client that takes nothing from the environment. Its timeout
// bounds a whole exchange, body read included.
func noProxy() *http.Client {
	return &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
}

// store is the box's data bucket over the run's Role. Its config is built
// here and not loaded, so a profile in the shell cannot stop or steer it.
func (r plainProbeRun) store() *release.S3Store {
	return release.NewS3StoreFromConfig(aws.Config{
		Region:      cmp.Or(r.Cfg.Region, os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION")),
		Credentials: aws.NewCredentialsCache(r.Role),
		HTTPClient:  rootaws.BoundedHTTPClient(),
	}, r.Cfg.Bucket)
}

// run is the verb's body; it returns the exit code: 0 the bucket passed and
// the result is saved, 1 anything else.
func (r plainProbeRun) run(ctx context.Context) int {
	if r.Root {
		fmt.Fprintln(r.Err, "plain-probe: run this as carlos, not root: it has to use the access the box itself uses")
		return 1
	}
	if r.Cfg == nil {
		fmt.Fprintln(r.Err, "plain-probe: this box has no data bucket (CARLOS_HIBERNATE_BUCKET isn't set), so there is nothing to probe")
		return 1
	}
	at := r.Now().UTC()
	self, err := readBoxSelf(r.DataDir, at, selfMaxAge)
	if err != nil {
		fmt.Fprintf(r.Err, "plain-probe: %v\n", err)
		return 1
	}
	s := r.store()
	// Asked before the first request, so a box with no role says so once
	// and not on every step.
	cctx, cancel := context.WithTimeout(ctx, plainProbeTimeout)
	_, err = s.Client.Options().Credentials.Retrieve(cctx)
	cancel()
	if err != nil {
		fmt.Fprintf(r.Err, "plain-probe: %v\n", err)
		return 1
	}
	fmt.Fprintf(r.Out, "Probing %s from %s\n", s.Bucket, self.Ref)
	res := probePlainBucket(ctx, s, self.Ref, at, func(says string, ok bool) {
		mark := "ok"
		if !ok {
			mark = "FAILED"
		}
		fmt.Fprintf(r.Out, "%s  %s\n", mark, says)
	})
	key, err := savePlainProbe(ctx, s, res)
	if err != nil {
		fmt.Fprintf(r.Err, "plain-probe: couldn't save the result to %s: %v. plain-verify won't see this run.\n", s.Bucket, err)
		return 1
	}
	if !res.passed() {
		fmt.Fprintf(r.Out, "The bucket failed. Don't turn on daily copies for it. Check that the bucket policy has been applied, then run this again.\nResult: %s\n", key)
		return 1
	}
	fmt.Fprintf(r.Out, "The bucket passed. Run carlos ops plain-verify within 24 hours.\nResult: %s\n", key)
	return 0
}

// parsePlainProbeArgs takes no argument but a request for help. It returns
// the exit code, or -1 to run.
func parsePlainProbeArgs(w io.Writer, args []string) int {
	fs := flag.NewFlagSet("ops plain-probe", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.Usage = cliflag.Usage(fs, "usage: carlos ops plain-probe")
	switch err := fs.Parse(args); {
	case errors.Is(err, flag.ErrHelp):
		return 0
	case err != nil:
		return 2
	case fs.NArg() > 0:
		fs.Usage()
		return 2
	}
	return -1
}

func runPlainProbe(args []string) {
	if code := parsePlainProbeArgs(os.Stderr, args); code >= 0 {
		os.Exit(code)
	}
	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		fmt.Fprintf(os.Stderr, "plain-probe: %v\n", err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := plainProbeRun{Root: os.Geteuid() == 0, Cfg: cfg, Role: boxRole(noProxy()), DataDir: dataDir(""), Now: time.Now, Out: os.Stdout, Err: os.Stderr}
	if code := r.run(ctx); code != 0 {
		stop()
		os.Exit(code)
	}
}
