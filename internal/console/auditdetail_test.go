package console

import (
	"bytes"
	"encoding/json"
	"html"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/runs"
)

// What an audit row says (auditdetail.go).

// runEndJSON is a run-end row's Detail as auditRunEnd marshals it.
func runEndJSON(t *testing.T, outcome string, res *runs.Result) string {
	t.Helper()
	d := struct {
		ID      string       `json:"id"`
		Outcome string       `json:"outcome"`
		Result  *runs.Result `json:"result,omitempty"`
	}{"r-1", outcome, res}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAuditWhatOfRunRows(t *testing.T) {
	start := time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC)
	ran := func(r runs.Result) *runs.Result {
		r.Started, r.Ended, r.Box = start, start.Add(2*time.Minute+3*time.Second), "uk-1"
		return &r
	}
	for _, c := range []struct {
		name, action, detail, want string
	}{
		{"run-start with a version", "run-start",
			runStartDetail(runs.Request{ID: "r-1", Argv: []string{"bin/migrate", "--up"}}, "v12"),
			"Started bin/migrate --up (v12)"},
		{"run-start with no version", "run-start",
			runStartDetail(runs.Request{ID: "r-1", Argv: []string{"rake", "db:seed"}}, ""),
			"Started rake db:seed"},
		{"an exit code", "run-end", runEndJSON(t, "result", ran(runs.Result{Exit: 3})),
			"Run ended with exit code 3 after 2m3s on uk-1"},
		{"exit 0 with no times or box", "run-end", runEndJSON(t, "result", &runs.Result{}),
			"Run ended with exit code 0"},
		{"timed out", "run-end", runEndJSON(t, "result", ran(runs.Result{TimedOut: true, Exit: -1})),
			"Run timed out after 2m3s on uk-1"},
		{"cancelled while running", "run-end", runEndJSON(t, provision.RunCancelled, ran(runs.Result{Cancelled: true})),
			"Run was cancelled after 2m3s on uk-1"},
		{"cancelled before it started", "run-end", runEndJSON(t, provision.RunCancelled, &runs.Result{Cancelled: true}),
			"Run was cancelled"},
		{"cancelled with no result", "run-end", runEndJSON(t, provision.RunCancelled, nil),
			"Run was cancelled"},
		{"interrupted", "run-end", runEndJSON(t, "result", ran(runs.Result{Interrupted: runs.InterruptedAgentRestart})),
			"Run was interrupted (the box's agent restarted) after 2m3s on uk-1"},
		{"lost", "run-end", runEndJSON(t, "lost", &runs.Result{Interrupted: runs.InterruptedLost, Box: "uk-1"}),
			"Run was interrupted (its box stopped reporting) on uk-1"},
		{"lost with no result", "run-end", runEndJSON(t, "lost", nil),
			"Run was interrupted (its box stopped reporting)"},
		{"refused", "run-end", runEndJSON(t, "result", &runs.Result{Refused: runs.RefusedWake, Box: "uk-1"}),
			"Run was refused (wake) on uk-1"},
		{"never picked up", "run-end", runEndJSON(t, provision.RunExpired, &runs.Result{Refused: runs.RefusedExpired}),
			"No box picked up the run"},
		{"never picked up, no result", "run-end", runEndJSON(t, provision.RunExpired, nil),
			"No box picked up the run"},
		{"a signal", "run-end", runEndJSON(t, "result", ran(runs.Result{Signal: "9"})),
			"Run stopped by signal 9 after 2m3s on uk-1"},
		{"a service's run-start", "run-start",
			runStartDetail(runs.Request{ID: "r-1", Argv: []string{"import"}, ByService: "ci", OnBehalfOf: "ann@example.com"}, "v2"),
			"Started import (v2). run by service ci for ann@example.com (as stated by the service)"},
		{"a scheduled run's run-end", "run-end",
			`{"id":"r-1","outcome":"result","result":{"exit":0},"requester":"run by service ci (scheduled)"}`,
			"Run ended with exit code 0. run by service ci (scheduled)"},
		{"output cut off", "run-end", runEndJSON(t, "result", ran(runs.Result{Exit: 0, Truncated: true})),
			"Run ended with exit code 0 after 2m3s on uk-1. Its output was cut off"},
		// The shape a run whose every output upload failed leaves
		// (internal/host's TestRunOutputIsBoundedWhenEveryChunkFails): a
		// few bytes of output, nothing stored, cut off. No cause is named.
		{"output uploads failed", "run-end", runEndJSON(t, "result", &runs.Result{Exit: 1, Truncated: true, LastSeq: 0, Box: "uk-1"}),
			"Run ended with exit code 1 on uk-1. Its output was cut off"},
		{"files uploaded", "run-start",
			runStartDetail(runs.Request{ID: "r-1", Argv: []string{"import", "x.csv"},
				Files: []runs.File{{Name: "x.csv", Size: 1234}, {Name: "notes.txt", Size: 7}}}, "v2"),
			"Started import x.csv (v2). Uploaded x.csv (1,234 bytes), notes.txt (7 bytes)"},
		{"a refusal with the box's explanation", "run-end",
			runEndJSON(t, "result", &runs.Result{Refused: runs.RefusedWake, Detail: "the instance stopped while it was waking", Box: "uk-1"}),
			"Run was refused (wake) on uk-1. the instance stopped while it was waking"},
		{"no exit field", "run-end", `{"id":"r-1","outcome":"result","result":{}}`,
			"Run ended with no exit code recorded"},
		{"a null exit", "run-end", `{"id":"r-1","outcome":"result","result":{"exit":null,"box":"uk-1"}}`,
			"Run ended with no exit code recorded on uk-1"},
		{"an explicit exit 0", "run-end", `{"id":"r-1","outcome":"result","result":{"exit":0}}`,
			"Run ended with exit code 0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := auditWhatOf(c.action, c.detail)
			if w.Text != c.want {
				t.Errorf("auditWhatOf(%s, %s) = %+v, want %q", c.action, c.detail, w, c.want)
			}
			// The operator pages keep everything the row recorded.
			var want bytes.Buffer
			if err := json.Indent(&want, []byte(c.detail), "", "  "); err != nil || w.JSON != want.String() {
				t.Errorf("auditWhatOf(%s, %s).JSON = %q, want the row's JSON indented", c.action, c.detail, w.JSON)
			}
			if got := auditText(c.action, c.detail); got != c.want {
				t.Errorf("auditText = %q, want %q", got, c.want)
			}
		})
	}
}

func TestAuditWhatOfOtherRows(t *testing.T) {
	// A sentence stays as written.
	if w := auditWhatOf("promote", "Made v2 live"); w != (auditWhat{Text: "Made v2 live"}) {
		t.Errorf("a sentence = %+v", w)
	}
	// Long text: whole, with the whole of it in Title.
	long := strings.Repeat("Set a variable that is long ", 4)
	if w := auditWhatOf("env-set", long); w.Text != long || w.Title != long || w.JSON != "" {
		t.Errorf("long text = %+v", w)
	}
	// Any other JSON object: the summary, and the object indented.
	w := auditWhatOf("store-apply", `{"note":"<b>uploads</b>","size":3}`)
	if w.Text != "Recorded store-apply" || w.JSON != "{\n  \"note\": \"<b>uploads</b>\",\n  \"size\": 3\n}" {
		t.Errorf("a JSON row = %+v", w)
	}
	// A run row that does not read as its JSON, and JSON that is not an
	// object, stay as stored.
	for _, c := range [][2]string{{"run-start", "Started something"}, {"run-end", `{"outcome":`}, {"env-set", `["a","b"]`}, {"env-set", `{"a":1} trailing`}} {
		if w := auditWhatOf(c[0], c[1]); w.Text != c[1] || w.JSON != "" {
			t.Errorf("auditWhatOf(%q, %q) = %+v, want it as stored", c[0], c[1], w)
		}
	}
}

// TestOperatorFeedsShowWhat: on Activity, the dashboard and a person page,
// a JSON row is its summary over the escaped, indented data in a native
// <details>, and long text is one line with its whole in title. The
// dashboard shows each person's latest row alone, so ben's latest is the
// JSON row and ann's the long one.
func TestOperatorFeedsShowWhat(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	long := strings.Repeat("Changed a long setting ", 4)
	jsonRow := Activity{Action: "store-apply", Detail: `{"note":"<script>alert(1)</script>"}`}
	for _, r := range []Activity{jsonRow, {Action: "env-set", Detail: long}} {
		if err := fx.st.RecordActivity(w.shop.ID, "shop", "ann@example.com", r, w.now); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.st.RecordActivity(w.notes.ID, "notes", "ben@example.com", jsonRow, w.now); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{
		"/fleet/activity":               peopleGet(t, fx, w.c, "/fleet/activity"),
		"/fleet":                        dashGet(t, fx, w.c),
		"/fleet/people/ann@example.com": personGet(t, fx, w.c, "ann@example.com"),
	} {
		details := "<details co-what><summary>Recorded store-apply</summary><pre>{\n  &#34;note&#34;: &#34;&lt;script&gt;alert(1)&lt;/script&gt;&#34;\n}</pre></details>"
		if !strings.Contains(body, details) {
			t.Errorf("%s: the JSON row is not its summary over its data:\n%s", path, body)
		}
		if strings.Contains(body, "<script>alert(1)") {
			t.Errorf("%s: the stored data reached the page unescaped", path)
		}
		clip := `<span co-clip title="` + html.EscapeString(long) + `">` + html.EscapeString(long) + `</span>`
		if !strings.Contains(body, clip) {
			t.Errorf("%s: the long row is not one line with its whole in title", path)
		}
	}
}

// TestRunRowsReadAsSentences is production-wired: a run started and
// finished through the real doors writes its run-start and run-end rows,
// and the customer console's app Activity tab and Recent activity, and the
// operator's Activity, show them as sentences, not their JSON.
func TestRunRowsReadAsSentences(t *testing.T) {
	fx := runFixture(t)
	id := fx.finishedRun(t)
	if status, body := fx.post(t, id, "ack", `{"last_seq":1}`); status != http.StatusOK {
		t.Fatalf("ack: %d %s", status, body)
	}
	if rows := fx.runEnds(t, id); len(rows) != 1 {
		t.Fatalf("run-end rows %q, want 1", rows)
	}
	fx.setUser("paul@keymail.dev") // runFixture's last sign-in was alice's
	c := signInOperator(t, fx.consoleFixture)
	pages := map[string]string{}
	operator := fx.ts.URL + "/fleet/activity"
	for _, path := range []string{fx.u("/apps/shop/activity"), fx.u("/apps/shop"), operator} {
		status, _, body := get(t, c, path)
		if status != http.StatusOK {
			t.Fatalf("GET %s = %d", path, status)
		}
		pages[path] = body
	}
	for path, body := range pages {
		for _, want := range []string{"Started import x.csv", "Run ended with exit code 0"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s has no %q", path, want)
			}
		}
		if path == operator {
			// The sentence opens onto everything the row recorded.
			for _, want := range []string{"<details co-what><summary>Started import x.csv", "&#34;argv&#34;: [", "&#34;outcome&#34;: &#34;result&#34;"} {
				if !strings.Contains(body, want) {
					t.Errorf("%s has no %q", path, want)
				}
			}
			continue
		}
		if strings.Contains(body, `&#34;argv&#34;`) || strings.Contains(body, `&#34;outcome&#34;`) || strings.Contains(body, `"argv"`) {
			t.Errorf("%s shows a run row's JSON", path)
		}
	}
}
