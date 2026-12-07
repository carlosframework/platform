package compute

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"sync"
	"time"
)

type Fake struct {
	LoseLaunchResponse        bool
	FailLaunch                error
	FailLaunchNumber          int
	InitialState              State
	TerminateIdentityMismatch bool
	mu                        sync.Mutex
	instances                 map[string]Instance
	tokens                    map[string]string
	specs                     map[string]LaunchSpec
	calls                     map[string]int
}

var _ Provisioner = (*Fake)(nil)

func NewFake() *Fake {
	return &Fake{instances: make(map[string]Instance), tokens: make(map[string]string), specs: make(map[string]LaunchSpec), calls: make(map[string]int)}
}
func (f *Fake) Launch(ctx context.Context, s LaunchSpec) (Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Launch"]++
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	if cloudID, ok := f.tokens[s.ClientToken]; ok && s.ClientToken != "" {
		if !reflect.DeepEqual(f.specs[cloudID], s) {
			return Instance{}, fmt.Errorf("%w: client token reused with different launch spec", ErrLaunchConflict)
		}
		return f.instances[cloudID], nil
	}
	if (f.FailLaunch != nil && f.FailLaunchNumber == 0) || (f.FailLaunchNumber > 0 && f.calls["Launch"] == f.FailLaunchNumber) {
		err := f.FailLaunch
		if err == nil {
			err = LaunchRejection{Reason: LaunchReasonCapacity}
		}
		return Instance{}, err
	}
	state := f.InitialState
	if state == "" {
		state = StatePending
	}
	cloudID := fmt.Sprintf("fake-instance-%d", len(f.instances)+1)
	a := Instance{CloudID: cloudID, Region: s.Region, Identity: s.Identity, State: state, LaunchedAt: time.Now().UTC()}
	f.instances[cloudID] = a
	s.SecurityGroups = slices.Clone(s.SecurityGroups)
	f.specs[cloudID] = s
	if s.ClientToken != "" {
		f.tokens[s.ClientToken] = cloudID
	}
	if f.LoseLaunchResponse {
		return Instance{}, errors.New("launch response lost")
	}
	return a, nil
}
func (f *Fake) Find(ctx context.Context, region string, id Identity) ([]Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Find"]++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.match(func(a Instance) bool { return a.Region == region && a.Identity == id }), nil
}
func (f *Fake) Terminate(ctx context.Context, region, cloudID string, want Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Terminate"]++
	if err := ctx.Err(); err != nil {
		return err
	}
	a, ok := f.instances[cloudID]
	if !ok || a.Region != region || a.Identity != want || f.TerminateIdentityMismatch {
		return ErrIdentityMismatch
	}
	a.State = StateTerminated
	f.instances[cloudID] = a
	return nil
}
func (f *Fake) ListDeployment(ctx context.Context, region, deployment string) ([]Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["ListDeployment"]++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f.match(func(a Instance) bool { return a.Region == region && a.Identity.Deployment == deployment }), nil
}
func (f *Fake) ConsoleOutput(ctx context.Context, region, cloudID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["ConsoleOutput"]++
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a, ok := f.instances[cloudID]
	if !ok || a.Region != region {
		return "", errors.New("instance not found")
	}
	return "", nil
}
func (f *Fake) SetState(cloudID string, state State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.instances[cloudID]; ok {
		a.State = state
		f.instances[cloudID] = a
	}
}
func (f *Fake) Calls() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int, len(f.calls))
	for k, v := range f.calls {
		out[k] = v
	}
	return out
}
func (f *Fake) match(accept func(Instance) bool) []Instance {
	var out []Instance
	for _, a := range f.instances {
		if accept(a) {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CloudID < out[j].CloudID })
	return out
}

func (f *Fake) Lookup(ctx context.Context, region, cloudID string) (Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls["Lookup"]++
	if err := ctx.Err(); err != nil {
		return Instance{}, err
	}
	a, ok := f.instances[cloudID]
	if !ok || a.Region != region {
		return Instance{}, os.ErrNotExist
	}
	return a, nil
}
func (f *Fake) SetIdentity(cloudID string, id Identity) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := f.instances[cloudID]; ok {
		a.Identity = id
		f.instances[cloudID] = a
	}
}
