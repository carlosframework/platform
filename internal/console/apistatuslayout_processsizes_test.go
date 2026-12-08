package console

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// The worker cells the console adds to `carlos status --layout` and the
// instances list (#1743, plan 2026-12-07 Task 16; spec §6.7): a box whose
// agent predates process sizes sends web's size cell alone, and the
// console adds " <worker>:shared" for each wanted worker the cell does not
// name. App shop on fleet pi, workers sidekiq and mail-jobs.

// TestLegacyHeartbeatShowsShared: wanted sidekiq=12g and a heartbeat cell
// 12g: the row's size is "12g sidekiq:shared"; a cell that already names
// the worker passes through; with no wanted size, or no read-back, the
// cell is untouched.
func TestLegacyHeartbeatShowsShared(t *testing.T) {
	sidekiq := map[string]string{"sidekiq": "12g"}
	both := map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}
	for _, c := range []struct {
		name, cell string
		wanted     map[string]string
		want       string
	}{
		{"a legacy cell", "12g", sidekiq, "12g sidekiq:shared"},
		{"a cell that names the worker", "12g sidekiq:12g", sidekiq, "12g sidekiq:12g"},
		{"a pending worker size", "12g sidekiq:8g>12g", sidekiq, "12g sidekiq:8g>12g"},
		{"no wanted size", "12g", nil, "12g"},
		{"no wanted size, a worker cell", "12g sidekiq:12g", nil, "12g sidekiq:12g"},
		{"no read-back", "", sidekiq, ""},
		{"not awake", "-", sidekiq, "-"},
		{"two workers, one named", "12g sidekiq:12g", both, "12g sidekiq:12g mail-jobs:shared"},
		{"two workers, none named", "large", both, "large mail-jobs:shared sidekiq:shared"},
	} {
		if got := sizeCellWithShared(c.cell, c.wanted); got != c.want {
			t.Errorf("%s: sizeCellWithShared(%q, %v) = %q; want %q", c.name, c.cell, c.wanted, got, c.want)
		}
	}
}

// TestProcessInForceCell is the instances list's process_in_force: the
// worker half of the cell, shared added as for the layout.
func TestProcessInForceCell(t *testing.T) {
	sidekiq := map[string]string{"sidekiq": "12g"}
	for _, c := range []struct {
		cell   string
		wanted map[string]string
		want   string
	}{
		{"12g sidekiq:12g", sidekiq, "sidekiq:12g"},
		{"12g sidekiq:8g>12g", sidekiq, "sidekiq:8g>12g"},
		{"12g", sidekiq, "sidekiq:shared"},
		{"12g", nil, ""},
		{"", sidekiq, ""},
		{"-", sidekiq, ""},
	} {
		if got := processInForceCell(c.cell, c.wanted); got != c.want {
			t.Errorf("processInForceCell(%q, %v) = %q; want %q", c.cell, c.wanted, got, c.want)
		}
	}
}

// TestSizeCellWhitespaceOnly: a cell of only whitespace names no size, so
// it passes through as "" and "-" do, and the instances list shows no
// process_in_force for it. It used to panic slicing its fields.
func TestSizeCellWhitespaceOnly(t *testing.T) {
	sidekiq := map[string]string{"sidekiq": "12g"}
	for _, cell := range []string{" ", "  ", "\t", " \n "} {
		if got := sizeCellWithShared(cell, sidekiq); got != cell {
			t.Errorf("sizeCellWithShared(%q) = %q; want it unchanged", cell, got)
		}
		if got := processInForceCell(cell, sidekiq); got != "" {
			t.Errorf("processInForceCell(%q) = %q; want \"\"", cell, got)
		}
	}
}

// TestBoxJoinProcessInForceNeedsTheVouchingBox: a size cell names no
// tenant, so it is read only from the box whose rollout view vouches for
// the host, and never from a refused view.
func TestBoxJoinProcessInForceNeedsTheVouchingBox(t *testing.T) {
	sidekiq := map[string]string{"sidekiq": "12g"}
	j := boxJoin{sizeCells: map[string]boxSizeCell{pzHost: {box: "pi-1", cell: "12g sidekiq:12g"}}}
	if got := j.processInForce(pzHost, &rolloutView{Box: "pi-1"}, sidekiq); got != "sidekiq:12g" {
		t.Fatalf("the vouching box = %q", got)
	}
	for name, ro := range map[string]*rolloutView{"no view": nil, "another box": {Box: "pi-2"}, "a refused view": {Box: "pi-1", refused: true}} {
		if got := j.processInForce(pzHost, ro, sidekiq); got != "" {
			t.Errorf("%s: %q; want nothing", name, got)
		}
	}
	if got := j.processInForce("shop-b.example.com", &rolloutView{Box: "pi-1"}, sidekiq); got != "" {
		t.Errorf("a host with no cell: %q", got)
	}
}

// pzLayoutBeat is pi-1's heartbeat with shop-a reported awake on it, its
// size cell cell.
func pzLayoutBeat(t *testing.T, fx *consoleFixture, cell string) {
	t.Helper()
	pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) {
		m.Layout.Rows = map[string]status.RowLayout{pzHost: {Layout: "nested", Size: cell}}
		m.Rollout = &status.RolloutReport{Hosts: map[string]status.HostRollout{
			pzHost: {Account: fx.sqid, App: "shop", Serving: "r1", Installed: "r1", Awake: true}}}
	})
}

// pzLayoutSize is shop-a's size cell in the status layout reply.
func pzLayoutSize(t *testing.T, fx *consoleFixture, token string) string {
	t.Helper()
	code, body := getBearer(t, fx.ts.URL+"/api/cli/status/layout", token)
	if code != http.StatusOK {
		t.Fatalf("GET /api/cli/status/layout = %d %s", code, body)
	}
	var reply apiStatusLayoutReply
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	for _, b := range reply.Boxes {
		for _, r := range b.Rows {
			if r.Host == pzHost {
				return r.Size
			}
		}
	}
	t.Fatalf("no row for %s in %s", pzHost, body)
	return ""
}

// TestStatusLayoutAddsSharedCells drives the layout door: a legacy cell of
// a sized app's host gains its shared worker cell; an unsized app's cell
// is the box's own.
func TestStatusLayoutAddsSharedCells(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-layout-shared")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	pzLayoutBeat(t, fx, "12g")
	if got := pzLayoutSize(t, fx, token); got != "12g" {
		t.Fatalf("an unsized app's cell = %q; want 12g", got)
	}
	pzSet(t, fx, "sidekiq", "12g")
	if got := pzLayoutSize(t, fx, token); got != "12g sidekiq:shared" {
		t.Fatalf("a legacy cell of a sized app = %q", got)
	}
	pzLayoutBeat(t, fx, "12g sidekiq:12g")
	if got := pzLayoutSize(t, fx, token); got != "12g sidekiq:12g" {
		t.Fatalf("a cell that names the worker = %q", got)
	}
}

// pzListRecord is shop-a's record in the instances list reply, as raw
// fields.
func pzListRecord(t *testing.T, fx *consoleFixture, token string) map[string]json.RawMessage {
	t.Helper()
	code, body := getBearer(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/instances", token)
	if code != http.StatusOK {
		t.Fatalf("GET instances = %d %s", code, body)
	}
	var reply struct {
		Records []map[string]json.RawMessage `json:"instances"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	for _, r := range reply.Records {
		if string(r["host"]) == `"`+pzHost+`"` {
			return r
		}
	}
	t.Fatalf("no record for %s in %s", pzHost, body)
	return nil
}

// TestInstancesListCarriesProcessSizes: the list's record of a sized app
// carries process_sizes (the table) and process_in_force (its box's worker
// cells); an unsized app's record carries neither field.
func TestInstancesListCarriesProcessSizes(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pz-list")
	pzLayoutBeat(t, fx, "12g")
	rec := pzListRecord(t, fx, token)
	if _, has := rec["process_sizes"]; has {
		t.Fatalf("an unsized app's record carries process_sizes: %s", rec["process_sizes"])
	}
	if _, has := rec["process_in_force"]; has {
		t.Fatalf("an unsized app's record carries process_in_force: %s", rec["process_in_force"])
	}
	pzSet(t, fx, "sidekiq", "12g")
	rec = pzListRecord(t, fx, token)
	if got := string(rec["process_sizes"]); got != `{"sidekiq":"12g"}` {
		t.Fatalf("process_sizes = %s", got)
	}
	if got := string(rec["process_in_force"]); got != `"sidekiq:shared"` {
		t.Fatalf("process_in_force of a legacy cell = %s", got)
	}
	pzLayoutBeat(t, fx, "12g sidekiq:8g>12g")
	var inForce string
	if err := json.Unmarshal(pzListRecord(t, fx, token)["process_in_force"], &inForce); err != nil || inForce != "sidekiq:8g>12g" {
		t.Fatalf("process_in_force of a pending size = %q, %v", inForce, err)
	}
	// A box whose report is stale vouches for nothing.
	pzBeatAt(t, fx, "pi", "pi-1", 32768, time.Now().Add(-time.Hour), nil)
	if _, has := pzListRecord(t, fx, token)["process_in_force"]; has {
		t.Fatal("a stale box's cell was shown")
	}
}
