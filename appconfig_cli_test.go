package main

// printRestartNotice against the console's classifier buckets: additive,
// so an older console's answer prints exactly what it always printed, and a
// newer one's buckets replace the legacy hosts lines rather than repeat
// them. printRestartNotice is a pure writer, so these call it directly.

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// TestRestartNoticeOldConsoleUnchanged pins today's output byte for byte
// for an answer with only the legacy fields.
func TestRestartNoticeOldConsoleUnchanged(t *testing.T) {
	var b bytes.Buffer
	printRestartNotice(&b, "relay", restartFromAPI(&apiConfigRestart{Known: true,
		Hosts: []apiConfigRestartHost{
			{Host: "addr.shop.example.com"},
			{Host: "unit.shop.example.com", Unit: "shop.service"},
		},
		Unresolved:  []string{"bad.shop.example.com"},
		Undelivered: []string{"plain.shop.example.com"},
		Blocked:     []apiConfigBlockedHost{{Host: "stamp.shop.example.com", Reason: "socket"}},
	}))
	want := "note: addr.shop.example.com has the file but is still running the old values. carlos routes to this process without owning it. Restart to fix.\n" +
		"note: unit.shop.example.com has the file but is still running the old values. carlos restart --app relay cycles shop.service.\n" +
		"note: could not tell whether bad.shop.example.com picked this up. Its config bundle would not load.\n" +
		"note: this write did not reach plain.shop.example.com. No pass delivers config to it. If a systemd unit runs its process, name it on the box (carlos route --unit); if the app's own supervisor reads a delivered file, opt the bundle in (carlos env exec-delivery --app relay file).\n" +
		"note: delivery to stamp.shop.example.com is blocked: socket\n" +
		"(this machine's routes only)\n"
	if got := b.String(); got != want {
		t.Fatalf("legacy notice changed:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// TestRestartNoticeNewBuckets: each bucket's host is printed once, in
// bucket order (self, yours, starting, unseen); a legacy host a bucket
// already names is not printed again, and one no bucket names still is.
func TestRestartNoticeNewBuckets(t *testing.T) {
	var b bytes.Buffer
	printRestartNotice(&b, "relay", restartFromAPI(&apiConfigRestart{Known: true,
		Hosts: []apiConfigRestartHost{{Host: "addr.shop.example.com"}, {Host: "stray.shop.example.com"}},
		Self:  []apiConfigReachHost{{Host: "sock.shop.example.com"}},
		Yours: []apiConfigReachHost{
			{Host: "addr.shop.example.com", How: "addr"},
			{Host: "worker.shop.example.com", How: "sidecar"},
		},
		Starting: []apiConfigReachHost{
			{Host: "nap.shop.example.com", Why: "asleep"},
			{Host: "boot.shop.example.com", Why: "not-running"},
		},
		Unseen:      []string{"remote.shop.example.com"},
		Undelivered: []string{"plain.shop.example.com"},
	}))
	got := b.String()
	order := []string{
		"sock.shop.example.com will get the new values",
		"addr.shop.example.com has the file but is still running the old values",
		"worker.shop.example.com is a background worker. carlos can't tell from here whether it has picked up the new values",
		"nap.shop.example.com is asleep",
		"boot.shop.example.com is not running",
		"could not tell whether remote.shop.example.com got the new values. it is not listed on this machine.",
		"stray.shop.example.com has the file",
		"did not reach plain.shop.example.com",
		restartCopyScope,
	}
	at := -1
	for _, want := range order {
		i := strings.Index(got, want)
		if i < 0 {
			t.Fatalf("output lacks %q:\n%s", want, got)
		}
		if i < at {
			t.Fatalf("%q is out of order:\n%s", want, got)
		}
		at = i
	}
	for _, h := range []string{"sock", "addr", "worker", "nap", "boot", "remote", "stray", "plain"} {
		if n := strings.Count(got, h+".shop.example.com"); n != 1 {
			t.Errorf("%s named %d times, want once:\n%s", h, n, got)
		}
	}
	if n := strings.Count(got, "\n"); n != len(order) {
		t.Errorf("output has %d lines, want %d:\n%s", n, len(order), got)
	}
	for _, dash := range []string{"\u2014", "\u2013"} {
		for _, s := range []string{restartCopySelf, restartCopyYoursSidecar, restartCopyAsleep, restartCopyStarting, restartCopyUnseen, restartCopyCouldNotWorkOut} {
			if strings.Contains(s, dash) {
				t.Errorf("copy %q carries a dash", s)
			}
		}
	}
}

// A bucket-only answer (nothing in the legacy fields) still speaks: a
// socket route that delivery restarts is news worth a line.
func TestRestartNoticeBucketsAloneAreNotEmpty(t *testing.T) {
	var b bytes.Buffer
	printRestartNotice(&b, "relay", restartFromAPI(&apiConfigRestart{Known: true,
		Self: []apiConfigReachHost{{Host: "sock.shop.example.com"}}}))
	if !strings.Contains(b.String(), "sock.shop.example.com") {
		t.Fatalf("bucket-only answer printed %q", b.String())
	}
}

// TestRestartNoticeUnresolvedRoutes (branch review P2-1): the console's
// whole Unresolved bucket is printed, each host once, and a legacy
// Unresolved or Hosts line for a host it names is not printed again; a
// legacy Unresolved host it does not name still is. The JSON is the
// console's wire shape (reachWire; TestEnvOutcomeMatchesCLIWire pins the
// console side of the same names).
func TestRestartNoticeUnresolvedRoutes(t *testing.T) {
	raw := `{"known":true,
		"hosts":[{"host":"clash.shop.example.com"}],
		"unresolved":["bound.shop.example.com","old.shop.example.com"],
		"unresolved_routes":[{"host":"bound.shop.example.com"},{"host":"clash.shop.example.com"},{"host":"gone.shop.example.com"}]}`
	var r apiConfigRestart
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	printRestartNotice(&b, "relay", restartFromAPI(&r))
	want := "note: could not tell whether bound.shop.example.com will get the new values. carlos could not work out the settings it would get.\n" +
		"note: could not tell whether clash.shop.example.com will get the new values. carlos could not work out the settings it would get.\n" +
		"note: could not tell whether gone.shop.example.com will get the new values. carlos could not work out the settings it would get.\n" +
		"note: could not tell whether old.shop.example.com picked this up. Its config bundle would not load.\n" +
		restartCopyScope + "\n"
	if got := b.String(); got != want {
		t.Fatalf("notice:\n%s\nwant:\n%s", got, want)
	}
	// Unresolved alone is still a notice: the classifier said something.
	b.Reset()
	printRestartNotice(&b, "relay", restartFromAPI(&apiConfigRestart{Known: true,
		UnresolvedRoutes: []apiConfigReachHost{{Host: "bound.shop.example.com"}}}))
	if !strings.Contains(b.String(), "bound.shop.example.com will get the new values. carlos could not work out") {
		t.Fatalf("unresolved-only answer printed %q", b.String())
	}
}

// TestRestartNoticeClaimsNoMoreThanItKnows (branch review P2-5): the CLI
// classifies over local facts only (no management, no sleep), so the Self
// line is an expectation that covers a next wake, and the sidecar line
// never says carlos will not restart it.
func TestRestartNoticeClaimsNoMoreThanItKnows(t *testing.T) {
	var b bytes.Buffer
	printRestartNotice(&b, "relay", restartFromAPI(&apiConfigRestart{Known: true,
		Self:  []apiConfigReachHost{{Host: "sock.shop.example.com"}},
		Yours: []apiConfigReachHost{{Host: "worker.shop.example.com", How: "sidecar"}},
	}))
	got := b.String()
	for _, want := range []string{
		"note: sock.shop.example.com will get the new values. carlos expects it to restart by itself, or to pick them up when it next wakes.\n",
		"note: worker.shop.example.com is a background worker. carlos can't tell from here whether it has picked up the new values. check that it is running them, and restart the app if not.\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("notice lacks %q:\n%s", want, got)
		}
	}
	for _, over := range []string{"will restart it", "will not restart", "won't restart", "does not restart"} {
		if strings.Contains(got, over) {
			t.Errorf("notice claims %q from local facts:\n%s", over, got)
		}
	}
}
