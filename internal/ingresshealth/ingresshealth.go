// Package ingresshealth answers the W6 ingress drain's one question about
// the load balancer (fixed-edge ingress drain spec §4.1, §4.2 step 2): has
// it stopped sending this box new flows? It holds the provider-neutral
// shape of the answer and the interface the drain driver reads it through.
// The AWS adapter, which reads Elastic Load Balancing's own target health,
// is the awstg subpackage; this package imports no cloud SDK, so a box off
// AWS builds it and simply has no reader and no drain.
//
// A reader makes one read per call. Polling, the settle and the cap are
// the driver's.
package ingresshealth

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// State is a target's health as the load balancer reports it. The values
// are Elastic Load Balancing's, kept as strings so a state the code has
// never seen is carried through and counts as not withdrawn.
type State string

const (
	StateInitial           State = "initial"
	StateHealthy           State = "healthy"
	StateUnhealthy         State = "unhealthy"
	StateUnhealthyDraining State = "unhealthy.draining"
	StateUnused            State = "unused"
	StateDraining          State = "draining"
	StateUnavailable       State = "unavailable"
	// StateAbsent is this package's own: the target group listed no entry
	// for this box at all.
	StateAbsent State = "absent"
	// StateUnknown is this package's own: the target group listed this
	// box but reported no health for it. Never withdrawn.
	StateUnknown State = "unknown"
)

// Withdrawn reports whether s means the load balancer sends the target no
// new flows. Only unhealthy and unhealthy.draining do. draining and unused
// are deregistration, and AWS notes a deregistering target may still get
// new connections while the change propagates; the ingress drain never
// deregisters, so seeing them means something else is going on.
func (s State) Withdrawn() bool {
	return s == StateUnhealthy || s == StateUnhealthyDraining
}

// Self is how a reader finds this box's own entries in a target group's
// unfiltered answer: by instance id, on the ports it is registered on (80
// and 443). An empty Ports matches the instance on any port.
type Self struct {
	InstanceID string
	Ports      []int32
}

// Entry is one of this box's registrations in a target group.
type Entry struct {
	Port   int32
	State  State
	Reason string // the load balancer's reason code, when it gives one
}

// Group is one target group's answer at one read.
type Group struct {
	TargetGroup string
	// Self is this box's entries, in the order the load balancer listed
	// them. Empty when the box is not registered in the group.
	Self []Entry
	// OtherHealthy counts the group's healthy targets that are not this
	// box, from the same response. Zero means the load balancer may fail
	// open (spec §8).
	OtherHealthy int
}

// Withdrawn reports whether the group lists this box and every entry it
// lists is withdrawn.
func (g Group) Withdrawn() bool {
	if len(g.Self) == 0 {
		return false
	}
	for _, e := range g.Self {
		if !e.State.Withdrawn() {
			return false
		}
	}
	return true
}

// Healthy reports whether the group lists this box and every entry is
// healthy. The drain's "healthy at start" check reads it.
func (g Group) Healthy() bool {
	if len(g.Self) == 0 {
		return false
	}
	for _, e := range g.Self {
		if e.State != StateHealthy {
			return false
		}
	}
	return true
}

// State summarises the group for a report: StateAbsent with no entry, the
// first entry that is not withdrawn if there is one (the one holding the
// drain up), and otherwise the first entry's.
func (g Group) State() State {
	if len(g.Self) == 0 {
		return StateAbsent
	}
	for _, e := range g.Self {
		if !e.State.Withdrawn() {
			return e.State
		}
	}
	return g.Self[0].State
}

// Verdict is one read of every target group the box is registered in.
type Verdict struct {
	Groups []Group
}

// Withdrawn reports whether every group has withdrawn this box. A verdict
// with no groups proves nothing and is not withdrawn.
func (v Verdict) Withdrawn() bool {
	if len(v.Groups) == 0 {
		return false
	}
	for _, g := range v.Groups {
		if !g.Withdrawn() {
			return false
		}
	}
	return true
}

// OthersHealthy reports whether every group has at least one healthy
// target other than this box. A verdict with no groups has none.
func (v Verdict) OthersHealthy() bool {
	if len(v.Groups) == 0 {
		return false
	}
	for _, g := range v.Groups {
		if g.OtherHealthy < 1 {
			return false
		}
	}
	return true
}

// MinDrainingInterval is the shortest unhealthy draining interval the drain
// accepts: the 90 s cap, 10 s settle and 30 s connection wait are 130 s,
// with 50 s of margin (spec §8).
const MinDrainingInterval = 180 * time.Second

// Retention is a target group's handling of connections to a target that
// turns unhealthy. The drain needs those connections kept, not reset.
type Retention struct {
	TargetGroup string
	// TerminationOff is true when the group does not reset connections to
	// a target the moment it turns unhealthy. The load balancer's default
	// is to reset them, so an unreadable or missing setting is false.
	TerminationOff bool
	// DrainingInterval is how long an unhealthy target keeps its existing
	// connections. Zero when unreadable or missing.
	DrainingInterval time.Duration
}

// Problem says why r does not keep connections long enough for the drain,
// or "" when it does.
func (r Retention) Problem() string {
	if !r.TerminationOff {
		return "unhealthy connection termination is on"
	}
	if r.DrainingInterval < MinDrainingInterval {
		return fmt.Sprintf("draining interval %s is below %s", r.DrainingInterval, MinDrainingInterval)
	}
	return ""
}

// OK reports whether r keeps connections long enough for the drain.
func (r Retention) OK() bool { return r.Problem() == "" }

// Reader reads the load balancer's view of this box. Each call is one read
// of every target group the reader was built with.
type Reader interface {
	// Withdrawn reads every target group's health once. On a read error
	// it returns an empty verdict (never a partial one, which could look
	// withdrawn) and an error naming the target group.
	Withdrawn(ctx context.Context, self Self) (Verdict, error)
	// Retention reads every target group's unhealthy-connection settings
	// once, one entry per group in order; on a read error, none and an
	// error naming the group. The drain calls it once, before its first
	// poll.
	Retention(ctx context.Context) ([]Retention, error)
}

var (
	arnPartition = regexp.MustCompile(`^aws(-[a-z]+)*$`)
	// targetGroupResource is ELB's target group resource: a name of 1 to
	// 32 letters, digits and hyphens, and a 16-hex-digit id.
	targetGroupResource = regexp.MustCompile(`^targetgroup/[A-Za-z0-9-]{1,32}/[0-9a-f]{16}$`)
	// awsAccount is an AWS account id: exactly 12 digits.
	awsAccount = regexp.MustCompile(`^[0-9]{12}$`)
	// awsRegion is an AWS region code such as eu-west-1, us-gov-west-1 or
	// cn-north-1: lower-case words joined by hyphens, ending in a number.
	awsRegion = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
)

// ParseTargetGroups parses CARLOS_INGRESS_TARGET_GROUPS: a comma-separated
// list of target group ARNs, each in the box's own account and region. It
// refuses the whole value on an empty entry (so an empty value is refused;
// callers treat a missing key as "no drain" before calling), a repeated
// entry, or any entry that is not an Elastic Load Balancing target group
// ARN in account and region. account must be 12 digits and region an AWS
// region code, or nothing is accepted. Spaces around entries are ignored.
func ParseTargetGroups(value, account, region string) ([]string, error) {
	if account == "" {
		return nil, fmt.Errorf("ingress target groups: the box's account is unknown")
	}
	if region == "" {
		return nil, fmt.Errorf("ingress target groups: the box's region is unknown")
	}
	// Checked on their own form before they are the expected values: a
	// caller without the box's identity (hostenv at write and seed) takes
	// them from the value itself, and equality alone would then pass a
	// malformed ARN that agrees with itself.
	if !awsAccount.MatchString(account) {
		return nil, fmt.Errorf("ingress target groups: the box's account %q is not a 12-digit AWS account", account)
	}
	if !awsRegion.MatchString(region) {
		return nil, fmt.Errorf("ingress target groups: the box's region %q is not an AWS region", region)
	}
	var out []string
	seen := map[string]int{}
	for i, raw := range strings.Split(value, ",") {
		n := i + 1
		arn := strings.TrimSpace(raw)
		if arn == "" {
			return nil, fmt.Errorf("ingress target groups: entry %d is empty", n)
		}
		if first, ok := seen[arn]; ok {
			return nil, fmt.Errorf("ingress target groups: entry %d repeats entry %d", n, first)
		}
		seen[arn] = n
		if err := checkTargetGroupARN(arn, account, region); err != nil {
			return nil, fmt.Errorf("ingress target groups: entry %d %q: %w", n, arn, err)
		}
		out = append(out, arn)
	}
	return out, nil
}

func checkTargetGroupARN(arn, account, region string) error {
	parts := strings.Split(arn, ":")
	if len(parts) != 6 || parts[0] != "arn" {
		return fmt.Errorf("not an ARN")
	}
	if !arnPartition.MatchString(parts[1]) {
		return fmt.Errorf("partition %q is not an AWS partition", parts[1])
	}
	if parts[2] != "elasticloadbalancing" {
		return fmt.Errorf("not an elasticloadbalancing ARN")
	}
	if parts[3] != region {
		return fmt.Errorf("region %s, not the box's %s", parts[3], region)
	}
	if parts[4] != account {
		return fmt.Errorf("account %s, not the box's %s", parts[4], account)
	}
	if !targetGroupResource.MatchString(parts[5]) {
		return fmt.Errorf("not a target group")
	}
	return nil
}
