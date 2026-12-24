package awsmanaged

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/registry"
)

// errDrift marks an existing AWS resource that is not provably this
// deployment's for this fleet: a foreign or untagged bucket, another region,
// an IAM user with the wrong path, boundary or extra authority. It is always
// returned before any write to that resource.
var errDrift = errors.New("existing resource does not match this fleet")

func drift(what string) error { return fmt.Errorf("awsmanaged: %s: %w", what, errDrift) }

const (
	// appStoreUserPath is the object-storage default user path
	// (infra/modules/region-host store_user_path). Fleet users never share it.
	appStoreUserPath = "/carlos-store/"
	// lifecycleRuleID is the one lifecycle rule a fleet bucket carries.
	lifecycleRuleID = "carlos-fleet-retention"
	retentionDays   = 7
	maxListPages    = 100
	suffixLen       = 24
)

var (
	// A fleet bucket name is at most 48 characters, so the fleet-data policy
	// (which names the bucket 13 times) stays inside IAM's inline limit.
	bucketPrefixRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,23}$`)
	userPathRE     = regexp.MustCompile(`^/(?:[A-Za-z0-9+=,.@_-]+/)+$`)
	boundaryRE     = regexp.MustCompile(`^arn:aws:iam::([0-9]{12}):policy/(?:[A-Za-z0-9+=,.@_-]+/)*[A-Za-z0-9+=,.@_-]{1,128}$`)
)

// StorageConfig names the deployment whose fleet buckets and users this
// adapter owns, the account they live in, the bucket-name prefix and IAM
// user path reserved for them, the permissions boundary every fleet user is
// made under, and the regions buckets may be created in.
type StorageConfig struct {
	Deployment, AccountID, IAMRegion, BucketPrefix, UserPath, BoundaryARN string
	Regions                                                               []string
}

// Storage is fleetstore.Provisioner on S3 and IAM. A fleet's bucket and
// user are named from the deployment and fleet alone, so a retry or a
// restarted console finds the same ones, and every existing resource is
// verified as this deployment's before anything is written to it.
//
// Its per-fleet lock serializes one process's calls. Two consoles serving
// one deployment from different databases are unsupported; this is not a
// distributed lock.
type Storage struct {
	cfg     StorageConfig
	buckets map[string]s3API
	users   iamAPI

	mu    sync.Mutex
	locks map[string]chan struct{}
}

var _ fleetstore.Provisioner = (*Storage)(nil)

// NewStorage loads one S3 client per configured region and one IAM client
// through rootaws.
func NewStorage(ctx context.Context, cfg StorageConfig) (*Storage, error) {
	return loadStorage(ctx, cfg)
}

func loadStorage(ctx context.Context, cfg StorageConfig, opts ...func(*awsconfig.LoadOptions) error) (*Storage, error) {
	if err := validateStorageConfig(cfg); err != nil {
		return nil, err
	}
	buckets := make(map[string]s3API, len(cfg.Regions))
	for _, region := range cfg.Regions {
		api, err := loadS3(ctx, region, opts...)
		if err != nil {
			return nil, err
		}
		buckets[region] = api
	}
	users, err := loadIAM(ctx, cfg.IAMRegion, opts...)
	if err != nil {
		return nil, err
	}
	return newStorage(cfg, buckets, users)
}

// newStorage copies cfg and keeps exactly one S3 client per configured
// region and the IAM client.
func newStorage(cfg StorageConfig, buckets map[string]s3API, users iamAPI) (*Storage, error) {
	if err := validateStorageConfig(cfg); err != nil {
		return nil, err
	}
	if users == nil {
		return nil, errors.New("awsmanaged: no IAM client")
	}
	cfg.Regions = slices.Clone(cfg.Regions)
	s := &Storage{cfg: cfg, buckets: make(map[string]s3API, len(cfg.Regions)), users: users, locks: map[string]chan struct{}{}}
	for _, region := range cfg.Regions {
		api := buckets[region]
		if api == nil {
			return nil, fmt.Errorf("awsmanaged: no S3 client for region %s", region)
		}
		s.buckets[region] = api
	}
	return s, nil
}

// ValidateStorageConfig reports whether cfg is a usable storage (and so
// compute) configuration, exactly as NewStorage judges it, without loading
// any client. The console checks it before constructing either adapter.
func ValidateStorageConfig(cfg StorageConfig) error { return validateStorageConfig(cfg) }

func validateStorageConfig(cfg StorageConfig) error {
	if err := validateConfig(ComputeConfig{Deployment: cfg.Deployment, AccountID: cfg.AccountID, Regions: cfg.Regions}); err != nil {
		return err
	}
	if !regionRE.MatchString(cfg.IAMRegion) {
		return errors.New("awsmanaged: IAM region is not an AWS region name")
	}
	p := cfg.BucketPrefix
	if !bucketPrefixRE.MatchString(p) || strings.HasPrefix(p, "xn--") || strings.HasPrefix(p, "sthree-") || strings.HasPrefix(p, "amzn-s3-demo-") {
		return errors.New("awsmanaged: fleet bucket prefix must be up to 24 lowercase letters, digits or hyphens")
	}
	if len(cfg.UserPath) > 512 || !userPathRE.MatchString(cfg.UserPath) {
		return errors.New("awsmanaged: fleet user path must be an IAM path below the root, such as /carlos-managed-fleet/")
	}
	if strings.HasPrefix(cfg.UserPath, appStoreUserPath) || strings.HasPrefix(appStoreUserPath, cfg.UserPath) {
		return errors.New("awsmanaged: fleet user path overlaps the object storage user path")
	}
	m := boundaryRE.FindStringSubmatch(cfg.BoundaryARN)
	if m == nil || m[1] != cfg.AccountID {
		return errors.New("awsmanaged: permissions boundary must be a policy ARN in this account")
	}
	return nil
}

// fleetResourceNames derives a fleet's bucket and IAM user name from the
// first 24 hex characters of SHA-256(deployment + "/" + fleet). The user is
// those characters alone and the bucket is the prefix followed by the user,
// so a policy can name a user's own bucket through ${aws:username}.
func fleetResourceNames(cfg StorageConfig, fleet string) (bucket, user string, err error) {
	if !registry.ValidTunnelName(fleet) || !tagValueRE.MatchString(fleet) {
		return "", "", errors.New("awsmanaged: fleet name is invalid")
	}
	if !tagValueRE.MatchString(cfg.Deployment) || !bucketPrefixRE.MatchString(cfg.BucketPrefix) {
		return "", "", errors.New("awsmanaged: storage configuration is invalid")
	}
	sum := sha256.Sum256([]byte(cfg.Deployment + "/" + fleet))
	user = hex.EncodeToString(sum[:])[:suffixLen]
	return cfg.BucketPrefix + user, user, nil
}

// lockFleet serializes this process's calls for one fleet.
func (s *Storage) lockFleet(ctx context.Context, fleet string) (func(), error) {
	s.mu.Lock()
	l := s.locks[fleet]
	if l == nil {
		l = make(chan struct{}, 1)
		s.locks[fleet] = l
	}
	s.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func bucketTags(deployment, fleet string) []s3types.Tag {
	return []s3types.Tag{
		{Key: aws.String(tagDeployment), Value: aws.String(deployment)},
		{Key: aws.String(tagFleet), Value: aws.String(fleet)},
	}
}

// EnsureFleetStorage makes or verifies the fleet's bucket in region and its
// bounded IAM user with the fleet-data policy. It succeeds only when every
// bucket setting and the user's policy have been read back as wanted; a
// bucket alone is not prepared storage. It never mints a key.
func (s *Storage) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	bucket, _, err := fleetResourceNames(s.cfg, fleet)
	if err != nil {
		return fleetstore.FleetStorage{}, err
	}
	api := s.buckets[region]
	if api == nil {
		return fleetstore.FleetStorage{}, errors.New("awsmanaged: region is not configured")
	}
	unlock, err := s.lockFleet(ctx, fleet)
	if err != nil {
		return fleetstore.FleetStorage{}, err
	}
	defer unlock()
	if err := s.ensureBucket(ctx, api, bucket, fleet, region); err != nil {
		return fleetstore.FleetStorage{}, err
	}
	if err := s.ensureFleetUser(ctx, fleet); err != nil {
		return fleetstore.FleetStorage{}, err
	}
	return fleetstore.FleetStorage{Bucket: bucket, Region: region}, nil
}

// ensureBucket proves the bucket is this account's, in region, carrying
// exactly this deployment's and fleet's tags, before anything can change it.
// CreateBucket is sent only after S3 has answered NoSuchBucket, and only
// once: in us-east-1 a create of a bucket the account already owns succeeds
// and resets its ACLs, so it is never a way to find out whether a bucket
// exists. A lost creation reply is recovered by the next attempt's identity
// reads, through the tags the create carried. An untagged or foreign bucket
// is never relabelled or adopted.
func (s *Storage) ensureBucket(ctx context.Context, api s3API, bucket, fleet, region string) error {
	err := s.checkBucketIdentity(ctx, api, bucket, fleet, region)
	if errors.Is(err, errBucketAbsent) {
		err = s.createBucket(ctx, api, bucket, fleet, region)
		if err == nil {
			err = s.checkBucketIdentity(ctx, api, bucket, fleet, region)
		}
		if errors.Is(err, errBucketAbsent) {
			// Just created and not yet visible: the next pass reads again.
			return uncertain(ctx, "new bucket not yet visible")
		}
	}
	if err != nil {
		return err
	}
	for _, step := range []func(context.Context, s3API, string) error{s.ensureVersioning, s.ensureEncryption, s.ensurePublicBlock, s.ensureLifecycle} {
		if err := step(ctx, api, bucket); err != nil {
			return err
		}
	}
	return nil
}

// errBucketAbsent is S3's NoSuchBucket for the bucket's location: the only
// answer that lets preparation create it.
var errBucketAbsent = errors.New("bucket does not exist")

// createBucket sends one CreateBucket carrying the identity tags (kept in
// us-east-1, where the location is omitted). The SDK does not retry it.
func (s *Storage) createBucket(ctx context.Context, api s3API, bucket, fleet, region string) error {
	conf := &s3types.CreateBucketConfiguration{Tags: bucketTags(s.cfg.Deployment, fleet)}
	if region != "us-east-1" {
		conf.LocationConstraint = s3types.BucketLocationConstraint(region)
	}
	_, err := api.CreateBucket(ctx, &awss3.CreateBucketInput{Bucket: aws.String(bucket), CreateBucketConfiguration: conf},
		func(o *awss3.Options) { o.RetryMaxAttempts = 1 })
	switch code := apiCode(err); {
	case err == nil, code == "BucketAlreadyOwnedByYou":
		// Created now, or by a racing pass of ours: the identity reads decide.
		return nil
	case code == "BucketAlreadyExists":
		return drift("bucket name belongs to another account")
	case code == "AccessDenied":
		return drift("bucket creation was refused")
	}
	return uncertain(ctx, "create bucket")
}

func (s *Storage) owner() *string { return aws.String(s.cfg.AccountID) }

// checkBucketIdentity reads the bucket's location and tags with
// ExpectedBucketOwner. Only NoSuchBucket is absence; another account's
// bucket is AccessDenied, and every other failure proves nothing.
func (s *Storage) checkBucketIdentity(ctx context.Context, api s3API, bucket, fleet, region string) error {
	loc, err := api.GetBucketLocation(ctx, &awss3.GetBucketLocationInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
	if err != nil {
		switch apiCode(err) {
		case "NoSuchBucket":
			return errBucketAbsent
		case "AccessDenied":
			return drift("bucket is not this account's")
		}
		return uncertain(ctx, "bucket location")
	}
	if loc == nil {
		return uncertain(ctx, "bucket location answer")
	}
	got := string(loc.LocationConstraint)
	switch got {
	case "":
		got = "us-east-1"
	case "EU":
		got = "eu-west-1"
	}
	if got != region {
		return drift("bucket is in another region")
	}
	tags, err := api.GetBucketTagging(ctx, &awss3.GetBucketTaggingInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
	if err != nil {
		switch apiCode(err) {
		case "NoSuchTagSet":
			return drift("bucket carries no deployment tags")
		case "AccessDenied":
			return drift("bucket is not this account's")
		}
		return uncertain(ctx, "bucket tags")
	}
	if tags == nil {
		return uncertain(ctx, "bucket tags answer")
	}
	want := map[string]string{tagDeployment: s.cfg.Deployment, tagFleet: fleet}
	seen := map[string]bool{}
	for _, t := range tags.TagSet {
		k := aws.ToString(t.Key)
		if seen[k] || want[k] == "" || aws.ToString(t.Value) != want[k] {
			return drift("bucket tags are not this fleet's")
		}
		seen[k] = true
	}
	if len(seen) != len(want) {
		return drift("bucket tags are not this fleet's")
	}
	return nil
}

func (s *Storage) ensureVersioning(ctx context.Context, api s3API, bucket string) error {
	read := func() (bool, error) {
		out, err := api.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
		if err != nil || out == nil {
			return false, uncertain(ctx, "bucket versioning")
		}
		if out.MFADelete != "" && out.MFADelete != s3types.MFADeleteStatusDisabled {
			return false, drift("bucket versioning uses MFA delete")
		}
		switch out.Status {
		case s3types.BucketVersioningStatusEnabled:
			return true, nil
		case "", s3types.BucketVersioningStatusSuspended:
			return false, nil
		}
		return false, uncertain(ctx, "bucket versioning answer")
	}
	ok, err := read()
	if err != nil || ok {
		return err
	}
	if _, err := api.PutBucketVersioning(ctx, &awss3.PutBucketVersioningInput{
		Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner(),
		VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusEnabled},
	}); err != nil {
		return uncertain(ctx, "set bucket versioning")
	}
	return readBack(ctx, "bucket versioning", read)
}

func (s *Storage) ensureEncryption(ctx context.Context, api s3API, bucket string) error {
	read := func() (bool, error) {
		out, err := api.GetBucketEncryption(ctx, &awss3.GetBucketEncryptionInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
		if apiCode(err) == "ServerSideEncryptionConfigurationNotFoundError" {
			return false, nil
		}
		if err != nil || out == nil {
			return false, uncertain(ctx, "bucket encryption")
		}
		c := out.ServerSideEncryptionConfiguration
		if c == nil || len(c.Rules) != 1 {
			return false, nil
		}
		d := c.Rules[0].ApplyServerSideEncryptionByDefault
		return d != nil && d.SSEAlgorithm == s3types.ServerSideEncryptionAes256 && aws.ToString(d.KMSMasterKeyID) == "", nil
	}
	ok, err := read()
	if err != nil || ok {
		return err
	}
	if _, err := api.PutBucketEncryption(ctx, &awss3.PutBucketEncryptionInput{
		Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner(),
		ServerSideEncryptionConfiguration: &s3types.ServerSideEncryptionConfiguration{Rules: []s3types.ServerSideEncryptionRule{{
			ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{SSEAlgorithm: s3types.ServerSideEncryptionAes256},
		}}},
	}); err != nil {
		return uncertain(ctx, "set bucket encryption")
	}
	return readBack(ctx, "bucket encryption", read)
}

func (s *Storage) ensurePublicBlock(ctx context.Context, api s3API, bucket string) error {
	read := func() (bool, error) {
		out, err := api.GetPublicAccessBlock(ctx, &awss3.GetPublicAccessBlockInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
		if apiCode(err) == "NoSuchPublicAccessBlockConfiguration" {
			return false, nil
		}
		if err != nil || out == nil {
			return false, uncertain(ctx, "bucket public access block")
		}
		c := out.PublicAccessBlockConfiguration
		return c != nil && aws.ToBool(c.BlockPublicAcls) && aws.ToBool(c.IgnorePublicAcls) && aws.ToBool(c.BlockPublicPolicy) && aws.ToBool(c.RestrictPublicBuckets), nil
	}
	ok, err := read()
	if err != nil || ok {
		return err
	}
	if _, err := api.PutPublicAccessBlock(ctx, &awss3.PutPublicAccessBlockInput{
		Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner(),
		PublicAccessBlockConfiguration: &s3types.PublicAccessBlockConfiguration{
			BlockPublicAcls: aws.Bool(true), IgnorePublicAcls: aws.Bool(true), BlockPublicPolicy: aws.Bool(true), RestrictPublicBuckets: aws.Bool(true),
		},
	}); err != nil {
		return uncertain(ctx, "set bucket public access block")
	}
	return readBack(ctx, "bucket public access block", read)
}

// fleetLifecycleRule keeps noncurrent versions seven days (the restore
// window) and aborts multipart uploads left seven days. Current objects
// never expire.
func fleetLifecycleRule() s3types.LifecycleRule {
	return s3types.LifecycleRule{
		ID: aws.String(lifecycleRuleID), Status: s3types.ExpirationStatusEnabled,
		Filter:                         &s3types.LifecycleRuleFilter{Prefix: aws.String("")},
		NoncurrentVersionExpiration:    &s3types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(retentionDays)},
		AbortIncompleteMultipartUpload: &s3types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(retentionDays)},
	}
}

// isFleetLifecycleRule reports whether r is exactly fleetLifecycleRule as
// S3 reads it back (an empty filter may come back with or without Prefix).
func isFleetLifecycleRule(r s3types.LifecycleRule) bool {
	f := r.Filter
	//lint:ignore SA1019 S3 can still return a rule scoped by the legacy Prefix, and such a rule does not cover the whole bucket
	return aws.ToString(r.ID) == lifecycleRuleID && r.Status == s3types.ExpirationStatusEnabled && r.Prefix == nil &&
		f != nil && f.And == nil && f.Tag == nil && f.ObjectSizeGreaterThan == nil && f.ObjectSizeLessThan == nil && aws.ToString(f.Prefix) == "" &&
		r.Expiration == nil && len(r.Transitions) == 0 && len(r.NoncurrentVersionTransitions) == 0 &&
		r.NoncurrentVersionExpiration != nil && aws.ToInt32(r.NoncurrentVersionExpiration.NoncurrentDays) == retentionDays &&
		r.NoncurrentVersionExpiration.NewerNoncurrentVersions == nil &&
		r.AbortIncompleteMultipartUpload != nil && aws.ToInt32(r.AbortIncompleteMultipartUpload.DaysAfterInitiation) == retentionDays
}

// ensureLifecycle installs the rule on a bucket with none. Any other rule
// set is refused rather than replaced: a put overwrites every rule.
func (s *Storage) ensureLifecycle(ctx context.Context, api s3API, bucket string) error {
	read := func() (bool, error) {
		out, err := api.GetBucketLifecycleConfiguration(ctx, &awss3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner()})
		if apiCode(err) == "NoSuchLifecycleConfiguration" {
			return false, nil
		}
		if err != nil || out == nil {
			return false, uncertain(ctx, "bucket lifecycle")
		}
		if len(out.Rules) == 1 && isFleetLifecycleRule(out.Rules[0]) {
			return true, nil
		}
		return false, drift("bucket has lifecycle rules this deployment did not write")
	}
	ok, err := read()
	if err != nil || ok {
		return err
	}
	if _, err := api.PutBucketLifecycleConfiguration(ctx, &awss3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(bucket), ExpectedBucketOwner: s.owner(),
		LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: []s3types.LifecycleRule{fleetLifecycleRule()}},
	}); err != nil {
		return uncertain(ctx, "set bucket lifecycle")
	}
	return readBack(ctx, "bucket lifecycle", read)
}

// readBack requires a setting just written to read back as wanted. Not yet
// visible is uncertainty, retried by the next pass.
func readBack(ctx context.Context, what string, read func() (bool, error)) error {
	ok, err := read()
	if err != nil {
		return err
	}
	if !ok {
		return uncertain(ctx, what+" readback")
	}
	return nil
}
