//go:build linux || darwin

package grouproll

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
)

// Spec §5.4 and §10.5: plan, roll, replace and remove run end to end
// in-process with the fake Group and Box, every object read (edges files,
// the region's host locks, the signed router pointer) served by a real
// store: MinIO under CARLOS_MINIO_TEST=1, else a directory store. No
// AWS_* variable is set while they run; nothing here needs an AWS
// configuration.

// TestEndToEndNoAWSEnvironment runs the four verbs with every AWS_*
// variable unset, the objects in a directory store.
func TestEndToEndNoAWSEnvironment(t *testing.T) {
	unsetAWSEnvironment(t)
	root := release.NewDirStore(t.TempDir())
	runEndToEnd(t, func(t *testing.T, name string) release.Store {
		return release.NewPrefixStore(root, t.Name()+"/"+name+"/")
	})
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "AWS_") {
			t.Fatalf("%s set during the run", kv)
		}
	}
}

// TestEndToEndMinio runs the four verbs against a real S3-compatible
// server: every object the engine reads is MinIO's answer. Skipped unless
// CARLOS_MINIO_TEST=1; .amadan/ci.d/30-minio-contract stands the server
// up and requires this test's PASS line.
func TestEndToEndMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running MinIO and the MINIO_* env vars) to run the group verbs against MinIO; see .amadan/ci.d/30-minio-contract")
	}
	env := map[string]string{}
	for _, name := range []string{"MINIO_ENDPOINT", "MINIO_SCOPED_KEY", "MINIO_SCOPED_SECRET", "MINIO_BUCKET"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is not set (required when CARLOS_MINIO_TEST=1)", name)
		}
	}
	unsetAWSEnvironment(t)
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider(env["MINIO_SCOPED_KEY"], env["MINIO_SCOPED_SECRET"], ""),
		BaseEndpoint:               aws.String(env["MINIO_ENDPOINT"]),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	s3 := &release.S3Store{Client: client, Bucket: env["MINIO_BUCKET"]}
	nonce := make([]byte, 8)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	run := "grouproll-e2e/" + hex.EncodeToString(nonce) + "/"
	t.Cleanup(func() {
		keys, err := s3.List(context.Background(), run)
		if err != nil {
			t.Errorf("cleanup listing: %v", err)
		}
		for _, k := range keys {
			if err := s3.Delete(context.Background(), k); err != nil {
				t.Errorf("cleanup %s: %v", k, err)
			}
		}
	})
	runEndToEnd(t, func(t *testing.T, name string) release.Store {
		return release.NewPrefixStore(s3, run+t.Name()+"/"+name+"/")
	})
}

// unsetAWSEnvironment unsets every AWS_* variable for the test.
func unsetAWSEnvironment(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "AWS_") {
			t.Setenv(name, "") // restored after the test
			os.Unsetenv(name)
		}
	}
}

// publishedObjects is the engine's object store for one harness: each
// bucket is a real store (back) that the fake publishes into. Before a
// read, the fake's own answer for that key or prefix (fakeStore: the
// boxes' edges files, the agents' locks, the release pointer) is written
// to or removed from back, as the boxes and the release process publish
// them; the engine then gets back's answer, never the fake's. The engine
// never writes an object: Put and Delete fail the test.
type publishedObjects struct {
	t     *testing.T
	f     *fake
	back  func(t *testing.T, bucket string) release.Store
	mu    sync.Mutex
	store map[string]release.Store
	reads map[string]int
}

func (p *publishedObjects) Bucket(name string) release.Store {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.store[name] == nil {
		p.store[name] = p.back(p.t, name)
	}
	return publishedStore{p: p, fake: p.f.Bucket(name), back: p.store[name], bucket: name}
}

func (p *publishedObjects) count(kind string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reads[kind]
}

type publishedStore struct {
	p      *publishedObjects
	fake   release.Store
	back   release.Store
	bucket string
}

// kind names a read for the counts: router pointer, edges or lock.
func (s publishedStore) read(method, key string) {
	kind := "lock"
	switch {
	case strings.HasPrefix(key, "control/system/router/"):
		kind = "pointer"
	case strings.HasPrefix(key, "control/edges/"):
		kind = "edges"
	}
	s.p.mu.Lock()
	s.p.reads[method+" "+kind]++
	s.p.mu.Unlock()
}

// publish writes body at key, replacing what is there (Put is create-only
// without the current etag).
func (s publishedStore) publish(ctx context.Context, key string, body []byte) error {
	_, etag, err := s.back.Get(ctx, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = s.back.Put(ctx, key, body, etag)
	return err
}

func (s publishedStore) withdraw(ctx context.Context, key string) error {
	if err := s.back.Delete(ctx, key); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// sync makes back hold exactly keys under prefix (bodies a later Get
// publishes; a new key starts as an empty object).
func (s publishedStore) sync(ctx context.Context, prefix string, keys []string) error {
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	have, err := s.back.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, k := range have {
		if !want[k] {
			if err := s.withdraw(ctx, k); err != nil {
				return err
			}
		}
		delete(want, k)
	}
	for k := range want {
		if err := s.publish(ctx, k, []byte("{}")); err != nil {
			return err
		}
	}
	return nil
}

func (s publishedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, _, err := s.fake.Get(ctx, key)
	switch {
	case errors.Is(err, os.ErrNotExist):
		err = s.withdraw(ctx, key)
	case err != nil:
		return nil, "", err // an injected outage: the read fails as the provider would
	default:
		err = s.publish(ctx, key, body)
	}
	if err != nil {
		s.p.t.Fatalf("publishing %s/%s: %v", s.bucket, key, err)
	}
	s.read("get", key)
	return s.back.Get(ctx, key)
}

func (s publishedStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.fake.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	if err := s.sync(ctx, prefix, keys); err != nil {
		s.p.t.Fatalf("publishing %s/%s: %v", s.bucket, prefix, err)
	}
	s.read("list", prefix)
	return s.back.List(ctx, prefix)
}

// ListDirs publishes each host directory the fake lists with an object
// that is not a lock (a host's other data), and removes the others.
func (s publishedStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	dirs, err := s.fake.ListDirs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	if err := s.syncDirs(ctx, prefix, dirs); err != nil {
		s.p.t.Fatalf("publishing %s/%s: %v", s.bucket, prefix, err)
	}
	s.read("dirs", prefix)
	return s.back.ListDirs(ctx, prefix)
}

func (s publishedStore) syncDirs(ctx context.Context, prefix string, dirs []string) error {
	have, err := s.back.ListDirs(ctx, prefix)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, d := range dirs {
		want[d] = true
		if err := s.publish(ctx, d+"data.db", []byte("data")); err != nil {
			return err
		}
	}
	for _, d := range have {
		if !want[d] {
			if err := s.sync(ctx, d, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s publishedStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.p.t.Errorf("the engine wrote %s/%s", s.bucket, key)
	return "", errors.New("read only")
}

func (s publishedStore) Delete(ctx context.Context, key string) error {
	s.p.t.Errorf("the engine deleted %s/%s", s.bucket, key)
	return errors.New("read only")
}

// attach makes the harness's engines read objects from back.
func attach(t *testing.T, h *harness, back func(t *testing.T, bucket string) release.Store) *publishedObjects {
	p := &publishedObjects{t: t, f: h.f, back: back, store: map[string]release.Store{}, reads: map[string]int{}}
	h.objects = p
	return p
}

// mustRead fails unless the backing store answered each kind of read.
func (p *publishedObjects) mustRead(t *testing.T, kinds ...string) {
	t.Helper()
	for _, k := range kinds {
		if p.count(k) == 0 {
			t.Errorf("no %q read reached the store: %v", k, p.reads)
		}
	}
}

func runEndToEnd(t *testing.T, back func(t *testing.T, bucket string) release.Store) {
	t.Run("plan", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		p := attach(t, h, back)
		ok, err := h.plan(fakeIID, newSHA)
		if err != nil || !ok {
			t.Fatalf("plan = %v, %v\n%s", ok, err, h.out.String())
		}
		if len(h.verbs()) != 0 {
			t.Fatalf("plan wrote %v", h.verbs())
		}
		p.mustRead(t, "get edges")
	})

	t.Run("roll", func(t *testing.T) {
		h := newHeldHarness(t, 2, func(c *Config) {
			pub := strings.TrimSpace(string(floorFixture(t, "router-pointer-golden.pub")))
			c.ReleasePublicKey = &pub
		})
		h.rollPointer(t, "v0.35.0")
		p := attach(t, h, back)
		if err := h.heldRoll(); err != nil {
			t.Fatalf("%v\n%s", err, h.out.String())
		}
		f := h.f
		want := []string{"prepare", "minimum", "enter", "drain", "permit", "apply", "exit", "fence-clear", "minimum", "revoke"}
		if !reflect.DeepEqual(f.writes, want) {
			t.Fatalf("writes %v", f.writes)
		}
		if f.minimum != 2 || f.desired != 2 || f.boxes[fakeIID]["binary_sha256"] != newSHA || h.activeTx() != "" {
			t.Fatalf("shape %d %d binary %v", f.minimum, f.desired, f.boxes[fakeIID]["binary_sha256"])
		}
		floor, _ := h.txJournal("t6-roll").Last("floor", nil)
		if floor["rule"] != "drain" || !sameValue(floor["releases"], map[string]any{newSHA: "v0.35.0"}) {
			t.Fatalf("floor %v", floor)
		}
		h.mustH4()
		p.mustRead(t, "get pointer", "list edges", "get edges", "dirs lock", "list lock", "get lock")
	})

	t.Run("replace", func(t *testing.T) {
		h := newHeldHarness(t, 2, nil)
		p := attach(t, h, back)
		if err := h.depart("replace", heldTx); err != nil {
			t.Fatalf("%v\n%s", err, h.out.String())
		}
		f := h.f
		if want := []string{"minimum", "enter", "drain", "edge-stop", "terminate", "desired", "minimum"}; !reflect.DeepEqual(h.verbs(), want) {
			t.Fatalf("verbs %v", h.verbs())
		}
		if f.minimum != 2 || f.desired != 2 || f.states[fakeIID] != "Terminated" || f.states[replacementIID] != "InService" {
			t.Fatalf("shape %d %d states %v", f.minimum, f.desired, f.states)
		}
		if done, _ := h.txJournal(heldTx).Last("done", nil); done["outcome"] != "replaced" {
			t.Fatalf("done %v", done)
		}
		h.mustH4()
		p.mustRead(t, "list edges", "get edges", "dirs lock", "list lock", "get lock")
		// The departure was read from the store: the member's edges file is
		// gone from it and the replacement's is there.
		keys, err := p.Bucket(h.c.Bucket).(publishedStore).back.List(bg, "control/edges/")
		if err != nil {
			t.Fatal(err)
		}
		listed := strings.Join(keys, " ")
		if strings.Contains(listed, ref(fakeIID)) || !strings.Contains(listed, ref(replacementIID)) {
			t.Fatalf("edges in the store: %v", keys)
		}
	})

	t.Run("remove", func(t *testing.T) {
		third := ref(fmt.Sprintf("i-%017x", 2))
		h := removeHarness(t, map[string]any{ref(fakeIID): []any{"shop"}, ref(fakePeer): []any{"shop"}, third: []any{"blog"}})
		p := attach(t, h, back)
		if err := h.depart("remove", heldTx); err != nil {
			t.Fatalf("%v\n%s", err, h.out.String())
		}
		f := h.f
		if want := []string{"minimum", "enter", "drain", "edge-stop", "terminate"}; !reflect.DeepEqual(h.verbs(), want) {
			t.Fatalf("verbs %v", h.verbs())
		}
		if f.minimum != 2 || f.desired != 2 || f.maximum != 3 || f.states[fakeIID] != "Terminated" {
			t.Fatalf("shape %d %d %d state %s", f.minimum, f.desired, f.maximum, f.states[fakeIID])
		}
		if done, _ := h.txJournal(heldTx).Last("done", nil); done["outcome"] != "removed" {
			t.Fatalf("done %v", done)
		}
		h.mustH4()
		p.mustRead(t, "list edges", "get edges", "dirs lock", "list lock", "get lock")
	})
}
