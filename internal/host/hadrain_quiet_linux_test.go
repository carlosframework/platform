package host

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
)

// The verb's side of #1062: a box whose recovery never clears fails the
// move at the bound, so the drain verb returns at once with the failed
// report naming the host; group-maintenance status names it too, under
// drain.waiting; and drain --cancel ends the drain.
func TestDrainVerbQuiesceGivesUpAndStatusNamesTheHosts(t *testing.T) {
	act, ed, marks := healthyDrain()
	d, clk, _ := quietDriver(act, ed, marks)
	act.quiet = func() activator.DrainQuiet {
		clk.poll()
		return activator.DrainQuiet{Recovering: 1}
	}
	act.named = func() activator.DrainQuietHosts {
		return activator.DrainQuietHosts{Recovering: []string{"lost.example.com"}}
	}
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	rep, err := runDrainVerb(t, cmd, "drain", "t1")
	if !errors.Is(err, errDrainFailed) || rep == nil || rep.Result != "failed" || !strings.Contains(strings.Join(rep.Reasons, ";"), "recovering 1 (lost.example.com)") {
		t.Fatalf("drain: %+v %v", rep, err)
	}
	out, err := runMaintenanceVerb(cmd, "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	var st groupMaintenanceStatus
	must(t, json.Unmarshal(out, &st))
	w := st.Drain.Waiting
	if st.Drain.State != "known" || *st.Drain.Result != "failed" || w == nil || w.Step != "quiesce" || !w.GaveUp || w.Quiet.Recovering != 1 || !slices.Equal(w.Hosts.Recovering, []string{"lost.example.com"}) {
		t.Fatalf("status: %s", out)
	}
	if _, err := runDrainVerb(t, cmd, "drain-cancel", "t1"); err != nil {
		t.Fatal(err)
	}
	out, err = runMaintenanceVerb(cmd, "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	st = groupMaintenanceStatus{}
	must(t, json.Unmarshal(out, &st))
	if st.Drain.Waiting != nil || l.read().Present {
		t.Fatalf("status after cancel: %s", out)
	}
}

// Astra's P2 on #1062: names are not bounded by their count alone. Owed
// keys that are not a lock's are named whole, and a 500-byte key of '<'
// encodes to 3000 bytes; with every count full of them the status verb's
// whole answer still fits its 8192 bytes, the counts stay exact, the
// truncation is marked, and the refusal still names the counter.
func TestDrainVerbStatusBoundsHostileNames(t *testing.T) {
	hostile := func(c byte) []string {
		var out []string
		for i := range 5 {
			out = append(out, strings.Repeat("<", 500)+string(rune('a'+i))+string(c))
		}
		return out
	}
	act, ed, marks := healthyDrain()
	d, clk, _ := quietDriver(act, ed, marks)
	act.quiet = func() activator.DrainQuiet {
		clk.poll()
		return activator.DrainQuiet{Waking: 5, Stopping: 5, Recovering: 5, Owed: 5}
	}
	act.named = func() activator.DrainQuietHosts {
		return activator.DrainQuietHosts{Waking: hostile('w'), Stopping: hostile('s'), Recovering: hostile('r'), Owed: hostile('o')}
	}
	cmd, l := verbDrain(t, d)
	d.fence = l.read
	rep, err := runDrainVerb(t, cmd, "drain", "t1")
	if !errors.Is(err, errDrainFailed) || rep == nil || !strings.Contains(strings.Join(rep.Reasons, ";"), "recovering 5") {
		t.Fatalf("drain: %+v %v", rep, err)
	}
	out, err := runMaintenanceVerb(cmd, "status", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) > 8192 {
		t.Fatalf("status is %d bytes", len(out))
	}
	var st groupMaintenanceStatus
	must(t, json.Unmarshal(out, &st))
	w := st.Drain.Waiting
	if w == nil || !w.GaveUp || !w.Truncated || w.Quiet != (activator.DrainQuiet{Waking: 5, Stopping: 5, Recovering: 5, Owed: 5}) {
		t.Fatalf("status: %s", out)
	}
	for _, names := range [][]string{w.Hosts.Waking, w.Hosts.Stopping, w.Hosts.Recovering, w.Hosts.Owed} {
		for _, n := range names {
			if len(n) > drainNameMaxBytes+len(drainNameCut) || !strings.HasSuffix(n, drainNameCut) {
				t.Fatalf("name not cut: %d bytes", len(n))
			}
		}
	}
	if len(w.Hosts.Waking) == 0 {
		t.Fatal("the budget dropped every name, the first count's too")
	}
	if got := w.describe(); !strings.Contains(got, "recovering 5") || !strings.Contains(got, "owed 5") {
		t.Fatalf("describe %q", got)
	}
}
