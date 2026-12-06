package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestPrintStatusInstancesLabelsPlatformAndStatesItsLimits is the CLI half of
// what the console door promises. Two things have to survive rendering.
//
// A row that matched no route is the box's own overhead — the console, the
// agent, a system unit — and it prints under its unit name and the word
// (platform) rather than as two blank cells a reader would take for missing
// data.
//
// And the table is followed, every time, by the way it misleads: a
// hibernating instance has no process and so no reading. Not conditional,
// because a SHORT list reads as a complete one, and short is exactly when
// nobody thinks to ask. An instance whose owner cannot be established
// (#390) prints by its host with (unattributed), and the note saying what
// that means follows the table only when such a row is there.
func TestPrintStatusInstancesLabelsPlatformAndStatesItsLimits(t *testing.T) {
	rows := []statusInstanceRow{
		{Box: "box-a", Host: "app.example.com", Account: "cdef", App: "widgets",
			CPU: f64(0.25), Mem: i64(1 << 20)},
		{Box: "box-a", Unit: "console.service", Account: "bab", Platform: true},
	}
	var buf bytes.Buffer
	printStatusInstances(&buf, rows, "")
	out := buf.String()

	for _, want := range []string{
		"app.example.com", "cdef", "widgets", "0.250", "1MB",
		"console.service", "(platform)",
		"awake instances only",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, statusInstancesCopy.UnattributedNote) {
		t.Errorf("the unattributed note printed with no unattributed row:\n%s", out)
	}

	rows = append(rows, statusInstanceRow{Box: "box-b", Unit: "carlos-exec@stray.example.com", Host: "stray.example.com", Unattributed: true})
	buf.Reset()
	printStatusInstances(&buf, rows, "")
	out = buf.String()
	for _, want := range []string{"stray.example.com", statusInstancesCopy.Unattributed, statusInstancesCopy.UnattributedNote} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// TestPrintStatusInstancesShowsFleetAndWindow is #1716 on the CLI side:
// a fleet box's row names its fleet beside its box (the copy), every row
// carries its 48h mean/peak, the legend for those cells follows the table,
// and a fleet the console could not read is named rather than silently
// missing.
func TestPrintStatusInstancesShowsFleetAndWindow(t *testing.T) {
	rows := []statusInstanceRow{
		{Box: "betty", Host: "app.example.com", Account: "cdef", App: "widgets",
			CPU: f64(0.25), Mem: i64(1 << 20), CPUMean: f64(0.012), CPUPeak: f64(0.31), MemMean: i64(120 << 20), MemPeak: i64(310 << 20), RequestsPerHour: f64(693.84)},
		{Fleet: "tito-production", Box: "box-a", Host: "tito-pro.bae.example.com", Account: "bae", App: "tito-pro",
			CPU: f64(0.033), Mem: i64(2600 << 20)},
	}
	var buf bytes.Buffer
	printStatusInstancesReport(&buf, rows, "", []string{"broken"}, nil)
	out := buf.String()
	for _, want := range []string{
		"tito-production", "box-a", "tito-pro",
		"0.012/0.310", "120MB/310MB", "694",
		statusInstancesCopy.WindowNote,
		fmt.Sprintf(statusInstancesCopy.FleetUnread, "broken"),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// A platform box's FLEET cell and a row with no 48h figures print as
	// dashes, never as blanks or zeros.
	lines := strings.Split(out, "\n")
	if got, want := strings.Fields(lines[0]), strings.Fields(statusInstancesCopy.Header); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("heading = %q, want the approved %q", lines[0], statusInstancesCopy.Header)
	}
	if !strings.HasPrefix(lines[1], "—") {
		t.Errorf("platform row's fleet cell = %q, want a dash first", lines[1])
	}
	if !strings.Contains(lines[2], "—/—") || !strings.HasSuffix(strings.TrimSpace(lines[2]), "—") {
		t.Errorf("row with no window figures = %q, want —/— cells", lines[2])
	}
}

// TestPrintStatusInstancesQuotesControlBytes: a cell the console passes on
// with a control byte in it prints quoted, so it cannot start a row or
// move the cursor (#1716, review round 1).
func TestPrintStatusInstancesQuotesControlBytes(t *testing.T) {
	rows := []statusInstanceRow{{Fleet: "prod", Box: "box-a", Host: "x\nprod\tbox-a\tforged\x1b[2J", Unattributed: true}}
	var buf bytes.Buffer
	printStatusInstances(&buf, rows, "")
	out := buf.String()
	if strings.ContainsAny(out, "\t\x1b") || strings.Count(out, "\n") != 5 {
		t.Errorf("control bytes reached the table:\n%q", out)
	}
	if !strings.Contains(out, `"x\nprod\tbox-a\tforged\x1b[2J"`) {
		t.Errorf("want the host quoted:\n%s", out)
	}
}

// TestPrintStatusInstancesNamesRefusedBoxes: a fleet box whose readings
// were past the console's limits is named under the table, since some of
// its hours are left out of the rows (#1716, stopping rule 2 option 1).
func TestPrintStatusInstancesNamesRefusedBoxes(t *testing.T) {
	rows := []statusInstanceRow{{Fleet: "prod", Box: "box-a", Host: "a.example.com", Account: "cdef", App: "w"}}
	var buf bytes.Buffer
	printStatusInstancesReport(&buf, rows, "", nil, []string{"prod/box-b"})
	if want := fmt.Sprintf(statusInstancesCopy.BoxRefused, "prod/box-b"); !strings.Contains(buf.String(), want) {
		t.Errorf("missing %q in:\n%s", want, buf.String())
	}
	buf.Reset()
	printStatusInstancesReport(&buf, nil, "", nil, []string{"prod/box-\x1b[2J"})
	if strings.Contains(buf.String(), "\x1b") {
		t.Errorf("a control byte in a refused box's name reached the terminal: %q", buf.String())
	}
}

// TestPrintStatusLayoutRendersSortedAndMarksStale pins the CLI table for
// `carlos status --layout` (R21): the approved heading, byte for byte; rows
// sorted by box then host regardless of the order the door answered in; and
// a stale box's name suffixed with the approved stale marker.
func TestPrintStatusLayoutRendersSortedAndMarksStale(t *testing.T) {
	boxes := []statusLayoutBox{
		{Box: "zeta", Mode: "flat", Stale: false, Rows: []statusLayoutRow{
			{Host: "z.example.com", Layout: "flat"},
		}},
		{Box: "alpha", Mode: "nested", Stale: true, Rows: []statusLayoutRow{
			{Host: "b.example.com", Layout: "foreign", Reason: "db and socket are neither default"},
			{Host: "a.example.com", Layout: "nested"},
		}},
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()

	// REGION joined the heading with the region labels (RL-C1).
	if !strings.Contains(out, "BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON") {
		t.Fatalf("missing the approved heading:\n%s", out)
	}
	if !strings.Contains(out, "alpha (stale)") {
		t.Errorf("stale box not marked:\n%s", out)
	}
	if strings.Contains(out, "zeta (stale)") {
		t.Errorf("fresh box marked stale:\n%s", out)
	}

	// Sorted by box then host: alpha's two rows (host-sorted) come before
	// zeta's, regardless of the door's own order.
	aIdx := strings.Index(out, "a.example.com")
	bIdx := strings.Index(out, "b.example.com")
	zIdx := strings.Index(out, "z.example.com")
	if aIdx < 0 || bIdx < 0 || zIdx < 0 || !(aIdx < bIdx && bIdx < zIdx) {
		t.Fatalf("rows not sorted box-then-host:\n%s", out)
	}
	if !strings.Contains(out, "db and socket are neither default") {
		t.Errorf("missing the foreign row's reason:\n%s", out)
	}
	if strings.Contains(out, "WARNING") {
		t.Errorf("no box is mixed, yet a warning printed:\n%s", out)
	}
}

// A box the door marks mixed (nested rows beside flat ones) gets a warning
// after the table naming it: on that box the nested rows are not isolated
// from the flat tenant that still shares the agent's uid.
func TestPrintStatusLayoutWarnsOnAMixedBox(t *testing.T) {
	boxes := []statusLayoutBox{
		{Box: "kass-1", Mode: "nested", Mixed: true, Rows: []statusLayoutRow{
			{Host: "a.example.com", Layout: "nested"},
			{Host: "b.example.com", Layout: "flat", Reason: "awake (stopped for the move in 40m0s unless it sleeps first)"},
		}},
		{Box: "kass-2", Mode: "nested", Rows: []statusLayoutRow{{Host: "c.example.com", Layout: "nested"}}},
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()
	if !strings.Contains(out, "WARNING: kass-1 runs nested instances beside flat, foreign or external ones") {
		t.Fatalf("mixed box not warned about:\n%s", out)
	}
	if strings.Contains(out, "WARNING: kass-2") {
		t.Errorf("an all-nested box warned about:\n%s", out)
	}
}

// TestStatusLayoutListTranslatesNotFound pins the approved 404 message
// (cli.status.layout.notfound), byte for byte — the same "not found" this
// console gives a non-operator or predates the door with, which is why the
// message covers both readings.
func TestStatusLayoutListTranslatesNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).statusLayoutList(context.Background())
	if err == nil {
		t.Fatal("want an error on 404")
	}
	want := "not found. this needs the fleet-operator bit on your account, or this console predates `carlos status --layout` (deploy a console built from current main)"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

// TestStatusLayoutListDecodesBoxes pins the fetch half: the door's
// {"boxes":[...]} shape decodes into statusLayoutBox/statusLayoutRow.
func TestStatusLayoutListDecodesBoxes(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/cli/status/layout" {
			t.Errorf("path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"boxes":[{"box":"ie","mode":"nested","stale":false,"rows":[{"host":"h.example.com","layout":"nested"}]}]}`)
	}))
	defer ts.Close()

	boxes, err := newTestSession(ts.URL).statusLayoutList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 1 || boxes[0].Box != "ie" || boxes[0].Mode != "nested" || boxes[0].Stale ||
		len(boxes[0].Rows) != 1 || boxes[0].Rows[0].Host != "h.example.com" || boxes[0].Rows[0].Layout != "nested" {
		t.Fatalf("boxes = %+v", boxes)
	}
}

// TestStatusLayoutShowsEgress (#328): the EGRESS column sits between SIZE
// and REASON, shows what each slice
// holds with a fleet box's address marked, and the REASON cell carries the
// refusal or detail after the layout's own reason. An old console's row,
// which has no egress key, reads "-".
func TestStatusLayoutShowsEgress(t *testing.T) {
	var boxes []statusLayoutBox
	body := `[{"box":"ie-1","mode":"nested","rows":[
	  {"host":"shop-a.example.com","layout":"nested","egress":{"allowed":["10.0.5.20","fd00:5::20"],"conflicts":["10.0.5.20"]}},
	  {"host":"shop-b.example.com","layout":"foreign","reason":"db and socket are neither default",
	   "egress":{"allowed":["10.0.5.20"],"refused":["10.0.5.1: an address of this box"]}},
	  {"host":"shop-c.example.com","layout":"nested","egress":{"state":"not_nested","detail":"flat row shop-d.example.com"}},
	  {"host":"shop-d.example.com","layout":"flat"}]}]`
	if err := json.Unmarshal([]byte(body), &boxes); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()
	for _, want := range []string{
		"BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON\n",
		"ie-1  -  shop-a.example.com  nested  -  -  !10.0.5.20,fd00:5::20  -\n",
		"ie-1  -  shop-b.example.com  foreign  -  -  10.0.5.20 !refused  db and socket are neither default; egress: 10.0.5.1: an address of this box\n",
		"ie-1  -  shop-c.example.com  nested  -  -  - !box not wholly nested  egress: flat row shop-d.example.com\n",
		"ie-1  -  shop-d.example.com  flat  -  -  -  -\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Boxes that disagree about their mode get one warning naming both
// sides; a stale box is left out of it, and agreement gets none.
func TestPrintStatusLayoutWarnsWhenBoxesDisagreeAboutTheMode(t *testing.T) {
	boxes := []statusLayoutBox{
		{Box: "kass-1", Mode: "nested", Rows: []statusLayoutRow{{Host: "a.example.com", Layout: "nested"}}},
		{Box: "kass-2", Mode: "none", Rows: []statusLayoutRow{{Host: "b.example.com", Layout: "flat"}}},
		{Box: "kass-3", Mode: "flat", Rows: []statusLayoutRow{{Host: "c.example.com", Layout: "flat"}}},
		{Box: "kass-4", Mode: "none", Stale: true, Rows: []statusLayoutRow{{Host: "d.example.com", Layout: "flat"}}},
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()
	want := "WARNING: kass-1 is nested while kass-2 and kass-3 are not: an instance placed or moved onto a box that is not nested starts flat there."
	if !strings.Contains(out, want) {
		t.Fatalf("disagreeing boxes not warned about:\n%s", out)
	}
	if strings.Contains(out, "kass-4") && strings.Contains(out[strings.Index(out, "WARNING"):], "kass-4") {
		t.Errorf("a stale box was counted:\n%s", out)
	}
	buf.Reset()
	printStatusLayout(&buf, boxes[:1])
	if strings.Contains(buf.String(), "WARNING") {
		t.Errorf("an agreeing fleet warned:\n%s", buf.String())
	}
}

// A box nested by default is marked on its name; a box the default has not
// reached says why under the table; a stale box's reason is not repeated.
func TestPrintStatusLayoutSaysNestedByDefaultAndWhyNot(t *testing.T) {
	boxes := []statusLayoutBox{
		{Box: "kass-1", Mode: "nested", Default: true, Rows: []statusLayoutRow{{Host: "a.example.com", Layout: "nested"}}},
		{Box: "kass-2", Mode: "none", DefaultBlocked: "isolation not ready: probe: pid1 fail", Rows: []statusLayoutRow{{Host: "b.example.com", Layout: "flat"}}},
		{Box: "kass-3", Mode: "none", Stale: true, DefaultBlocked: "no activator is armed on this box, so nothing could wake nested", Rows: []statusLayoutRow{{Host: "c.example.com", Layout: "flat"}}},
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()
	// These boxes carry no region (an older console): the REGION cell is
	// the table's dash.
	if !strings.Contains(out, "kass-1 (nested by default)  -  a.example.com  nested") {
		t.Errorf("nested by default not marked on the box:\n%s", out)
	}
	if !strings.Contains(out, "kass-2 is not nested by default: isolation not ready: probe: pid1 fail") {
		t.Errorf("blocked reason missing:\n%s", out)
	}
	if strings.Contains(out, "kass-3 is not nested by default") {
		t.Errorf("a stale box's reason was repeated:\n%s", out)
	}
}

// TestStatusLayoutShowsSize (#329): the SIZE column sits between LAYOUT and
// EGRESS and shows each row's size cell as its box sent it: a size, an
// in-force size and the pending one joined by ">", or a word. A row from an
// older box, which has no size key, reads "-". One footnote explains ">",
// and only when some cell holds one.
func TestStatusLayoutShowsSize(t *testing.T) {
	var boxes []statusLayoutBox
	body := `[{"box":"ie-1","mode":"nested","rows":[
	  {"host":"shop-a.example.com","layout":"nested","size":"large"},
	  {"host":"shop-b.example.com","layout":"nested","size":"large>small"},
	  {"host":"shop-c.example.com","layout":"nested","size":"swap"},
	  {"host":"shop-d.example.com","layout":"flat"}]},
	 {"box":"ie-2","mode":"nested","rows":[
	  {"host":"shop-e.example.com","layout":"nested","size":"standard>xlarge"}]}]`
	if err := json.Unmarshal([]byte(body), &boxes); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printStatusLayout(&buf, boxes)
	out := buf.String()
	if !strings.HasPrefix(out, "BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON\n") {
		t.Fatalf("heading is not the draft, byte for byte:\n%s", out)
	}
	for _, want := range []string{
		"ie-1  -  shop-a.example.com  nested  -  large  -  ",
		"ie-1  -  shop-b.example.com  nested  -  large>small  -  ",
		"ie-1  -  shop-c.example.com  nested  -  swap  -  ",
		"ie-1  -  shop-d.example.com  flat  -  -  -  ",
		"ie-2  -  shop-e.example.com  nested  -  standard>xlarge  -  ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	footnote := "A size after > is the wanted size. A larger size takes effect at the instance's next start or deploy; a smaller size waits for a cold start. Restart the instance to apply the new memory size now.\n"
	if n := strings.Count(out, footnote); n != 1 {
		t.Errorf("the > footnote printed %d times, want once:\n%s", n, out)
	}

	// No ">" anywhere: no footnote.
	buf.Reset()
	printStatusLayout(&buf, []statusLayoutBox{{Box: "ie-1", Mode: "nested", Rows: []statusLayoutRow{
		{Host: "shop-a.example.com", Layout: "nested", Size: "large"},
		{Host: "shop-b.example.com", Layout: "nested", Size: "?"},
		{Host: "shop-c.example.com", Layout: "flat"},
	}}})
	if strings.Contains(buf.String(), "takes effect") {
		t.Errorf("a footnote with no > cell:\n%s", buf.String())
	}
}

func TestStatusLayoutSandbox(t *testing.T) {
	var boxes []statusLayoutBox
	raw := `[{"box":"fresh","exec_sandbox":{"configured":"auto","effective":"gvisor","runsc":{"version":"release-20261102.0","sha256":"pin"},"ready":false,"blocked":"probe-blocked"},"rows":[{"host":"demo.example.com","layout":"nested","size":"small","sandbox":"gvisor"},{"host":"sleep.example.com","layout":"nested"}]},{"box":"old","rows":[]},{"box":"stale","stale":true,"exec_sandbox":{"configured":"gvisor","effective":"gvisor","ready":true},"rows":[]},{"box":"unset","exec_sandbox":{"configured":"unset","effective":"systemd","ready":false,"blocked":"EXEC-SANDBOX-UNSET"},"rows":[]}]`
	if err := json.Unmarshal([]byte(raw), &boxes); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printStatusLayout(&out, boxes)
	for _, want := range []string{"LAYOUT  INSTANCE-SANDBOX  SIZE", "nested  gvisor  small", "nested  -", "fresh exec-sandbox: configured=auto effective=gvisor ready=false runsc=release-20261102.0 sha256=pin blocked=probe-blocked", "old exec-sandbox: unknown", "stale exec-sandbox: unknown (stale report)",
		// A demo box with no sandbox named (gVisor flagship plan, slice 2.1).
		"unset exec-sandbox: unset on a demo box\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, &out)
		}
	}
	if strings.Count(out.String(), "exec-sandbox:") != 4 {
		t.Fatalf("expected one line per box: %s", &out)
	}
}

// #990: one line per box saying whether instances there can call another
// app on the same box by hostname, from the console's JSON.
func TestStatusLayoutSameBoxCalls(t *testing.T) {
	var boxes []statusLayoutBox
	raw := `[{"box":"leo","edge_fence":{"state":"on"},"rows":[]},` +
		`{"box":"ec2","edge_fence":{"state":"off","reason":"no public address on this box"},"rows":[]},` +
		`{"box":"held","edge_fence":{"state":"off","reason":"turned off with CARLOS_EDGE_FENCE=off"},"rows":[]},` +
		`{"box":"old","rows":[]},` +
		`{"box":"stale","stale":true,"edge_fence":{"state":"on"},"rows":[]}]`
	if err := json.Unmarshal([]byte(raw), &boxes); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	printStatusLayout(&out, boxes)
	for _, want := range []string{
		"leo same-box calls: on\n",
		"ec2 same-box calls: off (no public address on this box)\n",
		"held same-box calls: off (turned off with CARLOS_EDGE_FENCE=off)\n",
		"old same-box calls: unknown\n",
		"stale same-box calls: unknown (stale report)\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q:\n%s", want, &out)
		}
	}
	if n := strings.Count(out.String(), "same-box calls:"); n != 5 {
		t.Fatalf("%d same-box lines, want one per box:\n%s", n, &out)
	}
}
