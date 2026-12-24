package awsmanaged

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/carlosframework/platform/internal/fleetstore"
)

const (
	testIAMRegion = "us-east-1"
	testPrefix    = "carlos-fleet-"
	testUserPath  = "/carlos-managed-fleet/"
	testBoundary  = "arn:aws:iam::" + testAccount + ":policy/carlos-managed-fleet-boundary"
	foreignAcct   = "999999999999"
	testFleet     = "shop"
)

func testStorageConfig() StorageConfig {
	return StorageConfig{
		Deployment: testDeployment, AccountID: testAccount, IAMRegion: testIAMRegion, BucketPrefix: testPrefix,
		UserPath: testUserPath, BoundaryARN: testBoundary, Regions: []string{testRegion, otherRegion, "us-east-1"},
	}
}

// fakeBucket is one bucket's whole state. A nil field is "not configured".
type fakeBucket struct {
	region, owner string
	tags          []s3types.Tag
	versioning    s3types.BucketVersioningStatus
	mfa           s3types.MFADeleteStatus
	enc           *s3types.ServerSideEncryptionConfiguration
	pab           *s3types.PublicAccessBlockConfiguration
	rules         []s3types.LifecycleRule
	// aclResets counts CreateBucket calls that hit this existing bucket in
	// us-east-1, where S3 answers success and resets the bucket's ACLs.
	aclResets int
}

// fakeS3World is S3's global bucket namespace; fakeS3 is one region's
// client onto it. before fails a call with no effect; after applies the
// call and then loses its answer.
type fakeS3World struct {
	t        *testing.T
	mu       sync.Mutex
	buckets  map[string]*fakeBucket
	counts   map[string]int
	before   func(op string, n int) error
	after    func(op string, n int) error
	dropPuts map[string]bool // a put answers success and changes nothing
	legacyEU bool
	creates  []*awss3.CreateBucketInput
	regions  []string // region of each CreateBucket call
	attempts []int    // RetryMaxAttempts of each CreateBucket call
	dropTags bool     // a create takes effect without its tags
}

type fakeS3 struct {
	w      *fakeS3World
	region string
}

func newFakeS3World(t *testing.T) *fakeS3World {
	return &fakeS3World{t: t, buckets: map[string]*fakeBucket{}, counts: map[string]int{}, dropPuts: map[string]bool{}}
}

func (w *fakeS3World) count(op string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.counts[op]
}

func (w *fakeS3World) puts() int {
	n := 0
	for _, op := range []string{"PutBucketVersioning", "PutBucketEncryption", "PutPublicAccessBlock", "PutBucketLifecycleConfiguration"} {
		n += w.count(op)
	}
	return n
}

func (w *fakeS3World) bucket(name string) *fakeBucket {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buckets[name]
}

// call runs one operation under the world lock: before, effect, after.
func (w *fakeS3World) call(op string, effect func() error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.counts[op]++
	n := w.counts[op]
	if w.before != nil {
		if err := w.before(op, n); err != nil {
			return err
		}
	}
	if err := effect(); err != nil {
		return err
	}
	if w.after != nil {
		return w.after(op, n)
	}
	return nil
}

// owned finds bucket and checks ExpectedBucketOwner, which every call but
// CreateBucket must carry.
func (w *fakeS3World) owned(name, owner *string) (*fakeBucket, error) {
	if owner == nil {
		w.t.Errorf("call on %s without ExpectedBucketOwner", aws.ToString(name))
		return nil, apiErr("AccessDenied")
	}
	b := w.buckets[aws.ToString(name)]
	if b == nil {
		return nil, apiErr("NoSuchBucket")
	}
	if b.owner != aws.ToString(owner) {
		return nil, apiErr("AccessDenied")
	}
	return b, nil
}

func (f *fakeS3) CreateBucket(ctx context.Context, in *awss3.CreateBucketInput, optFns ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error) {
	w := f.w
	var o awss3.Options
	for _, fn := range optFns {
		fn(&o)
	}
	err := w.call("CreateBucket", func() error {
		w.creates = append(w.creates, in)
		w.regions = append(w.regions, f.region)
		w.attempts = append(w.attempts, o.RetryMaxAttempts)
		var lc string
		var tags []s3types.Tag
		if c := in.CreateBucketConfiguration; c != nil {
			lc, tags = string(c.LocationConstraint), c.Tags
		}
		switch {
		case f.region == "us-east-1" && lc != "":
			return apiErr("InvalidLocationConstraint")
		case f.region != "us-east-1" && lc != f.region:
			return apiErr("IllegalLocationConstraintException")
		}
		name := aws.ToString(in.Bucket)
		if b := w.buckets[name]; b != nil {
			if b.owner != testAccount {
				return apiErr("BucketAlreadyExists")
			}
			if b.region == "us-east-1" && f.region == "us-east-1" {
				b.aclResets++
				return nil
			}
			return apiErr("BucketAlreadyOwnedByYou")
		}
		w.buckets[name] = &fakeBucket{region: f.region, owner: testAccount, tags: append([]s3types.Tag(nil), tags...)}
		if len(tags) == 0 || w.dropTags {
			w.buckets[name].tags = nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &awss3.CreateBucketOutput{}, nil
}

func (f *fakeS3) GetBucketLocation(ctx context.Context, in *awss3.GetBucketLocationInput, _ ...func(*awss3.Options)) (*awss3.GetBucketLocationOutput, error) {
	out := &awss3.GetBucketLocationOutput{}
	return out, f.w.call("GetBucketLocation", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		switch {
		case b.region == "us-east-1":
		case b.region == "eu-west-1" && f.w.legacyEU:
			out.LocationConstraint = "EU"
		default:
			out.LocationConstraint = s3types.BucketLocationConstraint(b.region)
		}
		return nil
	})
}

func (f *fakeS3) GetBucketTagging(ctx context.Context, in *awss3.GetBucketTaggingInput, _ ...func(*awss3.Options)) (*awss3.GetBucketTaggingOutput, error) {
	out := &awss3.GetBucketTaggingOutput{}
	return out, f.w.call("GetBucketTagging", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if b.tags == nil {
			return apiErr("NoSuchTagSet")
		}
		out.TagSet = append(out.TagSet, b.tags...)
		return nil
	})
}

func (f *fakeS3) GetBucketVersioning(ctx context.Context, in *awss3.GetBucketVersioningInput, _ ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error) {
	out := &awss3.GetBucketVersioningOutput{}
	return out, f.w.call("GetBucketVersioning", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		out.Status, out.MFADelete = b.versioning, s3types.MFADeleteStatus(b.mfa)
		return nil
	})
}

func (f *fakeS3) PutBucketVersioning(ctx context.Context, in *awss3.PutBucketVersioningInput, _ ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error) {
	return &awss3.PutBucketVersioningOutput{}, f.w.call("PutBucketVersioning", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if !f.w.dropPuts["PutBucketVersioning"] {
			b.versioning = in.VersioningConfiguration.Status
		}
		return nil
	})
}

func (f *fakeS3) GetBucketEncryption(ctx context.Context, in *awss3.GetBucketEncryptionInput, _ ...func(*awss3.Options)) (*awss3.GetBucketEncryptionOutput, error) {
	out := &awss3.GetBucketEncryptionOutput{}
	return out, f.w.call("GetBucketEncryption", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if b.enc == nil {
			return apiErr("ServerSideEncryptionConfigurationNotFoundError")
		}
		out.ServerSideEncryptionConfiguration = b.enc
		return nil
	})
}

func (f *fakeS3) PutBucketEncryption(ctx context.Context, in *awss3.PutBucketEncryptionInput, _ ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error) {
	return &awss3.PutBucketEncryptionOutput{}, f.w.call("PutBucketEncryption", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if !f.w.dropPuts["PutBucketEncryption"] {
			b.enc = in.ServerSideEncryptionConfiguration
		}
		return nil
	})
}

func (f *fakeS3) GetPublicAccessBlock(ctx context.Context, in *awss3.GetPublicAccessBlockInput, _ ...func(*awss3.Options)) (*awss3.GetPublicAccessBlockOutput, error) {
	out := &awss3.GetPublicAccessBlockOutput{}
	return out, f.w.call("GetPublicAccessBlock", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if b.pab == nil {
			return apiErr("NoSuchPublicAccessBlockConfiguration")
		}
		out.PublicAccessBlockConfiguration = b.pab
		return nil
	})
}

func (f *fakeS3) PutPublicAccessBlock(ctx context.Context, in *awss3.PutPublicAccessBlockInput, _ ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error) {
	return &awss3.PutPublicAccessBlockOutput{}, f.w.call("PutPublicAccessBlock", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if !f.w.dropPuts["PutPublicAccessBlock"] {
			b.pab = in.PublicAccessBlockConfiguration
		}
		return nil
	})
}

func (f *fakeS3) GetBucketLifecycleConfiguration(ctx context.Context, in *awss3.GetBucketLifecycleConfigurationInput, _ ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
	out := &awss3.GetBucketLifecycleConfigurationOutput{}
	return out, f.w.call("GetBucketLifecycleConfiguration", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if b.rules == nil {
			return apiErr("NoSuchLifecycleConfiguration")
		}
		out.Rules = append(out.Rules, b.rules...)
		return nil
	})
}

func (f *fakeS3) PutBucketLifecycleConfiguration(ctx context.Context, in *awss3.PutBucketLifecycleConfigurationInput, _ ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
	return &awss3.PutBucketLifecycleConfigurationOutput{}, f.w.call("PutBucketLifecycleConfiguration", func() error {
		b, err := f.w.owned(in.Bucket, in.ExpectedBucketOwner)
		if err != nil {
			return err
		}
		if f.w.dropPuts["PutBucketLifecycleConfiguration"] {
			return nil
		}
		// S3 reads an empty prefix filter back as a bare <Filter/>.
		b.rules = nil
		for _, r := range in.LifecycleConfiguration.Rules {
			if r.Filter != nil && aws.ToString(r.Filter.Prefix) == "" {
				f := *r.Filter
				f.Prefix = nil
				r.Filter = &f
			}
			b.rules = append(b.rules, r)
		}
		return nil
	})
}

type testStorage struct {
	*Storage
	s3  *fakeS3World
	iam *fakeIAM
}

func newTestStorage(t *testing.T) testStorage {
	t.Helper()
	w, fi := newFakeS3World(t), newFakeIAM(t)
	cfg := testStorageConfig()
	clients := map[string]s3API{}
	for _, r := range cfg.Regions {
		clients[r] = &fakeS3{w: w, region: r}
	}
	s, err := newStorage(cfg, clients, fi)
	if err != nil {
		t.Fatal(err)
	}
	return testStorage{Storage: s, s3: w, iam: fi}
}

func testNames(t *testing.T, fleet string) (string, string) {
	t.Helper()
	b, u, err := fleetResourceNames(testStorageConfig(), fleet)
	if err != nil {
		t.Fatal(err)
	}
	return b, u
}

// ownTags is the tag set this deployment writes on fleet's bucket.
func ownTags(fleet string) []s3types.Tag {
	return []s3types.Tag{{Key: aws.String("carlos:deployment"), Value: aws.String(testDeployment)}, {Key: aws.String("carlos:fleet"), Value: aws.String(fleet)}}
}

// drifted is the refusal an unproven existing resource must get.
func drifted(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, errDrift) {
		t.Fatalf("want a drift refusal, got %v", err)
	}
	noLeak(t, err.Error())
}

// wantPrepared checks every fixed bucket setting.
func wantPrepared(t *testing.T, b *fakeBucket, region string) {
	t.Helper()
	if b == nil || b.region != region || b.owner != testAccount {
		t.Fatalf("bucket %+v", b)
	}
	if b.versioning != s3types.BucketVersioningStatusEnabled {
		t.Errorf("versioning %q", b.versioning)
	}
	if b.enc == nil || len(b.enc.Rules) != 1 || b.enc.Rules[0].ApplyServerSideEncryptionByDefault.SSEAlgorithm != s3types.ServerSideEncryptionAes256 ||
		b.enc.Rules[0].ApplyServerSideEncryptionByDefault.KMSMasterKeyID != nil {
		t.Errorf("encryption %+v", b.enc)
	}
	if p := b.pab; p == nil || !aws.ToBool(p.BlockPublicAcls) || !aws.ToBool(p.IgnorePublicAcls) || !aws.ToBool(p.BlockPublicPolicy) || !aws.ToBool(p.RestrictPublicBuckets) {
		t.Errorf("public access block %+v", b.pab)
	}
	if len(b.rules) != 1 {
		t.Fatalf("lifecycle %+v", b.rules)
	}
	r := b.rules[0]
	if r.Status != s3types.ExpirationStatusEnabled || aws.ToInt32(r.NoncurrentVersionExpiration.NoncurrentDays) != 7 ||
		aws.ToInt32(r.AbortIncompleteMultipartUpload.DaysAfterInitiation) != 7 || r.Expiration != nil || len(r.Transitions) != 0 {
		t.Errorf("lifecycle rule %+v", r)
	}
}

// TestFleetUserNamesItsBucket: a fleet's bucket is exactly the prefix and its
// user's name, so a policy can name it through ${aws:username}.
func TestFleetUserNamesItsBucket(t *testing.T) {
	userRE := regexp.MustCompile(`^[0-9a-f]{24}$`)
	buckets, users := map[string]bool{}, map[string]bool{}
	for _, deployment := range []string{"production", "staging"} {
		for _, fleet := range []string{"shop", "shop-2", "blog"} {
			var first string
			for _, prefix := range []string{"carlos-fleet-", "carlos-mf-"} {
				cfg := testStorageConfig()
				cfg.Deployment, cfg.BucketPrefix = deployment, prefix
				bucket, user, err := fleetResourceNames(cfg, fleet)
				if err != nil {
					t.Fatal(err)
				}
				if bucket != prefix+user {
					t.Errorf("%s/%s: bucket %s is not prefix %s and user %s", deployment, fleet, bucket, prefix, user)
				}
				if !userRE.MatchString(user) {
					t.Errorf("%s/%s: user %s is not 24 hex characters", deployment, fleet, user)
				}
				if first == "" {
					first = user
				}
				if user != first {
					t.Errorf("%s/%s: user %s under one prefix, %s under another", deployment, fleet, first, user)
				}
				buckets[bucket], users[user] = true, true
			}
		}
	}
	if len(buckets) != 12 || len(users) != 6 {
		t.Errorf("%d distinct buckets and %d distinct users, want 12 and 6", len(buckets), len(users))
	}
}

func TestAWSFleetBucketContract(t *testing.T) {
	ctx := context.Background()
	t.Run("names", func(t *testing.T) {
		sum := sha256.Sum256([]byte(testDeployment + "/" + testFleet))
		suffix := hex.EncodeToString(sum[:])[:24]
		b, u := testNames(t, testFleet)
		// The literal pins the hash rule itself: SHA-256 of "production/shop",
		// first 24 hex characters.
		if b != testPrefix+suffix || u != "393916115501bd63d8e58b67" || b != "carlos-fleet-393916115501bd63d8e58b67" {
			t.Fatalf("%s %s", b, u)
		}
		other := testStorageConfig()
		other.Deployment = "staging"
		b2, _, _ := fleetResourceNames(other, testFleet)
		b3, _ := testNames(t, "shop-2")
		if b2 == b || b3 == b {
			t.Fatal("names collide across deployments or fleets")
		}
		for _, bad := range []string{"", "Shop", "shop/x", "../shop", strings.Repeat("a", 64)} {
			if _, _, err := fleetResourceNames(testStorageConfig(), bad); err == nil {
				t.Errorf("accepted fleet %q", bad)
			}
		}
	})
	t.Run("create", func(t *testing.T) {
		s := newTestStorage(t)
		got, err := s.EnsureFleetStorage(ctx, testFleet, testRegion)
		bucket, _ := testNames(t, testFleet)
		if err != nil || got != (fleetstore.FleetStorage{Bucket: bucket, Region: testRegion}) {
			t.Fatalf("%+v %v", got, err)
		}
		wantPrepared(t, s.s3.bucket(bucket), testRegion)
		in := s.s3.creates[0]
		c := in.CreateBucketConfiguration
		if c == nil || c.LocationConstraint != testRegion || len(c.Tags) != 2 || aws.ToString(c.Tags[0].Key) != "carlos:deployment" ||
			aws.ToString(c.Tags[0].Value) != testDeployment || aws.ToString(c.Tags[1].Key) != "carlos:fleet" || aws.ToString(c.Tags[1].Value) != testFleet {
			t.Fatalf("create request %+v", c)
		}
		if in.ACL != "" || in.ObjectLockEnabledForBucket != nil || in.GrantFullControl != nil || in.GrantWrite != nil {
			t.Fatal("create request grants access")
		}
		if s.iam.count("CreateAccessKey") != 0 {
			t.Fatal("preparing storage minted a key")
		}
		if s.s3.count("CreateBucket") != 1 || s.s3.attempts[0] != 1 || s.s3.count("GetBucketLocation") != 2 {
			t.Fatalf("absent bucket: %d creates (attempts %v), %d location reads", s.s3.count("CreateBucket"), s.s3.attempts, s.s3.count("GetBucketLocation"))
		}
		// A retry converges with no writes and no create.
		puts, policyPuts := s.s3.puts(), s.iam.count("PutUserPolicy")
		again, err := s.EnsureFleetStorage(ctx, testFleet, testRegion)
		if err != nil || again != got || s.s3.puts() != puts || s.iam.count("PutUserPolicy") != policyPuts || s.s3.count("CreateBucket") != 1 {
			t.Fatalf("retry %+v %v, puts %d->%d", again, err, puts, s.s3.puts())
		}
	})
	t.Run("us-east-1", func(t *testing.T) {
		s := newTestStorage(t)
		got, err := s.EnsureFleetStorage(ctx, testFleet, "us-east-1")
		if err != nil || got.Region != "us-east-1" {
			t.Fatalf("%+v %v", got, err)
		}
		c := s.s3.creates[0].CreateBucketConfiguration
		if c == nil || c.LocationConstraint != "" || len(c.Tags) != 2 {
			t.Fatalf("us-east-1 create request %+v", c)
		}
		// A second pass reads the bucket and never re-creates it: in
		// us-east-1 that would succeed and reset its ACLs.
		bucket, _ := testNames(t, testFleet)
		if _, err := s.EnsureFleetStorage(ctx, testFleet, "us-east-1"); err != nil {
			t.Fatal(err)
		}
		if s.s3.count("CreateBucket") != 1 || s.s3.bucket(bucket).aclResets != 0 {
			t.Fatal("re-created an existing us-east-1 bucket")
		}
	})
	t.Run("legacy EU location", func(t *testing.T) {
		s := newTestStorage(t)
		s.s3.legacyEU = true
		if _, err := s.EnsureFleetStorage(ctx, testFleet, "eu-west-1"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("aws defaults need no writes", func(t *testing.T) {
		s := newTestStorage(t)
		bucket, _ := testNames(t, testFleet)
		s.s3.buckets[bucket] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet),
			enc: &s3types.ServerSideEncryptionConfiguration{Rules: []s3types.ServerSideEncryptionRule{{
				ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{SSEAlgorithm: s3types.ServerSideEncryptionAes256}, BucketKeyEnabled: aws.Bool(false)}}},
			pab: &s3types.PublicAccessBlockConfiguration{BlockPublicAcls: aws.Bool(true), IgnorePublicAcls: aws.Bool(true), BlockPublicPolicy: aws.Bool(true), RestrictPublicBuckets: aws.Bool(true)}}
		if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err != nil {
			t.Fatal(err)
		}
		if s.s3.count("PutBucketEncryption") != 0 || s.s3.count("PutPublicAccessBlock") != 0 {
			t.Fatal("rewrote settings already in place")
		}
	})
	t.Run("repairs settings on an owned bucket", func(t *testing.T) {
		s := newTestStorage(t)
		bucket, _ := testNames(t, testFleet)
		s.s3.buckets[bucket] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet), versioning: s3types.BucketVersioningStatusSuspended,
			enc: &s3types.ServerSideEncryptionConfiguration{Rules: []s3types.ServerSideEncryptionRule{{
				ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{SSEAlgorithm: s3types.ServerSideEncryptionAwsKms, KMSMasterKeyID: aws.String("k")}}}},
			pab: &s3types.PublicAccessBlockConfiguration{BlockPublicAcls: aws.Bool(true)}}
		if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err != nil {
			t.Fatal(err)
		}
		wantPrepared(t, s.s3.bucket(bucket), testRegion)
	})
	// Every refusal below happens before any bucket write or IAM call.
	refusals := map[string]struct {
		region string
		seed   func(w *fakeS3World, bucket string)
	}{
		"other region": {otherRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet)}
		}},
		"foreign owner": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: foreignAcct, tags: ownTags(testFleet)}
		}},
		"foreign owner in us-east-1": {"us-east-1", func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: "us-east-1", owner: foreignAcct, tags: ownTags(testFleet)}
		}},
		"untagged in us-east-1": {"us-east-1", func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: "us-east-1", owner: testAccount}
		}},
		"other fleet tag in us-east-1": {"us-east-1", func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: "us-east-1", owner: testAccount, tags: ownTags("shop-2")}
		}},
		"untagged in another region": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount}
		}},
		"other deployment tag": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: []s3types.Tag{
				{Key: aws.String("carlos:deployment"), Value: aws.String("staging")}, {Key: aws.String("carlos:fleet"), Value: aws.String(testFleet)}}}
		}},
		"other fleet tag": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags("shop-2")}
		}},
		"extra tag": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: append(ownTags(testFleet), s3types.Tag{Key: aws.String("team"), Value: aws.String("x")})}
		}},
		"duplicate tag": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: append(ownTags(testFleet), ownTags(testFleet)[1])}
		}},
		"one tag missing": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet)[:1]}
		}},
		"foreign lifecycle rule": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet), rules: []s3types.LifecycleRule{
				{ID: aws.String("expire-all"), Status: s3types.ExpirationStatusEnabled, Filter: &s3types.LifecycleRuleFilter{}, Expiration: &s3types.LifecycleExpiration{Days: aws.Int32(1)}}}}
		}},
		"our rule with other days": {testRegion, func(w *fakeS3World, b string) {
			r := fleetLifecycleRule()
			r.NoncurrentVersionExpiration = &s3types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(30)}
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet), rules: []s3types.LifecycleRule{r}}
		}},
		"our rule scoped by the legacy top-level prefix": {testRegion, func(w *fakeS3World, b string) {
			r := fleetLifecycleRule()
			//lint:ignore SA1019 S3 can still return this field, and the rule that sets it is not ours
			r.Prefix = aws.String("logs/")
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet), rules: []s3types.LifecycleRule{r}}
		}},
		"our rule plus another": {testRegion, func(w *fakeS3World, b string) {
			w.buckets[b] = &fakeBucket{region: testRegion, owner: testAccount, tags: ownTags(testFleet), rules: []s3types.LifecycleRule{fleetLifecycleRule(),
				{ID: aws.String("x"), Status: s3types.ExpirationStatusDisabled, Filter: &s3types.LifecycleRuleFilter{}}}}
		}},
	}
	for name, tc := range refusals {
		t.Run(name, func(t *testing.T) {
			s := newTestStorage(t)
			bucket, _ := testNames(t, testFleet)
			tc.seed(s.s3, bucket)
			before := *s.s3.buckets[bucket]
			got, err := s.EnsureFleetStorage(ctx, testFleet, tc.region)
			if err == nil || got != (fleetstore.FleetStorage{}) {
				t.Fatalf("accepted: %+v", got)
			}
			drifted(t, err)
			lifecycleCase := strings.Contains(name, "lifecycle") || strings.Contains(name, "rule")
			if lifecycleCase && s.s3.count("PutBucketLifecycleConfiguration") != 0 {
				t.Fatal("replaced lifecycle rules it did not write")
			}
			if !lifecycleCase {
				after := s.s3.buckets[bucket]
				if s.s3.puts() != 0 || after.versioning != before.versioning || after.enc != before.enc || after.pab != before.pab {
					t.Fatal("configured a bucket it does not own")
				}
			}
			if s.iam.total() != 0 {
				t.Fatal("touched IAM before the bucket was proven")
			}
			if s.s3.count("CreateBucket") != 0 || s.s3.buckets[bucket].aclResets != 0 {
				t.Fatal("sent CreateBucket for an existing bucket")
			}
		})
	}
	t.Run("absent, then taken by another account", func(t *testing.T) {
		s := newTestStorage(t)
		s.s3.before = func(op string, _ int) error {
			if op == "CreateBucket" {
				return apiErr("BucketAlreadyExists")
			}
			return nil
		}
		_, err := s.EnsureFleetStorage(ctx, testFleet, testRegion)
		drifted(t, err)
		if s.s3.count("CreateBucket") != 1 || s.s3.puts() != 0 || s.iam.total() != 0 {
			t.Fatal("went on after losing the name")
		}
	})
	t.Run("ambiguous location read creates nothing", func(t *testing.T) {
		s := newTestStorage(t)
		bucket, _ := testNames(t, testFleet)
		s.s3.buckets[bucket] = &fakeBucket{region: "us-east-1", owner: testAccount}
		s.s3.before = func(op string, _ int) error {
			if op == "GetBucketLocation" {
				return apiErr("InternalError")
			}
			return nil
		}
		_, err := s.EnsureFleetStorage(ctx, testFleet, "us-east-1")
		ambiguous(t, err)
		if s.s3.count("CreateBucket") != 0 || s.s3.buckets[bucket].aclResets != 0 {
			t.Fatal("an unproven read led to CreateBucket")
		}
	})
	t.Run("region not configured", func(t *testing.T) {
		s := newTestStorage(t)
		if _, err := s.EnsureFleetStorage(ctx, testFleet, "ap-south-1"); err == nil || s.s3.count("CreateBucket") != 0 {
			t.Fatal("used an unconfigured region")
		}
	})
}

// fleetPrepOps is every call preparation makes, in order.
var fleetPrepOps = []string{
	"CreateBucket", "GetBucketLocation", "GetBucketTagging",
	"GetBucketVersioning", "PutBucketVersioning", "GetBucketEncryption", "PutBucketEncryption",
	"GetPublicAccessBlock", "PutPublicAccessBlock", "GetBucketLifecycleConfiguration", "PutBucketLifecycleConfiguration",
	"CreateUser", "GetUser", "ListAttachedUserPolicies", "ListGroupsForUser", "ListUserPolicies", "PutUserPolicy", "GetUserPolicy",
}

func TestAWSFleetBucketPartialFailure(t *testing.T) {
	ctx := context.Background()
	for _, op := range fleetPrepOps {
		for _, mode := range []string{"before", "after"} {
			t.Run(op+"/"+mode, func(t *testing.T) {
				s := newTestStorage(t)
				bucket, _ := testNames(t, testFleet)
				// before fails the first call; after loses the answer of the
				// first call that took effect (for a Get on a fresh bucket,
				// its readback).
				fired := false
				fail := func(o string, n int) error {
					if o == op && !fired {
						fired = true
						return apiErr("ServiceUnavailable")
					}
					return nil
				}
				if mode == "before" {
					s.s3.before, s.iam.before = fail, fail
				} else {
					s.s3.after, s.iam.after = fail, fail
				}
				got, err := s.EnsureFleetStorage(ctx, testFleet, testRegion)
				if !fired {
					t.Fatalf("%s never failed", op)
				}
				if err == nil || got != (fleetstore.FleetStorage{}) {
					t.Fatalf("a failed %s returned prepared storage %+v", op, got)
				}
				noLeak(t, err.Error())
				s.s3.before, s.s3.after, s.iam.before, s.iam.after = nil, nil, nil, nil
				got, err = s.EnsureFleetStorage(ctx, testFleet, testRegion)
				if err != nil || got.Bucket != bucket {
					t.Fatalf("retry after %s: %+v %v", op, got, err)
				}
				wantPrepared(t, s.s3.bucket(bucket), testRegion)
				if s.iam.count("CreateAccessKey") != 0 {
					t.Fatal("preparation minted a key")
				}
			})
		}
	}
	for _, op := range []string{"PutBucketVersioning", "PutBucketEncryption", "PutPublicAccessBlock", "PutBucketLifecycleConfiguration"} {
		t.Run(op+"/unread", func(t *testing.T) {
			s := newTestStorage(t)
			s.s3.dropPuts[op] = true
			if got, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err == nil || got != (fleetstore.FleetStorage{}) {
				t.Fatalf("a setting that did not read back was accepted: %+v", got)
			}
			if s.iam.total() != 0 {
				t.Fatal("went on to IAM after a failed readback")
			}
			delete(s.s3.dropPuts, op)
			if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("policy unread", func(t *testing.T) {
		s := newTestStorage(t)
		s.iam.dropPolicyPut = true
		if got, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err == nil || got != (fleetstore.FleetStorage{}) {
			t.Fatalf("a policy that did not read back was accepted: %+v", got)
		}
	})
	t.Run("untagged existing bucket", func(t *testing.T) {
		s := newTestStorage(t)
		bucket, _ := testNames(t, testFleet)
		s.s3.buckets[bucket] = &fakeBucket{region: testRegion, owner: testAccount}
		for range 2 {
			_, err := s.EnsureFleetStorage(ctx, testFleet, testRegion)
			drifted(t, err)
		}
		if s.s3.puts() != 0 || s.iam.total() != 0 || s.s3.buckets[bucket].tags != nil || s.s3.count("CreateBucket") != 0 {
			t.Fatal("adopted, re-created or relabelled an untagged bucket")
		}
	})
	t.Run("lost create reply", func(t *testing.T) {
		s := newTestStorage(t)
		s.s3.after = func(op string, n int) error {
			if op == "CreateBucket" {
				return apiErr("RequestTimeout")
			}
			return nil
		}
		if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err == nil {
			t.Fatal("accepted a lost reply")
		}
		s.s3.after = nil
		if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err != nil {
			t.Fatalf("did not recover the bucket through its tags: %v", err)
		}
		if s.s3.count("CreateBucket") != 1 {
			t.Fatalf("CreateBucket sent %d times", s.s3.count("CreateBucket"))
		}
	})
	t.Run("lost create reply without tags is not adopted", func(t *testing.T) {
		s := newTestStorage(t)
		s.s3.dropTags = true
		s.s3.after = func(op string, n int) error {
			if op == "CreateBucket" {
				return apiErr("RequestTimeout")
			}
			return nil
		}
		if _, err := s.EnsureFleetStorage(ctx, testFleet, "us-east-1"); err == nil {
			t.Fatal("accepted a lost reply")
		}
		s.s3.after = nil
		_, err := s.EnsureFleetStorage(ctx, testFleet, "us-east-1")
		drifted(t, err)
		bucket, _ := testNames(t, testFleet)
		if s.s3.count("CreateBucket") != 1 || s.s3.puts() != 0 || s.s3.bucket(bucket).aclResets != 0 {
			t.Fatal("adopted or re-created a bucket without its tags")
		}
	})
}
