// The AWS provisioner (spec §3): EC2 + IAM behind the Provisioner seam.
// Structure mirrors internal/objstore/aws.go — narrow client interfaces so
// tests stand stubs in without a network, policy documents as marshaled
// structs, and every "already exists"/"already gone" mapped to success. The
// idempotence mappings are load-bearing: the console's provision walk is a
// synchronous walk repaired by RE-RUN, never by a reconciler, so a step that
// errored on the second pass would strand a half-built fleet.
package compute

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	awsec2 "github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
)

// Tag keys are the box's identity — deterministic, and the only thing that
// makes EnsureBox idempotent without a state file. The pinfra grant
// conditions RunInstances on aws:RequestTag/carlos:managed-fleet and
// terminate/describe on the matching ec2:ResourceTag, so these two strings
// are a contract with the IAM policy, not a naming preference.
const (
	tagFleet = "carlos:managed-fleet"
	tagLabel = "carlos:box-label"
)

// maxRootGB is gp3's own ceiling per volume.
const maxRootGB = 16384

// policyName is the inline policy the fleet role carries. One name, one
// document per role — PutRolePolicy overwrites it wholesale, so there is
// nothing to merge or version.
const policyName = "carlos-fleet-data"

// ec2API is the subset of *ec2.Client awsProvisioner calls, narrowed so a
// test can stand a stub in for a live client without a network or
// credentials.
type ec2API interface {
	DescribeInstances(ctx context.Context, in *awsec2.DescribeInstancesInput, optFns ...func(*awsec2.Options)) (*awsec2.DescribeInstancesOutput, error)
	DescribeImages(ctx context.Context, in *awsec2.DescribeImagesInput, optFns ...func(*awsec2.Options)) (*awsec2.DescribeImagesOutput, error)
	RunInstances(ctx context.Context, in *awsec2.RunInstancesInput, optFns ...func(*awsec2.Options)) (*awsec2.RunInstancesOutput, error)
	TerminateInstances(ctx context.Context, in *awsec2.TerminateInstancesInput, optFns ...func(*awsec2.Options)) (*awsec2.TerminateInstancesOutput, error)
}

// iamAPI is the subset of *iam.Client awsProvisioner calls.
type iamAPI interface {
	CreateRole(ctx context.Context, in *iam.CreateRoleInput, optFns ...func(*iam.Options)) (*iam.CreateRoleOutput, error)
	PutRolePolicy(ctx context.Context, in *iam.PutRolePolicyInput, optFns ...func(*iam.Options)) (*iam.PutRolePolicyOutput, error)
	CreateInstanceProfile(ctx context.Context, in *iam.CreateInstanceProfileInput, optFns ...func(*iam.Options)) (*iam.CreateInstanceProfileOutput, error)
	AddRoleToInstanceProfile(ctx context.Context, in *iam.AddRoleToInstanceProfileInput, optFns ...func(*iam.Options)) (*iam.AddRoleToInstanceProfileOutput, error)
	GetInstanceProfile(ctx context.Context, in *iam.GetInstanceProfileInput, optFns ...func(*iam.Options)) (*iam.GetInstanceProfileOutput, error)
	RemoveRoleFromInstanceProfile(ctx context.Context, in *iam.RemoveRoleFromInstanceProfileInput, optFns ...func(*iam.Options)) (*iam.RemoveRoleFromInstanceProfileOutput, error)
	DeleteInstanceProfile(ctx context.Context, in *iam.DeleteInstanceProfileInput, optFns ...func(*iam.Options)) (*iam.DeleteInstanceProfileOutput, error)
	DeleteRolePolicy(ctx context.Context, in *iam.DeleteRolePolicyInput, optFns ...func(*iam.Options)) (*iam.DeleteRolePolicyOutput, error)
	DeleteRole(ctx context.Context, in *iam.DeleteRoleInput, optFns ...func(*iam.Options)) (*iam.DeleteRoleOutput, error)
}

// awsProvisioner implements Provisioner against real AWS EC2 + IAM.
//
// IAM is global, so one client covers every fleet. EC2 is regional and
// BoxRequest carries its own region (the catalog row's), so EC2 clients are
// built per region and cached — the S3ClientFor pattern from objstore, with
// a cache because a request's region is chosen per call rather than at
// construction.
type awsProvisioner struct {
	// region is the ambient region (AWS_REGION / the box's own), used for
	// DescribeBox and TerminateBox — see regionFor.
	region string
	iam    iamAPI

	mu   sync.Mutex
	ec2s map[string]ec2API // region -> client
	// boxRegions maps a cloud id to the region EnsureBox launched it into.
	// DescribeBox and TerminateBox carry ONLY a cloud id (Provisioner's
	// pinned shape), and an EC2 id is not routable on its own, so this is
	// what keeps a same-process terminate pointed at the right region.
	boxRegions map[string]string

	// newEC2 builds a regional client; a seam so tests inject a stub.
	newEC2 func(ctx context.Context, region string) (ec2API, error)
}

var _ Provisioner = (*awsProvisioner)(nil)

// NewAWS builds a Provisioner against AWS EC2 + IAM from ambient
// configuration — the default credential chain and AWS_REGION, exactly like
// objstore's constructor. Construction makes no calls: an unreachable or
// unconfigured account surfaces at the first verb, with the verb's context.
func NewAWS(ctx context.Context) (Provisioner, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("compute: load aws config: %w", err)
	}
	return &awsProvisioner{
		region:     cfg.Region,
		iam:        iam.NewFromConfig(cfg),
		ec2s:       map[string]ec2API{},
		boxRegions: map[string]string{},
		newEC2: func(ctx context.Context, region string) (ec2API, error) {
			return EC2ClientFor(ctx, region)
		},
	}, nil
}

// EC2ClientFor builds a bare *ec2.Client for one region from the ambient
// credential chain — the compute half of objstore.S3ClientFor, for callers
// that want the raw client rather than the Provisioner seam.
func EC2ClientFor(ctx context.Context, region string) (*awsec2.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("compute: load aws config for %q: %w", region, err)
	}
	return awsec2.NewFromConfig(cfg), nil
}

// ec2For answers the cached client for region, building it on first use.
func (p *awsProvisioner) ec2For(ctx context.Context, region string) (ec2API, error) {
	if region == "" {
		return nil, errors.New("compute: no region — set AWS_REGION on the console, or carry the catalog row's region on the request")
	}
	p.mu.Lock()
	c, ok := p.ec2s[region]
	p.mu.Unlock()
	if ok {
		return c, nil
	}
	built, err := p.newEC2(ctx, region)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// A racing builder may have won; keep whichever landed first so callers
	// that already hold one keep using it.
	if c, ok := p.ec2s[region]; ok {
		return c, nil
	}
	p.ec2s[region] = built
	return built, nil
}

// regionFor answers the region a cloud id lives in: the region this process
// launched it into if it did, else the ambient region.
//
// KNOWN GAP, deliberately not papered over: after a console restart the
// launch region is forgotten, so DescribeBox/TerminateBox on a box in a
// non-ambient region address the wrong region — where a terminate reads as
// InvalidInstanceID.NotFound, which the idempotence contract maps to
// success, leaving a running instance nobody is watching. A deployment whose
// catalog offers exactly one region (the v1 shape) is unaffected. The fix is
// for the interface to carry the region on those two verbs; the console's
// box record already stores it.
func (p *awsProvisioner) regionFor(cloudID string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.boxRegions[cloudID]; ok {
		return r
	}
	return p.region
}

func (p *awsProvisioner) rememberRegion(cloudID, region string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boxRegions[cloudID] = region
}

// ---- names, tags and filters --------------------------------------------

// profileName is the deterministic role AND instance-profile name for a
// fleet (IAM allows one name to be both). The pinfra grant scopes to
// role/carlos-fleet-* and instance-profile/carlos-fleet-*.
func profileName(fleet string) string { return "carlos-fleet-" + fleet }

// boxTags is the identity stamped on the instance and its volumes.
func boxTags(fleet, label string) []ec2types.Tag {
	return []ec2types.Tag{
		{Key: aws.String(tagFleet), Value: aws.String(fleet)},
		{Key: aws.String(tagLabel), Value: aws.String(label)},
	}
}

// boxFilters is the lookup half of that identity. The state filter is what
// makes the relaunch contract true: a terminated (or shutting-down)
// instance does NOT count as carrying the tags, so EnsureBox after
// TerminateBox launches a replacement rather than handing back a dead id.
// stopping/stopped DO count — a stopped box is a box the member still owns
// and still pays storage for; launching a second one for the same label
// would double-bill them.
func boxFilters(fleet, label string) []ec2types.Filter {
	return []ec2types.Filter{
		{Name: aws.String("tag:" + tagFleet), Values: []string{fleet}},
		{Name: aws.String("tag:" + tagLabel), Values: []string{label}},
		{Name: aws.String("instance-state-name"), Values: []string{"pending", "running", "stopping", "stopped"}},
	}
}

// ---- policy documents ---------------------------------------------------

type servicePrincipal struct {
	Service string `json:"Service"`
}

type trustStatement struct {
	Effect    string           `json:"Effect"`
	Principal servicePrincipal `json:"Principal"`
	Action    string           `json:"Action"`
}

type trustDocument struct {
	Version   string           `json:"Version"`
	Statement []trustStatement `json:"Statement"`
}

type policyStatement struct {
	Sid      string   `json:"Sid"`
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource string   `json:"Resource"`
}

type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

// mustMarshal marshals a static struct of strings and string slices, which
// cannot fail; a failure would mean the program is not the program.
func mustMarshal(what string, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("compute: marshal %s: %v", what, err))
	}
	return string(b)
}

// trustPolicyJSON is the fleet role's trust policy: EC2 and nothing else may
// assume it. No external-id or account condition is needed — an instance
// profile can only be passed by a principal the pinfra grant gave PassRole
// on this exact role path.
func trustPolicyJSON() string {
	return mustMarshal("trust policy", trustDocument{
		Version: "2012-10-17",
		Statement: []trustStatement{{
			Effect:    "Allow",
			Principal: servicePrincipal{Service: "ec2.amazonaws.com"},
			Action:    "sts:AssumeRole",
		}},
	})
}

// fleetPolicyJSON is the whole grant a managed box gets: its own fleet data
// bucket, nothing else. Copied verbatim in scope from
// infra/modules/region-remote-host's aws_iam_user_policy.host — object verbs
// on the object ARNs, ListBucket+GetBucketLocation on the bucket ARN — which
// is the authority for what a host principal may do to S3. GetBucketLocation
// is not decoration: the box's own SDK resolves the bucket's region with it,
// and without it a cross-region read fails as PermanentRedirect.
func fleetPolicyJSON(bucketARN string) string {
	return mustMarshal("fleet policy", policyDocument{
		Version: "2012-10-17",
		Statement: []policyStatement{
			{
				Sid:      "OwnFleetDataObjects",
				Effect:   "Allow",
				Action:   []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"},
				Resource: bucketARN + "/*",
			},
			{
				Sid:      "OwnFleetDataList",
				Effect:   "Allow",
				Action:   []string{"s3:ListBucket", "s3:GetBucketLocation"},
				Resource: bucketARN,
			},
		},
	})
}

// ---- error classification -----------------------------------------------

// apiCode reports whether err carries the given AWS error code. EC2's SDK
// models almost nothing as a typed error — its refusals arrive as generic
// smithy API errors — so the code string is the only handle there.
func apiCode(err error, code string) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}

// isEntityAlreadyExists is IAM's "you already created this" — the re-run
// answer for CreateRole and CreateInstanceProfile.
func isEntityAlreadyExists(err error) bool {
	var e *iamtypes.EntityAlreadyExistsException
	return errors.As(err, &e) || apiCode(err, "EntityAlreadyExists")
}

// isNoSuchEntity is IAM's "already gone" — the re-run answer for every step
// of the teardown walk.
func isNoSuchEntity(err error) bool {
	var e *iamtypes.NoSuchEntityException
	return errors.As(err, &e) || apiCode(err, "NoSuchEntity")
}

// isLimitExceeded is what AddRoleToInstanceProfile answers when the profile
// already holds a role: an instance profile may hold exactly one, so "the
// role is already on it" and "a different role is on it" arrive as the same
// error and must be told apart by looking (see EnsureProfile).
func isLimitExceeded(err error) bool {
	var e *iamtypes.LimitExceededException
	return errors.As(err, &e) || apiCode(err, "LimitExceeded")
}

// isInstanceNotFound is EC2's answer for an id it no longer knows — a
// terminated instance ages out of Describe after about an hour. "Absent" for
// DescribeBox, success for TerminateBox.
func isInstanceNotFound(err error) bool { return apiCode(err, "InvalidInstanceID.NotFound") }

// isIncorrectInstanceState is EC2's answer for an instance already leaving
// (or long gone from) the running set — a second TerminateBox against the
// same box.
func isIncorrectInstanceState(err error) bool { return apiCode(err, "IncorrectInstanceState") }

// ---- EC2 ----------------------------------------------------------------

// EnsureBox answers the id of the live instance carrying the (fleet, label)
// tags, launching one if none does.
//
// No security group is named, deliberately: a managed box is outbound-only —
// it reaches the platform through the edge tunnel it dials, and serves no
// inbound port of its own — so the default VPC security group, which permits
// no ingress and all egress, is exactly the grant it should have. Nothing
// here creates or opens one. For the same reason no subnet is pinned: the
// default VPC's subnet in the region is the placement, and its
// auto-assigned public address is only ever used outbound.
func (p *awsProvisioner) EnsureBox(ctx context.Context, req BoxRequest) (string, error) {
	// Everything a launch cannot invent is checked before any AWS call: a
	// box launched without its instance profile boots looking healthy and
	// cannot reach its own bucket, and a box launched under a blank label
	// can never be found again by the identity lookup.
	switch {
	case req.Fleet == "":
		return "", errors.New("compute: EnsureBox needs a fleet")
	case req.Label == "":
		return "", errors.New("compute: EnsureBox needs a box label")
	case req.InstanceType == "":
		return "", fmt.Errorf("compute: EnsureBox %s/%s needs an instance type (from the catalog row)", req.Fleet, req.Label)
	case req.AMI == "":
		return "", fmt.Errorf("compute: EnsureBox %s/%s needs an AMI (pinned per region in the catalog)", req.Fleet, req.Label)
	case req.RootGB <= 0 || req.RootGB > maxRootGB:
		// Bounded above as well as below: the size is narrowed to int32 for
		// the API, so an absurd value would otherwise truncate into a
		// plausible one rather than being refused.
		return "", fmt.Errorf("compute: EnsureBox %s/%s needs a root volume size between 1 and %d GB, got %d", req.Fleet, req.Label, maxRootGB, req.RootGB)
	case req.Profile == "":
		return "", fmt.Errorf("compute: EnsureBox %s/%s needs the instance profile from EnsureProfile", req.Fleet, req.Label)
	}
	region := req.Region
	if region == "" {
		region = p.region
	}
	client, err := p.ec2For(ctx, region)
	if err != nil {
		return "", err
	}

	id, err := findBox(ctx, client, req.Fleet, req.Label)
	if err != nil {
		return "", fmt.Errorf("compute: look up box %s/%s in %s: %w", req.Fleet, req.Label, region, err)
	}
	if id != "" {
		p.rememberRegion(id, region)
		return id, nil
	}

	// The root device name comes from the AMI rather than a guessed
	// "/dev/xvda": a block-device mapping under the wrong name does not
	// resize the root volume, it silently ATTACHES A SECOND ONE, leaving a
	// box with the AMI's default root size and a spare volume on the bill.
	root, err := rootDeviceName(ctx, client, req.AMI)
	if err != nil {
		return "", fmt.Errorf("compute: %w (region %s)", err, region)
	}

	tags := boxTags(req.Fleet, req.Label)
	// IAM is eventually consistent: a launch issued moments after
	// EnsureProfile created the profile can be refused with "Invalid IAM
	// Instance Profile name". That surfaces as an error rather than a retry
	// loop here — the whole provision walk is re-runnable, and a re-run
	// costs one Describe.
	out, err := client.RunInstances(ctx, &awsec2.RunInstancesInput{
		ImageId:      aws.String(req.AMI),
		InstanceType: ec2types.InstanceType(req.InstanceType),
		MinCount:     aws.Int32(1),
		MaxCount:     aws.Int32(1),
		IamInstanceProfile: &ec2types.IamInstanceProfileSpecification{
			Name: aws.String(req.Profile),
		},
		// IMDSv2 only: the instance profile's credentials are reachable
		// from the box's own metadata service, and IMDSv1's unauthenticated
		// GET is what turns a request-forgery bug in a tenant app into
		// those credentials.
		MetadataOptions: &ec2types.InstanceMetadataOptionsRequest{
			HttpTokens: ec2types.HttpTokensStateRequired,
		},
		BlockDeviceMappings: []ec2types.BlockDeviceMapping{{
			DeviceName: aws.String(root),
			Ebs: &ec2types.EbsBlockDevice{
				VolumeSize:          aws.Int32(int32(req.RootGB)),
				VolumeType:          ec2types.VolumeTypeGp3,
				Encrypted:           aws.Bool(true),
				DeleteOnTermination: aws.Bool(true),
			},
		}},
		UserData: aws.String(base64.StdEncoding.EncodeToString([]byte(req.UserData))),
		// Tagged at launch, not afterwards: a CreateTags that failed after
		// RunInstances succeeded would leave an untagged instance this
		// provisioner can never find again — an orphan on the bill. The
		// volume half makes a stray volume traceable to the fleet too.
		TagSpecifications: []ec2types.TagSpecification{
			{ResourceType: ec2types.ResourceTypeInstance, Tags: tags},
			{ResourceType: ec2types.ResourceTypeVolume, Tags: tags},
		},
	})
	if err != nil {
		return "", fmt.Errorf("compute: launch box %s/%s in %s: %w", req.Fleet, req.Label, region, err)
	}
	if len(out.Instances) == 0 || aws.ToString(out.Instances[0].InstanceId) == "" {
		return "", fmt.Errorf("compute: launch box %s/%s in %s: EC2 reported no instance id", req.Fleet, req.Label, region)
	}
	newID := aws.ToString(out.Instances[0].InstanceId)
	p.rememberRegion(newID, region)
	return newID, nil
}

// findBox answers the id of a live instance carrying the tag pair, or "".
// The NextToken walk matters even though a correct fleet holds one instance
// per label: a truncated first page read as "absent" would launch a second
// box for the same label and bill the member for both.
func findBox(ctx context.Context, client ec2API, fleet, label string) (string, error) {
	var token *string
	for {
		out, err := client.DescribeInstances(ctx, &awsec2.DescribeInstancesInput{
			Filters:   boxFilters(fleet, label),
			NextToken: token,
		})
		if err != nil {
			return "", err
		}
		for _, r := range out.Reservations {
			for _, inst := range r.Instances {
				if id := aws.ToString(inst.InstanceId); id != "" {
					return id, nil
				}
			}
		}
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			return "", nil
		}
		token = out.NextToken
	}
}

// rootDeviceName answers the AMI's own root device name.
func rootDeviceName(ctx context.Context, client ec2API, ami string) (string, error) {
	out, err := client.DescribeImages(ctx, &awsec2.DescribeImagesInput{ImageIds: []string{ami}})
	if err != nil {
		return "", fmt.Errorf("describe AMI %q: %w", ami, err)
	}
	if len(out.Images) == 0 {
		return "", fmt.Errorf("AMI %q is not visible to this account here — catalog AMIs are pinned per region", ami)
	}
	name := aws.ToString(out.Images[0].RootDeviceName)
	if name == "" {
		return "", fmt.Errorf("AMI %q reports no root device name", ami)
	}
	return name, nil
}

// DescribeBox answers the instance's lifecycle state, or "absent".
//
// EC2's state names are a superset of the four the interface names, and they
// pass through as they are: flattening "stopping"/"stopped"/"shutting-down"
// into "terminated" would tell a caller a box that still exists (and still
// bills) is gone. An id EC2 no longer knows, or an empty answer, is
// "absent".
func (p *awsProvisioner) DescribeBox(ctx context.Context, cloudID string) (string, error) {
	if cloudID == "" {
		return "", errors.New("compute: DescribeBox needs a cloud id")
	}
	client, err := p.ec2For(ctx, p.regionFor(cloudID))
	if err != nil {
		return "", err
	}
	out, err := client.DescribeInstances(ctx, &awsec2.DescribeInstancesInput{
		InstanceIds: []string{cloudID},
	})
	if err != nil {
		if isInstanceNotFound(err) {
			return "absent", nil
		}
		return "", fmt.Errorf("compute: describe box %q: %w", cloudID, err)
	}
	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			if inst.State != nil && inst.State.Name != "" {
				return string(inst.State.Name), nil
			}
		}
	}
	return "absent", nil
}

// TerminateBox terminates the instance. Absent (EC2 has aged the id out) and
// already-leaving (IncorrectInstanceState) are both success — the terminate
// walk is re-run to repair, and a second pass must not fail. Anything else,
// an authorization refusal above all, propagates: an instance that was NOT
// terminated is an instance still billing the operator.
func (p *awsProvisioner) TerminateBox(ctx context.Context, cloudID string) error {
	if cloudID == "" {
		return errors.New("compute: TerminateBox needs a cloud id")
	}
	client, err := p.ec2For(ctx, p.regionFor(cloudID))
	if err != nil {
		return err
	}
	if _, err := client.TerminateInstances(ctx, &awsec2.TerminateInstancesInput{
		InstanceIds: []string{cloudID},
	}); err != nil {
		if isInstanceNotFound(err) || isIncorrectInstanceState(err) {
			return nil
		}
		return fmt.Errorf("compute: terminate box %q: %w", cloudID, err)
	}
	return nil
}

// ---- IAM ----------------------------------------------------------------

// EnsureProfile creates the fleet's role, its inline bucket-scoped policy,
// its instance profile, and the binding between them — each step tolerant of
// its own "already exists", so the walk is re-runnable after a failure at
// any point. The inline policy is written unconditionally on every call:
// PutRolePolicy is a wholesale overwrite, which is what repairs a scope that
// drifted (a hand-edited policy, an interrupted earlier walk).
func (p *awsProvisioner) EnsureProfile(ctx context.Context, fleet, bucketARN string) (string, error) {
	if fleet == "" {
		return "", errors.New("compute: EnsureProfile needs a fleet")
	}
	if bucketARN == "" {
		// An unscoped role is the one thing this must never create: the
		// policy document IS the boundary between one customer's data and
		// the next.
		return "", fmt.Errorf("compute: EnsureProfile %s needs the fleet bucket ARN", fleet)
	}
	name := profileName(fleet)

	if _, err := p.iam.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName:                 aws.String(name),
		AssumeRolePolicyDocument: aws.String(trustPolicyJSON()),
		Description:              aws.String("CARLOS managed fleet " + fleet),
	}); err != nil && !isEntityAlreadyExists(err) {
		return "", fmt.Errorf("compute: create role %q: %w", name, err)
	}

	if _, err := p.iam.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
		RoleName:       aws.String(name),
		PolicyName:     aws.String(policyName),
		PolicyDocument: aws.String(fleetPolicyJSON(bucketARN)),
	}); err != nil {
		return "", fmt.Errorf("compute: put policy on role %q: %w", name, err)
	}

	if _, err := p.iam.CreateInstanceProfile(ctx, &iam.CreateInstanceProfileInput{
		InstanceProfileName: aws.String(name),
	}); err != nil && !isEntityAlreadyExists(err) {
		return "", fmt.Errorf("compute: create instance profile %q: %w", name, err)
	}

	if _, err := p.iam.AddRoleToInstanceProfile(ctx, &iam.AddRoleToInstanceProfileInput{
		InstanceProfileName: aws.String(name),
		RoleName:            aws.String(name),
	}); err != nil {
		// An instance profile holds at most one role, so IAM answers
		// LimitExceeded both for "your role is already on it" (the re-run,
		// a success) and for "someone else's role is on it" (a conflict
		// that would hand this fleet's boxes a scope nobody here wrote).
		// Look, rather than swallow the code.
		if !isLimitExceeded(err) {
			return "", fmt.Errorf("compute: add role %q to instance profile: %w", name, err)
		}
		if err := p.confirmProfileRole(ctx, name); err != nil {
			return "", err
		}
	}
	return name, nil
}

// confirmProfileRole checks the instance profile already carries this
// fleet's own role.
func (p *awsProvisioner) confirmProfileRole(ctx context.Context, name string) error {
	out, err := p.iam.GetInstanceProfile(ctx, &iam.GetInstanceProfileInput{
		InstanceProfileName: aws.String(name),
	})
	if err != nil {
		return fmt.Errorf("compute: read instance profile %q: %w", name, err)
	}
	if out.InstanceProfile != nil {
		for _, r := range out.InstanceProfile.Roles {
			if aws.ToString(r.RoleName) == name {
				return nil
			}
		}
	}
	return fmt.Errorf("compute: instance profile %q already carries a different role — refusing to reuse it", name)
}

// DeleteProfile removes the fleet's instance profile and role, walking the
// creation order backwards because IAM refuses each delete while the next
// thing still references it. Absent at any step is success: the teardown is
// re-run to repair, including a bare re-run against a fleet already fully
// deleted. A DeleteConflict (something still uses the role) is NOT absent
// and propagates.
func (p *awsProvisioner) DeleteProfile(ctx context.Context, fleet string) error {
	if fleet == "" {
		// "carlos-fleet-" is the prefix of every fleet's role; a blank
		// fleet would aim this walk at a name no fleet owns.
		return errors.New("compute: DeleteProfile needs a fleet")
	}
	name := profileName(fleet)

	if _, err := p.iam.RemoveRoleFromInstanceProfile(ctx, &iam.RemoveRoleFromInstanceProfileInput{
		InstanceProfileName: aws.String(name),
		RoleName:            aws.String(name),
	}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("compute: remove role from instance profile %q: %w", name, err)
	}
	if _, err := p.iam.DeleteInstanceProfile(ctx, &iam.DeleteInstanceProfileInput{
		InstanceProfileName: aws.String(name),
	}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("compute: delete instance profile %q: %w", name, err)
	}
	if _, err := p.iam.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{
		RoleName:   aws.String(name),
		PolicyName: aws.String(policyName),
	}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("compute: delete policy on role %q: %w", name, err)
	}
	if _, err := p.iam.DeleteRole(ctx, &iam.DeleteRoleInput{
		RoleName: aws.String(name),
	}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("compute: delete role %q: %w", name, err)
	}
	return nil
}
