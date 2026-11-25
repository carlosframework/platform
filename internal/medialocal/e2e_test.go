//go:build linux

package medialocal

import (
	"context"
	"crypto/md5"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
	"github.com/carlosframework/platform/internal/mediajobs"
)

// e2eStore is the object store an end-to-end run converts in: grants on
// it, and the test's own access to seed the source and look at what the
// job left.
type e2eStore struct {
	grants media.Grants
	bucket string
	put    func(t *testing.T, key string, body []byte)
	// list answers the names of the objects under prefix, sorted.
	list func(t *testing.T, prefix string) []string
	del  func(t *testing.T, keys ...string)
}

// The fixtures the fake ffmpeg answers with (internal/mediahandler's
// ok-video): its probe answer and its encode, also the source.
var e2eFixtures = map[string]string{
	"ok-av.json": "../mediahandler/testdata/probe/ok-av.json",
	"video.mp4":  "../mediahandler/testdata/fmp4/video.mp4",
}

// goTool is the go command that built this test.
func goTool(t *testing.T) string {
	t.Helper()
	//lint:ignore SA1019 the go command that built this test (go test also puts it first on PATH, the fallback); go env GOROOT would need a go to ask
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		if gobin, err = exec.LookPath("go"); err != nil {
			t.Fatal("no go toolchain to build carlos-media with")
		}
	}
	return gobin
}

// buildE2E builds carlos-media and the fake ffmpeg into a directory of
// their own, with the fake's fixtures beside it.
func buildE2E(t *testing.T) (carlosMedia, ffmpeg string) {
	t.Helper()
	dir := t.TempDir()
	carlosMedia, ffmpeg = filepath.Join(dir, "carlos-media"), filepath.Join(dir, "ffmpeg")
	for _, b := range [][2]string{
		{carlosMedia, "github.com/carlosframework/platform/cmd/carlos-media"},
		{ffmpeg, "./testdata/fakeffmpeg"},
	} {
		cmd := exec.Command(goTool(t), "build", "-o", b[0], b[1])
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build %s: %v\n%s", b[1], err, out)
		}
	}
	for name, src := range e2eFixtures {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return carlosMedia, ffmpeg
}

// oneStore is the StoreGuard of a deployment with one app and its store.
type oneStore struct {
	mu    sync.Mutex
	facts mediajobs.StoreFacts
}

func (s *oneStore) Lock(string, string) func() {
	s.mu.Lock()
	return s.mu.Unlock
}

func (s *oneStore) Current(context.Context, string, string) (mediajobs.StoreFacts, error) {
	return s.facts, nil
}

var e2eSeq atomic.Int64

// runEndToEnd submits one video-720p job on s through mediajobs with this
// runner as its engine, the codec being the real carlos-media on the fake
// ffmpeg: the job goes to done, its three outputs are in the bucket under
// its execution's prefix, the result object is deleted by the cleanup at
// the grant bound, and the execution's scratch is gone.
func runEndToEnd(t *testing.T, s e2eStore) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	carlosMedia, ffmpeg := buildE2E(t)
	source, err := os.ReadFile(e2eFixtures["video.mp4"])
	if err != nil {
		t.Fatal(err)
	}
	execRand, err := media.NewExecutionID()
	if err != nil {
		t.Fatal(err)
	}
	key := "uploads/" + execRand + "/clip.mp4"
	s.put(t, key, source)
	sum := md5.Sum(source)
	etag := hex.EncodeToString(sum[:])

	r := New(carlosMedia, t.TempDir())
	r.Env = []string{mediahandler.FFmpegEnv + "=" + ffmpeg, mediahandler.FFprobeEnv + "=" + ffmpeg}
	var log syncBuffer
	r.Log = &log
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if t.Failed() {
			t.Logf("the codec's log:\n%s", log.String())
		}
	})

	db, err := sql.Open("sqlite", fmt.Sprintf("file:medialocal-e2e-%d?mode=memory&cache=shared", e2eSeq.Add(1)))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, stmt := range mediajobs.Schema {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	const account, app, incarnation = "acct", "shop", "0123456789abcdef0123456789abcdef"
	stores := &oneStore{facts: mediajobs.StoreFacts{Exists: true, Incarnation: incarnation, Bucket: s.bucket, Region: "us-east-1"}}
	jobs := mediajobs.New(db, mediajobs.Deps{
		Engine: r, Grants: s.grants, Stores: stores, Limits: media.DefaultLimits(), Logf: t.Logf,
	})
	job, created, err := jobs.Submit(ctx, mediajobs.SubmitRequest{
		Account: account, App: app, Incarnation: incarnation, Bucket: s.bucket, Key: key, ETag: etag,
		Preset: media.PresetVideo720p, Class: media.PickClass(media.PresetVideo720p, "", int64(len(source))),
		Bytes: int64(len(source)), Now: time.Now(),
	})
	if err != nil || !created {
		t.Fatalf("Submit: created %v, %v", created, err)
	}
	if err := jobs.Pass(ctx, time.Now()); err != nil {
		t.Fatalf("the dispatching pass: %v", err)
	}
	row, ok, err := jobs.Lookup(ctx, account, app, incarnation, job.ID)
	if err != nil || !ok || row.State != "running" || row.TaskARN == "" {
		t.Fatalf("after dispatch: %+v, %v, %v", row, ok, err)
	}
	prefix := media.OutputPrefix(key, etag, media.PresetVideo720p, row.Execution)
	t.Cleanup(func() {
		var keys []string
		for _, n := range media.OutputNames(media.PresetVideo720p) {
			keys = append(keys, prefix+n)
		}
		s.del(t, append(keys, key)...)
	})
	if err := r.Wait(ctx, row.TaskARN); err != nil {
		t.Fatalf("waiting for the codec: %v", err)
	}
	if err := jobs.Pass(ctx, time.Now()); err != nil {
		t.Fatalf("the tracking pass: %v", err)
	}
	row, ok, err = jobs.Lookup(ctx, account, app, incarnation, job.ID)
	if err != nil || !ok || row.State != "done" || row.ErrorCode != "" || row.Result == nil {
		t.Fatalf("after the codec stopped: %+v, %v, %v", row, ok, err)
	}
	want := slices.Clone(media.OutputNames(media.PresetVideo720p))
	slices.Sort(want)
	if got := s.list(t, prefix); !slices.Equal(got, want) {
		t.Fatalf("under %s: %v, want %v", prefix, got, want)
	}
	// The cleanup waits until every transfer of the execution has expired
	// (spec §11 A8): the first pass at that bound deletes the result.
	if _, err := s.grants.ReadResult(ctx, row.Execution); err != nil {
		t.Fatalf("the result object before the grant bound: %v", err)
	}
	if err := jobs.Pass(ctx, row.DispatchedAt.Add(media.GrantLifetime+media.GrantMintSlack)); err != nil {
		t.Fatalf("the cleaning pass: %v", err)
	}
	if _, err := s.grants.ReadResult(ctx, row.Execution); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("the result object after the cleanup: %v", err)
	}
	if left, err := os.ReadDir(r.ScratchRoot); err != nil || len(left) != 0 {
		t.Fatalf("scratch root holds %v, %v", left, err)
	}
}
