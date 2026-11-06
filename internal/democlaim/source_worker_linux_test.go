//go:build linux

package democlaim

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOpenWorkerSource(t *testing.T) {
	t.Run("dbAndWAL", func(t *testing.T) {
		dir := walFixture(t)
		s, err := OpenWorkerSource(dir, "source.db")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for _, entry := range []struct {
			file *os.File
			size int64
			name string
		}{{s.DB, s.DBBytes, "source.db"}, {s.WAL, s.WALBytes, "source.db-wal"}} {
			if entry.file == nil || entry.size <= 0 {
				t.Fatalf("missing %s", entry.name)
			}
			got, err := io.ReadAll(entry.file)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join(dir, entry.name))
			if err != nil || !bytes.Equal(got, want) || int64(len(got)) != entry.size {
				t.Fatal("source bytes differ", entry.name, err)
			}
		}
		if err = s.VerifyUnchanged(); err != nil {
			t.Fatal(err)
		}
		if err = os.Truncate(filepath.Join(dir, "source.db-wal"), 0); err != nil {
			t.Fatal(err)
		}
		if err = s.VerifyUnchanged(); err == nil {
			t.Fatal("changed WAL accepted")
		}
	})
	for _, suffix := range []string{"", "-wal"} {
		for _, fault := range []string{"symlink", "hardlink", "fifo", "directory", "oversize"} {
			t.Run("source.db"+suffix+"/"+fault, func(t *testing.T) {
				dir := t.TempDir()
				must := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				base := filepath.Join(dir, "source.db")
				must(os.WriteFile(base, []byte("db"), 0600))
				path := base + suffix
				if suffix == "" {
					must(os.Remove(path))
				}
				switch fault {
				case "symlink":
					must(os.WriteFile(path+".target", []byte("db"), 0600))
					must(os.Symlink(path+".target", path))
				case "hardlink":
					must(os.WriteFile(path+".target", []byte("db"), 0600))
					must(os.Link(path+".target", path))
				case "fifo":
					must(unix.Mkfifo(path, 0600))
				case "directory":
					must(os.Mkdir(path, 0700))
				case "oversize":
					must(os.WriteFile(path, []byte("db"), 0600))
					must(os.Truncate(path, MaxSnapshotBytes+1))
				}
				if s, err := OpenWorkerSource(dir, "source.db"); err == nil {
					s.Close()
					t.Fatal("unsafe source accepted")
				}
			})
		}
	}
	for _, name := range []string{"", ".", "..", "nested/source.db", "../source.db"} {
		t.Run("name/"+name, func(t *testing.T) {
			if s, err := OpenWorkerSource(t.TempDir(), name); err != ErrSnapshot {
				if s != nil {
					s.Close()
				}
				t.Fatal("unsafe name accepted", err)
			}
			if fd, err := openWorkerFile(-1, name); err != ErrSnapshot {
				if fd >= 0 {
					unix.Close(fd)
				}
				t.Fatal("worker file seam did not reject name", err)
			}
		})
	}
	t.Run("directorySymlink", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(walFixture(t), link); err != nil {
			t.Fatal(err)
		}
		if s, err := OpenWorkerSource(link, "source.db"); err == nil {
			s.Close()
			t.Fatal("directory symlink accepted")
		}
	})
	t.Run("absentWAL", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "source.db"), []byte("db"), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := OpenWorkerSource(dir, "source.db")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if s.WAL != nil || s.WALBytes != 0 {
			t.Fatal("absent WAL reported present")
		}
		if err = s.VerifyUnchanged(); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "source.db-wal"), []byte("wal"), 0600); err != nil {
			t.Fatal(err)
		}
		if err = s.VerifyUnchanged(); err == nil {
			t.Fatal("new WAL accepted")
		}
	})
}

func TestWorkerSourceDoesNotUseOpenat2(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "source_linux.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"OpenWorkerSource", "openWorkerFile"} {
		found := false
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			found = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "Openat2" || id.Name == "instancefs" || id.Name == "OpenSource") {
					t.Errorf("%s references %s; the worker sandbox blocks openat2", name, id.Name)
				}
				return true
			})
		}
		if !found {
			t.Fatalf("worker open function %s missing", name)
		}
	}
}
