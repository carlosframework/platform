// Package awsmanaged holds the AWS adapters behind the provider-neutral
// managed-fleet contracts (internal/compute and internal/fleetstore). It is
// the only managed fleet code that imports the AWS SDK, and it loads
// credentials only through internal/rootaws. The console constructs it only
// when its operator opts in (CARLOS_MANAGED_FLEETS_BACKEND=aws).
package awsmanaged

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/s3meter"
)

// ec2API is every EC2 call the compute adapter makes, and nothing else, so a
// test fake stands in for a live client and a new call is a visible change.
type ec2API interface {
	RunInstances(context.Context, *ec2.RunInstancesInput, ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error)
	DescribeInstances(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	DescribeImages(context.Context, *ec2.DescribeImagesInput, ...func(*ec2.Options)) (*ec2.DescribeImagesOutput, error)
	TerminateInstances(context.Context, *ec2.TerminateInstancesInput, ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error)
	GetConsoleOutput(context.Context, *ec2.GetConsoleOutputInput, ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

// ec2Methods stores method values rather than the *ec2.Client, for the
// reason internal/awsinv/clients.go gives: an SDK client held in an
// interface keeps every one of its methods in the binary.
type ec2Methods struct {
	run       func(context.Context, *ec2.RunInstancesInput, ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error)
	describe  func(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	images    func(context.Context, *ec2.DescribeImagesInput, ...func(*ec2.Options)) (*ec2.DescribeImagesOutput, error)
	terminate func(context.Context, *ec2.TerminateInstancesInput, ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error)
	console   func(context.Context, *ec2.GetConsoleOutputInput, ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error)
}

func (m ec2Methods) RunInstances(ctx context.Context, in *ec2.RunInstancesInput, opts ...func(*ec2.Options)) (*ec2.RunInstancesOutput, error) {
	return m.run(ctx, in, opts...)
}

func (m ec2Methods) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return m.describe(ctx, in, opts...)
}

func (m ec2Methods) DescribeImages(ctx context.Context, in *ec2.DescribeImagesInput, opts ...func(*ec2.Options)) (*ec2.DescribeImagesOutput, error) {
	return m.images(ctx, in, opts...)
}

func (m ec2Methods) TerminateInstances(ctx context.Context, in *ec2.TerminateInstancesInput, opts ...func(*ec2.Options)) (*ec2.TerminateInstancesOutput, error) {
	return m.terminate(ctx, in, opts...)
}

func (m ec2Methods) GetConsoleOutput(ctx context.Context, in *ec2.GetConsoleOutputInput, opts ...func(*ec2.Options)) (*ec2.GetConsoleOutputOutput, error) {
	return m.console(ctx, in, opts...)
}

// loadRegional loads one region's config through rootaws with that region
// set explicitly. A loaded region other than the one asked for refuses, so
// no environment or shared-file default can move the client elsewhere.
func loadRegional(ctx context.Context, region string, opts ...func(*awsconfig.LoadOptions) error) (aws.Config, error) {
	opts = append(append([]func(*awsconfig.LoadOptions) error(nil), opts...), awsconfig.WithRegion(region))
	cfg, err := rootaws.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, fmt.Errorf("awsmanaged: load AWS config for %s: %w", region, err)
	}
	if cfg.Region != region {
		return aws.Config{}, fmt.Errorf("awsmanaged: AWS config for %s resolved another region", region)
	}
	return cfg, nil
}

// loadEC2 builds one region's EC2 client.
func loadEC2(ctx context.Context, region string, opts ...func(*awsconfig.LoadOptions) error) (ec2API, error) {
	cfg, err := loadRegional(ctx, region, opts...)
	if err != nil {
		return nil, err
	}
	c := ec2.NewFromConfig(cfg)
	return ec2Methods{run: c.RunInstances, describe: c.DescribeInstances, images: c.DescribeImages, terminate: c.TerminateInstances, console: c.GetConsoleOutput}, nil
}

// s3API is every S3 call the fleet storage adapter makes. Only bucket
// preparation uses it; credentials and enrolment never touch S3. There is
// no delete, no bucket policy and no object call.
type s3API interface {
	CreateBucket(context.Context, *awss3.CreateBucketInput, ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error)
	GetBucketLocation(context.Context, *awss3.GetBucketLocationInput, ...func(*awss3.Options)) (*awss3.GetBucketLocationOutput, error)
	GetBucketTagging(context.Context, *awss3.GetBucketTaggingInput, ...func(*awss3.Options)) (*awss3.GetBucketTaggingOutput, error)
	GetBucketVersioning(context.Context, *awss3.GetBucketVersioningInput, ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error)
	PutBucketVersioning(context.Context, *awss3.PutBucketVersioningInput, ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error)
	GetBucketEncryption(context.Context, *awss3.GetBucketEncryptionInput, ...func(*awss3.Options)) (*awss3.GetBucketEncryptionOutput, error)
	PutBucketEncryption(context.Context, *awss3.PutBucketEncryptionInput, ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error)
	GetPublicAccessBlock(context.Context, *awss3.GetPublicAccessBlockInput, ...func(*awss3.Options)) (*awss3.GetPublicAccessBlockOutput, error)
	PutPublicAccessBlock(context.Context, *awss3.PutPublicAccessBlockInput, ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error)
	GetBucketLifecycleConfiguration(context.Context, *awss3.GetBucketLifecycleConfigurationInput, ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error)
	PutBucketLifecycleConfiguration(context.Context, *awss3.PutBucketLifecycleConfigurationInput, ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error)
}

// iamAPI is every IAM call the fleet storage adapter makes. Nothing here
// changes or removes a permissions boundary, attaches a managed policy,
// deletes a user or reads back a secret: CreateAccessKey is the only call
// whose answer carries one.
type iamAPI interface {
	CreateUser(context.Context, *iam.CreateUserInput, ...func(*iam.Options)) (*iam.CreateUserOutput, error)
	GetUser(context.Context, *iam.GetUserInput, ...func(*iam.Options)) (*iam.GetUserOutput, error)
	PutUserPolicy(context.Context, *iam.PutUserPolicyInput, ...func(*iam.Options)) (*iam.PutUserPolicyOutput, error)
	GetUserPolicy(context.Context, *iam.GetUserPolicyInput, ...func(*iam.Options)) (*iam.GetUserPolicyOutput, error)
	ListUserPolicies(context.Context, *iam.ListUserPoliciesInput, ...func(*iam.Options)) (*iam.ListUserPoliciesOutput, error)
	ListAttachedUserPolicies(context.Context, *iam.ListAttachedUserPoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedUserPoliciesOutput, error)
	ListGroupsForUser(context.Context, *iam.ListGroupsForUserInput, ...func(*iam.Options)) (*iam.ListGroupsForUserOutput, error)
	ListAccessKeys(context.Context, *iam.ListAccessKeysInput, ...func(*iam.Options)) (*iam.ListAccessKeysOutput, error)
	DeleteAccessKey(context.Context, *iam.DeleteAccessKeyInput, ...func(*iam.Options)) (*iam.DeleteAccessKeyOutput, error)
	CreateAccessKey(context.Context, *iam.CreateAccessKeyInput, ...func(*iam.Options)) (*iam.CreateAccessKeyOutput, error)
}

// s3Methods and iamMethods hold method values, as ec2Methods does.
type s3Methods struct {
	create         func(context.Context, *awss3.CreateBucketInput, ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error)
	location       func(context.Context, *awss3.GetBucketLocationInput, ...func(*awss3.Options)) (*awss3.GetBucketLocationOutput, error)
	tagging        func(context.Context, *awss3.GetBucketTaggingInput, ...func(*awss3.Options)) (*awss3.GetBucketTaggingOutput, error)
	versioning     func(context.Context, *awss3.GetBucketVersioningInput, ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error)
	putVersioning  func(context.Context, *awss3.PutBucketVersioningInput, ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error)
	encryption     func(context.Context, *awss3.GetBucketEncryptionInput, ...func(*awss3.Options)) (*awss3.GetBucketEncryptionOutput, error)
	putEncryption  func(context.Context, *awss3.PutBucketEncryptionInput, ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error)
	publicBlock    func(context.Context, *awss3.GetPublicAccessBlockInput, ...func(*awss3.Options)) (*awss3.GetPublicAccessBlockOutput, error)
	putPublicBlock func(context.Context, *awss3.PutPublicAccessBlockInput, ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error)
	lifecycle      func(context.Context, *awss3.GetBucketLifecycleConfigurationInput, ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error)
	putLifecycle   func(context.Context, *awss3.PutBucketLifecycleConfigurationInput, ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error)
}

func (m s3Methods) CreateBucket(ctx context.Context, in *awss3.CreateBucketInput, opts ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error) {
	return m.create(ctx, in, opts...)
}

func (m s3Methods) GetBucketLocation(ctx context.Context, in *awss3.GetBucketLocationInput, opts ...func(*awss3.Options)) (*awss3.GetBucketLocationOutput, error) {
	return m.location(ctx, in, opts...)
}

func (m s3Methods) GetBucketTagging(ctx context.Context, in *awss3.GetBucketTaggingInput, opts ...func(*awss3.Options)) (*awss3.GetBucketTaggingOutput, error) {
	return m.tagging(ctx, in, opts...)
}

func (m s3Methods) GetBucketVersioning(ctx context.Context, in *awss3.GetBucketVersioningInput, opts ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error) {
	return m.versioning(ctx, in, opts...)
}

func (m s3Methods) PutBucketVersioning(ctx context.Context, in *awss3.PutBucketVersioningInput, opts ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error) {
	return m.putVersioning(ctx, in, opts...)
}

func (m s3Methods) GetBucketEncryption(ctx context.Context, in *awss3.GetBucketEncryptionInput, opts ...func(*awss3.Options)) (*awss3.GetBucketEncryptionOutput, error) {
	return m.encryption(ctx, in, opts...)
}

func (m s3Methods) PutBucketEncryption(ctx context.Context, in *awss3.PutBucketEncryptionInput, opts ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error) {
	return m.putEncryption(ctx, in, opts...)
}

func (m s3Methods) GetPublicAccessBlock(ctx context.Context, in *awss3.GetPublicAccessBlockInput, opts ...func(*awss3.Options)) (*awss3.GetPublicAccessBlockOutput, error) {
	return m.publicBlock(ctx, in, opts...)
}

func (m s3Methods) PutPublicAccessBlock(ctx context.Context, in *awss3.PutPublicAccessBlockInput, opts ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error) {
	return m.putPublicBlock(ctx, in, opts...)
}

func (m s3Methods) GetBucketLifecycleConfiguration(ctx context.Context, in *awss3.GetBucketLifecycleConfigurationInput, opts ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error) {
	return m.lifecycle(ctx, in, opts...)
}

func (m s3Methods) PutBucketLifecycleConfiguration(ctx context.Context, in *awss3.PutBucketLifecycleConfigurationInput, opts ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error) {
	return m.putLifecycle(ctx, in, opts...)
}

type iamMethods struct {
	createUser   func(context.Context, *iam.CreateUserInput, ...func(*iam.Options)) (*iam.CreateUserOutput, error)
	getUser      func(context.Context, *iam.GetUserInput, ...func(*iam.Options)) (*iam.GetUserOutput, error)
	putPolicy    func(context.Context, *iam.PutUserPolicyInput, ...func(*iam.Options)) (*iam.PutUserPolicyOutput, error)
	getPolicy    func(context.Context, *iam.GetUserPolicyInput, ...func(*iam.Options)) (*iam.GetUserPolicyOutput, error)
	listPolicies func(context.Context, *iam.ListUserPoliciesInput, ...func(*iam.Options)) (*iam.ListUserPoliciesOutput, error)
	listAttached func(context.Context, *iam.ListAttachedUserPoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedUserPoliciesOutput, error)
	listGroups   func(context.Context, *iam.ListGroupsForUserInput, ...func(*iam.Options)) (*iam.ListGroupsForUserOutput, error)
	listKeys     func(context.Context, *iam.ListAccessKeysInput, ...func(*iam.Options)) (*iam.ListAccessKeysOutput, error)
	deleteKey    func(context.Context, *iam.DeleteAccessKeyInput, ...func(*iam.Options)) (*iam.DeleteAccessKeyOutput, error)
	createKey    func(context.Context, *iam.CreateAccessKeyInput, ...func(*iam.Options)) (*iam.CreateAccessKeyOutput, error)
}

func (m iamMethods) CreateUser(ctx context.Context, in *iam.CreateUserInput, opts ...func(*iam.Options)) (*iam.CreateUserOutput, error) {
	return m.createUser(ctx, in, opts...)
}

func (m iamMethods) GetUser(ctx context.Context, in *iam.GetUserInput, opts ...func(*iam.Options)) (*iam.GetUserOutput, error) {
	return m.getUser(ctx, in, opts...)
}

func (m iamMethods) PutUserPolicy(ctx context.Context, in *iam.PutUserPolicyInput, opts ...func(*iam.Options)) (*iam.PutUserPolicyOutput, error) {
	return m.putPolicy(ctx, in, opts...)
}

func (m iamMethods) GetUserPolicy(ctx context.Context, in *iam.GetUserPolicyInput, opts ...func(*iam.Options)) (*iam.GetUserPolicyOutput, error) {
	return m.getPolicy(ctx, in, opts...)
}

func (m iamMethods) ListUserPolicies(ctx context.Context, in *iam.ListUserPoliciesInput, opts ...func(*iam.Options)) (*iam.ListUserPoliciesOutput, error) {
	return m.listPolicies(ctx, in, opts...)
}

func (m iamMethods) ListAttachedUserPolicies(ctx context.Context, in *iam.ListAttachedUserPoliciesInput, opts ...func(*iam.Options)) (*iam.ListAttachedUserPoliciesOutput, error) {
	return m.listAttached(ctx, in, opts...)
}

func (m iamMethods) ListGroupsForUser(ctx context.Context, in *iam.ListGroupsForUserInput, opts ...func(*iam.Options)) (*iam.ListGroupsForUserOutput, error) {
	return m.listGroups(ctx, in, opts...)
}

func (m iamMethods) ListAccessKeys(ctx context.Context, in *iam.ListAccessKeysInput, opts ...func(*iam.Options)) (*iam.ListAccessKeysOutput, error) {
	return m.listKeys(ctx, in, opts...)
}

func (m iamMethods) DeleteAccessKey(ctx context.Context, in *iam.DeleteAccessKeyInput, opts ...func(*iam.Options)) (*iam.DeleteAccessKeyOutput, error) {
	return m.deleteKey(ctx, in, opts...)
}

func (m iamMethods) CreateAccessKey(ctx context.Context, in *iam.CreateAccessKeyInput, opts ...func(*iam.Options)) (*iam.CreateAccessKeyOutput, error) {
	return m.createKey(ctx, in, opts...)
}

// loadS3 builds one region's S3 client.
func loadS3(ctx context.Context, region string, opts ...func(*awsconfig.LoadOptions) error) (s3API, error) {
	cfg, err := loadRegional(ctx, region, opts...)
	if err != nil {
		return nil, err
	}
	c := awss3.NewFromConfig(cfg, s3meter.Option())
	return s3Methods{
		create: c.CreateBucket, location: c.GetBucketLocation, tagging: c.GetBucketTagging,
		versioning: c.GetBucketVersioning, putVersioning: c.PutBucketVersioning,
		encryption: c.GetBucketEncryption, putEncryption: c.PutBucketEncryption,
		publicBlock: c.GetPublicAccessBlock, putPublicBlock: c.PutPublicAccessBlock,
		lifecycle: c.GetBucketLifecycleConfiguration, putLifecycle: c.PutBucketLifecycleConfiguration,
	}, nil
}

// loadIAM builds the IAM client. IAM is global; region only signs.
func loadIAM(ctx context.Context, region string, opts ...func(*awsconfig.LoadOptions) error) (iamAPI, error) {
	cfg, err := loadRegional(ctx, region, opts...)
	if err != nil {
		return nil, err
	}
	c := iam.NewFromConfig(cfg)
	return iamMethods{
		createUser: c.CreateUser, getUser: c.GetUser, putPolicy: c.PutUserPolicy, getPolicy: c.GetUserPolicy,
		listPolicies: c.ListUserPolicies, listAttached: c.ListAttachedUserPolicies, listGroups: c.ListGroupsForUser,
		listKeys: c.ListAccessKeys, deleteKey: c.DeleteAccessKey, createKey: c.CreateAccessKey,
	}, nil
}
