package host

import (
	"context"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/rootaws"
	"github.com/carlosframework/platform/internal/termfence"
)

// haOwnerConfirmer is the box's one termination oracle for Region HA
// takeovers (activator.ExecBackend.OwnerTerminated): it asks EC2, in this
// box's own account and region, whether another box's instance is
// terminated. Its identity is the lease's, read at each call, because the
// box's identity can arrive after the backend is built; until it is
// complete every answer is an error and no client is built. Every box
// gets one; only an HA host's wake ever asks it.
func haOwnerConfirmer() *termfence.Confirmer {
	return &termfence.Confirmer{API: haTakeoverEC2, Self: haCloudSelf}
}

// haCloudSelf is the lease's identity as a cloud identity.
func haCloudSelf() boxid.Cloud {
	s := lease.CurrentSelf()
	return boxid.Cloud{Provider: "aws", Account: s.Account, Region: s.Region, InstanceID: s.IID}
}

// haTakeoverEC2 builds the oracle's EC2 client for region, through root's
// AWS loader. The SDK's own retries are off: the confirmer's ten-second
// negative cache is the only retry, so one call is one request.
func haTakeoverEC2(ctx context.Context, region string) (termfence.EC2, error) {
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(region), awsconfig.WithRetryMaxAttempts(1))
	if err != nil {
		return nil, err
	}
	return describeInstances(ec2.NewFromConfig(cfg).DescribeInstances), nil
}

// describeInstances is termfence.EC2 from one method value. A *ec2.Client
// stored in an interface keeps every EC2 method in the binary (see
// awsinv.factoryFor, discussion #275); a method value keeps one.
type describeInstances func(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)

func (f describeInstances) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	return f(ctx, in, opts...)
}
