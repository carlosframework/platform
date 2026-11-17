package codehealth

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// repoTree is the tree the ratchet covers: this module and launchctx.
func repoTree(t *testing.T) tree {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return tree{root: root, modules: []string{".", "launchctx"}, limits: treeLimits}
}

func readRecord(t *testing.T, path string) record {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := parseRecord(data)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return rec
}

func scanRepo(t *testing.T) *scanResult {
	start := time.Now()
	res, err := scanTree(repoTree(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("scanned in %s", time.Since(start).Round(time.Millisecond))
	return res
}

// report writes the line metrics' code and physical lengths (a report,
// never compared) and what the scan did not read.
func report(w io.Writer, res *scanResult, listSkipped bool) {
	var keys []siteKey
	for k := range res.physical {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b siteKey) int {
		return cmp.Or(cmp.Compare(a.metric, b.metric), cmp.Compare(res.counts[b], res.counts[a]), cmp.Compare(a.String(), b.String()))
	})
	fmt.Fprintf(w, "line metrics (code lines, then physical):\n")
	for _, k := range keys {
		fmt.Fprintf(w, "  %-10s %5d %5d  %s %s\n", k.metric, res.counts[k], res.physical[k], k.pkg, k.fn)
	}
	fmt.Fprintf(w, "release-importers: %s\n", strings.Join(res.importers, " "))
	if !listSkipped {
		fmt.Fprintf(w, "not scanned: %d files built only for other systems or tags, or generated\n"+
			"(make code-health lists them)\n", len(res.skipped))
		return
	}
	var skipped []string
	for file, why := range res.skipped {
		skipped = append(skipped, file+": "+why)
	}
	slices.Sort(skipped)
	fmt.Fprintf(w, "not scanned (%d files):\n  %s\n", len(skipped), strings.Join(skipped, "\n  "))
}

// TestRecordFile holds .amadan/code-health.tsv to its syntax and its one
// sorted form, in make test, so a hand edit that breaks it fails at once.
func TestRecordFile(t *testing.T) {
	data, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := parseRecord(data)
	if err != nil {
		t.Fatalf(".amadan/code-health.tsv: %v", err)
	}
	if string(rec.format()) != string(data) {
		t.Errorf(".amadan/code-health.tsv is not in its sorted form, or its header is out of date: make code-health-record rewrites it")
	}
}

// TestCodeHealth is the ratchet's gate. It fails when the code has more
// offences at a site than .amadan/code-health.tsv allows, naming the site.
// Fewer than the record passes, logging the lower number, so two branches
// that each remove a different offence both pass, and so does main after
// both.
//
// It runs only under make code-health (CI's 60-code-health step), not in
// make test: on a cold build cache the scan's other architecture and tag
// set cost compiles of every package, more than the gate should carry.
func TestCodeHealth(t *testing.T) {
	if os.Getenv("CODEHEALTH_GATE") != "1" {
		t.Skip("run by make code-health (CI's 60-code-health)")
	}
	rec := readRecord(t, recordPath)
	res := scanRepo(t)
	var b strings.Builder
	report(&b, res, true)
	t.Log(b.String())
	totals := map[string]int{}
	sites := map[string]int{}
	for k, n := range res.counts {
		totals[k.metric] += n
		sites[k.metric]++
	}
	for _, m := range metrics {
		t.Logf("%-17s %6d at %4d sites  %s", m.name, totals[m.name], sites[m.name], m.what)
	}
	over, under := compare(rec, res.counts)
	for _, d := range under {
		t.Logf("below the record: %s (make code-health-record lowers it)", d)
	}
	if len(over) == 0 {
		return
	}
	b.Reset()
	for _, d := range over {
		fmt.Fprintf(&b, "\n  %s", d)
	}
	t.Errorf("the code is above .amadan/code-health.tsv at %d sites:%s\n"+
		"Each is a new offence, or more at an old site. Fix it (AGENTS.md, \"Writing Go here\"). If it moved\n"+
		"(a rename, another package): make code-health-record MOVE='<old>:<new>'. A deliberate raise is a\n"+
		"hand edit ending in \"# raised: <reason>\", which CI's 61-code-health-record step checks.", len(over), b.String())
}

// TestCodeHealthRecord is make code-health-record: it lowers the record
// to the code and drops sites that are gone, applying any MOVE pairs
// first. It never adds or raises a line. It runs only when the make
// target asks for it, and prints between two marker lines, which the
// target shows.
func TestCodeHealthRecord(t *testing.T) {
	if os.Getenv("CODEHEALTH_RECORD") != "1" {
		t.Skip("run by make code-health-record")
	}
	moves, err := parseMoves(os.Getenv("CODEHEALTH_MOVE"))
	if err != nil {
		t.Fatal(err)
	}
	rec := readRecord(t, recordPath)
	res := scanRepo(t)
	out, err := lower(rec, res.counts, moves)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("--- code-health-record ---")
	for _, mv := range moves {
		fmt.Printf("moved %s to %s\n", mv.old, mv.new)
	}
	_, under := compare(rec, res.counts)
	for _, d := range under {
		if _, kept := out[d.key]; !kept {
			fmt.Printf("dropped %s %s (was %d)\n", d.key.metric, d.key, d.allowed)
		} else {
			fmt.Printf("lowered %s %s: %d to %d\n", d.key.metric, d.key, d.allowed, d.code)
		}
	}
	report(os.Stdout, res, false)
	if err := os.WriteFile(recordPath, out.format(), 0o644); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("wrote .amadan/code-health.tsv: %d lines, %d lowered or dropped\n", len(out), len(under))
	fmt.Println("--- end code-health-record ---")
}

// TestRecordAgainstBase is CI's 61-code-health-record step: it compares
// the record with the merge base's copy (CODEHEALTH_BASE names it) and
// fails on an added or raised line that carries neither a new
// "# raised: <reason>" nor a valid "# moved-from:" transfer. It reads the
// two files only; the gate compares the record with the code.
func TestRecordAgainstBase(t *testing.T) {
	path := os.Getenv("CODEHEALTH_BASE")
	if path == "" {
		t.Skip("run by .amadan/ci.d/61-code-health-record")
	}
	base, head := readRecord(t, path), readRecord(t, recordPath)
	problems, notes := checkAgainstBase(base, head)
	for _, n := range notes {
		t.Logf("accepted: %s", n)
	}
	if len(problems) > 0 {
		t.Errorf("the record went up against the merge base:\n  %s", strings.Join(problems, "\n  "))
	}
}
