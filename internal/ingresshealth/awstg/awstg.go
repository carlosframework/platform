// Package awstg is the AWS adapter for ingresshealth: it reads Elastic Load
// Balancing's target health and target group attributes for the target
// groups a fixed box is registered in (fixed-edge ingress drain spec §4.2
// step 2, §8). It uses the box's own credentials through root's AWS loader,
// the same chain as the region HA termination oracle's EC2 reads, and only
// read-only Describe calls: the box has no ELB write right (region HA
// §12.2).
package awstg

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"

	"github.com/carlosframework/platform/internal/ingresshealth"
	"github.com/carlosframework/platform/internal/rootaws"
)

// The target group attributes the drain needs (spec §8).
const (
	attrTermination      = "target_health_state.unhealthy.connection_termination.enabled"
	attrDrainingInterval = "target_health_state.unhealthy.draining_interval_seconds"
)

// API is the two ELB calls the adapter makes, so tests can fake them.
type API interface {
	DescribeTargetHealth(context.Context, *elbv2.DescribeTargetHealthInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error)
	DescribeTargetGroupAttributes(context.Context, *elbv2.DescribeTargetGroupAttributesInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupAttributesOutput, error)
}

// Reader is ingresshealth.Reader over a fixed list of target groups.
type Reader struct {
	api    API
	groups []string
}

// New returns a reader of groups (ARNs already checked with
// ingresshealth.ParseTargetGroups) through api.
func New(api API, groups []string) *Reader {
	return &Reader{api: api, groups: slices.Clone(groups)}
}

// Load builds a reader for groups in region from the box's own
// credentials, through root's AWS loader. The SDK's own retries are off:
// the drain polls every 2 s, so one call is one request and a failed read
// is simply the next poll's to repeat.
func Load(ctx context.Context, region string, groups []string) (*Reader, error) {
	cfg, err := rootaws.LoadDefaultConfig(ctx, awsconfig.WithRegion(region), awsconfig.WithRetryMaxAttempts(1))
	if err != nil {
		return nil, err
	}
	c := elbv2.NewFromConfig(cfg)
	return New(ops{health: c.DescribeTargetHealth, attrs: c.DescribeTargetGroupAttributes}, groups), nil
}

// ops is API from two method values. A *elbv2.Client stored in an
// interface keeps every ELB method in the binary (see awsinv.factoryFor,
// discussion #275); method values keep two.
type ops struct {
	health func(context.Context, *elbv2.DescribeTargetHealthInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error)
	attrs  func(context.Context, *elbv2.DescribeTargetGroupAttributesInput, ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupAttributesOutput, error)
}

func (o ops) DescribeTargetHealth(ctx context.Context, in *elbv2.DescribeTargetHealthInput, opts ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error) {
	return o.health(ctx, in, opts...)
}

func (o ops) DescribeTargetGroupAttributes(ctx context.Context, in *elbv2.DescribeTargetGroupAttributesInput, opts ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupAttributesOutput, error) {
	return o.attrs(ctx, in, opts...)
}

// Withdrawn reads each target group's health once, with no Targets filter:
// one response carries every target, so this box's entries (by instance id
// and registered port) and the count of other healthy targets come from the
// same moment.
func (r *Reader) Withdrawn(ctx context.Context, self ingresshealth.Self) (ingresshealth.Verdict, error) {
	var v ingresshealth.Verdict
	for _, arn := range r.groups {
		out, err := r.api.DescribeTargetHealth(ctx, &elbv2.DescribeTargetHealthInput{TargetGroupArn: aws.String(arn)})
		if err != nil {
			// No partial verdict: the groups read so far could look
			// withdrawn on their own.
			return ingresshealth.Verdict{}, fmt.Errorf("target group %s: describe target health: %w", arn, err)
		}
		g := ingresshealth.Group{TargetGroup: arn}
		for _, d := range out.TargetHealthDescriptions {
			if d.Target == nil {
				continue
			}
			// A registration with no reported health is unknown, not
			// skipped: dropping one of this box's ports would let the
			// others alone read as withdrawn.
			state, reason := ingresshealth.StateUnknown, ""
			if d.TargetHealth != nil && d.TargetHealth.State != "" {
				state, reason = ingresshealth.State(d.TargetHealth.State), string(d.TargetHealth.Reason)
			}
			if aws.ToString(d.Target.Id) != self.InstanceID {
				if state == ingresshealth.StateHealthy {
					g.OtherHealthy++
				}
				continue
			}
			port := aws.ToInt32(d.Target.Port)
			if len(self.Ports) > 0 && !slices.Contains(self.Ports, port) {
				// This instance on a port the drain was not told about is
				// neither this box's ingress nor a peer.
				continue
			}
			g.Self = append(g.Self, ingresshealth.Entry{Port: port, State: state, Reason: reason})
		}
		v.Groups = append(v.Groups, g)
	}
	return v, nil
}

// Retention reads each target group's unhealthy-connection attributes once.
// A missing or unreadable value reads as the load balancer's default or as
// zero, both of which fail the check: the drain never trusts retention it
// could not read.
func (r *Reader) Retention(ctx context.Context) ([]ingresshealth.Retention, error) {
	var out []ingresshealth.Retention
	for _, arn := range r.groups {
		res, err := r.api.DescribeTargetGroupAttributes(ctx, &elbv2.DescribeTargetGroupAttributesInput{TargetGroupArn: aws.String(arn)})
		if err != nil {
			return nil, fmt.Errorf("target group %s: describe target group attributes: %w", arn, err)
		}
		ret := ingresshealth.Retention{TargetGroup: arn}
		for _, a := range res.Attributes {
			val := aws.ToString(a.Value)
			switch aws.ToString(a.Key) {
			case attrTermination:
				ret.TerminationOff = val == "false"
			case attrDrainingInterval:
				if n, err := strconv.Atoi(val); err == nil && n > 0 {
					ret.DrainingInterval = time.Duration(n) * time.Second
				}
			}
		}
		out = append(out, ret)
	}
	return out, nil
}
