//go:build linux

package instancectl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func writeStaged(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// Root mounts only the host's own app's staged build, reached without a
// symlink, whose bytes are the attempt's (zero-downtime plan 3, Task 9).
func TestValidateStagedExe(t *testing.T) {
	opt := t.TempDir()
	host := "blog.example.com"
	s := &Server{OptDir: opt, HostApp: func(h string) (string, string, error) {
		if h != host {
			return "", "", errors.New("no such route")
		}
		return release.OpsAccount, "blog", nil
	}}
	path := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
	digest := writeStaged(t, path, "build v2")
	if err := s.validateStagedExe(host, StagedExe{Path: path, Version: "v2", Digest: digest}); err != nil {
		t.Fatalf("the host's own staged build was refused: %v", err)
	}
	shop := release.VersionPath(opt, release.OpsAccount, "v2", "shop")
	shopDigest := writeStaged(t, shop, "build v2")
	// v3 of blog reached through a symlinked version directory.
	if err := os.Symlink(filepath.Join(opt, "versions", "v2"), filepath.Join(opt, "versions", "v3")); err != nil {
		t.Fatal(err)
	}
	linked := release.VersionPath(opt, release.OpsAccount, "v3", "blog")
	for name, tc := range map[string]struct {
		host string
		x    StagedExe
	}{
		"another app's build":   {host, StagedExe{Path: shop, Version: "v2", Digest: shopDigest}},
		"another version":       {host, StagedExe{Path: path, Version: "v3", Digest: digest}},
		"a path outside":        {host, StagedExe{Path: "/etc/passwd", Version: "v2", Digest: digest}},
		"bytes that differ":     {host, StagedExe{Path: path, Version: "v2", Digest: strings.Repeat("0", 64)}},
		"a symlinked component": {host, StagedExe{Path: linked, Version: "v3", Digest: digest}},
		"a bad version":         {host, StagedExe{Path: path, Version: "../v2", Digest: digest}},
		"an unknown host":       {"other.example.com", StagedExe{Path: path, Version: "v2", Digest: digest}},
	} {
		if err := s.validateStagedExe(tc.host, tc.x); !errors.Is(err, ErrStagedExe) {
			t.Errorf("%s: %v, want ErrStagedExe", name, err)
		}
	}
	if err := (&Server{OptDir: opt}).validateStagedExe(host, StagedExe{Path: path, Version: "v2", Digest: digest}); !errors.Is(err, ErrStagedExe) {
		t.Errorf("no registry view: %v, want ErrStagedExe", err)
	}
}

// ctlCalled reports whether any recorded systemctl call starts with prefix.
func ctlCalled(c *fakeCtl, prefix string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, l := range c.calls {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeCtl) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

// The nested legacy sidecar runs the serving generation's staged build
// (spec §7.5), validated by root under the run unit's rule before its
// executable mount is pointed at it. The live link names another build
// throughout and makes no difference. A refused path answers 403 and
// leaves the mount alone. Before this task a sidecar /start could not name
// an executable at all, so the sidecar bound the live link.
func TestSidecarStartMountsTheValidatedStagedExe(t *testing.T) {
	opt, exeRoot, cgroupRoot := t.TempDir(), t.TempDir(), t.TempDir()
	staged := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
	digest := writeStaged(t, staged, "build v2")
	ctl := &fakeCtl{}
	_, sock := serveOnSocket(t, ctl, func(s *Server) {
		s.DropInDir, s.ExeRoot, s.OptDir, s.CgroupRoot = t.TempDir(), exeRoot, opt, cgroupRoot
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	c := NewClient(sock)
	app := filepath.Join(exeRoot, provision.InstanceID(genHost), "app")
	if _, err := c.StartSidecarExe(context.Background(), genHost, cgroup.TierDefault.MemoryMax,
		StagedExe{Path: staged, Version: "v2", Digest: digest}); err != nil {
		t.Fatalf("the host's own staged build was refused for its sidecar: %v", err)
	}
	if got, err := os.Readlink(app); err != nil || got != staged {
		t.Fatalf("the sidecar's exe = %q (%v), want the staged %q", got, err, staged)
	}
	for name, x := range map[string]StagedExe{
		"bytes that differ": {Path: staged, Version: "v2", Digest: strings.Repeat("0", 64)},
		"a path outside":    {Path: "/etc/passwd", Version: "v2", Digest: digest},
	} {
		if _, err := c.StartSidecarExe(context.Background(), genHost, cgroup.TierDefault.MemoryMax, x); !errors.Is(err, ErrStagedExe) {
			t.Errorf("%s: %v, want ErrStagedExe", name, err)
		}
		if got, _ := os.Readlink(app); got != staged {
			t.Errorf("%s: a refused start moved the mount to %q", name, got)
		}
	}
	// The slice above was cold, so its tier was set. With a generation
	// running (populated), a staged sidecar start leaves the slice's limit
	// alone: during an overlap it is the raised parent of both generations
	// (spec §7.3), and a start that set one tier would put them both under
	// it. A flag-off start (no exe) sets the tier as today.
	if !ctlCalled(ctl, "set-property --runtime "+SliceName(genHost)) {
		t.Fatal("a cold slice got no tier")
	}
	events := filepath.Join(cgroupRoot, parentSlices, SliceName(genHost), "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl.reset()
	if _, err := c.StartSidecarExe(context.Background(), genHost, cgroup.TierDefault.MemoryMax,
		StagedExe{Path: staged, Version: "v2", Digest: digest}); err != nil {
		t.Fatal(err)
	}
	if ctlCalled(ctl, "set-property") {
		t.Fatal("a staged sidecar start rewrote the populated generation parent's limit")
	}
	if _, err := c.Start(context.Background(), genHost, RoleSidecar, cgroup.TierDefault.MemoryMax); err != nil {
		t.Fatal(err)
	}
	if !ctlCalled(ctl, "set-property --runtime "+SliceName(genHost)) {
		t.Fatal("a flag-off sidecar start no longer sets the tier")
	}
	// A run-role start on the original template names no executable.
	q := hostRole(genHost, RoleRun)
	q.Set("memory_max", strconv.FormatInt(cgroup.TierDefault.MemoryMax, 10))
	q.Set("exe", staged)
	q.Set("version", "v2")
	q.Set("digest", digest)
	if code, _, _ := c.do(context.Background(), DeadlineControl, http.MethodPost, "/start", q, nil); code != http.StatusBadRequest {
		t.Errorf("a run-role start with exe answered %d, want 400", code)
	}
}

// stagedGenServer is genServer with a version store holding the host's own
// staged v2 build. It returns the staged exe root has to accept.
func stagedGenServer(t *testing.T, ctl *fakeCtl) (*Server, string, StagedExe) {
	t.Helper()
	opt := t.TempDir()
	staged := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
	digest := writeStaged(t, staged, "build v2")
	dropins, exe := t.TempDir(), t.TempDir()
	s, sock := serveOnSocket(t, ctl, func(s *Server) {
		s.DropInDir, s.ExeRoot, s.OptDir = dropins, exe, opt
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	return s, sock, StagedExe{Path: staged, Version: "v2", Digest: digest}
}

// A validated staged generation start mounts the staged build. A refused one
// answers ErrStagedExe having touched neither systemd nor the disk.
func TestGenStartExeMountsTheValidatedBuildAndRefusalTouchesNothing(t *testing.T) {
	ctl := genCtl()
	s, sock, x := stagedGenServer(t, ctl)
	c := NewClient(sock)
	bad := x
	bad.Digest = strings.Repeat("0", 64)
	if _, err := c.StartGenExe(context.Background(), genHost, 7, cgroup.TierDefault.MemoryMax, bad); !errors.Is(err, ErrStagedExe) {
		t.Fatalf("StartGenExe(bad digest) = %v, want ErrStagedExe", err)
	}
	if ctl.joined() != "" {
		t.Fatalf("a refused staged start reached systemctl:\n%s", ctl.joined())
	}
	if _, err := os.Stat(filepath.Join(s.ExeRoot, GenKey(genHost, 7))); !os.IsNotExist(err) {
		t.Fatal("an executable mount was laid out for a refused start")
	}
	if _, err := c.StartGenExe(context.Background(), genHost, 7, cgroup.TierDefault.MemoryMax, x); err != nil {
		t.Fatalf("StartGenExe: %v", err)
	}
	if got, err := os.Readlink(filepath.Join(s.ExeRoot, GenKey(genHost, 7), "app")); err != nil || got != x.Path {
		t.Fatalf("generation 7's exe = %q (%v), want %q", got, err, x.Path)
	}
}

// The staged start keeps plan 2's answers: a cleanup that cannot prove the
// unit gone is ErrGenUnproven and not ErrStagedExe, and its files stay.
func TestGenStartExeKeepsTheUnprovenAnswer(t *testing.T) {
	ctl := genCtl()
	ctl.fail = map[string]error{"show -p InvocationID": errors.New("bus timeout")}
	s, sock, x := stagedGenServer(t, ctl)
	s.cgroupWaitBudget = 100 * time.Millisecond
	populateGenCgroup(t, s)
	_, err := NewClient(sock).StartGenExe(context.Background(), genHost, 7, cgroup.TierDefault.MemoryMax, x)
	if !errors.Is(err, ErrGenUnproven) || errors.Is(err, ErrStagedExe) {
		t.Fatalf("StartGenExe = %v, want ErrGenUnproven only", err)
	}
	if _, err := os.Stat(filepath.Join(s.ExeRoot, GenKey(genHost, 7))); err != nil {
		t.Fatalf("the exe layout of an unproven generation was removed: %v", err)
	}
}

// exe, version and digest belong to the start verbs only.
func TestStagedExeParametersRefusedWhereTheyDoNotBelong(t *testing.T) {
	ctl := genCtl()
	_, c := newServer(t, ctl, func(s *Server) { s.DropInDir = t.TempDir() })
	for _, path := range []string{
		"/stop?host=" + genHost + "&role=run&gen=7&exe=/x",
		"/stop?host=" + genHost + "&role=sidecar&exe=/x",
		"/reset?host=" + genHost + "&role=sidecar&version=v2",
		"/seed?host=" + genHost + "&memory_max=536870912&exe=/x",
		"/start?host=" + genHost + "&role=run&memory_max=536870912&exe=/x&version=v2&digest=d",
		"/start?host=" + genHost + "&role=run&memory_max=536870912&gen=7&version=v2",
	} {
		if resp := post(t, c, path); resp.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", path, resp.StatusCode)
		}
	}
	if ctl.joined() != "" {
		t.Errorf("systemctl was called:\n%s", ctl.joined())
	}
}
