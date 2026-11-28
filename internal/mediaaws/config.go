// Package mediaaws is media conversion's AWS adapter (spec §5.4, §5.5, §8):
// media.Engine over ECS, media.Grants over STS and S3, and storecfg.Buckets
// over S3's bucket configuration calls. It is the one package on the
// conversion path that imports the AWS SDK; the core packages see only those
// three interfaces.
//
// Every error it answers is safe to show an operator (preflight F6): the
// text names the operation and an API code or a kind of failure, never a
// URL, a query, a header, a credential or a session policy. See adapterError.
package mediaaws

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/s3meter"
)

// Config is the media-engine module's output, the console's
// CARLOS_MEDIA_ENGINE. TaskDefinitions is keyed by media.ClassKey.String().
type Config struct {
	V               int               `json:"v"`
	Region          string            `json:"region"`
	Cluster         string            `json:"cluster"`
	TaskDefinitions map[string]string `json:"task_definitions"`
	Subnets         []string          `json:"subnets"`
	SecurityGroup   string            `json:"security_group"`
	ConversionRole  string            `json:"conversion_role"`
	ResultsBucket   string            `json:"results_bucket"`
	StorePrefix     string            `json:"store_prefix"`
	AccountID       string            `json:"account_id"`
	Image           media.ImageInfo   `json:"image"`
}

var (
	regionPattern  = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	accountPattern = regexp.MustCompile(`^[0-9]{12}$`)
	digestPattern  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	bucketPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// AWS issues these ids with 8 or 17 lower-case hex characters.
	securityGroupPattern = regexp.MustCompile(`^sg-([0-9a-f]{8}|[0-9a-f]{17})$`)
	subnetPattern        = regexp.MustCompile(`^subnet-([0-9a-f]{8}|[0-9a-f]{17})$`)
)

// configClasses are the four classes a config must name, exactly.
func configClasses() []string {
	var out []string
	for _, preset := range []string{media.PresetVideo720p, media.PresetAudioAAC} {
		for _, class := range []string{media.ClassShort, media.ClassLong} {
			out = append(out, media.ClassKey{Preset: preset, Class: class}.String())
		}
	}
	slices.Sort(out)
	return out
}

// ParseConfig decodes CARLOS_MEDIA_ENGINE strictly: no unknown field, nothing
// after the object, version 1, exactly the four classes, each a task
// definition ARN pinned to a revision in this region and account, at least
// one subnet, and an image pinned by digest. Its errors are diagnostics for
// whoever deploys the console.
func ParseConfig(v string) (Config, error) {
	dec := json.NewDecoder(bytes.NewReader([]byte(v)))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return Config{}, errors.New("media engine config: not a JSON object of the expected shape")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("media engine config: data after the object")
	}
	if err := c.validate(); err != nil {
		return Config{}, fmt.Errorf("media engine config: %w", err)
	}
	return c, nil
}

func (c Config) validate() error {
	switch {
	case c.V != 1:
		return errors.New("v is not 1")
	case !regionPattern.MatchString(c.Region):
		return errors.New("region is not an AWS region")
	case !accountPattern.MatchString(c.AccountID):
		return errors.New("account_id is not 12 digits")
	case strings.TrimSpace(c.Cluster) == "":
		return errors.New("cluster is empty")
	case !securityGroupPattern.MatchString(c.SecurityGroup):
		return errors.New("security_group is not a security group id")
	case !bucketPattern.MatchString(c.ResultsBucket):
		return errors.New("results_bucket is not a bucket name")
	case strings.TrimSpace(c.StorePrefix) == "":
		return errors.New("store_prefix is empty")
	case !digestPattern.MatchString(c.Image.Digest):
		return errors.New("image digest is not sha256 and 64 lower-case hex characters")
	case len(c.Subnets) == 0:
		return errors.New("no subnets")
	}
	for _, s := range c.Subnets {
		if !subnetPattern.MatchString(s) {
			return errors.New("a subnet is not a subnet id")
		}
	}
	role := regexp.MustCompile(`^arn:aws[a-z-]*:iam::` + c.AccountID + `:role/[A-Za-z0-9+=,.@_/-]+$`)
	if !role.MatchString(c.ConversionRole) {
		return errors.New("conversion_role is not a role in this account")
	}
	return c.validateTaskDefinitions()
}

func (c Config) validateTaskDefinitions() error {
	var keys []string
	for k := range c.TaskDefinitions {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, configClasses()) {
		return fmt.Errorf("task_definitions must name exactly %s", strings.Join(configClasses(), ", "))
	}
	revision := regexp.MustCompile(`^arn:aws[a-z-]*:ecs:` + regexp.QuoteMeta(c.Region) + `:` + c.AccountID + `:task-definition/[A-Za-z0-9_-]{1,255}:[1-9][0-9]*$`)
	for _, k := range keys {
		if !revision.MatchString(c.TaskDefinitions[k]) {
			return fmt.Errorf("task_definitions[%s] is not a task definition ARN with a revision in this region and account", k)
		}
	}
	return nil
}

// ECSAPI is the part of the ECS client the engine uses.
type ECSAPI interface {
	RunTask(context.Context, *ecs.RunTaskInput, ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	DescribeTasks(context.Context, *ecs.DescribeTasksInput, ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	ListTasks(context.Context, *ecs.ListTasksInput, ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	StopTask(context.Context, *ecs.StopTaskInput, ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
	DescribeTaskDefinition(context.Context, *ecs.DescribeTaskDefinitionInput, ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
}

// STSAPI is the part of the STS client the grants use.
type STSAPI interface {
	AssumeRole(context.Context, *sts.AssumeRoleInput, ...func(*sts.Options)) (*sts.AssumeRoleOutput, error)
}

// S3API is the part of the S3 client the grants and the bucket settings use.
// Options reports the client's region, which Inspect compares a bucket's
// location with.
type S3API interface {
	Options() s3.Options

	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	ListObjectVersions(context.Context, *s3.ListObjectVersionsInput, ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error)

	HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	GetBucketLocation(context.Context, *s3.GetBucketLocationInput, ...func(*s3.Options)) (*s3.GetBucketLocationOutput, error)
	GetBucketEncryption(context.Context, *s3.GetBucketEncryptionInput, ...func(*s3.Options)) (*s3.GetBucketEncryptionOutput, error)
	GetBucketVersioning(context.Context, *s3.GetBucketVersioningInput, ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error)
	GetBucketPolicy(context.Context, *s3.GetBucketPolicyInput, ...func(*s3.Options)) (*s3.GetBucketPolicyOutput, error)
	GetBucketLifecycleConfiguration(context.Context, *s3.GetBucketLifecycleConfigurationInput, ...func(*s3.Options)) (*s3.GetBucketLifecycleConfigurationOutput, error)
	GetBucketCors(context.Context, *s3.GetBucketCorsInput, ...func(*s3.Options)) (*s3.GetBucketCorsOutput, error)
	PutBucketCors(context.Context, *s3.PutBucketCorsInput, ...func(*s3.Options)) (*s3.PutBucketCorsOutput, error)
	PutBucketLifecycleConfiguration(context.Context, *s3.PutBucketLifecycleConfigurationInput, ...func(*s3.Options)) (*s3.PutBucketLifecycleConfigurationOutput, error)
	DeleteBucketCors(context.Context, *s3.DeleteBucketCorsInput, ...func(*s3.Options)) (*s3.DeleteBucketCorsOutput, error)
	DeleteBucketLifecycle(context.Context, *s3.DeleteBucketLifecycleInput, ...func(*s3.Options)) (*s3.DeleteBucketLifecycleOutput, error)
	GetBucketTagging(context.Context, *s3.GetBucketTaggingInput, ...func(*s3.Options)) (*s3.GetBucketTaggingOutput, error)
	PutBucketTagging(context.Context, *s3.PutBucketTaggingInput, ...func(*s3.Options)) (*s3.PutBucketTaggingOutput, error)
}

// New builds the engine and the grants on real clients from the console's
// default AWS configuration, in the config's region. WithS3Endpoint and
// WithS3HTTP apply to the console's own S3 client as well as to the sessions.
func New(ctx context.Context, c Config, opts ...GrantsOption) (media.Engine, media.Grants, error) {
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.Region))
	if err != nil {
		return nil, nil, opError("load AWS configuration", err)
	}
	var o grantsOptions
	for _, opt := range opts {
		opt(&o)
	}
	console := s3.NewFromConfig(cfg, s3meter.Option(), func(s *s3.Options) {
		if o.endpoint != "" {
			s.BaseEndpoint = aws.String(o.endpoint)
			s.UsePathStyle = true
		}
		if o.wrapHTTP != nil {
			s.HTTPClient = o.wrapHTTP(s.HTTPClient)
		}
	})
	assume := assumeRole(sts.NewFromConfig(cfg), c.ConversionRole)
	return NewEngine(c, ecs.NewFromConfig(cfg)), NewGrants(c, assume, console, opts...), nil
}

// sessionSeconds is the life of every assumed session: the longest a role
// assumed from a role may last, and the grant's lifetime (spec §5.4).
const sessionSeconds = int32(media.GrantLifetime / time.Second)

// assumeRole is the grants' assume function over STS: one session on role,
// narrowed by policy.
func assumeRole(api STSAPI, role string) func(ctx context.Context, sessionName, policy string) (aws.Credentials, error) {
	return func(ctx context.Context, sessionName, policy string) (aws.Credentials, error) {
		out, err := api.AssumeRole(ctx, &sts.AssumeRoleInput{
			RoleArn:         aws.String(role),
			RoleSessionName: aws.String(sessionName),
			DurationSeconds: aws.Int32(sessionSeconds),
			Policy:          aws.String(policy),
		})
		if err != nil {
			return aws.Credentials{}, opError("sts AssumeRole", err)
		}
		cr := out.Credentials
		if cr == nil || cr.AccessKeyId == nil || cr.SecretAccessKey == nil || cr.SessionToken == nil || cr.Expiration == nil {
			return aws.Credentials{}, errors.New("media: sts AssumeRole: the answer holds no complete credentials")
		}
		return aws.Credentials{
			AccessKeyID:     *cr.AccessKeyId,
			SecretAccessKey: *cr.SecretAccessKey,
			SessionToken:    *cr.SessionToken,
			CanExpire:       true,
			Expires:         *cr.Expiration,
			Source:          "media-conversion-session",
		}, nil
	}
}

// adapterError is what the adapters answer in place of an SDK error. An SDK
// error's text can hold a request URL (a transport failure quotes it whole)
// and an API message can echo the request, and engine errors reach operators
// verbatim, so neither is ever kept. The only thing it unwraps to is the
// context's own error, so a caller can still tell a timeout from the rest.
type adapterError struct {
	op, what string
	ctxErr   error
}

func (e *adapterError) Error() string { return "media: " + e.op + ": " + e.what }

func (e *adapterError) Unwrap() error { return e.ctxErr }

// opError turns err from op into an adapterError.
func opError(op string, err error) error {
	out := &adapterError{op: op, what: describe(err)}
	switch {
	case errors.Is(err, context.Canceled):
		out.ctxErr = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		out.ctxErr = context.DeadlineExceeded
	}
	return out
}

// SafeCause names err in words safe for a log: the context's end, a known AWS
// error code and HTTP status, or that the request failed. It never repeats
// err's own text, which can hold a request URL or the service's response.
func SafeCause(err error) string { return describe(err) }

// describe names err without quoting it: the context's end, or a known API
// code and HTTP status, or a bare status, or that the request failed.
func describe(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	}
	status := httpStatus(err)
	if code := shownCode(err); code != "" {
		if status != 0 {
			return code + " (HTTP " + strconv.Itoa(status) + ")"
		}
		return code
	}
	if status != 0 {
		return "HTTP " + strconv.Itoa(status)
	}
	return "the request failed before an answer came back"
}

// knownAPICodes are the only error codes a diagnostic repeats. A code is text
// from the response, so its shape proves nothing: whatever answers at the
// endpoint can put a credential or a hostname there. Every code this package
// compares with isCode is listed, and TestEveryComparedCodeIsKnown holds that.
var knownAPICodes = map[string]bool{
	// Compared by this package.
	"AccessDenied":                 true,
	"ConflictException":            true,
	"ExpiredTokenException":        true,
	"Forbidden":                    true,
	"InvalidParameterException":    true,
	"InvalidRange":                 true,
	"NoSuchBucket":                 true,
	"NoSuchBucketPolicy":           true,
	"NoSuchCORSConfiguration":      true,
	"NoSuchKey":                    true,
	"NoSuchLifecycleConfiguration": true,
	"NoSuchTagSet":                 true,
	"NoSuchVersion":                true,
	"ThrottlingException":          true,
	"TooManyRequestsException":     true,
	"ServerSideEncryptionConfigurationNotFoundError": true,

	// Credentials and signing.
	"AuthFailure":                 true,
	"ExpiredToken":                true,
	"IncompleteSignature":         true,
	"InvalidAccessKeyId":          true,
	"InvalidClientTokenId":        true,
	"InvalidToken":                true,
	"RequestExpired":              true,
	"RequestTimeTooSkewed":        true,
	"SignatureDoesNotMatch":       true,
	"UnrecognizedClientException": true,

	// Permissions.
	"AccessDeniedException":   true,
	"AccountProblem":          true,
	"AllAccessDisabled":       true,
	"RegionDisabledException": true,
	"UnauthorizedOperation":   true,
	"MalformedPolicyDocument": true,
	"PackedPolicyTooLarge":    true,

	// Throttling.
	"RequestLimitExceeded": true,
	"SlowDown":             true,
	"Throttling":           true,

	// The service's own faults.
	"InternalError":       true,
	"InternalFailure":     true,
	"InternalServerError": true,
	"RequestTimeout":      true,
	"ServerException":     true,
	"ServiceUnavailable":  true,

	// ECS's refusals of a task.
	"ClientException":          true,
	"ClusterNotFoundException": true,
	"PlatformUnknownException": true,
}

// shownCode is err's API error code if a diagnostic may repeat it, else "".
// It decides what is printed and nothing else: apiCode and isCode classify.
func shownCode(err error) string {
	if code := apiCode(err); knownAPICodes[code] {
		return code
	}
	return ""
}

// apiCodePattern is the shape of an AWS error code. Anything else is not
// compared: it did not come from the API's own vocabulary.
var apiCodePattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

// apiCode is err's API error code, "" when it has none or an unusable one.
func apiCode(err error) string {
	var api smithy.APIError
	if !errors.As(err, &api) {
		return ""
	}
	if code := api.ErrorCode(); apiCodePattern.MatchString(code) {
		return code
	}
	return ""
}

// isCode reports whether err is the API error code. Codes are the API's
// contract; messages are not, and are never compared.
func isCode(err error, code string) bool { return apiCode(err) == code }

// httpStatus is the HTTP status err carries, 0 when it never got an answer.
func httpStatus(err error) int {
	var re interface{ HTTPStatusCode() int }
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}
