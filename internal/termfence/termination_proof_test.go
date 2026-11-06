package termfence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
)

func proofIdentity(t *testing.T) ProofIdentity {
	t.Helper()
	s := boxidtest.NewSigner(t)
	_, raw := s.Record(t, "departed", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	b, err := VerifyProofIdentity(boxid.Verifier{Account: "111122223333", Certs: s.Certs()}, raw, boxid.Expect{Box: "departed", AWSRegion: "eu-west-1", TofuInstanceID: "i-1123456789abcdef0"}, "regional-data")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type proofTransport struct {
	mu                        sync.Mutex
	body                      []byte
	gets, puts                int
	failPut, losePut, denyGet bool
	paths                     []string
}

func (p *proofTransport) Do(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, r.Method+" "+r.URL.Host+r.URL.Path)
	status, body := 200, []byte{}
	switch r.Method {
	case "GET":
		p.gets++
		if p.denyGet {
			status = 403
			body = []byte(`<Error><Code>AccessDenied</Code></Error>`)
		} else if p.body == nil {
			status = 404
			body = []byte(`<Error><Code>NoSuchKey</Code></Error>`)
		} else {
			body = bytes.Clone(p.body)
		}
	case "PUT":
		p.puts++
		if r.Header.Get("If-None-Match") != "*" {
			return nil, errors.New("missing create condition")
		}
		if p.failPut {
			return nil, errors.New("offline")
		}
		if p.body != nil {
			status = 412
			body = []byte(`<Error><Code>PreconditionFailed</Code></Error>`)
		} else {
			p.body, _ = io.ReadAll(r.Body)
			if p.losePut {
				return nil, errors.New("lost response")
			}
		}
	default:
		return nil, errors.New("unexpected method")
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/xml"}}, Body: io.NopCloser(bytes.NewReader(body))}, nil
}
func (p *proofTransport) client() *s3.Client {
	return s3.NewFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("key", "secret", ""), RetryMaxAttempts: 1, HTTPClient: p}, func(o *s3.Options) { o.UsePathStyle = true })
}
func proofConfirmer() *confirmRig {
	r := newConfirmRig(&fakeEC2{out: describe("111122223333", "i-1123456789abcdef0", types.InstanceStateNameTerminated)})
	r.c.Self = func() boxid.Cloud {
		return boxid.Cloud{Provider: "aws", Account: "111122223333", Region: "eu-west-1", InstanceID: "i-0123456789abcdef0"}
	}
	return r
}
func TestTerminationProofDurability(t *testing.T) {
	b := proofIdentity(t)
	for _, mode := range []string{"normal", "lost response", "conflict", "retry original time"} {
		t.Run(mode, func(t *testing.T) {
			p := &proofTransport{}
			api := p.client()
			r := proofConfirmer()
			cache := &ProofCache{Now: func() time.Time { return r.at }}
			original := r.at
			if mode == "conflict" {
				_, err := r.c.PersistTermination(context.Background(), api, b, "survivor", &ProofCache{})
				if err != nil {
					t.Fatal(err)
				}
				r.at = r.at.Add(time.Hour)
			}
			if mode == "lost response" {
				p.losePut = true
			}
			if mode == "retry original time" {
				p.failPut = true
				if _, err := r.c.PersistTermination(context.Background(), api, b, "survivor", cache); err == nil {
					t.Fatal("write failure accepted")
				}
				p.failPut = false
				r.at = r.at.Add(time.Hour)
			}
			proof, err := r.c.PersistTermination(context.Background(), api, b, "survivor", cache)
			if err != nil {
				t.Fatal(err)
			}
			if !proof.ConfirmedAt.Equal(original) {
				t.Fatalf("observation time changed: %s", proof.ConfirmedAt)
			}
			// Revalidate on a new process cache without an EC2 client, after EC2 retention.
			cold := &ProofCache{Now: func() time.Time { return original.Add(48 * time.Hour) }}
			again, ok, err := cold.Load(context.Background(), api, b)
			if err != nil || !ok || again != proof {
				t.Fatalf("restart: %v %v %+v", ok, err, again)
			}
			gets := p.gets
			for i := 0; i < 20; i++ {
				if _, ok, err = cold.Load(context.Background(), api, b); err != nil || !ok {
					t.Fatal(err)
				}
			}
			if p.gets != gets {
				t.Fatal("positive cache reread")
			}
			if len(r.f.ids) != 1 {
				t.Fatalf("describes %d", len(r.f.ids))
			}
		})
	}
}
func TestTerminationProofBinding(t *testing.T) {
	b := proofIdentity(t)
	p := &proofTransport{}
	r := proofConfirmer()
	if _, err := r.c.PersistTermination(context.Background(), p.client(), b, "survivor", &ProofCache{}); err != nil {
		t.Fatal(err)
	}
	valid := bytes.Clone(p.body)
	changes := map[string]string{"version": `"v":2`, "account": `"account":"999999999999"`, "region": `"region":"eu-west-2"`, "iid": `"iid":"i-2123456789abcdef0"`, "ref": `"box_ref":"other"`, "lifetime": `"box_lifetime":"` + strings.Repeat("0", 64) + `"`, "identity": `"identity_sha256":"` + strings.Repeat("0", 64) + `"`, "state": `"state":"stopped"`, "source": `"source":"event"`, "time": `"confirmed_at":"yesterday"`, "timezone": `"confirmed_at":"2026-10-27T12:00:00+01:00"`}
	fields := map[string]string{"version": "v", "account": "account", "region": "region", "iid": "iid", "ref": "box_ref", "lifetime": "box_lifetime", "identity": "identity_sha256", "state": "state", "source": "source", "time": "confirmed_at", "timezone": "confirmed_at"}
	for name, replacement := range changes {
		t.Run(name, func(t *testing.T) {
			var m map[string]json.RawMessage
			_ = json.Unmarshal(valid, &m)
			var x map[string]json.RawMessage
			_ = json.Unmarshal([]byte("{"+replacement+"}"), &x)
			m[fields[name]] = x[fields[name]]
			p.body, _ = json.Marshal(m)
			if _, ok, err := (&ProofCache{}).Load(context.Background(), p.client(), b); ok || err == nil {
				t.Fatal("invalid proof accepted")
			}
		})
	}
	for name, body := range map[string][]byte{"oversized": bytes.Repeat([]byte(" "), 2049), "duplicate": append([]byte(`{"v":1,`), valid[1:]...), "unknown": append([]byte(`{"extra":1,`), valid[1:]...), "missing": bytes.Replace(valid, []byte(`"state":"terminated",`), nil, 1), "trailing": append(bytes.Clone(valid), []byte(`{}`)...)} {
		t.Run(name, func(t *testing.T) {
			p.body = body
			if _, ok, err := (&ProofCache{}).Load(context.Background(), p.client(), b); ok || err == nil {
				t.Fatal("invalid proof accepted")
			}
		})
	}
	if _, _, err := (&ProofCache{}).Load(context.Background(), p.client(), ProofIdentity{}); err == nil {
		t.Fatal("unverified identity")
	}
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "departed", "111122223333", "eu-west-1", "i-1123456789abcdef0")
	v := boxid.Verifier{Account: "111122223333", Certs: signer.Certs()}
	for _, expected := range []string{"", "i-2123456789abcdef0"} {
		if _, err := VerifyProofIdentity(v, raw, boxid.Expect{Box: "departed", AWSRegion: "eu-west-1", TofuInstanceID: expected}, "regional-data"); err == nil {
			t.Fatal("unsigned ref trusted")
		}
	}
}
func TestTerminationProofRequestBudget(t *testing.T) {
	b := proofIdentity(t)
	p := &proofTransport{}
	api := p.client()
	now := time.Now()
	cache := &ProofCache{Now: func() time.Time { return now }}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Go(func() {
			_, ok, err := cache.Load(context.Background(), api, b)
			if ok || err != nil {
				t.Errorf("absence: %v %v", ok, err)
			}
		})
	}
	wg.Wait()
	if p.gets != 1 {
		t.Fatalf("gets=%d", p.gets)
	}
	r := proofConfirmer()
	if _, err := r.c.PersistTermination(context.Background(), api, b, "survivor", &ProofCache{}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Second)
	for i := 0; i < 20; i++ {
		if _, ok, err := cache.Load(context.Background(), api, b); !ok || err != nil {
			t.Fatalf("present %v %v", ok, err)
		}
	}
	if p.gets != 2 {
		t.Fatalf("gets=%d", p.gets)
	}
	t.Run("local creation replaces absence", func(t *testing.T) {
		p := &proofTransport{}
		cache := &ProofCache{}
		_, _, _ = cache.Load(context.Background(), p.client(), b)
		if _, err := proofConfirmer().c.PersistTermination(context.Background(), p.client(), b, "survivor", cache); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := cache.Load(context.Background(), p.client(), b); !ok || err != nil {
			t.Fatal(err)
		}
		if p.gets != 1 {
			t.Fatal(p.gets)
		}
	})
	t.Run("errors remain refusals", func(t *testing.T) {
		p := &proofTransport{denyGet: true}
		cache := &ProofCache{}
		for i := 0; i < 20; i++ {
			if _, ok, err := cache.Load(context.Background(), p.client(), b); ok || err == nil {
				t.Fatal("error accepted")
			}
		}
		if p.gets != 1 {
			t.Fatal(p.gets)
		}
	})
}
func TestRequestConfirmationEnqueues(t *testing.T) {
	r := proofConfirmer()
	var calls atomic.Int32
	r.c.OnConfirmed = func(ctx context.Context, iid string) error {
		if calls.Add(1) == 1 {
			return errors.New("journal")
		}
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		if !r.c.cache[iid].yes {
			t.Fatal("callback before publication")
		}
		return nil
	}
	if _, err := r.c.Terminated(context.Background(), "i-1123456789abcdef0"); err == nil {
		t.Fatal("journal error lost")
	}
	if yes, err := r.c.Terminated(context.Background(), "i-1123456789abcdef0"); !yes || err != nil {
		t.Fatal(yes, err)
	}
	if calls.Load() != 2 || len(r.f.ids) != 1 {
		t.Fatal("positive hit not retried")
	}
}

func TestTerminationProofPersistenceRetryBound(t *testing.T) {
	b := proofIdentity(t)
	p := &proofTransport{failPut: true}
	r := proofConfirmer()
	cache := &ProofCache{Now: func() time.Time { return r.at }}
	for i := 0; i < 20; i++ {
		if _, err := r.c.PersistTermination(context.Background(), p.client(), b, "survivor", cache); err == nil {
			t.Fatal("failed write accepted")
		}
	}
	if p.puts != 1 || p.gets != 1 {
		t.Fatalf("failed persistence puts=%d gets=%d", p.puts, p.gets)
	}
	r.at = r.at.Add(10 * time.Second)
	p.failPut = false
	proof, err := r.c.PersistTermination(context.Background(), p.client(), b, "survivor", cache)
	if err != nil {
		t.Fatal(err)
	}
	if p.puts != 2 || p.gets != 1 || !proof.ConfirmedAt.Equal(r.at.Add(-10*time.Second)) {
		t.Fatalf("retry lost original evidence: puts=%d gets=%d proof=%+v", p.puts, p.gets, proof)
	}
}

func TestTerminationProofCallerCancellation(t *testing.T) {
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprint(write), func(t *testing.T) {
			b := proofIdentity(t)
			r := proofConfirmer()
			transport := &proofTransport{}
			api := transport.client()
			cache := &ProofCache{}
			// Prime Describe independently so this exercises proof I/O cancellation.
			if _, err := r.c.terminated(t.Context(), b.Evidence().Cloud.InstanceID); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if write {
				if _, err := r.c.PersistTermination(ctx, api, b, "survivor", cache); err == nil {
					t.Fatal("cancel accepted")
				}
				if _, err := r.c.PersistTermination(t.Context(), api, b, "survivor", cache); err != nil {
					t.Fatalf("caller cancellation poisoned writer: %v", err)
				}
			} else {
				if _, _, err := cache.Load(ctx, api, b); err == nil {
					t.Fatal("cancel accepted")
				}
				if _, _, err := cache.Load(t.Context(), api, b); err != nil {
					t.Fatalf("caller cancellation poisoned reader: %v", err)
				}
			}
		})
	}
}

func TestTerminationProofDescribeCallerCancellation(t *testing.T) {
	b := proofIdentity(t)
	r := proofConfirmer()
	r.c.API = func(ctx context.Context, _ string) (EC2, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return r.f, nil
	}
	cache := &ProofCache{}
	api := (&proofTransport{}).client()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.c.PersistTermination(ctx, api, b, "survivor", cache); err == nil {
		t.Fatal("cancel accepted")
	}
	if _, err := r.c.PersistTermination(t.Context(), api, b, "survivor", cache); err != nil {
		t.Fatalf("Describe cancellation poisoned proof retry: %v", err)
	}
}

type departureTimeoutProof struct {
	ProofStore
	calls int
}

func (p *departureTimeoutProof) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	p.calls++
	return nil, context.DeadlineExceeded
}
func TestDepartureProofInternalTimeoutCached(t *testing.T) {
	b := proofIdentity(t)
	api := &departureTimeoutProof{}
	cache := &ProofCache{}
	for range 20 {
		_, _, _ = cache.Load(context.Background(), api, b)
	}
	if api.calls != 1 {
		t.Fatalf("proof calls = %d, want 1", api.calls)
	}
}

func TestTerminationProofDistinguishesLiveOwner(t *testing.T) {
	b := proofIdentity(t)
	apiErr := errors.New("RequestLimitExceeded")
	for _, tc := range []struct {
		name       string
		out        *ec2.DescribeInstancesOutput
		apiErr     error
		state      string
		terminated bool
	}{
		{name: "running", out: describe("111122223333", b.Evidence().Cloud.InstanceID, types.InstanceStateNameRunning), state: "running"},
		{name: "stopped", out: describe("111122223333", b.Evidence().Cloud.InstanceID, types.InstanceStateNameStopped), state: "stopped"},
		{name: "shutting-down", out: describe("111122223333", b.Evidence().Cloud.InstanceID, types.InstanceStateNameShuttingDown), state: "shutting-down"},
		{name: "unknown state", out: describe("111122223333", b.Evidence().Cloud.InstanceID, "unknown"), state: "unknown"},
		{name: "missing state", out: describe("111122223333", b.Evidence().Cloud.InstanceID, "")},
		{name: "account mismatch", out: describe("999999999999", b.Evidence().Cloud.InstanceID, types.InstanceStateNameRunning)},
		{name: "instance mismatch", out: describe("111122223333", "i-2123456789abcdef0", types.InstanceStateNameRunning)},
		{name: "missing instance", out: &ec2.DescribeInstancesOutput{}},
		{name: "API error", apiErr: apiErr},
		{name: "terminated", out: describe("111122223333", b.Evidence().Cloud.InstanceID, types.InstanceStateNameTerminated), terminated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := proofConfirmer()
			r.f.out, r.f.err = tc.out, tc.apiErr
			store := &proofTransport{}
			cache := &ProofCache{Now: func() time.Time { return r.at }}
			for range 2 {
				proof, err := r.c.PersistTermination(t.Context(), store.client(), b, "survivor", cache)
				if tc.terminated {
					if err != nil || proof.State != "terminated" || store.puts != 1 {
						t.Fatalf("proof=%+v err=%v puts=%d", proof, err, store.puts)
					}
					continue
				}
				if err == nil || store.puts != 0 {
					t.Fatalf("refusal err=%v puts=%d", err, store.puts)
				}
				if tc.state != "" {
					var live *OwnerNotTerminatedError
					joined := errors.Join(errors.New("proof read failed"), err)
					if !errors.Is(joined, ErrOwnerNotTerminated) || !errors.As(joined, &live) || live.IID != b.Evidence().Cloud.InstanceID || live.State != tc.state || errors.Is(err, ErrTerminationProof) {
						t.Errorf("live owner classified as %v", err)
					}
				} else if tc.apiErr != nil {
					if errors.Is(err, ErrOwnerNotTerminated) {
						t.Errorf("API failure classified as live: %v", err)
					}
					if !errors.Is(err, apiErr) {
						t.Errorf("API error lost: %v", err)
					}
				} else if !errors.Is(err, ErrTerminationProof) || errors.Is(err, ErrOwnerNotTerminated) {
					t.Errorf("invalid observation classified as %v", err)
				}
			}
			if len(r.f.ids) != 1 {
				t.Fatalf("describes=%d", len(r.f.ids))
			}
		})
	}
}
