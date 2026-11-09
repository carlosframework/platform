package execsandbox

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecSandboxProtocol(t *testing.T) {
	if string(protocolPrefix) != "CARLOS-EXEC-SANDBOX-PROTOCOL:" {
		t.Fatal("prefix")
	}
	for _, tc := range []struct {
		name, text string
		want       int
		bad        bool
	}{
		{"absent", "unaware", 0, false}, {"aware", string(ProtocolMarker), 1, false},
		{"future", string(protocolPrefix) + "123\n", 123, false},
		{"empty", string(protocolPrefix) + "\n", 0, true}, {"negative", string(protocolPrefix) + "-1\n", 0, true},
		{"overflow", string(protocolPrefix) + strings.Repeat("9", 40) + "\n", 0, true},
		{"unterminated", string(protocolPrefix) + "1", 0, true},
		{"duplicate", string(ProtocolMarker) + string(ProtocolMarker), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ScanProtocol(strings.NewReader(tc.text), int64(len(tc.text)))
			if got != tc.want || (err != nil) != tc.bad {
				t.Fatalf("got %d, %v", got, err)
			}
		})
	}
	for offset := 65500; offset < 65540; offset++ {
		b := append(bytes.Repeat([]byte{'x'}, offset), ProtocolMarker...)
		if got, err := ScanProtocol(bytes.NewReader(b), int64(len(b))); got != 1 || err != nil {
			t.Fatalf("offset %d: %d %v", offset, got, err)
		}
	}
	if _, err := ScanProtocol(strings.NewReader(""), 96<<20+1); err == nil {
		t.Fatal("oversize")
	}
	if _, err := ScanProtocol(strings.NewReader("x"), 2); err == nil {
		t.Fatal("short reader")
	}
}

func TestExecSandboxProtocolReleaseBuild(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || strings.HasPrefix(d.Name(), ".") && path != root) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		count := bytes.Count(b, protocolPrefix)
		want := 0
		if filepath.Clean(path) == filepath.Join(root, "internal", "execsandbox", "protocol.go") {
			want = 1
		}
		if count != want {
			t.Errorf("%s: prefix count %d want %d", path, count, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if testing.Short() {
		t.Skip("release builds skipped in short mode")
	}
	for _, arch := range []string{"arm64", "amd64"} {
		t.Run(arch, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "carlos")
			cmd := exec.Command("go", "build", "-ldflags", "-s -w", "-o", path, ".")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			st, _ := f.Stat()
			if got, err := ScanProtocol(f, st.Size()); got != 1 || err != nil {
				t.Fatalf("protocol %d: %v", got, err)
			}
		})
	}
}
func TestExecSandboxProtocolPreviousRelease(t *testing.T) {
	path := os.Getenv("CARLOS_EXEC_SANDBOX_PREVIOUS_RELEASE")
	if path == "" {
		t.Skip("previous release not provided")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ScanProtocol(io.NewSectionReader(f, 0, st.Size()), st.Size()); got != 0 || err != nil {
		t.Fatalf("previous: %d %v", got, err)
	}
}
