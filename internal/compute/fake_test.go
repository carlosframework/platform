package compute

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
)

func spec(token string) LaunchSpec {
	return LaunchSpec{Identity: Identity{"deployment", "fleet", "box", "operation"}, Region: "region", InstanceType: "small", Image: "image", Subnet: "subnet", SecurityGroups: []string{"group"}, RootGB: 20, UserData: "data", ClientToken: token}
}
func TestFakeClientToken(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	s := spec("one")
	a, e := f.Launch(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	b, e := f.Launch(ctx, s)
	if e != nil || a.CloudID != b.CloudID {
		t.Fatalf("retry: %v %v", b, e)
	}
	// A changed request under a used token proves an instance may exist: it
	// is a conflict, never a rejection that could release the reservation.
	s.RootGB++
	if _, e = f.Launch(ctx, s); !errors.Is(e, ErrLaunchConflict) || errors.Is(e, ErrLaunchRejected) {
		t.Fatalf("changed spec: %v", e)
	}
	if got, _ := f.Find(ctx, s.Region, s.Identity); len(got) != 1 || got[0].CloudID != a.CloudID {
		t.Fatal("conflict hid the existing instance", got)
	}
	s.RootGB--
	s.ClientToken = "two"
	b, e = f.Launch(ctx, s)
	if e != nil || b.CloudID == a.CloudID {
		t.Fatalf("new token: %v %v", b, e)
	}
	got, _ := f.Find(ctx, s.Region, s.Identity)
	if len(got) != 2 {
		t.Fatal(got)
	}
	s.Identity.Deployment = "other"
	got, _ = f.Find(ctx, s.Region, s.Identity)
	if len(got) != 0 {
		t.Fatal(got)
	}
	got, _ = f.ListDeployment(ctx, "elsewhere", "deployment")
	if len(got) != 0 {
		t.Fatal(got)
	}
	got, _ = f.ListDeployment(ctx, "region", "deployment")
	if len(got) != 2 {
		t.Fatal(got)
	}
}
func TestFakeLostLaunchResponse(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.LoseLaunchResponse = true
	s := spec("one")
	if _, err := f.Launch(ctx, s); err == nil || errors.Is(err, ErrLaunchRejected) {
		t.Fatalf("expected ambiguous error: %v", err)
	}
	got, _ := f.Find(ctx, s.Region, s.Identity)
	if len(got) != 1 {
		t.Fatal(got)
	}
	f.SetState(got[0].CloudID, StateTerminated)
	got, _ = f.Find(ctx, s.Region, s.Identity)
	if len(got) != 1 || got[0].State != StateTerminated {
		t.Fatal(got)
	}
	a, err := f.Launch(ctx, s)
	if err != nil || a.CloudID != got[0].CloudID {
		t.Fatalf("retry: %v %v", a, err)
	}
}
func TestFakeIdentityTerminate(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	s := spec("one")
	a, _ := f.Launch(ctx, s)
	for i := 0; i < 4; i++ {
		want := s.Identity
		fields := []*string{&want.Deployment, &want.Fleet, &want.Label, &want.Operation}
		*fields[i] = "other"
		if err := f.Terminate(ctx, s.Region, a.CloudID, want); !errors.Is(err, ErrIdentityMismatch) {
			t.Fatal(err)
		}
		got, _ := f.Find(ctx, s.Region, s.Identity)
		if got[0].State != a.State {
			t.Fatal(got)
		}
	}
	if err := f.Terminate(ctx, "other", a.CloudID, s.Identity); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatal(err)
	}
	if err := f.Terminate(ctx, s.Region, a.CloudID, s.Identity); err != nil {
		t.Fatal(err)
	}
	got, _ := f.Find(ctx, s.Region, s.Identity)
	if got[0].State != StateTerminated {
		t.Fatal(got)
	}
	f = NewFake()
	f.TerminateIdentityMismatch = true
	a, _ = f.Launch(ctx, s)
	if err := f.Terminate(ctx, s.Region, a.CloudID, s.Identity); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatal(err)
	}
	got, _ = f.Find(ctx, s.Region, s.Identity)
	if got[0].State != a.State {
		t.Fatal(got)
	}
}
func TestFakeNthCapacityFailure(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.FailLaunchNumber = 3
	for _, token := range []string{"one", "two", "three"} {
		_, err := f.Launch(ctx, spec(token))
		if (token == "three") != errors.Is(err, ErrLaunchRejected) {
			t.Fatal(token, err)
		}
	}
	got, _ := f.ListDeployment(ctx, "region", "deployment")
	if len(got) != 2 {
		t.Fatal(got)
	}
}
func TestLaunchRejectionReason(t *testing.T) {
	wrapped := fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", LaunchRejection{Reason: LaunchReasonCapacity}))
	if !errors.Is(wrapped, ErrLaunchRejected) || LaunchRejectionReason(wrapped) != LaunchReasonCapacity {
		t.Fatalf("wrapped twice: %v %q", wrapped, LaunchRejectionReason(wrapped))
	}
	if got := (LaunchRejection{Reason: LaunchReasonInstanceLimit}).Error(); got != "launch rejected: instance_limit" {
		t.Fatal(got)
	}
	for _, r := range []LaunchReason{LaunchReasonCapacity, LaunchReasonInstanceLimit, LaunchReasonSettings, LaunchReasonOther} {
		if got := LaunchRejectionReason(LaunchRejection{Reason: r}); got != r {
			t.Fatal(r, got)
		}
	}
	// Only the four fixed values survive: anything else an adapter or a
	// wrapper put in the field reads as other.
	for _, err := range []error{nil, ErrLaunchRejected, fmt.Errorf("%w: capacity", ErrLaunchRejected), errors.New("capacity"), LaunchRejection{Reason: "provider said: no"}, LaunchRejection{}} {
		if got := LaunchRejectionReason(err); got != LaunchReasonOther {
			t.Fatalf("%v: %q", err, got)
		}
	}
	// The fake's numbered failure is a capacity rejection.
	f := NewFake()
	f.FailLaunchNumber = 1
	if _, err := f.Launch(context.Background(), spec("one")); !errors.Is(err, ErrLaunchRejected) || LaunchRejectionReason(err) != LaunchReasonCapacity {
		t.Fatal(err)
	}
}
func TestFakeConcurrentCalls(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.InitialState = StateRunning
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			a, err := f.Launch(ctx, spec("one"))
			if err != nil {
				t.Error(err)
				return
			}
			f.SetState(a.CloudID, StateRunning)
			f.Find(ctx, "region", spec("one").Identity)
			f.ListDeployment(ctx, "region", "deployment")
			f.ConsoleOutput(ctx, "region", a.CloudID)
			f.Calls()
		})
	}
	wg.Wait()
	calls := f.Calls()
	if calls["Launch"] != 20 {
		t.Fatal(calls)
	}
	calls["Launch"] = 0
	if f.Calls()["Launch"] != 20 {
		t.Fatal("aliased counters")
	}
}

func TestFakeLookupIgnoresIdentityTags(t *testing.T) {
	f := NewFake()
	ctx := context.Background()
	want := Identity{Deployment: "deployment", Fleet: "production", Label: "box-1", Operation: "operation"}
	a, err := f.Launch(ctx, LaunchSpec{Identity: want, Region: "region", ClientToken: "token"})
	if err != nil {
		t.Fatal(err)
	}
	f.SetIdentity(a.CloudID, Identity{Deployment: "foreign"})
	matches, err := f.Find(ctx, a.Region, want)
	if err != nil || len(matches) != 0 {
		t.Fatal("identity lookup was not empty", err)
	}
	got, err := f.Lookup(ctx, a.Region, a.CloudID)
	if err != nil || got.CloudID != a.CloudID || got.Identity == want {
		t.Fatal("exact lookup lost instance", got, err)
	}
	if _, err = f.Lookup(ctx, a.Region, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("missing exact ID was not definitive", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = f.Lookup(canceled, a.Region, a.CloudID); !errors.Is(err, context.Canceled) {
		t.Fatal("lookup ignored cancellation", err)
	}
}
