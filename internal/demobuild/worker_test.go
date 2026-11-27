//go:build linux

package demobuild

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func workerFixture(t *testing.T) (*Worker, Job, ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	src := archive(t, starter(t))
	v, _, err := ValidateSource(bytes.NewReader(src), testLock(t))
	if err != nil {
		t.Fatal(err)
	}
	w := &Worker{removeSandbox: func(string) error { return nil }, ready: true, cfg: demo.Config{Account: "shop", Fleet: "demo", Domain: "example.com", BuildConcurrency: 1}, box: "box-1", pub: pub, lock: testLock(t), digest: strings.Repeat("b", 64), root: t.TempDir(), slots: make(chan struct{}, 1), proof: func(context.Context) error { return nil }, admit: func(context.Context) error { return nil }}
	w.prepare = func(context.Context, string, Source) (func() error, error) { return func() error { return nil }, nil }
	w.run = func(context.Context, string, Lock) (BuildOutput, error) { return BuildOutput{}, nil }
	j := Job{ID: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)), DemoID: base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 16)), Account: "shop", App: "tmp-demo-bright-otter-42", Host: "bright-otter-42.example.com", Lifetime: "life-1", Fleet: "demo", Box: "box-1", SourceSHA256: v.SHA256, BundleSHA256: w.digest, Generation: 1, Attempt: 1, Deadline: time.Now().UTC().Add(time.Minute)}
	return w, j, priv, src
}

type neverRead struct{ t *testing.T }

func (r neverRead) Read([]byte) (int, error) {
	r.t.Fatal("read source before grant refusal")
	return 0, io.EOF
}

func TestDemoBuildSnapshotRecoveryAdmission(t *testing.T) {
	for _, initialPoison := range []bool{false, true} {
		t.Run(fmt.Sprintf("initialPoison=%t", initialPoison), func(t *testing.T) {
			fakeUnitController(t)
			systemctl = func(context.Context, ...string) (string, error) {
				return "MemoryMax=1073741824\nMemorySwapMax=0\nTasksMax=128\nCPUQuotaPerSecUSec=500ms\n", nil
			}
			w, j, key, src := workerFixture(t)
			w.snapshotPoisoned = initialPoison
			wire, err := SignJob(key, j)
			if err != nil {
				t.Fatal(err)
			}
			refuse := func() {
				t.Helper()
				if w.available() {
					t.Fatal("builds available before successful snapshot recovery")
				}
				if _, err := w.Readiness(t.Context()); err == nil {
					t.Fatal("advertised before successful snapshot recovery")
				}
				if _, err := w.Build(t.Context(), wire, neverRead{t}); err == nil {
					t.Fatal("build admitted before successful snapshot recovery")
				}
			}
			if initialPoison {
				refuse()
			}
			if err := w.RecoverSnapshots(t.Context(), func(context.Context) error { return ErrBuild }); !errors.Is(err, ErrBuild) {
				t.Fatalf("recovery error = %v", err)
			}
			refuse()
			if err := w.RecoverSnapshots(t.Context(), func(context.Context) error {
				refuse()
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Readiness(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := w.Build(t.Context(), wire, bytes.NewReader(src)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDemoBuildWrongGrant(t *testing.T) {
	for _, mutate := range []func(*Job){func(j *Job) { j.Account = "other" }, func(j *Job) { j.Box = "box-2" }, func(j *Job) { j.Fleet = "other" }, func(j *Job) { j.Host = "bright-otter-42.other.example.com" }, func(j *Job) { j.BundleSHA256 = strings.Repeat("c", 64) }, func(j *Job) { j.Deadline = time.Now().Add(BuildWindow + ClockSkew + time.Second) }} {
		w, j, priv, _ := workerFixture(t)
		mutate(&j)
		wire, err := SignJob(priv, j)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Build(context.Background(), wire, neverRead{t}); err == nil {
			t.Fatal("accepted wrong grant")
		}
		files, _ := os.ReadDir(w.root)
		if len(files) != 0 {
			t.Fatal("wrong grant created root state")
		}
	}
}

func TestDemoBuildSlotsAndReplay(t *testing.T) {
	w, j, priv, src := workerFixture(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var live atomic.Int32
	w.run = func(ctx context.Context, _ string, _ Lock) (BuildOutput, error) {
		if live.Add(1) > 1 {
			t.Error("concurrency exceeded")
		}
		close(entered)
		<-release
		live.Add(-1)
		return BuildOutput{}, nil
	}
	wire, _ := SignJob(priv, j)
	done := make(chan error, 1)
	go func() { _, err := w.Build(context.Background(), wire, bytes.NewReader(src)); done <- err }()
	<-entered
	j.ID = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32))
	second, _ := SignJob(priv, j)
	if _, err := w.Build(context.Background(), second, neverRead{t}); err == nil {
		t.Fatal("overfilled slots")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := w.Build(context.Background(), wire, neverRead{t}); err == nil {
		t.Fatal("replayed completed attempt")
	}
	// A new process reads the same durable marker before it opens source.
	w2 := &Worker{ready: true, cfg: w.cfg, box: w.box, pub: w.pub, lock: w.lock, digest: w.digest, root: w.root, slots: make(chan struct{}, 1), proof: w.proof, prepare: w.prepare, run: w.run, admit: w.admit}
	if _, err := w2.Build(context.Background(), wire, neverRead{t}); err == nil {
		t.Fatal("replayed after root restart")
	}
}

func TestDemoBuildCleanupOrder(t *testing.T) {
	for _, failure := range []string{"success", "compile", "cancel", "stop"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			os.Mkdir(filepath.Join(dir, "out"), 0755)
			os.WriteFile(filepath.Join(dir, "out/app"), arm64ELF(), 0644)
			stopped := false
			i := &runInvocation{dir: dir, startWait: func(ctx context.Context) error {
				if failure == "compile" {
					return errors.New("compile")
				}
				if failure == "cancel" {
					return context.Canceled
				}
				return nil
			}, stop: func() error {
				stopped = true
				if failure == "stop" {
					return errors.New("stop unproven")
				}
				return nil
			}}
			out, err := Run(context.WithValue(context.Background(), runContextKey{}, i), dir, testLock(t))
			out.Release()
			if !stopped || (err == nil) != (failure == "success") {
				t.Fatalf("stop=%v err=%v", stopped, err)
			}
			if failure != "success" && len(out.Binary) != 0 {
				t.Fatal("collected before successful termination")
			}
		})
	}
}

func TestDemoBuildOutputSymlink(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(outside, arm64ELF(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "out"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "out/app")); err != nil {
		t.Fatal(err)
	}
	i := &runInvocation{dir: dir, startWait: func(context.Context) error { return nil }, stop: func() error { return nil }}
	if _, err := Run(context.WithValue(t.Context(), runContextKey{}, i), dir, testLock(t)); err == nil {
		t.Fatal("followed output outside job")
	}
}

func TestDemoBuildSourceHash(t *testing.T) {
	w, j, priv, src := workerFixture(t)
	j.SourceSHA256 = strings.Repeat("d", 64)
	w.prepare = func(context.Context, string, Source) (func() error, error) {
		t.Fatal("wrong source reached filesystem preparation")
		return nil, nil
	}
	wire, _ := SignJob(priv, j)
	if _, err := w.Build(t.Context(), wire, bytes.NewReader(src)); err == nil {
		t.Fatal("accepted different source")
	}
}

func TestDemoBuildGrantClockSkew(t *testing.T) {
	w, j, key, _ := workerFixture(t)
	for _, extra := range []time.Duration{time.Second, 10 * time.Second} {
		j.Deadline = time.Now().Add(BuildWindow + extra)
		wire, err := SignJob(key, j)
		if err != nil {
			t.Fatal(err)
		}
		_, err = w.GrantDeadline(wire)
		if (err == nil) != (extra == time.Second) {
			t.Fatalf("skew=%s error=%v", extra, err)
		}
	}
}

func TestDemoBuildSourceHashBeforeParse(t *testing.T) {
	w, j, key, _ := workerFixture(t)
	wire, _ := SignJob(key, j)
	out, err := w.Build(t.Context(), wire, strings.NewReader("not a gzip archive"))
	if !errors.Is(err, ErrJob) || len(out.Diagnostics) != 0 {
		t.Fatalf("mismatched source reached parser: err=%v diagnostics=%v", err, out.Diagnostics)
	}
}

func TestDemoBuildTornMarkerPoisonsReadiness(t *testing.T) {
	fakeUnitController(t)
	systemctl = func(context.Context, ...string) (string, error) {
		return "MemoryMax=1073741824\nMemorySwapMax=0\nTasksMax=128\nCPUQuotaPerSecUSec=500ms\n", nil
	}
	w, j, key, _ := workerFixture(t)
	if err := os.Mkdir(filepath.Join(w.root, "seen"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.root, "seen", j.ID), nil, 0600); err != nil {
		t.Fatal(err)
	}
	wire, _ := SignJob(key, j)
	if _, err := w.Build(t.Context(), wire, neverRead{t}); err == nil {
		t.Fatal("accepted torn marker")
	}
	ready, err := w.Readiness(t.Context())
	if err == nil || ready.Capability != "" {
		t.Fatalf("torn marker advertised readiness: %+v %v", ready, err)
	}
}

func TestDemoBuildInitializationGatesReadinessAndBuilds(t *testing.T) {
	for _, failure := range []string{"success", "bundle", "recovery", "probe", "cancel"} {
		t.Run(failure, func(t *testing.T) {
			fakeUnitController(t)
			systemctl = func(context.Context, ...string) (string, error) {
				return "MemoryMax=1073741824\nMemorySwapMax=0\nTasksMax=128\nCPUQuotaPerSecUSec=500ms\n", nil
			}
			w, j, key, src := workerFixture(t)
			w.ready = false
			wire, _ := SignJob(key, j)
			refuse := func() {
				t.Helper()
				if ready, err := w.Readiness(t.Context()); err == nil || ready.Capability != "" {
					t.Fatalf("uninitialized worker advertised: %+v %v", ready, err)
				}
				if _, err := w.Build(t.Context(), wire, neverRead{t}); err == nil {
					t.Fatal("uninitialized build accepted")
				}
				if _, err := w.GrantDeadline(wire); err == nil {
					t.Fatal("uninitialized grant accepted")
				}
			}
			refuse()
			stages := make(chan string)
			proceed := make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stage := func(name string) func(context.Context) error {
				return func(ctx context.Context) error {
					stages <- name
					select {
					case <-proceed:
					case <-ctx.Done():
						return ctx.Err()
					}
					if name == failure {
						return ErrBuild
					}
					return nil
				}
			}
			done := make(chan error, 1)
			go func() { done <- w.initialize(ctx, stage("bundle"), stage("recovery"), stage("probe")) }()
			for _, name := range []string{"bundle", "recovery", "probe"} {
				if got := <-stages; got != name {
					t.Fatalf("stage=%s want=%s", got, name)
				}
				refuse()
				if failure == "cancel" {
					cancel()
					break
				}
				proceed <- struct{}{}
				if name == failure {
					break
				}
			}
			err := <-done
			if failure != "success" {
				if err == nil {
					t.Fatal("initialization unexpectedly succeeded")
				}
				refuse()
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ready, err := w.Readiness(t.Context()); err != nil || ready.Capability != "anonymous-demo-v1" {
				t.Fatalf("ready=%+v err=%v", ready, err)
			}
			if _, err := w.Build(t.Context(), wire, bytes.NewReader(src)); err != nil {
				t.Fatal(err)
			}
			if err := w.initialize(t.Context(), func(context.Context) error { t.Fatal("initialized twice"); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDemoBuildSignedMalformedSourceReachesValidation(t *testing.T) {
	w, j, key, _ := workerFixture(t)
	source := []byte("not a gzip archive")
	digest := sha256.Sum256(source)
	j.SourceSHA256 = hex.EncodeToString(digest[:])
	wire, err := SignJob(key, j)
	if err != nil {
		t.Fatal(err)
	}
	out, err := w.Build(t.Context(), wire, bytes.NewReader(source))
	if !errors.Is(err, ErrSource) || len(out.Diagnostics) == 0 {
		t.Fatalf("matching signed bytes skipped validation: err=%v diagnostics=%v", err, out.Diagnostics)
	}
}

func TestDemoBuildMissingBundleRemainsUnavailable(t *testing.T) {
	w, j, key, _ := workerFixture(t)
	w.ready = false
	w.cfg.ToolchainDir = filepath.Join(t.TempDir(), "absent")
	if err := w.Initialize(t.Context()); err == nil {
		t.Fatal("missing bundle initialized")
	}
	if ready, err := w.Readiness(t.Context()); err == nil || ready.Capability != "" {
		t.Fatalf("missing bundle advertised: %+v %v", ready, err)
	}
	wire, _ := SignJob(key, j)
	if _, err := w.Build(t.Context(), wire, neverRead{t}); err == nil {
		t.Fatal("missing bundle admitted build")
	}
}
