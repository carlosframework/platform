package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// carlos apps interactive (passkey gate spec §6.4): one GET to the read
// door, then the interactive line and the policy lines apps set prints, for
// every shape of policy; a host-claim console's answer (no policy) prints
// the interactive line alone.
func TestAppsInteractivePrintsEachPolicy(t *testing.T) {
	on := func(app string) string { return fmt.Sprintf(appsSetInteractiveOn, app) }
	off := func(app string) string { return fmt.Sprintf(appsSetInteractiveOff, app) }
	line := func(format string, a ...any) string { return fmt.Sprintf(format, a...) }
	for _, tc := range []struct {
		name, answer string
		want         []string
	}{
		{"off, the defaults", `{"interactive":false,"passkey":true,"owner_approval":false,"limit_seconds":0}`,
			[]string{off("shop"), line(appsSetPolicyPasskeyOn, "shop"), line(appsSetPolicyNoLimit, "shop"), appsSetPolicyWhileOff}},
		{"on, passkey approval", `{"interactive":true,"passkey":true,"owner_approval":false,"limit_seconds":0}`,
			[]string{on("shop"), line(appsSetPolicyPasskeyOn, "shop"), line(appsSetPolicyNoLimit, "shop")}},
		{"on, owner approval and a limit", `{"interactive":true,"passkey":true,"owner_approval":true,"limit_seconds":1800}`,
			[]string{on("shop"), line(appsSetPolicyOwnerOn, "shop"), line(appsSetPolicyLimit, "shop", fmt.Sprintf(appsSetLimitMinutes, 30))}},
		{"on, passkey approval off", `{"interactive":true,"passkey":false,"owner_approval":false,"limit_seconds":7200}`,
			[]string{on("shop"), line(appsSetPolicyPasskeyOff, "shop"), line(appsSetPolicyLimit, "shop", fmt.Sprintf(appsSetLimitHours, 2))}},
		{"off, a limit kept", `{"interactive":false,"passkey":true,"owner_approval":false,"limit_seconds":5400}`,
			[]string{off("shop"), line(appsSetPolicyPasskeyOn, "shop"),
				line(appsSetPolicyLimit, "shop", appsSetLimitHour+appsSetLimitJoin+fmt.Sprintf(appsSetLimitMinutes, 30)), appsSetPolicyWhileOff}},
		{"a host-claim console, on", `{"interactive":true}`, []string{on("shop")}},
		{"a host-claim console, off", `{"interactive":false}`, []string{off("shop")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				sent = append(sent, r.Method+" "+r.URL.Path+" "+string(b))
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.answer+"\n")
			}))
			defer ts.Close()
			got, err := newTestSession(ts.URL).getInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop")
			if err != nil {
				t.Fatal(err)
			}
			if want := "GET /api/cli/apps/bah/shop/interactive "; len(sent) != 1 || sent[0] != want {
				t.Fatalf("sent %q, want one %q", sent, want)
			}
			out := captureStdout(t)
			printInteractiveState("shop", got)
			if want := strings.Join(tc.want, "\n") + "\n"; out.String() != want {
				t.Errorf("stdout:\n got %q\nwant %q", out.String(), want)
			}
		})
	}
}

// A console that lists open sessions (#1678): a header and one line per
// session, with when it opened read on the CLI's clock, or a line saying
// none is open. An older console's answer (no sessions key) prints
// neither.
func TestAppsInteractivePrintsOpenSessions(t *testing.T) {
	now := time.Date(2026, 12, 4, 14, 14, 0, 0, time.UTC)
	defer func(f func() time.Time) { appsInteractiveNow = f }(appsInteractiveNow)
	appsInteractiveNow = func() time.Time { return now }
	on := fmt.Sprintf(appsSetInteractiveOn, "shop")
	policy := []string{on, fmt.Sprintf(appsSetPolicyPasskeyOn, "shop"), fmt.Sprintf(appsSetPolicyNoLimit, "shop")}
	base := `"interactive":true,"passkey":true,"owner_approval":false,"limit_seconds":0`
	for _, tc := range []struct {
		name, answer string
		want         []string
	}{
		{"none open", "{" + base + `,"sessions":[]}`, append(slices.Clone(policy), fmt.Sprintf(appsInteractiveSessionsNone, "shop"))},
		{"two open", "{" + base + `,"sessions":[` +
			`{"instance":"shop-1","by":"bill@keymail.dev","since":"2026-12-04T14:02:00Z"},` +
			`{"instance":"shop-1","by":"paul@keymail.dev","since":"2026-12-04T14:13:30Z"}]}`,
			append(slices.Clone(policy), fmt.Sprintf(appsInteractiveSessionsHead, "shop"),
				fmt.Sprintf(appsInteractiveSessionLine, "shop-1", "bill@keymail.dev", "14:02 UTC (12 minutes ago)"),
				fmt.Sprintf(appsInteractiveSessionLine, "shop-1", "paul@keymail.dev", "14:13 UTC (under a minute ago)"))},
		{"an older console", "{" + base + "}", policy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.answer+"\n")
			}))
			defer ts.Close()
			got, err := newTestSession(ts.URL).getInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop")
			if err != nil {
				t.Fatal(err)
			}
			out := captureStdout(t)
			printInteractiveState("shop", got)
			if want := strings.Join(tc.want, "\n") + "\n"; out.String() != want {
				t.Errorf("stdout:\n got %q\nwant %q", out.String(), want)
			}
		})
	}
}

// The read door's refusals: a bare 404 is "not your app" or a console from
// before the door; a worded one keeps the console's words; an answer with
// no interactive is unreadable, not read as off.
func TestAppsInteractiveRefusals(t *testing.T) {
	status, answer := http.StatusNotFound, "404 page not found\n"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	get := func() error {
		_, err := s.getInteractivePolicy(context.Background(), apiAcct{Seg: "bah"}, "shop")
		return err
	}
	if err := get(); err == nil || err.Error() != fmt.Sprintf(appsInteractiveNotFound, "shop") {
		t.Errorf("bare 404: %v", err)
	}
	status, answer = http.StatusInternalServerError, `{"error":"could not read the interactive settings. try again"}`
	if err := get(); err == nil || err.Error() != "apps interactive: could not read the interactive settings. try again" {
		t.Errorf("a refusal: %v", err)
	}
	status, answer = http.StatusOK, `{"passkey":true,"owner_approval":false,"limit_seconds":0}`
	if err := get(); err == nil || !strings.Contains(err.Error(), appsInteractiveNoSetting) {
		t.Errorf("no interactive: %v", err)
	}
}

// The verb refuses before any request: no app, two apps, a bad name.
func TestAppsInteractiveArgs(t *testing.T) {
	clearDeploymentEnv(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, appsInteractiveUsage},
		{[]string{"shop", "cart"}, appsInteractiveUsage},
		{[]string{"Bad_Name"}, "apps interactive: "},
	} {
		err := runAppsInteractive(tc.args)
		if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.args, err, tc.want)
		}
	}
}
