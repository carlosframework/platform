package objstore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// stubS3V is the s3VersionAPI seam with per-method hooks; an unset hook fails
// the test, as stubS3's do. calls records every call in order.
type stubS3V struct {
	t     *testing.T
	calls []string

	getVersioning func(*awss3.GetBucketVersioningInput) (*awss3.GetBucketVersioningOutput, error)
	putVersioning func(*awss3.PutBucketVersioningInput) (*awss3.PutBucketVersioningOutput, error)
	getLifecycle  func(*awss3.GetBucketLifecycleConfigurationInput) (*awss3.GetBucketLifecycleConfigurationOutput, error)
	putLifecycle  func(*awss3.PutBucketLifecycleConfigurationInput) (*awss3.PutBucketLifecycleConfigurationOutput, error)
	listVersions  func(*awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error)
	deleteObjects func(*awss3.DeleteObjectsInput) (*awss3.DeleteObjectsOutput, error)
	copyObject    func(*awss3.CopyObjectInput) (*awss3.CopyObjectOutput, error)
	headObject    func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error)
	deleteObject  func(*awss3.DeleteObjectInput) (*awss3.DeleteObjectOutput, error)
}

func stubCall[I, O any](s *stubS3V, name string, hook func(I) (O, error), in I) (O, error) {
	s.calls = append(s.calls, name)
	if hook == nil {
		s.t.Fatalf("unexpected %s call", name)
	}
	return hook(in)
}

func (s *stubS3V) GetBucketVersioning(_ context.Context, in *awss3.GetBucketVersioningInput, _ ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error) {
	return stubCall(s, "GetBucketVersioning", s.getVersioning, in)
}
func (s *stubS3V) PutBucketVersioning(_ context.Context, in *awss3.PutBucketVersioningInput, _ ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error) {
	return stubCall(s, "PutBucketVersioning", s.putVersioning, in)
}
func (s *stubS3V) GetBucketLifecycleConfiguration(_ context.Context, in *awss3.GetBucketLifecycleConfigurationInput, _ ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
	return stubCall(s, "GetBucketLifecycleConfiguration", s.getLifecycle, in)
}
func (s *stubS3V) PutBucketLifecycleConfiguration(_ context.Context, in *awss3.PutBucketLifecycleConfigurationInput, _ ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
	return stubCall(s, "PutBucketLifecycleConfiguration", s.putLifecycle, in)
}
func (s *stubS3V) ListObjectVersions(_ context.Context, in *awss3.ListObjectVersionsInput, _ ...func(*awss3.Options)) (*awss3.ListObjectVersionsOutput, error) {
	return stubCall(s, "ListObjectVersions", s.listVersions, in)
}
func (s *stubS3V) DeleteObjects(_ context.Context, in *awss3.DeleteObjectsInput, _ ...func(*awss3.Options)) (*awss3.DeleteObjectsOutput, error) {
	return stubCall(s, "DeleteObjects", s.deleteObjects, in)
}
func (s *stubS3V) HeadObject(_ context.Context, in *awss3.HeadObjectInput, _ ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error) {
	return stubCall(s, "HeadObject", s.headObject, in)
}
func (s *stubS3V) DeleteObject(_ context.Context, in *awss3.DeleteObjectInput, _ ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error) {
	return stubCall(s, "DeleteObject", s.deleteObject, in)
}
func (s *stubS3V) CopyObject(_ context.Context, in *awss3.CopyObjectInput, _ ...func(*awss3.Options)) (*awss3.CopyObjectOutput, error) {
	return stubCall(s, "CopyObject", s.copyObject, in)
}

func noLifecycle(*awss3.GetBucketLifecycleConfigurationInput) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
	return nil, &smithyAPIErrorStub{code: "NoSuchLifecycleConfiguration", msg: "none"}
}

func lifecycleOf(rules ...s3types.LifecycleRule) func(*awss3.GetBucketLifecycleConfigurationInput) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
	return func(*awss3.GetBucketLifecycleConfigurationInput) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
		return &awss3.GetBucketLifecycleConfigurationOutput{Rules: rules}, nil
	}
}

// The rule goes on before versioning, and is exactly the platform's: whole
// bucket, noncurrent versions after keep_days with no newer-versions cap,
// expired delete markers cleaned up, nothing else.
func TestEnsureVersioningWritesTheRuleFirst(t *testing.T) {
	var rule s3types.LifecycleRule
	var status s3types.BucketVersioningStatus
	api := &stubS3V{t: t, getLifecycle: noLifecycle,
		putLifecycle: func(in *awss3.PutBucketLifecycleConfigurationInput) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
			if len(in.LifecycleConfiguration.Rules) != 1 {
				t.Fatalf("rules = %+v, want one", in.LifecycleConfiguration.Rules)
			}
			rule = in.LifecycleConfiguration.Rules[0]
			return &awss3.PutBucketLifecycleConfigurationOutput{}, nil
		},
		putVersioning: func(in *awss3.PutBucketVersioningInput) (*awss3.PutBucketVersioningOutput, error) {
			status = in.VersioningConfiguration.Status
			return &awss3.PutBucketVersioningOutput{}, nil
		},
	}
	p := &awsProvisioner{s3v: api}
	if err := p.EnsureVersioning(context.Background(), "b", VersioningWant{KeepDays: 30}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.calls, ","); got != "GetBucketLifecycleConfiguration,PutBucketLifecycleConfiguration,PutBucketVersioning" {
		t.Fatalf("calls = %s", got)
	}
	if status != s3types.BucketVersioningStatusEnabled {
		t.Fatalf("status = %q", status)
	}
	if days, ok := ourRule(rule); !ok || days != 30 {
		t.Fatalf("the written rule is not the platform's: %+v", rule)
	}
	if rule.NoncurrentVersionExpiration.NewerNoncurrentVersions != nil {
		t.Fatal("the rule caps newer noncurrent versions, so overwrites could push history out")
	}
	if !aws.ToBool(rule.Expiration.ExpiredObjectDeleteMarker) || rule.Expiration.Days != nil {
		t.Fatalf("expiration = %+v", rule.Expiration)
	}
}

// Anything but the platform's own rule is refused, and nothing is written.
func TestEnsureVersioningRefusesAForeignRule(t *testing.T) {
	uploads := s3types.LifecycleRule{ID: aws.String("carlos-abort-multipart"), Status: s3types.ExpirationStatusEnabled,
		Filter:                         &s3types.LifecycleRuleFilter{Prefix: aws.String("")},
		AbortIncompleteMultipartUpload: &s3types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(1)}}
	ours := versioningRule(30)
	capped := versioningRule(30)
	capped.NoncurrentVersionExpiration = &s3types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(30), NewerNoncurrentVersions: aws.Int32(1)}
	scoped := versioningRule(30)
	scoped.Filter = &s3types.LifecycleRuleFilter{Prefix: aws.String("tmp/")}
	tagged := versioningRule(30)
	tagged.Filter = &s3types.LifecycleRuleFilter{Prefix: aws.String(""), Tag: &s3types.Tag{Key: aws.String("k"), Value: aws.String("v")}}
	transition := versioningRule(30)
	transition.NoncurrentVersionTransitions = []s3types.NoncurrentVersionTransition{{NoncurrentDays: aws.Int32(1)}}
	expireCurrent := versioningRule(30)
	expireCurrent.Expiration = &s3types.LifecycleExpiration{ExpiredObjectDeleteMarker: aws.Bool(true), Days: aws.Int32(1)}
	disabled := versioningRule(30)
	disabled.Status = s3types.ExpirationStatusDisabled
	for name, rules := range map[string][]s3types.LifecycleRule{
		"uploads": {uploads}, "ours-plus-uploads": {ours, uploads}, "capped": {capped}, "scoped": {scoped},
		"tagged": {tagged}, "transition": {transition}, "expire-current": {expireCurrent}, "disabled": {disabled},
	} {
		t.Run(name, func(t *testing.T) {
			api := &stubS3V{t: t, getLifecycle: lifecycleOf(rules...)}
			p := &awsProvisioner{s3v: api}
			if err := p.EnsureVersioning(context.Background(), "b", VersioningWant{KeepDays: 30}); !errors.Is(err, ErrLifecycleInUse) {
				t.Fatalf("EnsureVersioning = %v, want ErrLifecycleInUse", err)
			}
			if len(api.calls) != 1 {
				t.Fatalf("calls = %v, want only the read", api.calls)
			}
		})
	}
}

// The platform's own rule is left alone when right and rewritten when
// keep_days moved; the bucket is always set Enabled, never Suspended.
func TestEnsureVersioningOwnRule(t *testing.T) {
	for _, tc := range []struct {
		name  string
		held  int
		want  VersioningWant
		calls string
	}{
		{"unchanged", 30, VersioningWant{KeepDays: 30}, "GetBucketLifecycleConfiguration,PutBucketVersioning"},
		{"raised", 30, VersioningWant{KeepDays: 90}, "GetBucketLifecycleConfiguration,PutBucketLifecycleConfiguration,PutBucketVersioning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var status s3types.BucketVersioningStatus
			api := &stubS3V{t: t, getLifecycle: lifecycleOf(versioningRule(tc.held)),
				putLifecycle: func(in *awss3.PutBucketLifecycleConfigurationInput) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
					if days, ok := ourRule(in.LifecycleConfiguration.Rules[0]); !ok || days != tc.want.KeepDays {
						t.Fatalf("rewrote %+v", in.LifecycleConfiguration.Rules)
					}
					return &awss3.PutBucketLifecycleConfigurationOutput{}, nil
				},
				putVersioning: func(in *awss3.PutBucketVersioningInput) (*awss3.PutBucketVersioningOutput, error) {
					status = in.VersioningConfiguration.Status
					return &awss3.PutBucketVersioningOutput{}, nil
				},
			}
			p := &awsProvisioner{s3v: api}
			if err := p.EnsureVersioning(context.Background(), "b", tc.want); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(api.calls, ","); got != tc.calls {
				t.Fatalf("calls = %s, want %s", got, tc.calls)
			}
			if status != s3types.BucketVersioningStatusEnabled {
				t.Fatalf("status = %s, want Enabled", status)
			}
		})
	}
}

func TestEnsureVersioningRefusesBadKeepDaysAndNoClient(t *testing.T) {
	p := &awsProvisioner{s3v: &stubS3V{t: t}}
	if err := p.EnsureVersioning(context.Background(), "b", VersioningWant{KeepDays: 7}); err == nil {
		t.Fatal("wrote a 7-day rule")
	}
	if err := (&awsProvisioner{}).EnsureVersioning(context.Background(), "b", VersioningWant{KeepDays: 30}); !errors.Is(err, ErrVersioningUnsupported) {
		t.Fatalf("no client: %v", err)
	}
}

func TestReadVersioning(t *testing.T) {
	api := &stubS3V{t: t, getLifecycle: lifecycleOf(versioningRule(60)),
		getVersioning: func(*awss3.GetBucketVersioningInput) (*awss3.GetBucketVersioningOutput, error) {
			return &awss3.GetBucketVersioningOutput{Status: s3types.BucketVersioningStatusEnabled}, nil
		}}
	got, err := (&awsProvisioner{s3v: api}).ReadVersioning(context.Background(), "b")
	if err != nil || got != (BucketVersioning{Status: "Enabled", Rule: RuleOurs, KeepDays: 60}) {
		t.Fatalf("ReadVersioning = %+v, %v", got, err)
	}
}

// One page of one key's versions, newest first, delete markers included,
// with the marker to resume from while the listing is still on the key.
func TestListVersionsOneKeyNewestFirst(t *testing.T) {
	at := func(m int) *time.Time { v := time.Date(2026, 11, 22, 10, m, 0, 0, time.UTC); return &v }
	var in *awss3.ListObjectVersionsInput
	api := &stubS3V{t: t, listVersions: func(got *awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
		in = got
		return &awss3.ListObjectVersionsOutput{IsTruncated: aws.Bool(true), NextKeyMarker: aws.String("k"), NextVersionIdMarker: aws.String("v2"),
			Versions: []s3types.ObjectVersion{
				{Key: aws.String("k"), VersionId: aws.String("v3"), IsLatest: aws.Bool(false), Size: aws.Int64(3), LastModified: at(3)},
				{Key: aws.String("k"), VersionId: aws.String("v2"), Size: aws.Int64(2), LastModified: at(2)},
			},
			DeleteMarkers: []s3types.DeleteMarkerEntry{{Key: aws.String("k"), VersionId: aws.String("m4"), IsLatest: aws.Bool(true), LastModified: at(4)}}}, nil
	}}
	got, next, err := (&awsProvisioner{s3v: api}).ListVersions(context.Background(), "b", "k", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range got {
		ids = append(ids, fmt.Sprintf("%s:%v:%v", v.VersionID, v.Current, v.DeleteMarker))
	}
	if strings.Join(ids, " ") != "m4:true:true v3:false:false v2:false:false" || next != "v2" {
		t.Fatalf("versions = %v, next %q", ids, next)
	}
	if aws.ToString(in.Prefix) != "k" || aws.ToInt32(in.MaxKeys) != 3 || in.KeyMarker != nil {
		t.Fatalf("first page asked for %+v", in)
	}

	// Resuming names the key and the version to start after, and a page that
	// has moved on to another key has no next.
	api.listVersions = func(got *awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
		in = got
		return &awss3.ListObjectVersionsOutput{IsTruncated: aws.Bool(true), NextKeyMarker: aws.String("k2"), NextVersionIdMarker: aws.String("x"),
			Versions: []s3types.ObjectVersion{
				{Key: aws.String("k"), VersionId: aws.String("v1"), Size: aws.Int64(1), LastModified: at(1)},
				{Key: aws.String("k2"), VersionId: aws.String("x"), Size: aws.Int64(9), LastModified: at(9)},
			}}, nil
	}
	got, next, err = (&awsProvisioner{s3v: api}).ListVersions(context.Background(), "b", "k", "v2", 3)
	if err != nil || len(got) != 1 || got[0].VersionID != "v1" || next != "" {
		t.Fatalf("second page = %+v, next %q, %v", got, next, err)
	}
	if aws.ToString(in.KeyMarker) != "k" || aws.ToString(in.VersionIdMarker) != "v2" {
		t.Fatalf("resume asked for %+v", in)
	}
}

// StatVersion finds a version by id however deep it is: a HEAD naming it,
// a delete marker's 405, an unknown id's 404 or 400, and current from the
// newest entry of the key.
func TestStatVersion(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	newest := func(id string, marker bool) func(*awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
		return func(in *awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
			if aws.ToInt32(in.MaxKeys) != 1 || aws.ToString(in.Prefix) != "k" {
				t.Fatalf("current lookup asked for %+v", in)
			}
			if marker {
				return &awss3.ListObjectVersionsOutput{DeleteMarkers: []s3types.DeleteMarkerEntry{{Key: aws.String("k"), VersionId: aws.String(id), IsLatest: aws.Bool(true)}}}, nil
			}
			return &awss3.ListObjectVersionsOutput{Versions: []s3types.ObjectVersion{{Key: aws.String("k"), VersionId: aws.String(id), IsLatest: aws.Bool(true)}}}, nil
		}
	}
	respErr := func(status int) error {
		return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: errors.New("x")}}
	}
	for _, tc := range []struct {
		name    string
		head    func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error)
		current string
		marker  bool
		want    ObjectVersion
		err     error
	}{
		{"old version", func(in *awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) {
			if aws.ToString(in.VersionId) != "v1" {
				t.Fatalf("head asked for %q", aws.ToString(in.VersionId))
			}
			return &awss3.HeadObjectOutput{ContentLength: aws.Int64(7), LastModified: &at}, nil
		}, "v9", false, ObjectVersion{VersionID: "v1", Size: 7, Modified: at}, nil},
		{"current", func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) {
			return &awss3.HeadObjectOutput{ContentLength: aws.Int64(7), LastModified: &at}, nil
		}, "v1", false, ObjectVersion{VersionID: "v1", Size: 7, Modified: at, Current: true}, nil},
		{"delete marker", func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) { return nil, respErr(405) },
			"v1", true, ObjectVersion{VersionID: "v1", DeleteMarker: true, Current: true}, nil},
		{"unknown", func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) { return nil, respErr(404) }, "", false, ObjectVersion{}, ErrNoSuchVersion},
		{"unparseable", func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) { return nil, respErr(400) }, "", false, ObjectVersion{}, ErrNoSuchVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &stubS3V{t: t, headObject: tc.head, listVersions: newest(tc.current, tc.marker)}
			got, err := (&awsProvisioner{s3v: api}).StatVersion(context.Background(), "b", "k", "v1")
			if !errors.Is(err, tc.err) || got != tc.want {
				t.Fatalf("StatVersion = %+v, %v; want %+v, %v", got, err, tc.want, tc.err)
			}
		})
	}
	api := &stubS3V{t: t, headObject: func(*awss3.HeadObjectInput) (*awss3.HeadObjectOutput, error) { return nil, respErr(500) }}
	if _, err := (&awsProvisioner{s3v: api}).StatVersion(context.Background(), "b", "k", "v1"); err == nil || errors.Is(err, ErrNoSuchVersion) {
		t.Fatalf("a 500 = %v, want a plain error", err)
	}
}

// A restore is a copy from the version asked for, with the key and version
// percent-encoded and no tags carried over.
func TestRestoreVersionCopies(t *testing.T) {
	var in *awss3.CopyObjectInput
	api := &stubS3V{t: t, copyObject: func(got *awss3.CopyObjectInput) (*awss3.CopyObjectOutput, error) {
		in = got
		return &awss3.CopyObjectOutput{VersionId: aws.String("new")}, nil
	}}
	id, err := (&awsProvisioner{s3v: api}).RestoreVersion(context.Background(), "b", "dir/a b+c.bin", "3HL4k+J/x=")
	if err != nil || id != "new" {
		t.Fatalf("RestoreVersion = %q, %v", id, err)
	}
	if got := aws.ToString(in.CopySource); got != "b/dir/a%20b%2Bc.bin?versionId=3HL4k%2BJ%2Fx%3D" {
		t.Fatalf("CopySource = %q", got)
	}
	if aws.ToString(in.Bucket) != "b" || aws.ToString(in.Key) != "dir/a b+c.bin" {
		t.Fatalf("destination = %s/%s", aws.ToString(in.Bucket), aws.ToString(in.Key))
	}
	if in.TaggingDirective != s3types.TaggingDirectiveReplace || len(aws.ToString(in.Tagging)) != 0 || in.MetadataDirective != s3types.MetadataDirectiveCopy {
		t.Fatalf("directives = tagging %q (%q), metadata %q", in.TaggingDirective, aws.ToString(in.Tagging), in.MetadataDirective)
	}
}

// EmptyVersions deletes every version and delete marker, round after round
// until the listing is empty, and surfaces a per-key failure.
func TestEmptyVersionsDeletesVersionsAndMarkers(t *testing.T) {
	rounds := []*awss3.ListObjectVersionsOutput{
		{Versions: []s3types.ObjectVersion{{Key: aws.String("a"), VersionId: aws.String("1")}, {Key: aws.String("a"), VersionId: aws.String("2")}},
			DeleteMarkers: []s3types.DeleteMarkerEntry{{Key: aws.String("b"), VersionId: aws.String("3")}}},
		{},
	}
	var deleted []string
	api := &stubS3V{t: t,
		listVersions: func(in *awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
			if in.KeyMarker != nil {
				t.Fatal("followed a marker into entries already deleted")
			}
			out := rounds[0]
			rounds = rounds[1:]
			return out, nil
		},
		deleteObjects: func(in *awss3.DeleteObjectsInput) (*awss3.DeleteObjectsOutput, error) {
			for _, o := range in.Delete.Objects {
				deleted = append(deleted, aws.ToString(o.Key)+"@"+aws.ToString(o.VersionId))
			}
			return &awss3.DeleteObjectsOutput{}, nil
		},
	}
	if err := (&awsProvisioner{s3v: api}).EmptyVersions(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(deleted, " ") != "a@1 a@2 b@3" {
		t.Fatalf("deleted = %v", deleted)
	}

	api = &stubS3V{t: t,
		listVersions: func(*awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
			return &awss3.ListObjectVersionsOutput{Versions: []s3types.ObjectVersion{{Key: aws.String("a"), VersionId: aws.String("1")}}}, nil
		},
		deleteObjects: func(*awss3.DeleteObjectsInput) (*awss3.DeleteObjectsOutput, error) {
			return &awss3.DeleteObjectsOutput{Errors: []s3types.Error{{Key: aws.String("a"), VersionId: aws.String("1"), Code: aws.String("AccessDenied")}}}, nil
		},
	}
	if err := (&awsProvisioner{s3v: api}).EmptyVersions(context.Background(), "b"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("per-key failure = %v", err)
	}

	api = &stubS3V{t: t, listVersions: func(*awss3.ListObjectVersionsInput) (*awss3.ListObjectVersionsOutput, error) {
		return nil, &smithyAPIErrorStub{code: "NoSuchBucket", msg: "gone"}
	}}
	if err := (&awsProvisioner{s3v: api}).EmptyVersions(context.Background(), "b"); err != nil {
		t.Fatalf("absent bucket = %v, want nil", err)
	}
}

// The real constructor wires the versioning client.
func TestNewAWSProvisionerIsAVersioner(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "y")
	p, err := NewAWSProvisioner(context.Background(), "eu-west-1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if ap, ok := p.(*awsProvisioner); !ok || ap.s3v == nil {
		t.Fatal("NewAWSProvisioner built no versioning client")
	}
	if _, ok := p.(Versioner); !ok {
		t.Fatal("the AWS provisioner is not a Versioner")
	}
}
