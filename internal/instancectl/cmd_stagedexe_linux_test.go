//go:build linux

package instancectl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// With generations on, the agent names the serving generation's staged
// build for a run's command, as it does for the legacy sidecar
// (zero-downtime spec §7.5). Root validates it before the host's executable
// mount is pointed at it, and a refusal answers 403 having started nothing.
// A command that names none binds the live link, as before. Only a cold
// slice gets the tier: a populated one belongs to the instance's owner, and
// during an overlap it is the raised parent of two generations (§7.3).
func TestCmdStartMountsTheServingStagedExe(t *testing.T) {
	opt, exeRoot, cgroupRoot := t.TempDir(), t.TempDir(), t.TempDir()
	staged := release.VersionPath(opt, release.OpsAccount, "v2", "blog")
	digest := writeStaged(t, staged, "build v2")
	good := StagedExe{Path: staged, Version: "v2", Digest: digest}
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
	}}
	arm := func(inv string) {
		ctl.onStart = func() { ctl.set("show -p InvocationID --value", inv+"\n") }
	}
	_, sock := serveOnSocket(t, ctl, fastCmd, func(s *Server) {
		s.ExeRoot, s.OptDir, s.CgroupRoot = exeRoot, opt, cgroupRoot
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	c := NewClient(sock)
	ctx := context.Background()
	// The command's own source (merge ruling M4), not the host's app.
	app := filepath.Join(exeRoot, provision.InstanceID(genHost), CmdExeApp)

	arm("inv-1")
	if inv, err := c.CmdExe(ctx, genHost, cgroup.TierDefault.MemoryMax, good); err != nil || inv != "inv-1" {
		t.Fatalf("CmdExe = %q, %v; want inv-1", inv, err)
	}
	if got, err := os.Readlink(app); err != nil || got != staged {
		t.Fatalf("the command's exe = %q (%v), want the staged %q", got, err, staged)
	}
	if !ctlCalled(ctl, "set-property --runtime "+SliceName(genHost)) {
		t.Fatal("a cold slice got no tier")
	}

	for name, x := range map[string]StagedExe{
		"bytes that differ": {Path: staged, Version: "v2", Digest: strings.Repeat("0", 64)},
		"a path outside":    {Path: "/etc/passwd", Version: "v2", Digest: digest},
	} {
		ctl.reset()
		if _, err := c.CmdExe(ctx, genHost, cgroup.TierDefault.MemoryMax, x); !errors.Is(err, ErrStagedExe) {
			t.Errorf("%s: %v, want ErrStagedExe", name, err)
		}
		if ctlCalled(ctl, "start") || ctlCalled(ctl, "set-property") {
			t.Errorf("%s: a refused command reached systemd:\n%s", name, ctl.joined())
		}
		if got, _ := os.Readlink(app); got != staged {
			t.Errorf("%s: a refused command moved the mount to %q", name, got)
		}
	}

	events := filepath.Join(cgroupRoot, parentSlices, SliceName(genHost), "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(events), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctl.reset()
	arm("inv-2")
	if _, err := c.CmdExe(ctx, genHost, cgroup.TierDefault.MemoryMax, good); err != nil {
		t.Fatal(err)
	}
	if ctlCalled(ctl, "set-property") {
		t.Fatal("a command rewrote the populated slice's limit")
	}

	ctl.reset()
	arm("inv-3")
	if _, err := c.Cmd(ctx, genHost, cgroup.TierDefault.MemoryMax); err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(app); err != nil || got != filepath.Join(LiveDir, genHost) {
		t.Fatalf("a command naming no build has exe %q (%v), want the live link", got, err)
	}
	if ctlCalled(ctl, "set-property") {
		t.Fatal("a command without a build rewrote the populated slice's limit")
	}
}

// bindRecorder is a systemctl that reads, at each start, the source the
// starting unit binds as its /opt/carlos/app, which is what systemd would
// bind at that moment: cmd-app for a command, app for a sidecar.
type bindRecorder struct {
	mu      sync.Mutex
	dir     string // <ExeRoot>/<instance id>
	inv     int
	cmd     []string // what each command start would bind
	sidecar []string // what each sidecar start would bind
}

func (r *bindRecorder) run(_ context.Context, args ...string) (string, error) {
	line := strings.Join(args, " ")
	switch {
	case args[0] == "start":
		unit := args[len(args)-1]
		src, into := "app", &r.sidecar
		if strings.HasPrefix(unit, UnitPrefixCmd) {
			src, into = CmdExeApp, &r.cmd
		}
		got, err := os.Readlink(filepath.Join(r.dir, src))
		if err != nil {
			got = err.Error()
		}
		r.mu.Lock()
		*into = append(*into, got)
		r.inv++
		r.mu.Unlock()
	case strings.HasPrefix(line, "show -p InvocationID --value"):
		r.mu.Lock()
		defer r.mu.Unlock()
		return fmt.Sprintf("inv-%d\n", r.inv), nil
	case strings.HasPrefix(line, "show -p ActiveState --value"):
		return "inactive\n", nil
	}
	return "", nil
}

// A command and a sidecar of one instance start at the same time on
// different builds, as around a swap: each start binds its own build,
// because the command's source is its own (merge ruling M4). With one
// shared source, either start could repoint the other's before systemd
// binds it. A stopped command's source is removed.
func TestConcurrentCmdAndSidecarStartsBindTheirOwnBuilds(t *testing.T) {
	const host = "shop.example.com"
	opt, exeRoot := t.TempDir(), t.TempDir()
	stage := func(v string) StagedExe {
		path := release.VersionPath(opt, release.OpsAccount, v, "blog")
		return StagedExe{Path: path, Version: v, Digest: writeStaged(t, path, "build "+v)}
	}
	cmdBuild, sidecarBuild := stage("v2"), stage("v3")
	rec := &bindRecorder{dir: filepath.Join(exeRoot, provision.InstanceID(host))}
	_, sock := serveOnSocket(t, &fakeCtl{answers: map[string]string{}}, fastCmd, func(s *Server) {
		s.Systemctl = rec.run
		s.ExeRoot, s.OptDir = exeRoot, opt
		s.HostApp = func(string) (string, string, error) { return release.OpsAccount, "blog", nil }
	})
	c := NewClient(sock)
	ctx := context.Background()
	const rounds = 40
	var wg sync.WaitGroup
	errs := make(chan error, 2*rounds)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range rounds {
			if _, err := c.CmdExe(ctx, host, cgroup.TierDefault.MemoryMax, cmdBuild); err != nil {
				errs <- fmt.Errorf("CmdExe: %w", err)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for range rounds {
			if _, err := c.StartSidecarExe(ctx, host, cgroup.TierDefault.MemoryMax, sidecarBuild); err != nil {
				errs <- fmt.Errorf("StartSidecarExe: %w", err)
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.cmd) != rounds || len(rec.sidecar) != rounds {
		t.Fatalf("starts: %d commands, %d sidecars; want %d each", len(rec.cmd), len(rec.sidecar), rounds)
	}
	for i, got := range rec.cmd {
		if got != cmdBuild.Path {
			t.Fatalf("command start %d would bind %q, want its own build %q", i, got, cmdBuild.Path)
		}
	}
	for i, got := range rec.sidecar {
		if got != sidecarBuild.Path {
			t.Fatalf("sidecar start %d would bind %q, want its own build %q", i, got, sidecarBuild.Path)
		}
	}
	if err := c.Stop(ctx, host, RoleCmd); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{CmdExeApp, CmdExeLive} {
		if _, err := os.Lstat(filepath.Join(rec.dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s survived the command's stop (%v)", name, err)
		}
	}
	if got, err := os.Readlink(filepath.Join(rec.dir, "app")); err != nil || got != sidecarBuild.Path {
		t.Errorf("the command's stop touched the host's app: %q (%v)", got, err)
	}
}
