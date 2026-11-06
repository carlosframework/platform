package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

type departureProofStore struct {
	mu          sync.Mutex
	body        []byte
	gets, puts  int
	bucket, key string
}

func (p *departureProofStore) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gets++
	p.bucket = aws.ToString(in.Bucket)
	p.key = aws.ToString(in.Key)
	if p.body == nil {
		return nil, os.ErrNotExist
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(string(p.body)))}, nil
}
func (p *departureProofStore) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if aws.ToString(in.IfNoneMatch) != "*" {
		return nil, errors.New("not_create_only")
	}
	p.puts++
	p.bucket = aws.ToString(in.Bucket)
	p.key = aws.ToString(in.Key)
	p.body, _ = io.ReadAll(in.Body)
	return &s3.PutObjectOutput{}, nil
}
func departureArmFixture(t *testing.T) (departureArm, *departureProofStore, *int) {
	t.Helper()
	return departureArmFixtureBucket(t, "regional-data")
}
func departureArmFixtureBucket(t *testing.T, bucket string) (departureArm, *departureProofStore, *int) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	s := boxidtest.NewSigner(t)
	store := release.NewDirStore(t.TempDir())
	_, raw := s.Record(t, "dead", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	if _, err = store.Put(t.Context(), boxid.Key("dead"), raw, ""); err != nil {
		t.Fatal(err)
	}
	proof := &departureProofStore{}
	describes := 0
	self := hadeparture.Box{Ref: "self", InstanceID: "i-0123456789abcdef0", Account: "111122223333", Scope: hadeparture.Scope{CloudRegion: "eu-west-1", DataBucket: bucket, SecretsKeyFP: "fp"}}
	confirmer := &termfence.Confirmer{Self: func() boxid.Cloud { return departureCloud(self) }, Logf: func(string, ...any) {}, API: func(context.Context, string) (termfence.EC2, error) {
		return describeInstances(func(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
			describes++
			return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{OwnerId: aws.String(self.Account), Instances: []ec2types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &ec2types.InstanceState{Name: ec2types.InstanceStateNameTerminated}}}}}}, nil
		}), nil
	}}
	env := map[string]string{"CARLOS_REGION_HA": "true", "CARLOS_DEPLOYMENT_BUCKET": "deployment-in-us-east-1", departureBindingsEnv: `{"dead":"i-1123456789abcdef0"}`}
	cfg := activator.Config{Bucket: bucket, Region: "eu-west-1", Prefix: "instances"}
	return departureArm{Getenv: func(k string) string { return env[k] }, Registry: reg, Service: &activator.Service{}, Backend: &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, Confirmer: confirmer, Inventory: &provision.DepartureInventory{}, OpenStore: func(context.Context) (release.Store, error) { return store, nil }, MakeQueue: func(context.Context) (hadeparture.Queue, error) { return &departureEmptyQueue{}, nil }, ProofStore: func(_ context.Context, b, r string) (termfence.ProofStore, error) {
		if b != cfg.Bucket || r != cfg.Region {
			t.Errorf("proof scope %s %s", b, r)
		}
		return proof, nil
	}, Verifier: boxid.Verifier{Account: self.Account, Certs: s.Certs()}, Self: self}, proof, &describes
}
func TestTerminationProofBucket(t *testing.T) {
	a, p, describes := departureArmFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, life, err := armHADepartures(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	defer life.Stop(t.Context())
	select {
	case <-life.Started():
	case <-time.After(time.Second):
		t.Fatal("startup")
	}
	o, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if p.bucket != "regional-data" || !strings.HasPrefix(p.key, "control/terminations/v1/111122223333/eu-west-1/i-1123456789abcdef0/") || p.puts != 1 || *describes != 1 {
		t.Fatalf("proof %+v describes %d", p, *describes)
	}
	adapter := a.Backend.TerminationProofs
	if adapter == nil || adapter.Cache != c.cfg.Cache || adapter.Confirmer != a.Confirmer {
		t.Fatal("unshared adapter")
	}
	identity, err := adapter.Resolve(t.Context(), "dead", o.Box.InstanceID)
	if err != nil || identity.Bucket() != p.bucket || identity.Key() != p.key {
		t.Fatalf("acquire identity %+v %v", identity, err)
	}
	// Positive callback enrollment is idempotent, and needs no second Describe.
	if yes, err := a.Confirmer.Terminated(t.Context(), o.Box.InstanceID); err != nil || !yes {
		t.Fatalf("confirmation %v %v", yes, err)
	}
	pending, err := a.Registry.PendingDepartures(t.Context(), time.Now().Add(time.Hour), 32)
	if err != nil || len(pending) != 1 || *describes != 1 {
		t.Fatalf("pending %+v %v describes %d", pending, err, *describes)
	}
}
func TestHADepartureArmLifecycle(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	a.Getenv = func(string) string { return "" }
	if c, l, e := armHADepartures(t.Context(), a); c != nil || l != nil || e != nil || a.Backend.TerminationProofs != nil {
		t.Fatal("disabled changed behavior")
	}
	a, _, _ = departureArmFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	c, l, e := armHADepartures(ctx, a)
	if e != nil {
		t.Fatal(e)
	}
	observer := l
	select {
	case <-observer.Started():
	case <-time.After(time.Second):
		t.Fatal("observer did not start")
	}
	if _, e = c.Start(ctx, a.MakeQueue); e == nil {
		t.Fatal("second receiver")
	}
	cancel()
	select {
	case <-l.Done():
	case <-time.After(time.Second):
		t.Fatal("parent cancellation not joined")
	}
	if l.Running() {
		t.Fatal("cancelled running")
	}
	source, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(source)
	arm := strings.Index(body, "armHADepartures(agentCtx,")
	start := strings.Index(body, "Start:   svc.Start,")
	if arm < 0 || start < arm || strings.Count(body, "armHADepartures(") != 1 {
		t.Fatal("agent arm order/count")
	}
}

func TestTerminationEventEvidence(t *testing.T) {
	for _, state := range []ec2types.InstanceStateName{ec2types.InstanceStateNameRunning, ec2types.InstanceStateNameStopped, ec2types.InstanceStateNameShuttingDown, "missing"} {
		t.Run(string(state), func(t *testing.T) {
			a, p, _ := departureArmFixture(t)
			a.Confirmer.API = func(context.Context, string) (termfence.EC2, error) {
				return describeInstances(func(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
					if state == "missing" {
						return &ec2.DescribeInstancesOutput{}, nil
					}
					return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{OwnerId: aws.String(a.Self.Account), Instances: []ec2types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &ec2types.InstanceState{Name: state}}}}}}, nil
				}), nil
			}
			repo := &departureIdentities{Registry: a.Registry, Store: func() release.Store { s, _ := a.OpenStore(t.Context()); return s }(), Verifier: a.Verifier, Fixed: map[string]string{"dead": "i-1123456789abcdef0"}, Region: "eu-west-1"}
			_, err := repo.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
			if err != nil {
				t.Fatal(err)
			}
			scans := 0
			c, err := NewController(DepartureConfig{Registry: a.Registry, Identities: repo, Confirmer: a.Confirmer, Cache: &termfence.ProofCache{}, ProofStore: a.ProofStore, Self: a.Self, DeploymentBucket: "deployment", Inventory: a.Inventory.Snapshot, Policy: func() LocalPolicy { return LocalPolicy{Scope: a.Self.Scope} }, Pending: func(context.Context, registry.HADeparture, provision.InventorySnapshot) error { scans++; return nil }})
			if err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"version":"0","id":"event","source":"aws.ec2","detail-type":"EC2 Instance State-change Notification","account":"111122223333","region":"eu-west-1","detail":{"instance-id":"i-1123456789abcdef0","state":"terminated"}}`)
			if err = c.record(t.Context(), hadeparture.Message{ID: "event", Body: body}); err != nil {
				t.Fatal(err)
			}
			if err = c.step(t.Context()); err != nil {
				t.Fatal(err)
			}
			rows, err := a.Registry.PendingTerminations(t.Context(), time.Now().Add(time.Hour), 32)
			if err != nil || len(rows) != 1 || scans != 0 || p.puts != 0 {
				t.Fatalf("unproven event inbox=%d scans=%d puts=%d err=%v", len(rows), scans, p.puts, err)
			}
		})
	}
}

func TestTerminationProductionLifetimeIncompleteInventory(t *testing.T) {
	oldSelf := lease.CurrentSelf()
	t.Cleanup(func() { lease.SetSelf(oldSelf) })
	fx := locktest.NewLockFixture(t)
	a, _, _ := departureArmFixture(t)
	a.Self.Scope.DataBucket = fx.Bucket
	a.Backend.Cfg.Bucket = fx.Bucket
	a.Backend.Registry = a.Registry
	a.Backend.Cfg.Record = func(context.Context, registry.Route) (activator.RecordFacts, error) {
		return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
	}
	a.ProofStore = nil
	lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := a.Registry.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Provisioned: true, HA: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, l, err := armHADepartures(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop(context.Background())
	o, err := c.cfg.Identities.Observe(ctx, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Enqueue(ctx, o); err != nil {
		t.Fatal(err)
	}
	// The proof was persisted. A fresh cache must recover without EC2.
	if err = l.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	a.Backend.TerminationProofs.Cache = &termfence.ProofCache{}
	a.Confirmer = &termfence.Confirmer{Self: func() boxid.Cloud { return departureCloud(a.Self) }, API: func(context.Context, string) (termfence.EC2, error) { return nil, errors.New("forgotten") }, OnConfirmed: c.confirmed}
	a.Backend.TerminationProofs.Confirmer = a.Confirmer
	c.cfg.Confirmer = a.Confirmer
	c.cfg.Cache = a.Backend.TerminationProofs.Cache
	for _, life := range []string{"wrong", "life"} {
		body, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "dead", IID: o.Box.InstanceID}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)})
		fx.PutLock("instances/shop.example.com", body)
		held, e := lease.AcquireHA(lease.WithTerminationProof(ctx, a.Backend.TerminationProofs), fx.Bucket, "instances/shop.example.com", a.Self.Scope.CloudRegion, hafresh.Marker{Lifetime: life}, hafresh.Proofs{LocalEligible: func() bool { return true }})
		if life == "wrong" {
			if e == nil {
				_ = held.Release(ctx)
				t.Fatal("lifetime mismatch authorized")
			}
			continue
		}
		if e != nil {
			t.Fatalf("incomplete inventory blocked proof takeover: %v", e)
		}
		_ = held.Release(ctx)
	}
}

func TestTerminationArmWithoutQueue(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	a.MakeQueue = nil
	c, l, err := armHADepartures(t.Context(), a)
	if err == nil {
		t.Fatal("missing static queue error")
	}
	if l != nil {
		defer l.Stop(context.Background())
	}
	if c == nil || a.Backend.TerminationProofs == nil || a.Service.AdoptionIdentity == nil || a.Service.OnDepartureSuspect == nil {
		t.Fatal("queue configuration disabled proof/adoption")
	}
}

func terminationHint(iid string) []byte {
	return []byte(fmt.Sprintf(`{"version":"0","id":"event","source":"aws.ec2","detail-type":"EC2 Instance State-change Notification","account":"111122223333","region":"eu-west-1","detail":{"instance-id":%q,"state":"terminated"}}`, iid))
}
func TestTerminationInboxCapRestart(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	at := time.Now().Add(-time.Hour)
	for n := 0; n < hadeparture.MaxInboxRows; n++ {
		if err := a.Registry.RecordTermination(t.Context(), fmt.Sprint(n), terminationHint(fmt.Sprintf("i-%017x", n+1)), at); err != nil {
			t.Fatal(err)
		}
	}
	path := a.Registry.Path()
	a.Registry.Close()
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	a.Registry = reg
	a.MakeQueue = func(context.Context) (hadeparture.Queue, error) {
		return &departureRedeliveryQueue{body: terminationHint("i-1123456789abcdef0")}, nil
	}
	c, l, err := armHADepartures(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop(context.Background())
	if err = c.record(t.Context(), hadeparture.Message{ID: "real", Body: terminationHint("i-1123456789abcdef0")}); err != nil {
		t.Fatalf("cap stopped recording: %v", err)
	}
	// Queue startup must not prevent observation or the draining of old inboxes.
	c.Tick(t.Context(), hadeparture.DepartureView{Peers: []hadeparture.BoxObservation{{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"}}})
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok, _ := c.cfg.Identities.Resolve(t.Context(), "dead", ""); ok {
			select {
			case <-l.Started():
				return
			default:
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("queue failure stopped identity observation")
}
func TestTerminationUnknownRowsReleaseInbox(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	repo := &departureIdentities{Registry: a.Registry, OpenStore: a.OpenStore, Verifier: a.Verifier, Fixed: map[string]string{}, Region: "eu-west-1"}
	c, err := NewController(DepartureConfig{Registry: a.Registry, Identities: repo, Confirmer: a.Confirmer, Cache: &termfence.ProofCache{}, ProofStore: a.ProofStore, Self: a.Self, DeploymentBucket: "deployment", Inventory: a.Inventory.Snapshot, Policy: func() LocalPolicy { return LocalPolicy{Scope: a.Self.Scope} }})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.record(t.Context(), hadeparture.Message{ID: "unknown", Body: terminationHint("i-1123456789abcdef0")}); err != nil {
		t.Fatal(err)
	}
	if err = c.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := a.Registry.TerminationInbox(t.Context(), time.Now().Add(time.Hour), 32)
	if err != nil || len(rows) != 0 {
		t.Fatalf("unresolved row holds inbox slot: %d %v", len(rows), err)
	}
}

func TestTerminationSuspicionDescribeBeforeProof(t *testing.T) {
	a, p, _ := departureArmFixture(t)
	a.Confirmer.API = func(context.Context, string) (termfence.EC2, error) {
		return describeInstances(func(_ context.Context, in *ec2.DescribeInstancesInput, _ ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error) {
			return &ec2.DescribeInstancesOutput{Reservations: []ec2types.Reservation{{OwnerId: aws.String(a.Self.Account), Instances: []ec2types.Instance{{InstanceId: aws.String(in.InstanceIds[0]), State: &ec2types.InstanceState{Name: ec2types.InstanceStateNameRunning}}}}}}, nil
		}), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, l, err := armHADepartures(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if err = l.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	o, err := c.cfg.Identities.Observe(t.Context(), hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, PublishedAt: time.Now().Add(-time.Hour), EdgesKey: "control/edges/dead.json", EdgesETag: "exact"})
	if err != nil {
		t.Fatal(err)
	}
	c.Suspect("dead")
	if err = c.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gets != 0 || p.puts != 0 {
		t.Fatalf("live suspicion touched proofs: GET=%d PUT=%d", p.gets, p.puts)
	}
	_ = o
}
func TestTerminationRetryNotices(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	repo := &departureIdentities{Registry: a.Registry, OpenStore: a.OpenStore, Verifier: a.Verifier, Region: a.Self.Scope.CloudRegion}
	var logs []string
	c, err := NewController(DepartureConfig{Registry: a.Registry, Identities: repo, Confirmer: a.Confirmer, Cache: &termfence.ProofCache{}, Self: a.Self, DeploymentBucket: "deployment", Inventory: a.Inventory.Snapshot, Policy: func() LocalPolicy { return LocalPolicy{} }, Logf: func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }})
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 10; n++ {
		c.consumer.OnRetry()
	}
	if len(logs) != 1 {
		t.Fatalf("C6 repeated %d times", len(logs))
	}
	if c.consumer.OnRecordRetry == nil {
		t.Fatal("journal errors have no separate signal")
	}
	for n := 0; n < 10; n++ {
		c.consumer.OnRecordRetry()
	}
	if len(logs) != 2 || logs[1] != "ha_departure_retry code=record" {
		t.Fatal(logs)
	}
}

func TestTerminationArmRetriesStores(t *testing.T) {
	for _, stage := range []string{"deployment", "data", "queue"} {
		t.Run(stage, func(t *testing.T) {
			a, _, _ := departureArmFixture(t)
			var calls atomic.Int32
			fail := func() error {
				if calls.Add(1) == 1 {
					return errors.New("temporary")
				}
				return nil
			}
			switch stage {
			case "deployment":
				old := a.OpenStore
				a.OpenStore = func(ctx context.Context) (release.Store, error) {
					if e := fail(); e != nil {
						return nil, e
					}
					return old(ctx)
				}
			case "data":
				old := a.ProofStore
				a.ProofStore = func(ctx context.Context, b, r string) (termfence.ProofStore, error) {
					if e := fail(); e != nil {
						return nil, e
					}
					return old(ctx, b, r)
				}
			case "queue":
				old := a.MakeQueue
				a.MakeQueue = func(ctx context.Context) (hadeparture.Queue, error) {
					if e := fail(); e != nil {
						return nil, e
					}
					return old(ctx)
				}
			}
			c, l, e := armHADepartures(t.Context(), a)
			if e != nil {
				t.Fatalf("transient %s ended arm: %v", stage, e)
			}
			defer l.Stop(context.Background())
			if c == nil || a.Backend.TerminationProofs == nil || a.Service.AdoptionIdentity == nil {
				t.Fatal("not armed")
			}
			select {
			case <-l.Started():
			case <-time.After(3 * time.Second):
				t.Fatal("startup did not retry")
			}
		})
	}
}
func TestTerminationArmRejectsQueueURLKeepsProof(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	old := a.Getenv
	a.Getenv = func(k string) string {
		if k == departureQueueEnv {
			return "https://sqs.eu-west-1.amazonaws.com/999999999999/wrong"
		}
		return old(k)
	}
	a.MakeQueue = nil
	_, l, err := armHADepartures(t.Context(), a)
	if l != nil {
		defer l.Stop(context.Background())
	}
	var ie *hadeparture.InitError
	if !errors.As(err, &ie) {
		t.Fatal("URL mismatch must be a static error", err)
	}
	if a.Backend.TerminationProofs == nil || a.Service.AdoptionIdentity == nil {
		t.Fatal("static queue error disabled proof")
	}
}

type departureRedeliveryQueue struct {
	body  []byte
	calls atomic.Int32
}

func (q *departureRedeliveryQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	if q.calls.Add(1) == 1 {
		return []hadeparture.Message{{ID: "redelivered", Body: q.body}}, nil
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q *departureRedeliveryQueue) Delete(context.Context, string) error { return nil }
func TestTerminationWorkerIndependentOfQueue(t *testing.T) {
	for _, mode := range []string{"initialization", "receive"} {
		t.Run(mode, func(t *testing.T) {
			a, _, _ := departureArmFixture(t)
			repo := &departureIdentities{Registry: a.Registry, OpenStore: a.OpenStore, Verifier: a.Verifier, Fixed: map[string]string{"dead": "i-1123456789abcdef0"}, Region: a.Self.Scope.CloudRegion}
			c, err := NewController(DepartureConfig{Registry: a.Registry, Identities: repo, Confirmer: a.Confirmer, Cache: &termfence.ProofCache{}, Self: a.Self, DeploymentBucket: "deployment", Inventory: a.Inventory.Snapshot, Policy: func() LocalPolicy { return LocalPolicy{} }})
			if err != nil {
				t.Fatal(err)
			}
			c.Tick(t.Context(), hadeparture.DepartureView{Peers: []hadeparture.BoxObservation{{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"}}})
			l, err := c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) {
				if mode == "initialization" {
					return nil, errors.New("offline")
				}
				return &departureFailQueue{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			defer l.Stop(context.Background())
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if o, ok, _ := repo.Resolve(t.Context(), "dead", ""); ok && o.Known {
					select {
					case <-l.Started():
						t.Fatal("failure acknowledged startup")
					default:
						return
					}
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("queue outage prevented observation")
		})
	}
}

type departureFailQueue struct{}

func (*departureFailQueue) Receive(context.Context, time.Duration) ([]hadeparture.Message, error) {
	return nil, errors.New("offline")
}
func (*departureFailQueue) Delete(context.Context, string) error { return nil }

func TestTerminationUnreadIdentityRetainsPending(t *testing.T) {
	a, _, _ := departureArmFixture(t)
	store, err := a.OpenStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Put(t.Context(), boxid.Key("unconfigured"), []byte(`{}`), ""); err != nil {
		t.Fatal(err)
	}
	repo := &departureIdentities{Registry: a.Registry, Store: store, Verifier: a.Verifier, Region: a.Self.Scope.CloudRegion}
	c, err := NewController(DepartureConfig{Registry: a.Registry, Identities: repo, Confirmer: a.Confirmer, Cache: &termfence.ProofCache{}, Self: a.Self, DeploymentBucket: "deployment", Inventory: a.Inventory.Snapshot, Policy: func() LocalPolicy { return LocalPolicy{} }})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.record(t.Context(), hadeparture.Message{ID: "unknown", Body: terminationHint("i-2123456789abcdef0")}); err != nil {
		t.Fatal(err)
	}
	if err = c.step(t.Context()); err != nil {
		t.Fatal(err)
	}
	hints, err := a.Registry.PendingTerminations(t.Context(), time.Now().Add(time.Hour), 32)
	if err != nil || len(hints) != 1 {
		t.Fatal("an unidentifiable record cannot certify unrelated", hints, err)
	}
}

func TestTerminationUnboundFixedPeerFallback(t *testing.T) {
	t.Cleanup(lease.ProcessStateForTest())
	fx := locktest.NewLockFixture(t)
	a, _, describes := departureArmFixtureBucket(t, fx.Bucket)
	getenv := a.Getenv
	a.Getenv = func(k string) string {
		if k == departureBindingsEnv {
			return ""
		}
		return getenv(k)
	}
	a.Backend.Registry = a.Registry
	a.Backend.Cfg.Record = func(context.Context, registry.Route) (activator.RecordFacts, error) {
		return activator.RecordFacts{LifetimeEntry: provision.LifetimeEntry{ID: "life", HA: true}}, nil
	}
	a.Backend.OwnerTerminated = a.Confirmer.Terminated
	a.ProofStore = nil
	lease.SetSelf(hafresh.Self{Ref: a.Self.Ref, IID: a.Self.InstanceID, Account: a.Self.Account, Region: a.Self.Scope.CloudRegion})
	if err := lease.SetObligationDir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := a.Registry.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Provisioned: true, HA: true}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c, l, err := armHADepartures(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop(context.Background())
	if _, err = c.cfg.Identities.Observe(ctx, hadeparture.BoxObservation{Known: true, Box: hadeparture.Box{Ref: "dead", Scope: a.Self.Scope}, EdgesKey: "control/edges/dead.json", EdgesETag: "exact"}); err == nil {
		t.Fatal("unbound peer enrolled")
	}
	body, _ := json.Marshal(hafresh.Lock{Generation: 1, Owner: hafresh.OwnerFor(hafresh.Self{Ref: "dead", IID: "i-1123456789abcdef0"}, 1, true), ExpiresAt: time.Now().Add(-time.Hour)})
	fx.PutLock("instances/shop.example.com", body)
	held, err := lease.AcquireHA(lease.WithTerminationProof(ctx, a.Backend.TerminationProofs), fx.Bucket, "instances/shop.example.com", a.Self.Scope.CloudRegion, hafresh.Marker{Lifetime: "life"}, hafresh.Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(iid string) (bool, error) { return a.Backend.OwnerTerminated(ctx, iid) }})
	if err != nil {
		t.Fatal(err)
	}
	_ = held.Release(ctx)
	if *describes != 1 {
		t.Fatalf("describes=%d", *describes)
	}
	for _, r := range fx.Requests() {
		if strings.Contains(r, "terminations/") {
			t.Fatalf("unbound proof request %s", r)
		}
	}
}
