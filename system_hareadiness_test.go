package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/provision"
)

const haReadinessAnswer = `{"complete":true,"unreadable":0,"regions":[
 {"region":"ie","name":"Ireland","ready":12,"on":1,"blocked":1,"waiting":1,"unknown":1,"other":4},
 {"region":"uk","name":"London","ready":1,"on":0,"blocked":0,"waiting":0,"unknown":0,"other":0}],
"instances":[
 {"account":"bab","region":"ie","state":"blocked","files":9,"bytes":10,"checked_at":"2026-12-26T09:00:00Z","reasons":[
   {"reason":"seeded"},
   {"reason":"too-large","count":7,"untrusted":{"examples":["\"video/intro.mp4\"","evil\u001b[2J\u202e.mp4"]}},
   {"reason":"zz-newer"}],"untrusted":{"app":"shop","host":"shop.example.com"}},
 {"account":"bab","region":"ie","state":"waiting","reasons":[{"reason":"moving","wait":true}],"untrusted":{"app":"blog","host":"blog.example.com"}},
 {"account":"bab","region":"ie","state":"unknown","reasons":[],"untrusted":{"app":"new","host":"new.example.com"}},
 {"account":"bab","region":"ie","state":"on","reasons":[],"untrusted":{"app":"tickets","host":"tickets.example.com"}},
 {"account":"bab","region":"uk","state":"ready","reasons":[],"untrusted":{"app":"cafe","host":"cafe.example.com"}}]}`

func readinessView(t *testing.T, body string) systemHAReadinessView {
	t.Helper()
	var v systemHAReadinessView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestSystemHAReadinessPrint: totals, then only what something stops, with
// every reason; --all adds the rest. File names arrive quoted (hostfiles'
// surveyExample) and print once quoted; one that isn't can't steer the terminal, and a reason word this command doesn't know prints as itself.
func TestSystemHAReadinessPrint(t *testing.T) {
	cp := systemHAReadinessCopy
	v := readinessView(t, haReadinessAnswer)
	notReady := "\nshop.example.com Ireland " + cp["state.blocked"] + "\n" +
		"   " + cp["reason.seeded"] + "\n" +
		"   " + cp["file.too-large"] + ` (7): "video/intro.mp4", "evil\x1b[2J\u202e.mp4"` + "\n" +
		"   zz-newer\n" +
		"\nblog.example.com Ireland " + cp["state.waiting"] + "\n" +
		"   " + cp["reason.moving"] + "\n" +
		"\nnew.example.com Ireland " + cp["state.unknown"] + "\n" +
		"   " + cp["reason.unchecked"] + "\n"
	print := func(v systemHAReadinessView, all bool) string {
		var out bytes.Buffer
		printSystemHAReadiness(&out, v, all)
		return out.String()
	}

	table, list, ok := strings.Cut(print(v, false), "\n\n"+cp["list.head"]+"\n")
	if !ok || list != notReady {
		t.Fatalf("list:\n%s\nwant:\n%s", print(v, false), notReady)
	}
	lines := strings.Split(table, "\n")
	if len(lines) != 3 || strings.Join(strings.Fields(lines[1]), " ") != "Ireland 12 1 1 1 1 4" || strings.Join(strings.Fields(lines[2]), " ") != "London 1 0 0 0 0 0" {
		t.Fatalf("table:\n%s", table)
	}
	for _, col := range []string{"ready", "on", "blocked", "waiting", "unknown", "other"} {
		if !strings.Contains(lines[0], cp["col."+col]) {
			t.Errorf("heading %q lacks %s", lines[0], col)
		}
	}

	all := print(v, true)
	if want := "\n\n" + notReady[1:] + "\ntickets.example.com Ireland " + cp["state.on"] + "\ncafe.example.com London " + cp["state.ready"] + "\n"; !strings.HasSuffix(all, want) || strings.Contains(all, "\n"+cp["list.head"]+"\n") {
		t.Fatalf("--all:\n%s\nwant it to end:\n%s", all, want)
	}

	v.Complete = false
	if got := print(v, false); !strings.HasPrefix(got, cp["notice.incomplete"]+"\n") {
		t.Fatalf("incomplete:\n%s", got)
	}
	v = readinessView(t, haReadinessAnswer)
	v.Instances = v.Instances[3:]
	if got := print(v, false); !strings.HasSuffix(got, "\n\n"+cp["list.none"]+"\n") {
		t.Fatalf("nothing stopped:\n%s", got)
	}
	// An instance list cut short must not claim that nothing is stopped.
	v.Complete = false
	if got := print(v, false); strings.Contains(got, cp["list.none"]) {
		t.Fatalf("incomplete and empty:\n%s", got)
	}
}

// TestSystemHAReadinessUnsafeWords: every word the console sends is cleaned.
func TestSystemHAReadinessUnsafeWords(t *testing.T) {
	v := readinessView(t, `{"complete":true,"regions":[{"region":"i\u001be","name":"Ire\u001b[2Jland"}],"instances":[
 {"region":"i\u001be","state":"new\u0007state","reasons":[{"reason":"why\u0007"}],"untrusted":{"host":"a\u001b]0;x\u0007.example.com"}}]}`)
	var out bytes.Buffer
	printSystemHAReadiness(&out, v, false)
	if strings.ContainsAny(out.String(), "\x1b\x07") || !strings.Contains(out.String(), `"a\x1b]0;x\a.example.com"`) {
		t.Fatalf("output: %q", out.String())
	}
}

// TestSystemHAReadinessDoor: one GET, the region passed through, and a
// refusal in words.
func TestSystemHAReadinessDoor(t *testing.T) {
	if verb, _, _ := systemVerb([]string{"ha-readiness"}); verb != "ha-readiness" {
		t.Fatalf("systemVerb = %q", verb)
	}
	var asked []string
	get := func(status int, body string) roleGet {
		return func(_ context.Context, path string) (int, []byte, error) {
			asked = append(asked, path)
			return status, []byte(body), nil
		}
	}
	ctx := context.Background()
	if _, err := systemHAReadinessBody(ctx, get(200, haReadinessAnswer), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := systemHAReadinessBody(ctx, get(200, haReadinessAnswer), "New York & co"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(asked, " "); got != "/api/cli/system/ha-readiness /api/cli/system/ha-readiness?region=New+York+%26+co" {
		t.Fatalf("asked %v", got)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusNotFound, `{"error":"not found"}`, systemHAReadinessCopy["err.old"]},
		{http.StatusBadRequest, `{"error":"There is no such region."}`, "There is no such region."},
		{http.StatusOK, "\x1b[2J", "unexpected response (status 200)"},
	} {
		if _, err := systemHAReadinessBody(ctx, get(tc.status, tc.body), ""); err == nil || err.Error() != tc.want {
			t.Errorf("%d: %v, want %q", tc.status, err, tc.want)
		}
	}
}

// TestSystemHAReadinessLargeAnswer: an answer of the size a whole deployment
// gives is read, up to the limit, and one past it is an error, never a cut
// answer.
func TestSystemHAReadinessLargeAnswer(t *testing.T) {
	for _, tc := range []struct {
		size int
		ok   bool
	}{{3 << 20, true}, {systemHAReadinessLimit, true}, {systemHAReadinessLimit + 1, false}} {
		useTempCredentials(t)
		clearDeploymentEnv(t)
		out := captureStdout(t)
		body := `{"complete":true,"regions":[],"instances":[]}`
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, body+strings.Repeat(" ", tc.size-len(body)))
		}))
		t.Cleanup(server.Close)
		creds, err := loadCredentials()
		if err != nil {
			t.Fatal(err)
		}
		creds.put(credential{Console: server.URL, Address: "operator@example.test", Token: "test-token"})
		if err := creds.save(); err != nil {
			t.Fatal(err)
		}
		err = runSystemHAReadiness([]string{"--console", server.URL})
		if tc.ok != (err == nil) || tc.ok && !strings.Contains(out.String(), systemHAReadinessCopy["list.none"]) {
			t.Errorf("%d bytes: err %v, output %q", tc.size, err, out.String())
		}
	}
}

// fullDisk refuses every write.
type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// TestSystemHAReadinessJSONWriteFails: a script's report that couldn't be
// written is an error, not an empty file and exit 0.
func TestSystemHAReadinessJSONWriteFails(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	captureStdout(t)
	stdout = fullDisk{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, haReadinessAnswer)
	}))
	t.Cleanup(server.Close)
	creds, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	creds.put(credential{Console: server.URL, Address: "operator@example.test", Token: "test-token"})
	if err := creds.save(); err != nil {
		t.Fatal(err)
	}
	if err := runSystemHAReadiness([]string{"--console", server.URL, "--json"}); err == nil || !strings.Contains(err.Error(), "no space left") {
		t.Fatalf("err = %v", err)
	}
}

// TestSystemHAReadinessWords: every reason the console or a box can give has
// words here.
func TestSystemHAReadinessWords(t *testing.T) {
	cp := systemHAReadinessCopy
	for _, r := range []string{provision.HAAlwaysOn, provision.HAAddress, provision.HARuntime, provision.HAUnit, provision.HAFleet,
		provision.HACopies, provision.HASignIn, provision.HADemo, provision.HASeeded, provision.HASidecar, provision.HAInvalid,
		provision.HAMoving, provision.HARunning, provision.HASeeding, provision.HAMaintenance, "replication", "layout", "flat"} {
		if cp["reason."+r] == "" {
			t.Errorf("no words for %s", r)
		}
	}
	for _, r := range []string{hostfiles.LossTooLarge, hostfiles.LossLink, hostfiles.LossSpecial, hostfiles.LossUnreadable,
		hostfiles.LossEmptyFolder, hostfiles.LossBeside, hostfiles.LossSecrets, hostfiles.LossName, hostfiles.LossPathLength} {
		if cp["file."+r] == "" {
			t.Errorf("no words for file reason %s", r)
		}
	}
}
