package demobuild

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/demo"
)

func TestDemoRetirementSignature(t *testing.T) {
	w, j, key, _ := workerFixture(t)
	r := Retirement{Demo: demo.Descriptor{ID: j.DemoID, Host: j.Host, Lifetime: j.Lifetime, ExpiresAt: j.Deadline.Unix()}, Account: j.Account, App: j.App, Fleet: j.Fleet, Box: j.Box, Tombstone: j.Deadline.Unix(), Jobs: []string{j.ID}}
	wire, err := SignRetirement(key, r)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyRetirement(w.pub, wire)
	if err != nil || got.Demo != r.Demo {
		t.Fatalf("verify: %+v %v", got, err)
	}
	jobWire, _ := SignJob(key, j)
	if _, err = VerifyRetirement(w.pub, jobWire); err == nil {
		t.Fatal("job accepted as retirement")
	}
	wire[len(wire)-8] ^= 1
	if _, err = VerifyRetirement(w.pub, wire); err == nil {
		t.Fatal("tampered retirement")
	}
}

func TestDemoLocalPurgeBuildOwnership(t *testing.T) {
	w, j, key, src := workerFixture(t)
	if err := w.reserve(j); err != nil {
		t.Fatal(err)
	}
	calls := 0
	w.purgeUnit = func(ctx context.Context, dir string) error { calls++; return os.RemoveAll(filepath.Dir(dir)) }
	dir := filepath.Join(w.root, j.ID, "1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"source", "output", "private-cache"} {
		os.WriteFile(filepath.Join(dir, name), []byte("private"), 0600)
	}
	sibling := filepath.Join(w.root, "shared-toolchain")
	os.Mkdir(sibling, 0700)
	if err := w.PurgeDemo(t.Context(), "foreign", j.Host, []string{j.ID}); err == nil || calls != 0 {
		t.Fatal("foreign marker accepted")
	}
	if err := w.PurgeDemo(t.Context(), j.DemoID, j.Host, []string{j.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("build scratch remains")
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatal("shared toolchain removed")
	}
	// Purge never drops the replay marker while its grant can still execute.
	wire, _ := SignJob(key, j)
	if _, err := w.Build(t.Context(), wire, bytes.NewReader(src)); err == nil {
		t.Fatal("purged job replayed")
	}
}

func TestDemoPurgeRecoveryPoisonedWorker(t *testing.T) {
	w, _, _, _ := workerFixture(t)
	w.poisoned = true
	calls := 0
	w.retryCleanup = func(context.Context) error { calls++; return nil }
	if err := w.recoverPurge(t.Context()); err != nil || calls != 1 || !w.available() {
		t.Fatalf("cleanup retry: calls=%d err=%v available=%v", calls, err, w.available())
	}
}

func TestDemoPurgeRecoveryInitializationRetries(t *testing.T) {
	w, _, _, _ := workerFixture(t)
	w.ready = false
	calls := 0
	stage := func(context.Context) error {
		calls++
		if calls == 1 {
			return ErrBuild
		}
		return nil
	}
	if err := w.initialize(t.Context(), stage); err == nil {
		t.Fatal("failed recovery accepted")
	}
	if err := w.initialize(t.Context(), stage); err != nil || calls != 2 || !w.available() {
		t.Fatalf("retry=%v calls=%d ready=%v", err, calls, w.available())
	}
}

func TestDemoPurgeBindsHost(t *testing.T) {
	w, j, _, _ := workerFixture(t)
	if err := w.reserve(j); err != nil {
		t.Fatal(err)
	}
	cleaner, ok := any(w).(interface {
		PurgeDemo(context.Context, string, string, []string) error
	})
	if !ok {
		t.Fatal("purge does not accept a host binding")
	}
	dir := filepath.Join(w.root, j.ID, "1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	w.purgeUnit = func(context.Context, string) error { calls++; return nil }
	if err := cleaner.PurgeDemo(t.Context(), j.DemoID, "other.example.com", []string{j.ID}); err == nil || calls != 0 {
		t.Fatal("foreign host purged build scratch")
	}
	if err := cleaner.PurgeDemo(t.Context(), j.DemoID, j.Host, []string{j.ID}); err != nil || calls != 1 {
		t.Fatalf("matching host: calls=%d err=%v", calls, err)
	}
}
