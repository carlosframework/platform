package activator

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
)

// The trio and the wake state publish within about a second; the app's
// files wait for the snapshot interval.
func TestTrioPublishedWithinOneSecond(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.snapshotEvery = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	p := b.pathsFor(rt)
	writeFiles(t, b, rt, map[string]string{"a.txt": "app", "instance.key": "k1"})
	if err := os.WriteFile(p.envFile, []byte("CARLOS_INSTANCE_KEY=k1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	load := func() hostfiles.Manifest {
		m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m := load()
		_, env := m.Platform[hostfiles.EnvItem]
		_, wake := m.Platform[hostfiles.WakeItem]
		if env && wake && m.Entries["instance.key"].Object != "" {
			body, err := hostfiles.ReadPlatform(context.Background(), b.FilesStore, b.filesPrefix(rt.Host), m, hostfiles.EnvItem, nil)
			if err != nil || string(body) != "CARLOS_INSTANCE_KEY=k1\n" {
				t.Fatalf("env item %q, %v", body, err)
			}
			if _, ok := m.Entries["a.txt"]; ok {
				t.Fatal("an app file published on the trio's cadence")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the trio and wake state were not published within the deadline: %+v", m)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// The snapshot cadence publishes the app's files.
	f2, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	f2.platformEvery, f2.snapshotEvery = time.Hour, 200*time.Millisecond
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go f2.Run(ctx2)
	waitFor(t, "the snapshot of a.txt", func() bool { return load().Entries["a.txt"].Object != "" })
}

// A snapshot that was not complete records no digest: the next one runs
// again even though no metadata changed, and publishes the file.
func TestIncompleteSnapshotRunsAgainOverAnUnchangedTree(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	writeFiles(t, b, rt, map[string]string{"a.txt": "app"})
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.platformEvery, f.snapshotEvery = time.Hour, 100*time.Millisecond
	var calls atomic.Int32
	prev := syncFilesAt
	syncFilesAt = func(ctx context.Context, p *hostfiles.Publisher, dir *os.File, skip func(string, bool) bool) (hostfiles.SyncStats, error) {
		if calls.Add(1) == 1 { // a transient read failure: nothing staged, the file reported unreadable
			return hostfiles.SyncStats{Unreadable: []string{"a.txt"}}, nil
		}
		return prev(ctx, p, dir, skip)
	}
	t.Cleanup(func() { syncFilesAt = prev })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)
	waitFor(t, "a.txt published by a later snapshot", func() bool {
		m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
		return err == nil && m.Entries["a.txt"].Object != ""
	})
	if calls.Load() < 2 {
		t.Fatalf("%d syncs", calls.Load())
	}
}

// The platform cadence holds while an app snapshot runs: with a snapshot
// blocked mid-read, a changed env file still publishes within the second,
// and Run waits for the snapshot before it returns.
func TestPlatformPublishesDuringASnapshot(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	writeFiles(t, b, rt, map[string]string{"a.txt": "app"})
	f, err := b.openHostFiles(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	f.platformEvery, f.snapshotEvery = 100*time.Millisecond, 50*time.Millisecond
	blocked, unblock := make(chan struct{}), make(chan struct{})
	var once sync.Once
	prev := syncFilesAt
	syncFilesAt = func(ctx context.Context, p *hostfiles.Publisher, dir *os.File, skip func(string, bool) bool) (hostfiles.SyncStats, error) {
		if skip != nil && !skip("a.txt", false) { // the snapshot's read, not the trio's
			once.Do(func() { close(blocked) })
			<-unblock
		}
		return prev(ctx, p, dir, skip)
	}
	t.Cleanup(func() { syncFilesAt = prev })
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() { defer close(ran); f.Run(ctx) }()
	select {
	case <-blocked:
	case <-time.After(2 * time.Second):
		t.Fatal("no snapshot started")
	}
	if err := os.WriteFile(b.pathsFor(rt).envFile, []byte("CARLOS_INSTANCE_KEY=k2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		m, _, err := hostfiles.Load(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
		if err == nil {
			if _, ok := m.Platform[hostfiles.EnvItem]; ok {
				body, err := hostfiles.ReadPlatform(context.Background(), b.FilesStore, b.filesPrefix(rt.Host), m, hostfiles.EnvItem, nil)
				if err == nil && string(body) == "CARLOS_INSTANCE_KEY=k2\n" {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			close(unblock)
			t.Fatal("the env did not publish while a snapshot ran")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	select {
	case <-ran:
		t.Fatal("Run returned with its snapshot still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(unblock)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return once its snapshot finished")
	}
}

// A kept wake continues from the manifest its release kept beside the
// record only when that is the revision the marker names: a file whose
// bytes are not (the tenant can write it), or none at all, stages
// nothing, and the entry reads the manifest instead.
func TestKeptFilesNeedTheMarkersManifest(t *testing.T) {
	b, rt := haBackend(t, "shop.example.com")
	p := b.pathsFor(rt)
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	publishManifest(t, b, rt, map[string]string{"a.txt": "1"}, "")
	pub, err := hostfiles.Open(context.Background(), b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	base, gen := pub.Baseline(), pub.Gen()
	forged := base
	forged.Body = append([]byte(nil), base.Body...)
	forged.Body[len(forged.Body)-2] = ' '
	for name, kept := range map[string]hostfiles.Baseline{"forged": forged, "none": {}} {
		if err := writeFilesBaseline(p, kept); err != nil {
			t.Fatal(err)
		}
		b.stageKeptFiles(rt, gen)
		if _, ok := b.wakeFiles(rt.Host); ok {
			t.Fatalf("%s: a kept manifest that is not the marker's staged a publisher", name)
		}
	}
	if err := writeFilesBaseline(p, base); err != nil {
		t.Fatal(err)
	}
	b.stageKeptFiles(rt, gen)
	if f, ok := b.wakeFiles(rt.Host); !ok || f.pub.Gen() != gen {
		t.Fatal("the marker's own manifest was not staged")
	}
}
