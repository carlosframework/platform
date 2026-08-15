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
	"regexp"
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
//
// Fleet and label are ASSUMED to match ^[a-z0-9-]{1,32}$ — the registry
// validates them before any of this runs, and this package deliberately
// takes no dependency on it to re-check. The assumption is load-bearing in
// two places: the fleet name becomes an IAM role name (carlos-fleet-<fleet>,
// where an illegal character surfaces as an IAM error about a name the
// member never typed), and both become EC2 tag VALUES that the identity
// lookup then filters on exactly.
const (
	tagFleet = "carlos:managed-fleet"
	tagLabel = "carlos:box-label"
)

// maxRootGB is gp3's own ceiling per volume.
const maxRootGB = 16384

// maxUserDataBytes is EC2's own ceiling on user-data, measured BEFORE
// base64 (which inflates by a third). Over it, RunInstances refuses the
// whole launch.
const maxUserDataBytes = 16384

// bucketARNPattern is the only shape EnsureProfile will scope a role to: a
// concrete S3 bucket ARN. No wildcard, no bare bucket name, no path suffix —
// this string IS the boundary between one customer's data and the next, and
// "arn:aws:s3:::*" reads as a perfectly good ARN to IAM.
var bucketARNPattern = regexp.MustCompile(`^arn:aws:s3:::[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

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
	UpdateAssumeRolePolicy(ctx context.Context, in *iam.UpdateAssumeRolePolicyInput, optFns ...func(*iam.Options)) (*iam.UpdateAssumeRolePolicyOutput, error)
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
// IAM is global, so one client covers every fleet. EC2 is regional and every
// verb carries its own region (the catalog row's, recorded on the console's
// box record), so EC2 clients are built per region and cached — the
// S3ClientFor pattern from objstore, with a cache because the region is
// chosen per call rather than at construction.
type awsProvisioner struct {
	// region is the ambient region (AWS_REGION / the box's own). It is only
	// a fallback for a caller that passed none.
	region string
	iam    iamAPI

	mu   sync.Mutex
	ec2s map[string]ec2API // region -> client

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
		region: cfg.Region,
		iam:    iam.NewFromConfig(cfg),
		ec2s:   map[string]ec2API{},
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

// regionOr answers the caller's region, falling back to the ambient one when
// the caller passed none. An EC2 id is not routable on its own, so the
// caller's region is the authority: guessing would aim a terminate at the
// wrong estate, where an absent id reads as success.
func (p *awsProvisioner) regionOr(region string) string {
	if region != "" {
		return region
	}
	return p.region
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

// fleetFilters is boxFilters minus the label: every non-terminated instance
// carrying this fleet's tag, whatever its label — the retention reap's
// defensive sweep. Same state set as boxFilters, and for the same reason: a
// stopping/stopped box still exists and still bills, so it must block a reap.
func fleetFilters(fleet string) []ec2types.Filter {
	return []ec2types.Filter{
		{Name: aws.String("tag:" + tagFleet), Values: []string{fleet}},
		{Name: aws.String("instance-state-name"), Values: []string{"pending", "running", "stopping", "stopped"}},
	}
}

// ListBoxes answers every non-terminated instance id carrying the fleet tag in
// region — the reap's "is anything still running here" check. The NextToken
// walk matters: a truncated first page read as "nothing here" would let the
// reap delete a fleet's role out from under a still-running box.
func (p *awsProvisioner) ListBoxes(ctx context.Context, region, fleet string) ([]string, error) {
	if fleet == "" {
		return nil, errors.New("compute: ListBoxes needs a fleet")
	}
	client, err := p.ec2For(ctx, p.regionOr(region))
	if err != nil {
		return nil, err
	}
	var ids []string
	var token *string
	for {
		out, err := client.DescribeInstances(ctx, &awsec2.DescribeInstancesInput{
			Filters:   fleetFilters(fleet),
			NextToken: token,
		})
		if err != nil {
			return nil, fmt.Errorf("compute: list boxes for fleet %q in %s: %w", fleet, p.regionOr(region), err)
		}
		for _, r := range out.Reservations {
			for _, inst := range r.Instances {
				if id := aws.ToString(inst.InstanceId); id != "" {
					ids = append(ids, id)
				}
			}
		}
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			return ids, nil
		}
		token = out.NextToken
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
	case len(req.UserData) > maxUserDataBytes:
		// Refused here, by name, rather than as EC2's own complaint about a
		// launch nobody can tie back to the cloud-init builder.
		return "", fmt.Errorf("compute: EnsureBox %s/%s UserData is %d bytes, over EC2's %d-byte limit", req.Fleet, req.Label, len(req.UserData), maxUserDataBytes)
	}
	region := p.regionOr(req.Region)
	client, err := p.ec2For(ctx, region)
	if err != nil {
		return "", err
	}

	id, err := findBox(ctx, client, req.Fleet, req.Label)
	if err != nil {
		return "", fmt.Errorf("compute: look up box %s/%s in %s: %w", req.Fleet, req.Label, region, err)
	}
	if id != "" {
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
	return aws.ToString(out.Instances[0].InstanceId), nil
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

// tagValue answers the value of key among tags, or "".
func tagValue(tags []ec2types.Tag, key string) string {
	for _, t := range tags {
		if aws.ToString(t.Key) == key {
			return aws.ToString(t.Value)
		}
	}
	return ""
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
func (p *awsProvisioner) DescribeBox(ctx context.Context, region, cloudID string) (string, error) {
	if cloudID == "" {
		return "", errors.New("compute: DescribeBox needs a cloud id")
	}
	client, err := p.ec2For(ctx, p.regionOr(region))
	if err != nil {
		return "", err
	}
	inst, err := describeByID(ctx, client, cloudID)
	if err != nil {
		return "", fmt.Errorf("compute: describe box %q: %w", cloudID, err)
	}
	if inst == nil || inst.State == nil || inst.State.Name == "" {
		return "absent", nil
	}
	return string(inst.State.Name), nil
}

// describeByID answers the instance with this id, nil if EC2 does not know
// it (or no longer does — a terminated instance ages out after about an
// hour). Only a real failure returns an error.
func describeByID(ctx context.Context, client ec2API, cloudID string) (*ec2types.Instance, error) {
	out, err := client.DescribeInstances(ctx, &awsec2.DescribeInstancesInput{
		InstanceIds: []string{cloudID},
	})
	if err != nil {
		if isInstanceNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	for _, r := range out.Reservations {
		for i := range r.Instances {
			if aws.ToString(r.Instances[i].InstanceId) == cloudID {
				return &r.Instances[i], nil
			}
		}
	}
	return nil, nil
}

// TerminateBox terminates the instance. Absent (EC2 has aged the id out) and
// already-leaving (IncorrectInstanceState) are both success — the terminate
// walk is re-run to repair, and a second pass must not fail. Anything else,
// an authorization refusal above all, propagates: an instance that was NOT
// terminated is an instance still billing the operator.
//
// The pre-flight makes this verb as identity-driven as EnsureBox: an id that
// EXISTS but does not carry carlos:managed-fleet=<fleet> is refused outright.
// A cloud id reaching here from a stale or mismatched record — the console's
// own row, a re-used id, an operator's paste — must not be able to destroy
// an instance this fleet does not own, and "not ours" is the one shape that
// must never be swallowed as idempotent success.
func (p *awsProvisioner) TerminateBox(ctx context.Context, fleet, region, cloudID string) error {
	if fleet == "" {
		return errors.New("compute: TerminateBox needs the fleet that owns the box")
	}
	if cloudID == "" {
		return errors.New("compute: TerminateBox needs a cloud id")
	}
	client, err := p.ec2For(ctx, p.regionOr(region))
	if err != nil {
		return err
	}
	inst, err := describeByID(ctx, client, cloudID)
	if err != nil {
		return fmt.Errorf("compute: check box %q before terminating: %w", cloudID, err)
	}
	if inst == nil {
		return nil // absent — already gone, or never here
	}
	if got := tagValue(inst.Tags, tagFleet); got != fleet {
		return fmt.Errorf("compute: refusing to terminate %q: it carries %s=%q, not %q", cloudID, tagFleet, got, fleet)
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
	if !bucketARNPattern.MatchString(bucketARN) {
		// A wildcard or bare name here would be a legal-looking ARN that
		// grants every bucket in the account — checked because the caller
		// composes this string, and a composition bug is silent otherwise.
		return "", fmt.Errorf("compute: EnsureProfile %s: %q is not a concrete S3 bucket ARN (arn:aws:s3:::<bucket>, no wildcards)", fleet, bucketARN)
	}
	name := profileName(fleet)

	if _, err := p.iam.CreateRole(ctx, &iam.CreateRoleInput{
		RoleName:                 aws.String(name),
		AssumeRolePolicyDocument: aws.String(trustPolicyJSON()),
		Description:              aws.String("CARLOS managed fleet " + fleet),
	}); err != nil && !isEntityAlreadyExists(err) {
		return "", fmt.Errorf("compute: create role %q: %w", name, err)
	}

	// The trust document is rewritten unconditionally, for the same reason
	// PutRolePolicy below is: on the already-exists path CreateRole's
	// document was DISCARDED, so a role created out of band (or by an older
	// build, or hand-edited) would be adopted with whatever trust it has —
	// and then handed this fleet's bucket policy. UpdateAssumeRolePolicy is
	// a wholesale overwrite, so it repairs that instead of inheriting it.
	if _, err := p.iam.UpdateAssumeRolePolicy(ctx, &iam.UpdateAssumeRolePolicyInput{
		RoleName:       aws.String(name),
		PolicyDocument: aws.String(trustPolicyJSON()),
	}); err != nil {
		return "", fmt.Errorf("compute: set trust policy on role %q: %w", name, err)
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
		// that would hand this fleet's boxes a scope nobody here wrote);
		// EntityAlreadyExists is the same re-run answer in the shape IAM
		// uses when it recognises the pairing rather than counting it.
		// Both are ambiguous, so both are looked at rather than swallowed.
		if !isLimitExceeded(err) && !isEntityAlreadyExists(err) {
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
	if out.InstanceProfile == nil {
		return fmt.Errorf("compute: instance profile %q: IAM answered with no profile — cannot confirm it carries role %q", name, name)
	}
	var found []string
	for _, r := range out.InstanceProfile.Roles {
		roleName := aws.ToString(r.RoleName)
		if roleName == name {
			return nil
		}
		found = append(found, roleName)
	}
	// Naming what IS on the profile is the difference between an operator
	// who can act on this and one who has to go read IAM by hand.
	if len(found) == 0 {
		return fmt.Errorf("compute: instance profile %q carries no role, and adding %q was refused — refusing to launch against it", name, name)
	}
	return fmt.Errorf("compute: instance profile %q already carries role(s) %v, not %q — refusing to reuse it", name, found, name)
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
