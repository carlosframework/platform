package regionha

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hadeparture"
	hostpkg "github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/termfence"
)

type dutyProofStore struct {
	raw   []byte
	reads int
}

func (s *dutyProofStore) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	s.reads++
	if s.raw == nil {
		return nil, &smithy.GenericAPIError{Code: "NoSuchKey"}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(string(s.raw))), ContentLength: aws.Int64(int64(len(s.raw)))}, nil
}
func (s *dutyProofStore) PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDenied"}
}
func dutyProofCacheWitness(t *testing.T, w *world, rule string) {
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "departed", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	binding, err := termfence.VerifyProofIdentity(boxid.Verifier{Account: "111122223333", Certs: signer.Certs()}, raw, boxid.Expect{Box: "departed", AWSRegion: "eu-west-1", TofuInstanceID: "i-1123456789abcdef0"}, "data")
	if err != nil {
		t.Fatal(err)
	}
	at := epoch
	cache := &termfence.ProofCache{Now: func() time.Time { return at }}
	store := &dutyProofStore{}
	if rule != "proof-absence-not-cached" {
		e := binding.Evidence()
		store.raw, _ = json.Marshal(termfence.TerminationProof{V: 1, Account: e.Cloud.Account, Region: e.Cloud.Region, IID: e.Cloud.InstanceID, BoxRef: e.Box, BoxLifetime: e.RecordSHA256, IdentitySHA256: e.RecordSHA256, State: "terminated", Source: "ec2-describe", ConfirmedAt: at, ConfirmingRef: "survivor", ConfirmingIID: "i-0123456789abcdef0"})
	}
	for host := 0; host < 20; host++ {
		use := cache
		if !on(rule) {
			use = &termfence.ProofCache{Now: func() time.Time { return at }}
		}
		_, found, e := use.Load(t.Context(), store, binding)
		if e != nil || found != (store.raw != nil) {
			t.Fatal("production proof validator", found, e)
		}
		if rule == "proof-positive-not-cached" {
			at = at.Add(48 * time.Hour)
		}
	}
	if store.reads != 1 {
		w.fail("I6", "%s: %d proof GETs across 20 host lookups", rule, store.reads)
	}
}

type dutyEmptyQueue struct{ called chan struct{} }

func (q *dutyEmptyQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	select {
	case q.called <- struct{}{}:
	default:
	}
	return nil, nil
}
func (q *dutyEmptyQueue) Delete(context.Context, string) error { return nil }
func dutyStartupWitness(t *testing.T, w *world) {
	entered := make(chan struct{})
	c := hadeparture.NewConsumer(func(context.Context) error { return nil }, func(context.Context, hadeparture.Message) error { return nil }, nil)
	life, err := c.Start(t.Context(), func(ctx context.Context) (hadeparture.Queue, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	select {
	case <-life.Started():
		w.fail("I6", "consumer Started before client and receive")
	default:
	}
	if err = life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func dutyInventoryStartupWitness(t *testing.T, w *world) {
	queue := &dutyEmptyQueue{called: make(chan struct{}, 1)}
	entered := make(chan struct{})
	c := hadeparture.NewConsumer(func(ctx context.Context) error {
		close(entered)
		if !on("started-waits-for-inventory") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}, func(context.Context, hadeparture.Message) error { return nil }, nil)
	life, err := c.Start(t.Context(), func(context.Context) (hadeparture.Queue, error) { return queue, nil })
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if on("started-waits-for-inventory") {
		select {
		case <-life.Started():
		case <-time.After(time.Second):
			t.Fatal("empty queue did not start")
		}
	} else {
		select {
		case <-life.Started():
		default:
			w.fail("I6", "incomplete tenant inventory delayed consumer startup")
		}
	}
	if err = life.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
func dutyRescanWitness(w *world) {
	d := newDutyWorld(w, 7)
	d.terminate(0)
	b := d.boxes[1]
	b.source = 3
	b.walk = 3
	s := &dutyScan{dead: 0, evidence: 1, rescan: true, seen: map[int]int64{}, phases: map[int]string{}}
	for i := range d.hosts {
		d.marker(i, 0, false)
	}
	d.now = 4
	d.scan(b, s)
	if s.ack || s.complete {
		d.fail("dead releaser acknowledged")
	}
}
func dutySuccessorWitness(w *world) {
	d := newDutyWorld(w, 7)
	d.terminate(0)
	b := d.boxes[1]
	b.source = 3
	b.walk = 3
	s := &dutyScan{dead: 0, evidence: 1, rescan: true, seen: map[int]int64{0: 8}, phases: map[int]string{}}
	d.hosts[0].lock.Lock.Generation = 7
	d.marker(0, 1, false)
	for i := 1; i < len(d.hosts); i++ {
		d.marker(i, 1, false)
	}
	if !on("superseded-without-bound-successor") {
		delete(s.seen, 0)
	}
	d.now = 4
	d.scan(b, s)
	if s.complete {
		d.fail("older successor generation completed departure")
	}
}
func dutyManifestWitness(w *world) {
	d := newDutyWorld(w, 7)
	h := d.hosts[0]
	staged := h.wake["once"]
	current := dutyTimer{Registration: 2, Due: 90}
	h.wake["once"] = current
	h.sequence++
	imported := h.wake["once"]
	if !on("reuse-staged-rows-without-manifest-digest") {
		imported = staged
	}
	if imported.Registration != h.wake["once"].Registration {
		d.fail("under-lease manifest changed but staged registration was reused")
	}
}
func dutyNullWitness(w *world) {
	d := newDutyWorld(w, 7)
	null := true
	known := !null
	if !on("null-is-home") {
		known = true
	}
	admitted := known && hostpkg.CanAdopt(d.hosts[0].record, hostpkg.LocalPolicy{Scope: hadeparture.Scope{Placement: ""}})
	if admitted {
		d.fail("explicit-null identity became known home scope")
	}
}
func TestI6PersistentFailureIsPending(t *testing.T) {
	w := newWitness()
	d := newDutyWorld(w, 7)
	d.terminate(0)
	d.storeDown = true
	d.advance(500)
	if d.deliveries != 0 || d.deletes != 0 || d.indexes != 0 {
		t.Fatal("persistent store failure reported progress")
	}
	for _, b := range d.boxes {
		for _, s := range b.scans {
			if s.ack || s.complete {
				t.Fatal("failure completed departure")
			}
		}
	}
	// With no initial proof and EC2 now forgotten, recovery is an explicit
	// operator fault. The eventual-success oracle's fairness premise is false.
	d.storeDown = false
	d.advance(100)
	if d.proofs[0] {
		t.Fatal("guessed termination after EC2 forgot")
	}
}
