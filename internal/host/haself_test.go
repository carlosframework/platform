package host

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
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
	agentEntry(envOf(map[string]string{"CARLOS_DATA_DIR": t.TempDir()}), nil, groupReferenceBackoff, t.Logf, func() hafresh.Self { return hafresh.Self{Ref: "ie-box", IID: "i-0abc"} }, func() {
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

// The box's reference is its metrics label; its instance id, account and
// region come from one identity-document read, "" when that read fails.
func TestHASelfNowNamesTheBox(t *testing.T) {
	withBootID(t, "") // these assert the IMDS identity; the boot has its own test
	f := &fakeIMDS{doc: `{"accountId":"111122223333","instanceId":"i-0a61f580df1acfa65","region":"eu-west-1"}`}
	getenv := envOf(map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-box"})
	want := metricsBoxLabel(getenv, readMachineID())
	if got := haSelfNow(getenv, imdsClient(f)); got != (hafresh.Self{Ref: want, IID: "i-0a61f580df1acfa65", Account: "111122223333", Region: "eu-west-1"}) ||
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
	withBootID(t, "") // these assert the IMDS identity; the boot has its own test
	f := &failingFor{fakeIMDS: &fakeIMDS{doc: `{"accountId":"111122223333","instanceId":"i-0abc","region":"eu-west-1"}`}, n: 2}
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
	if want := (hafresh.Self{Ref: metricsBoxLabel(getenv, readMachineID()), IID: "i-0abc", Account: "111122223333", Region: "eu-west-1"}); len(set) != 1 || set[0] != want || len(f.calls) != 6 {
		t.Fatalf("set %+v after %d requests, want once %+v after 3 reads", set, len(f.calls), want)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	haSelfRetry(ctx, getenv, imdsClient(&fakeIMDS{status: 500}), time.Hour, func(hafresh.Self) { t.Fatal("set with no instance id") })
}

// docSwitch serves a document that changes between reads.
type docSwitch struct {
	*fakeIMDS
	docs []string // the document each read gets; the last one repeats
	read int
}

func (d *docSwitch) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == imdsIdentityDocument {
		d.fakeIMDS.doc = d.docs[min(d.read, len(d.docs)-1)]
		d.read++
	}
	return d.fakeIMDS.RoundTrip(r)
}

// A document with an instance id but no region is not an identity yet:
// the retry waits for the tick that brings all of it, and sets it once.
func TestHASelfRetryWaitsForTheWholeIdentity(t *testing.T) {
	withBootID(t, "") // these assert the IMDS identity; the boot has its own test
	d := &docSwitch{fakeIMDS: &fakeIMDS{}, docs: []string{
		`{"accountId":"111122223333","instanceId":"i-0abc"}`,
		`{"accountId":"111122223333","instanceId":"i-0abc"}`,
		`{"accountId":"111122223333","instanceId":"i-0abc","region":"eu-west-1"}`,
	}}
	getenv := envOf(map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-box"})
	var set []hafresh.Self
	done := make(chan struct{})
	go func() {
		defer close(done)
		haSelfRetry(context.Background(), getenv, &http.Client{Transport: d}, time.Millisecond, func(s hafresh.Self) { set = append(set, s) })
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the retry never ended")
	}
	want := hafresh.Self{Ref: metricsBoxLabel(getenv, readMachineID()), IID: "i-0abc", Account: "111122223333", Region: "eu-west-1"}
	if len(set) != 1 || set[0] != want || d.read != 3 {
		t.Fatalf("set %+v after %d document reads, want once %+v after 3", set, d.read, want)
	}
}

// The production entry (the code RunAgent runs once the group reference
// is resolved): a startup identity with an instance id but no region
// starts the retry, and a later complete document reaches the lease
// identity. A complete startup identity starts nothing.
func TestAgentRetriesAPartialIdentity(t *testing.T) {
	withBootID(t, "") // these assert the IMDS identity; the boot has its own test
	t.Cleanup(func() { lease.SetSelf(hafresh.Self{}) })
	getenv := envOf(map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "pi-box"})
	ref := metricsBoxLabel(getenv, readMachineID())
	partial := hafresh.Self{Ref: ref, IID: "i-0abc", Account: "111122223333"}
	d := &docSwitch{fakeIMDS: &fakeIMDS{}, docs: []string{`{"accountId":"111122223333","instanceId":"i-0abc","region":"eu-west-1"}`}}
	lease.SetSelf(partial)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !startHASelfRetry(ctx, partial, getenv, &http.Client{Transport: d}, time.Millisecond, lease.SetSelf) {
		t.Fatal("a partial identity did not start the retry")
	}
	want := hafresh.Self{Ref: ref, IID: "i-0abc", Account: "111122223333", Region: "eu-west-1"}
	deadline := time.Now().Add(10 * time.Second)
	for lease.CurrentSelf() != want {
		if time.Now().After(deadline) {
			t.Fatalf("the lease identity stayed %+v, want %+v", lease.CurrentSelf(), want)
		}
		time.Sleep(time.Millisecond)
	}
	if startHASelfRetry(ctx, want, getenv, &http.Client{Transport: d}, time.Hour, lease.SetSelf) {
		t.Fatal("a complete identity started the retry")
	}
}

// withBootID points the boot id read at a file holding id for one test.
// Tests that use it set a package var, so they never run in parallel.
func withBootID(t *testing.T, id string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "boot_id")
	if err := os.WriteFile(p, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	was := bootIDPath
	bootIDPath = p
	t.Cleanup(func() { bootIDPath = was })
}

// #451: the kernel boot id, trimmed; "" for a missing or empty file.
func TestReadBootID(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "boot_id")
	os.WriteFile(p, []byte("3f1c0e2a-9b7d-4c1e-8f00-1a2b3c4d5e6f\n"), 0o600)
	if got := readBootID(p); got != "3f1c0e2a-9b7d-4c1e-8f00-1a2b3c4d5e6f" {
		t.Fatalf("%q", got)
	}
	if got := readBootID(filepath.Join(dir, "missing")); got != "" {
		t.Fatalf("missing: %q", got)
	}
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, nil, 0o600)
	if got := readBootID(empty); got != "" {
		t.Fatalf("empty: %q", got)
	}
}

// The lease identity carries the boot, with IMDS answering or not, and the
// boot does not make an identity Complete.
func TestHASelfNowCarriesTheBoot(t *testing.T) {
	withBootID(t, "b9")
	getenv := envOf(nil)
	f := &fakeIMDS{status: http.StatusInternalServerError}
	got := haSelfNow(getenv, imdsClient(f))
	if got.Boot != "b9" || got.IID != "" || got.Complete() {
		t.Fatalf("IMDS failing: %+v", got)
	}
}
