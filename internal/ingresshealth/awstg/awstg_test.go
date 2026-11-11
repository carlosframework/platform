package awstg

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/carlosframework/platform/internal/ingresshealth"
)

const (
	tg80  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-80/0123456789abcdef"
	tg443 = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-443/fedcba9876543210"
	me    = "i-0aaaaaaaaaaaaaaaa"
	peer  = "i-0bbbbbbbbbbbbbbbb"
	peer2 = "i-0cccccccccccccccc"
)

var self = ingresshealth.Self{InstanceID: me, Ports: []int32{80, 443}}

type fakeAPI struct {
	health    map[string][]types.TargetHealthDescription
	healthErr map[string]error
	attrs     map[string][]types.TargetGroupAttribute
	attrsErr  map[string]error

	healthIn []elbv2.DescribeTargetHealthInput
	attrsIn  []elbv2.DescribeTargetGroupAttributesInput
}

func (f *fakeAPI) DescribeTargetHealth(_ context.Context, in *elbv2.DescribeTargetHealthInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTargetHealthOutput, error) {
	f.healthIn = append(f.healthIn, *in)
	arn := aws.ToString(in.TargetGroupArn)
	if err := f.healthErr[arn]; err != nil {
		return nil, err
	}
	return &elbv2.DescribeTargetHealthOutput{TargetHealthDescriptions: f.health[arn]}, nil
}

func (f *fakeAPI) DescribeTargetGroupAttributes(_ context.Context, in *elbv2.DescribeTargetGroupAttributesInput, _ ...func(*elbv2.Options)) (*elbv2.DescribeTargetGroupAttributesOutput, error) {
	f.attrsIn = append(f.attrsIn, *in)
	arn := aws.ToString(in.TargetGroupArn)
	if err := f.attrsErr[arn]; err != nil {
		return nil, err
	}
	return &elbv2.DescribeTargetGroupAttributesOutput{Attributes: f.attrs[arn]}, nil
}

func target(id string, port int32, state types.TargetHealthStateEnum) types.TargetHealthDescription {
	return types.TargetHealthDescription{
		Target:       &types.TargetDescription{Id: aws.String(id), Port: aws.Int32(port)},
		TargetHealth: &types.TargetHealth{State: state},
	}
}

func TestWithdrawnReadsUnfilteredAndMapsState(t *testing.T) {
	f := &fakeAPI{health: map[string][]types.TargetHealthDescription{
		tg80: {
			target(peer, 80, types.TargetHealthStateEnumHealthy),
			target(me, 80, types.TargetHealthStateEnumUnhealthyDraining),
			target(peer2, 80, types.TargetHealthStateEnumUnhealthy),
		},
		tg443: {
			target(peer, 443, types.TargetHealthStateEnumHealthy),
			target(peer2, 443, types.TargetHealthStateEnumHealthy),
			{
				Target:       &types.TargetDescription{Id: aws.String(me), Port: aws.Int32(443)},
				TargetHealth: &types.TargetHealth{State: types.TargetHealthStateEnumUnhealthy, Reason: types.TargetHealthReasonEnumFailedHealthChecks},
			},
		},
	}}
	r := New(f, []string{tg80, tg443})
	v, err := r.Withdrawn(context.Background(), self)
	if err != nil {
		t.Fatal(err)
	}
	want := ingresshealth.Verdict{Groups: []ingresshealth.Group{
		{TargetGroup: tg80, Self: []ingresshealth.Entry{{Port: 80, State: ingresshealth.StateUnhealthyDraining}}, OtherHealthy: 1},
		{TargetGroup: tg443, Self: []ingresshealth.Entry{{Port: 443, State: ingresshealth.StateUnhealthy, Reason: "Target.FailedHealthChecks"}}, OtherHealthy: 2},
	}}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("verdict\n got %+v\nwant %+v", v, want)
	}
	if !v.Withdrawn() || !v.OthersHealthy() {
		t.Fatalf("withdrawn %v others %v", v.Withdrawn(), v.OthersHealthy())
	}
	// One read per group per call, and never a Targets filter: the peer
	// count comes from the same response.
	if len(f.healthIn) != 2 {
		t.Fatalf("%d reads", len(f.healthIn))
	}
	for i, in := range f.healthIn {
		if in.Targets != nil || in.Include != nil {
			t.Fatalf("read %d filtered: %+v", i, in)
		}
		if got := aws.ToString(in.TargetGroupArn); got != []string{tg80, tg443}[i] {
			t.Fatalf("read %d asked %s", i, got)
		}
	}
}

func TestWithdrawnStateMapping(t *testing.T) {
	for _, c := range []struct {
		state     types.TargetHealthStateEnum
		withdrawn bool
	}{
		{types.TargetHealthStateEnumUnhealthy, true},
		{types.TargetHealthStateEnumUnhealthyDraining, true},
		{types.TargetHealthStateEnumHealthy, false},
		{types.TargetHealthStateEnumInitial, false},
		{types.TargetHealthStateEnumDraining, false},
		{types.TargetHealthStateEnumUnused, false},
		{types.TargetHealthStateEnumUnavailable, false},
		{"some.new.state", false},
	} {
		t.Run(string(c.state), func(t *testing.T) {
			f := &fakeAPI{health: map[string][]types.TargetHealthDescription{
				tg80: {target(me, 80, c.state), target(peer, 80, types.TargetHealthStateEnumHealthy)},
			}}
			v, err := New(f, []string{tg80}).Withdrawn(context.Background(), self)
			if err != nil {
				t.Fatal(err)
			}
			if got := v.Groups[0].State(); string(got) != string(c.state) {
				t.Fatalf("state %q", got)
			}
			if v.Withdrawn() != c.withdrawn {
				t.Fatalf("withdrawn = %v", v.Withdrawn())
			}
		})
	}
}

// Only this instance on its registered ports is this box. The same instance
// on a port it was not told about is ignored (neither self nor a peer), and
// a peer that is not healthy is not counted.
func TestWithdrawnMatchesInstanceAndPort(t *testing.T) {
	f := &fakeAPI{health: map[string][]types.TargetHealthDescription{
		tg80: {
			target(me, 8080, types.TargetHealthStateEnumHealthy),
			target(me, 80, types.TargetHealthStateEnumUnhealthy),
			target(peer, 80, types.TargetHealthStateEnumDraining),
			target(peer2, 80, types.TargetHealthStateEnumInitial),
			{Target: nil, TargetHealth: &types.TargetHealth{State: types.TargetHealthStateEnumHealthy}},
			{Target: &types.TargetDescription{Id: aws.String(peer)}, TargetHealth: nil},
		},
	}}
	v, err := New(f, []string{tg80}).Withdrawn(context.Background(), self)
	if err != nil {
		t.Fatal(err)
	}
	g := v.Groups[0]
	if !reflect.DeepEqual(g.Self, []ingresshealth.Entry{{Port: 80, State: ingresshealth.StateUnhealthy}}) {
		t.Fatalf("self %+v", g.Self)
	}
	if g.OtherHealthy != 0 || v.OthersHealthy() {
		t.Fatalf("other healthy %d", g.OtherHealthy)
	}

	// Not registered at all: absent, never withdrawn.
	f.health[tg80] = []types.TargetHealthDescription{target(peer, 80, types.TargetHealthStateEnumHealthy)}
	v, err = New(f, []string{tg80}).Withdrawn(context.Background(), self)
	if err != nil {
		t.Fatal(err)
	}
	if v.Groups[0].State() != ingresshealth.StateAbsent || v.Withdrawn() || v.Groups[0].OtherHealthy != 1 {
		t.Fatalf("absent: %+v", v.Groups[0])
	}
}

func TestWithdrawnReadErrorNamesTheGroup(t *testing.T) {
	f := &fakeAPI{
		health:    map[string][]types.TargetHealthDescription{tg80: {target(me, 80, types.TargetHealthStateEnumUnhealthy)}},
		healthErr: map[string]error{tg443: errors.New("AccessDenied")},
	}
	v, err := New(f, []string{tg80, tg443}).Withdrawn(context.Background(), self)
	if err == nil || !strings.Contains(err.Error(), tg443) || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("err %v", err)
	}
	// tg80 alone looks withdrawn; a partial verdict must not be returned.
	if len(v.Groups) != 0 || v.Withdrawn() {
		t.Fatalf("partial verdict %+v", v)
	}
}

func attrs(kv ...string) []types.TargetGroupAttribute {
	var out []types.TargetGroupAttribute
	for i := 0; i < len(kv); i += 2 {
		out = append(out, types.TargetGroupAttribute{Key: aws.String(kv[i]), Value: aws.String(kv[i+1])})
	}
	return out
}

func TestRetention(t *testing.T) {
	const term, interval = "target_health_state.unhealthy.connection_termination.enabled", "target_health_state.unhealthy.draining_interval_seconds"
	f := &fakeAPI{attrs: map[string][]types.TargetGroupAttribute{
		tg80:  attrs("deregistration_delay.timeout_seconds", "30", term, "false", interval, "180"),
		tg443: attrs(term, "true", interval, "0"),
	}}
	got, err := New(f, []string{tg80, tg443}).Retention(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []ingresshealth.Retention{
		{TargetGroup: tg80, TerminationOff: true, DrainingInterval: 180 * time.Second},
		{TargetGroup: tg443, TerminationOff: false, DrainingInterval: 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("retention\n got %+v\nwant %+v", got, want)
	}
	if !got[0].OK() || got[1].OK() {
		t.Fatalf("OK: %v %v", got[0].OK(), got[1].OK())
	}

	// Missing or unreadable settings fail safe: termination on, interval 0.
	for name, a := range map[string][]types.TargetGroupAttribute{
		"missing":       nil,
		"garbage":       attrs(term, "no", interval, "three minutes"),
		"interval only": attrs(interval, "600"),
		"negative":      attrs(term, "false", interval, "-5"),
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeAPI{attrs: map[string][]types.TargetGroupAttribute{tg80: a}}
			got, err := New(f, []string{tg80}).Retention(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if got[0].OK() {
				t.Fatalf("accepted %+v", got[0])
			}
		})
	}

	f = &fakeAPI{attrsErr: map[string]error{tg80: errors.New("Throttling")}}
	if got, err := New(f, []string{tg80}).Retention(context.Background()); got != nil || err == nil || !strings.Contains(err.Error(), tg80) || !strings.Contains(err.Error(), "Throttling") {
		t.Fatalf("err %v", err)
	}
}

// The adapter satisfies the core's interface.
var _ ingresshealth.Reader = (*Reader)(nil)

// A self registration with no health data is unknown, never dropped: one
// port unhealthy and the other unreported must not read as withdrawn.
func TestWithdrawnSelfWithMissingHealthIsUnknown(t *testing.T) {
	for name, th := range map[string]*types.TargetHealth{
		"nil health":  nil,
		"empty state": {},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeAPI{health: map[string][]types.TargetHealthDescription{
				tg80: {
					target(me, 80, types.TargetHealthStateEnumUnhealthy),
					{Target: &types.TargetDescription{Id: aws.String(me), Port: aws.Int32(443)}, TargetHealth: th},
					target(peer, 80, types.TargetHealthStateEnumHealthy),
				},
			}}
			v, err := New(f, []string{tg80}).Withdrawn(context.Background(), self)
			if err != nil {
				t.Fatal(err)
			}
			g := v.Groups[0]
			want := []ingresshealth.Entry{{Port: 80, State: ingresshealth.StateUnhealthy}, {Port: 443, State: ingresshealth.StateUnknown}}
			if !reflect.DeepEqual(g.Self, want) {
				t.Fatalf("self %+v", g.Self)
			}
			if v.Withdrawn() || g.State() != ingresshealth.StateUnknown {
				t.Fatalf("withdrawn %v state %q", v.Withdrawn(), g.State())
			}
			if g.OtherHealthy != 1 {
				t.Fatalf("other healthy %d", g.OtherHealthy)
			}
		})
	}
}
