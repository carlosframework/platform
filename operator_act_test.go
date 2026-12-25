package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// lookedConsole is a console whose GETs of an action answer looks in
// turn, the last one from then on, and which records every request.
type lookedConsole struct {
	asked []string
	// printed is what the command had printed when each request came.
	printed []string
	// onLook runs at each look, before it is answered.
	onLook func()
}

func operatorLooks(t *testing.T, out fmt.Stringer, status int, post string, looks ...string) *lookedConsole {
	t.Helper()
	clearDeploymentEnv(t)
	c := &lookedConsole{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c.asked = append(c.asked, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		c.printed = append(c.printed, out.String())
		if r.Method == http.MethodPost {
			w.WriteHeader(status)
			fmt.Fprint(w, post)
			return
		}
		if c.onLook != nil {
			c.onLook()
		}
		fmt.Fprint(w, looks[0])
		if len(looks) > 1 {
			looks = looks[1:]
		}
	}))
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_SERVICE_TOKEN", "tok")
	t.Setenv("CARLOS_CONSOLE", ts.URL)
	wait, poll := operatorWait, operatorPoll
	operatorWait, operatorPoll = 300*time.Millisecond, 5*time.Millisecond
	t.Cleanup(func() { operatorWait, operatorPoll = wait, poll })
	return c
}

const (
	opAccountAnswer = `{"id":12,"kind":"account","account":"abcd","at":"2026-12-24T10:00:00Z","notice":"queued","untrusted":{"reason":"r","by":"ops@example.com"}}`
	opPersonAnswer  = `{"id":12,"kind":"person","at":"2026-12-24T10:00:00Z","notice":"queued","untrusted":{"address":"a@example.com","reason":"r","by":"ops@example.com"}}`
	opDone          = `"parts":{"apps":"done","email":"done","push":"done","storage":"done"}`
)

// opLook is a look at action 12 on account abcd, with fields added.
func opLook(fields string) string {
	return strings.TrimSuffix(opAccountAnswer, "}") + "," + fields + "}"
}

func opHost(want, state, host string) string {
	return fmt.Sprintf(`{"want":%q,"state":%q,"box":"box-1","untrusted":{"host":%q}}`, want, state, host)
}

func opWord(key string, kv ...string) string { return fillLinkCopy(operatorCopy[key], kv...) }

// TestOperatorActsAskTheirDoors: one POST each, with exactly what was typed.
func TestOperatorActsAskTheirDoors(t *testing.T) {
	const doors = "POST /api/cli/operator/"
	for _, c := range []struct {
		run    func([]string) error
		args   []string
		answer string
		want   string
	}{
		{runOperatorSuspendAccount, []string{"abcd", "--reason", "it's bad"}, opAccountAnswer, doors + `accounts/abcd/suspend {"reason":"it's bad"}`},
		{runOperatorSuspendAccount, []string{"--reason", "r", "--evidence", "e", "--hold-notice", "abcd"}, opAccountAnswer, doors + `accounts/abcd/suspend {"reason":"r","evidence":"e","hold_notice":true}`},
		{runOperatorSuspendPerson, []string{"a+b/c@example.com", "--reason", "r"}, opPersonAnswer, doors + `people/a+b%2Fc@example.com/suspend {"reason":"r"}`},
		{runOperatorTakedown, []string{"abcd/shop", "--reason", "r"}, opAccountAnswer, doors + `accounts/abcd/apps/shop/takedown {"reason":"r"}`},
		{runOperatorRestore, []string{"12", "--reason", "r"}, opAccountAnswer, doors + `actions/12/restore {"reason":"r"}`},
		{runOperatorNotice, []string{"12", "send"}, opAccountAnswer, doors + `actions/12/notice {"do":"send"}`},
		{runOperatorNotice, []string{"12", "drop"}, opAccountAnswer, doors + `actions/12/notice {"do":"drop"}`},
	} {
		out := captureStdout(t)
		look := strings.TrimSuffix(c.answer, "}") + "," + opDone + "}"
		if strings.Contains(c.want, "restore") {
			look = strings.TrimSuffix(look, "}") + `,"undone":"2026-12-24T11:00:00Z"}`
		}
		con := operatorLooks(t, out, http.StatusAccepted, c.answer, look)
		if err := c.run(c.args); err != nil {
			t.Errorf("%v: %v", c.args, err)
		}
		if con.asked[0] != c.want {
			t.Errorf("%v asked %s, want %s", c.args, con.asked[0], c.want)
		}
		for _, a := range con.asked[1:] {
			if a != "GET /api/cli/operator/actions/12" {
				t.Errorf("%v then asked %s", c.args, a)
			}
		}
	}
}

// TestOperatorActsRefuseBeforeAsking: what can't be right never reaches
// the console.
func TestOperatorActsRefuseBeforeAsking(t *testing.T) {
	for _, c := range []struct {
		run  func([]string) error
		args []string
		want string
	}{
		{runOperatorSuspendAccount, []string{"abcd"}, operatorCopy["err.reason"]},
		{runOperatorSuspendPerson, []string{"a@example.com", "--reason", "  "}, operatorCopy["err.reason"]},
		{runOperatorTakedown, []string{"abcd/shop"}, operatorCopy["err.reason"]},
		{runOperatorRestore, []string{"12"}, operatorCopy["err.reason"]},
		{runOperatorTakedown, []string{"shop", "--reason", "r"}, operatorCopy["err.target"]},
		{runOperatorTakedown, []string{"/shop", "--reason", "r"}, operatorCopy["err.target"]},
		{runOperatorTakedown, []string{"abcd/", "--reason", "r"}, operatorCopy["err.target"]},
		{runOperatorNotice, []string{"12", "later"}, operatorCopy["err.notice_do"]},
		{runOperatorNotice, []string{"12"}, ""},
		{runOperatorSuspendAccount, []string{"--reason", "r"}, ""},
		{runOperatorActions, []string{"1", "2"}, ""},
	} {
		con := operatorLooks(t, captureStdout(t), http.StatusAccepted, `{}`, `{}`)
		if err := c.run(c.args); err == nil || c.want != "" && err.Error() != c.want {
			t.Errorf("%v = %v, want %q", c.args, err, c.want)
		}
		if len(con.asked) != 0 {
			t.Errorf("%v asked %v", c.args, con.asked)
		}
	}
}

// TestOperatorActWaits: the action's number and the command that undoes it
// are printed before the first look, and the command ends once every part
// is done and every address is off.
func TestOperatorActWaits(t *testing.T) {
	out := captureStdout(t)
	con := operatorLooks(t, out, http.StatusAccepted, opAccountAnswer,
		opLook(`"hosts":[]`), // nothing tried yet
		opLook(`"parts":{"apps":"done","email":"failed","push":"done","storage":"done"},"hosts":[`+opHost("off", "off", "shop.example.com")+`]`),
		opLook(opDone+`,"hosts":[`+opHost("off", "off", "shop.example.com")+`,`+opHost("off", "answering", "blog.example.com")+`]`),
		opLook(opDone+`,"hosts":[`+opHost("off", "off", "shop.example.com")+`,`+opHost("off", "unknown", "blog.example.com")+`]`),
		opLook(opDone+`,"hosts":[`+opHost("off", "off", "shop.example.com")+`,`+opHost("off", "off", "blog.example.com")+`],
 "hosts_more":3,"subscription":true,"elsewhere":[{"kind":"linked","untrusted":{"name":"garage"}},{"kind":"fleet","untrusted":{"name":"own"}}]`))
	if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"}); err != nil {
		t.Fatal(err)
	}
	if len(con.asked) != 6 {
		t.Errorf("asked %v", con.asked)
	}
	undo := opWord("stop.undo", "command", `carlos operator restore 12 --reason "..."`)
	for _, want := range []string{opWord("stop.account", "target", "abcd", "id", "12"), undo} {
		if !strings.Contains(con.printed[1], want) {
			t.Errorf("no %q before the first look:\n%s", want, con.printed[1])
		}
	}
	for _, want := range []string{
		opWord("done.stop.hosts", "hosts", "2 "+operatorCopy["part.apps"]), opWord("more.hosts", "checked", "2", "more", "3"),
		operatorCopy["subscription"], opWord("elsewhere.linked", "name", "garage"), opWord("elsewhere.fleet", "name", "own"),
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}

// TestOperatorActNamesWhatIsLeft: past the wait the command fails, naming
// each part and address that has not changed.
func TestOperatorActNamesWhatIsLeft(t *testing.T) {
	out := captureStdout(t)
	operatorLooks(t, out, http.StatusAccepted, opAccountAnswer,
		opLook(`"parts":{"apps":"done","email":"failed","storage":"done"},"hosts":[`+opHost("off", "off", "gone.example.com")+`,`+opHost("off", "answering", "shop.example.com")+`,`+opHost("off", "unknown", "blog.example.com")+`]`))
	err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"})
	if err == nil || err.Error() != opWord("late", "id", "12") {
		t.Errorf("err = %v", err)
	}
	got := out.String()
	for _, want := range [][]string{
		{operatorCopy["part.email"], operatorCopy["part.failed"]}, {operatorCopy["part.push"], operatorCopy["part.waiting"]},
		{"shop.example.com", operatorCopy["host.answering"], "box-1"}, {"blog.example.com", operatorCopy["host.unknown"]},
	} {
		if !hasRow(got, want...) {
			t.Errorf("no row %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "gone.example.com") || strings.Contains(got, operatorCopy["part.storage"]) {
		t.Errorf("named what is done:\n%s", got)
	}
}

func hasRow(out string, cells ...string) bool {
	for _, l := range strings.Split(out, "\n") {
		all := true
		for _, c := range cells {
			all = all && strings.Contains(l, c)
		}
		if all {
			return true
		}
	}
	return false
}

// TestOperatorRestoreWaits: a restore is done when every address answers
// again, not when it is still off.
func TestOperatorRestoreWaits(t *testing.T) {
	out := captureStdout(t)
	undone := `"undone":"2026-12-24T11:00:00Z",` + opDone
	con := operatorLooks(t, out, http.StatusAccepted, opLook(`"undone":"2026-12-24T11:00:00Z"`),
		opLook(undone+`,"hosts":[`+opHost("on", "off", "shop.example.com")+`]`),
		opLook(undone+`,"hosts":[`+opHost("on", "on", "shop.example.com")+`]`))
	if err := runOperatorRestore([]string{"12", "--reason", "r"}); err != nil {
		t.Fatal(err)
	}
	if len(con.asked) != 3 || !strings.Contains(out.String(), operatorCopy["done.restore.host"]) || strings.Contains(out.String(), "carlos operator restore") {
		t.Errorf("asked %v, printed\n%s", con.asked, out.String())
	}
}

// TestOperatorRestorePartly: an address something else keeps off is not
// waited for, and is named.
func TestOperatorRestorePartly(t *testing.T) {
	undone := `"undone":"2026-12-24T11:00:00Z",` + opDone
	kept := opHost("off", "off", "shop.example.com")
	for _, c := range []struct{ hosts, done string }{
		{kept + `,` + opHost("on", "on", "blog.example.com"), operatorCopy["done.restore.host"]},
		{kept, ""},
		{opHost("off", "unknown", "shop.example.com"), ""},
	} {
		out := captureStdout(t)
		con := operatorLooks(t, out, http.StatusAccepted, opLook(`"undone":"2026-12-24T11:00:00Z"`), opLook(undone+`,"hosts":[`+c.hosts+`]`))
		if err := runOperatorRestore([]string{"12", "--reason", "r"}); err != nil {
			t.Fatal(err)
		}
		got := out.String()
		if len(con.asked) != 2 || !strings.Contains(got, operatorCopy["kept"]) || !strings.Contains(got, "  shop.example.com\n") || strings.Contains(got, "blog.example.com") {
			t.Errorf("asked %v, printed\n%s", con.asked, got)
		}
		if !strings.Contains(got, c.done) || c.done == "" && strings.Contains(got, operatorCopy["done.restore.none"]) {
			t.Errorf("printed\n%s\nwant the finished line %q", got, c.done)
		}
	}
}

// TestOperatorStopRestoredMeanwhile: somebody restores it while the command
// waits, so it will never be off.
func TestOperatorStopRestoredMeanwhile(t *testing.T) {
	con := operatorLooks(t, captureStdout(t), http.StatusAccepted, opAccountAnswer,
		opLook(`"undone":"2026-12-24T11:00:00Z",`+opDone+`,"hosts":[`+opHost("on", "on", "shop.example.com")+`]`))
	if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"}); err == nil || err.Error() != operatorCopy["err.undone"] || len(con.asked) != 2 {
		t.Errorf("err = %v, asked %v", err, con.asked)
	}
}

// TestOperatorSuspendPersonPrints: done at once, with the accounts nobody
// else is in and the credentials that go on working.
func TestOperatorSuspendPersonPrints(t *testing.T) {
	out := captureStdout(t)
	con := operatorLooks(t, out, http.StatusAccepted, opPersonAnswer,
		strings.TrimSuffix(opPersonAnswer, "}")+`,"hosts":[],"notice":"held","only":["bcd"],"credentials":[{"account":"jkm","untrusted":{"name":"bot\u001b[2J"}}]}`)
	if err := runOperatorSuspendPerson([]string{"a@example.com", "--reason", "r", "--hold-notice"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{operatorCopy["done.stop.person"], operatorCopy["only"], "bcd", operatorCopy["only.next"], operatorCopy["creds"], `bot\u001b[2J`,
		opWord("notice.held", "command", "carlos operator notice 12 send")} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if len(con.asked) != 2 || strings.Contains(got, "\x1b") {
		t.Errorf("asked %v, printed %q", con.asked, got)
	}
}

// TestOperatorActJSON: one object, the last look, and nothing else on
// stdout. What has not taken effect is still a failure.
func TestOperatorActJSON(t *testing.T) {
	done := opLook(opDone + `,"hosts":[]`)
	late := opLook(`"hosts":[]`)
	for _, c := range []struct {
		look string
		fail bool
	}{{done, false}, {late, true}} {
		out := captureStdout(t)
		operatorLooks(t, out, http.StatusAccepted, opAccountAnswer, c.look)
		if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r", "--json"}); (err != nil) != c.fail {
			t.Errorf("err = %v", err)
		}
		var got, want any
		if json.Unmarshal([]byte(out.String()), &got) != nil || json.Unmarshal([]byte(c.look), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("printed %s", out.String())
		}
	}
	// No look ever worked: what the console said when it acted.
	out := captureStdout(t)
	operatorLooks(t, out, http.StatusAccepted, opAccountAnswer, "gone")
	err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r", "--json"})
	if err == nil || strings.TrimSpace(out.String()) != opAccountAnswer {
		t.Errorf("err = %v, printed %s", err, out.String())
	}
}

// TestOperatorActRefusals: the console's own words, and no waiting.
func TestOperatorActRefusals(t *testing.T) {
	con := operatorLooks(t, captureStdout(t), http.StatusConflict, `{"error":"already stopped by action 9","code":"open","id":9}`, `{}`)
	if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"}); err == nil || err.Error() != "already stopped by action 9" || len(con.asked) != 1 {
		t.Errorf("err = %v, asked %v", err, con.asked)
	}
	con = operatorLooks(t, captureStdout(t), http.StatusNotFound, "404 page not found\n", `{}`)
	if err := runOperatorNotice([]string{"12", "send"}); err == nil || err.Error() != operatorCopy["err.refused"] || len(con.asked) != 1 {
		t.Errorf("err = %v, asked %v", err, con.asked)
	}
}

// TestOperatorActAnswerLost: a connection that ends before the answer may
// have acted, and the command says so.
func TestOperatorActAnswerLost(t *testing.T) {
	clearDeploymentEnv(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_SERVICE_TOKEN", "tok")
	t.Setenv("CARLOS_CONSOLE", ts.URL)
	captureStdout(t)
	if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"}); err == nil || err.Error() != operatorCopy["err.lost"] {
		t.Errorf("err = %v", err)
	}
}

// TestOperatorActionsList: open ones alone with --open, the next page's
// command, and a held owner email that can be seen.
func TestOperatorActionsList(t *testing.T) {
	out := captureStdout(t)
	con := operatorLooks(t, out, 0, "", `{"next":"3","actions":[
 {"id":12,"kind":"account","account":"abcd","at":"2026-12-24T10:00:00Z","by_agent":true,"notice":"held","untrusted":{"reason":"bad\u001b[2J","by":"ops@example.com"}},
 {"id":11,"kind":"person","at":"2026-12-24T10:00:00Z","undone":"2026-12-24T11:00:00Z","notice":"","untrusted":{"address":"a@example.com","reason":"r","by":"ops@example.com"}},
 {"id":10,"kind":"app","account":"abcd","at":"2026-12-24T10:00:00Z","notice":"sent","untrusted":{"app":"shop","reason":"r","by":"ops@example.com"}}]}`)
	if err := runOperatorActions([]string{"--open", "--after", "20"}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(con.asked, []string{"GET /api/cli/operator/actions?after=20&open=1"}) {
		t.Errorf("asked %v", con.asked)
	}
	got := out.String()
	for _, want := range [][]string{
		{"12", opWord("target.account", "account", "abcd"), opWord("by.agent", "address", "ops@example.com"), operatorCopy["state.stopped"], operatorCopy["mail.held"], `bad\u001b[2J`},
		{"11", opWord("target.person", "address", "a@example.com"), operatorCopy["mail.none"]},
		{"10", opWord("target.app", "account", "abcd", "app", "shop"), operatorCopy["mail.sent"]},
		{fmt.Sprintf(operatorCopy["next"], "carlos operator actions --open --after 3")},
	} {
		if !hasRow(got, want...) {
			t.Errorf("no row %q in\n%s", want, got)
		}
	}
	for flag, want := range map[string]string{"": "none.actions", "--open": "none.open"} {
		out := captureStdout(t)
		operatorLooks(t, out, 0, "", `{"actions":[]}`)
		if err := runOperatorActions(strings.Fields(flag)); err != nil || !strings.Contains(out.String(), operatorCopy[want]) {
			t.Errorf("%q = %v\n%s", flag, err, out.String())
		}
	}
}

// TestOperatorActionShown: one action, with its evidence on its own lines,
// what is left and what to know.
func TestOperatorActionShown(t *testing.T) {
	out := captureStdout(t)
	con := operatorLooks(t, out, 0, "", `{"id":12,"kind":"app","account":"abcd","at":"2026-12-24T10:00:00Z","by_agent":true,"notice":"held","ops_email":"failed",
 "parts":{"apps":"done","email":"done","push":"done","storage":"done"},"hosts":[`+opHost("off", "answering", "shop.example.com")+`],
 "untrusted":{"app":"shop","reason":"r","by":"ops@example.com","evidence":"one\ntwo\u001b[2J"}}`)
	if err := runOperatorActions([]string{"12"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range [][]string{
		{opWord("target.app", "account", "abcd", "app", "shop")}, {operatorCopy["label.when"], "2026-12-24 10:00 UTC"},
		{operatorCopy["label.evidence"], "one"}, {`two\u001b[2J`}, {"shop.example.com", operatorCopy["host.answering"]},
		{operatorCopy["label.notice"], operatorCopy["mail.held"]}, {operatorCopy["label.ops_email"], operatorCopy["mail.failed"]}, {opWord("notice.held", "command", "carlos operator notice 12 send")},
	} {
		if !hasRow(got, want...) {
			t.Errorf("no row %q in\n%s", want, got)
		}
	}
	if !reflect.DeepEqual(con.asked, []string{"GET /api/cli/operator/actions/12"}) || strings.Contains(got, "\x1b") || strings.Contains(got, `one\u000a`) {
		t.Errorf("asked %v, printed %q", con.asked, got)
	}
}

// TestOperatorActInterrupted: Ctrl-C while it waits says the console goes
// on without it.
func TestOperatorActInterrupted(t *testing.T) {
	out := captureStdout(t)
	con := operatorLooks(t, out, http.StatusAccepted, opAccountAnswer, opLook(`"hosts":[]`))
	operatorWait = 20 * time.Second
	con.onLook = func() { // the command is listening by now
		p, _ := os.FindProcess(os.Getpid())
		_ = p.Signal(os.Interrupt)
	}
	if err := runOperatorSuspendAccount([]string{"abcd", "--reason", "r"}); err == nil || err.Error() != opWord("interrupted", "id", "12") {
		t.Errorf("err = %v, asked %d times", err, len(con.asked))
	}
}
