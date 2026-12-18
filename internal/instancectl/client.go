package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/carlosframework/platform/internal/demo"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/version"
)

// Deadlines per verb (design §5.3). A start or stop that exceeds its
// deadline is a failed wake or an unproven stop, never a hang: §6.7 puts
// one such call on a path that must not stall the activator. The seed's is
// long because a seed is allowed to be slow.
const (
	DeadlineControl = 30 * time.Second
	DeadlineSeed    = 150 * time.Second
	DeadlineSweep   = 60 * time.Second
	DeadlineReady   = 5 * time.Second

	// DeadlineCmdPoll bounds GET /cmd/{host}; the server answers within 30 s.
	DeadlineCmdPoll = 35 * time.Second
)

// Client is the agent's side of the control channel. It is plain HTTP over
// the unix socket at Path; unixdial's checks are for UPSTREAMS the edge
// proxies to, and this socket is the one path they refuse, so the client
// dials it directly.
type Client struct {
	expectedSandbox execsandbox.Effective

	Path string
	// Dial is the dialer; nil means net.Dialer. Tests do not need to override
	// it, but a caller composing several clients may.
	Dial func(ctx context.Context, path string) (net.Conn, error)
	// Build is the build this agent runs. Ready refuses a service whose
	// BuildHeader does not name it (#256); empty skips the comparison,
	// for tests that build a Client literal. NewClient sets version.Build.
	Build string
}

func NewClient(path string, expected ...execsandbox.Effective) *Client {
	mode := execsandbox.EffectiveSystemd
	if len(expected) != 0 {
		mode = expected[0]
	}
	return &Client{Path: path, Build: version.Build, expectedSandbox: mode}
}
func (c *Client) expectedMode() execsandbox.Effective {
	if c.expectedSandbox == "" {
		return execsandbox.EffectiveSystemd
	}
	return c.expectedSandbox
}

// StaleBuildError is Ready's answer to a control service running a build
// other than the agent's own: the service outlived a binary change and
// serves this release's units with the previous release's code (#256).
type StaleBuildError struct{ Running, Want string }

func (e *StaleBuildError) Error() string {
	if e.Running == "" {
		return fmt.Sprintf("instance control: carlos-instance-control.service is running an older build than this agent (%s); restart carlos-instance-control.service", e.Want)
	}
	return fmt.Sprintf("instance control: carlos-instance-control.service is running build %s, this agent is %s; restart carlos-instance-control.service", e.Running, e.Want)
}

// NotReadyError carries the probe verdict a 503 /ready returned.
type NotReadyError struct{ Report ProbeReport }

func (e *NotReadyError) Error() string {
	var fails []string
	for _, l := range e.Report.Lines {
		if l.Verdict != "ok" {
			fails = append(fails, l.Check+" "+l.Verdict+" "+l.Detail)
		}
	}
	if len(fails) == 0 {
		return "instance control: box not ready (no verdict yet)"
	}
	return "instance control: box not ready: " + strings.Join(fails, "; ")
}

// httpClient builds a fresh Transport per call rather than caching one on c.
// DisableKeepAlives is what makes that the right trade: a pooled idle
// connection nothing ever reuses (each call already builds its own client)
// would just sit open, leaking one file descriptor per call instead of
// closing when the response is read.
func (c *Client) httpClient() *http.Client {
	dial := c.Dial
	if dial == nil {
		dial = func(ctx context.Context, path string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}
	}
	return &http.Client{Transport: &http.Transport{
		DialContext:       func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx, c.Path) },
		DisableKeepAlives: true,
	}}
}

// do issues one verb with the given deadline and decodes a JSON body when
// there is one. A non-2xx answer becomes an error carrying the server's
// message; a dial failure names the socket so a forgotten enable reads as
// what it is from carlos logs.
func (c *Client) do(ctx context.Context, deadline time.Duration, method, path string, q url.Values, out any) (int, http.Header, error) {
	return c.doBody(ctx, deadline, method, path, q, nil, out)
}

// doBody is do with a request body (a rootfs cmd's argv).
func (c *Client) doBody(ctx context.Context, deadline time.Duration, method, path string, q url.Values, payload []byte, out any) (int, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	u := "http://control" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if payload != nil {
		rd = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("instance control socket %s: %w", c.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusServiceUnavailable && (path == "/ready" || path == RootfsReadyPath) {
		var r ProbeReport
		_ = json.Unmarshal(body, &r)
		return resp.StatusCode, resp.Header, &NotReadyError{Report: r}
	}
	// A 502 from /sweep still carries the units it did and didn't manage to
	// stop, so it is decoded into out here even though it is about to be
	// reported as an error too; the caller needs the partial list alongside
	// the failure, not instead of it.
	if out != nil && len(body) > 0 && (resp.StatusCode/100 == 2 || (resp.StatusCode == http.StatusBadGateway && path == "/sweep")) {
		if err := json.Unmarshal(body, out); err != nil {
			return resp.StatusCode, resp.Header, fmt.Errorf("instance control %s: %v", path, err)
		}
	}
	if resp.StatusCode == http.StatusConflict && string(body) == ErrMintFenced.Error()+"\n" {
		return resp.StatusCode, resp.Header, ErrMintFenced
	}
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, resp.Header, fmt.Errorf("instance control %s: %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return resp.StatusCode, resp.Header, nil
}

func hostRole(host string, role Role) url.Values {
	q := url.Values{"host": {host}}
	if role != "" {
		q.Set("role", string(role))
	}
	return q
}

// Start starts the run or sidecar unit for host with the memory tier and
// returns the invocation id the server read after the start.
func (c *Client) Start(ctx context.Context, host string, role Role, memoryMax int64) (StartResponse, error) {
	q := hostRole(host, role)
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	var out StartResponse
	if _, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/start", q, &out); err != nil {
		return StartResponse{}, err
	}
	return out, nil
}

// Seed runs the seed unit to completion and returns its retained result.
func (c *Client) Seed(ctx context.Context, host string, memoryMax int64) (SeedResponse, error) {
	return c.seedQuery(ctx, host, memoryMax, nil)
}

// SeedExe is Seed with the seed's executable named: the staged build the
// wake recorded (settings spec §4.2), which root validates and binds in
// place of the live link. A 403 is root's refusal, reported as
// ErrStagedExe: nothing was laid out or run.
func (c *Client) SeedExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (SeedResponse, error) {
	return c.seedQuery(ctx, host, memoryMax, &x)
}

func (c *Client) seedQuery(ctx context.Context, host string, memoryMax int64, x *StagedExe) (SeedResponse, error) {
	q := hostRole(host, "")
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	if x != nil {
		setStagedExe(q, *x)
	}
	var out SeedResponse
	status, _, err := c.do(ctx, DeadlineSeed, http.MethodPost, "/seed", q, &out)
	if err != nil && status == http.StatusForbidden && x != nil {
		return out, fmt.Errorf("%w: %v", ErrStagedExe, err)
	}
	return out, err
}

// setStagedExe puts x on a start or seed query.
func setStagedExe(q url.Values, x StagedExe) {
	q.Set("exe", x.Path)
	q.Set("version", x.Version)
	q.Set("digest", x.Digest)
}

func (c *Client) Stop(ctx context.Context, host string, role Role) error {
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/stop", hostRole(host, role), nil)
	return err
}

// Cmd starts host's cmd unit and returns its invocation (run spec §5.4).
func (c *Client) Cmd(ctx context.Context, host string, memoryMax int64) (StartResponse, error) {
	return c.cmdQuery(ctx, "/cmd", host, memoryMax, nil)
}

// CmdExe is Cmd with the executable named: the serving generation's staged
// build, which root validates and mounts in place of the live link, as for
// the legacy sidecar (zero-downtime spec §7.5). A 403 is root's refusal,
// reported as ErrStagedExe.
func (c *Client) CmdExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (StartResponse, error) {
	return c.cmdQuery(ctx, "/cmd", host, memoryMax, &x)
}

// TTY starts host's tty unit, one interactive session (rootfs apps design
// §5.10), and returns its invocation. It is Cmd on the tty role's unit.
func (c *Client) TTY(ctx context.Context, host string, memoryMax int64) (StartResponse, error) {
	return c.cmdQuery(ctx, "/tty", host, memoryMax, nil)
}

// TTYExe is CmdExe for a session: the staged build is laid out at the tty
// role's own sources (TTYExeApp, TTYExeLive). A 403 is ErrStagedExe.
func (c *Client) TTYExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (StartResponse, error) {
	return c.cmdQuery(ctx, "/tty", host, memoryMax, &x)
}

// cmdQuery is the binary start of a one-shot role: path is /cmd or /tty.
func (c *Client) cmdQuery(ctx context.Context, path, host string, memoryMax int64, x *StagedExe) (StartResponse, error) {
	q := hostRole(host, "")
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	if x != nil {
		q.Set("exe", x.Path)
		q.Set("version", x.Version)
		q.Set("digest", x.Digest)
	}
	var out StartResponse
	status, _, err := c.do(ctx, DeadlineControl, http.MethodPost, path, q, &out)
	if err != nil {
		if status == http.StatusForbidden && x != nil {
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStagedExe, err)
		}
		return StartResponse{}, err
	}
	return out, nil
}

// CmdStatus long-polls the named invocation of host's cmd unit.
func (c *Client) CmdStatus(ctx context.Context, host, invocation string) (CmdStatus, error) {
	return c.oneShotStatus(ctx, "/cmd/", host, invocation, false)
}

// TTYStatus long-polls the named invocation of host's tty unit.
func (c *Client) TTYStatus(ctx context.Context, host, invocation string) (CmdStatus, error) {
	return c.oneShotStatus(ctx, "/tty/", host, invocation, false)
}

// oneShotStatus is the long-poll of a one-shot role's unit: prefix is
// /cmd/ or /tty/, and rootfs picks the role's rootfs unit.
func (c *Client) oneShotStatus(ctx context.Context, prefix, host, invocation string, rootfs bool) (CmdStatus, error) {
	q := url.Values{"invocation": {invocation}}
	if rootfs {
		q.Set("runtime", runtimeRootfs)
	}
	var out CmdStatus
	_, _, err := c.do(ctx, DeadlineCmdPoll, http.MethodGet, prefix+url.PathEscape(host), q, &out)
	return out, err
}

func (c *Client) Reset(ctx context.Context, host string, role Role) error {
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/reset", hostRole(host, role), nil)
	return err
}

// genValues is the query of a generation verb: the run role and gen=<n>.
func genValues(host string, n uint64) url.Values {
	q := hostRole(host, RoleRun)
	q.Set("gen", strconv.FormatUint(n, 10))
	return q
}

// StartGen starts generation n's unit (zero-downtime spec §7.6) with its
// tier and returns the invocation id the server read after the start. A
// failure whose cleanup could not prove the unit gone wraps ErrGenUnproven.
func (c *Client) StartGen(ctx context.Context, host string, n uint64, memoryMax int64) (StartResponse, error) {
	return c.startUnitQuery(ctx, genValues(host, n), memoryMax, nil)
}

// StartGenExe is StartGen with the generation's executable named: the
// staged build root validates and mounts in place of the live link. A 403
// is root's refusal, reported as ErrStagedExe.
func (c *Client) StartGenExe(ctx context.Context, host string, n uint64, memoryMax int64, x StagedExe) (StartResponse, error) {
	return c.startUnitQuery(ctx, genValues(host, n), memoryMax, &x)
}

// StartExe is Start with the unit's executable named: a staged build root
// validates and mounts in place of the live link, for the original
// template's run unit (the build a cold wake recorded, settings spec §4.2)
// or the legacy sidecar. A 403 is root's refusal, reported as
// ErrStagedExe.
func (c *Client) StartExe(ctx context.Context, host string, role Role, memoryMax int64, x StagedExe) (StartResponse, error) {
	return c.startUnitQuery(ctx, hostRole(host, role), memoryMax, &x)
}

// StartSidecarExe is StartExe for the legacy sidecar role: the serving
// generation's staged build (zero-downtime spec §7.5).
func (c *Client) StartSidecarExe(ctx context.Context, host string, memoryMax int64, x StagedExe) (StartResponse, error) {
	return c.StartExe(ctx, host, RoleSidecar, memoryMax, x)
}

// startUnitQuery is /start for a generation or the sidecar, optionally with
// a staged executable. One place maps root's two distinct refusals: 403 is
// ErrStagedExe (nothing was mounted), and the generation verbs' unproven
// status is ErrGenUnproven.
func (c *Client) startUnitQuery(ctx context.Context, q url.Values, memoryMax int64, x *StagedExe) (StartResponse, error) {
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	if x != nil {
		setStagedExe(q, *x)
	}
	var out StartResponse
	status, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/start", q, &out)
	if err != nil {
		switch {
		case status == http.StatusForbidden && x != nil:
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStagedExe, err)
		case status == statusGenUnproven && q.Has("gen"):
			return StartResponse{}, fmt.Errorf("%w: %w", ErrGenUnproven, err)
		}
		return StartResponse{}, err
	}
	return out, nil
}

// StopGen stops generation n's unit only. kill kills it outright and
// returns once its cgroup is empty.
func (c *Client) StopGen(ctx context.Context, host string, n uint64, kill bool) error {
	q := genValues(host, n)
	if kill {
		q.Set("kill", "1")
	}
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/stop", q, nil)
	return err
}

func (c *Client) ResetGen(ctx context.Context, host string, n uint64) error {
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/reset", genValues(host, n), nil)
	return err
}

// Parent sets host's slice memory, the generation parent's backstop (spec
// §7.3): one tier, or two summed during an overlap.
func (c *Client) Parent(ctx context.Context, host string, memoryMax int64) error {
	q := url.Values{"host": {host}, "memory_max": {strconv.FormatInt(memoryMax, 10)}}
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/parent", q, nil)
	return err
}

// Size applies a size's CPU and IO shares to host's slice and returns
// root's read-back (#329, spec §5.4 rev 10). It never changes memory: a
// new size's memory lands at the host's next start. A refusal before any
// write (400, or 503 with host claims on, where there is no live change)
// wraps ErrSizeRefused; any other failure may have written the slice.
func (c *Client) Size(ctx context.Context, host, size string) (SizeReadBack, error) {
	return c.size(ctx, http.MethodPost, url.Values{"host": {host}, "size": {size}})
}

// ReadSize reads what host's slice holds now. Refusals wrap
// ErrSizeRefused, as Size's do.
func (c *Client) ReadSize(ctx context.Context, host string) (SizeReadBack, error) {
	return c.size(ctx, http.MethodGet, url.Values{"host": {host}})
}

func (c *Client) size(ctx context.Context, method string, q url.Values) (SizeReadBack, error) {
	var out SizeReadBack
	status, _, err := c.do(ctx, DeadlineControl, method, "/size", q, &out)
	if err != nil {
		switch status {
		case http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable:
			return SizeReadBack{}, fmt.Errorf("%w: %w", ErrSizeRefused, err)
		}
		return SizeReadBack{}, err
	}
	return out, nil
}

// Sweep stops every instance unit on the box (design §6.7). A 502 carries
// the units that were stopped and the ones that would not; both are
// returned with the error.
func (c *Client) Sweep(ctx context.Context) (SweepResponse, error) {
	var out SweepResponse
	status, _, err := c.do(ctx, DeadlineSweep, http.MethodPost, "/sweep", nil, &out)
	if err != nil && status == http.StatusBadGateway {
		return out, errors.Join(err, errors.New("some instance units would not stop"))
	}
	return out, err
}

// Ready requires a ready JSON report with this agent's effective sandbox mode
// and build. A missing or different mode is ErrMismatch; a 503 preserves the
// report in NotReadyError. A stale build remains StaleBuildError.
func (c *Client) Ready(ctx context.Context) error { return c.ready(ctx, "/ready", false) }

// ReadyRootfs is Ready for the rootfs verdict (GET /ready/rootfs): both
// probes passed on this boot, or a *NotReadyError carrying the rootfs
// report (rootfs apps plan 2).
func (c *Client) ReadyRootfs(ctx context.Context) error { return c.ready(ctx, RootfsReadyPath, false) }

// RootfsWorkerSlices reports whether the control service starts a capped
// worker in its own slice (process sizes, spec §6.3): the worker_slices
// capability of GET /ready/rootfs. The agent sends worker_memory_max only
// to a service that says so; one from before process sizes answers without
// the field, which is false. A box that is not ready still says what it
// can do; any other failure to read the answer is the error.
func (c *Client) RootfsWorkerSlices(ctx context.Context) (bool, error) {
	rep, err := c.readyReport(ctx, RootfsReadyPath, false)
	var notReady *NotReadyError
	if err != nil && !errors.As(err, &notReady) {
		return false, err
	}
	return rep.WorkerSlices, nil
}

// ReadyDemo requires the current root service to enforce demo box isolation.
func (c *Client) ReadyDemo(ctx context.Context) error { return c.ready(ctx, "/ready", true) }

func (c *Client) ready(ctx context.Context, path string, requireDemo bool) error {
	_, err := c.readyReport(ctx, path, requireDemo)
	return err
}
func (c *Client) readyReport(ctx context.Context, path string, requireDemo bool) (ProbeReport, error) {
	var rep ProbeReport
	_, hdr, err := c.do(ctx, DeadlineReady, http.MethodGet, path, nil, &rep)
	var nr *NotReadyError
	if errors.As(err, &nr) {
		rep = nr.Report
	} else if err != nil {
		return rep, err
	}
	if got := hdr.Get(BuildHeader); c.Build != "" && got != c.Build {
		return rep, &StaleBuildError{Running: got, Want: c.Build}
	}
	if rep.Sandbox != c.expectedMode() || rep.ExecSandbox != nil && rep.ExecSandbox.Effective != rep.Sandbox {
		return rep, execsandbox.ErrMismatch
	}
	if err != nil {
		return rep, err
	}
	if requireDemo && hdr.Get("Carlos-Demo-Box") != "1" {
		return rep, demo.ErrPolicy
	}
	if !rep.Ready {
		return rep, &NotReadyError{Report: rep}
	}
	return rep, nil
}
func (c *Client) SandboxStatus(ctx context.Context) (execsandbox.State, error) {
	rep, err := c.readyReport(ctx, "/ready", false)
	state := execsandbox.State{Effective: rep.Sandbox}
	if rep.ExecSandbox != nil {
		state = *rep.ExecSandbox
	}
	if err != nil {
		state.Ready = false
		if state.Blocked == "" {
			state.Blocked = err.Error()
		}
	}
	if rep.ExecSandbox == nil && err == nil {
		err = execsandbox.ErrMismatch
		state.Blocked = err.Error()
	}
	return state, err
}

// EdgeFence is the control service's edge fence state (#990), from its
// /ready answer whether or not the box is ready. Nil, with no error, from
// a control service too old to report it or one that has applied no deny
// yet.
func (c *Client) EdgeFence(ctx context.Context) (*EdgeFenceReport, error) {
	rep, err := c.readyReport(ctx, "/ready", false)
	var notReady *NotReadyError
	if err != nil && !errors.As(err, &notReady) {
		return nil, err
	}
	return rep.EdgeFence, nil
}

// Egress asks root to re-assert host's egress allow now (#328), after
// the agent changed the host's registry column. The request names only
// the host: root reads the addresses from its own source. A 502 carries
// root's error.
func (c *Client) Egress(ctx context.Context, host string) error {
	_, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/egress", url.Values{"host": {host}}, nil)
	return err
}

// EgressStatus reads every host's last egress report from root.
func (c *Client) EgressStatus(ctx context.Context) (EgressStatus, error) {
	var out EgressStatus
	_, _, err := c.do(ctx, DeadlineReady, http.MethodGet, "/egress", nil, &out)
	return out, err
}

// The rootfs verbs (rootfs apps plan 2). Every one carries runtime=rootfs;
// the launch verbs name the staged image and root resolves the command from
// its own staged manifest. A 403 is root's refusal before anything was laid
// out, reported as ErrStagedImage (preflight 1.8), so the agent can tell it
// from a start that failed.

// setStagedImage puts img on a rootfs launch query.
func setStagedImage(q url.Values, img StagedImage) {
	q.Set("runtime", runtimeRootfs)
	q.Set("image", img.Path)
	q.Set("version", img.Version)
	q.Set("digest", img.Digest)
	if img.Process != "" {
		q.Set("process", img.Process)
	}
}

// rootfsStopValues is the query of a rootfs termination verb: the role, the
// generation of a run role, the name of a worker, kill=1 for a generation
// or a one-shot unit killed outright, and runtime=rootfs.
func rootfsStopValues(host string, role Role, gen uint64, worker string, kill bool) url.Values {
	q := hostRole(host, role)
	q.Set("runtime", runtimeRootfs)
	if gen != 0 {
		q.Set("gen", strconv.FormatUint(gen, 10))
	}
	if worker != "" {
		q.Set("worker", worker)
	}
	if kill {
		q.Set("kill", "1")
	}
	return q
}

// StartRootfs starts the rootfs run unit of host (gen 0) or its generation
// gen from the staged image, whose Process is web.
func (c *Client) StartRootfs(ctx context.Context, host string, gen uint64, memoryMax int64, img StagedImage) (StartResponse, error) {
	q := hostRole(host, RoleRun)
	if gen != 0 {
		q.Set("gen", strconv.FormatUint(gen, 10))
	}
	return c.startRootfsQuery(ctx, q, memoryMax, img)
}

// StartRootfsWorker starts the named worker of host from the staged image,
// whose Process is the worker's name.
func (c *Client) StartRootfsWorker(ctx context.Context, host, name string, memoryMax int64, img StagedImage) (StartResponse, error) {
	q := hostRole(host, RoleWorker)
	q.Set("worker", name)
	return c.startRootfsQuery(ctx, q, memoryMax, img)
}

// StartRootfsWorkerSized is StartRootfsWorker for a worker with a process
// size (spec §6.3): workerMemoryMax, a fleet size, rides as
// worker_memory_max and root starts the worker in its own slice, named in
// the answer's Slice. Only for a control service that advertises the
// capability (RootfsWorkerSlices): an older one would ignore the
// parameter and start the worker in the copy's slice.
func (c *Client) StartRootfsWorkerSized(ctx context.Context, host, name string, memoryMax, workerMemoryMax int64, img StagedImage) (StartResponse, error) {
	q := hostRole(host, RoleWorker)
	q.Set("worker", name)
	q.Set("worker_memory_max", strconv.FormatInt(workerMemoryMax, 10))
	return c.startRootfsQuery(ctx, q, memoryMax, img)
}

// ErrStartRefused marks root's answers to a rootfs start that guarantee the
// unit was never started (final review I1): the request's shape (400), a
// box not ready for rootfs units or under claim control (503), a service
// without the rootfs units configured (501), no room on the disk (507), and
// the conflicts that end a start before systemctl start (409: a stop's
// fence, a request that ended while waiting for the unit's lock, or
// cancelled before the start was submitted). Root laid out nothing it kept
// and asked systemd nothing, so the agent treats such an answer as a
// refusal, never a failure of the build. A 403 is ErrStagedImage, the same
// kind with its own name; a 502 and a transport failure may follow a start
// and stay conservative.
var ErrStartRefused = errors.New("instance control refused the start before anything ran")

// startRefused reports whether an HTTP status is one root answers only
// before systemctl start.
func startRefused(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusConflict, http.StatusNotImplemented, http.StatusServiceUnavailable, http.StatusInsufficientStorage:
		return true
	}
	return false
}

func (c *Client) startRootfsQuery(ctx context.Context, q url.Values, memoryMax int64, img StagedImage) (StartResponse, error) {
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	setStagedImage(q, img)
	var out StartResponse
	status, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/start", q, &out)
	if err != nil {
		switch {
		case status == http.StatusForbidden:
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStagedImage, err)
		case startRefused(status):
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStartRefused, err)
		case status == statusGenUnproven && (q.Has("gen") || q.Has("worker")):
			// A generation or worker whose refused start could not be proven
			// stopped: its files are kept and the unit may live.
			return StartResponse{}, fmt.Errorf("%w: %w", ErrGenUnproven, err)
		}
		return StartResponse{}, err
	}
	return out, nil
}

// StopRootfs stops one rootfs unit of host: the run unit (gen 0), a
// generation, the named worker, or the cmd or tty unit. kill (a generation,
// or a one-shot role: the cmd or tty unit, Plan 6 Task 7a) kills the unit
// outright, as StopGen's does. A generation, a worker or a killed unit
// whose stop root could not prove (its cgroup still populated) keeps its
// files and answers ErrGenUnproven.
func (c *Client) StopRootfs(ctx context.Context, host string, role Role, gen uint64, worker string, kill bool) error {
	status, _, err := c.do(ctx, DeadlineControl, http.MethodPost, "/stop", rootfsStopValues(host, role, gen, worker, kill), nil)
	if err != nil && status == statusGenUnproven && (gen != 0 || worker != "" || kill) {
		return fmt.Errorf("%w: %w", ErrGenUnproven, err)
	}
	return err
}

// CmdRootfs starts host's rootfs cmd unit (run spec §5.4 for a rootfs
// row): img.Process names a declared process (release, or a worker for a
// one-off run), or img.Argv is an operator's command. It returns the new
// invocation. Root's answers given only before systemctl start are typed
// as startRootfsQuery types /start's (rootfs apps Plan 3 N1): a 403 is
// ErrStagedImage, and 400, 409, 501, 503 and 507 are ErrStartRefused.
// Anything else, a 502 and a transport failure included, may follow a
// start and stays plain.
func (c *Client) CmdRootfs(ctx context.Context, host string, memoryMax int64, img StagedImage) (StartResponse, error) {
	return c.oneShotRootfs(ctx, "/cmd", host, memoryMax, img)
}

// TTYRootfs starts host's rootfs tty unit, one interactive session, with
// /cmd's rootfs fields (D3): img.Process names a declared process (console
// for carlos console) or img.Argv is the command of carlos run -it, never
// both. Its errors are typed as CmdRootfs's.
func (c *Client) TTYRootfs(ctx context.Context, host string, memoryMax int64, img StagedImage) (StartResponse, error) {
	return c.oneShotRootfs(ctx, "/tty", host, memoryMax, img)
}

// oneShotRootfs is the rootfs start of a one-shot role: path is /cmd or
// /tty.
func (c *Client) oneShotRootfs(ctx context.Context, path, host string, memoryMax int64, img StagedImage) (StartResponse, error) {
	q := hostRole(host, "")
	q.Set("memory_max", strconv.FormatInt(memoryMax, 10))
	setStagedImage(q, img)
	var body []byte
	if len(img.Argv) > 0 {
		var err error
		if body, err = json.Marshal(struct {
			Argv []string `json:"argv"`
		}{img.Argv}); err != nil {
			return StartResponse{}, err
		}
	}
	var out StartResponse
	status, _, err := c.doBody(ctx, DeadlineControl, http.MethodPost, path, q, body, &out)
	if err != nil {
		switch {
		case status == http.StatusForbidden:
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStagedImage, err)
		case startRefused(status):
			return StartResponse{}, fmt.Errorf("%w: %v", ErrStartRefused, err)
		}
		return StartResponse{}, err
	}
	return out, nil
}

// CmdStatusRootfs is CmdStatus for the rootfs cmd unit.
func (c *Client) CmdStatusRootfs(ctx context.Context, host, invocation string) (CmdStatus, error) {
	return c.oneShotStatus(ctx, "/cmd/", host, invocation, true)
}

// TTYStatusRootfs is TTYStatus for the rootfs tty unit, as CmdStatusRootfs
// is for the rootfs cmd unit.
func (c *Client) TTYStatusRootfs(ctx context.Context, host, invocation string) (CmdStatus, error) {
	return c.oneShotStatus(ctx, "/tty/", host, invocation, true)
}
