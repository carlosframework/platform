package awsmanaged

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/compute"
)

// errAmbiguous marks every answer that proves nothing: a failed or partial
// read, an unexpected shape, or a write whose outcome is unknown. It is never
// absence (os.ErrNotExist), a rejection or a conflict. Errors carry fixed
// text only: AWS messages can echo the request, user data included.
var errAmbiguous = errors.New("cloud state is uncertain")

// errNotFound is EC2's InvalidInstanceID.NotFound for one exact ID. Only
// Lookup turns it into os.ErrNotExist; every other caller treats it as
// ambiguity.
var errNotFound = errors.New("instance not found")

const (
	tagDeployment = "carlos:deployment"
	tagFleet      = "carlos:fleet"
	tagLabel      = "carlos:label"
	tagOperation  = "carlos:operation"

	maxUserData       = 16 << 10
	maxRootGB         = 16384 // gp3's largest volume, GiB
	maxSecurityGroups = 16
	maxDescribePages  = 100
)

// launchRejections are the RunInstances codes that prove this request had
// no side effect. The worker still releases quota only on a first dispatch.
var launchRejections = map[string]bool{
	"InvalidAMIID.Malformed": true, "InvalidSubnetID.NotFound": true, "InvalidGroup.NotFound": true,
	"InvalidParameterValue": true, "Unsupported": true, "UnauthorizedOperation": true,
	"InsufficientInstanceCapacity": true, "InstanceLimitExceeded": true,
}

var (
	accountRE  = regexp.MustCompile(`^[0-9]{12}$`)
	regionRE   = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	instanceRE = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)
	imageRE    = regexp.MustCompile(`^ami-([0-9a-f]{8}|[0-9a-f]{17})$`)
	subnetRE   = regexp.MustCompile(`^subnet-([0-9a-f]{8}|[0-9a-f]{17})$`)
	groupRE    = regexp.MustCompile(`^sg-([0-9a-f]{8}|[0-9a-f]{17})$`)
	tokenRE    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	tagValueRE = regexp.MustCompile(`^[A-Za-z0-9._:/=+@-]{1,256}$`)
)

// armTypeRE and armFamilies repeat the console's admission allowlist
// (internal/console/managedconfig.go). The adapter checks the frozen shape
// again because it is the last code before money is spent.
var armTypeRE = regexp.MustCompile(`^([a-z]+[0-9]+(?:g|gd|gn|gen))\.(nano|micro|small|medium|large|xlarge|(?:2|4|8|12|16|24|32|48|64|96|112)xlarge|metal)$`)
var armFamilies = map[string]bool{
	"t4g": true,
	"m6g": true, "m6gd": true, "m7g": true, "m7gd": true, "m8g": true,
	"c6g": true, "c6gd": true, "c6gn": true, "c7g": true, "c7gd": true, "c7gn": true, "c8g": true,
	"r6g": true, "r6gd": true, "r7g": true, "r7gd": true, "r8g": true,
	"x2gd": true, "im4gn": true, "is4gen": true, "i4g": true,
}

// ComputeConfig names the deployment whose instances this adapter owns, the
// AWS account they must belong to, and every region it may use.
type ComputeConfig struct {
	Deployment, AccountID string
	Regions               []string
}

// Compute is compute.Provisioner on EC2. Every call names its region and
// only reaches that region's client; nothing falls back to a default.
type Compute struct {
	deployment, account string
	clients             map[string]ec2API
}

var _ compute.Provisioner = (*Compute)(nil)

// NewCompute loads one EC2 client per configured region through rootaws.
func NewCompute(ctx context.Context, cfg ComputeConfig) (*Compute, error) {
	return loadCompute(ctx, cfg)
}

func loadCompute(ctx context.Context, cfg ComputeConfig, opts ...func(*awsconfig.LoadOptions) error) (*Compute, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	clients := make(map[string]ec2API, len(cfg.Regions))
	for _, region := range cfg.Regions {
		api, err := loadEC2(ctx, region, opts...)
		if err != nil {
			return nil, err
		}
		clients[region] = api
	}
	return newCompute(cfg, clients)
}

// newCompute copies cfg and keeps exactly one client per configured region.
func newCompute(cfg ComputeConfig, clients map[string]ec2API) (*Compute, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	c := &Compute{deployment: cfg.Deployment, account: cfg.AccountID, clients: make(map[string]ec2API, len(cfg.Regions))}
	for _, region := range cfg.Regions {
		api := clients[region]
		if api == nil {
			return nil, fmt.Errorf("awsmanaged: no EC2 client for region %s", region)
		}
		c.clients[region] = api
	}
	return c, nil
}

func validateConfig(cfg ComputeConfig) error {
	if !tagValueRE.MatchString(cfg.Deployment) {
		return errors.New("awsmanaged: deployment name is not a valid tag value")
	}
	if !accountRE.MatchString(cfg.AccountID) {
		return errors.New("awsmanaged: AWS account ID must be 12 digits")
	}
	if len(cfg.Regions) == 0 {
		return errors.New("awsmanaged: configure at least one region")
	}
	seen := map[string]bool{}
	for _, region := range cfg.Regions {
		if !regionRE.MatchString(region) || seen[region] {
			return errors.New("awsmanaged: regions must be distinct AWS region names")
		}
		seen[region] = true
	}
	return nil
}

func (c *Compute) client(region string) (ec2API, error) {
	if api := c.clients[region]; api != nil && regionRE.MatchString(region) {
		return api, nil
	}
	return nil, errors.New("awsmanaged: region is not configured")
}

func inRegion(region string) func(*ec2.Options) {
	return func(o *ec2.Options) { o.Region = region }
}

// singleAttempt keeps the SDK from re-sending a write: each worker attempt
// must be exactly one request, or its evidence means nothing.
func singleAttempt(o *ec2.Options) { o.RetryMaxAttempts = 1 }

func uncertain(ctx context.Context, what string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("awsmanaged: %s: %w: %w", what, errAmbiguous, err)
	}
	return fmt.Errorf("awsmanaged: %s: %w", what, errAmbiguous)
}

// notSent marks a failure that provably precedes the RunInstances dispatch:
// this call launched nothing, whatever the failed read would have said.
func notSent(ctx context.Context, what string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("awsmanaged: %s: %w: %w", what, compute.ErrLaunchNotSent, err)
	}
	return fmt.Errorf("awsmanaged: %s: %w", what, compute.ErrLaunchNotSent)
}

// rejected is a definitive refusal that says why in provider-neutral terms.
// detail is a fixed adapter string or an EC2 error code, never the
// provider's message, which can echo the request.
func rejected(reason compute.LaunchReason, detail string) error {
	return fmt.Errorf("awsmanaged: %s: %w", detail, compute.LaunchRejection{Reason: reason})
}

// launchReasonFor maps a RunInstances rejection code to its provider-neutral
// reason. It names no new rejection: launchRejections alone decides that.
func launchReasonFor(code string) compute.LaunchReason {
	switch code {
	case "InsufficientInstanceCapacity":
		return compute.LaunchReasonCapacity
	case "InstanceLimitExceeded":
		return compute.LaunchReasonInstanceLimit
	case "InvalidAMIID.Malformed", "InvalidSubnetID.NotFound", "InvalidGroup.NotFound", "InvalidParameterValue", "Unsupported", "UnauthorizedOperation":
		return compute.LaunchReasonSettings
	}
	return compute.LaunchReasonOther
}

func mismatch(what string) error {
	return fmt.Errorf("awsmanaged: %s: %w", what, compute.ErrIdentityMismatch)
}

func apiCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func (c *Compute) ownIdentity(id compute.Identity) bool {
	for _, v := range []string{id.Deployment, id.Fleet, id.Label, id.Operation} {
		if !tagValueRE.MatchString(v) {
			return false
		}
	}
	return id.Deployment == c.deployment
}

func identityTagList(id compute.Identity) []types.Tag {
	return []types.Tag{
		{Key: aws.String(tagDeployment), Value: aws.String(id.Deployment)},
		{Key: aws.String(tagFleet), Value: aws.String(id.Fleet)},
		{Key: aws.String(tagLabel), Value: aws.String(id.Label)},
		{Key: aws.String(tagOperation), Value: aws.String(id.Operation)},
	}
}

// Launch sends one RunInstances for the frozen spec. The request is built
// from s and the pinned image's own root device name alone, so a retry or a
// restarted console sends the same bytes under the same ClientToken.
func (c *Compute) Launch(ctx context.Context, s compute.LaunchSpec) (compute.Instance, error) {
	api, err := c.validateLaunch(s)
	if err != nil {
		return compute.Instance{}, err
	}
	root, err := rootDevice(ctx, api, s)
	if err != nil {
		return compute.Instance{}, err
	}
	out, err := api.RunInstances(ctx, launchInput(s, root), inRegion(s.Region), singleAttempt)
	if err != nil {
		code := apiCode(err)
		switch {
		case code == "IdempotentParameterMismatch":
			return compute.Instance{}, fmt.Errorf("awsmanaged: client token was used with other parameters: %w", compute.ErrLaunchConflict)
		case launchRejections[code]:
			return compute.Instance{}, rejected(launchReasonFor(code), code)
		}
		return compute.Instance{}, uncertain(ctx, "launch")
	}
	if out == nil || len(out.Instances) != 1 {
		return compute.Instance{}, uncertain(ctx, "launch answer")
	}
	o, err := c.observe(s.Region, out.OwnerId, out.Instances[0])
	if err != nil {
		return compute.Instance{}, uncertain(ctx, "launch answer")
	}
	// The tags travel in the launch request itself, so an answer that omits
	// them all still names the requested identity. Any tag it does carry
	// must agree with the request.
	switch {
	case o.present == 0 && !o.dup:
		o.inst.Identity = s.Identity
	case o.dup || o.inst.Identity != s.Identity:
		return compute.Instance{}, uncertain(ctx, "launch answer")
	}
	return o.inst, nil
}

func (c *Compute) validateLaunch(s compute.LaunchSpec) (ec2API, error) {
	if !c.ownIdentity(s.Identity) {
		return nil, rejected(compute.LaunchReasonSettings, "launch identity is invalid")
	}
	api, err := c.client(s.Region)
	if err != nil {
		return nil, rejected(compute.LaunchReasonSettings, "region is not configured")
	}
	if m := armTypeRE.FindStringSubmatch(s.InstanceType); m == nil || !armFamilies[m[1]] {
		return nil, rejected(compute.LaunchReasonSettings, "instance type is not an approved ARM type")
	}
	if !imageRE.MatchString(s.Image) || !subnetRE.MatchString(s.Subnet) {
		return nil, rejected(compute.LaunchReasonSettings, "image or subnet ID is invalid")
	}
	if len(s.SecurityGroups) == 0 || len(s.SecurityGroups) > maxSecurityGroups {
		return nil, rejected(compute.LaunchReasonSettings, "security groups are missing or too many")
	}
	seen := map[string]bool{}
	for _, g := range s.SecurityGroups {
		if !groupRE.MatchString(g) || seen[g] {
			return nil, rejected(compute.LaunchReasonSettings, "security group IDs are invalid")
		}
		seen[g] = true
	}
	if s.RootGB <= 0 || s.RootGB > maxRootGB {
		return nil, rejected(compute.LaunchReasonSettings, "root disk size is out of range")
	}
	if len(s.UserData) == 0 || len(s.UserData) > maxUserData {
		return nil, rejected(compute.LaunchReasonSettings, "user data is empty or longer than 16 KiB")
	}
	if !tokenRE.MatchString(s.ClientToken) {
		return nil, rejected(compute.LaunchReasonSettings, "client token is invalid")
	}
	return api, nil
}

// rootDevice describes the exact image and returns its root device name. It
// refuses anything but an available arm64 EBS image with one root mapping no
// larger than the requested disk. It runs before RunInstances is sent, so a
// failed or unreadable answer is compute.ErrLaunchNotSent, never ambiguity.
func rootDevice(ctx context.Context, api ec2API, s compute.LaunchSpec) (string, error) {
	out, err := api.DescribeImages(ctx, &ec2.DescribeImagesInput{ImageIds: []string{s.Image}}, inRegion(s.Region))
	if err != nil {
		switch apiCode(err) {
		case "InvalidAMIID.NotFound", "InvalidAMIID.Malformed", "InvalidAMIID.Unavailable":
			return "", rejected(compute.LaunchReasonSettings, "image is not available")
		}
		return "", notSent(ctx, "describe image")
	}
	if out == nil || aws.ToString(out.NextToken) != "" || len(out.Images) != 1 || aws.ToString(out.Images[0].ImageId) != s.Image {
		return "", notSent(ctx, "describe image answer")
	}
	img := out.Images[0]
	if img.Architecture != types.ArchitectureValuesArm64 || img.State != types.ImageStateAvailable || img.RootDeviceType != types.DeviceTypeEbs {
		return "", rejected(compute.LaunchReasonSettings, "image is not an available arm64 EBS image")
	}
	root := aws.ToString(img.RootDeviceName)
	if root == "" || len(img.BlockDeviceMappings) != 1 {
		return "", rejected(compute.LaunchReasonSettings, "image block device mappings are not supported")
	}
	m := img.BlockDeviceMappings[0]
	if aws.ToString(m.DeviceName) != root || m.Ebs == nil || aws.ToInt32(m.Ebs.VolumeSize) <= 0 || m.VirtualName != nil || m.NoDevice != nil {
		return "", rejected(compute.LaunchReasonSettings, "image block device mappings are not supported")
	}
	if int(aws.ToInt32(m.Ebs.VolumeSize)) > s.RootGB {
		return "", rejected(compute.LaunchReasonSettings, "root disk is smaller than the image")
	}
	return root, nil
}

func launchInput(s compute.LaunchSpec, root string) *ec2.RunInstancesInput {
	return &ec2.RunInstancesInput{
		ImageId: aws.String(s.Image), InstanceType: types.InstanceType(s.InstanceType),
		MinCount: aws.Int32(1), MaxCount: aws.Int32(1), ClientToken: aws.String(s.ClientToken),
		UserData: aws.String(base64.StdEncoding.EncodeToString([]byte(s.UserData))),
		BlockDeviceMappings: []types.BlockDeviceMapping{{DeviceName: aws.String(root), Ebs: &types.EbsBlockDevice{
			VolumeSize: aws.Int32(int32(s.RootGB)), VolumeType: types.VolumeTypeGp3, Encrypted: aws.Bool(true), DeleteOnTermination: aws.Bool(true),
		}}},
		MetadataOptions: &types.InstanceMetadataOptionsRequest{
			HttpEndpoint: types.InstanceMetadataEndpointStateEnabled, HttpTokens: types.HttpTokensStateRequired, HttpPutResponseHopLimit: aws.Int32(1),
		},
		NetworkInterfaces: []types.InstanceNetworkInterfaceSpecification{{
			DeviceIndex: aws.Int32(0), SubnetId: aws.String(s.Subnet), Groups: slices.Clone(s.SecurityGroups),
			AssociatePublicIpAddress: aws.Bool(true), DeleteOnTermination: aws.Bool(true),
		}},
		TagSpecifications: []types.TagSpecification{
			{ResourceType: types.ResourceTypeInstance, Tags: identityTagList(s.Identity)},
			{ResourceType: types.ResourceTypeVolume, Tags: identityTagList(s.Identity)},
		},
	}
}

// instanceStates maps every EC2 state; an unlisted one is a malformed answer.
var instanceStates = map[types.InstanceStateName]compute.State{
	types.InstanceStateNamePending: compute.StatePending, types.InstanceStateNameRunning: compute.StateRunning,
	types.InstanceStateNameStopping: compute.StateStopping, types.InstanceStateNameStopped: compute.StateStopped,
	types.InstanceStateNameShuttingDown: compute.StateShuttingDown, types.InstanceStateNameTerminated: compute.StateTerminated,
}

// observed is one validated instance. present counts identity tag keys and
// dup marks a key seen twice; callers decide what an incomplete identity
// means for them.
type observed struct {
	inst    compute.Instance
	present int
	dup     bool
}

func (c *Compute) observe(region string, owner *string, in types.Instance) (observed, error) {
	id := aws.ToString(in.InstanceId)
	if aws.ToString(owner) != c.account || !instanceRE.MatchString(id) || in.State == nil || in.Placement == nil {
		return observed{}, errAmbiguous
	}
	state, ok := instanceStates[in.State.Name]
	if !ok {
		return observed{}, errAmbiguous
	}
	zone, ok := strings.CutPrefix(aws.ToString(in.Placement.AvailabilityZone), region)
	if !ok || zone == "" || !(zone[0] == '-' || zone[0] >= 'a' && zone[0] <= 'z') {
		return observed{}, errAmbiguous
	}
	o := observed{inst: compute.Instance{CloudID: id, Region: region, State: state, LaunchedAt: aws.ToTime(in.LaunchTime)}}
	seen := map[string]bool{}
	for _, tag := range in.Tags {
		key := aws.ToString(tag.Key)
		var field *string
		switch key {
		case tagDeployment:
			field = &o.inst.Identity.Deployment
		case tagFleet:
			field = &o.inst.Identity.Fleet
		case tagLabel:
			field = &o.inst.Identity.Label
		case tagOperation:
			field = &o.inst.Identity.Operation
		default:
			continue
		}
		if seen[key] {
			o.dup = true
			continue
		}
		seen[key] = true
		o.present++
		*field = aws.ToString(tag.Value)
	}
	return o, nil
}

// describeAll reads every page of one DescribeInstances query or fails as a
// whole: a partial listing could hide the instance that matters. A NotFound
// for a single exact ID comes back as errNotFound.
func (c *Compute) describeAll(ctx context.Context, api ec2API, region string, query ec2.DescribeInstancesInput) ([]observed, error) {
	var out []observed
	ids := map[string]bool{}
	tokens := map[string]bool{}
	for pages := 0; ; pages++ {
		if pages == maxDescribePages {
			return nil, uncertain(ctx, "describe instances: too many pages")
		}
		in := query
		page, err := api.DescribeInstances(ctx, &in, inRegion(region))
		if err != nil {
			if apiCode(err) == "InvalidInstanceID.NotFound" && len(query.InstanceIds) == 1 && len(query.Filters) == 0 && pages == 0 {
				return nil, errNotFound
			}
			return nil, uncertain(ctx, "describe instances")
		}
		if page == nil {
			return nil, uncertain(ctx, "describe instances answer")
		}
		for _, r := range page.Reservations {
			// Each reservation is checked on its own, so one with no
			// instance cannot slip past the owner check.
			if aws.ToString(r.OwnerId) != c.account || len(r.Instances) == 0 {
				return nil, uncertain(ctx, "describe instances answer")
			}
			for _, inst := range r.Instances {
				o, err := c.observe(region, r.OwnerId, inst)
				if err != nil || ids[o.inst.CloudID] {
					return nil, uncertain(ctx, "describe instances answer")
				}
				ids[o.inst.CloudID] = true
				out = append(out, o)
			}
		}
		next := aws.ToString(page.NextToken)
		if next == "" {
			return out, nil
		}
		if tokens[next] {
			return nil, uncertain(ctx, "describe instances: repeated page token")
		}
		tokens[next] = true
		query.NextToken = aws.String(next)
	}
}

func instances(found []observed) []compute.Instance {
	var out []compute.Instance
	for _, o := range found {
		out = append(out, o.inst)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CloudID < out[j].CloudID })
	return out
}

// Find lists every instance carrying all four identity tags in region,
// terminated ones included. An empty answer is not proof of anything.
func (c *Compute) Find(ctx context.Context, region string, id compute.Identity) ([]compute.Instance, error) {
	api, err := c.client(region)
	if err != nil {
		return nil, err
	}
	if !c.ownIdentity(id) {
		return nil, errors.New("awsmanaged: find identity is invalid")
	}
	var filters []types.Filter
	for _, tag := range identityTagList(id) {
		filters = append(filters, types.Filter{Name: aws.String("tag:" + aws.ToString(tag.Key)), Values: []string{aws.ToString(tag.Value)}})
	}
	found, err := c.describeAll(ctx, api, region, ec2.DescribeInstancesInput{Filters: filters})
	if err != nil {
		return nil, err
	}
	for _, o := range found {
		if o.dup || o.inst.Identity != id {
			return nil, uncertain(ctx, "find answer")
		}
	}
	return instances(found), nil
}

// exact describes one cloud ID with no tag filter.
func (c *Compute) exact(ctx context.Context, api ec2API, region, cloudID string) (observed, error) {
	found, err := c.describeAll(ctx, api, region, ec2.DescribeInstancesInput{InstanceIds: []string{cloudID}})
	if err != nil {
		return observed{}, err
	}
	if len(found) != 1 || found[0].inst.CloudID != cloudID {
		return observed{}, uncertain(ctx, "lookup answer")
	}
	return found[0], nil
}

func (c *Compute) exactClient(region, cloudID string) (ec2API, error) {
	api, err := c.client(region)
	if err != nil {
		return nil, err
	}
	if !instanceRE.MatchString(cloudID) {
		return nil, errors.New("awsmanaged: instance ID is invalid")
	}
	return api, nil
}

// Lookup addresses exactly cloudID. Only EC2's InvalidInstanceID.NotFound
// for it is absence; an empty or odd success is ambiguity.
func (c *Compute) Lookup(ctx context.Context, region, cloudID string) (compute.Instance, error) {
	api, err := c.exactClient(region, cloudID)
	if err != nil {
		return compute.Instance{}, err
	}
	o, err := c.exact(ctx, api, region, cloudID)
	if errors.Is(err, errNotFound) {
		return compute.Instance{}, fmt.Errorf("awsmanaged: instance is absent: %w", os.ErrNotExist)
	}
	if err != nil {
		return compute.Instance{}, err
	}
	if o.dup {
		return compute.Instance{}, uncertain(ctx, "lookup answer")
	}
	return o.inst, nil
}

// Terminate re-reads cloudID and sends one TerminateInstances only when all
// four identity tags equal want. A nil return means AWS accepted the request,
// not that the instance is gone.
func (c *Compute) Terminate(ctx context.Context, region, cloudID string, want compute.Identity) error {
	api, err := c.exactClient(region, cloudID)
	if err != nil {
		return err
	}
	if !c.ownIdentity(want) {
		return mismatch("terminate identity is invalid")
	}
	o, err := c.exact(ctx, api, region, cloudID)
	if errors.Is(err, errNotFound) {
		// Nothing was sent, so not seeing the instance proves nothing.
		return uncertain(ctx, "instance not visible before terminate")
	}
	if err != nil {
		return err
	}
	if o.dup || o.inst.Identity != want {
		return mismatch("terminate")
	}
	out, err := api.TerminateInstances(ctx, &ec2.TerminateInstancesInput{InstanceIds: []string{cloudID}}, inRegion(region), singleAttempt)
	if err != nil {
		return uncertain(ctx, "terminate")
	}
	if out == nil || len(out.TerminatingInstances) != 1 || aws.ToString(out.TerminatingInstances[0].InstanceId) != cloudID {
		return uncertain(ctx, "terminate answer")
	}
	return nil
}

// ListDeployment lists this deployment's managed instances in region. An
// instance missing any identity tag (the region host among them) is not a
// managed instance and is left out.
func (c *Compute) ListDeployment(ctx context.Context, region, deployment string) ([]compute.Instance, error) {
	api, err := c.client(region)
	if err != nil {
		return nil, err
	}
	if deployment != c.deployment {
		return nil, errors.New("awsmanaged: deployment is not this adapter's")
	}
	found, err := c.describeAll(ctx, api, region, ec2.DescribeInstancesInput{
		Filters: []types.Filter{{Name: aws.String("tag:" + tagDeployment), Values: []string{deployment}}},
	})
	if err != nil {
		return nil, err
	}
	var managed []observed
	for _, o := range found {
		id := o.inst.Identity
		if o.dup || id.Deployment != deployment {
			return nil, uncertain(ctx, "list answer")
		}
		if id.Fleet != "" && id.Label != "" && id.Operation != "" {
			managed = append(managed, o)
		}
	}
	return instances(managed), nil
}

// ConsoleOutput returns only recognized boot breadcrumb codes from a managed
// instance of this deployment; see sanitizeConsoleOutput.
func (c *Compute) ConsoleOutput(ctx context.Context, region, cloudID string) (string, error) {
	api, err := c.exactClient(region, cloudID)
	if err != nil {
		return "", err
	}
	o, err := c.exact(ctx, api, region, cloudID)
	if errors.Is(err, errNotFound) {
		return "", uncertain(ctx, "instance not visible")
	}
	if err != nil {
		return "", err
	}
	id := o.inst.Identity
	if o.dup || id.Deployment != c.deployment || id.Fleet == "" || id.Label == "" || id.Operation == "" {
		return "", mismatch("console output")
	}
	out, err := api.GetConsoleOutput(ctx, &ec2.GetConsoleOutputInput{InstanceId: aws.String(cloudID), Latest: aws.Bool(true)}, inRegion(region))
	if err != nil {
		return "", uncertain(ctx, "console output")
	}
	if out == nil || aws.ToString(out.InstanceId) != cloudID {
		return "", uncertain(ctx, "console output answer")
	}
	return sanitizeConsoleOutput(aws.ToString(out.Output))
}
