// Package termfence decides whether an observation proves that a box's
// machine has been terminated (region HA spec 1 §5.9, invariant HA7).
//
// It is pure: something else calls EC2 or reads the event queue and hands
// the result here. The rule is narrow on purpose. Only the state
// "terminated" counts, only for the instance, account and region that the
// box's AWS-signed record names, and silence is never evidence.
package termfence

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"

	"github.com/carlosframework/platform/internal/boxid"
)

const (
	ViaDescribe = "describe"
	ViaEvent    = "event"

	stateTerminated = "terminated"
	eventSource     = "aws.ec2"
	eventDetailType = "EC2 Instance State-change Notification"
)

// ErrNotEvidence wraps every reason an observation does not fence a box.
var ErrNotEvidence = errors.New("termfence: not evidence of termination")

// Observation is what one source said about one instance. Found is false
// when the source said nothing about it: an empty reply, another instance.
type Observation struct {
	Via        string
	Found      bool
	InstanceID string
	Account    string
	Region     string
	State      string
	EventID    string
}

// Fence is the record a relocation journals in place of stop evidence.
type Fence struct {
	Box        string `json:"box"`
	InstanceID string `json:"instance_id"`
	Account    string `json:"account"`
	AWSRegion  string `json:"aws_region"`
	State      string `json:"state"`
	ObservedAt string `json:"observed_at"`
	Via        string `json:"via"`
	EventID    string `json:"event_id,omitempty"`
}

// FromDescribe reads one instance out of a DescribeInstances reply. region
// is the region the call was made in: the reply does not carry it. A reply
// that does not mention instanceID yields Found false, which Verify
// refuses: AWS forgets a terminated instance within about an hour, so
// absence proves nothing.
func FromDescribe(out *ec2.DescribeInstancesOutput, instanceID, region string) Observation {
	o := Observation{Via: ViaDescribe, Region: region}
	if out == nil || instanceID == "" {
		return o
	}
	for _, r := range out.Reservations {
		for _, inst := range r.Instances {
			if aws.ToString(inst.InstanceId) != instanceID {
				continue
			}
			o.Found, o.InstanceID, o.Account = true, instanceID, aws.ToString(r.OwnerId)
			if inst.State != nil {
				o.State = string(inst.State.Name)
			}
			return o
		}
	}
	return o
}

// FromEvent reads an EventBridge "EC2 Instance State-change Notification".
// It refuses anything else: the queue's policy admits only the rule that
// forwards these, and this is the second check.
func FromEvent(body []byte) (Observation, error) {
	var ev struct {
		ID         string `json:"id"`
		DetailType string `json:"detail-type"`
		Source     string `json:"source"`
		Account    string `json:"account"`
		Region     string `json:"region"`
		Detail     struct {
			InstanceID string `json:"instance-id"`
			State      string `json:"state"`
		} `json:"detail"`
	}
	if err := json.Unmarshal(body, &ev); err != nil {
		return Observation{}, fmt.Errorf("termfence: event is not JSON: %w", err)
	}
	switch {
	case ev.Source != eventSource:
		return Observation{}, fmt.Errorf("termfence: event source %q is not %s", ev.Source, eventSource)
	case ev.DetailType != eventDetailType:
		return Observation{}, fmt.Errorf("termfence: event detail-type %q is not a state change", ev.DetailType)
	case ev.ID == "":
		return Observation{}, errors.New("termfence: event has no id")
	}
	return Observation{Via: ViaEvent, Found: ev.Detail.InstanceID != "", InstanceID: ev.Detail.InstanceID,
		Account: ev.Account, Region: ev.Region, State: ev.Detail.State, EventID: ev.ID}, nil
}

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrNotEvidence, fmt.Sprintf(format, a...))
}

// Verify returns a fence for box when o proves that the instance in id,
// the box's verified identity, is terminated.
func Verify(box string, id boxid.Identity, o Observation, now time.Time) (Fence, error) {
	switch {
	case box == "" || id.InstanceID == "" || id.AccountID == "" || id.Region == "":
		return Fence{}, refuse("the box has no verified identity")
	case o.Via != ViaDescribe && o.Via != ViaEvent:
		return Fence{}, refuse("source %q is not one this binary accepts", o.Via)
	case !o.Found:
		return Fence{}, refuse("the source said nothing about %s; absence is not termination", id.InstanceID)
	case o.InstanceID != id.InstanceID:
		return Fence{}, refuse("observed %s, the box is %s", o.InstanceID, id.InstanceID)
	case o.Account != id.AccountID:
		return Fence{}, refuse("observed in account %q, the box is in %q", o.Account, id.AccountID)
	case o.Region != id.Region:
		return Fence{}, refuse("observed in region %q, the box is in %q", o.Region, id.Region)
	case o.State != stateTerminated:
		return Fence{}, refuse("state is %q; only %q counts", o.State, stateTerminated)
	}
	return Fence{Box: box, InstanceID: o.InstanceID, Account: o.Account, AWSRegion: o.Region, State: o.State,
		ObservedAt: now.UTC().Format(time.RFC3339), Via: o.Via, EventID: o.EventID}, nil
}
