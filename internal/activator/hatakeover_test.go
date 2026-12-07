package activator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/termfence"
)

// Region HA P1b-1: a born-HA host whose holder box is terminated, and
// whose lease has expired, is taken over by the first wake at a surviving
// box. These run through the production Acquire against the lock fixture.

// heldByB is box b's HA lease on the host, expiring at expires.
const heldByB = "box/v1;ref=b;iid=i-b;pid=7;ha=1"

// terminatedOracle is an OwnerTerminated that answers yes, no or err for
// every id, and records the ids it was asked about.
type terminatedOracle struct {
	mu    sync.Mutex
	asked []string
	yes   map[string]bool
	err   error
	// unknown and refreshed are the forward path's (hafastcrash_test.go).
	unknown   map[string]bool
	refreshed []string
}

func (o *terminatedOracle) terminated(_ context.Context, iid string) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, iid)
	if o.err != nil {
		return false, o.err
	}
	return o.yes[iid], nil
}

func (o *terminatedOracle) calls() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.asked...)
}

// takeoverBackend is an HA backend whose host's lock is b's lease,
// expiring at expires, with oracle (nil: none wired) as OwnerTerminated.
func takeoverBackend(t *testing.T, expires time.Time, oracle *terminatedOracle) (*ExecBackend, registry.Route, []byte) {
	t.Helper()
	b, rt := haBackend(t, "shop.example.com")
	if oracle != nil {
		b.OwnerTerminated = oracle.terminated
	}
	if o, ok := hafresh.ParseOwner(heldByB); !ok || !o.HA || o.IID != "i-b" {
		t.Fatalf("fixture: %q does not parse as b's HA owner", heldByB)
	}
	body := leaseBody(t, heldByB, expires)
	putLockFor(t, b, rt, body)
	return b, rt, body
}

func lockBodyOf(b *ExecBackend, rt registry.Route) []byte {
	return haFixOf(b).fx.LockBody(b.Cfg.hibernatePrefix(rt.Host))
}

func TestTakeoverOfATerminatedHolder(t *testing.T) {
	ctx := context.Background()
	logs := captureLog(t)
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	b, rt, _ := takeoverBackend(t, time.Now().Add(-time.Minute), oracle)
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatalf("the terminated holder's expired lock was not taken: %v", err)
	}
	releaseHALease(t, l)
	if got := oracle.calls(); len(got) != 1 || got[0] != "i-b" {
		t.Fatalf("OwnerTerminated asked about %v, want [i-b]", got)
	}
	v, err := hafresh.DecodeLock(lockBodyOf(b, rt), "x")
	if err != nil {
		t.Fatal(err)
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !o.HA || o.Ref != "a" || o.IID != "i-a" || v.Lock.Generation != 10 || v.Lock.Release != nil {
		t.Fatalf("the taken lock is %+v, want this box's HA lease at generation 10", v.Lock)
	}
	if !strings.Contains(logs.String(), "HA lease acquired in") || !strings.Contains(logs.String(), "(holder terminated)") {
		t.Fatalf("the lease log does not say the holder was terminated:\n%s", logs)
	}
	if !strings.Contains(logs.String(), "activator: shop.example.com: the holder i-b is terminated (EC2) and its lease expired; taking the host over") {
		t.Fatalf("the activator did not log the takeover:\n%s", logs)
	}
	w, ok := b.haAcquired(rt.Host)
	if !ok || w.view.Absent || w.view.Lock.Release != nil || w.view.Lock.Owner != heldByB {
		t.Fatalf("the wake classified %+v, want b's expired lease and no marker", w.view)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh {
		t.Fatalf("restore after the takeover: fresh %v, err %v", fresh, err)
	}
	if restoreCalls(b) != 1 {
		t.Fatalf("%d replica restores, want 1", restoreCalls(b))
	}
	if !strings.Contains(logs.String(), "activator: shop.example.com: restored ("+hafresh.KeepNoMarker+")") {
		t.Fatalf("the restore's keep reason is not %s:\n%s", hafresh.KeepNoMarker, logs)
	}
}

// A terminated holder's lock is not taken before it expires (N-HA9): the
// wake is held, the cloud is not asked, nothing is written.
func TestTakeoverWaitsForExpiry(t *testing.T) {
	ctx := context.Background()
	oracle := &terminatedOracle{yes: map[string]bool{"i-b": true}}
	b, rt, body := takeoverBackend(t, time.Now().Add(10*time.Minute), oracle)
	_, err := b.Acquire(ctx, rt)
	var held *errLeaseHeld
	if !errors.As(err, &held) || held.holder != heldByB {
		t.Fatalf("an unexpired lock of a terminated holder: %v", err)
	}
	if got := oracle.calls(); len(got) != 0 {
		t.Fatalf("OwnerTerminated was asked about %v for an unexpired lock", got)
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the held wake wrote the lock")
	}
}

// A describe that fails proves nothing: the wake is refused, the lock
// stays b's, and the refusal is logged once a minute, not once a wake.
func TestTakeoverDescribeFailureKeepsHostDown(t *testing.T) {
	ctx := context.Background()
	logs := captureLog(t)
	oracle := &terminatedOracle{err: errors.New("RequestLimitExceeded")}
	b, rt, body := takeoverBackend(t, time.Now().Add(-time.Minute), oracle)
	for range 3 {
		_, err := b.Acquire(ctx, rt)
		var refused *errLeaseRefused
		if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonOtherExpired) {
			t.Fatalf("a failed describe: %v", err)
		}
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the refused wake wrote the lock")
	}
	if n := strings.Count(logs.String(), "RequestLimitExceeded (the host stays down"); n != 1 {
		t.Fatalf("the describe failure was logged %d times in three wakes, want 1:\n%s", n, logs)
	}
	if strings.Contains(logs.String(), "taking the host over") {
		t.Fatalf("a failed describe logged a takeover:\n%s", logs)
	}
}

// Without the oracle (P1a's wiring), another box's expired lock is never
// taken.
func TestNoTakeoverWithoutTheOracle(t *testing.T) {
	ctx := context.Background()
	b, rt, body := takeoverBackend(t, time.Now().Add(-time.Minute), nil)
	if b.ownerTerminated(ctx, rt) != nil {
		t.Fatal("a proof was built with no OwnerTerminated wired")
	}
	_, err := b.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || refused.reason != hafresh.ReasonOtherExpired {
		t.Fatalf("an expired lock of another box with no oracle: %v", err)
	}
	if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
		t.Fatal("the refused wake wrote the lock")
	}
}

type takeoverDiagnosticEC2 struct {
	calls int
	state ec2types.InstanceStateName
}

func (a *takeoverDiagnosticEC2) DescribeInstances(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	a.calls++
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{OwnerId: aws.String("111122223333"), Instances: []ec2types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &ec2types.InstanceState{Name: a.state}}}}}}, nil
}

func TestTakeoverLiveOwnerDiagnostic(t *testing.T) {
	t.Run("legacy boolean", func(t *testing.T) {
		logs := captureLog(t)
		b, rt, body := takeoverBackend(t, time.Now().Add(-time.Minute), &terminatedOracle{})
		for range 3 {
			held, err := b.Acquire(t.Context(), rt)
			if held != nil || err == nil {
				t.Fatalf("held=%v err=%v", held, err)
			}
		}
		if !strings.Contains(logs.String(), "not terminated") || strings.Contains(logs.String(), "still running") || strings.Contains(logs.String(), "EC2 did not answer") {
			t.Fatalf("legacy diagnostic: %s", logs)
		}
		if strings.Count(logs.String(), "activator: ALERT") != 1 || lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
			t.Fatalf("refusal/throttle: %s", logs)
		}
	})
	t.Run("proof cache", func(t *testing.T) {
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com")
		me := hafresh.Self{Ref: "a", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
		lease.SetSelf(me)
		b.Cfg.Region = me.Region
		iid := "i-1123456789abcdef0"
		signer := boxidtest.NewSigner(t)
		_, raw := signer.Record(t, "b", me.Account, me.Region, iid)
		binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: me.Account, Certs: signer.Certs()}, raw, boxid.Expect{Box: "b", AWSRegion: me.Region, TofuInstanceID: iid}, b.Cfg.Bucket)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		now := func() time.Time { return at }
		api := &takeoverDiagnosticEC2{state: ec2types.InstanceStateNameRunning}
		confirmer := &termfence.Confirmer{Now: now, Self: func() boxid.Cloud {
			return boxid.Cloud{Provider: "aws", Account: me.Account, Region: me.Region, InstanceID: me.IID}
		}, API: func(context.Context, string) (termfence.EC2, error) { return api, nil }, Logf: func(string, ...any) {}}
		b.TerminationProofs = &lease.TerminationProofAdapter{Cache: &termfence.ProofCache{Now: now}, Confirmer: confirmer, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) { return binding, nil }, Lifetime: func(context.Context, string, string, string) (string, error) { return haFixOf(b).lifetime, nil }}
		body := leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: iid}, 7, true), at.Add(-time.Minute))
		putLockFor(t, b, rt, body)
		for range 3 {
			held, err := b.Acquire(t.Context(), rt)
			if held != nil || err == nil {
				t.Fatalf("held=%v err=%v", held, err)
			}
		}
		if api.calls != 1 || strings.Count(logs.String(), "EC2 says "+iid+" is still running") != 1 || !strings.Contains(logs.String(), "ha_owner_not_terminated") || strings.Contains(logs.String(), "EC2 did not answer") {
			t.Fatalf("calls=%d logs=%s", api.calls, logs)
		}
		at = at.Add(termfence.ConfirmNegativeTTL)
		api.state = ec2types.InstanceStateNameStopped
		b.takeover.mu.Lock()
		b.takeover.alarmed[rt.Host] = time.Now().Add(-takeoverAlarmEvery)
		b.takeover.mu.Unlock()
		held, err := b.Acquire(t.Context(), rt)
		if held != nil || err == nil || api.calls != 2 || !strings.Contains(logs.String(), "stopped") || strings.Count(logs.String(), "activator: ALERT") != 2 {
			t.Fatalf("re-observation: held=%v err=%v calls=%d logs=%s", held, err, api.calls, logs)
		}
		if !bytes.Equal(lockBodyOf(b, rt), body) {
			t.Fatal("refusal changed lease")
		}
		w := httptest.NewRecorder()
		(&Service{}).serveWakeError(w, httptest.NewRequest("GET", "/", nil), rt, err)
		if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "10" || strings.Contains(w.Body.String(), "ha_owner_not_terminated") || strings.Contains(w.Body.String(), "EC2") {
			t.Fatalf("HTTP refusal exposed diagnostic: status=%d body=%s", w.Code, w.Body.String())
		}
		for _, request := range haFixOf(b).fx.Requests() {
			if strings.HasPrefix(request, "PUT ") {
				t.Fatal("refusal wrote proof or lease:", request)
			}
		}
	})
}

// genLeaseBody is owner's held generations lock (carlos_generation set) at
// generation 9, expiring at expires.
func genLeaseBody(t *testing.T, owner string, expires time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: expires.UTC(), Owner: owner, GenName: "g-00000000000000000009"})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// Under the switch's `fast` (storage generations slice 4) a wake asks the
// proofs about an UNEXPIRED generations lock too. A live holder is no
// failure: a refused proof leaves the lock held, exactly as without the
// flag, with no ALERT and no alarm state. An expired lock's refused proof
// still alarms, as today; a proven one is taken before its expiry.
func TestFastLiveHolderRaisesNoAlarm(t *testing.T) {
	ctx := context.Background()
	live := func() time.Time { return time.Now().Add(10 * time.Minute) }
	expired := func() time.Time { return time.Now().Add(-time.Minute) }
	requireHeldQuiet := func(t *testing.T, b *ExecBackend, rt registry.Route, body []byte, logs *syncBuffer, owner string) {
		t.Helper()
		_, err := b.Acquire(ctx, rt)
		var held *errLeaseHeld
		if !errors.As(err, &held) || held.holder != owner {
			t.Fatalf("a live generations holder: %v, want held by %s", err, owner)
		}
		if strings.Contains(logs.String(), "activator: ALERT") {
			t.Fatalf("a live holder raised an ALERT:\n%s", logs)
		}
		b.takeover.mu.Lock()
		b.sameBox.mu.Lock()
		alarms := len(b.takeover.alarmed) + len(b.sameBox.alarmed)
		b.sameBox.mu.Unlock()
		b.takeover.mu.Unlock()
		if alarms != 0 {
			t.Fatalf("a live holder left %d alarm entries", alarms)
		}
		if lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
			t.Fatal("the held wake wrote the lock")
		}
	}
	t.Run("other box, not terminated, live", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		oracle := &terminatedOracle{}
		b, rt := haBackend(t, "shop.example.com")
		b.OwnerTerminated = oracle.terminated
		body := genLeaseBody(t, heldByB, live())
		putLockFor(t, b, rt, body)
		requireHeldQuiet(t, b, rt, body, logs, heldByB)
		if got := oracle.calls(); strings.Join(got, ",") != "i-b" {
			t.Fatalf("OwnerTerminated asked about %v, want [i-b]", got)
		}
	})
	t.Run("other box, not terminated, expired", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com")
		b.OwnerTerminated = (&terminatedOracle{}).terminated
		putLockFor(t, b, rt, genLeaseBody(t, heldByB, expired()))
		_, err := b.Acquire(ctx, rt)
		var refused *errLeaseRefused
		if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonOtherExpired) {
			t.Fatalf("an expired, unproven holder: %v", err)
		}
		if strings.Count(logs.String(), "activator: ALERT") != 1 {
			t.Fatalf("an expired holder's refused proof did not ALERT once:\n%s", logs)
		}
	})
	t.Run("other box, terminated, live", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com")
		b.OwnerTerminated = (&terminatedOracle{yes: map[string]bool{"i-b": true}}).terminated
		putLockFor(t, b, rt, genLeaseBody(t, heldByB, live()))
		l, err := b.Acquire(ctx, rt)
		if err != nil {
			t.Fatalf("a live, terminated generations holder was not taken: %v", err)
		}
		releaseHALease(t, l)
		if !strings.Contains(logs.String(), "the holder i-b is terminated (EC2); taking the host over before its lease expires") || strings.Contains(logs.String(), "activator: ALERT") {
			t.Fatalf("the live takeover's log:\n%s", logs)
		}
	})
	t.Run("other box, proof cache, running, live", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com")
		me := hafresh.Self{Ref: "a", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
		lease.SetSelf(me)
		b.Cfg.Region = me.Region
		iid := "i-1123456789abcdef0"
		signer := boxidtest.NewSigner(t)
		_, raw := signer.Record(t, "b", me.Account, me.Region, iid)
		binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: me.Account, Certs: signer.Certs()}, raw, boxid.Expect{Box: "b", AWSRegion: me.Region, TofuInstanceID: iid}, b.Cfg.Bucket)
		if err != nil {
			t.Fatal(err)
		}
		api := &takeoverDiagnosticEC2{state: ec2types.InstanceStateNameRunning}
		confirmer := &termfence.Confirmer{Self: func() boxid.Cloud {
			return boxid.Cloud{Provider: "aws", Account: me.Account, Region: me.Region, InstanceID: me.IID}
		}, API: func(context.Context, string) (termfence.EC2, error) { return api, nil }, Logf: func(string, ...any) {}}
		b.TerminationProofs = &lease.TerminationProofAdapter{Cache: &termfence.ProofCache{}, Confirmer: confirmer, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) { return binding, nil }, Lifetime: func(context.Context, string, string, string) (string, error) { return haFixOf(b).lifetime, nil }}
		owner := hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: iid}, 7, true)
		body := genLeaseBody(t, owner, live())
		putLockFor(t, b, rt, body)
		requireHeldQuiet(t, b, rt, body, logs, owner)
		if api.calls != 1 {
			t.Fatalf("EC2 asked %d times, want 1", api.calls)
		}
	})
	t.Run("same box, unproven, live", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com") // no startup sweep: no emptiness proof
		owner := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 7, true)
		body := genLeaseBody(t, owner, live())
		putLockFor(t, b, rt, body)
		requireHeldQuiet(t, b, rt, body, logs, owner)
	})
	t.Run("same box, unproven, expired", func(t *testing.T) {
		generationsBox(t, "fast")
		logs := captureLog(t)
		b, rt := haBackend(t, "shop.example.com")
		putLockFor(t, b, rt, genLeaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 7, true), expired()))
		_, err := b.Acquire(ctx, rt)
		var refused *errLeaseRefused
		if !errors.As(err, &refused) || !strings.Contains(refused.reason, hafresh.ReasonSameBoxUnsure) {
			t.Fatalf("an expired same-box lock without the proof: %v", err)
		}
		if !strings.Contains(logs.String(), "activator: ALERT shop.example.com: same-box recovery refused") {
			t.Fatalf("an expired same-box refusal did not ALERT:\n%s", logs)
		}
	})
}

// Under `fast`, an unexpired generations lock of this box is taken on the
// same-box proof only when a previous agent process wrote it. A lock this
// process holds, by a wake (acquiredHere) or by a departure adoption
// (whose acquire never marks acquiredHere), is held until its expiry, with
// no alarm.
func TestFastSameBoxLiveLockOnlyFromAPreviousProcess(t *testing.T) {
	ctx := context.Background()
	mine := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 7, true)
	for _, c := range []struct {
		name  string
		mark  func(b *ExecBackend, host string)
		taken bool
	}{
		{"written by a previous process", func(*ExecBackend, string) {}, true},
		{"acquired by this process", func(b *ExecBackend, host string) { markAcquiredHere(b, host) }, false},
		{"held by this process's adoption", func(b *ExecBackend, host string) { b.sameBox.markAdoptionHeld(host) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			generationsBox(t, "fast")
			logs := captureLog(t)
			b, rt := haBackend(t, "shop.example.com")
			sameBoxReady(b)
			c.mark(b, rt.Host)
			body := genLeaseBody(t, mine, time.Now().Add(10*time.Minute))
			putLockFor(t, b, rt, body)
			l, err := b.Acquire(ctx, rt)
			if c.taken {
				if err != nil {
					t.Fatalf("a previous process's live lock was not taken on the proof: %v", err)
				}
				releaseHALease(t, l)
				if !strings.Contains(logs.String(), "same-box recovery before the lease expires") {
					t.Fatalf("the live same-box take's log:\n%s", logs)
				}
				return
			}
			var held *errLeaseHeld
			if !errors.As(err, &held) || held.holder != mine {
				t.Fatalf("this process's own live lock: %v, want held by %s", err, mine)
			}
			if strings.Contains(logs.String(), "activator: ALERT") || lockWrites(t, b, rt) != 0 || !bytes.Equal(lockBodyOf(b, rt), body) {
				t.Fatalf("the held wake alarmed or wrote:\n%s", logs)
			}
		})
	}
}
