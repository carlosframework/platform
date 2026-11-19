package lease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/termfence"
)

type proofEC2 struct {
	calls   int
	running bool
	state   ec2types.InstanceStateName
	account string
	missing bool
	err     error
}

func (p *proofEC2) DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
	p.calls++
	if p.err != nil {
		return nil, p.err
	}
	if p.missing {
		return &ec2.DescribeInstancesOutput{}, nil
	}
	state := ec2types.InstanceStateNameTerminated
	if p.running {
		state = ec2types.InstanceStateNameRunning
	}
	if p.state != "" {
		state = p.state
	}
	account := p.account
	if account == "" {
		account = "111122223333"
	}
	return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{OwnerId: aws.String(account), Instances: []ec2types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &ec2types.InstanceState{Name: state}}}}}}, nil
}
func TestTerminationProofAcquireOnly(t *testing.T) {
	for _, mode := range []string{"expired", "unexpired", "equality", "unbound", "unbound equality", "same box", "malformed", "wrong lifetime", "lifetime changes during proof", "owner CAS", "bucket", "region", "restart", "running", "stopped", "shutting-down", "unknown", "account mismatch", "missing instance", "API error", "malformed proof with live owner"} {
		t.Run(mode, func(t *testing.T) {
			ResetForTest()
			t.Cleanup(ResetForTest)
			fx := locktest.NewLockFixture(t)
			me := hafresh.Self{Ref: "survivor", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
			SetSelf(me)
			if err := SetObligationDir(t.TempDir()); err != nil {
				t.Fatal(err)
			}
			signer := boxidtest.NewSigner(t)
			_, raw := signer.Record(t, "departed", me.Account, me.Region, "i-1123456789abcdef0")
			bucket, region := fx.Bucket, me.Region
			if mode == "bucket" {
				bucket = "deployment-bucket"
			}
			if mode == "region" {
				region = "us-east-1"
			}
			binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: me.Account, Certs: signer.Certs()}, raw, boxid.Expect{Box: "departed", AWSRegion: me.Region, TofuInstanceID: "i-1123456789abcdef0"}, bucket)
			if err != nil {
				t.Fatal(err)
			}
			api := &proofEC2{}
			liveState := ""
			switch mode {
			case "running", "stopped", "shutting-down", "unknown":
				liveState = mode
				api.state = ec2types.InstanceStateName(mode)
			case "account mismatch":
				api.account = "999999999999"
			case "missing instance":
				api.missing = true
			case "API error":
				api.err = errors.New("RequestLimitExceeded")
			case "malformed proof with live owner":
				liveState = "running"
				api.running = true
				fx.PutObject(binding.Key(), []byte("{}"))
			}
			confirm := &termfence.Confirmer{Self: func() boxid.Cloud {
				return boxid.Cloud{Provider: "aws", Account: me.Account, Region: me.Region, InstanceID: me.IID}
			}, API: func(context.Context, string) (termfence.EC2, error) { return api, nil }, Logf: func(string, ...any) {}}
			lifetimeReads := 0
			adapter := &TerminationProofAdapter{Observe: func(_ string, gone bool, err error) {
				if liveState != "" {
					var live *termfence.OwnerNotTerminatedError
					if gone || !errors.Is(err, termfence.ErrOwnerNotTerminated) || !errors.As(err, &live) || live.State != liveState {
						t.Errorf("live refusal lost: gone=%v err=%v", gone, err)
					}
					if mode == "malformed proof with live owner" && !errors.Is(err, termfence.ErrTerminationProof) {
						t.Errorf("malformed proof error lost: %v", err)
					}
				}
			}, Cache: &termfence.ProofCache{}, Confirmer: confirm, Resolve: func(ctx context.Context, ref, iid string) (termfence.ProofIdentity, error) {
				if strings.HasPrefix(mode, "unbound") || ref != "departed" || iid != "i-1123456789abcdef0" {
					return termfence.ProofIdentity{}, termfence.ErrProofUnbound
				}
				return binding, nil
			}, Lifetime: func(context.Context, string, string, string) (string, error) {
				lifetimeReads++
				if mode == "wrong lifetime" || (mode == "lifetime changes during proof" && lifetimeReads > 1) {
					return "new-life", nil
				}
				return "life", nil
			}}
			client, _, err := newLeaserClient(context.Background(), me.Region)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "restart" {
				if _, err = confirm.PersistTermination(context.Background(), client, binding, me.Ref, &termfence.ProofCache{}); err != nil {
					t.Fatal(err)
				}
				adapter.Confirmer = nil
			}
			at := time.Now()
			owner := hafresh.OwnerFor(hafresh.Self{Ref: "departed", IID: "i-1123456789abcdef0"}, 1, true)
			expiry := at.Add(-time.Hour)
			if mode == "unexpired" {
				expiry = at.Add(time.Hour)
			}
			if mode == "equality" || mode == "unbound equality" {
				expiry = at
			}
			if mode == "same box" {
				owner = hafresh.OwnerFor(me, 1, true)
			}
			if mode == "malformed" {
				owner = "broken"
			}
			body, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: owner, ExpiresAt: expiry})
			fx.PutLock("instances/shop", body)
			fallback := 0
			p := hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, OwnerTerminated: func(iid string) (bool, error) { fallback++; return iid == "i-1123456789abcdef0", nil }}
			ctx := WithTerminationProof(context.Background(), adapter)
			if mode == "equality" || mode == "unbound equality" {
				v, err := readView(ctx, client, fx.Bucket, "instances/shop/lock.json")
				if err != nil {
					t.Fatal(err)
				}
				bound := bindTerminationProof(ctx, client, fx.Bucket, "instances/shop", region, hafresh.Marker{Lifetime: "life"}, me, v, p)
				if d := hafresh.DecideAcquire(v, me, at, LeaseTTL, bound); d.Action != hafresh.ActHeld {
					t.Fatal(d)
				}
			} else {
				if mode == "owner CAS" {
					fx.BeforeWrite(func(method, key string) {
						if method == "PUT" && key == "instances/shop/lock.json" {
							next, _ := json.Marshal(hafresh.Lock{Generation: 2, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "other", IID: "i-2123456789abcdef0"}, 1, true), ExpiresAt: expiry})
							fx.PutLock("instances/shop", next)
						}
					})
				}
				held, err := AcquireHA(ctx, fx.Bucket, "instances/shop", region, hafresh.Marker{Lifetime: "life"}, p)
				want := mode == "expired" || mode == "restart" || mode == "unbound"
				if (err == nil) != want {
					t.Fatalf("err=%v want=%t requests=%v", err, want, fx.Requests())
				}
				if held != nil {
					_ = held.Release(context.Background())
				}
			}
			wantFallback := 0
			if mode == "unbound" || mode == "owner CAS" {
				wantFallback = 1
			}
			if fallback != wantFallback {
				t.Fatal("live callback bypassed proof")
			}
			wantDescribe := 0
			if mode == "expired" || mode == "owner CAS" || mode == "restart" || mode == "lifetime changes during proof" {
				wantDescribe = 1
			}
			if liveState != "" || mode == "account mismatch" || mode == "missing instance" || mode == "API error" {
				wantDescribe = 1
				for _, request := range fx.Requests() {
					if strings.HasPrefix(request, "PUT ") {
						t.Fatal("refusal wrote proof or lease:", request)
					}
				}
			}
			if api.calls != wantDescribe {
				t.Fatalf("describes %d want %d", api.calls, wantDescribe)
			}
			if mode == "unexpired" || mode == "equality" || mode == "same box" || mode == "malformed" || mode == "wrong lifetime" || mode == "bucket" || mode == "region" {
				for _, r := range fx.Requests() {
					if strings.Contains(r, "terminations/") {
						t.Fatal("proof consulted on refused/non-peer lock", r)
					}
				}
			}
		})
	}
}

func TestTerminationProofRequestBudget(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	fx := locktest.NewLockFixture(t)
	me := hafresh.Self{Ref: "survivor", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
	SetSelf(me)
	if err := SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "departed", me.Account, me.Region, "i-1123456789abcdef0")
	binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: me.Account, Certs: signer.Certs()}, raw, boxid.Expect{Box: "departed", AWSRegion: me.Region, TofuInstanceID: "i-1123456789abcdef0"}, fx.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	var seconds atomic.Int64
	now := func() time.Time { return time.Unix(1793700000+seconds.Load(), 0) }
	api := &proofEC2{running: true}
	self := func() boxid.Cloud {
		return boxid.Cloud{Provider: "aws", Account: me.Account, Region: me.Region, InstanceID: me.IID}
	}
	confirmer := &termfence.Confirmer{Self: self, Now: now, API: func(context.Context, string) (termfence.EC2, error) { return api, nil }, Logf: func(string, ...any) {}}
	adapter := &TerminationProofAdapter{Observe: func(_ string, gone bool, err error) {
		var live *termfence.OwnerNotTerminatedError
		if !gone && (!errors.Is(err, termfence.ErrOwnerNotTerminated) || !errors.As(err, &live) || live.State != "running") {
			t.Errorf("joined diagnostic lost: gone=%v err=%v", gone, err)
		}
	}, Cache: &termfence.ProofCache{Now: now}, Confirmer: confirmer, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) { return binding, nil }, Lifetime: func(context.Context, string, string, string) (string, error) { return "life", nil }}
	ctx := WithTerminationProof(context.Background(), adapter)
	for i := 0; i < 20; i++ {
		body, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "departed", IID: binding.Evidence().Cloud.InstanceID}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)})
		fx.PutLock(fmt.Sprintf("instances/shop-%d", i), body)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			held, err := AcquireHA(ctx, fx.Bucket, fmt.Sprintf("instances/shop-%d", i), me.Region, hafresh.Marker{Lifetime: "life"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
			if held != nil {
				_ = held.Release(context.Background())
			}
			if err == nil {
				t.Error("hung peer acquired")
			}
		})
	}
	wg.Wait()
	proofGets := func() int {
		n := 0
		for _, r := range fx.Requests() {
			if r == "GET "+binding.Key() {
				n++
			}
		}
		return n
	}
	if proofGets() != 1 || api.calls != 1 {
		t.Fatalf("GET=%d Describe=%d", proofGets(), api.calls)
	}
	for _, r := range fx.Requests() {
		if strings.HasPrefix(r, "PUT ") {
			t.Fatal("hung peer wrote", r)
		}
	}
	other := &termfence.Confirmer{Self: self, Now: now, API: func(context.Context, string) (termfence.EC2, error) { return &proofEC2{}, nil }, Logf: func(string, ...any) {}}
	client, _, err := newLeaserClient(ctx, me.Region)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = other.PersistTermination(ctx, client, binding, me.Ref, &termfence.ProofCache{}); err != nil {
		t.Fatal(err)
	}
	seconds.Store(10)
	for i := 0; i < 20; i++ {
		held, err := AcquireHA(ctx, fx.Bucket, fmt.Sprintf("instances/shop-%d", i), me.Region, hafresh.Marker{Lifetime: "life"}, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
		if err != nil {
			t.Fatal(err)
		}
		if err = held.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if proofGets() != 2 || api.calls != 1 {
		t.Fatalf("GET=%d Describe=%d", proofGets(), api.calls)
	}
}

func TestRequestConfirmationEnqueuesFromAcquire(t *testing.T) {
	ResetForTest()
	t.Cleanup(ResetForTest)
	fx := locktest.NewLockFixture(t)
	me := hafresh.Self{Ref: "survivor", IID: "i-0123456789abcdef0", Account: "111122223333", Region: "eu-west-1"}
	SetSelf(me)
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "departed", me.Account, me.Region, "i-1123456789abcdef0")
	binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: me.Account, Certs: signer.Certs()}, raw, boxid.Expect{Box: "departed", AWSRegion: me.Region, TofuInstanceID: "i-1123456789abcdef0"}, fx.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	api := &proofEC2{}
	notified := 0
	confirmer := &termfence.Confirmer{Self: func() boxid.Cloud {
		return boxid.Cloud{Provider: "aws", Account: me.Account, Region: me.Region, InstanceID: me.IID}
	}, API: func(context.Context, string) (termfence.EC2, error) { return api, nil }, Logf: func(string, ...any) {}, OnConfirmed: func(context.Context, string) error {
		notified++
		if notified == 1 {
			return errors.New("journal_offline")
		}
		return nil
	}}
	adapter := &TerminationProofAdapter{Cache: &termfence.ProofCache{}, Confirmer: confirmer, Resolve: func(context.Context, string, string) (termfence.ProofIdentity, error) { return binding, nil }, Lifetime: func(context.Context, string, string, string) (string, error) { return "life", nil }}
	client, _, err := newLeaserClient(t.Context(), me.Region)
	if err != nil {
		t.Fatal(err)
	}
	view := hafresh.View{Lock: hafresh.Lock{Owner: hafresh.OwnerFor(hafresh.Self{Ref: "departed", IID: "i-1123456789abcdef0"}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)}}
	p := bindTerminationProof(WithTerminationProof(t.Context(), adapter), client, fx.Bucket, "instances/shop", me.Region, hafresh.Marker{Lifetime: "life"}, me, view, hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }})
	if yes, err := p.OwnerTerminated("i-1123456789abcdef0"); yes || err == nil || notified != 1 {
		t.Fatalf("journal failure yes=%v err=%v notifications=%d", yes, err, notified)
	}
	if yes, err := p.OwnerTerminated("i-1123456789abcdef0"); !yes || err != nil || notified != 2 || api.calls != 1 {
		t.Fatalf("cached retry yes=%v err=%v notifications=%d describes=%d", yes, err, notified, api.calls)
	}
}
