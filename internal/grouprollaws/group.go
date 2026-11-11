package grouprollaws

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/grouproll"
)

// The engine takes the caller identity from its Group (NewEngine).
var _ grouproll.Caller = (*Adapter)(nil)

// Adapter is the AWS side of grouproll.Group: the script's AWS.request for
// the group, target, hook, session-online, activity, membership, instance,
// template and write operations.
//
// The Auto Scaling, ELB, EC2 and SSM operations are held as method values
// (the *Ops structs below), never as the SDK clients. The Adapter is
// converted to interfaces, so every type reachable from its fields counts
// as used in an interface, and the program reflects on methods elsewhere:
// the linker then keeps every exported method of such a type. Holding the
// four clients kept every one of their operations (EC2 alone has about
// 800) and took the linux/amd64 release binary from 70 MB to 108 MB, past
// execsandbox.BinaryLimit (96 MiB).
type Adapter struct {
	c           grouproll.Config
	cfg         aws.Config
	autoscaling autoscalingOps
	elb         elbOps
	ec2         ec2Ops
	ssm         ssmOps
	sts         *sts.Client
	s3          *s3.Client  // objects.go: the config region's client; it resolves bucket regions
	plugin      pluginCheck // session.go: the plugin's path and version, once

	// objects.go: each bucket's resolved region, and a client per other
	// region (edges files, locks, release pointers).
	bucketsMu    sync.Mutex
	bucketRegion map[string]string
	regionS3     map[string]*s3.Client
}

func newAdapter(cfg aws.Config, c grouproll.Config) *Adapter {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = timedClient()
	}
	cfg.HTTPClient = freeze(cfg.HTTPClient)
	cfg.APIOptions = append(append([]func(*middleware.Stack) error{}, cfg.APIOptions...), boundBodyOption)
	if cfg.Credentials != nil {
		cfg.Credentials = taggedCredentials{cfg.Credentials}
	}
	// Applied after the SDK's own endpoint resolution, so neither a profile
	// nor the environment can redirect a client (spec §4).
	return &Adapter{
		c:           c,
		cfg:         cfg,
		autoscaling: newAutoscalingOps(autoscaling.NewFromConfig(cfg, func(o *autoscaling.Options) { o.BaseEndpoint = nil })),
		elb:         newELBOps(elbv2.NewFromConfig(cfg, func(o *elbv2.Options) { o.BaseEndpoint = nil })),
		ec2:         newEC2Ops(ec2.NewFromConfig(cfg, func(o *ec2.Options) { o.BaseEndpoint = nil })),
		ssm:         newSSMOps(ssm.NewFromConfig(cfg, func(o *ssm.Options) { o.BaseEndpoint = nil })),
		sts:         sts.NewFromConfig(cfg, func(o *sts.Options) { o.BaseEndpoint = nil }),
		s3:          newS3(cfg),
	}
}

// The operations the adapter calls, one method value each (see Adapter).
// Options is the client's configuration, for the plugin's endpoint and the
// transport tests.
type autoscalingOps struct {
	DescribeAutoScalingGroups           func(context.Context, *autoscaling.DescribeAutoScalingGroupsInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error)
	DescribeLifecycleHooks              func(context.Context, *autoscaling.DescribeLifecycleHooksInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeLifecycleHooksOutput, error)
	DescribeScalingActivities           func(context.Context, *autoscaling.DescribeScalingActivitiesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeScalingActivitiesOutput, error)
	DescribeAutoScalingInstances        func(context.Context, *autoscaling.DescribeAutoScalingInstancesInput, ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error)
	UpdateAutoScalingGroup              func(context.Context, *autoscaling.UpdateAutoScalingGroupInput, ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error)
	EnterStandby                        func(context.Context, *autoscaling.EnterStandbyInput, ...func(*autoscaling.Options)) (*autoscaling.EnterStandbyOutput, error)
	ExitStandby                         func(context.Context, *autoscaling.ExitStandbyInput, ...func(*autoscaling.Options)) (*autoscaling.ExitStandbyOutput, error)
	TerminateInstanceInAutoScalingGroup func(context.Context, *autoscaling.TerminateInstanceInAutoScalingGroupInput, ...func(*autoscaling.Options)) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error)
	Options                             func() autoscaling.Options
}

func newAutoscalingOps(c *autoscaling.Client) autoscalingOps {
	return autoscalingOps{
		DescribeAutoScalingGroups:           c.DescribeAutoScalingGroups,
		DescribeLifecycleHooks:              c.DescribeLifecycleHooks,
		DescribeScalingActivities:           c.DescribeScalingActivities,
		DescribeAutoScalingInstances:        c.DescribeAutoScalingInstances,
		UpdateAutoScalingGroup:              c.UpdateAutoScalingGroup,
		EnterStandby:                        c.EnterStandby,
		ExitStandby:                         c.ExitStandby,
		TerminateInstanceInAutoScalingGroup: c.TerminateInstanceInAutoScalingGroup,
		Options:                             c.Options,
	}
}

type elbOps struct {
	DescribeTargetHealth func(context.Context, *elbv2.DescribeTargetHealthInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error)
	Options              func() elbv2.Options
}

func newELBOps(c *elbv2.Client) elbOps {
	return elbOps{DescribeTargetHealth: c.DescribeTargetHealth, Options: c.Options}
}

type ec2Ops struct {
	DescribeInstances              func(context.Context, *ec2.DescribeInstancesInput, ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	DescribeLaunchTemplateVersions func(context.Context, *ec2.DescribeLaunchTemplateVersionsInput, ...func(*ec2.Options)) (*ec2.DescribeLaunchTemplateVersionsOutput, error)
	Options                        func() ec2.Options
}

func newEC2Ops(c *ec2.Client) ec2Ops {
	return ec2Ops{DescribeInstances: c.DescribeInstances,
		DescribeLaunchTemplateVersions: c.DescribeLaunchTemplateVersions, Options: c.Options}
}

type ssmOps struct {
	DescribeInstanceInformation func(context.Context, *ssm.DescribeInstanceInformationInput, ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error)
	StartSession                func(context.Context, *ssm.StartSessionInput, ...func(*ssm.Options)) (*ssm.StartSessionOutput, error)
	TerminateSession            func(context.Context, *ssm.TerminateSessionInput, ...func(*ssm.Options)) (*ssm.TerminateSessionOutput, error)
	Options                     func() ssm.Options
}

func newSSMOps(c *ssm.Client) ssmOps {
	return ssmOps{DescribeInstanceInformation: c.DescribeInstanceInformation, StartSession: c.StartSession,
		TerminateSession: c.TerminateSession, Options: c.Options}
}

// call runs one provider call under the script's 15-second process bound
// and turns every failure into Uncertain(api), as the script's invoke does:
// a call past the bound or a stalled read is Uncertain{Timeout: true}, an
// answer over 4 MiB is Uncertain{OutputTooLarge: true}. Cancellation by the
// caller (Ctrl-C) is returned as the context's error.
func call[T any](parent context.Context, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(parent, callTimeout)
	defer cancel()
	out, err := fn(ctx)
	if err == nil {
		return out, nil
	}
	var zero T
	if parent.Err() != nil {
		return zero, parent.Err()
	}
	// The adapter's own answer (objects.go's bucket_region) stands.
	var own grouproll.Uncertain
	if errors.As(err, &own) {
		return zero, own
	}
	if errors.Is(err, errOutputTooLarge) {
		return zero, grouproll.Uncertain{Key: "api", OutputTooLarge: true}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return zero, grouproll.Uncertain{Key: "api", Timeout: true}
	}
	return zero, grouproll.Uncertain{Key: "api"}
}

// readCall is call for a read, retried while AWS throttles it or while
// the request gets no answer at all: up to throttleAttempts calls, each
// under call's own bound, with a jittered backoff of about 1, 2 and 4
// seconds between them (capped by the caller's context). Any other
// failure, and either kind on the last attempt, is call's answer as
// before, so the verb still fails closed. Writes and box sessions never come through here: a
// write's outcome after a failure is unknown, and retrying it is the
// engine's decision, not the adapter's.
func readCall[T any](parent context.Context, fn func(context.Context) (T, error)) (T, error) {
	for attempt := 1; ; attempt++ {
		var raw error
		out, err := call(parent, func(ctx context.Context) (T, error) {
			o, e := fn(ctx)
			raw = e
			return o, e
		})
		if err == nil || attempt >= throttleAttempts || parent.Err() != nil || signing(raw) ||
			!(throttled(raw) || unanswered(raw)) {
			return out, err
		}
		if werr := throttleWait(parent, attempt); werr != nil {
			var zero T
			return zero, werr
		}
	}
}

// throttleAttempts bounds readCall: the first call and three retries.
const throttleAttempts = 4

// throttled is the SDK's own throttle classification (error codes such as
// Throttling, ThrottlingException, RequestLimitExceeded, SlowDown, and an
// HTTP 429), the errors its standard retryer backs off on.
func throttled(err error) bool {
	return err != nil && retry.IsErrorThrottles(retry.DefaultThrottles).IsErrorThrottle(err) == aws.TrueTernary
}

// signing is a failure to get credentials for the request: an AssumeRole
// or SSO token call that failed, which this SDK reports as "get identity"
// (and older signers as v4.SigningError). Its nested error can be a
// throttle or a RequestSendError, but retrying it would repeat the
// credential issuance, not the read (Astra r1), so readCall never does.
// newAdapter tags every provider failure as credentialError for this.
func signing(err error) bool {
	var c *credentialError
	var s *v4.SigningError
	return errors.As(err, &c) || errors.As(err, &s)
}

// credentialError is a credential provider's failure, tagged.
type credentialError struct{ err error }

func (e *credentialError) Error() string { return e.err.Error() }
func (e *credentialError) Unwrap() error { return e.err }

// taggedCredentials tags its provider's failures as credentialError and is
// otherwise the provider itself (the SDK's cache stays in front of it).
type taggedCredentials struct{ p aws.CredentialsProvider }

func (t taggedCredentials) Retrieve(ctx context.Context) (aws.Credentials, error) {
	c, err := t.p.Retrieve(ctx)
	if err != nil {
		return c, &credentialError{err}
	}
	return c, nil
}

// unanswered is a read that got no response: the SDK's RequestSendError,
// the request could not be sent or its connection failed before an
// answer (a reused keep-alive connection the far end had closed: reset or
// EOF in milliseconds, with no call in CloudTrail; G5 release 1, dev,
// 2026-11-11). A timeout is not retried here: it stays one call's bound,
// as before, so a silent endpoint never costs four.
func unanswered(err error) bool {
	var send *smithyhttp.RequestSendError
	if !errors.As(err, &send) {
		return false
	}
	var netErr net.Error
	return !errors.Is(err, context.DeadlineExceeded) && !(errors.As(err, &netErr) && netErr.Timeout())
}

// throttleWait sleeps before retry number attempt (1-based): 2^(attempt-1)
// seconds, jittered to between half and all of it. A test replaces it.
var throttleWait = func(ctx context.Context, attempt int) error {
	base := time.Second << (attempt - 1)
	d := base/2 + time.Duration(rand.Int64N(int64(base/2)+1))
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// malformed is a response missing a field the script read with [] (a
// KeyError there): the call's answer is unusable, as a failed call is.
func malformed() error { return grouproll.Uncertain{Key: "api"} }

func requireIID(iid, key string) error {
	if !grouproll.IID.MatchString(iid) {
		return grouproll.Refusal{Key: key}
	}
	return nil
}

func templateMap(t *astypes.LaunchTemplateSpecification) map[string]any {
	if t == nil {
		return nil
	}
	m := map[string]any{}
	if t.LaunchTemplateId != nil {
		m["LaunchTemplateId"] = *t.LaunchTemplateId
	}
	if t.LaunchTemplateName != nil {
		m["LaunchTemplateName"] = *t.LaunchTemplateName
	}
	if t.Version != nil {
		m["Version"] = *t.Version
	}
	return m
}

func intOf(p *int32) (int, bool) {
	if p == nil {
		return 0, false
	}
	return int(*p), true
}

// Describe is the script's "group": DescribeAutoScalingGroups for the
// configured group, exactly one group or scope.
func (a *Adapter) Describe(ctx context.Context) (grouproll.GroupView, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*autoscaling.DescribeAutoScalingGroupsOutput, error) {
		return a.autoscaling.DescribeAutoScalingGroups(ctx, &autoscaling.DescribeAutoScalingGroupsInput{
			AutoScalingGroupNames: []string{a.c.Group},
		})
	})
	if err != nil {
		return grouproll.GroupView{}, err
	}
	// An absent collection is a malformed answer, never an empty one: the
	// SDK keeps an omitted list nil and an explicit empty list non-nil.
	if out.AutoScalingGroups == nil {
		return grouproll.GroupView{}, malformed()
	}
	if len(out.AutoScalingGroups) != 1 {
		return grouproll.GroupView{}, grouproll.Refusal{Key: "scope"}
	}
	g := out.AutoScalingGroups[0]
	if g.Instances == nil || g.TargetGroupARNs == nil || g.Tags == nil {
		return grouproll.GroupView{}, malformed()
	}
	view := grouproll.GroupView{Region: a.c.Region, Members: map[string]grouproll.Member{},
		Template: templateMap(g.LaunchTemplate), TargetGroups: append([]string{}, g.TargetGroupARNs...)}
	var ok [5]bool
	view.Minimum, ok[0] = intOf(g.MinSize)
	view.Desired, ok[1] = intOf(g.DesiredCapacity)
	view.Maximum, ok[2] = intOf(g.MaxSize)
	ok[3], ok[4] = g.AutoScalingGroupName != nil, g.AutoScalingGroupARN != nil
	for _, present := range ok {
		if !present {
			return grouproll.GroupView{}, malformed()
		}
	}
	view.Name, view.ARN = *g.AutoScalingGroupName, *g.AutoScalingGroupARN
	for _, tag := range g.Tags {
		if tag.Key == nil || tag.Value == nil {
			return grouproll.GroupView{}, malformed()
		}
		if *tag.Key == "carlos:deployment" {
			view.Deployment = *tag.Value
		}
	}
	for _, i := range g.Instances {
		if i.InstanceId == nil || i.HealthStatus == nil {
			return grouproll.GroupView{}, malformed()
		}
		raw := string(i.LifecycleState)
		view.Members[*i.InstanceId] = grouproll.Member{Phase: MapPhase(raw), Raw: raw, Healthy: *i.HealthStatus == "Healthy"}
	}
	return view, nil
}

// Targets is the script's "targets": iid -> target health state. A member
// registered twice (another port) with different states is "unknown", so a
// duplicate registration cannot hide draining.
func (a *Adapter) Targets(ctx context.Context, arn string) (map[string]string, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*elbv2.DescribeTargetHealthOutput, error) {
		return a.elb.DescribeTargetHealth(ctx, &elbv2.DescribeTargetHealthInput{TargetGroupArn: aws.String(arn)})
	})
	if err != nil {
		return nil, err
	}
	if out.TargetHealthDescriptions == nil {
		return nil, malformed()
	}
	result := map[string]string{}
	for _, t := range out.TargetHealthDescriptions {
		if t.Target == nil || t.Target.Id == nil || t.TargetHealth == nil {
			return nil, malformed()
		}
		iid, state := *t.Target.Id, string(t.TargetHealth.State)
		if prev, seen := result[iid]; seen && prev != state {
			state = "unknown"
		}
		result[iid] = state
	}
	return result, nil
}

// Hook is the script's "hooks": exactly one configured hook, else hook.
func (a *Adapter) Hook(ctx context.Context) (grouproll.Hook, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*autoscaling.DescribeLifecycleHooksOutput, error) {
		return a.autoscaling.DescribeLifecycleHooks(ctx, &autoscaling.DescribeLifecycleHooksInput{
			AutoScalingGroupName: aws.String(a.c.Group),
			LifecycleHookNames:   []string{a.c.Hook},
		})
	})
	if err != nil {
		return grouproll.Hook{}, err
	}
	if out.LifecycleHooks == nil {
		return grouproll.Hook{}, malformed()
	}
	if len(out.LifecycleHooks) != 1 {
		return grouproll.Hook{}, grouproll.Refusal{Key: "hook"}
	}
	h := out.LifecycleHooks[0]
	timeout, ok := intOf(h.HeartbeatTimeout)
	if !ok || h.LifecycleHookName == nil || h.DefaultResult == nil || h.LifecycleTransition == nil {
		return grouproll.Hook{}, malformed()
	}
	return grouproll.Hook{Name: *h.LifecycleHookName, Timeout: timeout, Default: *h.DefaultResult,
		Transition: *h.LifecycleTransition}, nil
}

// Online is the script's "online": the member is the one Session Manager
// instance listed for its id, and its ping status is Online.
func (a *Adapter) Online(ctx context.Context, iid string) (bool, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*ssm.DescribeInstanceInformationOutput, error) {
		return a.ssm.DescribeInstanceInformation(ctx, &ssm.DescribeInstanceInformationInput{
			Filters: []ssmtypes.InstanceInformationStringFilter{{Key: aws.String("InstanceIds"), Values: []string{iid}}},
		})
	})
	if err != nil {
		return false, err
	}
	r := out.InstanceInformationList
	if r == nil {
		return false, malformed()
	}
	if len(r) != 1 {
		return false, nil
	}
	if r[0].InstanceId == nil {
		return false, malformed()
	}
	return *r[0].InstanceId == iid && r[0].PingStatus == ssmtypes.PingStatusOnline, nil
}

// activityKind classifies a description as the script does: AWS documents
// "to Standby"; "into Standby" is accepted too.
func activityKind(description string) string {
	switch {
	case strings.Contains(description, "out of Standby"):
		return "exit"
	case strings.Contains(description, "to Standby"), strings.Contains(description, "into Standby"):
		return "enter"
	case strings.HasPrefix(description, "Terminating EC2 instance"):
		return "terminate"
	}
	return ""
}

// Activities is the script's "activities": the group's scaling activities
// whose description names iid as a whole word, classified enter, exit or
// terminate; the rest are ignored.
func (a *Adapter) Activities(ctx context.Context, iid string) ([]grouproll.Activity, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*autoscaling.DescribeScalingActivitiesOutput, error) {
		return a.autoscaling.DescribeScalingActivities(ctx, &autoscaling.DescribeScalingActivitiesInput{
			AutoScalingGroupName: aws.String(a.c.Group),
		})
	})
	if err != nil {
		return nil, err
	}
	if out.Activities == nil {
		return nil, malformed()
	}
	named := regexp.MustCompile(`\b` + regexp.QuoteMeta(iid) + `\b`)
	result := []grouproll.Activity{}
	for _, row := range out.Activities {
		description := aws.ToString(row.Description)
		kind := activityKind(description)
		if kind == "" || !named.MatchString(description) {
			continue
		}
		if row.ActivityId == nil || row.StartTime == nil {
			return nil, malformed()
		}
		result = append(result, grouproll.Activity{ID: *row.ActivityId, Kind: kind,
			Status: string(row.StatusCode), Time: row.StartTime.UnixMilli()})
	}
	return result, nil
}

// Membership is the script's "instance" as the probe reads it: the
// member's own DescribeAutoScalingInstances row. More than one row is api.
func (a *Adapter) Membership(ctx context.Context, iid string) (grouproll.MemberRow, bool, error) {
	out, err := readCall(ctx, func(ctx context.Context) (*autoscaling.DescribeAutoScalingInstancesOutput, error) {
		return a.autoscaling.DescribeAutoScalingInstances(ctx, &autoscaling.DescribeAutoScalingInstancesInput{
			InstanceIds: []string{iid},
		})
	})
	if err != nil {
		return grouproll.MemberRow{}, false, err
	}
	rows := out.AutoScalingInstances
	if rows == nil {
		return grouproll.MemberRow{}, false, malformed()
	}
	if len(rows) > 1 {
		return grouproll.MemberRow{}, false, grouproll.Refusal{Key: "api"}
	}
	if len(rows) == 0 {
		return grouproll.MemberRow{}, false, nil
	}
	m := rows[0]
	if m.InstanceId == nil || m.AutoScalingGroupName == nil || m.LifecycleState == nil {
		return grouproll.MemberRow{}, false, malformed()
	}
	raw := *m.LifecycleState
	// DescribeAutoScalingInstances uses HEALTHY; DescribeAutoScalingGroups uses Healthy.
	return grouproll.MemberRow{IID: *m.InstanceId, Group: *m.AutoScalingGroupName,
		Template: templateMap(m.LaunchTemplate), Raw: raw, Phase: MapPhase(raw),
		Healthy: strings.ToUpper(aws.ToString(m.HealthStatus)) == "HEALTHY"}, true, nil
}

var instanceStates = map[string]bool{"pending": true, "running": true, "shutting-down": true,
	"terminated": true, "stopping": true, "stopped": true}

// Instance is the script's "ec2_instance": a filtered DescribeInstances,
// whose empty successful answer is "not-found" (an expired id). A failed
// call is never absence.
func (a *Adapter) Instance(ctx context.Context, iid string) (grouproll.InstanceState, error) {
	if err := requireIID(iid, "record"); err != nil {
		return grouproll.InstanceState{}, err
	}
	out, err := readCall(ctx, func(ctx context.Context) (*ec2.DescribeInstancesOutput, error) {
		return a.ec2.DescribeInstances(ctx, &ec2.DescribeInstancesInput{
			Filters: []ec2types.Filter{{Name: aws.String("instance-id"), Values: []string{iid}}},
		})
	})
	if err != nil {
		return grouproll.InstanceState{}, err
	}
	api := grouproll.Refusal{Key: "api"}
	// The script requires both collections (isinstance(..., list)); an absent
	// one must never read as "not-found", which closes a lost member.
	if aws.ToString(out.NextToken) != "" || out.Reservations == nil {
		return grouproll.InstanceState{}, api
	}
	reservations := []any{}
	var instances []ec2types.Instance
	for _, r := range out.Reservations {
		if aws.ToString(r.OwnerId) != a.c.Account || r.Instances == nil {
			return grouproll.InstanceState{}, api
		}
		listed := []any{}
		for _, i := range r.Instances {
			row := map[string]any{"InstanceId": aws.ToString(i.InstanceId)}
			if i.State != nil {
				row["State"] = map[string]any{"Name": string(i.State.Name)}
			}
			listed = append(listed, row)
		}
		reservations = append(reservations, map[string]any{"OwnerId": aws.ToString(r.OwnerId), "Instances": listed})
		instances = append(instances, r.Instances...)
	}
	if len(instances) > 1 {
		return grouproll.InstanceState{}, api
	}
	state := "not-found"
	if len(instances) == 1 {
		i := instances[0]
		if aws.ToString(i.InstanceId) != iid || i.State == nil || !instanceStates[string(i.State.Name)] {
			return grouproll.InstanceState{}, api
		}
		state = string(i.State.Name)
	}
	return grouproll.InstanceState{IID: iid, State: state,
		Describe: map[string]any{"Reservations": reservations}}, nil
}

var carlosRelease = regexp.MustCompile(`(?m)^CARLOS_RELEASE='([^']*)'$`)

// TemplateRelease is the script's template_release: the CARLOS_RELEASE line
// of the pinned launch template version's user data (plain or gzip).
func (a *Adapter) TemplateRelease(ctx context.Context, tpl map[string]any) (string, error) {
	version, ok := tpl["Version"].(string)
	if tpl == nil || !ok {
		return "", grouproll.Refusal{Key: "scope"}
	}
	in := &ec2.DescribeLaunchTemplateVersionsInput{Versions: []string{version}}
	if id, _ := tpl["LaunchTemplateId"].(string); id != "" {
		in.LaunchTemplateId = aws.String(id)
	} else {
		name, _ := tpl["LaunchTemplateName"].(string)
		in.LaunchTemplateName = aws.String(name)
	}
	out, err := readCall(ctx, func(ctx context.Context) (*ec2.DescribeLaunchTemplateVersionsOutput, error) {
		return a.ec2.DescribeLaunchTemplateVersions(ctx, in)
	})
	if err != nil {
		return "", err
	}
	api := grouproll.Refusal{Key: "api"}
	rows := out.LaunchTemplateVersions
	if len(rows) != 1 || rows[0].VersionNumber == nil || strconv.FormatInt(*rows[0].VersionNumber, 10) != version {
		return "", api
	}
	if rows[0].LaunchTemplateData == nil || rows[0].LaunchTemplateData.UserData == nil {
		return "", api
	}
	encoded := *rows[0].LaunchTemplateData.UserData
	// Python's b64decode(validate=True) refuses characters outside the
	// alphabet; Go's decoder would skip CR and LF.
	if strings.ContainsAny(encoded, "\r\n") {
		return "", api
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", api
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return "", api
		}
		raw, err = io.ReadAll(io.LimitReader(zr, 4<<20+1))
		if err != nil || len(raw) > 4<<20 {
			return "", api
		}
	}
	if !utf8.Valid(raw) {
		return "", api
	}
	found := carlosRelease.FindAllStringSubmatch(string(raw), -1)
	if len(found) != 1 {
		return "", api
	}
	return found[0][1], nil
}

// TemplateData is one launch template version's data as the provider
// describes it, with UserData removed (spec §7.1): the evidence that two
// versions differ only in the release they boot. The SDK's decoder skips
// XML elements it does not know (Astra r1), so beside the decoded fields
// the map carries the answer's own launchTemplateData element, byte for
// byte with only its userData element cut ("LaunchTemplateDataXML"): any
// other difference, a field this SDK does not know included, shows.
func (a *Adapter) TemplateData(ctx context.Context, tpl map[string]any) (map[string]any, error) {
	version, ok := tpl["Version"].(string)
	if tpl == nil || !ok {
		return nil, grouproll.Refusal{Key: "scope"}
	}
	in := &ec2.DescribeLaunchTemplateVersionsInput{Versions: []string{version}}
	if id, _ := tpl["LaunchTemplateId"].(string); id != "" {
		in.LaunchTemplateId = aws.String(id)
	} else {
		name, _ := tpl["LaunchTemplateName"].(string)
		in.LaunchTemplateName = aws.String(name)
	}
	var body []byte
	out, err := readCall(ctx, func(ctx context.Context) (*ec2.DescribeLaunchTemplateVersionsOutput, error) {
		body = nil
		return a.ec2.DescribeLaunchTemplateVersions(ctx, in, func(o *ec2.Options) {
			o.APIOptions = append(o.APIOptions, func(st *middleware.Stack) error {
				// Just outside boundBody, which has read the whole answer.
				return st.Deserialize.Insert(captureBody(&body), boundBodyID, middleware.Before)
			})
		})
	})
	if err != nil {
		return nil, err
	}
	rows := out.LaunchTemplateVersions
	if len(rows) != 1 || rows[0].VersionNumber == nil || strconv.FormatInt(*rows[0].VersionNumber, 10) != version ||
		rows[0].LaunchTemplateData == nil {
		return nil, malformed()
	}
	exact, ok := launchDataXML(body)
	if !ok {
		return nil, malformed()
	}
	if id, _ := tpl["LaunchTemplateId"].(string); id != "" && aws.ToString(rows[0].LaunchTemplateId) != id {
		return nil, malformed()
	}
	data := *rows[0].LaunchTemplateData
	data.UserData = nil
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, malformed()
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, malformed()
	}
	delete(m, "UserData")
	m["LaunchTemplateDataXML"] = exact
	return m, nil
}

// captureBody keeps the answer boundBody read (its bufferedBody's bytes)
// for the caller. An answer that is not a bufferedBody is left alone, and
// TemplateData then finds no launchTemplateData and refuses as malformed.
func captureBody(dst *[]byte) middleware.DeserializeMiddleware {
	return middleware.DeserializeMiddlewareFunc("CarlosCaptureBody", func(ctx context.Context,
		in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(ctx, in)
		if err != nil {
			return out, md, err
		}
		if r, ok := out.RawResponse.(*smithyhttp.Response); ok && r != nil && r.Response != nil {
			if b, ok := r.Body.(*bufferedBody); ok {
				*dst = b.data
			}
		}
		return out, md, nil
	})
}

// launchDataXML is the single answered version's launchTemplateData
// element exactly as the provider sent it, byte for byte, with only its
// direct userData child element cut out by its byte span (8a3d302,
// 2026-11-11, after Astra r2): no canonical form, so any other difference
// (a field this SDK does not know, its whitespace, CDATA, namespaces)
// refuses. A second launchTemplateData, a second direct userData, or an
// answer that is not well formed is not one ("", false).
func launchDataXML(body []byte) (string, bool) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	var path []string
	found, depth := 0, 0
	var start, end, udStart int64 = -1, -1, -1
	var cuts [][2]int64
	for {
		before := dec.InputOffset()
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			path = append(path, t.Name.Local)
			if depth == 0 && strings.Join(path, "/") == "DescribeLaunchTemplateVersionsResponse/launchTemplateVersionSet/item/launchTemplateData" {
				found++
				// From the start tag itself, so its attributes count too
				// (Fable P3-2).
				depth, start = 1, before
				continue
			}
			if depth > 0 {
				depth++
				if depth == 2 && t.Name.Local == "userData" {
					if len(cuts) > 0 || udStart >= 0 {
						return "", false
					}
					udStart = before
				}
			}
		case xml.EndElement:
			if len(path) > 0 {
				path = path[:len(path)-1]
			}
			if depth > 0 {
				depth--
				if depth == 1 && udStart >= 0 {
					cuts = append(cuts, [2]int64{udStart, dec.InputOffset()})
					udStart = -1
				}
				if depth == 0 {
					end = dec.InputOffset()
				}
			}
		}
	}
	if found != 1 || start < 0 || end < start || end > int64(len(body)) {
		return "", false
	}
	var b strings.Builder
	at := start
	for _, c := range cuts {
		b.Write(body[at:c[0]])
		at = c[1]
	}
	b.Write(body[at:end])
	return b.String(), true
}

func int32Of(n int) (int32, bool) {
	if n < 0 || n > math.MaxInt32 {
		return 0, false
	}
	return int32(n), true
}

// SetMinimum is the script's "minimum": UpdateAutoScalingGroup MinSize only.
func (a *Adapter) SetMinimum(ctx context.Context, n int) (grouproll.WriteResult, error) {
	v, ok := int32Of(n)
	if !ok {
		return grouproll.WriteResult{}, grouproll.Refusal{Key: "record"}
	}
	_, err := call(ctx, func(ctx context.Context) (*autoscaling.UpdateAutoScalingGroupOutput, error) {
		return a.autoscaling.UpdateAutoScalingGroup(ctx, &autoscaling.UpdateAutoScalingGroupInput{
			AutoScalingGroupName: aws.String(a.c.Group), MinSize: aws.Int32(v),
		})
	})
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	return grouproll.WriteResult{Response: map[string]any{}}, nil
}

// RaiseDesired is the script's "desired" (H4): it only raises desired, for
// the transaction's restore. A fresh describe must show desired <= n <=
// maximum, else h4 and nothing is sent.
func (a *Adapter) RaiseDesired(ctx context.Context, n int) (grouproll.WriteResult, error) {
	g, err := a.Describe(ctx)
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	v, ok := int32Of(n)
	if !ok || n < g.Desired || n > g.Maximum {
		return grouproll.WriteResult{}, grouproll.Refusal{Key: "h4"}
	}
	_, err = call(ctx, func(ctx context.Context) (*autoscaling.UpdateAutoScalingGroupOutput, error) {
		return a.autoscaling.UpdateAutoScalingGroup(ctx, &autoscaling.UpdateAutoScalingGroupInput{
			AutoScalingGroupName: aws.String(a.c.Group), DesiredCapacity: aws.Int32(v),
		})
	})
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	return grouproll.WriteResult{Response: map[string]any{}}, nil
}

func activityMap(r astypes.Activity) map[string]any {
	m := map[string]any{}
	put := func(k string, v *string) {
		if v != nil {
			m[k] = *v
		}
	}
	put("ActivityId", r.ActivityId)
	put("AutoScalingGroupName", r.AutoScalingGroupName)
	put("Description", r.Description)
	put("Cause", r.Cause)
	put("StatusMessage", r.StatusMessage)
	if r.StatusCode != "" {
		m["StatusCode"] = string(r.StatusCode)
	}
	if r.StartTime != nil {
		m["StartTime"] = r.StartTime.UTC().Format(time.RFC3339Nano)
	}
	if r.Progress != nil {
		m["Progress"] = int64(*r.Progress)
	}
	return m
}

// activityResponse is the script's activity_response: exactly one activity
// with an id names the write; any other success is uncertain-success and
// keeps the response, and a describe must settle it before another write.
func activityResponse(rows []astypes.Activity) grouproll.WriteResult {
	if len(rows) == 1 && aws.ToString(rows[0].ActivityId) != "" {
		return grouproll.WriteResult{Activity: *rows[0].ActivityId, Response: map[string]any{"Activities": []any{activityMap(rows[0])}}}
	}
	listed := []any{}
	for _, r := range rows {
		listed = append(listed, activityMap(r))
	}
	return grouproll.WriteResult{Uncertain: true, Response: map[string]any{"Activities": listed}}
}

// Park is the script's "enter": EnterStandby for exactly this member with
// ShouldDecrementDesiredCapacity=true, the one call that lowers desired (H4).
func (a *Adapter) Park(ctx context.Context, iid string) (grouproll.WriteResult, error) {
	if err := requireIID(iid, "record"); err != nil {
		return grouproll.WriteResult{}, err
	}
	out, err := call(ctx, func(ctx context.Context) (*autoscaling.EnterStandbyOutput, error) {
		return a.autoscaling.EnterStandby(ctx, &autoscaling.EnterStandbyInput{
			AutoScalingGroupName:           aws.String(a.c.Group),
			InstanceIds:                    []string{iid},
			ShouldDecrementDesiredCapacity: aws.Bool(true),
		})
	})
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	return activityResponse(out.Activities), nil
}

// Unpark is the script's "exit": ExitStandby for exactly this member.
func (a *Adapter) Unpark(ctx context.Context, iid string) (grouproll.WriteResult, error) {
	if err := requireIID(iid, "record"); err != nil {
		return grouproll.WriteResult{}, err
	}
	out, err := call(ctx, func(ctx context.Context) (*autoscaling.ExitStandbyOutput, error) {
		return a.autoscaling.ExitStandby(ctx, &autoscaling.ExitStandbyInput{
			AutoScalingGroupName: aws.String(a.c.Group),
			InstanceIds:          []string{iid},
		})
	})
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	return activityResponse(out.Activities), nil
}

// Terminate is the script's "terminate" (H4): a parked member, terminated
// without decrement. A Standby member entered with decrement is already
// outside desired, so with desired == minimum nothing launches to replace
// it. A fresh describe must show the member Standby and desired == minimum,
// else h4 and nothing is sent.
func (a *Adapter) Terminate(ctx context.Context, iid string) (grouproll.WriteResult, error) {
	if err := requireIID(iid, "h4"); err != nil {
		return grouproll.WriteResult{}, err
	}
	g, err := a.Describe(ctx)
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	if m, ok := g.Members[iid]; !ok || m.Raw != "Standby" || g.Desired != g.Minimum {
		return grouproll.WriteResult{}, grouproll.Refusal{Key: "h4"}
	}
	out, err := call(ctx, func(ctx context.Context) (*autoscaling.TerminateInstanceInAutoScalingGroupOutput, error) {
		return a.autoscaling.TerminateInstanceInAutoScalingGroup(ctx, &autoscaling.TerminateInstanceInAutoScalingGroupInput{
			InstanceId:                     aws.String(iid),
			ShouldDecrementDesiredCapacity: aws.Bool(false),
		})
	})
	if err != nil {
		return grouproll.WriteResult{}, err
	}
	if out.Activity != nil && aws.ToString(out.Activity.ActivityId) != "" {
		return grouproll.WriteResult{Activity: *out.Activity.ActivityId,
			Response: map[string]any{"Activity": activityMap(*out.Activity)}}, nil
	}
	response := map[string]any{}
	if out.Activity != nil {
		response["Activity"] = activityMap(*out.Activity)
	}
	return grouproll.WriteResult{Uncertain: true, Response: response}, nil
}

// CallerIdentity is sts:GetCallerIdentity; the engine journals the UserId.
func (a *Adapter) CallerIdentity(ctx context.Context) (userID, arn string, err error) {
	out, err := readCall(ctx, func(ctx context.Context) (*sts.GetCallerIdentityOutput, error) {
		return a.sts.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	})
	if err != nil {
		return "", "", err
	}
	if aws.ToString(out.UserId) == "" || aws.ToString(out.Arn) == "" {
		return "", "", malformed()
	}
	return *out.UserId, *out.Arn, nil
}
