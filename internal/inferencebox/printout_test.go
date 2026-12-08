package inferencebox

import (
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/inference/store"
)

// printEvidence is a small evidence the variants below change.
func printEvidence() *Evidence {
	at := time.Date(2026, 11, 30, 14, 0, 0, 0, time.UTC)
	return &Evidence{
		Reason: ReasonChanged,
		Restored: store.RestoreFacts{
			Balances:       map[string]store.Balance{"shop": {Currency: "eur", Available: 5_000_000}},
			CreditsApplied: map[string][]string{"shop": {creditA.ID}},
			SeenRevision:   7,
		},
		Fingerprint: "0123456789abcdef",
		Object: &ObjectFacts{Revision: 7, SignedAt: at, ExpiresAt: at.Add(time.Hour), GatewayBox: "box-a1",
			Credits: map[string][]string{"shop": {creditA.ID, creditB.ID}}},
		BoxLabel: "box-a1",
		Heartbeats: map[string]HeartbeatRead{"box-a1": {Body: &authority.Heartbeat{
			V: 1, Box: "box-a1", AuthorityRevision: 7, WrittenAt: at.Add(time.Minute),
			Balances:       map[string]authority.HeartbeatBalance{"shop": {Currency: "eur", Available: 5_000_000}},
			CreditsApplied: map[string][]string{"shop": {creditA.ID}},
		}}},
		CapturedAt: at.Add(2 * time.Minute),
	}
}

func hasLine(out, line string) bool {
	for _, l := range strings.Split(out, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

func TestPrintoutVariants(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Evidence)
		want   []string
		absent []string
	}{
		{
			name: "this box is the gateway_box",
			want: []string{
				"restore pending: the file changed, or the gateway restarted before a confirm",
				"gateway_box    box-a1 (the signed object names this box)",
				"restored database    last settlement none, revision 7",
				"heartbeat box-a1     written 2026-11-30 14:01:00Z, revision 7 (newest; compared",
				"                     below)",
				"  shop       1          1           2         1",
				"the gateway applies signed credits it has not restored once it serves",
			},
			absent: []string{"otherwise, do not confirm on this box", "heartbeat box-old"},
		},
		{
			name: "expired object",
			change: func(ev *Evidence) {
				ev.ObjectExpired, ev.ObjectErr = true, "authority: object expired: revision 7 expired at ..."
			},
			want: []string{
				"signed object revision 7 expired at 2026-11-30 15:00:00Z; its credits are shown",
				"for comparison only",
			},
		},
		{
			name:   "bad signature",
			change: func(ev *Evidence) { ev.Object, ev.ObjectErr = nil, "authority: object unverifiable: bad signature" },
			want: []string{
				"gateway_box    unknown",
				"signed object not shown: authority: object unverifiable: bad signature",
				"  shop       1          1           none      none",
			},
			absent: []string{"the gateway applies signed credits it has not restored once it serves"},
		},
		{
			name: "only a pending gateway's heartbeat (F9)",
			change: func(ev *Evidence) {
				ev.Heartbeats["box-a1"].Body.AuthorityError = "restore_pending: awaiting restore confirm"
			},
			want: []string{
				"heartbeat box-a1     written 2026-11-30 14:01:00Z by this gateway while pending;",
				"                     it shows the restored database, not the state before the",
				"no heartbeat from before the restore to compare with",
				"  shop       5.000000 eur        none",
				"  shop       1          none        2         1",
			},
		},
		{
			name: "a refused id is not signed-not-restored",
			change: func(ev *Evidence) {
				ev.Refused = map[string][]string{"shop": {creditB.ID}, "cafe": nil}
			},
			want:   []string{"  shop       1          1           2         0", "refused credit ids, not counted above: shop 1"},
			absent: []string{"the gateway applies signed credits it has not restored once it serves"},
		},
		{
			name: "another box, newer than this box's",
			change: func(ev *Evidence) {
				ev.Object.GatewayBox = "box-old"
				ev.Heartbeats["box-old"] = HeartbeatRead{Err: "get: timeout"}
			},
			want: []string{
				"gateway_box    box-old (the signed object names another box)",
				"moving the gateway here? confirm, then set CONSOLE_INFERENCE_BOX to box-a1",
				"heartbeat box-old    could not be read: get: timeout",
			},
		},
		{
			name: "bucket text cannot drive the terminal",
			change: func(ev *Evidence) {
				ev.Restored.Balances["sh\x1b[31mop"] = store.Balance{Currency: "e‮ur", Available: 1}
				ev.Heartbeats["box-a1"].Body.Balances["x\ry"] = authority.HeartbeatBalance{Currency: "eur"}
			},
			want: []string{"  sh?[31mop  0.000001 e?ur       none", "  x?y        none                0.000000 eur"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := printEvidence()
			if tc.change != nil {
				tc.change(ev)
			}
			out := renderEvidence(ev)
			for _, w := range tc.want {
				if !hasLine(out, w) {
					t.Errorf("missing line %q in:\n%s", w, out)
				}
			}
			for _, a := range tc.absent {
				if strings.Contains(out, a) {
					t.Errorf("unexpected %q in:\n%s", a, out)
				}
			}
			for _, l := range strings.Split(out, "\n") {
				if len([]rune(l)) > printWidth {
					t.Errorf("line over %d columns: %q", printWidth, l)
				}
				for _, r := range l {
					if r < 0x20 || r == 0x7f {
						t.Errorf("control character in %q", l)
					}
				}
			}
		})
	}
}

func TestWrapWords(t *testing.T) {
	for _, tc := range []struct {
		in    string
		width int
		want  []string
	}{
		{"", 10, []string{""}},
		{"a b c", 3, []string{"a b", "c"}},
		{"abcdefghijkl b", 5, []string{"abcdefghijkl", "b"}},
	} {
		if got := wrapWords(tc.in, tc.width); strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("wrapWords(%q, %d) = %q, want %q", tc.in, tc.width, got, tc.want)
		}
	}
}
