package host

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoJobsWorkerFencing(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demobuild.NewJobID()
	hash := sha256.Sum256([]byte("source"))
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "demo.example.com", BuildConcurrency: 1}
	j := demobuild.Job{ID: id, DemoID: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 16)), Account: "shop", App: "tmp-demo-bright-otter-42", Host: "bright-otter-42.demo.example.com", Lifetime: "life", Fleet: "demo", Box: "box", SourceSHA256: hex.EncodeToString(hash[:]), BundleSHA256: hex.EncodeToString(make([]byte, 32)), Generation: 1, Attempt: 1, Deadline: time.Now().Add(30 * time.Second)}
	wire, err := demobuild.SignJob(priv, j)
	if err != nil {
		t.Fatal(err)
	}
	var picked atomic.Int32
	w := &demoWorker{cfg: cfg, pub: pub, box: "box", ready: demobuild.WorkerReady{BundleSHA256: j.BundleSHA256}, pickup: func(context.Context, demobuild.Job) ([]byte, error) {
		picked.Add(1)
		return nil, errors.New("not picked")
	}}
	if err := w.Accept(t.Context(), wire); err == nil {
		t.Fatal("failed pickup accepted")
	}
	if picked.Load() != 1 {
		t.Fatal("pickup not attempted")
	}
	j.Box = "other"
	wire, _ = demobuild.SignJob(priv, j)
	if err := w.Accept(t.Context(), wire); err == nil || picked.Load() != 1 {
		t.Fatal("wrong box reached pickup")
	}
	j.Box = "box"
	j.BundleSHA256 = j.SourceSHA256
	wire, _ = demobuild.SignJob(priv, j)
	if err := w.Accept(t.Context(), wire); err == nil || picked.Load() != 1 {
		t.Fatal("wrong bundle reached pickup")
	}
}
func TestDemoJobsIdleAndFleetIndex(t *testing.T) {
	var opened atomic.Int32
	env := func(k string) string {
		if k == "CARLOS_CHANGE_INDEX" {
			return "read"
		}
		if k == "CARLOS_FLEET" {
			return "demo"
		}
		if k == "CARLOS_TUNNEL_NAME" {
			return "demo/box"
		}
		return ""
	}
	if v := armChangeIndex(t.Context(), env, func(context.Context) (release.Store, error) { opened.Add(1); return nil, errors.New("unexpected") }); v != nil || opened.Load() != 0 {
		t.Fatal("fleet index armed")
	}
	w := &demoWorker{cfg: demo.Config{BuildConcurrency: 1}, build: func(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error) {
		t.Error("idle worker built")
		return demobuild.BuildOutput{}, nil
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.drain(ctx, nil)
}

func TestDemoJobsWorkerPendingDrains(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	identity, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cfg := demo.Config{Account: "shop", Fleet: "demo", Domain: "demo.example.com", BuildConcurrency: 1}
	started := make(chan string, 3)
	finish := make(chan struct{})
	w := &demoWorker{cfg: cfg, pub: pub, box: "box", ready: demobuild.WorkerReady{BundleSHA256: strings.Repeat("b", 64)}, pickup: func(ctx context.Context, j demobuild.Job) ([]byte, error) {
		started <- j.ID
		select {
		case <-ctx.Done():
		case <-finish:
		}
		return nil, errors.New("stop at pickup")
	}}
	in := make(chan []byte, 16)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); w.drain(ctx, in) }()
	defer func() { cancel(); <-done }()
	for range 3 {
		id, _ := demobuild.NewJobID()
		j := demobuild.Job{ID: id, DemoID: identity.ID, Account: "shop", App: identity.App, Host: identity.Name + ".demo.example.com", Lifetime: "life", Fleet: "demo", Box: "box", SourceSHA256: strings.Repeat("a", 64), BundleSHA256: strings.Repeat("b", 64), Generation: 1, Attempt: 1, Deadline: time.Now().Add(30 * time.Second)}
		wire, err := demobuild.SignJob(priv, j)
		if err != nil {
			t.Fatal(err)
		}
		in <- wire
		in <- wire
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first not scheduled")
	}
	select {
	case <-started:
		t.Fatal("local slot budget exceeded")
	case <-time.After(20 * time.Millisecond):
	}
	close(finish)
	for range 2 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("pending work did not drain on completion")
		}
	}
}

type demoSourceStore struct {
	release.Store
	read   int64
	closed bool
}

func (s *demoSourceStore) Open(context.Context, string) (io.ReadCloser, string, error) {
	return &demoSourceReader{s: s, left: demo.SourceMaxBytes + 100}, "", nil
}
func (s *demoSourceStore) Get(context.Context, string) ([]byte, string, error) {
	panic("unbounded Get used for source")
}

type demoSourceReader struct {
	s    *demoSourceStore
	left int64
}

func (r *demoSourceReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := min(int64(len(p)), r.left)
	clear(p[:n])
	r.left -= n
	r.s.read += n
	return int(n), nil
}
func (r *demoSourceReader) Close() error { r.s.closed = true; return nil }
func TestDemoJobsWorkerSourceBound(t *testing.T) {
	store := &demoSourceStore{}
	w := &demoWorker{store: store}
	if _, err := w.readSource(t.Context(), demobuild.Job{Account: "shop", App: "tmp-demo-bright-otter-42", ID: "id"}); err == nil {
		t.Fatal("oversized source accepted")
	}
	if store.read > demo.SourceMaxBytes+1 || !store.closed {
		t.Fatalf("source read=%d closed=%v", store.read, store.closed)
	}
}

type demoDeliveryStore struct {
	release.Store
	source []byte
	opens  int
}

func (s *demoDeliveryStore) Open(context.Context, string) (io.ReadCloser, string, error) {
	s.opens++
	return io.NopCloser(bytes.NewReader(s.source)), "", nil
}
func (s *demoDeliveryStore) Get(context.Context, string) ([]byte, string, error) {
	panic("source must stream")
}
func TestDemoJobsWorkerDelivery(t *testing.T) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"go.mod", "go.sum", "main.go"} {
		b, err := os.ReadFile("../demobuild/testdata/starter/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(b)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := demobuild.DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	source, _, err := demobuild.ValidateSource(bytes.NewReader(archive.Bytes()), lock)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	id, _ := demo.NewIdentity(rand.Reader)
	jobID, _ := demobuild.NewJobID()
	j := demobuild.Job{ID: jobID, DemoID: id.ID, Account: "shop", App: id.App, Host: id.Name + ".demo.example.com", Lifetime: "life", Fleet: "demo", Box: "box", SourceSHA256: source.SHA256, BundleSHA256: strings.Repeat("b", 64), Generation: 1, Attempt: 1, Deadline: time.Now().Add(30 * time.Second)}
	wire, err := demobuild.SignJob(priv, j)
	if err != nil {
		t.Fatal(err)
	}
	var picks, results atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer worker-token" || r.Header.Get("Carlos-Tunnel-Name") != "demo/box" {
			http.Error(w, "identity", 403)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pickup") {
			if picks.Add(1) > 1 {
				http.NotFound(w, r)
				return
			}
			raw, _ := io.ReadAll(r.Body)
			var in struct {
				Attempt uint32 `json:"attempt"`
			}
			if demobuild.DecodeMessage(raw, &in) != nil || in.Attempt != 1 {
				t.Error("pickup metadata")
			}
			picked := j
			picked.Deadline = time.Now().Add(180 * time.Second)
			wire, _ := demobuild.SignJob(priv, picked)
			w.Write(wire)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/result") {
			http.NotFound(w, r)
			return
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			http.Error(w, "multipart", 400)
			return
		}
		p, err := mr.NextPart()
		if err != nil {
			t.Error(err)
			return
		}
		raw, _ := io.ReadAll(p)
		var result demobuild.Result
		if demobuild.DecodeMessage(raw, &result) != nil || result.JobID != j.ID || result.Attempt != 1 || result.SourceSHA256 != j.SourceSHA256 || result.BundleSHA256 != j.BundleSHA256 || result.BinaryPath != "" {
			t.Error("result metadata")
		}
		p, err = mr.NextPart()
		if err != nil {
			t.Error(err)
			return
		}
		binary, _ := io.ReadAll(p)
		if string(binary) != "output" || result.BinarySize != 6 {
			t.Error("result bytes")
		}
		sum := sha256.Sum256(binary)
		if result.BinarySHA256 != hex.EncodeToString(sum[:]) {
			t.Error("result digest")
		}
		if _, err = mr.NextPart(); err != io.EOF {
			t.Error("extra result part")
		}
		results.Add(1)
		w.WriteHeader(204)
	}))
	defer server.Close()
	store := &demoDeliveryStore{source: source.Archive}
	built := 0
	w := &demoWorker{cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "demo.example.com", BuildConcurrency: 1}, pub: pub, box: "box", base: server.URL, ready: demobuild.WorkerReady{BundleSHA256: j.BundleSHA256}, store: store, http: server.Client(), credentials: func() (string, string, bool) { return "demo/box", "worker-token", true }, build: func(ctx context.Context, wire []byte, r io.Reader) (demobuild.BuildOutput, error) {
		got, err := demobuild.VerifyJob(pub, wire, time.Now())
		if err != nil || got.ID != j.ID || time.Until(got.Deadline) < 179*time.Second {
			t.Error("root did not get picked grant")
		}
		raw, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(raw, source.Archive) {
			t.Error("root source differs")
		}
		built++
		return demobuild.BuildOutput{Binary: []byte("output")}, nil
	}}
	w.pickup = w.pickupHTTP
	if err := w.Accept(t.Context(), wire); err != nil {
		t.Fatal(err)
	}
	if err := w.Accept(t.Context(), wire); err == nil {
		t.Fatal("duplicate pickup succeeded")
	}
	if built != 1 || store.opens != 1 || results.Load() != 1 {
		t.Fatalf("built=%d sourceReads=%d results=%d", built, store.opens, results.Load())
	}
}
