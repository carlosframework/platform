package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// operatorAnswers is a console that answers every door with status and
// body, and the requests it got.
func operatorAnswers(t *testing.T, status int, body string) *[]string {
	t.Helper()
	clearDeploymentEnv(t)
	var asked []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_SERVICE_TOKEN", "tok")
	t.Setenv("CARLOS_CONSOLE", ts.URL)
	return &asked
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	for raw, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "24h": 24 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := parseSince(raw, now); err != nil || !got.Equal(now.Add(-want)) {
			t.Errorf("parseSince(%q) = %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"0d", "-1h", "7", "soon", "", "1d2h", "99999999999999d", "999999d"} {
		if got, err := parseSince(raw, now); err == nil {
			t.Errorf("parseSince(%q) = %v, want an error", raw, got)
		}
	}
}

// TestOperatorCommandsAskTheirDoors: one GET each, with what was typed and
// nothing else, flags on either side of the argument.
func TestOperatorCommandsAskTheirDoors(t *testing.T) {
	for _, c := range []struct {
		run  func([]string) error
		args []string
		want string
	}{
		{runOperatorPeople, nil, "GET /api/cli/operator/people"},
		{runOperatorPeople, []string{"--search", "a b", "--domain", "example.com", "--after", "100"}, "GET /api/cli/operator/people?after=100&domain=example.com&q=a+b"},
		{runOperatorPerson, []string{"a+b/c@example.com", "--json"}, "GET /api/cli/operator/people/a+b%2Fc@example.com"},
		{runOperatorAccount, []string{"--json", "abcd"}, "GET /api/cli/operator/accounts/abcd"},
		{runOperatorActivity, []string{"--who", "a@example.com", "--account", "abcd", "--kind", "deploys"}, "GET /api/cli/operator/activity?account=abcd&kind=deploys&who=a%40example.com"},
	} {
		asked := operatorAnswers(t, http.StatusOK, `{}`)
		captureStdout(t)
		if err := c.run(c.args); err != nil {
			t.Errorf("%v: %v", c.args, err)
		}
		if !reflect.DeepEqual(*asked, []string{c.want}) {
			t.Errorf("%v asked %v, want %s", c.args, *asked, c.want)
		}
	}
	asked := operatorAnswers(t, http.StatusOK, `{}`)
	captureStdout(t)
	before := time.Now().Add(-24 * time.Hour).Unix()
	if err := runOperatorActivity([]string{"--since", "24h"}); err != nil {
		t.Fatal(err)
	}
	var since int64
	if _, err := fmt.Sscanf((*asked)[0], "GET /api/cli/operator/activity?since=%d", &since); err != nil || since < before || since > before+60 {
		t.Errorf("asked %v, want since about %d", *asked, before)
	}
	// Longer than there has been a clock: everything, not a refusal.
	*asked = nil
	if err := runOperatorActivity([]string{"--since", "99999d"}); err != nil || !reflect.DeepEqual(*asked, []string{"GET /api/cli/operator/activity?since=1"}) {
		t.Errorf("--since 99999d = %v, asked %v", err, *asked)
	}
	*asked = nil
	if err := runOperatorPeople([]string{"--since", "soon"}); err == nil || err.Error() != operatorCopy["err.since"] || len(*asked) != 0 {
		t.Errorf("a bad --since = %v, asked %v", err, *asked)
	}
}

// TestOperatorPeoplePrint: the table, the heading for a part of the list
// and the command for the next page, with the filters typed.
func TestOperatorPeoplePrint(t *testing.T) {
	now := time.Now().UTC()
	body := fmt.Sprintf(`{"total":3,"next":"2","people":[
 {"joined":%q,"last_seen":%q,"accounts":1,"apps_created":2,"untrusted":{"address":"a@example.com","first_account":"x"}},
 {"joined":%q,"accounts":0,"apps_created":0,"untrusted":{"address":"b@example.com"}}]}`,
		now.Add(-2*time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339), now.Add(-50*time.Hour).Format(time.RFC3339))
	operatorAnswers(t, http.StatusOK, body)
	out := captureStdout(t)
	if err := runOperatorPeople([]string{"--search", "it's", "--since", "7d", "--after", "1"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	next := fmt.Sprintf(operatorCopy["next"], `carlos operator people --search 'it'\''s' --since 7d --after 2`)
	for _, want := range []string{fmt.Sprintf(operatorCopy["people.page"], 2, 3), next, "a@example.com", operatorCopy["never.seen"], "2h0m ago"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	for n, want := range map[int]string{0: operatorCopy["people.none"], 1: operatorCopy["people.one"], 5: fmt.Sprintf(operatorCopy["people.many"], 5)} {
		var v operatorPeople
		v.Total, v.People = n, make([]operatorPersonRow, n)
		if got := operatorPeopleHeading(v); got != want {
			t.Errorf("heading for %d = %q, want %q", n, got, want)
		}
	}
}

// TestOperatorCustomerTextCannotSteerATerminal: escapes, direction marks
// and line breaks a customer typed are shown as text, not obeyed, and the
// text stays visible.
func TestOperatorCustomerTextCannotSteerATerminal(t *testing.T) {
	bad := `zz\u001b[2J\u202e\nend`
	app := `{"created":"2026-12-01T00:00:00Z","untrusted":{"app":"` + bad + `","address":"` + bad + `","last_deploy_by":"` + bad + `","last_release":"` + bad + `"}}`
	for _, c := range []struct {
		run  func([]string) error
		args []string
		body string
	}{
		{runOperatorPeople, nil, `{"total":1,"people":[{"joined":"2026-12-01T00:00:00Z","untrusted":{"address":"` + bad + `"}}]}`},
		{runOperatorPerson, []string{"a@example.com"}, `{"joined":"2026-12-01T00:00:00Z","accounts":[{"account":"abcd","role":"owner","apps":[` + app + `],"untrusted":{"name":"` + bad + `"}}],"untrusted":{"address":"` + bad + `"}}`},
		{runOperatorAccount, []string{"abcd"}, `{"account":"abcd","members":[{"role":"owner","untrusted":{"address":"` + bad + `"}}],"apps":[` + app + `],"untrusted":{"name":"` + bad + `"}}`},
		{runOperatorActivity, nil, `{"entries":[{"id":1,"at":"2026-12-01T00:00:00Z","account":"abcd","action":"promote","untrusted":{"who":"` + bad + `","account_name":"` + bad + `","app":"` + bad + `","detail":"` + bad + `"}}]}`},
	} {
		operatorAnswers(t, http.StatusOK, c.body)
		out := captureStdout(t)
		if err := c.run(c.args); err != nil {
			t.Fatal(err)
		}
		if got := out.String(); strings.ContainsAny(got, "\x1b\u202e") || strings.Contains(got, "\nend") || !strings.Contains(got, `zz\u001b[2J\u202e\u000aend`) {
			t.Errorf("printed %q", got)
		}
		out.Reset()
		if err := c.run(append([]string{"--json"}, c.args...)); err != nil {
			t.Fatal(err)
		}
		var a, b any
		if json.Unmarshal([]byte(c.body), &a) != nil || json.Unmarshal(out.Bytes(), &b) != nil || !reflect.DeepEqual(a, b) || strings.ContainsAny(out.String(), "\x1b\u202e") {
			t.Errorf("--json printed %q", out.String())
		}
	}
}

// TestOperatorEmptyAnswers: empty lists read as such.
func TestOperatorEmptyAnswers(t *testing.T) {
	for _, c := range []struct {
		run  func([]string) error
		args []string
		body string
		want []string
	}{
		{runOperatorPeople, nil, `{"people":[]}`, []string{"people.none"}},
		{runOperatorPerson, []string{"a@example.com"}, `{"accounts":[]}`, []string{"none.accounts"}},
		{runOperatorAccount, []string{"abcd"}, `{"deleted":true,"members":[],"apps":[]}`, []string{"deleted", "none.members", "none.apps"}},
		{runOperatorActivity, nil, `{"entries":[]}`, []string{"none.activity"}},
	} {
		operatorAnswers(t, http.StatusOK, c.body)
		out := captureStdout(t)
		if err := c.run(c.args); err != nil {
			t.Fatal(err)
		}
		for _, key := range c.want {
			if !strings.Contains(out.String(), operatorCopy[key]) {
				t.Errorf("%s: no %q in\n%s", c.body, operatorCopy[key], out.String())
			}
		}
	}
}

// TestOperatorRefusals: the gate's bare 404 says what is needed; the
// console's own words are printed when it has any; an answer that is not
// JSON is refused.
func TestOperatorRefusals(t *testing.T) {
	for _, c := range []struct {
		status     int
		body, want string
	}{
		{http.StatusNotFound, "404 page not found\n", operatorCopy["err.refused"]},
		{http.StatusNotFound, `{"error":"no such person"}`, "no such person"},
		{http.StatusOK, "\x1b[2J", "unexpected response (status 200)"},
		{http.StatusBadGateway, `{"error":"x\u001b[2J"}`, "unexpected response (status 502)"},
	} {
		operatorAnswers(t, c.status, c.body)
		captureStdout(t)
		if err := runOperatorPerson([]string{"a@example.com"}); err == nil || err.Error() != c.want {
			t.Errorf("%d %q = %v, want %q", c.status, c.body, err, c.want)
		}
	}
	for _, args := range [][]string{nil, {"a", "b"}, {""}} {
		asked := operatorAnswers(t, http.StatusOK, `{}`)
		if err := runOperatorPerson(args); err == nil || len(*asked) != 0 {
			t.Errorf("person %q = %v, asked %v", args, err, *asked)
		}
	}
}

// TestServicesCreateSaysWhenItExpires: only a credential that expires.
func TestServicesCreateSaysWhenItExpires(t *testing.T) {
	out := captureStdout(t)
	printServiceExpiry("2027-03-23T12:00:00Z")
	if want := fmt.Sprintf(operatorCopy["mint.expires"], "2027-03-23"); !strings.Contains(out.String(), want) {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
	out.Reset()
	printServiceExpiry("")
	if out.String() != "" {
		t.Errorf("printed %q for a credential that never expires", out.String())
	}
}
