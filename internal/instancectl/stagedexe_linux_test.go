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
	ctl := &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("")}}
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
	// A run-role start on the original template may name an executable now
	// (settings spec §4.2: the cold wake runs the build it recorded), and
	// root still refuses one that is not the host's own validated build.
	q := hostRole(genHost, RoleRun)
	q.Set("memory_max", strconv.FormatInt(cgroup.TierDefault.MemoryMax, 10))
	q.Set("exe", staged)
	q.Set("version", "v2")
	q.Set("digest", strings.Repeat("0", 64))
	if code, _, _ := c.do(context.Background(), DeadlineControl, http.MethodPost, "/start", q, nil); code != http.StatusForbidden {
		t.Errorf("a run-role start with a wrong digest answered %d, want 403", code)
	}
}

// originalTemplateServer serves root's control channel over a version store
// holding the host's own staged v2 and v3, with the live link on v2. It
// returns the client, the systemctl fake, v2 as the exe root must accept,
// the host's app mount and the opt dir.
func originalTemplateServer(t *testing.T) (*Client, *fakeCtl, StagedExe, string, string) {
	t.Helper()
	opt, exeRoot := t.TempDir(), t.TempDir()
	staged := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
	digest := writeStaged(t, staged, "build v2")
	writeStaged(t, release.VersionPath(opt, release.OpsAccount, "v3", "blog"), "build v3")
	repointLiveLink(t, opt, genHost, staged)
	ctl := &fakeCtl{answers: map[string]string{
		"show -p InvocationID,Result,ExecMainStatus,ExecMainCode": "InvocationID=feed\nResult=success\nExecMainStatus=0\nExecMainCode=exited\nMemoryDenyWriteExecute=yes\n",
		binaryPostStartShow: binaryPostStartAnswer(""),
		mdweShow:            "yes\n",
	}}
	_, sock := serveOnSocket(t, ctl, func(s *Server) {
		s.DropInDir, s.ExeRoot, s.OptDir = t.TempDir(), exeRoot, opt
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	app := filepath.Join(exeRoot, provision.InstanceID(genHost), "app")
	return NewClient(sock), ctl, StagedExe{Path: staged, Version: "v2", Digest: digest}, app, opt
}

// repointLiveLink is the agent's repoint of <opt>/live/<host>.
func repointLiveLink(t *testing.T, opt, host, target string) {
	t.Helper()
	link := release.LiveLink(opt, host)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	os.Remove(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// Settings spec §4.2: the original run unit (generation 0) binds the
// recorded staged file, validated under zdd-3's rule, and a repoint of the
// live link after the start does not move it. A wrong digest is 403
// (ErrStagedExe) before systemd or the mount is touched. A start that
// names no executable binds the live link, as today.
func TestTheRunUnitBindsAValidatedStagedExe(t *testing.T) {
	c, ctl, x, app, opt := originalTemplateServer(t)
	if _, err := c.StartExe(context.Background(), genHost, RoleRun, cgroup.TierDefault.MemoryMax, x); err != nil {
		t.Fatalf("the host's own staged build was refused for its run unit: %v", err)
	}
	if !ctlCalled(ctl, "start "+UnitName(RoleRun, genHost)) {
		t.Fatalf("the run unit was not started:\n%s", ctl.joined())
	}
	repointLiveLink(t, opt, genHost, release.VersionPath(opt, release.OpsAccount, "v3", "blog"))
	if got, err := os.Readlink(app); err != nil || got != x.Path {
		t.Fatalf("the run unit's app mount = %q (%v), want the recorded %q", got, err, x.Path)
	}

	ctl.reset()
	bad := x
	bad.Digest = strings.Repeat("0", 64)
	if _, err := c.StartExe(context.Background(), genHost, RoleRun, cgroup.TierDefault.MemoryMax, bad); !errors.Is(err, ErrStagedExe) {
		t.Fatalf("a wrong digest = %v, want ErrStagedExe", err)
	}
	if ctl.joined() != "" {
		t.Fatalf("a refused start reached systemctl:\n%s", ctl.joined())
	}
	if got, _ := os.Readlink(app); got != x.Path {
		t.Fatalf("a refused start moved the mount to %q", got)
	}

	if _, err := c.Start(context.Background(), genHost, RoleRun, cgroup.TierDefault.MemoryMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(app); got != filepath.Join(LiveDir, genHost) {
		t.Fatalf("a run start with no executable bound %q, want the live link", got)
	}
}

// The seed unit binds the recorded staged file the same way, through
// /seed, which names no role. A wrong digest is 403 before anything runs,
// and a seed that names no executable binds the live link, as today.
func TestTheSeedUnitBindsAValidatedStagedExe(t *testing.T) {
	c, ctl, x, app, opt := originalTemplateServer(t)
	res, err := c.SeedExe(context.Background(), genHost, cgroup.TierDefault.MemoryMax, x)
	if err != nil || res.Result != "success" {
		t.Fatalf("the host's own staged build was refused for its seed: %+v, %v", res, err)
	}
	if !ctlCalled(ctl, "start "+UnitName(RoleSeed, genHost)) {
		t.Fatalf("the seed unit was not started:\n%s", ctl.joined())
	}
	repointLiveLink(t, opt, genHost, release.VersionPath(opt, release.OpsAccount, "v3", "blog"))
	if got, err := os.Readlink(app); err != nil || got != x.Path {
		t.Fatalf("the seed unit's app mount = %q (%v), want the recorded %q", got, err, x.Path)
	}

	ctl.reset()
	bad := x
	bad.Digest = strings.Repeat("0", 64)
	if _, err := c.SeedExe(context.Background(), genHost, cgroup.TierDefault.MemoryMax, bad); !errors.Is(err, ErrStagedExe) {
		t.Fatalf("a wrong digest = %v, want ErrStagedExe", err)
	}
	if ctl.joined() != "" {
		t.Fatalf("a refused seed reached systemctl:\n%s", ctl.joined())
	}
	if got, _ := os.Readlink(app); got != x.Path {
		t.Fatalf("a refused seed moved the mount to %q", got)
	}

	if _, err := c.Seed(context.Background(), genHost, cgroup.TierDefault.MemoryMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(app); got != filepath.Join(LiveDir, genHost) {
		t.Fatalf("a seed with no executable bound %q, want the live link", got)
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

// exe, version and digest belong to the start and seed verbs only. On
// those, an executable root cannot vouch for is refused (403) before
// systemd is asked anything.
func TestStagedExeParametersRefusedWhereTheyDoNotBelong(t *testing.T) {
	ctl := genCtl()
	_, c := newServer(t, ctl, func(s *Server) { s.DropInDir = t.TempDir() })
	for _, path := range []string{
		"/stop?host=" + genHost + "&role=run&gen=7&exe=/x",
		"/stop?host=" + genHost + "&role=sidecar&exe=/x",
		"/reset?host=" + genHost + "&role=sidecar&version=v2",
		"/seed?host=" + genHost + "&memory_max=536870912&version=v2",
		"/start?host=" + genHost + "&role=run&memory_max=536870912&gen=7&version=v2",
	} {
		if resp := post(t, c, path); resp.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", path, resp.StatusCode)
		}
	}
	// Settings spec §4.2: the original run unit and the seed unit may name
	// an executable; this one is not the host's own validated build.
	for _, path := range []string{
		"/seed?host=" + genHost + "&memory_max=536870912&exe=/x",
		"/start?host=" + genHost + "&role=run&memory_max=536870912&exe=/x&version=v2&digest=d",
	} {
		if resp := post(t, c, path); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", path, resp.StatusCode)
		}
	}
	if ctl.joined() != "" {
		t.Errorf("systemctl was called:\n%s", ctl.joined())
	}
}
