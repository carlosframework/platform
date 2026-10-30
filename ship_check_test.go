package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootfsimage"
)

// The check's tests never need Docker or Podman: the runtime is fakeCheck, a
// recording runnerFunc that answers from a script and keeps the set of
// objects the check made, which must end empty.

// checkName is the shape of every name the check gives the runtime.
// A process's container is <prefix>-<process>; the check's own helper is
// <prefix>_<helper>, a form no process name can take.
var checkName = regexp.MustCompile(`^carlos-check-[0-9a-f]{8}(-[a-z][a-z0-9-]*|_[a-z]+|:latest)$`)

type fakeCheck struct {
	t     *testing.T
	calls [][]string
	// made is every object the check asked for, live the ones that exist,
	// keyed "container:<name>", "volume:<name>" or "image:<name>".
	made, live map[string]bool
	strays     []string
	cleaning   bool

	arch     string
	waitOut  string            // every wait's answer, unless waitBy has the process
	waitBy   map[string]string // wait's answer, by process
	waitHang string            // the process whose wait never returns
	probeOut string
	probeErr error
	runErr   map[string]error  // by process
	state    map[string]string // inspect's State JSON, by process
	logs     map[string]string // by process

	failAt, cancelAt int // the index of the call to fail or cancel at; -1 for none
	cancel           context.CancelFunc
	removeErr        map[string]error // a removal's refusal, by object (summary's name)

	out      *bytes.Buffer
	atImport string // what the report had said when import ran
}

func newFakeCheck(t *testing.T) *fakeCheck {
	return &fakeCheck{
		t: t, made: map[string]bool{}, live: map[string]bool{},
		arch: "aarch64", waitOut: "0\n", probeOut: `{"status":200,"after_ms":42}` + "\n",
		runErr: map[string]error{}, state: map[string]string{}, logs: map[string]string{},
		waitBy: map[string]string{},
		failAt: -1, cancelAt: -1, out: &bytes.Buffer{},
		removeErr: map[string]error{},
	}
}

func (f *fakeCheck) rt() containerRuntime { return containerRuntime{name: "docker", run: f.run} }

// procOf is the process a container is named for, or "_" and the helper's
// name for one of the check's own (<prefix>_prepare is "_prepare").
func procOf(ctr string) string {
	return strings.TrimPrefix(ctr[len("carlos-check-")+8:], "-")
}

func flagValue(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func (f *fakeCheck) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	if stdin != nil {
		io.Copy(io.Discard, stdin)
	}
	i := len(f.calls)
	f.calls = append(f.calls, slices.Clone(args))
	last := args[len(args)-1]

	var removes string
	switch {
	case args[0] == "rm":
		removes = "container:" + last
	case args[0] == "volume" && args[1] == "rm":
		removes = "volume:" + last
	case args[0] == "rmi":
		removes = "image:" + last
	}
	if removes != "" {
		f.cleaning = true
		if ctx.Err() != nil {
			f.t.Errorf("%v ran under an ended context", args)
		}
		if !f.made[removes] {
			f.strays = append(f.strays, removes)
		}
		obj := procOf(last)
		if strings.HasSuffix(last, ":latest") {
			obj = "image"
		}
		if err := f.removeErr[obj]; err != nil {
			return nil, err
		}
		delete(f.live, removes)
		return nil, nil
	}
	if f.cleaning {
		f.t.Errorf("%v after the cleanup began", args)
	}

	var makes string
	switch {
	case args[0] == "import":
		makes = "image:" + last
	case args[0] == "volume" && args[1] == "create":
		makes = "volume:" + last
	case args[0] == "run":
		ctr := flagValue(args, "--name")
		makes = "container:" + ctr
	}
	if makes != "" {
		name := makes[strings.IndexByte(makes, ':')+1:]
		if !checkName.MatchString(name) {
			f.t.Errorf("%v names %q", args, name)
		}
		// Docker and Podman refuse a second container by a name in use.
		if args[0] == "run" && f.made[makes] {
			return nil, fmt.Errorf(`Error: creating container storage: the container name %q is already in use`, name)
		}
		f.made[makes] = true
	}
	if args[0] == "import" {
		f.atImport = f.out.String()
	}

	if i == f.failAt {
		// A run that fails may still have made its container, as docker
		// run does when the start fails after the create.
		if args[0] == "run" {
			f.live[makes] = true
		}
		return nil, errors.New("injected failure")
	}
	if makes != "" {
		f.live[makes] = true
	}
	if i == f.cancelAt {
		f.cancel()
		return nil, ctx.Err()
	}

	switch args[0] {
	case "info":
		return []byte(f.arch + "\n"), nil
	case "run":
		return []byte("0123abcd\n"), f.runErr[procOf(flagValue(args, "--name"))]
	case "wait":
		proc := procOf(last)
		if f.waitHang == proc {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if out, ok := f.waitBy[proc]; ok {
			return []byte(out), nil
		}
		return []byte(f.waitOut), nil
	case "exec":
		return []byte(f.probeOut), f.probeErr
	case "inspect":
		if s, ok := f.state[procOf(last)]; ok {
			return []byte(s + "\n"), nil
		}
		return []byte(`{"Status":"running","Running":true,"OOMKilled":false,"ExitCode":0}` + "\n"), nil
	case "logs":
		return []byte(f.logs[procOf(last)]), nil
	}
	return nil, nil
}

// summary is each call as verb and object: "run web", "volume rm data".
func (f *fakeCheck) summary() []string {
	var out []string
	for _, c := range f.calls {
		obj := func(name string) string {
			if strings.HasSuffix(name, ":latest") {
				return "image"
			}
			return procOf(name)
		}
		switch c[0] {
		case "info", "import", "rmi":
			out = append(out, c[0])
		case "volume":
			out = append(out, "volume "+c[1]+" "+obj(c[len(c)-1]))
		case "run":
			out = append(out, "run "+obj(flagValue(c, "--name")))
		case "exec":
			out = append(out, "exec "+obj(c[1]))
		case "rm":
			out = append(out, "rm -f "+obj(c[len(c)-1]))
		default:
			out = append(out, c[0]+" "+obj(c[len(c)-1]))
		}
	}
	return out
}

// checkLeftNothing fails t when the check left an object behind or removed
// one it never asked for.
func (f *fakeCheck) checkLeftNothing(t *testing.T) {
	t.Helper()
	if len(f.live) != 0 {
		t.Errorf("left behind: %v", f.live)
	}
	if len(f.strays) != 0 {
		t.Errorf("removed what it never made: %v", f.strays)
	}
}

// noSettle makes workerSettle cost nothing.
func noSettle(t *testing.T) {
	t.Helper()
	old := checkPause
	checkPause = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	t.Cleanup(func() { checkPause = old })
}

// checkTree is a tree holding the given files, each executable.
func checkTree(t *testing.T, files map[string]string) *rootfsimage.Tree {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mt := time.Unix(1_700_000_000, 0)
	dirs := map[string]bool{}
	for name := range files {
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	for _, d := range slices.Sorted(maps.Keys(dirs)) {
		if err := tw.WriteHeader(&tar.Header{Name: d + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: mt}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		body := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body)), ModTime: mt}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tree := rootfsimage.NewTree(t.TempDir())
	if err := tree.ApplyLayer(&buf); err != nil {
		t.Fatal(err)
	}
	return tree
}

// shopCert is a multi-line value with a line shaped like a variable, which
// an env file would have read as one.
const shopCert = "-----BEGIN CERTIFICATE-----\nMIIB\nSHOP_MODE=injected\n-----END CERTIFICATE-----"

// shopProcs is a release, a web and one worker, jobs.
func shopProcs() map[string]release.Process {
	return map[string]release.Process{
		release.ProcessRelease: {Command: []string{"/srv/migrate"}},
		release.ProcessWeb: {Command: []string{"/srv/server", "--port", "x"}, WorkingDir: "/srv",
			Env: map[string]string{"SHOP_MODE": "production", "A_FIRST": "1", "SHOP_CERT": shopCert, "PATH": "/srv/bin:/usr/bin"}},
		"jobs": {Command: []string{"/srv/jobs"}},
	}
}

func shopBuild(t *testing.T, procs map[string]release.Process) *builtRootfs {
	t.Helper()
	tree := checkTree(t, map[string]string{"srv/server": "x", "srv/migrate": "x", "srv/jobs": "x"})
	return &builtRootfs{tree: tree, procs: procs}
}

const (
	checkC60 = "checking the image with docker: read-only root, 1.0GB of memory, 120 s for web to answer"
	checkC74 = "the image passed the local check. a box also applies its egress fence and its own limits, so this is a convenience, not a guarantee"
	checkC75 = "the image failed the local check"
)

func TestRootfsCheckHappyPath(t *testing.T) {
	noSettle(t)
	f := newFakeCheck(t)
	r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)

	want := []string{
		"info", "import", "volume create data", "volume create run",
		"run _prepare", "wait _prepare",
		"run release", "wait release", "run web", "exec web", "run jobs", "inspect jobs",
		"rm -f _prepare", "rm -f release", "rm -f web", "rm -f jobs", "volume rm data", "volume rm run", "rmi",
	}
	if got := f.summary(); !slices.Equal(got, want) {
		t.Errorf("calls:\n got %q\nwant %q", got, want)
	}
	if r.failed {
		t.Errorf("the report failed: %q", r.lines)
	}
	if len(r.lines) != 5 {
		t.Fatalf("report = %q", r.lines)
	}
	if r.lines[0] != checkC60 {
		t.Errorf("first line %q, want C60", r.lines[0])
	}
	for i, prefix := range []string{"release finished in ", "web answered GET / with 200 after 0.0 s", "jobs is still running after 5.0 s", checkC74} {
		if !strings.HasPrefix(r.lines[i+1], prefix) {
			t.Errorf("line %d = %q, want %q", i+1, r.lines[i+1], prefix)
		}
	}
	if got := f.out.String(); got != strings.Join(r.lines, "\n")+"\n" {
		t.Errorf("out = %q, want the report's lines", got)
	}
	f.checkLeftNothing(t)
}

func TestRootfsCheckWarnsOnAnotherArchitecture(t *testing.T) {
	noSettle(t)
	for _, c := range []struct{ runtime, arch, format string }{
		{"docker", "x86_64", "{{.Architecture}}"},
		{"podman", "amd64", "{{.Host.Arch}}"},
	} {
		f := newFakeCheck(t)
		f.arch = c.arch
		rt := f.rt()
		rt.name = c.runtime
		r := runRootfsCheck(context.Background(), rt, shopBuild(t, shopProcs()), "/probe/carlos", f.out)
		if got := f.calls[0]; !slices.Equal(got, []string{"info", "--format", c.format}) {
			t.Errorf("%s: info argv = %q", c.runtime, got)
		}
		want := "this machine is " + c.arch + ", so the arm64 image runs under emulation and starts slower than on a box"
		if !slices.Contains(r.lines, want) || r.failed {
			t.Errorf("%s: report = %q", c.runtime, r.lines)
		}
	}
}

func TestRootfsCheckRunArgs(t *testing.T) {
	noSettle(t)
	t.Setenv("SHOP_HOST_SECRET", "not the container's")
	f := newFakeCheck(t)
	// The image's LD_PRELOAD (Rails 8's jemalloc) reaches the processes as
	// the build merges it.
	procs := shopProcs()
	webEnv := procs[release.ProcessWeb].Env
	webEnv["HTTP_PROXY"] = "http://proxy.example.com:3128"
	webEnv["docker_host"] = "tcp://example.com:2375"
	procs, err := rootfsimage.ApplyImageConfig(procs, rootfsimage.ImageConfig{Env: []string{"LD_PRELOAD=/usr/local/lib/libjemalloc.so"}})
	if err != nil {
		t.Fatal(err)
	}
	r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, procs), "/probe/carlos", f.out)
	if r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	var web []string
	for _, c := range f.calls {
		if c[0] == "run" && procOf(flagValue(c, "--name")) == "web" {
			web = c
		}
	}
	if web == nil {
		t.Fatal("web was never run")
	}
	name := flagValue(web, "--name")
	prefix := strings.TrimSuffix(name, "-web")
	id := strings.TrimPrefix(prefix, "carlos-check-")
	if !slices.Equal(web[:4], []string{"run", "-d", "--name", name}) {
		t.Errorf("argv starts %q", web[:4])
	}
	for _, pair := range [][2]string{
		{"--tmpfs", "/tmp"},
		{"--memory", "1073741824"},
		{"--memory-swap", "1073741824"},
		{"--cap-drop", "ALL"},
		{"--security-opt", "no-new-privileges"},
		{"--platform", "linux/arm64"},
		{"--user", "65534:65534"},
		{"-w", "/srv"},
		{"--entrypoint", "/srv/server"},
		{"--label", "carlos-check=" + id},
	} {
		if got := flagValue(web, pair[0]); got != pair[1] {
			t.Errorf("%s = %q, want %q", pair[0], got, pair[1])
		}
	}
	if !slices.Contains(web, "--read-only") {
		t.Error("no --read-only")
	}
	var mounts []string
	for i, a := range web {
		if a == "-v" {
			mounts = append(mounts, web[i+1])
		}
	}
	wantMounts := []string{
		prefix + "-data:/data/instances/check:nocopy",
		prefix + "-run:/run/carlos/instances/check:nocopy",
		"/probe/carlos:/opt/carlos/carlos:ro",
	}
	if !slices.Equal(mounts, wantMounts) {
		t.Errorf("mounts = %q, want %q", mounts, wantMounts)
	}
	if tail := web[len(web)-3:]; !slices.Equal(tail, []string{prefix + ":latest", "--port", "x"}) {
		t.Errorf("argv ends %q, want the image then the command's arguments", tail)
	}

	// Each variable goes on argv whole, a multi-line value as one element.
	// Names the runtime CLI or its loader would read (an image's LD_PRELOAD,
	// a declared HTTP_PROXY or docker_host) are only ever container values:
	// the runner has no way to give the CLI any environment of theirs.
	var vars []string
	for i, a := range web {
		if a == "-e" {
			vars = append(vars, web[i+1])
		}
	}
	wantVars := []string{
		"A_FIRST=1",
		"CARLOS_DB=/data/instances/check/shop.example.com.db",
		"CARLOS_HOST=shop.example.com",
		"CARLOS_REGION=local",
		"CARLOS_SOCKET=/run/carlos/instances/check/app.sock",
		"HTTP_PROXY=http://proxy.example.com:3128",
		"LD_PRELOAD=/usr/local/lib/libjemalloc.so",
		"PATH=/srv/bin:/usr/bin",
		"SHOP_CERT=" + shopCert,
		"SHOP_MODE=production",
		"docker_host=tcp://example.com:2375",
	}
	if !slices.Equal(vars, wantVars) {
		t.Errorf("-e %q\nwant %q", vars, wantVars)
	}
	if slices.Contains(web, "--env-file") {
		t.Error("the run still takes an env file")
	}
	for _, unwanted := range []string{"SHOP_HOST_SECRET", "CARLOS_CONTROL_SOCKET", "CARLOS_PURGE"} {
		if slices.ContainsFunc(vars, func(kv string) bool { return strings.HasPrefix(kv, unwanted+"=") }) {
			t.Errorf("the container gets %s", unwanted)
		}
	}

	// The probe runs inside web, from the mounted binary.
	var exec []string
	for _, c := range f.calls {
		if c[0] == "exec" {
			exec = c
		}
	}
	if want := []string{"exec", name, "/opt/carlos/carlos", "__rootfs-check-probe", "--socket", "/run/carlos/instances/check/app.sock", "--timeout", "120s"}; !slices.Equal(exec, want) {
		t.Errorf("exec = %q, want %q", exec, want)
	}
	// The data volume is a plain local volume, so what release writes is
	// still there for web, as on a box's disk: a tmpfs volume is emptied
	// whenever no container holds it. The run volume, the socket's, is
	// tmpfs, owned by the check's user.
	creates := map[string][]string{}
	for _, c := range f.calls {
		if c[0] == "volume" && c[1] == "create" {
			creates[procOf(c[len(c)-1])] = c
		}
	}
	if want := []string{"volume", "create", "--label", "carlos-check=" + id, "--driver", "local", prefix + "-data"}; !slices.Equal(creates["data"], want) {
		t.Errorf("data volume create = %q, want %q", creates["data"], want)
	}
	if want := []string{"volume", "create", "--label", "carlos-check=" + id, "--driver", "local", "--opt", "type=tmpfs", "--opt", "device=tmpfs", "--opt", "o=uid=65534,gid=65534,mode=0700", prefix + "-run"}; !slices.Equal(creates["run"], want) {
		t.Errorf("run volume create = %q, want %q", creates["run"], want)
	}
	var inspect []string
	for _, c := range f.calls {
		if c[0] == "inspect" {
			inspect = c
		}
	}
	if want := []string{"inspect", "--format", "{{json .State}}", prefix + "-jobs"}; !slices.Equal(inspect, want) {
		t.Errorf("inspect = %q, want %q", inspect, want)
	}
}

func TestRootfsCheckClassifiesWebFailures(t *testing.T) {
	noSettle(t)
	exit1 := errors.New("exit status 1")
	cases := []struct {
		name  string
		setup func(f *fakeCheck)
		want  []string
	}{
		{"a port instead of the socket", func(f *fakeCheck) {
			f.probeOut, f.probeErr = `{"status":0,"ports":[3000]}`+"\n", exit1
		}, []string{"web listens on port 3000 instead of the socket. serve HTTP on the unix socket at CARLOS_SOCKET"}},
		{"a 503", func(f *fakeCheck) {
			f.probeOut, f.probeErr = `{"status":503,"ports":[]}`+"\n", exit1
		}, []string{"web answered GET / with 503. health needs an answer below 500"}},
		{"out of memory", func(f *fakeCheck) {
			f.probeOut, f.probeErr = "", errors.New("container is not running")
			f.state["web"] = `{"Running":false,"OOMKilled":true,"ExitCode":137}`
		}, []string{"web ran out of memory. a rootfs instance's tier allows 1.0GB"}},
		{"a write to the root", func(f *fakeCheck) {
			f.probeOut, f.probeErr = "", errors.New("container is not running")
			f.state["web"] = `{"Running":false,"ExitCode":1}`
			f.logs["web"] = "booting\nopen /srv/log/shop.log: Read-only file system\n"
		}, []string{"web tried to write outside its instance directory. the root is read-only, so write under /data/instances/check or /tmp"}},
		{"an exit", func(f *fakeCheck) {
			f.probeOut, f.probeErr = "", errors.New("container is not running")
			f.state["web"] = `{"Running":false,"ExitCode":1}`
			f.logs["web"] = "booting\r\nno config for shop\n"
		}, []string{"web exited with status 1. its last lines:", "  booting", "  no config for shop"}},
		{"an amd64 program", func(f *fakeCheck) {
			f.runErr["web"] = errors.New(`docker: Error response from daemon: failed to create task for container: exec: "/srv/server": exec format error`)
		}, []string{"the arm64 image cannot run here. install emulation for arm64 (qemu and binfmt), or run the check on an arm64 machine"}},
		{"a probe that is not the probe", func(f *fakeCheck) {
			f.probeOut, f.probeErr = "hello\n", nil
		}, []string{`docker exec: the probe answered "hello"`}},
		{"an amd64 program, as crun says it", func(f *fakeCheck) {
			f.probeOut, f.probeErr = "", errors.New("container is not running")
			f.state["web"] = `{"Running":false,"ExitCode":1}`
			f.logs["web"] = `{"msg":"exec container process` + " `/srv/server`" + `: Exec format error","level":"error"}` + "\n"
		}, []string{"the arm64 image cannot run here. install emulation for arm64 (qemu and binfmt), or run the check on an arm64 machine"}},
		{"nothing listening", func(f *fakeCheck) {
			f.probeOut, f.probeErr = `{"status":0,"ports":[]}`+"\n", exit1
		}, []string{"web did not answer GET / on CARLOS_SOCKET within 120 s"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCheck(t)
			c.setup(f)
			r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
			if !r.failed {
				t.Error("the report passed")
			}
			want := append(append([]string{}, c.want...), checkC75)
			if got := r.lines[len(r.lines)-len(want):]; !slices.Equal(got, want) {
				t.Errorf("report ends %q, want %q", got, want)
			}
			for _, s := range f.summary() {
				if s == "run jobs" {
					t.Error("a worker started after web failed")
				}
			}
			f.checkLeftNothing(t)
		})
	}
}

func TestRootfsCheckReleaseFailureStopsTheCheck(t *testing.T) {
	noSettle(t)
	t.Run("an exit", func(t *testing.T) {
		f := newFakeCheck(t)
		f.waitBy["release"] = "3\n"
		f.logs["release"] = "migrating\nno such table: orders\n"
		r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
		want := []string{"release exited with status 3. its last lines:", "  migrating", "  no such table: orders", checkC75}
		if !r.failed || !slices.Equal(r.lines[1:], want) {
			t.Errorf("report = %q (failed %v), want C60 then %q", r.lines, r.failed, want)
		}
		if slices.Contains(f.summary(), "run web") {
			t.Error("web ran after release failed")
		}
		f.checkLeftNothing(t)
	})
	t.Run("a timeout", func(t *testing.T) {
		f := newFakeCheck(t)
		f.waitHang = release.ProcessRelease
		procs := shopProcs()
		procs[release.ProcessRelease] = release.Process{Command: []string{"/srv/migrate"}, TimeoutSec: 1}
		r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, procs), "/probe/carlos", f.out)
		want := []string{"release did not finish within 1.0 s", checkC75}
		if !r.failed || !slices.Equal(r.lines[1:], want) {
			t.Errorf("report = %q, want C60 then %q", r.lines, want)
		}
		if slices.Contains(f.summary(), "run web") {
			t.Error("web ran after release timed out")
		}
		f.checkLeftNothing(t)
	})
}

// The data volume is a new local volume, so root's: before any process
// runs, one container of its own makes it the check user's, mode 0700, as
// root with CAP_CHOWN alone, no network, and only that volume and the
// probe binary mounted.
func TestRootfsCheckPreparesTheDataVolume(t *testing.T) {
	noSettle(t)
	for _, c := range []struct {
		name  string
		procs map[string]release.Process
		first string // the first process after prepare
	}{
		{"with release", shopProcs(), "run release"},
		{"web alone", map[string]release.Process{release.ProcessWeb: shopProcs()[release.ProcessWeb]}, "run web"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCheck(t)
			r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, c.procs), "/probe/carlos", f.out)
			if r.failed {
				t.Fatalf("report = %q", r.lines)
			}
			sum := f.summary()
			at := slices.Index(sum, "run _prepare")
			if at < 0 || at+2 >= len(sum) || sum[at+1] != "wait _prepare" || sum[at+2] != c.first {
				t.Fatalf("calls %q: want run _prepare, wait _prepare, then %s", sum, c.first)
			}
			if create := slices.Index(sum, "volume create data"); create < 0 || create > at {
				t.Errorf("calls %q: prepare before the data volume exists", sum)
			}
			prep := f.runOf("_prepare")
			name := flagValue(prep, "--name")
			prefix := strings.TrimSuffix(name, "_prepare")
			id := strings.TrimPrefix(prefix, "carlos-check-")
			want := []string{"run", "-d", "--name", name,
				"--read-only", "--network", "none",
				"--cap-drop", "ALL", "--cap-add", "CHOWN", "--security-opt", "no-new-privileges",
				"--platform", "linux/arm64", "--user", "0:0",
				"-v", prefix + "-data:/data/instances/check:nocopy",
				"-v", "/probe/carlos:/opt/carlos/carlos:ro",
				"--entrypoint", "/opt/carlos/carlos",
				"--label", "carlos-check=" + id,
				prefix + ":latest",
				"__rootfs-check-prepare", "--dir", "/data/instances/check", "--uid", "65534",
			}
			if !slices.Equal(prep, want) {
				t.Errorf("prepare's argv\n got %q\nwant %q", prep, want)
			}
			var caps []string
			for i, a := range prep {
				if a == "--cap-add" {
					caps = append(caps, prep[i+1])
				}
			}
			if !slices.Equal(caps, []string{"CHOWN"}) {
				t.Errorf("prepare adds %q, want CHOWN alone", caps)
			}
			if !slices.Contains(sum, "rm -f _prepare") {
				t.Errorf("calls %q: the prepare container is never removed", sum)
			}
			f.checkLeftNothing(t)
		})
	}
}

// The helper's container is named outside the process names' grammar, so a
// release may declare a worker named prepare, and it runs as any worker.
func TestRootfsCheckWorkerNamedLikeTheHelper(t *testing.T) {
	noSettle(t)
	if !release.ValidWorkerName("prepare") {
		t.Fatal("prepare is no longer a valid worker name; pick another of the helper's names")
	}
	f := newFakeCheck(t)
	procs := shopProcs()
	procs["prepare"] = release.Process{Command: []string{"/srv/jobs", "prepare"}}
	r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, procs), "/probe/carlos", f.out)
	if r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	if !slices.Contains(r.lines, "prepare is still running after 5.0 s") {
		t.Errorf("report = %q, want the prepare worker running", r.lines)
	}
	if w := f.runOf("prepare"); w == nil || flagValue(w, "--entrypoint") != "/srv/jobs" {
		t.Errorf("the prepare worker ran as %q", w)
	}
	if h := f.runOf("_prepare"); h == nil || flagValue(h, "--entrypoint") != "/opt/carlos/carlos" {
		t.Errorf("the helper ran as %q", h)
	}
	f.checkLeftNothing(t)
}

// Docker and Podman fill an empty named volume from the image's directory
// at the mount point each time a container starts, owner and mode
// included. The data volume stays empty after prepare, so an image with an
// empty /data/instances/check would hand it back to root at release's or
// web's start; the run volume, tmpfs, is empty at every start. So every
// mount of either volume, in every container the check runs, says nocopy.
func TestRootfsCheckVolumesNeverCopyUp(t *testing.T) {
	noSettle(t)
	f := newFakeCheck(t)
	if r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out); r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	runs := 0
	for _, c := range f.calls {
		if c[0] != "run" {
			continue
		}
		runs++
		name := flagValue(c, "--name")
		prefix := name[:len("carlos-check-")+8]
		var vols []string
		for i, a := range c {
			if a == "-v" && strings.HasPrefix(c[i+1], prefix+"-") {
				vols = append(vols, c[i+1])
			}
		}
		want := []string{prefix + "-data:/data/instances/check:nocopy", prefix + "-run:/run/carlos/instances/check:nocopy"}
		if procOf(name) == "_prepare" {
			want = want[:1]
		}
		if !slices.Equal(vols, want) {
			t.Errorf("%s mounts %q, want %q", procOf(name), vols, want)
		}
	}
	if runs != 4 {
		t.Errorf("%d runs, want prepare, release, web and jobs", runs)
	}
}

// A prepare that does not exit 0 fails the check before any process runs,
// and the check still removes everything it made.
func TestRootfsCheckPrepareFailureStopsTheCheck(t *testing.T) {
	noSettle(t)
	for _, c := range []struct {
		name  string
		setup func(f *fakeCheck)
		want  []string
	}{
		{"an exit", func(f *fakeCheck) {
			f.waitBy["_prepare"] = "1\n"
			f.logs["_prepare"] = "chown /data/instances/check: operation not permitted\n"
		}, []string{"docker run: __rootfs-check-prepare exited with status 1", "  chown /data/instances/check: operation not permitted", checkC75}},
		{"an amd64 probe", func(f *fakeCheck) {
			f.waitBy["_prepare"] = "255\n"
			f.logs["_prepare"] = `exec /opt/carlos/carlos: exec format error` + "\n"
		}, []string{checkNoEmulation, checkC75}},
		{"not an exit status", func(f *fakeCheck) {
			f.waitBy["_prepare"] = "gone\n"
		}, []string{`docker wait: "gone" is not an exit status`, checkC75}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCheck(t)
			c.setup(f)
			r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
			if !r.failed || !slices.Equal(r.lines[1:], c.want) {
				t.Errorf("report = %q (failed %v), want C60 then %q", r.lines, r.failed, c.want)
			}
			for _, s := range f.summary() {
				if s == "run release" || s == "run web" || s == "run jobs" {
					t.Errorf("%q after prepare failed", s)
				}
			}
			if !slices.Contains(f.summary(), "rm -f _prepare") {
				t.Errorf("calls %q: the prepare container is never removed", f.summary())
			}
			f.checkLeftNothing(t)
		})
	}
}

func TestRootfsCheckWorkerThatExits(t *testing.T) {
	noSettle(t)
	f := newFakeCheck(t)
	f.state["jobs"] = `{"Running":false,"ExitCode":2}`
	f.logs["jobs"] = "jobs: no queue\n"
	r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
	want := []string{"jobs exited with status 2. its last lines:", "  jobs: no queue", checkC75}
	if !r.failed || !slices.Equal(r.lines[len(r.lines)-3:], want) {
		t.Errorf("report = %q, want it to end %q", r.lines, want)
	}
	f.checkLeftNothing(t)
}

func TestRootfsCheckNeverStartsConsole(t *testing.T) {
	noSettle(t)
	f := newFakeCheck(t)
	procs := shopProcs()
	procs[release.ProcessConsole] = release.Process{Command: []string{"/srv/server", "console"}}
	b := shopBuild(t, procs)
	r := runRootfsCheck(context.Background(), f.rt(), b, "/probe/carlos", f.out)
	if r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	for _, s := range f.summary() {
		if strings.HasSuffix(s, " console") {
			t.Errorf("the check called %q", s)
		}
	}
}

func TestRootfsCheckWarnsAboutAJITWithoutTheFlag(t *testing.T) {
	noSettle(t)
	c85 := "the web process runs node, which needs a JIT, and this release does not declare one. it passes here but stops at start on a box. ship it with --jit"
	nodeBuild := func(t *testing.T, jit bool) *builtRootfs {
		tree := checkTree(t, map[string]string{"usr/local/bin/node": "x", "srv/server.js": "x"})
		procs := map[string]release.Process{
			release.ProcessWeb: {Command: []string{"node", "server.js"}, WorkingDir: "/srv"},
		}
		return &builtRootfs{tree: tree, procs: procs, jit: jit}
	}

	f := newFakeCheck(t)
	r := runRootfsCheck(context.Background(), f.rt(), nodeBuild(t, false), "/probe/carlos", f.out)
	if !slices.Contains(r.lines, c85) {
		t.Errorf("no C85 in %q", r.lines)
	}
	if !strings.Contains(f.atImport, c85) {
		t.Errorf("C85 came after the import: the report had said %q", f.atImport)
	}
	if r.failed || r.lines[len(r.lines)-1] != checkC74 {
		t.Errorf("a JIT warning failed the check: %q", r.lines)
	}

	f = newFakeCheck(t)
	r = runRootfsCheck(context.Background(), f.rt(), nodeBuild(t, true), "/probe/carlos", f.out)
	if slices.Contains(r.lines, c85) {
		t.Errorf("--jit still warned: %q", r.lines)
	}

	f = newFakeCheck(t)
	rails := &builtRootfs{
		tree: checkTree(t, map[string]string{"rails/bin/rails": "#!/usr/bin/env ruby\n"}),
		procs: map[string]release.Process{
			release.ProcessWeb: {Command: []string{"bin/rails", "server"}, WorkingDir: "/rails"},
		},
	}
	r = runRootfsCheck(context.Background(), f.rt(), rails, "/probe/carlos", f.out)
	for _, l := range r.lines {
		if strings.Contains(l, "needs a JIT") {
			t.Errorf("a Rails web warned: %q", l)
		}
	}
}

// A removal the runtime refuses is reported in its words, after the
// verdict; one it refuses because the object does not exist is not.
func TestRootfsCheckReportsAFailedRemoval(t *testing.T) {
	noSettle(t)
	f := newFakeCheck(t)
	f.removeErr["web"] = errors.New("Error response from daemon: cannot remove container: permission denied")
	f.removeErr["jobs"] = errors.New(`Error: no container with name or ID "x" found: no such container`)
	f.removeErr["data"] = errors.New("Error response from daemon: get x: no such volume")
	f.removeErr["image"] = errors.New("Error: x: image not known")
	f.removeErr["run"] = errors.New("Cannot connect to the Docker daemon at unix:///var/run/docker.sock: dial unix /var/run/docker.sock: connect: no such file or directory")
	r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
	var web string
	for _, c := range f.calls {
		if c[0] == "rm" && procOf(c[len(c)-1]) == "web" {
			web = c[len(c)-1]
		}
	}
	var runVol string
	for _, c := range f.calls {
		if c[0] == "volume" && c[1] == "rm" && strings.HasSuffix(c[2], "-run") {
			runVol = c[2]
		}
	}
	want := []string{
		checkC74,
		"docker rm -f " + web + ": Error response from daemon: cannot remove container: permission denied",
		"docker volume rm " + runVol + ": Cannot connect to the Docker daemon at unix:///var/run/docker.sock: dial unix /var/run/docker.sock: connect: no such file or directory",
	}
	if got := r.lines[len(r.lines)-3:]; !slices.Equal(got, want) {
		t.Errorf("report ends %q, want %q", got, want)
	}
	if r.failed {
		t.Error("a leftover container failed the image's check")
	}
	if !strings.HasSuffix(f.out.String(), want[1]+"\n"+want[2]+"\n") {
		t.Errorf("out = %q, want the removal failure last", f.out)
	}
}

// Review Focus 5: a failure, or a stop, at any step removes everything made
// before it, and nothing else.
func TestRootfsCheckCleansUpOnEveryPath(t *testing.T) {
	noSettle(t)
	happy := newFakeCheck(t)
	runRootfsCheck(context.Background(), happy.rt(), shopBuild(t, shopProcs()), "/probe/carlos", happy.out)
	steps := slices.IndexFunc(happy.calls, func(c []string) bool { return c[0] == "rm" })
	if steps < 1 {
		t.Fatalf("no cleanup in %q", happy.summary())
	}

	for i := range steps {
		step := happy.summary()[i]
		t.Run("failure at "+step, func(t *testing.T) {
			f := newFakeCheck(t)
			f.failAt = i
			r := runRootfsCheck(context.Background(), f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
			if !r.failed || r.lines[len(r.lines)-1] != checkC75 {
				t.Errorf("report = %q, want it to fail", r.lines)
			}
			f.checkLeftNothing(t)
		})
		t.Run("stop at "+step, func(t *testing.T) {
			f := newFakeCheck(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f.cancelAt, f.cancel = i, cancel
			r := runRootfsCheck(ctx, f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
			if !r.failed {
				t.Error("a stopped check passed")
			}
			if l := r.lines[len(r.lines)-1]; l == checkC74 || l == checkC75 {
				t.Errorf("a stopped check ended %q", l)
			}
			for _, c := range f.calls[i+1:] {
				if c[0] != "rm" && c[0] != "rmi" && !(c[0] == "volume" && c[1] == "rm") {
					t.Errorf("%q after the stop", c)
				}
			}
			f.checkLeftNothing(t)
		})
	}

	t.Run("stop while the workers settle", func(t *testing.T) {
		f := newFakeCheck(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		old := checkPause
		checkPause = func(context.Context, time.Duration) error { cancel(); return context.Canceled }
		defer func() { checkPause = old }()
		r := runRootfsCheck(ctx, f.rt(), shopBuild(t, shopProcs()), "/probe/carlos", f.out)
		if !r.failed {
			t.Error("a stopped check passed")
		}
		f.checkLeftNothing(t)
	})
}

// The production runner keeps a failed command's stdout, and gives logs both
// of the container's streams.
func TestExecRunnerKeepsStdoutAndJoinsLogs(t *testing.T) {
	bin := t.TempDir()
	stubRuntime(t, bin, "docker", `case "$1" in
exec) echo '{"status":0,"ports":[3000]}'; echo 'probe gave up' >&2; exit 1 ;;
logs) echo out-1; echo err-1 >&2; echo out-2 ;;
esac
`)
	onlyPath(t, bin)
	rt, err := findContainerRuntime()
	if err != nil {
		t.Fatal(err)
	}
	out, err := rt.run(context.Background(), nil, "exec", "x")
	if err == nil || err.Error() != "probe gave up" || string(out) != `{"status":0,"ports":[3000]}`+"\n" {
		t.Errorf("exec: %q, %v", out, err)
	}
	out, err = rt.run(context.Background(), nil, "logs", "x")
	if err != nil || string(out) != "out-1\nerr-1\nout-2\n" {
		t.Errorf("logs: %q, %v", out, err)
	}
}

// Through the binary: carlos ship --rootfs --check with a stub docker, from
// the flag rules to the exit status, and nothing left in the temp dir. The
// stub keeps its environment at info and at run: a process's variables reach
// it only as -e argv, so the two must be the same.
func TestShipRootfsCheckThroughTheBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, _ := rootfsRailsDir(t)
	bin, work := t.TempDir(), t.TempDir()
	logPath := filepath.Join(work, "log")
	stubRuntime(t, bin, "docker", fmt.Sprintf(`log='%s'
work='%s'
echo "$@" >> "$log"
case "$1" in
info) env | LC_ALL=C sort > "$work/env-info"; echo aarch64 ;;
import) cat > /dev/null ;;
run) env | LC_ALL=C sort > "$work/env-run"
     prev=
     for a in "$@"; do
       if [ "$prev" = -e ]; then
         case "$a" in SHOP_CERT=*) printf '%%s' "${a#SHOP_CERT=}" > "$work/cert" ;; esac
       fi
       prev=$a
     done
     find "$TMPDIR" -name '*.env' >> "$log" ;;
exec) echo "$FAKE_PROBE"; exit "$FAKE_PROBE_EXIT" ;;
wait) echo 0 ;;
inspect) echo '{"Running":true}' ;;
esac
exit 0
`, logPath, work))
	procs := filepath.Join(work, "processes.json")
	declared := `"SHOP_CERT": ` + strconv.Quote(shopCert) + `, "HTTP_PROXY": "http://proxy.example.com:3128", "docker_host": "tcp://example.com:2375"`
	if err := os.WriteFile(procs, []byte(`{"web": {"command": ["bin/rails", "server"], "working_dir": "/rails", "env": {`+declared+`}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(work, "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("CARLOS_CONTAINER_RUNTIME", "")
	t.Setenv("CARLOS_CHECK_PROBE", probe)
	t.Setenv("TMPDIR", tmp)
	// The run's environment is the info's: no process variable in it.
	sameEnv := func(t *testing.T, names ...string) {
		t.Helper()
		info, err1 := os.ReadFile(filepath.Join(work, "env-info"))
		runEnv, err2 := os.ReadFile(filepath.Join(work, "env-run"))
		if err1 != nil || err2 != nil || !bytes.Equal(info, runEnv) {
			t.Errorf("the runtime ran web in another environment (%v, %v):\ninfo:\n%s\nrun:\n%s", err1, err2, info, runEnv)
		}
		for _, name := range names {
			if bytes.Contains(runEnv, []byte("\n"+name+"=")) || bytes.HasPrefix(runEnv, []byte(name+"=")) {
				t.Errorf("the runtime's own environment has %s", name)
			}
		}
	}

	t.Setenv("FAKE_PROBE", `{"status":200,"after_ms":7}`)
	t.Setenv("FAKE_PROBE_EXIT", "0")
	out, err := run("ship", "--rootfs", dir, "--processes", procs, "--check")
	if err != nil {
		t.Fatalf("ship --check: %v\n%s", err, out)
	}
	for _, want := range []string{"web answered GET / with 200 after 0.0 s\n", checkC74 + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("ship --check does not say %q:\n%s", want, out)
		}
	}
	log, _ := os.ReadFile(logPath)
	for _, want := range []string{"rm -f carlos-check-", "volume rm carlos-check-", "rmi carlos-check-",
		" -e HTTP_PROXY=http://proxy.example.com:3128 ", " -e docker_host=tcp://example.com:2375 ",
		" --cap-add CHOWN ", " __rootfs-check-prepare --dir /data/instances/check --uid 65534\n"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the runtime never saw %q:\n%s", want, log)
		}
	}
	if strings.Contains(string(log), ".env") {
		t.Errorf("an env file was written:\n%s", log)
	}
	if cert, err := os.ReadFile(filepath.Join(work, "cert")); err != nil || string(cert) != shopCert {
		t.Errorf("web's SHOP_CERT reached the runtime as %q (%v), want %q as one argument", cert, err, shopCert)
	}
	sameEnv(t, "SHOP_CERT", "HTTP_PROXY", "docker_host", "CARLOS_SOCKET")
	if strings.Contains(string(log), "-console") {
		t.Errorf("the filled-in console was started:\n%s", log)
	}

	t.Setenv("FAKE_PROBE", `{"status":0,"ports":[]}`)
	t.Setenv("FAKE_PROBE_EXIT", "1")
	out, err = run("ship", "--rootfs", dir, "--processes", procs, "--check")
	var ee interface{ ExitCode() int }
	if !errors.As(err, &ee) || ee.ExitCode() != 1 {
		t.Fatalf("a failed check: %v\n%s", err, out)
	}
	for _, want := range []string{"web did not answer GET / on CARLOS_SOCKET within 120 s\n", checkC75 + "\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("a failed check does not say %q:\n%s", want, out)
		}
	}

	// An image whose config sets LD_PRELOAD, as Rails 8's does for jemalloc:
	// the container gets it, the runtime never does.
	archive := filepath.Join(work, "shop.tar")
	legacyArchiveWith(t, archive, []legacyFile{{"srv/server", "x", 0o755}}, []string{"LD_PRELOAD=/usr/local/lib/libjemalloc.so"})
	imageProcs := filepath.Join(work, "image-processes.json")
	if err := os.WriteFile(imageProcs, []byte(`{"web": {"command": ["/srv/server"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PROBE", `{"status":200,"after_ms":7}`)
	t.Setenv("FAKE_PROBE_EXIT", "0")
	if err := os.WriteFile(logPath, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run("ship", "--rootfs", archive, "--processes", imageProcs, "--check"); err != nil {
		t.Fatalf("ship --check of an image: %v\n%s", err, out)
	}
	if log, _ := os.ReadFile(logPath); !strings.Contains(string(log), " -e LD_PRELOAD=/usr/local/lib/libjemalloc.so ") {
		t.Errorf("the image's LD_PRELOAD is not a container variable:\n%s", log)
	}
	sameEnv(t, "LD_PRELOAD")

	for _, flag := range [][]string{{"--app", "shop"}, {"-a", "shop"}, {"--version", "0.1.0-1"}, {"--console", "https://console.example.com"}, {"--message", "x"}} {
		out, err := run(append([]string{"ship", "--rootfs", dir, "--processes", procs, "--check"}, flag...)...)
		name := strings.TrimLeft(flag[0], "-")
		if name == "a" {
			name = "app"
		}
		if want := "--check ships nothing, so it cannot be combined with --" + name; err == nil || !strings.Contains(out, want) {
			t.Errorf("--check %v: %v, want %q:\n%s", flag, err, want, out)
		}
	}

	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("--check left its scratch: %v", left)
	}
	if files := rootfsStoredFiles(t, bucket); len(files) != 0 {
		t.Errorf("--check stored %v", files)
	}
}

// runOf is the run argv the check gave process name, from f's recorded
// calls; nil when it never ran.
func (f *fakeCheck) runOf(name string) []string {
	for _, c := range f.calls {
		if c[0] == "run" && procOf(flagValue(c, "--name")) == name {
			return c
		}
	}
	return nil
}

// envArgs is the -e arguments of one run argv, in order.
func envArgs(argv []string) []string {
	var vars []string
	for i, a := range argv {
		if a == "-e" {
			vars = append(vars, argv[i+1])
		}
	}
	return vars
}

// A check without --env runs exactly the argv it always did: every flag, in
// order, and no variable beyond the process's own and the check's four.
func TestShipCheckWithoutEnvUnchanged(t *testing.T) {
	noSettle(t)
	for _, env := range []map[string]string{nil, {}} {
		f := newFakeCheck(t)
		b := shopBuild(t, shopProcs())
		b.checkEnv = env
		if r := runRootfsCheck(context.Background(), f.rt(), b, "/probe/carlos", f.out); r.failed {
			t.Fatalf("report = %q", r.lines)
		}
		web := f.runOf("web")
		if web == nil {
			t.Fatal("web was never run")
		}
		name := flagValue(web, "--name")
		prefix := strings.TrimSuffix(name, "-web")
		id := strings.TrimPrefix(prefix, "carlos-check-")
		want := []string{"run", "-d", "--name", name,
			"--read-only", "--tmpfs", "/tmp",
			"--memory", "1073741824", "--memory-swap", "1073741824",
			"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
			"--platform", "linux/arm64", "--user", "65534:65534",
			"-v", prefix + "-data:/data/instances/check:nocopy",
			"-v", prefix + "-run:/run/carlos/instances/check:nocopy",
			"-v", "/probe/carlos:/opt/carlos/carlos:ro",
			"-e", "A_FIRST=1",
			"-e", "CARLOS_DB=/data/instances/check/shop.example.com.db",
			"-e", "CARLOS_HOST=shop.example.com",
			"-e", "CARLOS_REGION=local",
			"-e", "CARLOS_SOCKET=/run/carlos/instances/check/app.sock",
			"-e", "PATH=/srv/bin:/usr/bin",
			"-e", "SHOP_CERT=" + shopCert,
			"-e", "SHOP_MODE=production",
			"-w", "/srv",
			"--entrypoint", "/srv/server",
			"--label", "carlos-check=" + id,
			prefix + ":latest", "--port", "x",
		}
		if !slices.Equal(web, want) {
			t.Errorf("env %#v: web's argv\n got %q\nwant %q", env, web, want)
		}
		jobs := f.runOf("jobs")
		wantJobs := []string{
			"CARLOS_DB=/data/instances/check/shop.example.com.db", "CARLOS_HOST=shop.example.com",
			"CARLOS_REGION=local", "CARLOS_SOCKET=/run/carlos/instances/check/app.sock",
		}
		if got := envArgs(jobs); !slices.Equal(got, wantJobs) {
			t.Errorf("env %#v: jobs' variables %q, want %q", env, got, wantJobs)
		}
	}
}

// --env reaches every process of the check, as one -e argument each.
func TestShipCheckEnvReachesEveryProcess(t *testing.T) {
	noSettle(t)
	env, err := parseShipCheckEnv([]string{
		"SECRET_KEY_BASE=x", "CARLOS_STORE_REGION=eu-west-1", "A=b=c",
		"REPEATED=first", "EMPTY=", "SHOP_MODE=staging", "REPEATED=last",
		"MULTI=line one\nline two",
	})
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeCheck(t)
	b := shopBuild(t, shopProcs())
	b.checkEnv = env
	if r := runRootfsCheck(context.Background(), f.rt(), b, "/probe/carlos", f.out); r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	given := []string{
		"A=b=c", "CARLOS_STORE_REGION=eu-west-1", "EMPTY=", "MULTI=line one\nline two",
		"REPEATED=last", "SECRET_KEY_BASE=x",
	}
	checks := []string{
		"CARLOS_DB=/data/instances/check/shop.example.com.db", "CARLOS_HOST=shop.example.com",
		"CARLOS_REGION=local", "CARLOS_SOCKET=/run/carlos/instances/check/app.sock",
	}
	for _, name := range []string{release.ProcessRelease, release.ProcessWeb, "jobs"} {
		argv := f.runOf(name)
		if argv == nil {
			t.Fatalf("%s was never run", name)
		}
		vars := envArgs(argv)
		for _, want := range append(slices.Clone(given), checks...) {
			if !slices.Contains(vars, want) {
				t.Errorf("%s: no -e %q in %q", name, want, vars)
			}
		}
		if slices.Contains(vars, "REPEATED=first") {
			t.Errorf("%s: a repeated KEY kept its first value: %q", name, vars)
		}
		// One argument per variable, never a file.
		if slices.Contains(argv, "--env-file") {
			t.Errorf("%s takes an env file", name)
		}
	}
	// A process's own value gives way to --env, for web only: the others
	// declare no SHOP_MODE.
	if vars := envArgs(f.runOf(release.ProcessWeb)); !slices.Contains(vars, "SHOP_MODE=staging") || slices.Contains(vars, "SHOP_MODE=production") {
		t.Errorf("web's SHOP_MODE: %q", vars)
	}

	// Even a clash the flag rules refuse could not win: the check's four
	// are set after everything else.
	f = newFakeCheck(t)
	b = shopBuild(t, shopProcs())
	b.checkEnv = map[string]string{"CARLOS_SOCKET": "/elsewhere.sock", "CARLOS_DB": "x", "CARLOS_HOST": "y", "CARLOS_REGION": "z"}
	if r := runRootfsCheck(context.Background(), f.rt(), b, "/probe/carlos", f.out); r.failed {
		t.Fatalf("report = %q", r.lines)
	}
	for _, name := range []string{release.ProcessRelease, release.ProcessWeb, "jobs"} {
		if vars := envArgs(f.runOf(name)); !containsAll(vars, checks) {
			t.Errorf("%s: the check's four lost to --env: %q", name, vars)
		}
		for _, v := range envArgs(f.runOf(name)) {
			if strings.HasPrefix(v, "CARLOS_") && !slices.Contains(checks, v) {
				t.Errorf("%s: %q beat the check's value", name, v)
			}
		}
	}
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// Every refusal comes at the flag, before the runtime is asked for anything:
// through the binary, with a runtime stub that records each call it gets.
func TestShipCheckEnvRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, _ := rootfsRailsDir(t)
	bin, work := t.TempDir(), t.TempDir()
	logPath := filepath.Join(work, "log")
	stubRuntime(t, bin, "docker", fmt.Sprintf("echo \"$@\" >> '%s'\nexit 0\n", logPath))
	procs := filepath.Join(work, "processes.json")
	if err := os.WriteFile(procs, []byte(`{"web": {"command": ["bin/rails", "server"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("CARLOS_CONTAINER_RUNTIME", "")
	t.Setenv("TMPDIR", tmp)

	check := []string{"ship", "--rootfs", dir, "--processes", procs, "--check"}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no equals sign", append(slices.Clone(check), "--env", "SECRET_KEY_BASE"), "--env takes KEY=VALUE, and SECRET_KEY_BASE has no ="},
		{"empty argument", append(slices.Clone(check), "--env", ""), "--env takes KEY=VALUE, and  has no ="},
		{"empty KEY", append(slices.Clone(check), "--env", "=v"), "--env takes KEY=VALUE, and =v has no ="},
		{"bad one after a good one", append(slices.Clone(check), "--env", "A=b", "--env", "oops"), "--env takes KEY=VALUE, and oops has no ="},
		{"CARLOS_SOCKET", append(slices.Clone(check), "--env", "CARLOS_SOCKET=/x"), "--env cannot set CARLOS_SOCKET: the check sets it, as a box would"},
		{"CARLOS_DB", append(slices.Clone(check), "--env", "CARLOS_DB="), "--env cannot set CARLOS_DB: the check sets it, as a box would"},
		{"CARLOS_HOST", append(slices.Clone(check), "--env", "CARLOS_HOST=x=y"), "--env cannot set CARLOS_HOST: the check sets it, as a box would"},
		{"CARLOS_REGION", append(slices.Clone(check), "--env", "CARLOS_REGION=eu"), "--env cannot set CARLOS_REGION: the check sets it, as a box would"},
		{"without check, rootfs", []string{"ship", "--app", "shop", "--rootfs", dir, "--processes", procs, "--env", "A=b"}, "--env works only with --check"},
		{"without check, binary", []string{"ship", "--app", "shop", "--env", "A=b", "x"}, "--env works only with --check"},
		{"without check, a bad value too", []string{"ship", "--app", "shop", "--rootfs", dir, "--processes", procs, "--env", "oops"}, "--env works only with --check"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := run(c.args...)
			if err == nil {
				t.Fatalf("ship %q succeeded:\n%s", c.args, out)
			}
			if !strings.Contains(out, c.want+"\n") {
				t.Fatalf("ship %q does not say %q:\n%s", c.args, c.want, out)
			}
			if log, err := os.ReadFile(logPath); err == nil {
				t.Fatalf("the runtime was called:\n%s", log)
			}
		})
	}
	if files := rootfsStoredFiles(t, bucket); len(files) != 0 {
		t.Errorf("refused ships stored %v", files)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("a refusal left scratch: %v", left)
	}
	out, _ := run("ship", "-h")
	if want := "with --check, give every process a variable as KEY=VALUE, such as a placeholder secret. repeat it for more than one"; !strings.Contains(out, want) {
		t.Errorf("ship -h does not give --env's help:\n%s", out)
	}
	if want := "--check [--env KEY=VALUE ...]"; !strings.Contains(out+shipRootfsUsage, want) {
		t.Errorf("the usage does not end %q", want)
	}
}

// --env through the binary: the values reach the runtime as -e arguments
// of every process, and nowhere else.
func TestShipCheckEnvThroughTheBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, _ := versioningCLI(t)
	dir, _ := rootfsRailsDir(t)
	bin, work := t.TempDir(), t.TempDir()
	logPath := filepath.Join(work, "log")
	stubRuntime(t, bin, "docker", fmt.Sprintf(`log='%s'
work='%s'
echo "$@" >> "$log"
case "$1" in
info) env | LC_ALL=C sort > "$work/env-info"; echo aarch64 ;;
import) cat > /dev/null ;;
run) env | LC_ALL=C sort > "$work/env-run"
     prev=
     for a in "$@"; do
       if [ "$prev" = -e ]; then
         case "$a" in MULTI=*) printf '%%s' "${a#MULTI=}" > "$work/multi" ;; esac
       fi
       prev=$a
     done ;;
exec) echo '{"status":200,"after_ms":7}' ;;
wait) echo 0 ;;
inspect) echo '{"Running":true}' ;;
esac
exit 0
`, logPath, work))
	procs := filepath.Join(work, "processes.json")
	if err := os.WriteFile(procs, []byte(`{"web": {"command": ["bin/rails", "server"], "working_dir": "/rails"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(work, "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("CARLOS_CONTAINER_RUNTIME", "")
	t.Setenv("CARLOS_CHECK_PROBE", probe)
	t.Setenv("TMPDIR", t.TempDir())

	out, err := run("ship", "--rootfs", dir, "--processes", procs, "--check",
		"--env", "SECRET_KEY_BASE=x", "--env", "CARLOS_STORE_REGION=eu-west-1", "--env", "A=b=c",
		"--env", "REPEATED=first", "--env", "REPEATED=last", "--env", "MULTI=one\ntwo")
	if err != nil {
		t.Fatalf("ship --check --env: %v\n%s", err, out)
	}
	log, _ := os.ReadFile(logPath)
	for _, want := range []string{" -e SECRET_KEY_BASE=x ", " -e CARLOS_STORE_REGION=eu-west-1 ", " -e A=b=c ", " -e REPEATED=last "} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the runtime never saw %q:\n%s", want, log)
		}
	}
	if strings.Contains(string(log), "REPEATED=first") {
		t.Errorf("a repeated KEY kept its first value:\n%s", log)
	}
	if multi, err := os.ReadFile(filepath.Join(work, "multi")); err != nil || string(multi) != "one\ntwo" {
		t.Errorf("MULTI reached the runtime as %q (%v), want one argument with its newline", multi, err)
	}
	info, _ := os.ReadFile(filepath.Join(work, "env-info"))
	runEnv, _ := os.ReadFile(filepath.Join(work, "env-run"))
	if !bytes.Equal(info, runEnv) {
		t.Errorf("the runtime ran web in another environment:\ninfo:\n%s\nrun:\n%s", info, runEnv)
	}
	for _, name := range []string{"SECRET_KEY_BASE", "CARLOS_STORE_REGION"} {
		if bytes.Contains(runEnv, []byte(name+"=")) {
			t.Errorf("the runtime's own environment has %s", name)
		}
	}
}
