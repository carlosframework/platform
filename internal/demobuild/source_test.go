package demobuild

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

type archiveEntry struct {
	name, body string
	kind       byte
}

func starter(t *testing.T) []archiveEntry {
	t.Helper()
	mod, err := os.ReadFile("testdata/starter/go.mod")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile("testdata/starter/go.sum")
	if err != nil {
		t.Fatal(err)
	}
	return []archiveEntry{{"go.mod", string(mod), tar.TypeReg}, {"go.sum", string(sum), tar.TypeReg}, {"main.go", "package main\nfunc main() {}\n", tar.TypeReg}}
}
func testLock(t *testing.T) Lock {
	t.Helper()
	f, err := os.Open("toolchain.lock.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l, err := ReadLock(f)
	if err != nil {
		t.Fatal(err)
	}
	return l
}
func tarBytes(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0644, Size: int64(len(e.body)), Typeflag: e.kind, Format: tar.FormatUSTAR}
		if e.kind != tar.TypeReg {
			h.Size = 0
		}
		if e.kind == tar.TypeLink || e.kind == tar.TypeSymlink {
			h.Linkname = "main.go"
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := io.WriteString(w, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func gzipBytes(t *testing.T, b []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
func archive(t *testing.T, entries []archiveEntry) []byte { return gzipBytes(t, tarBytes(t, entries)) }
func validate(t *testing.T, b []byte, want bool) Source {
	t.Helper()
	src, ds, err := ValidateSource(bytes.NewReader(b), testLock(t))
	if (err == nil) != want {
		t.Fatalf("accepted=%v, want %v; err=%v diagnostics=%+v", err == nil, want, err, ds)
	}
	if !want && (len(src.Archive) != 0 || len(src.Files) != 0 || src.SHA256 != "") {
		t.Fatal("rejected source returned partial authority")
	}
	if want {
		sum := sha256.Sum256(b)
		if !bytes.Equal(src.Archive, b) || src.SHA256 != hex.EncodeToString(sum[:]) {
			t.Fatal("original bytes/digest changed")
		}
		if !slices.IsSortedFunc(src.Files, func(a, b SourceFile) int { return strings.Compare(a.Path, b.Path) }) {
			t.Fatal("inventory is not sorted")
		}
		gz, err := gzip.NewReader(bytes.NewReader(src.Archive))
		if err != nil {
			t.Fatal(err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeDir {
				continue
			}
			body, err := io.ReadAll(tr)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(body)
			i := slices.IndexFunc(src.Files, func(f SourceFile) bool { return f.Path == h.Name })
			if i < 0 || src.Files[i].Size != int64(len(body)) || src.Files[i].SHA256 != hex.EncodeToString(digest[:]) {
				t.Fatalf("inventory mismatch for %s", h.Name)
			}
		}
	}
	return src
}
func TestDemoSourceLimits(t *testing.T) {
	if BinaryMaxBytes != 33554432 {
		t.Fatal(BinaryMaxBytes)
	}
	for _, n := range []int{2_000_000, 2_000_001} {
		t.Run(fmt.Sprintf("file-%d", n), func(t *testing.T) {
			validate(t, archive(t, append(starter(t), archiveEntry{"asset", strings.Repeat("x", n), tar.TypeReg})), n == 2_000_000)
		})
	}
	for _, n := range []int{20_000_000, 20_000_001} {
		t.Run(fmt.Sprintf("expanded-%d", n), func(t *testing.T) {
			es := starter(t)
			used := 0
			for _, e := range es {
				used += len(e.body)
			}
			for i := 0; used < n; i++ {
				size := min(2_000_000, n-used)
				es = append(es, archiveEntry{fmt.Sprintf("asset%d", i), strings.Repeat("x", size), tar.TypeReg})
				used += size
			}
			validate(t, archive(t, es), n == 20_000_000)
		})
	}
	for _, n := range []int{256, 257} {
		t.Run(fmt.Sprintf("files-%d", n), func(t *testing.T) {
			es := starter(t)
			for len(es) < n {
				es = append(es, archiveEntry{fmt.Sprintf("f%d", len(es)), "", tar.TypeReg})
			}
			validate(t, archive(t, es), n == 256)
		})
	}
	// Incompressible stored DEFLATE blocks let the payload land on the exact compressed bound.
	for _, n := range []int{demo.SourceMaxBytes, demo.SourceMaxBytes + 1} {
		t.Run(fmt.Sprintf("compressed-%d", n), func(t *testing.T) {
			es := starter(t)
			for i := 0; i < 3; i++ {
				es = append(es, archiveEntry{fmt.Sprintf("data%d", i), strings.Repeat("x", 1_650_000), tar.TypeReg})
			}
			raw := tarBytes(t, es)
			var b bytes.Buffer
			w, err := gzip.NewWriterLevel(&b, gzip.NoCompression)
			if err != nil {
				t.Fatal(err)
			}
			// A legal gzip Extra field pads the input without changing the tar.
			probe := new(bytes.Buffer)
			p, _ := gzip.NewWriterLevel(probe, gzip.NoCompression)
			p.Write(raw)
			p.Close()
			w.Extra = bytes.Repeat([]byte{'p'}, n-probe.Len()-2)
			w.Write(raw)
			w.Close()
			if b.Len() != n {
				t.Fatalf("fixture size %d", b.Len())
			}
			validate(t, b.Bytes(), n == demo.SourceMaxBytes)
		})
	}
}

// TestDemoSourceAcceptsNULTypeflag: old tar writers mark a regular file with
// a NUL typeflag, and the physical record check has to let it through.
func TestDemoSourceAcceptsNULTypeflag(t *testing.T) {
	es := starter(t)
	offset := len(tarBytes(t, es)) - 1024
	b := tarBytes(t, append(es, archiveEntry{"extra.go", "package main\n", tar.TypeReg}))
	b[offset+156] = 0
	fixHeaderChecksum(b[offset:])
	validate(t, gzipBytes(t, b), true)
}

func TestDemoSourceCannotEscapeLock(t *testing.T) {
	for _, tc := range []struct {
		kind byte
		body string
	}{
		{tar.TypeXHeader, "17 path=main2.go\n"},
		{tar.TypeXGlobalHeader, "16 comment=demo\n"},
		{tar.TypeGNULongName, "main2.go\x00"},
		{tar.TypeGNULongLink, "main2.go\x00"},
	} {
		t.Run(fmt.Sprintf("extension-%c", tc.kind), func(t *testing.T) {
			es := starter(t)
			offset := len(tarBytes(t, es)) - 1024
			es = append(es, archiveEntry{"extension", tc.body, tar.TypeReg}, archiveEntry{"extra.go", "package main\n", tar.TypeReg})
			b := tarBytes(t, es)
			if tc.kind == tar.TypeGNULongName || tc.kind == tar.TypeGNULongLink {
				copy(b[offset+257:offset+265], "ustar  \x00")
				fixHeaderChecksum(b[offset:])
			}
			validate(t, gzipBytes(t, b), true)
			b[offset+156] = tc.kind
			fixHeaderChecksum(b[offset:])
			validate(t, gzipBytes(t, b), false)
		})
	}
	t.Run("duplicate-directory", func(t *testing.T) {
		validate(t, archive(t, append(starter(t), archiveEntry{"assets/", "", tar.TypeDir}, archiveEntry{"assets", "", tar.TypeDir})), false)
	})
	for _, name := range []string{"wrong-go-version", "wrong-module", "missing-requirement", "extra-requirement", "duplicate-requirement", "missing-sum", "extra-sum", "duplicate-sum"} {
		t.Run(name, func(t *testing.T) {
			es := starter(t)
			switch name {
			case "wrong-go-version":
				es[0].body = strings.Replace(es[0].body, "go 1.26.10", "go 1.26.0", 1)
			case "wrong-module":
				es[0].body = strings.Replace(es[0].body, "demo.local/app", "example.com/shop", 1)
			case "missing-requirement":
				es[0].body = strings.Replace(es[0].body, "\tamadan.net/rastrillo/rastrillo v0.30.2\n", "", 1)
			case "extra-requirement":
				es[0].body += "require example.com/shop v1.0.0\n"
			case "duplicate-requirement":
				es[0].body += "require amadan.net/rastrillo/rastrillo v0.30.2\n"
			case "missing-sum":
				_, es[1].body, _ = strings.Cut(es[1].body, "\n")
			case "extra-sum":
				es[1].body += "example.com/shop v1.0.0 h1:bad\n"
			case "duplicate-sum":
				line, _, _ := strings.Cut(es[1].body, "\n")
				es[1].body += line + "\n"
			}
			validate(t, archive(t, es), false)
		})
	}
	for _, name := range []string{"../escape", "/absolute", "a/../b", "./main.go", "a//b", "a\\b", "C:/host", "a/./b"} {
		t.Run(name, func(t *testing.T) {
			validate(t, archive(t, append(starter(t), archiveEntry{name, "", tar.TypeReg})), false)
		})
	}
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo} {
		t.Run(fmt.Sprintf("type-%c", kind), func(t *testing.T) { validate(t, archive(t, append(starter(t), archiveEntry{"bad", "", kind})), false) })
	}
	for _, name := range []string{"default.pgo", "custom.pgo", "assets/custom.pgo"} {
		t.Run(name, func(t *testing.T) {
			es := append(starter(t), archiveEntry{name + ".txt", "profile", tar.TypeReg})
			validate(t, archive(t, es), true)
			es[len(es)-1].name = name
			validate(t, archive(t, es), false)
		})
	}
	for _, tc := range []struct{ name, body string }{
		{"modules.txt", "# amadan.net/rastrillo/rastrillo v0.30.2\n## explicit; go 1.26.10\namadan.net/rastrillo/rastrillo\n"},
		{"x/x.go", "package x\n"},
	} {
		t.Run("vendor/"+tc.name, func(t *testing.T) {
			es := append(starter(t), archiveEntry{tc.name, tc.body, tar.TypeReg})
			validate(t, archive(t, es), true)
			es[len(es)-1].name = "vendor/" + tc.name
			validate(t, archive(t, es), false)
		})
	}
	for _, name := range []string{"go.work", "go.work.sum", "nested/go.mod", "nested/go.sum", "x.syso", "x.s", "x.S", "x.c", "x.h", "x.o", "x.a"} {
		t.Run(name, func(t *testing.T) {
			validate(t, archive(t, append(starter(t), archiveEntry{name, "", tar.TypeReg})), false)
		})
	}
	for _, extra := range []string{"replace amadan.net/rastrillo/rastrillo => ./fork\n", "exclude amadan.net/rastrillo/rastrillo v0.30.2\n", "toolchain go1.26.10\n", "tool example.com/tool\n", "godebug panicnil=1\n"} {
		t.Run(strings.Fields(extra)[0], func(t *testing.T) { es := starter(t); es[0].body += extra; validate(t, archive(t, es), false) })
	}
	for name, code := range map[string]string{
		"generate": "package main\n//go:generate touch bad\n", "linkname": "package main\nimport _ \"unsafe\"\n//go:linkname x runtime.x\nvar x int\n",
		"import-C": "package main\nimport \"C\"\n", "embed-parent": "package main\nimport _ \"embed\"\n//go:embed ../secret\nvar x string\n",
		"embed-absolute": "package main\nimport _ \"embed\"\n//go:embed /etc/passwd\nvar x string\n", "embed-missing": "package main\nimport _ \"embed\"\n//go:embed absent\nvar x string\n",
		"line-directive": "package main\n//line /host/secret:1\nfunc main(){}\n",
	} {
		t.Run(name, func(t *testing.T) { es := starter(t); es[2].body = code; validate(t, archive(t, es), false) })
	}
	t.Run("duplicate", func(t *testing.T) {
		validate(t, archive(t, append(starter(t), archiveEntry{"main.go", "package main", tar.TypeReg})), false)
	})
	t.Run("directory-file-conflict", func(t *testing.T) {
		validate(t, archive(t, append(starter(t), archiveEntry{"assets", "", tar.TypeReg}, archiveEntry{"assets/x", "", tar.TypeReg})), false)
	})
	t.Run("wrong-version", func(t *testing.T) {
		es := starter(t)
		es[0].body = strings.ReplaceAll(es[0].body, "v0.30.2", "v0.30.1")
		validate(t, archive(t, es), false)
	})
	t.Run("wrong-sum", func(t *testing.T) {
		es := starter(t)
		es[1].body = strings.Replace(es[1].body, "h1:", "h1:bad", 1)
		validate(t, archive(t, es), false)
	})
	t.Run("gzip-member", func(t *testing.T) { b := archive(t, starter(t)); validate(t, append(b, b...), false) })
	t.Run("gzip-trailing", func(t *testing.T) { validate(t, append(archive(t, starter(t)), 0), false) })
	t.Run("tar-trailing", func(t *testing.T) {
		validate(t, gzipBytes(t, append(tarBytes(t, starter(t)), []byte("hidden")...)), false)
	})
	t.Run("tar-truncated", func(t *testing.T) { b := tarBytes(t, starter(t)); validate(t, gzipBytes(t, b[:len(b)-1024]), false) })
	t.Run("gzip-checksum", func(t *testing.T) { b := archive(t, starter(t)); b[len(b)-8] ^= 1; validate(t, b, false) })
	t.Run("sparse", func(t *testing.T) {
		es := starter(t)
		offset := len(tarBytes(t, es)) - 1024
		b := tarBytes(t, append(es, archiveEntry{"asset", "", tar.TypeReg}))
		copy(b[offset+257:offset+265], "ustar  \x00")
		fixHeaderChecksum(b[offset:])
		validate(t, gzipBytes(t, b), true)
		b[offset+156] = tar.TypeGNUSparse
		fixHeaderChecksum(b[offset:])
		validate(t, gzipBytes(t, b), false)
	})
	t.Run("nul", func(t *testing.T) {
		es := starter(t)
		offset := len(tarBytes(t, es)) - 1024
		b := tarBytes(t, append(es, archiveEntry{"a", "", tar.TypeReg}))
		validate(t, gzipBytes(t, b), true)
		copy(b[offset:offset+100], "a\x00b")
		fixHeaderChecksum(b[offset:])
		validate(t, gzipBytes(t, b), false)
	})
}
func fixHeaderChecksum(b []byte) {
	for i := 148; i < 156; i++ {
		b[i] = ' '
	}
	sum := 0
	for _, c := range b[:512] {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
}
func TestDemoImports(t *testing.T) {
	for name, code := range map[string]string{
		"transitive": "package main\nimport _ \"modernc.org/sqlite\"\n", "submodule": "package main\nimport _ \"amadan.net/rastrillo/rastrillo/money\"\n", "prefix-lookalike": "package main\nimport _ \"amadan.net/rastrillo/rastrillo-evil\"\n", "fake-stdlib": "package main\nimport _ \"madeup/pkg\"\n", "test": "package main\nimport _ \"example.com/bad\"\n", "excluded": "//go:build never\n\npackage main\nimport _ \"example.com/bad\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			es := starter(t)
			file := "hidden.go"
			if name == "test" {
				file = "hidden_test.go"
			}
			es = append(es, archiveEntry{file, code, tar.TypeReg})
			validate(t, archive(t, es), false)
		})
	}
	t.Run("stdlib-framework-local-embed", func(t *testing.T) {
		es := starter(t)
		es[2].body = "package main\nimport (_ \"fmt\"; _ \"amadan.net/rastrillo/rastrillo\"; _ \"demo.local/app/shop\"; _ \"embed\")\n//go:embed assets/*.css\nvar css string\nfunc main() {}\n"
		es = append(es, archiveEntry{"assets/", "", tar.TypeDir}, archiveEntry{"shop/shop.go", "package shop\n", tar.TypeReg}, archiveEntry{"assets/fiesta.css", "body {}", tar.TypeReg})
		src := validate(t, archive(t, es), true)
		if len(src.Files) != 5 {
			t.Fatal(src.Files)
		}
	})
}

func TestClaimedSourceArchive(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []archiveEntry
		ok      bool
	}{
		{"no-current-lock", []archiveEntry{{"go.mod", "module old.example/app\ngo 1.22\n", tar.TypeReg}, {".env", "TOKEN=exact-source-secret", tar.TypeReg}}, true},
		{"traversal", []archiveEntry{{"../escape", "bad", tar.TypeReg}}, false},
		{"absolute", []archiveEntry{{"/escape", "bad", tar.TypeReg}}, false},
		{"windows", []archiveEntry{{"C:/escape", "bad", tar.TypeReg}}, false},
		{"link", []archiveEntry{{"link", "", tar.TypeSymlink}}, false},
		{"hardlink", []archiveEntry{{"link", "", tar.TypeLink}}, false},
		{"fifo", []archiveEntry{{"fifo", "", tar.TypeFifo}}, false},
		{"duplicate", []archiveEntry{{"file", "a", tar.TypeReg}, {"file", "b", tar.TypeReg}}, false},
		{"parent-file", []archiveEntry{{"file", "a", tar.TypeReg}, {"file/child", "b", tar.TypeReg}}, false},
		{"file-cap", []archiveEntry{{"big", strings.Repeat("x", FileMaxBytes+1), tar.TypeReg}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := gzipBytes(t, tarBytes(t, tc.entries))
			src, err := ValidateArchive(bytes.NewReader(b))
			if (err == nil) != tc.ok {
				t.Fatal(err)
			}
			if tc.ok && !bytes.Equal(src.Archive, b) {
				t.Fatal("archive changed")
			}
		})
	}
	b := gzipBytes(t, tarBytes(t, []archiveEntry{{"a", "b", tar.TypeReg}}))
	for _, bad := range [][]byte{append(append([]byte{}, b...), b...), append(append([]byte{}, b...), 1), b[:len(b)-1]} {
		if _, err := ValidateArchive(bytes.NewReader(bad)); err == nil {
			t.Fatal("gzip framing accepted")
		}
	}
}

func TestClaimedSourcePublishedStructure(t *testing.T) {
	for _, header := range []gzip.Header{{}, {Extra: []byte("legal extra")}, {Name: "source.tar", Comment: "source", ModTime: time.Unix(123, 0), OS: 3}, {Extra: []byte("extra"), Name: "source.tar", Comment: "source"}} {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		gz.Header = header
		if _, err := gz.Write(tarBytes(t, starter(t))); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		published, _, err := ValidateSource(bytes.NewReader(b.Bytes()), testLock(t))
		if err != nil {
			t.Fatal("publish", err)
		}
		claimed, err := ValidateArchive(bytes.NewReader(published.Archive))
		if err != nil || claimed.SHA256 != published.SHA256 || !bytes.Equal(claimed.Archive, published.Archive) {
			t.Errorf("published gzip header %+v rejected or changed: %v", header, err)
		}
	}
}

func TestClaimedSourceIgnoresPublishFilePolicy(t *testing.T) {
	for _, name := range []string{"vendor/old.go", ".git/config", "go.work", "nested/go.mod", "native.c"} {
		t.Run(name, func(t *testing.T) {
			b := gzipBytes(t, tarBytes(t, append(starter(t), archiveEntry{name, "historical source", tar.TypeReg})))
			if _, _, err := ValidateSource(bytes.NewReader(b), testLock(t)); err == nil {
				t.Fatal("publish policy not exercised")
			}
			got, err := ValidateArchive(bytes.NewReader(b))
			if err != nil || !bytes.Equal(got.Archive, b) {
				t.Fatal("historical snapshot rejected by publish policy", err)
			}
		})
	}
}
