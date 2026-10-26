package host

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
)

// r2.10: the owner is set by agentEntry itself, before the agent starts,
// on a box with no switches set; deleting the SetSelf call in agentEntry
// fails this. The self set first stands for one left by an earlier test.
func TestAgentEntrySetsOwnerBeforeRun(t *testing.T) {
	ctx := context.Background()
	fx := locktest.NewLockFixture(t)
	lease.SetSelf(hafresh.Self{Ref: "stale"})
	var owner string
	agentEntry(envOf(nil), nil, groupReferenceBackoff, t.Logf, func() hafresh.Self { return hafresh.Self{Ref: "ie-box", IID: "i-0abc"} }, func() {
		h, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
		if err != nil {
			t.Fatal(err)
		}
		owner = fx.LockOwner("instances/h")
		h.Release(ctx)
	})
	if o, ok := hafresh.ParseOwner(owner); !ok || o.Ref != "ie-box" || o.IID != "i-0abc" {
		t.Fatalf("%q", owner)
	}
}

// The box's reference is its metrics label; its instance id comes from one
// identity-document read, "" when that read fails.
func TestHASelfNowNamesTheBox(t *testing.T) {
	f := &fakeIMDS{doc: `{"accountId":"123456789012","instanceId":"i-0a61f580df1acfa65"}`}
	getenv := envOf(map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-box"})
	want := metricsBoxLabel(getenv, readMachineID())
	if got := haSelfNow(getenv, imdsClient(f)); got != (hafresh.Self{Ref: want, IID: "i-0a61f580df1acfa65"}) ||
		!slices.Equal(f.calls, []string{"PUT /latest/api/token", "GET " + imdsIdentityDocument}) {
		t.Fatalf("%+v after %q, want ref %q", got, f.calls, want)
	}
	f.status = http.StatusInternalServerError
	if got := haSelfNow(getenv, imdsClient(f)); got != (hafresh.Self{Ref: want}) {
		t.Fatalf("IMDS failing: %+v", got)
	}
}

// failingFor answers 500 to the first n identity-document reads.
type failingFor struct {
	*fakeIMDS
	n int
}

func (f *failingFor) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == imdsIdentityDocument {
		if f.n--; f.n >= 0 {
			f.status = http.StatusInternalServerError
		} else {
			f.status = 0
		}
	}
	return f.fakeIMDS.RoundTrip(r)
}

// An instance id the startup read missed is asked for again on each tick
// until it answers, then set once, with the reference; the retry ends
// there, or when its context does.
func TestHASelfRetrySetsALateInstanceID(t *testing.T) {
	f := &failingFor{fakeIMDS: &fakeIMDS{doc: `{"instanceId":"i-0abc"}`}, n: 2}
	getenv := envOf(map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-box"})
	var set []hafresh.Self
	done := make(chan struct{})
	go func() {
		defer close(done)
		haSelfRetry(context.Background(), getenv, &http.Client{Transport: f}, time.Millisecond, func(s hafresh.Self) { set = append(set, s) })
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never ended")
	}
	if want := (hafresh.Self{Ref: metricsBoxLabel(getenv, readMachineID()), IID: "i-0abc"}); len(set) != 1 || set[0] != want || len(f.calls) != 6 {
		t.Fatalf("set %+v after %d requests, want once %+v after 3 reads", set, len(f.calls), want)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	haSelfRetry(ctx, getenv, imdsClient(&fakeIMDS{status: 500}), time.Hour, func(hafresh.Self) { t.Fatal("set with no instance id") })
}
