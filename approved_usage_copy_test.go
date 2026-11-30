// approved_usage_copy_test.go
package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
)

// The copy gate of `carlos usage` (instance usage plan Task 7). The approved
// strings live in docs/superpowers/notes/instance-usage-copy.md; each test
// here reads that file and checks the code and the docs against it, so a
// change on either side fails until the other follows.
const usageCopyPath = "docs/superpowers/notes/instance-usage-copy.md"

// usageCopySection is the first fenced block under heading (a "## X." prefix).
func usageCopySection(t *testing.T, heading string) string {
	t.Helper()
	raw, err := os.ReadFile(usageCopyPath)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\n## "+heading)
	if !ok {
		t.Fatalf("%s has no section %q", usageCopyPath, heading)
	}
	_, rest, ok = strings.Cut(rest, "\n```")
	if !ok {
		t.Fatalf("section %q has no fenced block", heading)
	}
	_, rest, _ = strings.Cut(rest, "\n")
	block, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatalf("section %q has an unclosed block", heading)
	}
	return block
}

func TestApprovedUsageHelp(t *testing.T) {
	if got, want := usageUsage, usageCopySection(t, "E. CLI usage text"); got != want {
		t.Fatalf("usageUsage = %q, want %q", got, want)
	}
	if usageMonthHelp != "month to show, YYYY-MM (default: this month)" || usageJSONHelp != "print the API's answer as JSON" {
		t.Fatalf("flag help = %q, %q", usageMonthHelp, usageJSONHelp)
	}
}

func TestApprovedUsageLines(t *testing.T) {
	var buf bytes.Buffer
	if err := printUsageStart(&buf, "2027-01"); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), usageCopySection(t, "D. A month before counting started"); got != want {
		t.Fatalf("copy D = %q, want %q", got, want)
	}

	empty := usageAnswer{App: "patrix-sites", Month: "2027-01", From: "2027-01-01T00:00:00Z", To: "2027-02-01T00:00:00Z", ReadAt: "2027-01-14T13:05:00Z"}
	now := time.Date(2027, 1, 14, 13, 6, 0, 0, time.UTC)
	buf.Reset()
	if err := printUsage(&buf, empty, now); err != nil {
		t.Fatal(err)
	}
	if got, want := buf.String(), usageCopySection(t, "C. No traffic counted"); got != want {
		t.Fatalf("copy C = %q, want %q", got, want)
	}

	// Copy A and B: the headline, the caveat line and the table header.
	full := usageAnswer{App: "patrix-sites", Month: "2027-01", From: "2027-01-01T00:00:00Z", To: "2027-02-01T00:00:00Z",
		Instances: []usageInstance{{Host: "alpha.patrix.site", BytesOut: 15245075046, Requests: 1204331},
			{Host: "beta.patrix.site", BytesOut: 327155712, Requests: 40112}},
		Unattributed: usageTotals{BytesOut: 1, Requests: 1},
		Total:        usageTotals{BytesOut: 15573384192, Requests: 1244531}, ReadAt: "2027-01-14T13:05:30Z"}
	buf.Reset()
	if err := printUsage(&buf, full, now); err != nil {
		t.Fatal(err)
	}
	a := usageCopySection(t, "A. Human output, current month")
	for _, line := range strings.Split(a, "\n")[:2] {
		if !strings.Contains(buf.String(), line+"\n") {
			t.Errorf("copy A line %q is not in the output:\n%s", line, buf.String())
		}
	}
	if !strings.Contains(buf.String(), "  Instance                 Sent     Requests\n") ||
		!strings.Contains(buf.String(), "  Not tied to an instance  ") {
		t.Errorf("copy A table header or unattributed row missing:\n%s", buf.String())
	}

	past := full
	past.Month, past.From, past.To = "2026-12", "2026-12-01T00:00:00Z", "2027-01-01T00:00:00Z"
	past.Total = usageTotals{BytesOut: 10523451801, Requests: 802114}
	buf.Reset()
	if err := printUsage(&buf, past, now); err != nil {
		t.Fatal(err)
	}
	b := usageCopySection(t, "B. Human output, a past month")
	if !strings.HasPrefix(buf.String(), b) {
		t.Fatalf("copy B = %q, want it to start with %q", buf.String(), b)
	}
}

func TestApprovedUsageDocsSection(t *testing.T) {
	want := usageCopySection(t, "H. Docs section")
	// The two indented examples become ```sh fences in docs/site/cli.md.
	cli, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	_, got, ok := strings.Cut(string(cli), "### carlos usage\n")
	if !ok {
		t.Fatal("docs/site/cli.md has no ### carlos usage")
	}
	got, _, _ = strings.Cut(got, "\n### ")
	got = "### carlos usage\n" + got
	// Reduce both to their prose lines: drop blank lines, indented examples
	// and fence lines, and compare the examples apart.
	prose := func(s string) (text string, examples []string) {
		var lines []string
		for _, l := range strings.Split(s, "\n") {
			switch {
			case strings.TrimSpace(l) == "" || strings.HasPrefix(l, "```"):
			case strings.HasPrefix(l, "    "):
				examples = append(examples, strings.TrimSpace(l))
			case strings.HasPrefix(l, "carlos usage") || strings.HasPrefix(l, "carlos services"):
				examples = append(examples, l)
			default:
				lines = append(lines, l)
			}
		}
		return strings.Join(lines, "\n"), examples
	}
	wt, we := prose(want)
	gt, ge := prose(got)
	if wt != gt {
		t.Fatalf("docs prose:\n%s\nwant:\n%s", gt, wt)
	}
	if strings.Join(we, "\n") != strings.Join(ge, "\n") {
		t.Fatalf("docs examples = %q, want %q", ge, we)
	}
}

func TestUsageCopyHasNoEmDash(t *testing.T) {
	for name, s := range map[string]string{"usageUsage": usageUsage, "needs console": usageNeedsConsole, "bad month": usageBadMonth} {
		if strings.ContainsRune(s, '—') {
			t.Errorf("%s has an em dash", name)
		}
	}
}
