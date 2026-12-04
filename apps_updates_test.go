package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/updatewords"
)

func parsed(t *testing.T, args ...string) (*flag.FlagSet, *string, *string, *string, *string) {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	c := fs.String("instance-control", "", "")
	u := fs.String("default-updates", "", "")
	ch := fs.String("default-channel", "", "")
	m := fs.String("default-major", "", "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs, c, u, ch, m
}

func TestUpdatePolicyRequestSendsOnlyWhatWasGiven(t *testing.T) {
	fs, c, u, ch, m := parsed(t, "--default-updates", "manual")
	req, err := updatePolicyRequest(fs, *c, *u, *ch, *m)
	if err != nil || !reflect.DeepEqual(req, updatePolicyReq{"default_updates": "manual"}) {
		t.Fatalf("req = %v, %v", req, err)
	}
	fs, c, u, ch, m = parsed(t, "--instance-control", "updates,pin", "--default-major", "")
	req, err = updatePolicyRequest(fs, *c, *u, *ch, *m)
	if err != nil || !reflect.DeepEqual(req, updatePolicyReq{"instance_control": []string{"updates", "pin"}, "default_major": nil}) {
		t.Fatalf("req = %v, %v", req, err)
	}
	fs, c, u, ch, m = parsed(t, "--default-major", "2")
	req, _ = updatePolicyRequest(fs, *c, *u, *ch, *m)
	if req["default_major"] != 2 {
		t.Fatalf("major = %v", req["default_major"])
	}
	for _, bad := range []string{"two", "-1", "1.5"} {
		fs, c, u, ch, m = parsed(t, "--default-major", bad)
		_, err := updatePolicyRequest(fs, *c, *u, *ch, *m)
		if err == nil || err.Error() != updatewords.Text("settings.cli.bad-major-flag") {
			t.Fatalf("--default-major %q: err = %v", bad, err)
		}
	}
	fs, c, u, ch, m = parsed(t)
	if req, _ := updatePolicyRequest(fs, *c, *u, *ch, *m); req != nil {
		t.Fatalf("no flags, yet a request: %v", req)
	}
}

// An empty --instance-control clears: it goes out as JSON null, which the
// console reads as "keep them all for the app".
func TestUpdatePolicyRequestEmptyControlIsNull(t *testing.T) {
	fs, c, u, ch, m := parsed(t, "--instance-control", " , ", "--default-updates", "", "--default-channel", "beta")
	req, err := updatePolicyRequest(fs, *c, *u, *ch, *m)
	if err != nil {
		t.Fatal(err)
	}
	want := updatePolicyReq{"instance_control": []string(nil), "default_updates": "", "default_channel": "beta"}
	if !reflect.DeepEqual(req, want) {
		t.Fatalf("req = %#v", req)
	}
}

func TestAPISessionSetUpdatePolicyWireShape(t *testing.T) {
	var method, path, body string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"instance_control":["updates","pin"],"default_updates":"manual","default_channel":"stable","default_major":2}`)
	}))
	defer ts.Close()
	got, err := newTestSession(ts.URL).setUpdatePolicy(context.Background(), apiAcct{Seg: "bab"}, "shop",
		updatePolicyReq{"default_updates": "manual", "default_major": 2})
	two := 2
	want := apiUpdatePolicy{InstanceControl: []string{"updates", "pin"}, DefaultUpdates: "manual", DefaultChannel: "stable", DefaultMajor: &two}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("setUpdatePolicy = %+v, %v", got, err)
	}
	if method != http.MethodPut || path != "/api/cli/apps/bab/shop/updates" || body != `{"default_major":2,"default_updates":"manual"}` {
		t.Fatalf("sent %s %s %s", method, path, body)
	}
}

func TestAPISessionSetUpdatePolicyNullsOnTheWire(t *testing.T) {
	var body string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		io.WriteString(w, `{"instance_control":[],"default_updates":"","default_channel":"stable","default_major":null}`)
	}))
	defer ts.Close()
	got, err := newTestSession(ts.URL).setUpdatePolicy(context.Background(), apiAcct{Seg: "bab"}, "shop",
		updatePolicyReq{"instance_control": []string(nil), "default_major": nil})
	if err != nil || got.DefaultMajor != nil || len(got.InstanceControl) != 0 {
		t.Fatalf("setUpdatePolicy = %+v, %v", got, err)
	}
	if body != `{"default_major":null,"instance_control":null}` {
		t.Fatalf("sent %s", body)
	}
}

func TestAPISessionSetUpdatePolicyErrorVerbatim(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"the console says no, in its own words"}`)
	}))
	defer ts.Close()
	_, err := newTestSession(ts.URL).setUpdatePolicy(context.Background(), apiAcct{Seg: "bab"}, "shop", updatePolicyReq{"default_channel": ""})
	if err == nil || err.Error() != "the console says no, in its own words" {
		t.Fatalf("err = %v", err)
	}
}

// doorLog is a console that records which doors were called, in order.
type doorLog struct {
	mu    sync.Mutex
	calls []string
}

func (d *doorLog) add(s string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, s)
}

func (d *doorLog) got() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

func appsSetConsole(t *testing.T, d *doorLog) *apiSession {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.add(r.Method + " " + r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/swap"):
			io.WriteString(w, `{"swap":"hold","swap_concurrency":2}`)
		case strings.HasSuffix(r.URL.Path, "/interactive"):
			b, _ := io.ReadAll(r.Body)
			w.Write(b)
		case strings.HasSuffix(r.URL.Path, "/updates"):
			io.WriteString(w, `{"instance_control":["updates","pin"],"default_updates":"manual","default_channel":"stable","default_major":3}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL)
}

func TestAppsSetRunPolicyFlagsOnlyCallOnlyTheUpdatesDoor(t *testing.T) {
	out := captureStdout(t)
	var d doorLog
	policy := updatePolicyReq{"default_updates": "manual"}
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bab"}, "shop", nil, policy, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PUT /api/cli/apps/bab/shop/updates"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v", d.got())
	}
	want := fmt.Sprintf(updatewords.Text("settings.cli.apps-set-policy-done")+"\n", "shop", "updates, pin", "manual", "stable", "3")
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
}

func TestAppsSetRunSwapFlagsOnlyCallOnlyTheSwapDoor(t *testing.T) {
	out := captureStdout(t)
	var d doorLog
	hold := "hold"
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bab"}, "shop", &swapPolicyReq{Swap: &hold}, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PUT /api/cli/apps/bab/shop/swap"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v", d.got())
	}
	if want := fmt.Sprintf(appsSetDone+"\n", "shop", "hold", 2); !strings.HasPrefix(out.String(), want) || strings.Contains(out.String(), "default updates") {
		t.Fatalf("stdout = %q", out.String())
	}
}

func TestAppsSetRunBothCallSwapThenUpdates(t *testing.T) {
	out := captureStdout(t)
	var d doorLog
	hold := "hold"
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bab"}, "shop",
		&swapPolicyReq{Swap: &hold}, updatePolicyReq{"default_major": 3}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PUT /api/cli/apps/bab/shop/swap", "PUT /api/cli/apps/bab/shop/updates"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v", d.got())
	}
	swapLine := fmt.Sprintf(appsSetDone+"\n", "shop", "hold", 2)
	policyLine := fmt.Sprintf(updatewords.Text("settings.cli.apps-set-policy-done")+"\n", "shop", "updates, pin", "manual", "stable", "3")
	if !strings.HasPrefix(out.String(), swapLine) || !strings.HasSuffix(out.String(), policyLine) {
		t.Fatalf("stdout = %q", out.String())
	}
}

// A refused swap stops the run: the policy door is not tried after it.
func TestAppsSetRunSwapFailureSkipsPolicy(t *testing.T) {
	var d doorLog
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.add(r.Method + " " + r.URL.Path)
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"no"}`)
	}))
	defer ts.Close()
	hold := "hold"
	err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop",
		&swapPolicyReq{Swap: &hold}, updatePolicyReq{"default_major": 3}, nil, nil, nil)
	if err == nil || err.Error() != fmt.Sprintf(appsSetError, errors.New("no")) {
		t.Fatalf("err = %v", err)
	}
	if len(d.got()) != 1 {
		t.Fatalf("doors = %v", d.got())
	}
}

func TestAppsSetRunPolicyFailureCarriesTheConsoleWords(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"the console says no"}`)
	}))
	defer ts.Close()
	err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", nil, updatePolicyReq{"default_channel": ""}, nil, nil, nil)
	if err == nil || err.Error() != "apps set: the console says no" {
		t.Fatalf("err = %v", err)
	}
}

func TestAppsSetRunNothingToSet(t *testing.T) {
	var d doorLog
	err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bab"}, "shop", nil, nil, nil, nil, nil)
	if err == nil || err.Error() != appsSetNothing {
		t.Fatalf("err = %v", err)
	}
	if len(d.got()) != 0 {
		t.Fatalf("a request went out: %v", d.got())
	}
}

// Astra r1 triage: an app with no default updates has instances update
// automatically, so the line says the setting's own value word, auto, not
// "none". Unset lists, channels and majors still read none.
func TestAppsSetPolicyDoneSaysAutoForUnsetDefaultUpdates(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}))
	t.Cleanup(ts.Close)
	out := captureStdout(t)
	if err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", nil, updatePolicyReq{"default_updates": ""}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	none := updatewords.Text("settings.cli.none")
	want := fmt.Sprintf(updatewords.Text("settings.cli.apps-set-policy-done")+"\n", "shop", none, "auto", none, none)
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
}

// Rootfs plan 6 Task 4 (PF-21): --interactive alone is something to set. It
// reaches the interactive door and only that door; with all four halves nil
// the run is RFS-6-C47 and sends nothing. A refusal comes back in the
// console's own words.
func TestAppsSetInteractiveAloneIsSomethingToSet(t *testing.T) {
	var d doorLog
	on := true
	out := captureStdout(t)
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on, nil); err != nil {
		t.Fatalf("interactive alone: %v", err)
	}
	if want := []string{"PUT /api/cli/apps/bah/shop/interactive"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v, want %v", d.got(), want)
	}
	if want := fmt.Sprintf(appsSetInteractiveOn+"\n", "shop"); out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	var none doorLog
	err := appsSetRun(context.Background(), appsSetConsole(t, &none), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, nil)
	if err == nil || err.Error() != "apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive" {
		t.Fatalf("all four nil: %v, want exactly SR-2-C17 (supersedes RFS-6-C47)", err)
	}
	if len(none.got()) != 0 {
		t.Fatalf("a request went out: %v", none.got())
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":"only an owner of the account can turn interactive sessions on"}`)
	}))
	defer ts.Close()
	err = appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on, nil)
	if err == nil || err.Error() != "apps set: only an owner of the account can turn interactive sessions on" {
		t.Fatalf("a member's refusal: %v", err)
	}
}

// The swap and interactive halves together call both doors, swap first.
func TestAppsSetRunSwapThenInteractive(t *testing.T) {
	captureStdout(t)
	var d doorLog
	hold, off := "hold", false
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bah"}, "shop", &swapPolicyReq{Swap: &hold}, nil, nil, &off, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PUT /api/cli/apps/bah/shop/swap", "PUT /api/cli/apps/bah/shop/interactive"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v", d.got())
	}
}

// ---- the interactive passkey gate (spec 2026-12-03 §6.2, §6.3) -----------

// ixPolicyConsole is a console holding app shop's interactive setting and
// policy, by the door's rules: a PUT that sets interactive turns passkey
// approval back on (§6.2); interactive with a policy field is refused; a
// tightening lands at once; a loosening is refused while interactive is
// off, and otherwise answers 202 and lands when the approval is polled
// (after the states in polls, if any). DELETE on the poll door cancels,
// or, with approvedFirst, finds the owner approved first and applies it, or
// with deleteFails, answers 500.
type ixPolicyConsole struct {
	mu                         sync.Mutex
	on, passkeyOff, owner      bool
	limit                      int
	pending                    *apiInteractivePolicyReq
	polls                      []string      // states answered before the approval lands
	polled                     chan struct{} // a value per poll, when set
	approvedFirst, deleteFails bool
	calls                      []string
}

const ixApprovalID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func (c *ixPolicyConsole) policy() apiInteractivePolicyResp {
	pk := !c.passkeyOff
	return apiInteractivePolicyResp{Passkey: &pk, OwnerApproval: c.owner, LimitSeconds: c.limit}
}

// state is interactive, passkey off, owner approval and the limit.
func (c *ixPolicyConsole) state() [4]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return [4]any{c.on, c.passkeyOff, c.owner, c.limit}
}

func (c *ixPolicyConsole) got() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.calls...)
}

func (c *ixPolicyConsole) apply(r apiInteractivePolicyReq) {
	if r.Passkey != nil {
		c.passkeyOff = !*r.Passkey
	}
	if r.OwnerApproval != nil {
		c.owner = *r.OwnerApproval
	}
	if r.LimitSeconds != nil {
		c.limit = *r.LimitSeconds
	}
}

func (c *ixPolicyConsole) session(t *testing.T) *apiSession {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		refuse := func(status int, msg string) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(map[string]string{"error": msg})
		}
		const door = "/api/cli/apps/bah/shop/interactive"
		switch {
		case r.Method == http.MethodPut && r.URL.Path == door:
			b, _ := io.ReadAll(r.Body)
			c.calls = append(c.calls, "PUT "+string(b))
			var req apiInteractivePolicyReq
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if dec.Decode(&req) != nil {
				refuse(http.StatusBadRequest, "bad body")
				return
			}
			switch {
			case req.Interactive != nil && req.hasPolicy():
				refuse(http.StatusBadRequest, "mixed")
			case req.Interactive != nil:
				out := c.policy()
				out.PasskeyReset = c.passkeyOff
				c.passkeyOff, c.on = false, *req.Interactive
				pk := true
				out.Passkey, out.Interactive = &pk, req.Interactive
				json.NewEncoder(w).Encode(out)
			default:
				loosens := req.Passkey != nil && !*req.Passkey && !c.passkeyOff ||
					req.OwnerApproval != nil && !*req.OwnerApproval && c.owner ||
					req.LimitSeconds != nil && c.limit > 0 && (*req.LimitSeconds == 0 || *req.LimitSeconds > c.limit)
				switch {
				case loosens && !c.on:
					refuse(http.StatusConflict, "off")
				case loosens:
					c.pending = &req
					w.WriteHeader(http.StatusAccepted)
					fmt.Fprintf(w, `{"id":%q,"url":"https://console.example/sessions/approve?code=WXYZ-2345","code":"WXYZ-2345","poll":"/x","expires":"2026-12-03T10:10:00Z"}`, ixApprovalID)
				case req.OwnerApproval != nil && *req.OwnerApproval && c.passkeyOff:
					refuse(http.StatusConflict, "owner needs passkey")
				default:
					c.apply(req)
					json.NewEncoder(w).Encode(c.policy())
				}
			}
		case r.URL.Path == door+"/approvals/"+ixApprovalID && r.Method == http.MethodGet:
			c.calls = append(c.calls, "GET approval")
			if c.polled != nil {
				c.polled <- struct{}{}
			}
			st := apiInteractiveApprovalState{State: approvalStatePending}
			switch {
			case len(c.polls) > 0:
				st.State, c.polls = c.polls[0], c.polls[1:]
				if st.State == approvalStateCancelled {
					st.Reason = "interactive-off"
				}
			case c.pending != nil:
				c.apply(*c.pending)
				c.pending = nil
				p := c.policy()
				st = apiInteractiveApprovalState{State: approvalStateApproved, Policy: &p}
			}
			json.NewEncoder(w).Encode(st)
		case r.URL.Path == door+"/approvals/"+ixApprovalID && r.Method == http.MethodDelete:
			c.calls = append(c.calls, "DELETE approval")
			switch {
			case c.deleteFails:
				refuse(http.StatusInternalServerError, "the console could not cancel it")
				return
			case c.approvedFirst && c.pending != nil:
				c.apply(*c.pending)
				c.pending = nil
				p := c.policy()
				json.NewEncoder(w).Encode(apiInteractiveApprovalState{State: approvalStateApproved, Policy: &p})
				return
			}
			c.pending = nil
			json.NewEncoder(w).Encode(apiInteractiveApprovalState{State: approvalStateCancelled, Reason: "cli"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL)
}

// fastApprovals polls settings approvals every millisecond and captures
// their prompt and progress.
func fastApprovals(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	every, out := approvalPollEvery, approvalOut
	approvalPollEvery, approvalOut = time.Millisecond, &buf
	t.Cleanup(func() { approvalPollEvery, approvalOut = every, out })
	return &buf
}

// TestAppsSetPasskeyOffPrintsLinkAndPolls: a loosening answers 202; the CLI
// prints the link and the code on stderr, polls until approved, and prints
// the policy now in force.
func TestAppsSetPasskeyOffPrintsLinkAndPolls(t *testing.T) {
	errw := fastApprovals(t)
	out := captureStdout(t)
	c := &ixPolicyConsole{on: true, polls: []string{approvalStatePending, approvalStatePending}}
	off := false
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off}); err != nil {
		t.Fatal(err)
	}
	want := []string{`PUT {"passkey":false}`, "GET approval", "GET approval", "GET approval"}
	if got := c.got(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls %q, want %q", got, want)
	}
	if got, want := errw.String(), fmt.Sprintf(appsSetApprovalPrompt+"\n", "shop", "https://console.example/sessions/approve?code=WXYZ-2345", "WXYZ-2345")+fmt.Sprintf(appsSetApprovalApproved+"\n", "shop"); got != want {
		t.Fatalf("stderr %q, want %q", got, want)
	}
	if got, want := out.String(), fmt.Sprintf(appsSetPolicyPasskeyOff+"\n", "shop")+fmt.Sprintf(appsSetPolicyNoLimit+"\n", "shop"); got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
	if got := c.state(); got != [4]any{true, true, false, 0} {
		t.Fatalf("console state %v", got)
	}
}

// Denied, expired and cancelled each end the wait with their sentence and
// change nothing; a poll the console refuses ends it with its words.
func TestAppsSetApprovalEnds(t *testing.T) {
	fastApprovals(t)
	captureStdout(t)
	for state, want := range map[string]string{
		approvalStateDenied:    fmt.Sprintf(appsSetApprovalDenied, "shop"),
		approvalStateExpired:   fmt.Sprintf(appsSetApprovalExpired, "shop"),
		approvalStateCancelled: fmt.Sprintf(appsSetApprovalCancelled, "shop", "interactive-off"),
		"lost":                 fmt.Sprintf(appsSetApprovalUnknown, "lost"),
	} {
		c := &ixPolicyConsole{on: true, polls: []string{approvalStatePending, state}}
		off := false
		err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", state, err, want)
		}
		if got := c.state(); got != [4]any{true, false, false, 0} {
			t.Errorf("%s: console state %v", state, got)
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"id":%q,"url":"https://c/a","code":"WXYZ-2345","poll":"/x","expires":"2026-12-03T10:10:00Z"}`, ixApprovalID)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"no such request"}`)
	}))
	defer ts.Close()
	off := false
	err := appsSetRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
	if err == nil || err.Error() != fmt.Sprintf(appsSetError, "no such request") {
		t.Fatalf("a refused poll: %v", err)
	}
}

// TestAppsSetPasskeyOffCtrlCCancels: Ctrl-C while the approval waits sends
// DELETE on the poll door, says so, and ends with exit 130.
func TestAppsSetPasskeyOffCtrlCCancels(t *testing.T) {
	errw := fastApprovals(t)
	captureStdout(t)
	c := &ixPolicyConsole{on: true, polls: []string{approvalStatePending, approvalStatePending, approvalStatePending}, polled: make(chan struct{}, 8)}
	sess := c.session(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-c.polled
		cancel() // Ctrl-C: the wait's context ends
	}()
	off := false
	err := appsSetRun(ctx, sess, apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 130 || ee.err != nil {
		t.Fatalf("err = %v, want exit 130 with nothing more to print", err)
	}
	if got := c.got(); got[len(got)-1] != "DELETE approval" {
		t.Fatalf("calls %q, want a DELETE last", got)
	}
	if !strings.HasSuffix(errw.String(), appsSetApprovalYouCancelled+"\n") {
		t.Fatalf("stderr %q", errw.String())
	}
	if got := c.state(); got != [4]any{true, false, false, 0} {
		t.Fatalf("console state %v", got)
	}
	// runAppsSet hands the 130 on as it is.
	if !errors.Is(appsSetFailed(err), err) {
		t.Fatalf("appsSetFailed rewrapped the 130")
	}
}

// TestAppsSetCtrlCAfterApproval: the owner approves before the Ctrl-C's
// DELETE lands. The console answers approved with the policy it applied,
// and the CLI says the change was applied and states the policy, rather
// than "nothing changed".
func TestAppsSetCtrlCAfterApproval(t *testing.T) {
	errw := fastApprovals(t)
	out := captureStdout(t)
	c := &ixPolicyConsole{on: true, polls: []string{approvalStatePending, approvalStatePending, approvalStatePending}, polled: make(chan struct{}, 8), approvedFirst: true}
	sess := c.session(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-c.polled
		cancel()
	}()
	off := false
	err := appsSetRun(ctx, sess, apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 130 || ee.err != nil {
		t.Fatalf("err = %v, want exit 130 with nothing more to print", err)
	}
	if !strings.HasSuffix(errw.String(), fmt.Sprintf(appsSetApprovalApprovedFirst+"\n", "shop")) {
		t.Fatalf("stderr %q", errw.String())
	}
	if strings.Contains(errw.String(), appsSetApprovalYouCancelled) {
		t.Fatalf("stderr says nothing changed: %q", errw.String())
	}
	if got, want := out.String(), fmt.Sprintf(appsSetPolicyPasskeyOff+"\n", "shop")+fmt.Sprintf(appsSetPolicyNoLimit+"\n", "shop"); got != want {
		t.Fatalf("stdout %q, want %q", got, want)
	}
	if got := c.state(); got != [4]any{true, true, false, 0} {
		t.Fatalf("console state %v", got)
	}
}

// TestAppsSetCtrlCCancelFails: the Ctrl-C's DELETE fails, so the CLI cannot
// know whether the change landed. It says so, names the command that
// shows the settings, and never says nothing changed.
func TestAppsSetCtrlCCancelFails(t *testing.T) {
	errw := fastApprovals(t)
	out := captureStdout(t)
	c := &ixPolicyConsole{on: true, polls: []string{approvalStatePending, approvalStatePending, approvalStatePending}, polled: make(chan struct{}, 8), deleteFails: true}
	sess := c.session(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-c.polled
		cancel()
	}()
	off := false
	err := appsSetRun(ctx, sess, apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 130 || ee.err != nil {
		t.Fatalf("err = %v, want exit 130 with nothing more to print", err)
	}
	if !strings.HasSuffix(errw.String(), fmt.Sprintf(appsSetApprovalCancelUnknown+"\n", "shop", "shop")) {
		t.Fatalf("stderr %q", errw.String())
	}
	if strings.Contains(errw.String(), appsSetApprovalYouCancelled) {
		t.Fatalf("stderr says nothing changed: %q", errw.String())
	}
	if out.String() != "" {
		t.Fatalf("stdout %q, want nothing", out.String())
	}
}

// TestAppsSetLimitCancelFails (whole-branch review R2 P2-1): the wait runs
// out while polls get no answer and the cancel fails too; the outcome is
// unknown, so the CLI says so and never that nothing changed.
func TestAppsSetLimitCancelFails(t *testing.T) {
	fastApprovals(t)
	waitMax := approvalWaitMax
	approvalWaitMax = 20 * time.Millisecond
	t.Cleanup(func() { approvalWaitMax = waitMax })
	pending := make([]string, 1000)
	for i := range pending {
		pending[i] = approvalStatePending
	}
	c := &ixPolicyConsole{on: true, polls: pending, polled: make(chan struct{}, 2000), deleteFails: true}
	off := false
	err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, nil, &apiInteractivePolicyReq{Passkey: &off})
	if err == nil || err.Error() != fmt.Sprintf(appsSetApprovalCancelUnknown, "shop", "shop") {
		t.Fatalf("err = %v, want the could-not-confirm sentence", err)
	}
}

// TestAppsSetInteractiveOffSaysReset: setting interactive turns passkey
// approval back on, and the CLI says so, then states the policy.
func TestAppsSetInteractiveOffSaysReset(t *testing.T) {
	out := captureStdout(t)
	c := &ixPolicyConsole{on: true, passkeyOff: true, limit: 1800}
	off := false
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &off, nil); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(appsSetInteractiveOff+"\n", "shop") +
		fmt.Sprintf(appsSetPasskeyReset+"\n", "shop", "shop") +
		fmt.Sprintf(appsSetPolicyPasskeyOn+"\n", "shop") +
		fmt.Sprintf(appsSetPolicyLimit+"\n", "shop", fmt.Sprintf(appsSetLimitMinutes, 30)) +
		appsSetPolicyWhileOff + "\n"
	if out.String() != want {
		t.Fatalf("stdout %q\nwant   %q", out.String(), want)
	}
	// On, on an app already gated: the default-approval note, no reset.
	out.Reset()
	on := true
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, &on, nil); err != nil {
		t.Fatal(err)
	}
	want = fmt.Sprintf(appsSetInteractiveOn+"\n", "shop") +
		fmt.Sprintf(appsSetPasskeyDefault+"\n", "shop") +
		fmt.Sprintf(appsSetPolicyPasskeyOn+"\n", "shop") +
		fmt.Sprintf(appsSetPolicyLimit+"\n", "shop", fmt.Sprintf(appsSetLimitMinutes, 30))
	if out.String() != want {
		t.Fatalf("stdout %q\nwant   %q", out.String(), want)
	}
}

// TestAppsSetMixedFlagsTwoCalls (spec §6.3): with --interactive on, the on
// request goes first, then the policy (with its approval when it loosens);
// with --interactive off, the policy first, then off; off with passkey off
// is refused before any request. The final policy is checked for each
// combination on an app initially on and initially off, both left with
// passkey approval off (an owner's earlier opt-out, then a bundle rewrite
// turning interactive off).
func TestAppsSetMixedFlagsTwoCalls(t *testing.T) {
	fastApprovals(t)
	captureStdout(t)
	const (
		putOn  = `PUT {"interactive":true}`
		putOff = `PUT {"interactive":false}`
		poll   = "GET approval"
	)
	for _, tc := range []struct {
		args  []string
		calls []string
		final [4]any // interactive, passkey off, owner approval, limit
		err   string
	}{
		{[]string{"--interactive", "on", "--interactive-passkey", "off"}, []string{putOn, `PUT {"passkey":false}`, poll}, [4]any{true, true, false, 0}, ""},
		{[]string{"--interactive", "on", "--interactive-limit", "30m"}, []string{putOn, `PUT {"limit_seconds":1800}`}, [4]any{true, false, false, 1800}, ""},
		{[]string{"--interactive", "on", "--interactive-owner-approval", "on"}, []string{putOn, `PUT {"owner_approval":true}`}, [4]any{true, false, true, 0}, ""},
		{[]string{"--interactive", "off", "--interactive-limit", "30m"}, []string{`PUT {"limit_seconds":1800}`, putOff}, [4]any{false, false, false, 1800}, ""},
		{[]string{"--interactive", "off", "--interactive-passkey", "on"}, []string{`PUT {"passkey":true}`, putOff}, [4]any{false, false, false, 0}, ""},
		{[]string{"--interactive", "off", "--interactive-passkey", "off"}, nil, [4]any{}, appsSetOffAndPasskeyOff},
	} {
		for _, initially := range []bool{true, false} {
			name := fmt.Sprintf("%q initially %s", tc.args, onOff(initially))
			c := &ixPolicyConsole{on: initially, passkeyOff: true}
			on, req, err := ixFlags(t, tc.args...)
			if err == nil {
				err = appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bah"}, "shop", nil, nil, nil, on, req)
			}
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || len(c.got()) != 0 {
					t.Errorf("%s: %v, sent %q; want %q and nothing sent", name, err, c.got(), tc.err)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if got := c.got(); !reflect.DeepEqual(got, tc.calls) {
				t.Errorf("%s: calls %q, want %q", name, got, tc.calls)
			}
			if got := c.state(); got != tc.final {
				t.Errorf("%s: final %v, want %v", name, got, tc.final)
			}
		}
	}
}
