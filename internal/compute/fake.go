package compute

import (
	"context"
	"fmt"
	"sync"
)

// MemBox is the in-memory fake's view of a launched instance. Exported so
// tests in this package (and Task 10's walk test) can assert on
// p.Boxes["fleet/label"] directly — UserData in particular, since it never
// round-trips through DescribeBox.
type MemBox struct {
	CloudID  string
	State    string // "pending"|"running"|"terminated"
	UserData string
	// Fleet is the identity TerminateBox checks against its fleet argument,
	// standing in for the real provisioner's carlos:managed-fleet tag.
	Fleet string
	// Region is recorded as the AWS implementation records it, and is
	// functionally ignored here: the fake has no regional estate to get
	// wrong. It exists so a walk test can assert the region it passed.
	Region string
}

// MemProvisioner is an in-memory Provisioner for walk tests: no AWS, no
// network, deterministic ids. It stays in this package (internal) —
// nothing outside compute needs to reach into its state.
type MemProvisioner struct {
	mu     sync.Mutex
	nextID int

	// Boxes maps fleet+"/"+label -> *MemBox. This is the deterministic
	// identity EnsureBox keys on — never a state file.
	Boxes map[string]*MemBox
	// byID maps cloudID -> the same *MemBox, for DescribeBox/TerminateBox
	// which only carry a cloud id.
	byID map[string]*MemBox
	// Profiles maps fleet -> profile name.
	Profiles map[string]string
	// FailNext, keyed by method name, is consumed one-shot: the next call
	// to that method fails with the given error, then the map entry is
	// gone and subsequent calls succeed normally.
	FailNext map[string]error
	// EnsureBoxCalls counts EnsureBox invocations that got PAST the failure
	// gate — the observable a concurrency test asserts on to prove two racing
	// provision walks did not both reach the launch (the real AWS double-launch
	// this fake cannot itself reproduce, since it dedups by (fleet, label) key).
	EnsureBoxCalls int
}

// NewMemProvisioner returns an empty fake.
func NewMemProvisioner() *MemProvisioner {
	return &MemProvisioner{
		Boxes:    map[string]*MemBox{},
		byID:     map[string]*MemBox{},
		Profiles: map[string]string{},
		FailNext: map[string]error{},
	}
}

// takeFailure consumes and returns FailNext[method], if any, under the
// caller's lock. Consumption happens before any state change so a failed
// call leaves state untouched.
func (p *MemProvisioner) takeFailure(method string) error {
	if err, ok := p.FailNext[method]; ok {
		delete(p.FailNext, method)
		return err
	}
	return nil
}

func (p *MemProvisioner) EnsureProfile(ctx context.Context, fleet, bucketARN string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureProfile"); err != nil {
		return "", err
	}
	if name, ok := p.Profiles[fleet]; ok {
		return name, nil
	}
	name := "carlos-fleet-" + fleet
	p.Profiles[fleet] = name
	return name, nil
}

func (p *MemProvisioner) EnsureBox(ctx context.Context, req BoxRequest) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureBox"); err != nil {
		return "", err
	}
	p.EnsureBoxCalls++
	key := req.Fleet + "/" + req.Label
	if b, ok := p.Boxes[key]; ok && b.State != "terminated" {
		return b.CloudID, nil
	}
	// A terminated instance does not count as carrying the tags: mint a
	// replacement. The old record stays reachable through byID (matching
	// EC2, where dead ids remain describable for a while) but Boxes now
	// points at the new one.
	p.nextID++
	b := &MemBox{
		CloudID:  fmt.Sprintf("i-fake-%d", p.nextID),
		State:    "running",
		UserData: req.UserData,
		Fleet:    req.Fleet,
		Region:   req.Region,
	}
	p.Boxes[key] = b
	p.byID[b.CloudID] = b
	return b.CloudID, nil
}

// DescribeBox ignores region: the fake has one flat estate, and the
// argument exists so callers thread the same value the AWS implementation
// genuinely needs.
func (p *MemProvisioner) DescribeBox(ctx context.Context, region, cloudID string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("DescribeBox"); err != nil {
		return "", err
	}
	b, ok := p.byID[cloudID]
	if !ok {
		return "absent", nil
	}
	return b.State, nil
}

// TerminateBox mirrors the interface's identity check: an id this fake KNOWS
// but which belongs to another fleet is a refusal, not a termination and not
// a success. An id it has never seen is absent, which succeeds.
func (p *MemProvisioner) TerminateBox(ctx context.Context, fleet, region, cloudID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("TerminateBox"); err != nil {
		return err
	}
	b, ok := p.byID[cloudID]
	if !ok {
		return nil
	}
	if b.Fleet != fleet {
		return fmt.Errorf("compute: box %s belongs to fleet %q, not %q — refusing to terminate", cloudID, b.Fleet, fleet)
	}
	b.State = "terminated"
	return nil
}

// ListBoxes answers every non-terminated instance carrying the fleet tag,
// ignoring region (the fake has one flat estate) — the reap's defensive sweep.
func (p *MemProvisioner) ListBoxes(ctx context.Context, region, fleet string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("ListBoxes"); err != nil {
		return nil, err
	}
	var ids []string
	for _, b := range p.byID {
		if b.Fleet == fleet && b.State != "terminated" {
			ids = append(ids, b.CloudID)
		}
	}
	return ids, nil
}

func (p *MemProvisioner) DeleteProfile(ctx context.Context, fleet string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("DeleteProfile"); err != nil {
		return err
	}
	delete(p.Profiles, fleet)
	return nil
}
