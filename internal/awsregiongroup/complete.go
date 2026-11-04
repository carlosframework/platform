// Package awsregiongroup completes only a box's original launch action.
package awsregiongroup

import (
	"context"
	"errors"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/groupadmission"
)

var ErrRejected = errors.New("group_launch_rejected")
var ErrIdentity = errors.New("group_launch_identity")

type completeCall func(context.Context, *autoscaling.CompleteLifecycleActionInput, ...func(*autoscaling.Options)) (*autoscaling.CompleteLifecycleActionOutput, error)
type Completer struct {
	launch groupadmission.Launch
	cloud  boxid.Cloud
	call   completeCall
}

// New verifies the signed instance document against the root boot binding.
// Keeping only this method value avoids retaining the whole ASG client API.
func New(cfg aws.Config, raw []byte, verifier boxid.Verifier, expect boxid.Expect, launch groupadmission.Launch) (*Completer, error) {
	evidence, err := verifier.Enroll(raw, expect)
	if err != nil {
		return nil, err
	}
	if launch.Instance != evidence.Cloud.InstanceID || launch.Instance != expect.TofuInstanceID || launch.Group == "" || launch.Hook != "carlos-initial-launch" || cfg.Region != evidence.Cloud.Region {
		return nil, ErrIdentity
	}
	client := autoscaling.NewFromConfig(cfg, func(o *autoscaling.Options) { o.RetryMaxAttempts = 1 })
	return &Completer{launch: launch, cloud: evidence.Cloud, call: client.CompleteLifecycleAction}, nil
}
func (c *Completer) Complete(ctx context.Context, l groupadmission.Launch) error {
	if c == nil || c.call == nil || l != c.launch || !c.cloud.Complete() || l.Instance != c.cloud.InstanceID {
		return ErrIdentity
	}
	_, err := c.call(ctx, &autoscaling.CompleteLifecycleActionInput{AutoScalingGroupName: aws.String(l.Group), LifecycleHookName: aws.String(l.Hook), InstanceId: aws.String(l.Instance), LifecycleActionResult: aws.String("CONTINUE")}, func(o *autoscaling.Options) { o.RetryMaxAttempts = 1 })
	// Only explicit provider refusals prove that this attempt did not complete.
	// Timeouts, transport loss, server errors and "no active hook" stay unknown.
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "Throttling", "ThrottlingException", "ResourceContention", "ResourceContentionFault", "AccessDenied", "AccessDeniedException":
			return errors.Join(ErrRejected, err)
		}
	}
	return err
}
