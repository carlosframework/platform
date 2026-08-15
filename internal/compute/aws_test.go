package compute

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
)

// ---- constructor --------------------------------------------------------

// TestNewAWS is construction-only: it must succeed offline (the default
// credential chain loads without ever making a call), and the returned value
// must satisfy Provisioner.
func TestNewAWS(t *testing.T) {
	p, err := NewAWS(context.Background())
	if err != nil {
		t.Fatalf("NewAWS: %v", err)
	}
	if p == nil {
		t.Fatal("NewAWS returned nil Provisioner")
	}
}

// TestEC2ClientForRegion checks the per-region client really carries the
// region it was asked for — the property the whole per-region cache exists to
// deliver, and the one a wrong-region launch would violate silently.
func TestEC2ClientForRegion(t *testing.T) {
	c, err := EC2ClientFor(context.Background(), "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Options().Region; got != "eu-west-1" {
		t.Fatalf("client region = %q, want eu-west-1", got)
	}
}

// TestEC2ForCachesPerRegion checks the cache hands back the same client for a
// repeated region and a different one for a different region.
func TestEC2ForCachesPerRegion(t *testing.T) {
	var built []string
	p := &awsProvisioner{
		region: "eu-west-1",
		ec2s:   map[string]ec2API{},
		newEC2: func(_ context.Context, region string) (ec2API, error) {
			built = append(built, region)
			return &stubEC2{t: t}, nil
		},
	}
	a, err := p.ec2For(context.Background(), "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := p.ec2For(context.Background(), "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("second call for the same region built a second client")
	}
	if _, err := p.ec2For(context.Background(), "us-east-1"); err != nil {
		t.Fatal(err)
	}
	if len(built) != 2 || built[0] != "eu-west-1" || built[1] != "us-east-1" {
		t.Fatalf("clients built for %v, want [eu-west-1 us-east-1]", built)
	}
}

// ---- pure helpers -------------------------------------------------------

// TestBoxFilters pins the identity lookup: both tags plus the state filter
// that keeps a terminated (or shutting-down) instance from counting as
// carrying the tags — the relaunch contract in Provisioner's doc comment
// lives or dies on this filter.
func TestBoxFilters(t *testing.T) {
	got := boxFilters("f1", "web-1")
	if len(got) != 3 {
		t.Fatalf("want 3 filters, got %d: %+v", len(got), got)
	}
	want := []struct {
		name   string
		values []string
	}{
		{"tag:carlos:managed-fleet", []string{"f1"}},
		{"tag:carlos:box-label", []string{"web-1"}},
		{"instance-state-name", []string{"pending", "running", "stopping", "stopped"}},
	}
	for i, w := range want {
		if n := aws.ToString(got[i].Name); n != w.name {
			t.Fatalf("filter %d name = %q, want %q", i, n, w.name)
		}
		if len(got[i].Values) != len(w.values) {
			t.Fatalf("filter %d values = %v, want %v", i, got[i].Values, w.values)
		}
		for j, v := range w.values {
			if got[i].Values[j] != v {
				t.Fatalf("filter %d value %d = %q, want %q", i, j, got[i].Values[j], v)
			}
		}
	}
	for _, v := range got[2].Values {
		if v == "terminated" || v == "shutting-down" {
			t.Fatalf("state filter must exclude %q — a dead instance does not carry the tags", v)
		}
	}
}

// TestBoxTags pins the tag pair stamped on the instance and its volumes; the
// pinfra grant conditions RunInstances on exactly these keys.
func TestBoxTags(t *testing.T) {
	got := boxTags("f1", "web-1")
	if len(got) != 2 {
		t.Fatalf("want 2 tags, got %+v", got)
	}
	if aws.ToString(got[0].Key) != "carlos:managed-fleet" || aws.ToString(got[0].Value) != "f1" {
		t.Fatalf("tag 0 = %+v", got[0])
	}
	if aws.ToString(got[1].Key) != "carlos:box-label" || aws.ToString(got[1].Value) != "web-1" {
		t.Fatalf("tag 1 = %+v", got[1])
	}
}

// TestTrustPolicyJSON is a golden comparison: the exact document the fleet
// role's trust policy carries. EC2 is the only principal that may assume it.
func TestTrustPolicyJSON(t *testing.T) {
	const want = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"Service":"ec2.amazonaws.com"},"Action":"sts:AssumeRole"}]}`
	if got := trustPolicyJSON(); got != want {
		t.Fatalf("trust policy:\n got %s\nwant %s", got, want)
	}
}

// TestFleetPolicyJSON is a golden comparison: object verbs under the bucket,
// list/location on the bucket itself, nothing else and nowhere else. Same
// scope region-remote-host's IAM user carries, minus the long-lived keys.
func TestFleetPolicyJSON(t *testing.T) {
	const want = `{"Version":"2012-10-17","Statement":[` +
		`{"Sid":"OwnFleetDataObjects","Effect":"Allow","Action":["s3:GetObject","s3:PutObject","s3:DeleteObject"],"Resource":"arn:aws:s3:::carlos-fleet-f1/*"},` +
		`{"Sid":"OwnFleetDataList","Effect":"Allow","Action":["s3:ListBucket","s3:GetBucketLocation"],"Resource":"arn:aws:s3:::carlos-fleet-f1"}]}`
	if got := fleetPolicyJSON("arn:aws:s3:::carlos-fleet-f1"); got != want {
		t.Fatalf("fleet policy:\n got %s\nwant %s", got, want)
	}
}

// TestProfileName pins the deterministic role/instance-profile name; the
// pinfra grant scopes to role/carlos-fleet-* and instance-profile/carlos-fleet-*.
func TestProfileName(t *testing.T) {
	if got := profileName("f1"); got != "carlos-fleet-f1" {
		t.Fatalf("profileName = %q", got)
	}
}

// ---- error classification -----------------------------------------------

func TestErrorClassifiers(t *testing.T) {
	apiErr := func(code string) error {
		return &smithy.GenericAPIError{Code: code, Message: "test"}
	}
	cases := []struct {
		name string
		err  error
		fn   func(error) bool
		want bool
	}{
		{"already-exists typed", &iamtypes.EntityAlreadyExistsException{}, isEntityAlreadyExists, true},
		{"already-exists wrapped", fmt.Errorf("outer: %w", &iamtypes.EntityAlreadyExistsException{}), isEntityAlreadyExists, true},
		{"already-exists by code", apiErr("EntityAlreadyExists"), isEntityAlreadyExists, true},
		{"already-exists negative", errors.New("boom"), isEntityAlreadyExists, false},

		{"no-such-entity typed", &iamtypes.NoSuchEntityException{}, isNoSuchEntity, true},
		{"no-such-entity wrapped", fmt.Errorf("outer: %w", &iamtypes.NoSuchEntityException{}), isNoSuchEntity, true},
		{"no-such-entity by code", apiErr("NoSuchEntity"), isNoSuchEntity, true},
		{"no-such-entity negative", apiErr("AccessDenied"), isNoSuchEntity, false},

		{"limit-exceeded typed", &iamtypes.LimitExceededException{}, isLimitExceeded, true},
		{"limit-exceeded by code", apiErr("LimitExceeded"), isLimitExceeded, true},
		{"limit-exceeded negative", errors.New("boom"), isLimitExceeded, false},

		{"instance not found", apiErr("InvalidInstanceID.NotFound"), isInstanceNotFound, true},
		{"instance not found wrapped", fmt.Errorf("outer: %w", apiErr("InvalidInstanceID.NotFound")), isInstanceNotFound, true},
		{"instance not found negative", apiErr("InvalidInstanceID.Malformed"), isInstanceNotFound, false},

		{"incorrect state", apiErr("IncorrectInstanceState"), isIncorrectInstanceState, true},
		{"incorrect state negative", apiErr("UnauthorizedOperation"), isIncorrectInstanceState, false},

		{"nil is never a match", nil, isNoSuchEntity, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.fn(c.err); got != c.want {
				t.Fatalf("got %v, want %v for %v", got, c.want, c.err)
			}
		})
	}
}

// ---- stub clients -------------------------------------------------------
//
// Each stub implements the narrow ec2API/iamAPI seam with per-method hooks.
// An un-set hook fails the test loudly rather than panicking on a nil func —
// a test that calls a method it didn't mean to exercise should say so. No
// stub ever reaches a network: these tests never touch a live AWS account.

type stubEC2 struct {
	t *testing.T

	describeInstances  func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error)
	describeImages     func(*awsec2.DescribeImagesInput) (*awsec2.DescribeImagesOutput, error)
	runInstances       func(*awsec2.RunInstancesInput) (*awsec2.RunInstancesOutput, error)
	terminateInstances func(*awsec2.TerminateInstancesInput) (*awsec2.TerminateInstancesOutput, error)
}

func (s *stubEC2) DescribeInstances(_ context.Context, in *awsec2.DescribeInstancesInput, _ ...func(*awsec2.Options)) (*awsec2.DescribeInstancesOutput, error) {
	if s.describeInstances == nil {
		s.t.Fatal("unexpected DescribeInstances call")
	}
	return s.describeInstances(in)
}

func (s *stubEC2) DescribeImages(_ context.Context, in *awsec2.DescribeImagesInput, _ ...func(*awsec2.Options)) (*awsec2.DescribeImagesOutput, error) {
	if s.describeImages == nil {
		s.t.Fatal("unexpected DescribeImages call")
	}
	return s.describeImages(in)
}

func (s *stubEC2) RunInstances(_ context.Context, in *awsec2.RunInstancesInput, _ ...func(*awsec2.Options)) (*awsec2.RunInstancesOutput, error) {
	if s.runInstances == nil {
		s.t.Fatal("unexpected RunInstances call")
	}
	return s.runInstances(in)
}

func (s *stubEC2) TerminateInstances(_ context.Context, in *awsec2.TerminateInstancesInput, _ ...func(*awsec2.Options)) (*awsec2.TerminateInstancesOutput, error) {
	if s.terminateInstances == nil {
		s.t.Fatal("unexpected TerminateInstances call")
	}
	return s.terminateInstances(in)
}

type stubIAM struct {
	t *testing.T

	createRole                func(*iam.CreateRoleInput) (*iam.CreateRoleOutput, error)
	updateAssumeRolePolicy    func(*iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error)
	putRolePolicy             func(*iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error)
	createInstanceProfile     func(*iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error)
	addRoleToInstanceProfile  func(*iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error)
	getInstanceProfile        func(*iam.GetInstanceProfileInput) (*iam.GetInstanceProfileOutput, error)
	removeRoleFromInstProfile func(*iam.RemoveRoleFromInstanceProfileInput) (*iam.RemoveRoleFromInstanceProfileOutput, error)
	deleteInstanceProfile     func(*iam.DeleteInstanceProfileInput) (*iam.DeleteInstanceProfileOutput, error)
	deleteRolePolicy          func(*iam.DeleteRolePolicyInput) (*iam.DeleteRolePolicyOutput, error)
	deleteRole                func(*iam.DeleteRoleInput) (*iam.DeleteRoleOutput, error)
}

func (s *stubIAM) CreateRole(_ context.Context, in *iam.CreateRoleInput, _ ...func(*iam.Options)) (*iam.CreateRoleOutput, error) {
	if s.createRole == nil {
		s.t.Fatal("unexpected CreateRole call")
	}
	return s.createRole(in)
}

func (s *stubIAM) UpdateAssumeRolePolicy(_ context.Context, in *iam.UpdateAssumeRolePolicyInput, _ ...func(*iam.Options)) (*iam.UpdateAssumeRolePolicyOutput, error) {
	if s.updateAssumeRolePolicy == nil {
		s.t.Fatal("unexpected UpdateAssumeRolePolicy call")
	}
	return s.updateAssumeRolePolicy(in)
}

func (s *stubIAM) PutRolePolicy(_ context.Context, in *iam.PutRolePolicyInput, _ ...func(*iam.Options)) (*iam.PutRolePolicyOutput, error) {
	if s.putRolePolicy == nil {
		s.t.Fatal("unexpected PutRolePolicy call")
	}
	return s.putRolePolicy(in)
}

func (s *stubIAM) CreateInstanceProfile(_ context.Context, in *iam.CreateInstanceProfileInput, _ ...func(*iam.Options)) (*iam.CreateInstanceProfileOutput, error) {
	if s.createInstanceProfile == nil {
		s.t.Fatal("unexpected CreateInstanceProfile call")
	}
	return s.createInstanceProfile(in)
}

func (s *stubIAM) AddRoleToInstanceProfile(_ context.Context, in *iam.AddRoleToInstanceProfileInput, _ ...func(*iam.Options)) (*iam.AddRoleToInstanceProfileOutput, error) {
	if s.addRoleToInstanceProfile == nil {
		s.t.Fatal("unexpected AddRoleToInstanceProfile call")
	}
	return s.addRoleToInstanceProfile(in)
}

func (s *stubIAM) GetInstanceProfile(_ context.Context, in *iam.GetInstanceProfileInput, _ ...func(*iam.Options)) (*iam.GetInstanceProfileOutput, error) {
	if s.getInstanceProfile == nil {
		s.t.Fatal("unexpected GetInstanceProfile call")
	}
	return s.getInstanceProfile(in)
}

func (s *stubIAM) RemoveRoleFromInstanceProfile(_ context.Context, in *iam.RemoveRoleFromInstanceProfileInput, _ ...func(*iam.Options)) (*iam.RemoveRoleFromInstanceProfileOutput, error) {
	if s.removeRoleFromInstProfile == nil {
		s.t.Fatal("unexpected RemoveRoleFromInstanceProfile call")
	}
	return s.removeRoleFromInstProfile(in)
}

func (s *stubIAM) DeleteInstanceProfile(_ context.Context, in *iam.DeleteInstanceProfileInput, _ ...func(*iam.Options)) (*iam.DeleteInstanceProfileOutput, error) {
	if s.deleteInstanceProfile == nil {
		s.t.Fatal("unexpected DeleteInstanceProfile call")
	}
	return s.deleteInstanceProfile(in)
}

func (s *stubIAM) DeleteRolePolicy(_ context.Context, in *iam.DeleteRolePolicyInput, _ ...func(*iam.Options)) (*iam.DeleteRolePolicyOutput, error) {
	if s.deleteRolePolicy == nil {
		s.t.Fatal("unexpected DeleteRolePolicy call")
	}
	return s.deleteRolePolicy(in)
}

func (s *stubIAM) DeleteRole(_ context.Context, in *iam.DeleteRoleInput, _ ...func(*iam.Options)) (*iam.DeleteRoleOutput, error) {
	if s.deleteRole == nil {
		s.t.Fatal("unexpected DeleteRole call")
	}
	return s.deleteRole(in)
}

// testProvisioner wires the stubs behind the same struct NewAWS builds, with
// every region resolving to the one EC2 stub.
func testProvisioner(e *stubEC2, i *stubIAM) *awsProvisioner {
	return &awsProvisioner{
		region: "eu-west-1",
		iam:    i,
		ec2s:   map[string]ec2API{},
		newEC2: func(context.Context, string) (ec2API, error) {
			return e, nil
		},
	}
}

// taggedInstance is a running instance carrying the fleet tag — what
// TerminateBox's identity pre-flight expects to find.
func taggedInstance(id, fleet string) *awsec2.DescribeInstancesOutput {
	return &awsec2.DescribeInstancesOutput{
		Reservations: []ec2types.Reservation{{
			Instances: []ec2types.Instance{{
				InstanceId: aws.String(id),
				State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
				Tags: []ec2types.Tag{
					{Key: aws.String(tagFleet), Value: aws.String(fleet)},
					{Key: aws.String(tagLabel), Value: aws.String("web-1")},
				},
			}},
		}},
	}
}

func liveInstance(id string) *awsec2.DescribeInstancesOutput {
	return &awsec2.DescribeInstancesOutput{
		Reservations: []ec2types.Reservation{{
			Instances: []ec2types.Instance{{
				InstanceId: aws.String(id),
				State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
			}},
		}},
	}
}

// ---- EnsureBox ----------------------------------------------------------

// TestEnsureBoxReturnsExisting: a live instance carrying the tag pair is the
// answer, and nothing is launched.
func TestEnsureBoxReturnsExisting(t *testing.T) {
	var filters []ec2types.Filter
	e := &stubEC2{t: t, describeInstances: func(in *awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
		filters = in.Filters
		return liveInstance("i-0abc"), nil
	}}
	p := testProvisioner(e, &stubIAM{t: t})
	id, err := p.EnsureBox(context.Background(), BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "eu-west-1",
		InstanceType: "t4g.small", AMI: "ami-1", RootGB: 30, Profile: "carlos-fleet-f1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "i-0abc" {
		t.Fatalf("id = %q, want i-0abc", id)
	}
	if len(filters) != 3 {
		t.Fatalf("lookup filters = %+v", filters)
	}
}

// TestEnsureBoxLookupPaginates: the tag lookup must walk NextToken before
// concluding no instance carries the tags — a truncated first page that
// concluded "absent" would launch a second box for the same label and bill
// the member twice.
func TestEnsureBoxLookupPaginates(t *testing.T) {
	var calls int
	e := &stubEC2{t: t, describeInstances: func(in *awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
		calls++
		if calls == 1 {
			if in.NextToken != nil {
				t.Fatal("first page must not carry a token")
			}
			return &awsec2.DescribeInstancesOutput{NextToken: aws.String("page2")}, nil
		}
		if aws.ToString(in.NextToken) != "page2" {
			t.Fatalf("second page token = %v", in.NextToken)
		}
		return liveInstance("i-0page2"), nil
	}}
	p := testProvisioner(e, &stubIAM{t: t})
	id, err := p.EnsureBox(context.Background(), BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "eu-west-1",
		InstanceType: "t4g.small", AMI: "ami-1", RootGB: 30, Profile: "carlos-fleet-f1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "i-0page2" {
		t.Fatalf("id = %q, want i-0page2", id)
	}
}

// TestEnsureBoxLaunches pins the whole launch shape: IMDSv2 required, gp3
// encrypted root of RootGB on the AMI's own root device name, base64
// user-data, the instance profile by name, and the tag pair on BOTH the
// instance and its volumes (the volume half is what makes a stray volume
// traceable to the fleet that paid for it).
func TestEnsureBoxLaunches(t *testing.T) {
	var run *awsec2.RunInstancesInput
	e := &stubEC2{
		t: t,
		describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
			return &awsec2.DescribeInstancesOutput{}, nil
		},
		describeImages: func(in *awsec2.DescribeImagesInput) (*awsec2.DescribeImagesOutput, error) {
			if len(in.ImageIds) != 1 || in.ImageIds[0] != "ami-1" {
				t.Fatalf("DescribeImages ids = %v", in.ImageIds)
			}
			return &awsec2.DescribeImagesOutput{Images: []ec2types.Image{{
				ImageId: aws.String("ami-1"), RootDeviceName: aws.String("/dev/xvda"),
			}}}, nil
		},
		runInstances: func(in *awsec2.RunInstancesInput) (*awsec2.RunInstancesOutput, error) {
			run = in
			return &awsec2.RunInstancesOutput{Instances: []ec2types.Instance{{InstanceId: aws.String("i-0new")}}}, nil
		},
	}
	p := testProvisioner(e, &stubIAM{t: t})
	id, err := p.EnsureBox(context.Background(), BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "eu-west-1",
		InstanceType: "t4g.small", AMI: "ami-1", RootGB: 30,
		Profile: "carlos-fleet-f1", UserData: "#!/bin/bash\necho hi\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if id != "i-0new" {
		t.Fatalf("id = %q, want i-0new", id)
	}
	if aws.ToString(run.ImageId) != "ami-1" || run.InstanceType != ec2types.InstanceType("t4g.small") {
		t.Fatalf("image/type = %v/%v", run.ImageId, run.InstanceType)
	}
	if aws.ToInt32(run.MinCount) != 1 || aws.ToInt32(run.MaxCount) != 1 {
		t.Fatalf("counts = %v/%v, want 1/1", run.MinCount, run.MaxCount)
	}
	if run.IamInstanceProfile == nil || aws.ToString(run.IamInstanceProfile.Name) != "carlos-fleet-f1" {
		t.Fatalf("instance profile = %+v", run.IamInstanceProfile)
	}
	if run.MetadataOptions == nil || run.MetadataOptions.HttpTokens != ec2types.HttpTokensStateRequired {
		t.Fatalf("metadata options = %+v — IMDSv2 must be required", run.MetadataOptions)
	}
	if len(run.BlockDeviceMappings) != 1 {
		t.Fatalf("block device mappings = %+v", run.BlockDeviceMappings)
	}
	bdm := run.BlockDeviceMappings[0]
	if aws.ToString(bdm.DeviceName) != "/dev/xvda" {
		t.Fatalf("root device = %q, want the AMI's own /dev/xvda", aws.ToString(bdm.DeviceName))
	}
	if bdm.Ebs == nil || aws.ToInt32(bdm.Ebs.VolumeSize) != 30 || bdm.Ebs.VolumeType != ec2types.VolumeTypeGp3 ||
		!aws.ToBool(bdm.Ebs.Encrypted) || !aws.ToBool(bdm.Ebs.DeleteOnTermination) {
		t.Fatalf("root volume = %+v", bdm.Ebs)
	}
	wantUD := base64.StdEncoding.EncodeToString([]byte("#!/bin/bash\necho hi\n"))
	if aws.ToString(run.UserData) != wantUD {
		t.Fatalf("user data = %q, want base64 %q", aws.ToString(run.UserData), wantUD)
	}
	if len(run.TagSpecifications) != 2 {
		t.Fatalf("tag specifications = %+v", run.TagSpecifications)
	}
	if run.TagSpecifications[0].ResourceType != ec2types.ResourceTypeInstance ||
		run.TagSpecifications[1].ResourceType != ec2types.ResourceTypeVolume {
		t.Fatalf("tag specification resource types = %v/%v",
			run.TagSpecifications[0].ResourceType, run.TagSpecifications[1].ResourceType)
	}
	for _, ts := range run.TagSpecifications {
		if len(ts.Tags) != 2 || aws.ToString(ts.Tags[0].Value) != "f1" || aws.ToString(ts.Tags[1].Value) != "web-1" {
			t.Fatalf("%s tags = %+v", ts.ResourceType, ts.Tags)
		}
	}
	// No security group is named: managed boxes are outbound-only through the
	// tunnel, so the default SG (no ingress) is the correct grant.
	if len(run.SecurityGroupIds) != 0 || len(run.SecurityGroups) != 0 {
		t.Fatalf("no security group may be named: %v %v", run.SecurityGroupIds, run.SecurityGroups)
	}
}

// TestVerbsAddressTheCallersRegion: every verb reaches AWS through the region
// it was HANDED, falling back to the ambient one only when handed none. A
// verb that guessed would aim a terminate at the wrong estate, where an
// absent id reads as success and leaves a live box billing.
func TestVerbsAddressTheCallersRegion(t *testing.T) {
	e := &stubEC2{
		t: t,
		describeInstances: func(in *awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
			if len(in.InstanceIds) > 0 {
				return taggedInstance("i-0far", "f1"), nil
			}
			return &awsec2.DescribeInstancesOutput{}, nil
		},
		describeImages: func(*awsec2.DescribeImagesInput) (*awsec2.DescribeImagesOutput, error) {
			return &awsec2.DescribeImagesOutput{Images: []ec2types.Image{{RootDeviceName: aws.String("/dev/xvda")}}}, nil
		},
		runInstances: func(*awsec2.RunInstancesInput) (*awsec2.RunInstancesOutput, error) {
			return &awsec2.RunInstancesOutput{Instances: []ec2types.Instance{{InstanceId: aws.String("i-0far")}}}, nil
		},
		terminateInstances: func(*awsec2.TerminateInstancesInput) (*awsec2.TerminateInstancesOutput, error) {
			return &awsec2.TerminateInstancesOutput{}, nil
		},
	}
	var asked []string
	p := testProvisioner(e, &stubIAM{t: t})
	p.newEC2 = func(_ context.Context, region string) (ec2API, error) {
		asked = append(asked, region)
		return e, nil
	}
	ctx := context.Background()
	if _, err := p.EnsureBox(ctx, BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "us-east-1",
		InstanceType: "t4g.small", AMI: "ami-1", RootGB: 30, Profile: "carlos-fleet-f1",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DescribeBox(ctx, "ap-south-1", "i-0far"); err != nil {
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-central-1", "i-0far"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.DescribeBox(ctx, "", "i-0far"); err != nil { // ambient fallback
		t.Fatal(err)
	}
	want := []string{"us-east-1", "ap-south-1", "eu-central-1", "eu-west-1"}
	if fmt.Sprint(asked) != fmt.Sprint(want) {
		t.Fatalf("regions addressed = %v, want %v", asked, want)
	}
}

// TestEnsureBoxRefusesIncompleteRequest: every field a launch cannot invent
// is checked before any AWS call — a box launched with no instance profile
// would boot with no access to its own bucket and look healthy doing it.
func TestEnsureBoxRefusesIncompleteRequest(t *testing.T) {
	full := BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "eu-west-1",
		InstanceType: "t4g.small", AMI: "ami-1", RootGB: 30, Profile: "carlos-fleet-f1",
	}
	cases := map[string]func(*BoxRequest){
		"fleet": func(r *BoxRequest) { r.Fleet = "" },
		"label": func(r *BoxRequest) { r.Label = "" },
		"type":  func(r *BoxRequest) { r.InstanceType = "" },
		"ami":   func(r *BoxRequest) { r.AMI = "" },
		"root":  func(r *BoxRequest) { r.RootGB = 0 },
		"root huge": func(r *BoxRequest) { // would truncate into a plausible size
			r.RootGB = maxRootGB + 1
		},
		"profile": func(r *BoxRequest) { r.Profile = "" },
		"userdata too big": func(r *BoxRequest) { // EC2 refuses over 16KB
			r.UserData = strings.Repeat("x", maxUserDataBytes+1)
		},
		"userdata": func(r *BoxRequest) { r.UserData = "x" }, // control: complete request
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			req := full
			mutate(&req)
			// The control case must reach AWS; every other case must not.
			e := &stubEC2{t: t}
			if name == "userdata" {
				e.describeInstances = func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
					return liveInstance("i-0ok"), nil
				}
			}
			p := testProvisioner(e, &stubIAM{t: t})
			_, err := p.EnsureBox(context.Background(), req)
			if name == "userdata" {
				if err != nil {
					t.Fatalf("complete request refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("missing %s was accepted", name)
			}
		})
	}
}

// TestEnsureBoxRefusesUnknownAMI: an AMI the region cannot see is a refusal,
// not a launch with a guessed root device name.
func TestEnsureBoxRefusesUnknownAMI(t *testing.T) {
	e := &stubEC2{
		t: t,
		describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
			return &awsec2.DescribeInstancesOutput{}, nil
		},
		describeImages: func(*awsec2.DescribeImagesInput) (*awsec2.DescribeImagesOutput, error) {
			return &awsec2.DescribeImagesOutput{}, nil
		},
	}
	p := testProvisioner(e, &stubIAM{t: t})
	if _, err := p.EnsureBox(context.Background(), BoxRequest{
		Fleet: "f1", Label: "web-1", Region: "eu-west-1",
		InstanceType: "t4g.small", AMI: "ami-gone", RootGB: 30, Profile: "carlos-fleet-f1",
	}); err == nil {
		t.Fatal("an AMI with no DescribeImages row must refuse, not launch")
	}
}

// ---- DescribeBox / TerminateBox -----------------------------------------

func TestDescribeBoxStates(t *testing.T) {
	notFound := &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound", Message: "gone"}
	cases := []struct {
		name string
		out  *awsec2.DescribeInstancesOutput
		err  error
		want string
	}{
		{"running", liveInstance("i-1"), nil, "running"},
		{"terminated", &awsec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{Instances: []ec2types.Instance{{
			InstanceId: aws.String("i-1"), State: &ec2types.InstanceState{Name: ec2types.InstanceStateNameTerminated},
		}}}}}, nil, "terminated"},
		{"empty answer is absent", &awsec2.DescribeInstancesOutput{}, nil, "absent"},
		{"not found is absent", nil, notFound, "absent"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := &stubEC2{t: t, describeInstances: func(in *awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
				if len(in.InstanceIds) != 1 || in.InstanceIds[0] != "i-1" {
					t.Fatalf("InstanceIds = %v", in.InstanceIds)
				}
				if len(in.Filters) != 0 {
					t.Fatalf("describe-by-id must not filter by state: %+v", in.Filters)
				}
				return c.out, c.err
			}}
			p := testProvisioner(e, &stubIAM{t: t})
			got, err := p.DescribeBox(context.Background(), "eu-west-1", "i-1")
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("state = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDescribeBoxPropagatesRealError(t *testing.T) {
	e := &stubEC2{t: t, describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
		return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "no"}
	}}
	p := testProvisioner(e, &stubIAM{t: t})
	if _, err := p.DescribeBox(context.Background(), "eu-west-1", "i-1"); err == nil {
		t.Fatal("an authorization failure must not be reported as a lifecycle state")
	}
}

func TestTerminateBoxIdempotentAnswers(t *testing.T) {
	cases := map[string]error{
		"clean":           nil,
		"already gone":    &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound", Message: "gone"},
		"leaving already": &smithy.GenericAPIError{Code: "IncorrectInstanceState", Message: "shutting down"},
	}
	for name, apiErr := range cases {
		t.Run(name, func(t *testing.T) {
			e := &stubEC2{
				t: t,
				describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
					return taggedInstance("i-1", "f1"), nil
				},
				terminateInstances: func(in *awsec2.TerminateInstancesInput) (*awsec2.TerminateInstancesOutput, error) {
					if len(in.InstanceIds) != 1 || in.InstanceIds[0] != "i-1" {
						t.Fatalf("InstanceIds = %v", in.InstanceIds)
					}
					if apiErr != nil {
						return nil, apiErr
					}
					return &awsec2.TerminateInstancesOutput{}, nil
				},
			}
			p := testProvisioner(e, &stubIAM{t: t})
			if err := p.TerminateBox(context.Background(), "f1", "eu-west-1", "i-1"); err != nil {
				t.Fatalf("%s must be success: %v", name, err)
			}
		})
	}
}

// TestTerminateBoxAbsentIsSuccess: an id EC2 does not know is already gone —
// and the pre-flight must not then issue a terminate for it.
func TestTerminateBoxAbsentIsSuccess(t *testing.T) {
	for name, out := range map[string]func() (*awsec2.DescribeInstancesOutput, error){
		"not found": func() (*awsec2.DescribeInstancesOutput, error) {
			return nil, &smithy.GenericAPIError{Code: "InvalidInstanceID.NotFound", Message: "gone"}
		},
		"empty answer": func() (*awsec2.DescribeInstancesOutput, error) {
			return &awsec2.DescribeInstancesOutput{}, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := &stubEC2{t: t, describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
				return out()
			}}
			// terminateInstances is deliberately unset: calling it fails the test.
			p := testProvisioner(e, &stubIAM{t: t})
			if err := p.TerminateBox(context.Background(), "f1", "eu-west-1", "i-1"); err != nil {
				t.Fatalf("absent must be success: %v", err)
			}
		})
	}
}

// TestTerminateBoxRefusesForeignInstance is the identity contract on the
// destructive verb: an instance that EXISTS but carries another fleet's tag
// (or no tag at all — a BYO box, an unrelated instance, a stale record) is a
// refusal. Neither a termination nor a quiet success.
func TestTerminateBoxRefusesForeignInstance(t *testing.T) {
	for name, tags := range map[string][]ec2types.Tag{
		"another fleet": {{Key: aws.String(tagFleet), Value: aws.String("f2")}},
		"untagged":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			e := &stubEC2{t: t, describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
				return &awsec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{
					Instances: []ec2types.Instance{{
						InstanceId: aws.String("i-1"),
						State:      &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning},
						Tags:       tags,
					}},
				}}}, nil
			}}
			// terminateInstances unset: reaching it fails the test.
			p := testProvisioner(e, &stubIAM{t: t})
			if err := p.TerminateBox(context.Background(), "f1", "eu-west-1", "i-1"); err == nil {
				t.Fatal("terminating an instance this fleet does not own was accepted")
			}
		})
	}
}

func TestTerminateBoxRefusesEmptyFleet(t *testing.T) {
	p := testProvisioner(&stubEC2{t: t}, &stubIAM{t: t})
	if err := p.TerminateBox(context.Background(), "", "eu-west-1", "i-1"); err == nil {
		t.Fatal("terminate with no fleet was accepted — the identity check would be vacuous")
	}
}

func TestTerminateBoxPropagatesRealError(t *testing.T) {
	e := &stubEC2{
		t: t,
		describeInstances: func(*awsec2.DescribeInstancesInput) (*awsec2.DescribeInstancesOutput, error) {
			return taggedInstance("i-1", "f1"), nil
		},
		terminateInstances: func(*awsec2.TerminateInstancesInput) (*awsec2.TerminateInstancesOutput, error) {
			return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "no"}
		},
	}
	p := testProvisioner(e, &stubIAM{t: t})
	if err := p.TerminateBox(context.Background(), "f1", "eu-west-1", "i-1"); err == nil {
		t.Fatal("a refused terminate must not report success — the instance is still billing")
	}
}

// ---- EnsureProfile / DeleteProfile --------------------------------------

// TestEnsureProfileFreshWalk pins the order and the documents: role with the
// EC2 trust policy, inline bucket policy, instance profile, role added to it.
func TestEnsureProfileFreshWalk(t *testing.T) {
	var order []string
	var trust, policy string
	i := &stubIAM{
		t: t,
		createRole: func(in *iam.CreateRoleInput) (*iam.CreateRoleOutput, error) {
			order = append(order, "createRole")
			if aws.ToString(in.RoleName) != "carlos-fleet-f1" {
				t.Fatalf("role name = %q", aws.ToString(in.RoleName))
			}
			return &iam.CreateRoleOutput{}, nil
		},
		updateAssumeRolePolicy: func(in *iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error) {
			order = append(order, "updateAssumeRolePolicy")
			trust = aws.ToString(in.PolicyDocument)
			return &iam.UpdateAssumeRolePolicyOutput{}, nil
		},
		putRolePolicy: func(in *iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error) {
			order = append(order, "putRolePolicy")
			if aws.ToString(in.PolicyName) != policyName {
				t.Fatalf("policy name = %q, want %q", aws.ToString(in.PolicyName), policyName)
			}
			policy = aws.ToString(in.PolicyDocument)
			return &iam.PutRolePolicyOutput{}, nil
		},
		createInstanceProfile: func(in *iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error) {
			order = append(order, "createInstanceProfile")
			if aws.ToString(in.InstanceProfileName) != "carlos-fleet-f1" {
				t.Fatalf("profile name = %q", aws.ToString(in.InstanceProfileName))
			}
			return &iam.CreateInstanceProfileOutput{}, nil
		},
		addRoleToInstanceProfile: func(in *iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error) {
			order = append(order, "addRole")
			if aws.ToString(in.RoleName) != "carlos-fleet-f1" || aws.ToString(in.InstanceProfileName) != "carlos-fleet-f1" {
				t.Fatalf("add role input = %+v", in)
			}
			return &iam.AddRoleToInstanceProfileOutput{}, nil
		},
	}
	p := testProvisioner(&stubEC2{t: t}, i)
	name, err := p.EnsureProfile(context.Background(), "f1", "arn:aws:s3:::carlos-fleet-f1")
	if err != nil {
		t.Fatal(err)
	}
	if name != "carlos-fleet-f1" {
		t.Fatalf("profile = %q", name)
	}
	want := []string{"createRole", "updateAssumeRolePolicy", "putRolePolicy", "createInstanceProfile", "addRole"}
	if fmt.Sprint(order) != fmt.Sprint(want) {
		t.Fatalf("walk order = %v, want %v", order, want)
	}
	if trust != trustPolicyJSON() {
		t.Fatalf("trust document = %s", trust)
	}
	if policy != fleetPolicyJSON("arn:aws:s3:::carlos-fleet-f1") {
		t.Fatalf("inline policy = %s", policy)
	}
}

// TestEnsureProfileRerunTolerant: the re-run after a half-failed walk. Every
// create answers "already exists", AddRoleToInstanceProfile answers
// LimitExceeded (IAM's answer for a profile that already holds a role), and
// GetInstanceProfile confirms the role on it is ours — success, with the
// inline policy rewritten unconditionally.
func TestEnsureProfileRerunTolerant(t *testing.T) {
	var putPolicy bool
	var trust string
	i := &stubIAM{
		t: t,
		createRole: func(*iam.CreateRoleInput) (*iam.CreateRoleOutput, error) {
			return nil, &iamtypes.EntityAlreadyExistsException{}
		},
		updateAssumeRolePolicy: func(in *iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error) {
			trust = aws.ToString(in.PolicyDocument)
			return &iam.UpdateAssumeRolePolicyOutput{}, nil
		},
		putRolePolicy: func(*iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error) {
			putPolicy = true
			return &iam.PutRolePolicyOutput{}, nil
		},
		createInstanceProfile: func(*iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error) {
			return nil, &iamtypes.EntityAlreadyExistsException{}
		},
		addRoleToInstanceProfile: func(*iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error) {
			return nil, &iamtypes.LimitExceededException{}
		},
		getInstanceProfile: func(*iam.GetInstanceProfileInput) (*iam.GetInstanceProfileOutput, error) {
			return &iam.GetInstanceProfileOutput{InstanceProfile: &iamtypes.InstanceProfile{
				InstanceProfileName: aws.String("carlos-fleet-f1"),
				Roles:               []iamtypes.Role{{RoleName: aws.String("carlos-fleet-f1")}},
			}}, nil
		},
	}
	p := testProvisioner(&stubEC2{t: t}, i)
	name, err := p.EnsureProfile(context.Background(), "f1", "arn:aws:s3:::carlos-fleet-f1")
	if err != nil {
		t.Fatalf("re-run must succeed: %v", err)
	}
	if name != "carlos-fleet-f1" {
		t.Fatalf("profile = %q", name)
	}
	if !putPolicy {
		t.Fatal("PutRolePolicy must run unconditionally — it is the idempotent overwrite that repairs a drifted scope")
	}
	// Finding 2: CreateRole's document was DISCARDED on this path, so an
	// out-of-band role would otherwise be adopted with whatever trust it
	// carries and then handed this fleet's bucket policy.
	if trust != trustPolicyJSON() {
		t.Fatalf("trust document not repaired on the already-exists path: %q", trust)
	}
}

// TestEnsureProfileRefusesForeignRole: a profile already carrying SOMEONE
// ELSE's role is a conflict, not an idempotent success — swallowing it would
// hand the fleet's boxes a role nobody in this walk scoped.
func TestEnsureProfileRefusesForeignRole(t *testing.T) {
	i := &stubIAM{
		t: t,
		createRole: func(*iam.CreateRoleInput) (*iam.CreateRoleOutput, error) {
			return nil, &iamtypes.EntityAlreadyExistsException{}
		},
		updateAssumeRolePolicy: func(*iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error) {
			return &iam.UpdateAssumeRolePolicyOutput{}, nil
		},
		putRolePolicy: func(*iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error) {
			return &iam.PutRolePolicyOutput{}, nil
		},
		createInstanceProfile: func(*iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error) {
			return nil, &iamtypes.EntityAlreadyExistsException{}
		},
		addRoleToInstanceProfile: func(*iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error) {
			return nil, &iamtypes.LimitExceededException{}
		},
		getInstanceProfile: func(*iam.GetInstanceProfileInput) (*iam.GetInstanceProfileOutput, error) {
			return &iam.GetInstanceProfileOutput{InstanceProfile: &iamtypes.InstanceProfile{
				InstanceProfileName: aws.String("carlos-fleet-f1"),
				Roles:               []iamtypes.Role{{RoleName: aws.String("somebody-elses-role")}},
			}}, nil
		},
	}
	p := testProvisioner(&stubEC2{t: t}, i)
	if _, err := p.EnsureProfile(context.Background(), "f1", "arn:aws:s3:::carlos-fleet-f1"); err == nil {
		t.Fatal("a profile holding a foreign role must refuse")
	}
}

// TestEnsureProfileAddRoleAlreadyExists: IAM answers the already-bound
// pairing as EntityAlreadyExists in some shapes and LimitExceeded in others;
// both must reach the same confirm-by-looking branch.
func TestEnsureProfileAddRoleAlreadyExists(t *testing.T) {
	var confirmed bool
	i := &stubIAM{
		t: t,
		createRole: func(*iam.CreateRoleInput) (*iam.CreateRoleOutput, error) {
			return &iam.CreateRoleOutput{}, nil
		},
		updateAssumeRolePolicy: func(*iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error) {
			return &iam.UpdateAssumeRolePolicyOutput{}, nil
		},
		putRolePolicy: func(*iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error) {
			return &iam.PutRolePolicyOutput{}, nil
		},
		createInstanceProfile: func(*iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error) {
			return &iam.CreateInstanceProfileOutput{}, nil
		},
		addRoleToInstanceProfile: func(*iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error) {
			return nil, &iamtypes.EntityAlreadyExistsException{}
		},
		getInstanceProfile: func(*iam.GetInstanceProfileInput) (*iam.GetInstanceProfileOutput, error) {
			confirmed = true
			return &iam.GetInstanceProfileOutput{InstanceProfile: &iamtypes.InstanceProfile{
				Roles: []iamtypes.Role{{RoleName: aws.String("carlos-fleet-f1")}},
			}}, nil
		},
	}
	p := testProvisioner(&stubEC2{t: t}, i)
	if _, err := p.EnsureProfile(context.Background(), "f1", "arn:aws:s3:::carlos-fleet-f1"); err != nil {
		t.Fatalf("EntityAlreadyExists on add-role must be tolerated: %v", err)
	}
	if !confirmed {
		t.Fatal("tolerated add-role must still confirm WHICH role is on the profile")
	}
}

// TestEnsureProfileConfirmNamesWhatItFound: the refusal has to be actionable
// — nil profile, no roles, and a foreign role are three different repairs.
func TestEnsureProfileConfirmNamesWhatItFound(t *testing.T) {
	cases := map[string]struct {
		out  *iam.GetInstanceProfileOutput
		want string
	}{
		"nil profile": {&iam.GetInstanceProfileOutput{}, "no profile"},
		"no roles": {&iam.GetInstanceProfileOutput{InstanceProfile: &iamtypes.InstanceProfile{}},
			"carries no role"},
		"foreign role": {&iam.GetInstanceProfileOutput{InstanceProfile: &iamtypes.InstanceProfile{
			Roles: []iamtypes.Role{{RoleName: aws.String("somebody-elses-role")}},
		}}, "somebody-elses-role"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			i := &stubIAM{
				t: t,
				getInstanceProfile: func(*iam.GetInstanceProfileInput) (*iam.GetInstanceProfileOutput, error) {
					return c.out, nil
				},
			}
			p := testProvisioner(&stubEC2{t: t}, i)
			err := p.confirmProfileRole(context.Background(), "carlos-fleet-f1")
			if err == nil {
				t.Fatal("want a refusal")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not name %q", err, c.want)
			}
		})
	}
}

func TestEnsureProfileRefusesEmptyInputs(t *testing.T) {
	p := testProvisioner(&stubEC2{t: t}, &stubIAM{t: t})
	if _, err := p.EnsureProfile(context.Background(), "", "arn:aws:s3:::b1"); err == nil {
		t.Fatal("empty fleet was accepted")
	}
	if _, err := p.EnsureProfile(context.Background(), "f1", ""); err == nil {
		t.Fatal("empty bucket ARN was accepted — an unscoped role is the one thing this must never create")
	}
}

// TestEnsureProfileBucketARNShapes: the ARN handed in becomes the tenant
// boundary, so anything that would widen it past one concrete bucket is a
// refusal before a single IAM call.
func TestEnsureProfileBucketARNShapes(t *testing.T) {
	cases := map[string]bool{
		"arn:aws:s3:::carlos-fleet-f1":         true,
		"arn:aws:s3:::carlos.fleet-f1":         true,
		"arn:aws:s3:::*":                       false, // every bucket in the account
		"arn:aws:s3:::carlos-fleet-*":          false,
		"arn:aws:s3:::carlos-fleet-f1/*":       false, // object ARN, not a bucket
		"carlos-fleet-f1":                      false, // bare name
		"arn:aws:s3:::CARLOS":                  false, // not a legal bucket name
		"arn:aws:s3:::b":                       false, // shorter than any bucket
		"arn:aws-cn:s3:::carlos-fleet-f1":      false, // different partition
		" arn:aws:s3:::carlos-fleet-f1":        false,
		"arn:aws:s3:::carlos-fleet-f1\narn:*":  false, // newline-smuggled second line
		"arn:aws:iam::123456789012:role/admin": false,
	}
	for arn, wantOK := range cases {
		t.Run(arn, func(t *testing.T) {
			i := &stubIAM{t: t}
			if wantOK {
				i.createRole = func(*iam.CreateRoleInput) (*iam.CreateRoleOutput, error) {
					return &iam.CreateRoleOutput{}, nil
				}
				i.updateAssumeRolePolicy = func(*iam.UpdateAssumeRolePolicyInput) (*iam.UpdateAssumeRolePolicyOutput, error) {
					return &iam.UpdateAssumeRolePolicyOutput{}, nil
				}
				i.putRolePolicy = func(*iam.PutRolePolicyInput) (*iam.PutRolePolicyOutput, error) {
					return &iam.PutRolePolicyOutput{}, nil
				}
				i.createInstanceProfile = func(*iam.CreateInstanceProfileInput) (*iam.CreateInstanceProfileOutput, error) {
					return &iam.CreateInstanceProfileOutput{}, nil
				}
				i.addRoleToInstanceProfile = func(*iam.AddRoleToInstanceProfileInput) (*iam.AddRoleToInstanceProfileOutput, error) {
					return &iam.AddRoleToInstanceProfileOutput{}, nil
				}
			}
			// Every hook is nil in the refusal cases: reaching IAM fails the test.
			p := testProvisioner(&stubEC2{t: t}, i)
			_, err := p.EnsureProfile(context.Background(), "f1", arn)
			if wantOK && err != nil {
				t.Fatalf("a concrete bucket ARN was refused: %v", err)
			}
			if !wantOK && err == nil {
				t.Fatal("accepted an ARN that is not one concrete bucket")
			}
		})
	}
}

// TestDeleteProfileReverseWalk pins the teardown order (IAM refuses each step
// while the next thing still references it) and its absent-tolerance.
func TestDeleteProfileReverseWalk(t *testing.T) {
	for _, gone := range []bool{false, true} {
		name := "present"
		if gone {
			name = "already gone"
		}
		t.Run(name, func(t *testing.T) {
			var order []string
			absent := func() error {
				if gone {
					return &iamtypes.NoSuchEntityException{}
				}
				return nil
			}
			i := &stubIAM{
				t: t,
				removeRoleFromInstProfile: func(in *iam.RemoveRoleFromInstanceProfileInput) (*iam.RemoveRoleFromInstanceProfileOutput, error) {
					order = append(order, "removeRole")
					if aws.ToString(in.InstanceProfileName) != "carlos-fleet-f1" || aws.ToString(in.RoleName) != "carlos-fleet-f1" {
						t.Fatalf("remove role input = %+v", in)
					}
					return &iam.RemoveRoleFromInstanceProfileOutput{}, absent()
				},
				deleteInstanceProfile: func(*iam.DeleteInstanceProfileInput) (*iam.DeleteInstanceProfileOutput, error) {
					order = append(order, "deleteInstanceProfile")
					return &iam.DeleteInstanceProfileOutput{}, absent()
				},
				deleteRolePolicy: func(in *iam.DeleteRolePolicyInput) (*iam.DeleteRolePolicyOutput, error) {
					order = append(order, "deleteRolePolicy")
					if aws.ToString(in.PolicyName) != policyName {
						t.Fatalf("policy name = %q", aws.ToString(in.PolicyName))
					}
					return &iam.DeleteRolePolicyOutput{}, absent()
				},
				deleteRole: func(*iam.DeleteRoleInput) (*iam.DeleteRoleOutput, error) {
					order = append(order, "deleteRole")
					return &iam.DeleteRoleOutput{}, absent()
				},
			}
			p := testProvisioner(&stubEC2{t: t}, i)
			if err := p.DeleteProfile(context.Background(), "f1"); err != nil {
				t.Fatal(err)
			}
			want := []string{"removeRole", "deleteInstanceProfile", "deleteRolePolicy", "deleteRole"}
			if fmt.Sprint(order) != fmt.Sprint(want) {
				t.Fatalf("teardown order = %v, want %v", order, want)
			}
		})
	}
}

// TestDeleteProfilePropagatesRealError: DeleteConflict (a role still attached
// to something) is a real failure, not an absent.
func TestDeleteProfilePropagatesRealError(t *testing.T) {
	i := &stubIAM{
		t: t,
		removeRoleFromInstProfile: func(*iam.RemoveRoleFromInstanceProfileInput) (*iam.RemoveRoleFromInstanceProfileOutput, error) {
			return nil, &iamtypes.DeleteConflictException{}
		},
	}
	p := testProvisioner(&stubEC2{t: t}, i)
	if err := p.DeleteProfile(context.Background(), "f1"); err == nil {
		t.Fatal("DeleteConflict must propagate")
	}
}

func TestDeleteProfileRefusesEmptyFleet(t *testing.T) {
	p := testProvisioner(&stubEC2{t: t}, &stubIAM{t: t})
	if err := p.DeleteProfile(context.Background(), ""); err == nil {
		t.Fatal("empty fleet was accepted — carlos-fleet- is every fleet's prefix")
	}
}
