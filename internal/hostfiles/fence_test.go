package hostfiles

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The files fence (spec 2026-11-12 region HA storage generations, §7): a
// successor stamps the manifest with its lock generation before it serves,
// so a predecessor's late compare-and-swap, made against the manifest it
// last saw, fails its condition.
func TestFenceManifestStampsAndBlocksALateWrite(t *testing.T) {
	ctx := context.Background()

	t.Run("manifest present", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		p := open(t, s)
		stage(t, p, "a.txt", "one")
		if _, err := p.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		pre := p.Baseline()
		fenced, err := FenceManifest(ctx, s, pfx, pre, 42)
		if err != nil {
			t.Fatal(err)
		}
		if !fenced.Found || fenced.ETag == "" || fenced.ETag == pre.ETag {
			t.Fatalf("fenced baseline %+v", fenced)
		}
		raw, etag, err := s.Get(ctx, ManifestKey(pfx))
		if err != nil || etag != fenced.ETag || string(raw) != string(fenced.Body) {
			t.Fatalf("stored manifest %q %q %v, fenced %q", raw, etag, err, fenced.ETag)
		}
		var was, now Manifest
		if err := json.Unmarshal(pre.Body, &was); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &now); err != nil {
			t.Fatal(err)
		}
		if now.LockGeneration != 42 || now.Seq != was.Seq || now.Entries["a.txt"] != was.Entries["a.txt"] || len(now.Entries) != len(was.Entries) {
			t.Fatalf("fenced manifest %+v, was %+v", now, was)
		}
		// The predecessor's late commit, against the pre-fence ETag, fails.
		if _, err := s.Put(ctx, ManifestKey(pfx), pre.Body, pre.ETag); !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("late CAS: %v, want ErrCASConflict", err)
		}
		stage(t, p, "b.txt", "late")
		if _, err := p.Commit(ctx); !errors.Is(err, ErrSuperseded) {
			t.Fatalf("late publisher commit: %v, want ErrSuperseded", err)
		}
		// The successor's publisher continues from the fence's own write.
		next, err := OpenBaseline(s, pfx, fenced)
		if err != nil {
			t.Fatal(err)
		}
		stage(t, next, "c.txt", "successor")
		if _, err := next.Commit(ctx); err != nil {
			t.Fatalf("first commit after the fence: %v", err)
		}
		m, _, err := Load(ctx, s, pfx)
		if err != nil || m.LockGeneration != 42 || m.Entries["c.txt"].Object == "" || m.Entries["b.txt"].Object != "" {
			t.Fatalf("after the successor's commit: %+v %v", m, err)
		}
		// A stale baseline never fences.
		if _, err := FenceManifest(ctx, s, pfx, pre, 43); !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("fence on a moved manifest: %v, want ErrCASConflict", err)
		}
	})

	t.Run("no manifest", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		fenced, err := FenceManifest(ctx, s, pfx, Baseline{}, 7)
		if err != nil {
			t.Fatal(err)
		}
		m, found, err := Load(ctx, s, pfx)
		if err != nil || !found || m.LockGeneration != 7 || m.V != ManifestVersion || len(m.Entries) != 0 || len(m.Platform) != 0 || m.Seq != 0 {
			t.Fatalf("created manifest %+v %v %v", m, found, err)
		}
		// A predecessor that saw no manifest makes a create-only write: it
		// conflicts.
		late, err := OpenBaseline(s, pfx, Baseline{})
		if err != nil {
			t.Fatal(err)
		}
		stage(t, late, "a.txt", "late")
		if _, err := late.Commit(ctx); !errors.Is(err, ErrSuperseded) {
			t.Fatalf("late create: %v, want ErrSuperseded", err)
		}
		if _, err := s.Put(ctx, ManifestKey(pfx), []byte(`{"v":2}`), ""); !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("late create-only PUT: %v, want ErrCASConflict", err)
		}
		next, err := OpenBaseline(s, pfx, fenced)
		if err != nil {
			t.Fatal(err)
		}
		stage(t, next, "b.txt", "successor")
		if _, err := next.Commit(ctx); err != nil {
			t.Fatalf("first commit after the fence: %v", err)
		}
		if _, err := FenceManifest(ctx, s, pfx, Baseline{}, 8); !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("a second create fence: %v, want ErrCASConflict", err)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		if _, err := FenceManifest(ctx, s, pfx, Baseline{}, 0); err == nil {
			t.Fatal("lock generation 0 fenced")
		}
		if _, err := FenceManifest(ctx, s, pfx, Baseline{Found: true, Body: []byte(`{"v":2}`)}, 1); err == nil {
			t.Fatal("a baseline without its ETag fenced")
		}
		if _, err := FenceManifest(ctx, s, pfx, Baseline{Found: true, Body: []byte(`{"v":1}`), ETag: `"x"`}, 1); err == nil {
			t.Fatal("a version 1 manifest fenced")
		}
		if _, _, err := s.Get(ctx, ManifestKey(pfx)); err == nil {
			t.Fatal("a refused fence wrote")
		}
	})
}

// BaselineGen and ReadBaseline answer what a publisher would (Gen after
// OpenBaseline; Baseline after Open) without opening one: the kept wake's
// fence compares and reads its manifest with them (keptBaseline).
func TestBaselineGenAndReadBaselineMatchAPublisher(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	none, err := ReadBaseline(ctx, s, pfx)
	if err != nil || none.Found {
		t.Fatalf("no manifest: %+v, %v", none, err)
	}
	if gen, err := BaselineGen(pfx, none); err != nil || gen != open(t, s).Gen() || gen != "0:" {
		t.Fatalf("no manifest gen %q, %v", gen, err)
	}
	p := open(t, s)
	stage(t, p, "a.txt", "one")
	if _, err := p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	read, err := ReadBaseline(ctx, s, pfx)
	if err != nil || !read.Found || read.ETag != p.Baseline().ETag || string(read.Body) != string(p.Baseline().Body) {
		t.Fatalf("read %+v, %v; publisher %+v", read, err, p.Baseline())
	}
	gen, err := BaselineGen(pfx, read)
	if err != nil || gen != p.Gen() {
		t.Fatalf("gen %q, %v; publisher %q", gen, err, p.Gen())
	}
	opened, err := OpenBaseline(s, pfx, read)
	if err != nil || opened.Gen() != gen {
		t.Fatalf("OpenBaseline gen %v, %v", opened, err)
	}
	if _, err := BaselineGen(pfx, Baseline{Found: true, Body: read.Body}); err == nil {
		t.Fatal("a found baseline with no token was accepted")
	}
	if _, err := BaselineGen(pfx, Baseline{Found: true, Body: []byte("{"), ETag: "x"}); err == nil {
		t.Fatal("bytes that do not decode were accepted")
	}
}
