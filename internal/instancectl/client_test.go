package instancectl

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// newClient serves a Server on a real unix socket with the given fake
// systemctl and returns the agent-side Client for it.
func newClient(t *testing.T, ctl *fakeCtl, configure ...func(*Server)) (*Server, *Client) {
	t.Helper()
	s, sock := serveOnSocket(t, ctl, configure...)
	return s, NewClient(sock)
}

func TestClientStartCarriesTierAndReturnsInvocation(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{binaryPostStartShow: binaryPostStartAnswer("inv1")}}
	_, c := newClient(t, ctl)
	inv, err := c.Start(context.Background(), "h.example.com", RoleRun, 536870912)
	if err != nil || inv.InvocationID != "inv1" || inv.Unit != UnitName(RoleRun, "h.example.com") || inv.Sandbox != "systemd" {
		t.Fatalf("Start = %q, %v", inv, err)
	}
	if !strings.Contains(ctl.joined(), "MemoryMax=536870912") {
		t.Errorf("tier not sent: %s", ctl.joined())
	}
	if !strings.Contains(ctl.joined(), "start "+UnitName(RoleRun, "h.example.com")) {
		t.Errorf("run unit not started: %s", ctl.joined())
	}
}

func TestClientSeedStopResetSweep(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p InvocationID,Result,ExecMainStatus,ExecMainCode": "InvocationID=s1\nResult=success\nExecMainStatus=0\nExecMainCode=exited\nMemoryDenyWriteExecute=yes\n",
		mdweShow: "yes\n",
	}}
	_, c := newClient(t, ctl)
	res, err := c.Seed(context.Background(), "h.example.com", 536870912)
	if err != nil || res.Result != "success" || res.InvocationID != "s1" || res.Status != "0" || res.Code != "exited" || res.Unit != UnitName(RoleSeed, "h.example.com") || res.Sandbox != "systemd" {
		t.Fatalf("Seed = %+v, %v", res, err)
	}
	if err := c.Stop(context.Background(), "h.example.com", RoleSidecar); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if !strings.Contains(ctl.joined(), "stop "+UnitName(RoleSidecar, "h.example.com")) {
		t.Errorf("sidecar unit not stopped: %s", ctl.joined())
	}
	if err := c.Reset(context.Background(), "h.example.com", RoleRun); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	sw, err := c.Sweep(context.Background())
	if err != nil || len(sw.Units) != 0 || len(sw.Failed) != 0 {
		t.Fatalf("Sweep = %+v, %v", sw, err)
	}
}

func TestClientReadyIsNilOn204AndCarriesTheReportOn503(t *testing.T) {
	ctl := &fakeCtl{}
	s, c := newClient(t, ctl)
	// Before the first probe the server answers 503 with one line saying
	// so; the client surfaces it as a NotReadyError whose message names
	// the failing line.
	err := c.Ready(context.Background())
	var nr *NotReadyError
	if !errors.As(err, &nr) || len(nr.Report.Lines) != 1 || nr.Report.Lines[0].Check != "probe" {
		t.Fatalf("Ready before a probe = %v", err)
	}
	if !strings.Contains(err.Error(), "not yet run") {
		t.Errorf("message = %q", err.Error())
	}
	b, _ := json.Marshal(ProbeReport{Ready: true, Lines: []VerdictLine{{Check: "pid1", Verdict: "ok"}}})
	if err := os.WriteFile(s.ProbeOut, b, 0o644); err != nil {
		t.Fatal(err)
	}
	s.RunProbe(context.Background())
	if err := c.Ready(context.Background()); err != nil {
		t.Fatalf("Ready after a passing probe: %v", err)
	}
}

func TestClientSurfacesTheServersMessageOnA502(t *testing.T) {
	ctl := &fakeCtl{fail: map[string]error{"start": errors.New("boom")}}
	_, c := newClient(t, ctl)
	_, err := c.Start(context.Background(), "h.example.com", RoleRun, 536870912)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "/start") {
		t.Fatalf("Start error = %v, want the server's message and the verb", err)
	}
}

func TestClientSweepReturnsThePartialListWithTheError(t *testing.T) {
	// One unit is listed, its stop fails, and the server answers 502 with
	// the partial result; the client returns both.
	unit := UnitName(RoleRun, "h.example.com")
	ctl := &fakeCtl{
		answers: map[string]string{
			"list-units": unit + " loaded active running carlos instance\n",
		},
		fail: map[string]error{"stop": errors.New("would not stop")},
	}
	_, c := newClient(t, ctl)
	sw, err := c.Sweep(context.Background())
	if err == nil {
		t.Fatalf("Sweep = %+v, want an error", sw)
	}
	if _, listed := sw.Failed[unit]; !listed {
		t.Errorf("Failed = %+v, want %s", sw.Failed, unit)
	}
}

func TestClientRefusesWhenTheSocketIsAbsent(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "absent.sock"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := c.Ready(ctx); err == nil || !strings.Contains(err.Error(), "instance control socket") {
		t.Fatalf("absent socket: %v", err)
	}
}

// The agent side of #256: a 204 from a service that reports another build,
// or none at all (a release before the header), is not ready. Both are
// the service carlos system apply or the roll script left running across
// a binary change, and the error names the restart.
func TestClientReadyRefusesAControlServiceOfAnotherBuild(t *testing.T) {
	ctl := &fakeCtl{}
	s, c := newClient(t, ctl, func(s *Server) { s.Build = "" })
	b, _ := json.Marshal(ProbeReport{Ready: true, Lines: []VerdictLine{{Check: "pid1", Verdict: "ok"}}})
	if err := os.WriteFile(s.ProbeOut, b, 0o644); err != nil {
		t.Fatal(err)
	}
	s.RunProbe(context.Background())
	c.Build = "new1234"
	err := c.Ready(context.Background())
	var stale *StaleBuildError
	if !errors.As(err, &stale) || stale.Running != "" || !strings.Contains(err.Error(), "older build") || !strings.Contains(err.Error(), "restart carlos-instance-control.service") {
		t.Fatalf("no header: Ready = %v", err)
	}
	s.Build = "old5678"
	err = c.Ready(context.Background())
	if !errors.As(err, &stale) || stale.Running != "old5678" || !strings.Contains(err.Error(), "running build old5678, this agent is new1234") {
		t.Fatalf("other build: Ready = %v", err)
	}
	s.Build = "new1234"
	if err := c.Ready(context.Background()); err != nil {
		t.Fatalf("same build: Ready = %v", err)
	}
	// A client with no build of its own (a test's literal) does not judge.
	c.Build = ""
	s.Build = ""
	if err := c.Ready(context.Background()); err != nil {
		t.Fatalf("unjudged: Ready = %v", err)
	}
	// NewClient judges with this process's own build.
	if NewClient(c.Path).Build == "" {
		t.Fatal("NewClient left Build empty; production would never check")
	}
}

func TestClientEgressVerbs(t *testing.T) {
	ectl := newEgressCtl()
	e := newEgressAsserter(ectl, staticSource(EgressPolicy{Allow: []string{"10.0.5.20"}}, nil))
	_, c := newClient(t, &fakeCtl{}, func(s *Server) { s.Egress = e })
	ctx := context.Background()

	st, err := c.EgressStatus(ctx)
	if err != nil || st.Hosts == nil || len(st.Hosts) != 0 {
		t.Fatalf("EgressStatus before any assert = %+v, %v", st, err)
	}
	if err := c.Egress(ctx, "shop-a.example.com"); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if got := ectl.sets(); len(got) != 1 || !strings.HasSuffix(got[0], "IPAddressAllow=10.0.5.20/32") {
		t.Fatalf("set-property calls = %q", got)
	}
	st, err = c.EgressStatus(ctx)
	if err != nil {
		t.Fatalf("EgressStatus: %v", err)
	}
	if got := st.Hosts["shop-a.example.com"]; len(got.Allowed) != 1 || got.Allowed[0] != "10.0.5.20" || got.State != "" {
		t.Fatalf("EgressStatus = %+v", st)
	}

	if err := c.Egress(ctx, "../x"); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("Egress(bad host) = %v, want a 400", err)
	}
	ectl.ignore = true
	ectl.setHeld(SliceName("shop-a.example.com"), "")
	if err := c.Egress(ctx, "shop-a.example.com"); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("Egress(write does not hold) = %v, want a 502", err)
	}
	st, err = c.EgressStatus(ctx)
	if err != nil || st.Hosts["shop-a.example.com"].State != EgressFailing {
		t.Fatalf("EgressStatus after a failed write = %+v, %v", st, err)
	}
}

// Size and ReadSize: a refusal before any write (400 shape, 409, 503 with
// host claims on) wraps ErrSizeRefused; a 502 (systemd failed, the slice may
// be written) does not.
func TestClientSizeMapsRefusalsToErrSizeRefused(t *testing.T) {
	ctx := context.Background()
	ok := sizeCtl("MemoryMax=536870912\nCPUQuotaPerSecUSec=2s\nCPUWeight=100\nIOWeight=100\n")
	_, c := newClient(t, ok)
	rb, err := c.Size(ctx, sizeHost, "large")
	if want := (SizeReadBack{SliceMemoryMax: 536870912, CPUQuotaPercent: 200, CPUWeight: 100, IOWeight: 100}); err != nil || !reflect.DeepEqual(rb, want) {
		t.Fatalf("Size = %+v, %v; want %+v", rb, err, want)
	}
	if want := "set-property --runtime " + sizeSlice + " CPUWeight=100 CPUQuota=200% IOWeight=100\n" + sizeReadBack; ok.joined() != want {
		t.Errorf("Size calls =\n%s\nwant\n%s", ok.joined(), want)
	}
	if rb, err := c.ReadSize(ctx, sizeHost); err != nil || rb.CPUQuotaPercent != 200 {
		t.Fatalf("ReadSize = %+v, %v", rb, err)
	}

	// No root handler answers /size with 409 today, but the client's
	// contract keeps it a refusal: a synthetic socket answers 409.
	conflict := filepath.Join(t.TempDir(), "c.sock")
	ln, err := net.Listen("unix", conflict)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "conflict", http.StatusConflict)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	c409 := NewClient(conflict)

	_, claimed := newClient(t, sizeCtl(""), func(s *Server) {
		s.ClaimStop = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	})
	failing := sizeCtl("")
	failing.fail = map[string]error{"set-property": errSizeWrite, "show -p MemoryMax -p": errSizeWrite}
	_, cf := newClient(t, failing)

	for name, tc := range map[string]struct {
		err     func() error
		refused bool
	}{
		"Size 400":     {func() error { _, err := c.Size(ctx, sizeHost, "huge"); return err }, true},
		"ReadSize 400": {func() error { _, err := c.ReadSize(ctx, "../etc"); return err }, true},
		"Size 409":     {func() error { _, err := c409.Size(ctx, sizeHost, "large"); return err }, true},
		"ReadSize 409": {func() error { _, err := c409.ReadSize(ctx, sizeHost); return err }, true},
		"Size 503":     {func() error { _, err := claimed.Size(ctx, sizeHost, "large"); return err }, true},
		"ReadSize 503": {func() error { _, err := claimed.ReadSize(ctx, sizeHost); return err }, true},
		"Size 502":     {func() error { _, err := cf.Size(ctx, sizeHost, "large"); return err }, false},
		"ReadSize 502": {func() error { _, err := cf.ReadSize(ctx, sizeHost); return err }, false},
	} {
		err := tc.err()
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if errors.Is(err, ErrSizeRefused) != tc.refused {
			t.Errorf("%s: %v; errors.Is(ErrSizeRefused) = %v, want %v", name, err, !tc.refused, tc.refused)
		}
	}
}

func TestClientDemoReadyRequiresCurrentRootMode(t *testing.T) {
	s, c := newClient(t, &fakeCtl{})
	s.mu.Lock()
	s.probed = true
	s.report = ProbeReport{Ready: true}
	s.mu.Unlock()
	s.Build = "this-build"
	c.Build = "this-build"
	if err := c.ReadyDemo(t.Context()); err == nil {
		t.Fatal("ordinary root accepted")
	}
	s.DemoBox = true
	if err := c.ReadyDemo(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.DemoBox = false
	if err := c.ReadyDemo(t.Context()); err == nil {
		t.Fatal("root mode change was cached")
	}
	s.DemoBox = true
	s.Build = "old-build"
	var stale *StaleBuildError
	if err := c.ReadyDemo(t.Context()); !errors.As(err, &stale) {
		t.Fatalf("stale demo root: %v", err)
	}
	s.Build = "this-build"
	s.mu.Lock()
	s.report = ProbeReport{}
	s.mu.Unlock()
	if err := c.ReadyDemo(t.Context()); err == nil {
		t.Fatal("unready demo root accepted")
	}
}
