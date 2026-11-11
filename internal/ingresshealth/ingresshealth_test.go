package ingresshealth

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	acct   = "123456789012"
	region = "eu-west-1"
	tg80   = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-80/0123456789abcdef"
	tg443  = "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-443/fedcba9876543210"
)

// Only unhealthy and unhealthy.draining mean the load balancer has stopped
// sending this box new flows. draining and unused are deregistration, which
// AWS says may still receive new connections while it propagates.
func TestStateWithdrawn(t *testing.T) {
	for s, want := range map[State]bool{
		StateUnhealthy:         true,
		StateUnhealthyDraining: true,
		StateHealthy:           false,
		StateInitial:           false,
		StateDraining:          false,
		StateUnused:            false,
		StateUnavailable:       false,
		StateAbsent:            false,
		StateUnknown:           false,
		State("future.state"):  false,
		State(""):              false,
	} {
		if got := s.Withdrawn(); got != want {
			t.Errorf("%q.Withdrawn() = %v, want %v", s, got, want)
		}
	}
}

func TestGroupAndVerdict(t *testing.T) {
	e := func(port int32, s State) Entry { return Entry{Port: port, State: s} }
	cases := []struct {
		name               string
		g                  Group
		withdrawn, healthy bool
		state              State
	}{
		{"not registered", Group{}, false, false, StateAbsent},
		{"healthy", Group{Self: []Entry{e(80, StateHealthy)}}, false, true, StateHealthy},
		{"unhealthy", Group{Self: []Entry{e(80, StateUnhealthy)}}, true, false, StateUnhealthy},
		{"unhealthy.draining", Group{Self: []Entry{e(80, StateUnhealthyDraining)}}, true, false, StateUnhealthyDraining},
		{"draining", Group{Self: []Entry{e(80, StateDraining)}}, false, false, StateDraining},
		{"unused", Group{Self: []Entry{e(80, StateUnused)}}, false, false, StateUnused},
		{"one port still healthy", Group{Self: []Entry{e(80, StateUnhealthy), e(443, StateHealthy)}}, false, false, StateHealthy},
		{"both ports withdrawn", Group{Self: []Entry{e(80, StateUnhealthy), e(443, StateUnhealthyDraining)}}, true, false, StateUnhealthy},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.g.Withdrawn(); got != c.withdrawn {
				t.Errorf("Withdrawn = %v", got)
			}
			if got := c.g.Healthy(); got != c.healthy {
				t.Errorf("Healthy = %v", got)
			}
			if got := c.g.State(); got != c.state {
				t.Errorf("State = %q, want %q", got, c.state)
			}
		})
	}

	out := Group{TargetGroup: tg80, Self: []Entry{e(80, StateUnhealthy)}, OtherHealthy: 1}
	in := Group{TargetGroup: tg443, Self: []Entry{e(443, StateHealthy)}, OtherHealthy: 0}
	if (Verdict{}).Withdrawn() || (Verdict{}).OthersHealthy() {
		t.Fatal("an empty verdict proves nothing")
	}
	if v := (Verdict{Groups: []Group{out, in}}); v.Withdrawn() || v.OthersHealthy() {
		t.Fatalf("mixed verdict: withdrawn %v others %v", v.Withdrawn(), v.OthersHealthy())
	}
	out2 := out
	out2.TargetGroup = tg443
	if v := (Verdict{Groups: []Group{out, out2}}); !v.Withdrawn() || !v.OthersHealthy() {
		t.Fatalf("withdrawn verdict: withdrawn %v others %v", v.Withdrawn(), v.OthersHealthy())
	}
}

func TestRetention(t *testing.T) {
	cases := []struct {
		r       Retention
		problem string
	}{
		{Retention{TerminationOff: true, DrainingInterval: 180 * time.Second}, ""},
		{Retention{TerminationOff: true, DrainingInterval: 3600 * time.Second}, ""},
		{Retention{TerminationOff: false, DrainingInterval: 180 * time.Second}, "unhealthy connection termination is on"},
		{Retention{TerminationOff: true, DrainingInterval: 179 * time.Second}, "draining interval 2m59s is below 3m0s"},
		{Retention{}, "unhealthy connection termination is on"},
	}
	for _, c := range cases {
		if got := c.r.Problem(); got != c.problem {
			t.Errorf("%+v: Problem = %q, want %q", c.r, got, c.problem)
		}
		if c.r.OK() != (c.problem == "") {
			t.Errorf("%+v: OK = %v", c.r, c.r.OK())
		}
	}
}

func TestParseTargetGroups(t *testing.T) {
	got, err := ParseTargetGroups(tg80+", "+tg443, acct, region)
	if err != nil || !reflect.DeepEqual(got, []string{tg80, tg443}) {
		t.Fatalf("ParseTargetGroups = %v, %v", got, err)
	}
	if got, err := ParseTargetGroups(tg80, acct, region); err != nil || !reflect.DeepEqual(got, []string{tg80}) {
		t.Fatalf("one ARN = %v, %v", got, err)
	}
	cn := "arn:aws-cn:elasticloadbalancing:cn-north-1:123456789012:targetgroup/edge/0123456789abcdef"
	if _, err := ParseTargetGroups(cn, acct, "cn-north-1"); err != nil {
		t.Fatalf("aws-cn partition refused: %v", err)
	}
	gov := "arn:aws-us-gov:elasticloadbalancing:us-gov-west-1:123456789012:targetgroup/edge/0123456789abcdef"
	if _, err := ParseTargetGroups(gov, acct, "us-gov-west-1"); err != nil {
		t.Fatalf("aws-us-gov partition refused: %v", err)
	}

	for _, c := range []struct{ name, value, account, region, want string }{
		{"empty value", "", acct, region, "entry 1 is empty"},
		{"blank value", "  ", acct, region, "entry 1 is empty"},
		{"trailing comma", tg80 + ",", acct, region, "entry 2 is empty"},
		{"empty middle", tg80 + ",," + tg443, acct, region, "entry 2 is empty"},
		{"duplicate", tg80 + "," + tg80, acct, region, "entry 2 repeats entry 1"},
		{"duplicate with spaces", tg80 + ", " + tg80 + " ", acct, region, "entry 2 repeats entry 1"},
		{"other account", strings.Replace(tg80, acct, "210987654321", 1), acct, region, "account 210987654321, not the box's 123456789012"},
		{"other region", strings.Replace(tg80, region, "us-east-1", 1), acct, region, "region us-east-1, not the box's eu-west-1"},
		{"load balancer ARN", "arn:aws:elasticloadbalancing:eu-west-1:123456789012:loadbalancer/net/ingress/0123456789abcdef", acct, region, "not a target group"},
		{"listener ARN", "arn:aws:elasticloadbalancing:eu-west-1:123456789012:listener/net/ingress/0123456789abcdef/0123456789abcdef", acct, region, "not a target group"},
		{"other service", "arn:aws:ec2:eu-west-1:123456789012:targetgroup/edge-80/0123456789abcdef", acct, region, "not an elasticloadbalancing ARN"},
		{"not an ARN", "edge-80", acct, region, "not an ARN"},
		{"bad partition", "arn:gcp:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-80/0123456789abcdef", acct, region, "partition"},
		{"short id", "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge-80/0123", acct, region, "not a target group"},
		{"extra path", tg80 + "/x", acct, region, "not a target group"},
		{"bad name", "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge_80/0123456789abcdef", acct, region, "not a target group"},
		{"inner space", "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/edge 80/0123456789abcdef", acct, region, "not a target group"},
		{"no box account", tg80, "", region, "the box's account is unknown"},
		{"no box region", tg80, acct, "", "the box's region is unknown"},
		// The box's own account and region are checked before they are used
		// as the expected values, so a caller that takes them from the
		// value itself (hostenv, which has no box identity) cannot pass a
		// malformed ARN through.
		{"box account not 12 digits", strings.Replace(tg80, acct, "abc", 1), "abc", region, "the box's account \"abc\" is not a 12-digit AWS account"},
		{"box account 11 digits", strings.Replace(tg80, acct, "12345678901", 1), "12345678901", region, "is not a 12-digit AWS account"},
		{"box region malformed", strings.Replace(tg80, region, "EU_WEST", 1), acct, "EU_WEST", "the box's region \"EU_WEST\" is not an AWS region"},
		{"box region no number", strings.Replace(tg80, region, "eu-west", 1), acct, "eu-west", "is not an AWS region"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseTargetGroups(c.value, c.account, c.region)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("ParseTargetGroups(%q) = %v, %v; want error containing %q", c.value, got, err, c.want)
			}
			if got != nil {
				t.Fatalf("a refusal returned ARNs %v", got)
			}
		})
	}
}

// The core package stays provider-neutral: the AWS SDK lives in the
// adapter (awstg), so hostenv and the drain driver can use these types
// without importing AWS.
func TestCoreImportsNoAWS(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if strings.HasPrefix(p, "github.com/aws/") || strings.HasSuffix(p, "/ingresshealth/awstg") {
				t.Errorf("%s imports %s", path, p)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no production files checked")
	}
}
