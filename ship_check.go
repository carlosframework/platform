package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootfsimage"
)

// carlos ship --check (rootfs apps Plan 1 Task 11, spec §5.8): the built
// image run here with Docker or Podman the way a box runs it. It is a
// convenience, not a guarantee: a box adds its egress fence, its own limits
// and MemoryDenyWriteExecute, which no local runtime applies.

const (
	checkUID        = 65534
	checkInstanceID = "check"
	checkHost       = "shop.example.com"
	workerSettle    = 5 * time.Second
	checkLogLines   = 20
	// checkPrepareTimeout bounds the prepare container, which changes one
	// directory's owner and mode, even under emulation.
	checkPrepareTimeout = 60 * time.Second
)

// The instance's paths in every check container, as a box lays them out.
const (
	checkDataDir = "/data/instances/" + checkInstanceID
	checkRunDir  = "/run/carlos/instances/" + checkInstanceID
	checkSocket  = checkRunDir + "/app.sock"
	checkDB      = checkDataDir + "/" + checkHost + ".db"
)

// checkNoEmulation is an arm64 program this machine cannot run (RFS-1-C62).
const checkNoEmulation = "the arm64 image cannot run here. install emulation for arm64 (qemu and binfmt), or run the check on an arm64 machine"

// checkMemory is the rootfs tier's memory (deviation 9): memory and swap
// together, as the box's cgroup counts them.
var checkMemory = cgroup.TierChildren.MemoryMax

// checkPause waits d, or less when ctx ends first. A var so the tests do not
// wait out workerSettle.
var checkPause = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// checkReport is what the check said, line by line, and whether it failed.
type checkReport struct {
	lines  []string
	failed bool
}

// rootfsCheck is one run of the check: the runtime, the build, and every
// object it has asked the runtime to make, which cleanup removes.
type rootfsCheck struct {
	rt     containerRuntime
	b      *builtRootfs
	probe  string
	out    io.Writer
	report checkReport

	id, prefix string
	image      string
	volumes    []string // data, then run
	containers []string
}

// containerState is the part of a container's inspect State the check
// reads. Docker and Podman both name these fields so.
type containerState struct {
	Running   bool
	OOMKilled bool
	ExitCode  int
}

// checkProbeResult is the probe's one JSON line, either form.
type checkProbeResult struct {
	Status  int   `json:"status"`
	AfterMS int64 `json:"after_ms"`
	Ports   []int `json:"ports"`
}

// runRootfsCheck runs b's image with rt: a container that makes the data
// volume the check user's; release, if declared, to its end; then web, probed with the binary at probe; then each worker, after a
// healthy web. console is never started (spec §5.10). It writes each line
// of its report to out as it goes. Every container, volume and image it
// made is removed before it returns, on every path, and a removal that
// fails adds a line after the verdict. When ctx ends early the report is
// failed and has no verdict, though the cleanup may still add such a line.
func runRootfsCheck(ctx context.Context, rt containerRuntime, b *builtRootfs, probe string, out io.Writer) (r checkReport) {
	var raw [4]byte
	rand.Read(raw[:]) // never fails (crypto/rand, Go 1.24 on)
	c := &rootfsCheck{rt: rt, b: b, probe: probe, out: out}
	c.id = hex.EncodeToString(raw[:])
	c.prefix = "carlos-check-" + c.id
	// The cleanup's own lines (a removal that failed) are part of the report.
	defer func() {
		c.cleanup(ctx)
		r = c.report
	}()

	c.check(ctx)
	switch {
	case ctx.Err() != nil:
		c.report.failed = true
	case c.report.failed:
		c.say("the image failed the local check")
	default:
		c.say("the image passed the local check. a box also applies its egress fence and its own limits, so this is a convenience, not a guarantee")
	}
	return c.report
}

func (c *rootfsCheck) check(ctx context.Context) {
	mem := checkMemory
	c.say(fmt.Sprintf("checking the image with %s: read-only root, %s of memory, %d s for web to answer",
		c.rt.name, humanBytes(&mem), int(release.RootfsHealthTimeout/time.Second)))
	// R11: no local runtime applies MemoryDenyWriteExecute, so a JIT passes
	// here and stops on a box. A warning: the report does not fail on it.
	if !c.b.jit {
		if name, prog, ok := rootfsimage.JITProgram(c.b.tree, c.b.procs); ok {
			c.say(fmt.Sprintf("the %s process runs %s, which needs a JIT, and this release does not declare one. it passes here but stops at start on a box. ship it with --jit", name, prog))
		}
	}
	if !c.checkArch(ctx) || !c.makeImageAndVolumes(ctx) || !c.prepareData(ctx) {
		return
	}
	if _, ok := c.b.procs[release.ProcessRelease]; ok && !c.runRelease(ctx) {
		return
	}
	if !c.runWeb(ctx) {
		return
	}
	c.runWorkers(ctx)
}

// checkArch warns when this machine is not arm64 (RFS-1-C61).
func (c *rootfsCheck) checkArch(ctx context.Context) bool {
	format := "{{.Architecture}}"
	if c.rt.name == "podman" {
		format = "{{.Host.Arch}}"
	}
	out, err := c.rt.run(ctx, nil, "info", "--format", format)
	if err != nil {
		return c.runtimeFailed(ctx, "info", err)
	}
	if arch := strings.TrimSpace(string(out)); arch != "aarch64" && arch != "arm64" {
		c.say(fmt.Sprintf("this machine is %s, so the arm64 image runs under emulation and starts slower than on a box", arch))
	}
	return true
}

// makeImageAndVolumes imports the tree and makes the instance's two
// directories as volumes. The data volume is a plain local volume, so what
// release writes there (a migrated CARLOS_DB) is still there for web and
// the workers, as on a box's disk: Docker and Podman unmount a tmpfs
// volume, and so empty it, whenever no container holds it. It starts out
// root's; prepareData gives it to the check's user. The run volume holds
// only the socket, which web makes afresh, so it stays a tmpfs volume
// owned by the check's user. Each name is recorded before the runtime is
// asked, so a call cut short is cleaned up.
func (c *rootfsCheck) makeImageAndVolumes(ctx context.Context) bool {
	c.image = c.prefix + ":latest"
	if err := c.rt.importTree(ctx, c.b.tree, c.image); err != nil {
		return c.runtimeFailed(ctx, "import", err)
	}
	for _, v := range []struct {
		name string
		opts []string
	}{
		{c.prefix + "-data", nil},
		{c.prefix + "-run", []string{"--opt", "type=tmpfs", "--opt", "device=tmpfs",
			"--opt", fmt.Sprintf("o=uid=%d,gid=%d,mode=0700", checkUID, checkUID)}},
	} {
		if c.b.stateless && v.name == c.prefix+"-data" {
			continue
		}
		c.volumes = append(c.volumes, v.name)
		args := append([]string{"volume", "create", "--label", "carlos-check=" + c.id, "--driver", "local"}, v.opts...)
		if _, err := c.rt.run(ctx, nil, append(args, v.name)...); err != nil {
			return c.runtimeFailed(ctx, "volume create", err)
		}
	}
	return true
}

// prepareData makes the data volume's root the check user's, mode 0700, as
// a box makes an instance's directory, before any process runs. A
// container of its own runs the probe binary's __rootfs-check-prepare as
// root with CAP_CHOWN alone, no new privileges, no network, a read-only
// root, and nothing mounted but the data volume and the probe; the check
// waits for it to exit 0. It is recorded like every container, so the
// cleanup removes it.
func (c *rootfsCheck) prepareData(ctx context.Context) bool {
	if c.b.stateless {
		return true
	}
	// A process's container is <prefix>-<name>, and a worker may be named
	// prepare (release.ValidWorkerName). The helper's "_" is outside that
	// grammar, and inside the runtimes' container names
	// ([a-zA-Z0-9][a-zA-Z0-9_.-]*), so the two never meet. Volumes and the
	// image are named in namespaces of their own.
	ctr := c.prefix + "_prepare"
	args := []string{"run", "-d", "--name", ctr,
		"--read-only", "--network", "none",
		"--cap-drop", "ALL", "--cap-add", "CHOWN", "--security-opt", "no-new-privileges",
		"--platform", "linux/arm64", "--user", "0:0",
		"-v", c.volumeMount(0, checkDataDir),
		"-v", c.probe + ":" + checkProbeMount + ":ro",
		"--entrypoint", checkProbeMount,
		"--label", "carlos-check=" + c.id,
		c.image,
		"__rootfs-check-prepare", "--dir", checkDataDir, "--uid", strconv.Itoa(checkUID),
	}
	if !c.launch(ctx, ctr, args) {
		return false
	}
	code, _, err := c.waitExit(ctx, ctr, checkPrepareTimeout)
	if err != nil {
		return c.runtimeFailed(ctx, "wait", err)
	}
	if code == 0 {
		return true
	}
	logs := c.logs(ctx, ctr)
	if execFormatError(logs...) {
		return c.fail(checkNoEmulation)
	}
	c.runtimeFailed(ctx, "run", fmt.Errorf("__rootfs-check-prepare exited with status %d", code))
	c.sayLogs(logs)
	return false
}

// volumeMount is the -v value that mounts the check's volume i at path,
// with nocopy, which Docker and Podman both take for a named volume.
// Without it both fill an empty volume from the image's directory at path
// each time a container starts, the directory's owner and mode included:
// an image holding an empty /data/instances/check would hand the prepared
// data volume back to root when release or web started, and the run
// volume, a tmpfs volume emptied whenever no container holds it, would be
// re-owned the same way at every start. Every mount of either says nocopy.
func (c *rootfsCheck) volumeMount(i int, path string) string {
	return c.volumes[i] + ":" + path + ":nocopy"
}

// processVars is process name's environment in the check: its own env,
// then --env's values, then the instance's CARLOS_* values (validation keeps CARLOS_ names out of
// a process's env). There is no CARLOS_CONTROL_SOCKET or CARLOS_PURGE:
// nothing serves them here.
func (c *rootfsCheck) processVars(name string) map[string]string {
	vars := maps.Clone(c.b.procs[name].Env)
	if vars == nil {
		vars = map[string]string{}
	}
	// --env refuses the four names below, so none can clash; setting them
	// last keeps it so whatever reaches here.
	maps.Copy(vars, c.b.checkEnv)
	vars["CARLOS_SOCKET"] = checkSocket
	if c.b.stateless {
		delete(vars, "CARLOS_DB")
	} else {
		vars["CARLOS_DB"] = checkDB
	}
	vars["CARLOS_HOST"] = checkHost
	vars["CARLOS_REGION"] = "local"
	return vars
}

// runArgs is the run argv of process name in container ctr: a box's launch
// contract (spec §5.2) as a local runtime can give it. Each variable goes on
// argv whole, as -e KEY=VALUE: one argv element carries a newline intact,
// nothing is written to a file, and the runtime CLI's own environment gets
// no release or image variable (an image's LD_PRELOAD or a declared
// HTTP_PROXY would otherwise be the CLI's too). A process's env is plain
// values, not secrets (spec §5.2), so showing them on a command line is
// acceptable.
func (c *rootfsCheck) runArgs(ctr, name string) []string {
	p := c.b.procs[name]
	wd := p.WorkingDir
	if wd == "" {
		wd = "/"
	}
	mem := strconv.FormatInt(checkMemory, 10)
	user := fmt.Sprintf("%d:%d", checkUID, checkUID)
	args := []string{"run", "-d", "--name", ctr,
		"--read-only", "--tmpfs", "/tmp",
		"--memory", mem, "--memory-swap", mem,
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--platform", "linux/arm64", "--user", user,
	}
	if c.b.stateless {
		args = append(args, "-v", c.volumeMount(0, checkRunDir))
	} else {
		args = append(args, "-v", c.volumeMount(0, checkDataDir), "-v", c.volumeMount(1, checkRunDir))
	}
	args = append(args, "-v", c.probe+":"+checkProbeMount+":ro")
	vars := c.processVars(name)
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		args = append(args, "-e", k+"="+vars[k])
	}
	args = append(args,
		"-w", wd,
		"--entrypoint", p.Command[0],
		"--label", "carlos-check="+c.id,
		c.image,
	)
	return append(args, p.Command[1:]...)
}

// start runs process name detached and answers its container.
func (c *rootfsCheck) start(ctx context.Context, name string) (string, bool) {
	ctr := c.prefix + "-" + name
	return ctr, c.launch(ctx, ctr, c.runArgs(ctr, name))
}

// launch records container ctr, then asks the runtime to run args, which
// name it. A run the runtime refused is reported: an arm64 program this
// machine cannot run is RFS-1-C62.
func (c *rootfsCheck) launch(ctx context.Context, ctr string, args []string) bool {
	c.containers = append(c.containers, ctr)
	if _, err := c.rt.run(ctx, nil, args...); err != nil {
		if ctx.Err() == nil && execFormatError(err.Error()) {
			return c.fail(checkNoEmulation)
		}
		return c.runtimeFailed(ctx, "run", err)
	}
	return true
}

// waitExit waits up to timeout for ctr to exit and answers its status.
// timedOut says the wait ran out of time rather than ctx ending.
func (c *rootfsCheck) waitExit(ctx context.Context, ctr string, timeout time.Duration) (code int, timedOut bool, err error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	out, err := c.rt.run(wctx, nil, "wait", ctr)
	timedOut = wctx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		return 0, timedOut, err
	}
	code, err = strconv.Atoi(lastLine(string(out)))
	if err != nil {
		return 0, false, fmt.Errorf("%q is not an exit status", strings.TrimSpace(string(out)))
	}
	return code, false, nil
}

// runRelease runs release to its end, under its timeout. A failure stops
// the check: a box would not start web either.
func (c *rootfsCheck) runRelease(ctx context.Context) bool {
	began := time.Now()
	ctr, ok := c.start(ctx, release.ProcessRelease)
	if !ok {
		return false
	}
	timeout := time.Duration(release.DefaultReleaseTimeoutSec) * time.Second
	if s := c.b.procs[release.ProcessRelease].TimeoutSec; s > 0 {
		timeout = time.Duration(s) * time.Second
	}
	code, timedOut, err := c.waitExit(ctx, ctr, timeout)
	if err != nil {
		if timedOut {
			return c.fail(fmt.Sprintf("release did not finish within %s", checkDuration(timeout)))
		}
		return c.runtimeFailed(ctx, "wait", err)
	}
	if code == 0 {
		c.say(fmt.Sprintf("release finished in %s", checkDuration(time.Since(began))))
		return true
	}
	logs := c.logs(ctx, ctr)
	if execFormatError(logs...) {
		return c.fail(checkNoEmulation)
	}
	c.fail(fmt.Sprintf("release exited with status %d. its last lines:", code))
	c.sayLogs(logs)
	return false
}

// runWeb starts web and probes GET / on its socket from inside it.
func (c *rootfsCheck) runWeb(ctx context.Context) bool {
	ctr, ok := c.start(ctx, release.ProcessWeb)
	if !ok {
		return false
	}
	// The probe ends itself at its timeout; the margin bounds a runtime
	// that never returns.
	pctx, cancel := context.WithTimeout(ctx, release.RootfsHealthTimeout+30*time.Second)
	out, perr := c.rt.run(pctx, nil, "exec", ctr, checkProbeMount, "__rootfs-check-probe",
		"--socket", checkSocket, "--timeout", fmt.Sprintf("%ds", int(release.RootfsHealthTimeout/time.Second)))
	cancel()
	if ctx.Err() != nil {
		return false
	}
	var res checkProbeResult
	parsed := json.Unmarshal([]byte(lastLine(string(out))), &res) == nil
	if perr == nil && parsed {
		c.say(fmt.Sprintf("web answered GET / with %d after %s", res.Status, checkDuration(time.Duration(res.AfterMS)*time.Millisecond)))
		return true
	}

	st, err := c.inspect(ctx, ctr)
	if err != nil {
		return c.runtimeFailed(ctx, "inspect", err)
	}
	logs := c.logs(ctx, ctr)
	probeSaid := string(out)
	if perr != nil {
		probeSaid += "\n" + perr.Error()
	}
	switch {
	case execFormatError(probeSaid) || !st.Running && execFormatError(logs...):
		return c.fail(checkNoEmulation)
	case st.OOMKilled || !st.Running:
		return c.exited(release.ProcessWeb, st, logs)
	case !parsed:
		// The runtime could not run the probe at all, or what it ran is
		// not the probe (CARLOS_CHECK_PROBE naming another program).
		if perr == nil {
			perr = fmt.Errorf("the probe answered %q", strings.TrimSpace(string(out)))
		}
		return c.runtimeFailed(ctx, "exec", perr)
	case len(res.Ports) > 0:
		ports := make([]string, len(res.Ports))
		for i, p := range res.Ports {
			ports[i] = strconv.Itoa(p)
		}
		return c.fail(fmt.Sprintf("web listens on port %s instead of the socket. serve HTTP on the unix socket at CARLOS_SOCKET", strings.Join(ports, ", ")))
	case res.Status >= 500:
		return c.fail(fmt.Sprintf("web answered GET / with %d. health needs an answer below 500", res.Status))
	default:
		return c.fail(fmt.Sprintf("web did not answer GET / on CARLOS_SOCKET within %s", checkDuration(release.RootfsHealthTimeout)))
	}
}

// runWorkers starts each worker, in name order, waits workerSettle, and
// reports each as running or as why it stopped.
func (c *rootfsCheck) runWorkers(ctx context.Context) {
	var workers, ctrs []string
	for _, name := range slices.Sorted(maps.Keys(c.b.procs)) {
		switch name {
		case release.ProcessWeb, release.ProcessRelease, release.ProcessConsole:
			continue
		}
		ctr, ok := c.start(ctx, name)
		if !ok {
			return
		}
		workers, ctrs = append(workers, name), append(ctrs, ctr)
	}
	if len(workers) == 0 {
		return
	}
	if checkPause(ctx, workerSettle) != nil {
		return
	}
	for i, name := range workers {
		st, err := c.inspect(ctx, ctrs[i])
		if err != nil {
			c.runtimeFailed(ctx, "inspect", err)
			return
		}
		if st.Running && !st.OOMKilled {
			c.say(fmt.Sprintf("%s is still running after %s", name, checkDuration(workerSettle)))
			continue
		}
		c.exited(name, st, c.logs(ctx, ctrs[i]))
	}
}

// exited reports a process that stopped: out of memory (RFS-1-C71), a
// write to the read-only root (RFS-1-C72), or its status and last lines
// (RFS-1-C70).
func (c *rootfsCheck) exited(name string, st containerState, logs []string) bool {
	mem := checkMemory
	switch {
	case st.OOMKilled:
		return c.fail(fmt.Sprintf("%s ran out of memory. a rootfs instance's tier allows %s", name, humanBytes(&mem)))
	case slices.ContainsFunc(logs, func(l string) bool { return strings.Contains(l, "Read-only file system") }):
		return c.fail(fmt.Sprintf("%s tried to write outside its instance directory. the root is read-only, so write under %s or /tmp", name, checkDataDir))
	}
	c.fail(fmt.Sprintf("%s exited with status %d. its last lines:", name, st.ExitCode))
	c.sayLogs(logs)
	return false
}

func (c *rootfsCheck) inspect(ctx context.Context, ctr string) (containerState, error) {
	var st containerState
	out, err := c.rt.run(ctx, nil, "inspect", "--format", "{{json .State}}", ctr)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal([]byte(lastLine(string(out))), &st)
}

// logs is the container's last checkLogLines lines, both streams (the
// runner joins them for logs), or none when the runtime cannot give them.
func (c *rootfsCheck) logs(ctx context.Context, ctr string) []string {
	out, err := c.rt.run(ctx, nil, "logs", "--tail", strconv.Itoa(checkLogLines), ctr)
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimRight(string(out), "\r\n"), "\n") {
		lines = append(lines, strings.TrimRight(l, "\r"))
	}
	if len(lines) > checkLogLines {
		lines = lines[len(lines)-checkLogLines:]
	}
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}

// cleanup removes, on every path, everything the check asked the runtime to
// make: containers, then volumes, then the image. It runs under its own
// bound, not ctx, so a Ctrl-C still cleans up. A removal that fails is
// reported in the runtime's words, unless the runtime says the object does
// not exist (a call cut short may never have made it); what is left carries
// the carlos-check label, or the image's carlos-check- name, to find it by.
func (c *rootfsCheck) cleanup(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var removals [][]string
	for _, ctr := range c.containers {
		removals = append(removals, []string{"rm", "-f", ctr})
	}
	for _, v := range c.volumes {
		removals = append(removals, []string{"volume", "rm", v})
	}
	if c.image != "" {
		removals = append(removals, []string{"rmi", c.image})
	}
	for _, args := range removals {
		if _, err := c.rt.run(ctx, nil, args...); err != nil && !notFoundError(err) {
			c.say(fmt.Sprintf("%s %s: %v", c.rt.name, strings.Join(args, " "), err))
		}
	}
}

// notFoundError reports whether a runtime's refusal says the object itself
// does not exist: docker's "No such container", "no such volume", "No such
// image" and "No such object", podman's "no such container", "no such
// volume", "no container with name" and "image not known". It names the
// objects, so a runtime that cannot be reached ("dial unix ...: no such file
// or directory", "no such host") is still reported.
func notFoundError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, s := range []string{"no such container", "no such volume", "no such image", "no such object", "no container with name", "image not known"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func (c *rootfsCheck) say(line string) {
	c.report.lines = append(c.report.lines, line)
	fmt.Fprintln(c.out, line)
}

// fail reports line and fails the check. It answers false, so a step can
// return it.
func (c *rootfsCheck) fail(line string) bool {
	c.say(line)
	c.report.failed = true
	return false
}

func (c *rootfsCheck) sayLogs(logs []string) {
	for _, l := range logs {
		c.say("  " + l)
	}
}

// runtimeFailed reports a runtime call that failed, in the runtime's own
// words (a diagnostic, not a sentence of ours), and fails the check. When
// ctx has ended the failure is the stop itself and nothing is said.
func (c *rootfsCheck) runtimeFailed(ctx context.Context, verb string, err error) bool {
	c.report.failed = true
	if ctx.Err() == nil {
		c.say(fmt.Sprintf("%s %s: %v", c.rt.name, verb, err))
	}
	return false
}

// execFormatError reports whether any of texts carries the kernel's refusal
// of a program for another architecture (ENOEXEC), in any case: runc writes
// "exec format error", crun "Exec format error".
func execFormatError(texts ...string) bool {
	return slices.ContainsFunc(texts, func(s string) bool { return strings.Contains(strings.ToLower(s), "exec format error") })
}

// checkDuration is d for the report: tenths of a second under ten seconds,
// whole seconds above.
func checkDuration(d time.Duration) string {
	if d < 10*time.Second {
		return fmt.Sprintf("%.1f s", d.Seconds())
	}
	return fmt.Sprintf("%d s", int(d/time.Second))
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
