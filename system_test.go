package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Wiring and policy are two facts, and the output keeps them apart. An
// operator debugging "nothing is scanning" needs to know which half is
// missing; one "healthy" line would send half of them to the wrong place.
func TestPrintSystemAntivirusSeparatesWiringFromPolicy(t *testing.T) {
	fresh := "ClamAV 1.4.1/27500/" + time.Now().Format(time.ANSIC)

	// Not wired at all.
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{})
	if out := b.String(); !strings.Contains(out, "no engine is wired") ||
		!strings.Contains(out, "CARLOS_CLAMD_ADDR") {
		t.Fatalf("unwired output does not name the wiring:\n%s", out)
	}

	// Wired, switched off. Names the COMMAND, not the variable — this half is
	// restartless and an operator sent to a unit file would be sent wrong.
	var b2 bytes.Buffer
	printSystemAntivirus(&b2, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: fresh, Enabled: false,
	})
	out2 := b2.String()
	if !strings.Contains(out2, "scanning is OFF") ||
		!strings.Contains(out2, "carlos system antivirus enable") {
		t.Fatalf("disabled output does not name the command:\n%s", out2)
	}
	if strings.Contains(out2, "CARLOS_CLAMD_ADDR") {
		t.Fatalf("a wired-but-off deployment was told to fix its wiring:\n%s", out2)
	}

	// Wired and on.
	var b3 bytes.Buffer
	printSystemAntivirus(&b3, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: fresh,
		Enabled: true, By: "op@example.com", At: "2026-09-02T08:00:00Z",
	})
	out3 := b3.String()
	if !strings.Contains(out3, "scanning is ON") || !strings.Contains(out3, "op@example.com") {
		t.Fatalf("enabled output:\n%s", out3)
	}
	// And it must not imply anything is being scanned yet.
	if !strings.Contains(out3, "scans nothing") {
		t.Fatalf("enabled output implies coverage it does not have:\n%s", out3)
	}
}

// An engine that is wired but not answering is its own state, distinct from
// both "no engine" and "switched off".
func TestPrintSystemAntivirusReportsUnreachableEngine(t *testing.T) {
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineError: "dial tcp scanner:3310: connection refused", Enabled: true,
	})
	out := b.String()
	if !strings.Contains(out, "not answering") {
		t.Fatalf("an unreachable engine was not reported:\n%s", out)
	}
	// The policy half still reports, because it is still true.
	if !strings.Contains(out, "scanning is ON") {
		t.Fatalf("an engine failure hid the recorded policy:\n%s", out)
	}
}

// A record the console could not read is not "off". Reporting it as off would
// be a guess, on the one command an operator runs to find out what is true.
func TestPrintSystemAntivirusReportsUnreadableRecord(t *testing.T) {
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", RecordError: "schema 99 is not 1",
	})
	out := b.String()
	if !strings.Contains(out, "could not be read") {
		t.Fatalf("an unreadable record was not reported:\n%s", out)
	}
	if strings.Contains(out, "scanning is OFF") {
		t.Fatalf("an unreadable record was reported as off:\n%s", out)
	}
}

// Stale definitions are called out here too, not only in store scan status: a
// deployment-wide view is where an operator would notice freshclam had died.
func TestPrintSystemAntivirusWarnsOnStaleSignatures(t *testing.T) {
	old := "ClamAV 1.4.1/27000/" + time.Now().Add(-90*24*time.Hour).Format(time.ANSIC)
	var b bytes.Buffer
	printSystemAntivirus(&b, apiSystemAntivirusReply{
		Wired: true, EngineWired: "clamav", Signature: old, Enabled: true,
		MaxSignatureAgeSeconds: int64((168 * time.Hour) / time.Second),
	})
	if !strings.Contains(b.String(), "days old") {
		t.Fatalf("stale definitions were not called out:\n%s", b.String())
	}
}
