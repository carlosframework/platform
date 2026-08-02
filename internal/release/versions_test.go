package release

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStagePointLiveRoundTrip(t *testing.T) {
	opt := t.TempDir()
	if err := StageArtifact(opt, "bab", "v1abc", "myapp", []byte("the binary")); err != nil {
		t.Fatalf("StageArtifact: %v", err)
	}
	p := VersionPath(opt, "bab", "v1abc", "myapp")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatalf("staged file: %v", err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("staged mode = %v, want 0755 (+x survives umask)", st.Mode().Perm())
	}
	// An unmanaged host reads as "" with no error.
	if v, err := LiveVersion(opt, "h.example.com"); err != nil || v != "" {
		t.Fatalf("LiveVersion before pointing = %q, %v", v, err)
	}
	if err := PointLive(opt, "h.example.com", "bab", "v1abc", "myapp"); err != nil {
		t.Fatalf("PointLive: %v", err)
	}
	v, err := LiveVersion(opt, "h.example.com")
	if err != nil || v != "v1abc" {
		t.Fatalf("LiveVersion = %q, %v; want v1abc", v, err)
	}
	// Repointing at an unstaged version is refused (no dangling links).
	if err := PointLive(opt, "h.example.com", "bab", "vGhost", "myapp"); err == nil {
		t.Fatalf("PointLive accepted an unstaged version")
	}
	// The refusal left the link untouched.
	if v, _ := LiveVersion(opt, "h.example.com"); v != "v1abc" {
		t.Fatalf("live link moved to %q after refused repoint", v)
	}
	// A second staged version swaps atomically.
	if err := StageArtifact(opt, "bab", "v2def", "myapp", []byte("newer binary")); err != nil {
		t.Fatalf("StageArtifact v2: %v", err)
	}
	if err := PointLive(opt, "h.example.com", "bab", "v2def", "myapp"); err != nil {
		t.Fatalf("PointLive v2: %v", err)
	}
	if v, _ := LiveVersion(opt, "h.example.com"); v != "v2def" {
		t.Fatalf("LiveVersion = %q, want v2def", v)
	}
}

func TestValidVersion(t *testing.T) {
	for v, want := range map[string]bool{
		"abc1234": true, "1.2.3": true, "a_b-c.d": true,
		"": false, ".": false, "..": false, "a/b": false, "a b": false,
	} {
		if got := ValidVersion(v); got != want {
			t.Errorf("ValidVersion(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestOptDirEnvOverride(t *testing.T) {
	t.Setenv("CARLOS_OPT_DIR", "/x/y")
	if d := OptDir(); d != "/x/y" {
		t.Fatalf("OptDir = %q, want /x/y", d)
	}
	t.Setenv("CARLOS_OPT_DIR", "")
	if d := OptDir(); d != "/opt/carlos" {
		t.Fatalf("OptDir = %q, want /opt/carlos", d)
	}
}

func TestProbeAndWaitHealthyVersion(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix sockets unavailable in this sandbox: %v", err)
		}
		t.Fatalf("listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"build":"v1abc"}`))
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	build, ok := ProbeVersion(sock)
	if !ok || build != "v1abc" {
		t.Fatalf("ProbeVersion = %q, %v; want v1abc, true", build, ok)
	}
	if err := WaitHealthyVersion(sock, "v1abc", 3*time.Second); err != nil {
		t.Fatalf("WaitHealthyVersion: %v", err)
	}
	// A wrong expected build times out with the mismatch surfaced.
	if err := WaitHealthyVersion(sock, "vOther", 400*time.Millisecond); err == nil {
		t.Fatalf("WaitHealthyVersion accepted the wrong build")
	}
	// A dead socket probes false.
	if _, ok := ProbeVersion(filepath.Join(t.TempDir(), "dead.sock")); ok {
		t.Fatalf("ProbeVersion answered on a dead socket")
	}
}
