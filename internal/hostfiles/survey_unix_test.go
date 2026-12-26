//go:build unix

package hostfiles

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/sys/unix"
)

func surveyDir(t *testing.T, dir string) Survey {
	t.Helper()
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	s, err := SurveyAt(context.Background(), f, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// losses is s as "reason:count" words.
func losses(s Survey) string {
	var out []string
	for _, l := range s.Losses {
		out = append(out, fmt.Sprintf("%s:%d", l.Reason, l.Count))
	}
	return strings.Join(out, " ")
}

func put(t *testing.T, path string, size int64) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// putDeep makes a file whose path beneath dir is n bytes long, one
// directory at a time by descriptor (no single call takes a path that long).
func putDeep(t *testing.T, dir string, n int) {
	t.Helper()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	must(t, err)
	name := strings.Repeat("d", 200)
	for n > 250 {
		must(t, unix.Mkdirat(fd, name, 0o755))
		next, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		must(t, err)
		unix.Close(fd)
		fd, n = next, n-201
	}
	f, err := unix.Openat(fd, strings.Repeat("f", n), unix.O_CREAT|unix.O_WRONLY, 0o644)
	must(t, err)
	unix.Close(f)
	unix.Close(fd)
}

func TestSurveyReasons(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, dir string)
		want  string
		files int64
		bytes int64
		root  bool // means nothing to root, who can read everything
	}{
		{"empty root", func(t *testing.T, dir string) {}, "", 0, 0, false},
		{"files", func(t *testing.T, dir string) { put(t, dir+"/a", 3); put(t, dir+"/b/c", 4) }, "", 2, 7, false},
		{"at the cap", func(t *testing.T, dir string) { put(t, dir+"/a", MaxFileBytes) }, "", 1, MaxFileBytes, false},
		{"over the cap", func(t *testing.T, dir string) { put(t, dir+"/a", MaxFileBytes+1) }, "too-large:1", 0, 0, false},
		{"links", func(t *testing.T, dir string) {
			put(t, dir+"/a", 1)
			put(t, dir+"/b/c", 1)
			must(t, os.Symlink("a", dir+"/to-file"))
			must(t, os.Symlink("b", dir+"/to-dir"))
			must(t, os.Symlink("nowhere", dir+"/to-nothing"))
		}, "link:3", 2, 2, false},
		{"one file, two names", func(t *testing.T, dir string) {
			put(t, dir+"/a", 1)
			must(t, os.Link(dir+"/a", dir+"/b"))
		}, "link:2", 0, 0, false},
		{"special", func(t *testing.T, dir string) {
			must(t, unix.Mkfifo(dir+"/fifo", 0o644))
			fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
			must(t, err)
			defer unix.Close(fd)
			t.Chdir(dir)
			must(t, unix.Bind(fd, &unix.SockaddrUnix{Name: "sock"}))
		}, "special:2", 0, 0, false},
		{"unreadable", func(t *testing.T, dir string) {
			put(t, dir+"/a", 1)
			must(t, os.Chmod(dir+"/a", 0))
			must(t, os.Mkdir(dir+"/d", 0))
		}, "unreadable:2", 0, 0, true},
		{"empty folders", func(t *testing.T, dir string) {
			must(t, os.MkdirAll(dir+"/a/b", 0o755))
			must(t, os.Mkdir(dir+"/c", 0o755))
		}, "empty-folder:2", 0, 0, false},
		{"folder of one link", func(t *testing.T, dir string) {
			must(t, os.Mkdir(dir+"/a", 0o755))
			must(t, os.Symlink("x", dir+"/a/l"))
		}, "link:1", 0, 0, false},
		{"name", func(t *testing.T, dir string) { put(t, dir+"/a\xff", 1) }, "name:1", 0, 0, false},
		{"longest path", func(t *testing.T, dir string) { putDeep(t, dir, MaxPathBytes) }, "", 1, 0, false},
		{"path too long", func(t *testing.T, dir string) { putDeep(t, dir, MaxPathBytes+1) }, "path-length:1", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.root && os.Getuid() == 0 {
				t.Skip("root reads a mode 0 file")
			}
			dir := t.TempDir()
			tc.build(t, dir)
			s := surveyDir(t, dir)
			if losses(s) != tc.want || s.Files != tc.files || s.Bytes != tc.bytes {
				t.Errorf("survey = %q, %d files, %d bytes; want %q, %d, %d", losses(s), s.Files, s.Bytes, tc.want, tc.files, tc.bytes)
			}
		})
	}
}

func TestSurveyExamples(t *testing.T) {
	dir := t.TempDir()
	for i := range 5 {
		must(t, os.Symlink("x", fmt.Sprintf("%s/l%d", dir, i)))
	}
	put(t, dir+"/a\x1b[2J\xff", 1)
	must(t, os.Mkdir(dir+"/"+strings.Repeat("é", 120), 0o755))
	s := surveyDir(t, dir)
	if losses(s) != "empty-folder:1 link:5 name:1" {
		t.Fatalf("losses = %q", losses(s))
	}
	if got := strings.Join(s.Losses[1].Examples, " "); got != `"l0" "l1" "l2"` {
		t.Errorf("link examples = %s", got)
	}
	if got := s.Losses[2].Examples[0]; got != `"a\x1b[2J\xff"` {
		t.Errorf("name example = %s", got)
	}
	if got := s.Losses[0].Examples[0]; len(got) > 200 || !strings.HasSuffix(got, "...") {
		t.Errorf("long example = %d bytes, %s", len(got), got)
	}
}

func TestSurveySkips(t *testing.T) {
	dir := t.TempDir()
	put(t, dir+"/keep", 2)
	put(t, dir+"/instance.key", 5)
	put(t, dir+"/tree/under", 5)
	f, err := os.Open(dir)
	must(t, err)
	defer f.Close()
	s, err := SurveyAt(context.Background(), f, func(rel string, isDir bool) bool { return rel == "instance.key" || rel == "tree" })
	must(t, err)
	if s.Files != 1 || s.Bytes != 2 || len(s.Losses) != 0 {
		t.Errorf("survey = %+v, want the one file it was not told to skip", s)
	}
}

func TestSurveyReadsNoContents(t *testing.T) {
	dir := t.TempDir()
	put(t, dir+"/a", 1)
	put(t, dir+"/b", 1)
	defer func(r func(io.Reader) ([]byte, error), b func()) { readAll, betweenLookAndOpen = r, b }(readAll, betweenLookAndOpen)
	readAll = func(io.Reader) ([]byte, error) { t.Error("a survey read a file"); return nil, errors.New("no") }
	betweenLookAndOpen = func() { os.Remove(dir + "/b") }
	if s := surveyDir(t, dir); s.Files != 1 || len(s.Losses) != 0 {
		t.Errorf("survey = %+v, want one file and no losses (b went mid-look)", s)
	}
}

func TestSurveyStopsWhenCancelled(t *testing.T) {
	f, err := os.Open(t.TempDir())
	must(t, err)
	defer f.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SurveyAt(ctx, f, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want canceled", err)
	}
}

// TestEachNameEndsLate: a listing that only finished after the deadline is
// not a finished one.
func TestEachNameEndsLate(t *testing.T) {
	f, err := os.Open(t.TempDir())
	must(t, err)
	defer f.Close()
	if err := EachName(&oneLook{Context: context.Background()}, f, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}

// oneLook is a context whose deadline passes once it has been looked at.
type oneLook struct {
	context.Context
	looked bool
}

func (c *oneLook) Err() error {
	if c.looked {
		return context.DeadlineExceeded
	}
	c.looked = true
	return nil
}

// treeOf is every entry beneath dir: a file as its permissions, contents and
// number of names,
// anything else as its type.
func treeOf(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	must(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if err != nil {
			out[rel] = "unreadable"
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			out[rel] = info.Mode().Type().String()
			return nil
		}
		body, err := os.ReadFile(p)
		names := info.Sys().(*syscall.Stat_t).Nlink
		out[rel] = fmt.Sprintf("%o %x %v %d", info.Mode().Perm(), body, err, names)
		return nil
	}))
	return out
}

// TestSurveyAgreesWithRestore is the survey's whole claim: it reports no
// loss exactly when publishing a tree and restoring it elsewhere gives the
// same tree.
func TestSurveyAgreesWithRestore(t *testing.T) {
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	names := []string{"a", "b c", ".hidden", "ü", "new\nline", `back\slash`, "-dash", "con", "a.tmp", "x~"}
	var clean, lossy atomic.Int64
	// Each tree has its own random stream, so the seed replays any one of
	// them. They run side by side: a restore spends its time in fsync.
	tree := func(t *testing.T, n int) {
		r := rand.New(rand.NewPCG(seed, uint64(n)))
		base := t.TempDir()
		src, dst := base+"/src", base+"/dst"
		must(t, os.Mkdir(src, 0o755))
		must(t, os.Mkdir(dst, 0o755))
		var fill func(dir string, depth int)
		fill = func(dir string, depth int) {
			for range 1 + r.IntN(4) {
				p := dir + "/" + names[r.IntN(len(names))]
				if _, err := os.Lstat(p); err == nil {
					continue
				}
				switch k := r.IntN(60); {
				case k == 0:
					must(t, os.Symlink("a", p))
				case k == 1:
					must(t, unix.Mkfifo(p, 0o644))
				case k == 2:
					must(t, os.Mkdir(p, 0o755))
				case k == 3:
					put(t, p+"\xfe", 2)
				case k == 4 && n%10 == 0:
					put(t, p, MaxFileBytes+1)
				case k == 5 && os.Getuid() != 0:
					put(t, p, 1)
					must(t, os.Chmod(p, 0))
				case k == 6:
					put(t, p, 1)
					must(t, os.Link(p, p+".2"))
				case k < 25 && depth < 4:
					must(t, os.Mkdir(p, 0o755))
					fill(p, depth+1)
				default:
					must(t, os.WriteFile(p, []byte{byte(r.IntN(256))}, 0o600))
					must(t, os.Chmod(p, []os.FileMode{0o600, 0o644, 0o755, 0o444}[r.IntN(4)]))
				}
			}
		}
		fill(src, 0)

		s := surveyDir(t, src)
		st := release.NewDirStore(base + "/store")
		p, err := Open(t.Context(), st, "files/0/")
		must(t, err)
		same := false
		if _, err := SyncDir(t.Context(), p, src, nil); err == nil {
			if _, err := p.Commit(t.Context()); err == nil {
				if _, _, err := Restore(t.Context(), st, "files/0/", dst, nil); err == nil {
					same = maps.Equal(treeOf(t, src), treeOf(t, dst))
				}
			}
		}
		if same != (len(s.Losses) == 0) {
			t.Fatalf("tree %d: survey says %q, restored the same: %v\nfrom %q\nto   %q", n, losses(s), same, treeOf(t, src), treeOf(t, dst))
		}
		if same {
			clean.Add(1)
		} else {
			lossy.Add(1)
		}
	}
	const shards, each = 15, 20
	t.Run("trees", func(t *testing.T) {
		for shard := range shards {
			t.Run(strconv.Itoa(shard), func(t *testing.T) {
				t.Parallel()
				for i := range each {
					tree(t, shard*each+i)
				}
			})
		}
	})
	if c, l := clean.Load(), lossy.Load(); c < 30 || l < 30 {
		t.Errorf("%d clean trees and %d lossy ones: the mix proves too little", c, l)
	}
}
