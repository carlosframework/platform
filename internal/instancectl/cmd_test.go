package instancectl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// set changes one answer under the fake's lock, for a test whose unit
// moves on while a handler polls.
func (f *fakeCtl) set(prefix, out string) {
	f.mu.Lock()
	f.answers[prefix] = out
	f.mu.Unlock()
}

const cmdShowAll = "show -p InvocationID,ActiveState,SubState,Result,ExecMainStatus,ExecMainCode"

func fastCmd(s *Server) {
	s.cmdPollEvery = 5 * time.Millisecond
	s.cmdWaitBound = 300 * time.Millisecond
	s.cmdStartBound = 300 * time.Millisecond
}

func TestCmdStartsWithoutBlockingAndAnswersTheNewInvocation(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
		mdweShow:                       "yes\n",
	}}
	ctl.onStart = func() { ctl.set("show -p InvocationID --value", "new\n") }
	_, c := newServer(t, ctl, fastCmd)
	resp := post(t, c, "/cmd?host=h.example.com&memory_max=536870912")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var out StartResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.InvocationID != "new" {
		t.Fatalf("response %+v, %v", out, err)
	}
	calls := ctl.joined()
	for _, want := range []string{"set-property --runtime carlos-instances-h.example.com.slice", "start --no-block carlos-instance-cmd@h.example.com.service"} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "stop ") {
		t.Errorf("a started command was stopped:\n%s", calls)
	}
}

func TestCmdRefusesAUnitStillLoaded(t *testing.T) {
	for _, state := range []string{"active", "activating", "deactivating"} {
		ctl := &fakeCtl{answers: map[string]string{"show -p ActiveState --value": state + "\n"}}
		_, c := newServer(t, ctl, fastCmd)
		resp := post(t, c, "/cmd?host=h.example.com&memory_max=536870912")
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("%s: status %d, want 409", state, resp.StatusCode)
		}
		if strings.Contains(ctl.joined(), "start ") {
			t.Errorf("%s: a loaded unit was started again:\n%s", state, ctl.joined())
		}
		if strings.Contains(ctl.joined(), "stop ") {
			t.Errorf("%s: a loaded unit was stopped:\n%s", state, ctl.joined())
		}
	}
}

func TestCmdConcurrentStartsForOneHostAreOneStartAndOneRefusal(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
		mdweShow:                       "yes\n",
	}}
	// The start loads the unit and gives it a new invocation, as systemd does.
	ctl.onStart = func() {
		ctl.set("show -p ActiveState --value", "active\n")
		ctl.set("show -p InvocationID --value", "new\n")
	}
	_, c := newServer(t, ctl, fastCmd)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = post(t, c, "/cmd?host=h.example.com&memory_max=536870912").StatusCode
		}()
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, code := range codes {
		switch code {
		case 200:
			ok++
		case http.StatusConflict:
			conflict++
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("statuses %v, want one 200 and one 409", codes)
	}
	if strings.Contains(ctl.joined(), "stop ") {
		t.Errorf("the started unit was stopped:\n%s", ctl.joined())
	}
}

func TestCmdResetsAFailedUnitBeforeTheStart(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "failed\n",
		"show -p InvocationID --value": "old\n",
		mdweShow:                       "yes\n",
	}}
	ctl.onStart = func() { ctl.set("show -p InvocationID --value", "new\n") }
	_, c := newServer(t, ctl, fastCmd)
	if resp := post(t, c, "/cmd?host=h.example.com&memory_max=536870912"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	calls := ctl.joined()
	if r, s := strings.Index(calls, "reset-failed carlos-instance-cmd@"), strings.Index(calls, "start --no-block"); r < 0 || s < 0 || r > s {
		t.Errorf("reset-failed must come before the start:\n%s", calls)
	}
}

func TestCmdStopsAUnitThatNeverReportsAnInvocation(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
	}}
	_, c := newServer(t, ctl, fastCmd)
	if resp := post(t, c, "/cmd?host=h.example.com&memory_max=536870912"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", resp.StatusCode)
	}
	if !strings.Contains(ctl.joined(), "stop carlos-instance-cmd@h.example.com.service") {
		t.Errorf("the unit was not stopped:\n%s", ctl.joined())
	}
}

func getStatus(t *testing.T, c *http.Client, path string) CmdStatus {
	t.Helper()
	resp, err := c.Get("http://unix" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: status %d", path, resp.StatusCode)
	}
	var st CmdStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestCmdStatusLongPollsUntilDone(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		cmdShowAll: "InvocationID=inv1\nActiveState=activating\nSubState=start\nResult=success\nExecMainStatus=0\nExecMainCode=0\n",
	}}
	_, c := newServer(t, ctl, fastCmd)
	go func() {
		time.Sleep(50 * time.Millisecond)
		ctl.set(cmdShowAll, "InvocationID=inv1\nActiveState=active\nSubState=exited\nResult=success\nExecMainStatus=3\nExecMainCode=1\n")
	}()
	st := getStatus(t, c, "/cmd/h.example.com?invocation=inv1")
	if st.State != CmdDone || st.Status != "3" || st.Code != "1" || st.InvocationID != "inv1" {
		t.Fatalf("status = %+v", st)
	}
}

func TestCmdStatusAnswersRunningAtTheBound(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		cmdShowAll: "InvocationID=inv1\nActiveState=activating\nSubState=start\nResult=success\nExecMainStatus=0\nExecMainCode=0\n",
	}}
	_, c := newServer(t, ctl, fastCmd)
	start := time.Now()
	if st := getStatus(t, c, "/cmd/h.example.com?invocation=inv1"); st.State != CmdRunning {
		t.Fatalf("status = %+v", st)
	}
	if took := time.Since(start); took < 250*time.Millisecond {
		t.Errorf("answered running after %s, before the bound", took)
	}
}

func TestCmdStatusDoneCoversFailedAndInactive(t *testing.T) {
	for _, show := range []string{
		"InvocationID=inv1\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=1\nExecMainCode=1\n",
		"InvocationID=inv1\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=1\n",
	} {
		ctl := &fakeCtl{answers: map[string]string{cmdShowAll: show}}
		_, c := newServer(t, ctl, fastCmd)
		if st := getStatus(t, c, "/cmd/h.example.com?invocation=inv1"); st.State != CmdDone {
			t.Errorf("%q: state %s, want done", show, st.State)
		}
	}
}

func TestCmdStatusIsGoneForAnotherInvocation(t *testing.T) {
	for _, show := range []string{
		"InvocationID=inv2\nActiveState=active\nSubState=exited\nResult=success\nExecMainStatus=0\nExecMainCode=1\n",
		"InvocationID=\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=0\nExecMainCode=0\n",
	} {
		ctl := &fakeCtl{answers: map[string]string{cmdShowAll: show}}
		_, c := newServer(t, ctl, fastCmd)
		if st := getStatus(t, c, "/cmd/h.example.com?invocation=inv1"); st.State != CmdGone {
			t.Errorf("%q: state %s, want gone", show, st.State)
		}
	}
}

func TestCmdRoutesRefuseWithClaimControlArmed(t *testing.T) {
	called := false
	s := &Server{ClaimStop: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), Systemctl: func(context.Context, ...string) (string, error) { called = true; return "", nil }}
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/cmd?host=app.example&memory_max=536870912", nil),
		httptest.NewRequest(http.MethodGet, "/cmd/app.example?invocation=x", nil),
	} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status %d", req.Method, req.URL, w.Code)
		}
	}
	if called {
		t.Fatal("a cmd route reached systemctl with claim control armed")
	}
}

func TestClientCmdAndCmdStatus(t *testing.T) {
	ctl := &fakeCtl{answers: map[string]string{
		"show -p ActiveState --value":  "inactive\n",
		"show -p InvocationID --value": "old\n",
		mdweShow:                       "yes\n",
		cmdShowAll:                     "InvocationID=new\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=2\nExecMainCode=1\n",
	}}
	ctl.onStart = func() { ctl.set("show -p InvocationID --value", "new\n") }
	_, cl := newClient(t, ctl, fastCmd)
	inv, err := cl.Cmd(context.Background(), "h.example.com", 536870912)
	if err != nil || inv.InvocationID != "new" {
		t.Fatalf("Cmd = %q, %v", inv, err)
	}
	st, err := cl.CmdStatus(context.Background(), "h.example.com", inv.InvocationID)
	if err != nil || st.State != CmdDone || st.Status != "2" {
		t.Fatalf("CmdStatus = %+v, %v", st, err)
	}
}

// unitModel is a small systemd for the binary one-shot tests, keyed by
// unit: a start gives the unit a new invocation and makes it active, a
// stop makes it inactive. Explicit fakeCtl answers still win.
type unitModel struct {
	ctl    *fakeCtl
	mu     sync.Mutex
	seq    int
	inv    map[string]string
	active map[string]bool
}

func newUnitModel(ctl *fakeCtl) *unitModel {
	m := &unitModel{ctl: ctl, inv: map[string]string{}, active: map[string]bool{}}
	ctl.mu.Lock()
	if ctl.answers == nil {
		ctl.answers = map[string]string{}
	}
	ctl.dynamic = m.run
	ctl.mu.Unlock()
	return m
}

func (m *unitModel) run(args []string) (string, bool) {
	line := strings.Join(args, " ")
	if m.ctl.hasAnswer(line) {
		return "", false
	}
	unit := args[len(args)-1]
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case args[0] == "start":
		m.seq++
		m.inv[unit] = "inv" + strings.Repeat("x", m.seq)
		m.active[unit] = true
		return "", true
	case args[0] == "stop":
		m.active[unit] = false
		return "", true
	case strings.HasPrefix(line, "show -p InvocationID --value "):
		return m.inv[unit] + "\n", true
	case strings.HasPrefix(line, binaryPostStartShow+" "):
		// A run or sidecar start's check after the start (#405 Task 4).
		return binaryPostStartAnswer(m.inv[unit]), true
	case strings.HasPrefix(line, mdweShow+" "):
		// A one-shot start's check once its invocation appears (#405 Task 4).
		return "yes\n", true
	case strings.HasPrefix(line, "show -p ActiveState --value "):
		if m.active[unit] {
			return "active\n", true
		}
		return "inactive\n", true
	}
	return "", false
}

func (m *unitModel) setActive(unit string, active bool) {
	m.mu.Lock()
	m.active[unit] = active
	m.mu.Unlock()
}

const (
	ttyUnit = "carlos-instance-tty@h.example.com.service"
	cmdUnit = "carlos-instance-cmd@h.example.com.service"
)

func TestTTYStartsTheTTYUnitInTheInstanceSlice(t *testing.T) {
	ctl := &fakeCtl{}
	newUnitModel(ctl)
	_, c := newServer(t, ctl, fastCmd)
	resp := post(t, c, "/tty?host=h.example.com&memory_max=536870912")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var out StartResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || out.InvocationID == "" {
		t.Fatalf("response %+v, %v", out, err)
	}
	calls := ctl.joined()
	for _, want := range []string{"set-property --runtime carlos-instances-h.example.com.slice", "start --no-block " + ttyUnit} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "carlos-instance-cmd@") {
		t.Errorf("a tty start touched the cmd unit:\n%s", calls)
	}
	if s, p := strings.Index(calls, "set-property"), strings.Index(calls, "start --no-block"); s < 0 || p < s {
		t.Errorf("the cold slice's tier must come before the start:\n%s", calls)
	}
	// A failed tty unit is reset first, as a failed cmd unit is.
	ctl2 := &fakeCtl{}
	newUnitModel(ctl2)
	ctl2.set("show -p ActiveState --value "+ttyUnit, "failed\n")
	_, c2 := newServer(t, ctl2, fastCmd)
	if resp := post(t, c2, "/tty?host=h.example.com&memory_max=536870912"); resp.StatusCode != 200 {
		t.Fatalf("failed unit: status %d", resp.StatusCode)
	}
	calls = ctl2.joined()
	if r, s := strings.Index(calls, "reset-failed "+ttyUnit), strings.Index(calls, "start --no-block "+ttyUnit); r < 0 || s < 0 || r > s {
		t.Errorf("reset-failed of the tty unit must come before its start:\n%s", calls)
	}
}

func TestTTYLeavesAPopulatedSliceAlone(t *testing.T) {
	ctl := &fakeCtl{}
	newUnitModel(ctl)
	s, c := newServer(t, ctl, fastCmd)
	ev := filepath.Join(s.CgroupRoot, parentSlices, SliceName("h.example.com"), "cgroup.events")
	if err := os.MkdirAll(filepath.Dir(ev), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ev, []byte("populated 1\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if resp := post(t, c, "/tty?host=h.example.com&memory_max=536870912"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if calls := ctl.joined(); strings.Contains(calls, "set-property") || !strings.Contains(calls, "start --no-block "+ttyUnit) {
		t.Errorf("a session on an awake instance must start inside its slice and leave the limit alone:\n%s", calls)
	}
}

func TestTTYAndCmdRunSideBySide(t *testing.T) {
	ctl := &fakeCtl{}
	m := newUnitModel(ctl)
	_, c := newServer(t, ctl, fastCmd)
	m.setActive(cmdUnit, true)
	if resp := post(t, c, "/tty?host=h.example.com&memory_max=536870912"); resp.StatusCode != 200 {
		t.Fatalf("tty beside an active cmd: status %d", resp.StatusCode)
	}
	if strings.Contains(ctl.joined(), "stop ") {
		t.Errorf("a tty start stopped something:\n%s", ctl.joined())
	}
	// The tty unit is active now: a second session is refused, never
	// restarted, and the cmd unit's own start still goes.
	clearCalls(ctl)
	if resp := post(t, c, "/tty?host=h.example.com&memory_max=536870912"); resp.StatusCode != http.StatusConflict {
		t.Errorf("tty while tty is active: status %d, want 409", resp.StatusCode)
	}
	if calls := ctl.joined(); strings.Contains(calls, "start ") || strings.Contains(calls, "stop ") {
		t.Errorf("a refused tty start reached start or stop:\n%s", calls)
	}
	m.setActive(cmdUnit, false)
	if resp := post(t, c, "/cmd?host=h.example.com&memory_max=536870912"); resp.StatusCode != 200 {
		t.Errorf("cmd beside an active tty: status %d", resp.StatusCode)
	}
	if !strings.Contains(ctl.joined(), "start --no-block "+cmdUnit) {
		t.Errorf("the cmd start did not start the cmd unit:\n%s", ctl.joined())
	}
}

// PF-7: the start locks are keyed by role and host. A cmd start held
// mid-flight does not hold up a session's start on the same host; two
// session starts for one host serialize, so the second reads the first's
// unit loaded and is refused.
func TestTTYAndCmdLocksAreSeparate(t *testing.T) {
	ctl := &fakeCtl{}
	newUnitModel(ctl)
	_, c := newServer(t, ctl, fastCmd)
	entered, release := holdStart(t, ctl)
	cmdDone := make(chan int, 1)
	go func() { cmdDone <- post(t, c, "/cmd?host=h.example.com&memory_max=536870912").StatusCode }()
	awaitEntered(t, entered)
	ttyDone := make(chan int, 1)
	go func() { ttyDone <- post(t, c, "/tty?host=h.example.com&memory_max=536870912").StatusCode }()
	select {
	case code := <-ttyDone:
		if code != 200 {
			t.Errorf("tty beside a held cmd start: status %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a tty start waited behind a cmd start's lock")
	}
	release()
	if code := <-cmdDone; code != 200 {
		t.Errorf("the held cmd start: status %d", code)
	}

	ctl = &fakeCtl{}
	newUnitModel(ctl)
	_, c = newServer(t, ctl, fastCmd)
	entered, release = holdStart(t, ctl)
	first := make(chan int, 1)
	go func() { first <- post(t, c, "/tty?host=h.example.com&memory_max=536870912").StatusCode }()
	awaitEntered(t, entered)
	mark := len(strings.Split(ctl.joined(), "\n"))
	second := make(chan int, 1)
	go func() { second <- post(t, c, "/tty?host=h.example.com&memory_max=536870912").StatusCode }()
	time.Sleep(150 * time.Millisecond)
	if later := strings.Split(ctl.joined(), "\n")[mark:]; len(later) > 0 {
		t.Errorf("a second session start ran while the first held the lock: %v", later)
	}
	select {
	case code := <-second:
		t.Fatalf("the second session start answered %d before the first finished", code)
	default:
	}
	release()
	if code := <-first; code != 200 {
		t.Errorf("first session start: %d", code)
	}
	if code := <-second; code != http.StatusConflict {
		t.Errorf("second session start: %d, want 409", code)
	}
}

func TestTTYStatusLongPoll(t *testing.T) {
	fields := cmdShowAll + " "
	ctl := &fakeCtl{answers: map[string]string{
		fields + ttyUnit: "InvocationID=inv1\nActiveState=activating\nSubState=start\nResult=success\nExecMainStatus=0\nExecMainCode=0\n",
		fields + cmdUnit: "InvocationID=inv1\nActiveState=inactive\nSubState=dead\nResult=success\nExecMainStatus=9\nExecMainCode=1\n",
	}}
	_, c := newServer(t, ctl, fastCmd)
	// Running at the bound.
	if st := getStatus(t, c, "/tty/h.example.com?invocation=inv1"); st.State != CmdRunning {
		t.Fatalf("running: %+v", st)
	}
	// Done when the tty unit finishes (never the cmd unit's answer).
	go func() {
		time.Sleep(50 * time.Millisecond)
		ctl.set(fields+ttyUnit, "InvocationID=inv1\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=3\nExecMainCode=1\n")
	}()
	if st := getStatus(t, c, "/tty/h.example.com?invocation=inv1&role=tty"); st.State != CmdDone || st.Status != "3" {
		t.Fatalf("done: %+v", st)
	}
	// Gone for another invocation.
	if st := getStatus(t, c, "/tty/h.example.com?invocation=inv2"); st.State != CmdGone {
		t.Fatalf("gone: %+v", st)
	}
	if strings.Contains(ctl.joined(), cmdUnit) {
		t.Errorf("the tty poll showed the cmd unit:\n%s", ctl.joined())
	}
	// Each poll is its own role's: a role field naming another role is a
	// 400 before any unit is shown, on both routes.
	for _, path := range []string{"/tty/h.example.com?invocation=inv1&role=cmd", "/cmd/h.example.com?invocation=inv1&role=tty"} {
		clearCalls(ctl)
		resp, err := c.Get("http://unix" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET %s: status %d, want 400", path, resp.StatusCode)
		}
		if strings.Contains(ctl.joined(), "show") {
			t.Errorf("GET %s showed a unit:\n%s", path, ctl.joined())
		}
	}
}

func TestTTYRefusedWithClaimControlArmed(t *testing.T) {
	called := false
	s := &Server{ClaimStop: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), Systemctl: func(context.Context, ...string) (string, error) { called = true; return "", nil }}
	for _, req := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/tty?host=app.example&memory_max=536870912", nil),
		httptest.NewRequest(http.MethodGet, "/tty/app.example?invocation=x", nil),
	} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s: status %d", req.Method, req.URL, w.Code)
		}
	}
	if called {
		t.Fatal("a tty route reached systemctl with claim control armed")
	}
}

// The binary stop and reset take the tty role (PF-27) and name its unit.
func TestTTYStopAndResetNameTheTTYUnit(t *testing.T) {
	ctl := &fakeCtl{}
	newUnitModel(ctl)
	_, c := newServer(t, ctl, fastCmd)
	for _, verb := range []string{"/stop", "/reset"} {
		if resp := post(t, c, verb+"?host=h.example.com&role=tty"); resp.StatusCode != http.StatusNoContent {
			t.Errorf("%s role=tty: status %d", verb, resp.StatusCode)
		}
	}
	calls := ctl.joined()
	for _, want := range []string{"stop " + ttyUnit, "reset-failed " + ttyUnit} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, cmdUnit) {
		t.Errorf("a tty stop or reset named the cmd unit:\n%s", calls)
	}
}

func TestClientTTYAndTTYStatus(t *testing.T) {
	ctl := &fakeCtl{}
	newUnitModel(ctl)
	_, cl := newClient(t, ctl, fastCmd)
	inv, err := cl.TTY(context.Background(), "h.example.com", 536870912)
	if err != nil || inv.InvocationID == "" {
		t.Fatalf("TTY = %q, %v", inv, err)
	}
	if !strings.Contains(ctl.joined(), "start --no-block "+ttyUnit) {
		t.Fatalf("TTY did not start the tty unit:\n%s", ctl.joined())
	}
	ctl.set(cmdShowAll+" "+ttyUnit, "InvocationID="+inv.InvocationID+"\nActiveState=failed\nSubState=failed\nResult=exit-code\nExecMainStatus=2\nExecMainCode=1\n")
	st, err := cl.TTYStatus(context.Background(), "h.example.com", inv.InvocationID)
	if err != nil || st.State != CmdDone || st.Status != "2" {
		t.Fatalf("TTYStatus = %+v, %v", st, err)
	}
	if st, err := cl.CmdStatus(context.Background(), "h.example.com", inv.InvocationID); err != nil || st.State != CmdGone {
		t.Fatalf("CmdStatus of a tty invocation = %+v, %v, want gone", st, err)
	}
}

// awaitEntered waits for a held start to reach systemctl start, and fails
// the test rather than hang when it never does.
func awaitEntered(t *testing.T, entered <-chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the held start never reached systemctl start")
	}
}

// holdStart holds the next systemctl start until release is called: entered
// closes when a start reaches it. The release also runs at cleanup, before
// the server's, so a failing test never leaves a handler held.
func holdStart(t *testing.T, ctl *fakeCtl) (<-chan struct{}, func()) {
	t.Helper()
	entered, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(held) }) }
	ctl.mu.Lock()
	ctl.before = map[string]func(){"start": func() { close(entered); <-held }}
	ctl.mu.Unlock()
	t.Cleanup(release)
	return entered, release
}

// clearCalls forgets the calls recorded so far (fakeCtl.reset is linux-only).
func clearCalls(ctl *fakeCtl) {
	ctl.mu.Lock()
	ctl.calls = nil
	ctl.mu.Unlock()
}
