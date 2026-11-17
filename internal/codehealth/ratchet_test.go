package codehealth

import (
	"strings"
	"testing"
)

var (
	sleepA  = siteKey{"sleep", "internal/edge", "TestA", "time.Sleep"}
	sleepB  = siteKey{"sleep", "internal/edge", "TestB", "time.Sleep"}
	dbOld   = siteKey{"db-no-context", "internal/console", "(*Store).Get", "(*sql.DB).QueryRow"}
	dbNew   = siteKey{"db-no-context", "internal/consoledb", "(*Store).Get", "(*sql.DB).QueryRow"}
	dbOther = siteKey{"db-no-context", "internal/consoledb", "(*Store).List", "(*sql.DB).QueryRow"}
	release = siteKey{"release-importers", "internal/release", "-", "-"}
)

func rec(lines ...recordLine) record {
	r := record{}
	for _, l := range lines {
		r[l.key] = l
	}
	return r
}

func at(k siteKey, n int, comment ...string) recordLine {
	return recordLine{key: k, count: n, comment: strings.Join(comment, "")}
}

// Two branches each remove a different sleep from a site the record allows
// three. Each lowers its record to two; the identical edits merge cleanly,
// and main, with one sleep left against a record of two, still passes.
func TestTwoIndependentDecreases(t *testing.T) {
	main := rec(at(sleepA, 3))
	for _, branch := range []string{"a", "b"} {
		lowered, err := lower(main, map[siteKey]int{sleepA: 2}, nil)
		if err != nil {
			t.Fatalf("branch %s: %v", branch, err)
		}
		if lowered[sleepA].count != 2 {
			t.Fatalf("branch %s lowered to %d", branch, lowered[sleepA].count)
		}
		if problems, _ := checkAgainstBase(main, lowered); len(problems) > 0 {
			t.Fatalf("branch %s: %v", branch, problems)
		}
	}
	merged := rec(at(sleepA, 2))
	over, under := compare(merged, map[siteKey]int{sleepA: 1})
	if len(over) != 0 || len(under) != 1 || under[0].code != 1 || under[0].allowed != 2 {
		t.Fatalf("main after both: over %v, under %v", over, under)
	}
}

// The gate fails on a site above its line and on a site with no line, even
// when another site went down by the same amount.
func TestGateFailsAboveTheRecord(t *testing.T) {
	r := rec(at(sleepA, 2), at(sleepB, 2))
	over, _ := compare(r, map[siteKey]int{sleepA: 3, sleepB: 1})
	if len(over) != 1 || over[0].key != sleepA || over[0].code != 3 || over[0].allowed != 2 {
		t.Fatalf("over %v", over)
	}
	over, _ = compare(r, map[siteKey]int{sleepA: 1, sleepB: 2, dbNew: 1})
	if len(over) != 1 || over[0].key != dbNew || over[0].allowed != 0 {
		t.Fatalf("over %v", over)
	}
}

// make code-health-record lowers, drops what is gone, and never adds or
// raises: it refuses instead, and returns nothing to write.
func TestRecordOnlyLowers(t *testing.T) {
	r := rec(at(sleepA, 3, "# raised: kept as it was"), at(sleepB, 2), at(release, 65))
	out, err := lower(r, map[siteKey]int{sleepA: 2, release: 64}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 2 || out[sleepA].count != 2 || out[release].count != 64 || out[sleepA].comment != "# raised: kept as it was" {
		t.Fatalf("lowered to %v", out)
	}
	for name, counts := range map[string]map[siteKey]int{
		"a new site":     {sleepA: 3, sleepB: 2, release: 65, dbNew: 1},
		"a raised site":  {sleepA: 4, sleepB: 2, release: 65},
		"a raised total": {sleepA: 3, release: 66},
	} {
		out, err := lower(r, counts, nil)
		if err == nil || out != nil {
			t.Errorf("%s: wrote %v", name, out)
		} else if !strings.Contains(err.Error(), "nothing was written") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The refusal names the sites that went away, which is what MOVE needs.
	_, err = lower(rec(at(dbOld, 2)), map[siteKey]int{dbNew: 2}, nil)
	if err == nil || !strings.Contains(err.Error(), "db-no-context "+dbOld.String()+" (2)") {
		t.Fatalf("refusal does not offer the gone site: %v", err)
	}
}

func TestRecordMove(t *testing.T) {
	r := rec(at(dbOld, 3), at(release, 65))
	moves, err := parseMoves(dbOld.String() + ":" + dbNew.String())
	if err != nil {
		t.Fatal(err)
	}
	// All of it moved.
	out, err := lower(r, map[siteKey]int{dbNew: 3, release: 65}, moves)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out[dbOld]; ok || out[dbNew].count != 3 || out[dbNew].comment != "# moved-from: "+dbOld.String() {
		t.Fatalf("moved to %v", out)
	}
	// Part of it moved (a function split): both keep what they have.
	out, err = lower(r, map[siteKey]int{dbOld: 1, dbNew: 2, release: 65}, moves)
	if err != nil || out[dbOld].count != 1 || out[dbNew].count != 2 {
		t.Fatalf("split: %v %v", out, err)
	}
	// Never more than the old allowance.
	for name, counts := range map[string]map[siteKey]int{
		"more than the allowance":     {dbNew: 4, release: 65},
		"the old site keeps too many": {dbOld: 2, dbNew: 2, release: 65},
		"nothing at the new site":     {release: 65},
	} {
		if out, err := lower(r, counts, moves); err == nil {
			t.Errorf("%s: wrote %v", name, out)
		}
	}
	bad := map[string]string{
		"a total":          release.String() + ":internal/x - -",
		"no such old site": "internal/x F (*sql.DB).Exec:" + dbNew.String(),
		"not three fields": dbOld.String() + ":internal/consoledb Get",
		"onto a line":      dbOld.String() + ":" + dbOld.String(),
	}
	for name, s := range bad {
		moves, err := parseMoves(s)
		if err == nil {
			_, err = lower(r, map[siteKey]int{dbNew: 1, dbOld: 1, release: 65}, moves)
		}
		if err == nil {
			t.Errorf("%s: MOVE %q accepted", name, s)
		}
	}
	if _, err := parseMoves("a b c"); err == nil {
		t.Error("a MOVE with no colon parsed")
	}
}

// Several MOVE pairs from one site share its allowance: together they and
// what the old site keeps can never exceed it (R1 P2 1).
func TestRecordMoveSeveralDestinations(t *testing.T) {
	r := rec(at(dbOld, 3), at(release, 65))
	moves, err := parseMoves(dbOld.String() + ":" + dbNew.String() + "; " + dbOld.String() + ":" + dbOther.String())
	if err != nil {
		t.Fatal(err)
	}
	// A valid split across two destinations: 2 + 1 of 3.
	out, err := lower(r, map[siteKey]int{dbNew: 2, dbOther: 1, release: 65}, moves)
	if err != nil {
		t.Fatal(err)
	}
	from := "# moved-from: " + dbOld.String()
	if _, ok := out[dbOld]; ok || out[dbNew] != at(dbNew, 2, from) || out[dbOther] != at(dbOther, 1, from) {
		t.Fatalf("split to %v", out)
	}
	if problems, _ := checkAgainstBase(r, out); len(problems) > 0 {
		t.Fatalf("CI refuses what the command wrote: %v", problems)
	}
	// Over-allocated: each pair alone fits in 3, together they take 4. And
	// with the old site keeping one, 2 + 1 + 1.
	for name, counts := range map[string]map[siteKey]int{
		"two destinations take 4":     {dbNew: 2, dbOther: 2, release: 65},
		"two destinations and a kept": {dbOld: 1, dbNew: 2, dbOther: 1, release: 65},
	} {
		if out, err := lower(r, counts, moves); err == nil {
			t.Errorf("%s: wrote %v", name, out)
		}
	}
}

// The CI step: added or raised lines need a new raised comment or a valid
// transfer; lowered and dropped lines need nothing.
func TestRecordAgainstBaseRules(t *testing.T) {
	base := rec(at(sleepA, 3), at(sleepB, 2, "# raised: an old reason"), at(dbOld, 3), at(release, 65))
	cases := []struct {
		name string
		head record
		ok   bool
	}{
		{"unchanged", base, true},
		{"lowered and dropped", rec(at(sleepA, 1), at(release, 60)), true},
		{"an added line", rec(at(sleepA, 3), at(sleepB, 2, "# raised: an old reason"), at(dbOld, 3), at(release, 65), at(dbOther, 1)), false},
		{"an added line, raised", rec(at(sleepA, 3), at(dbOther, 1, "# raised: a fixture needs it")), true},
		{"a raised line", rec(at(sleepA, 4)), false},
		{"a raised line, with a reason", rec(at(sleepA, 4, "# raised: the probe waits for a kernel event")), true},
		{"a raised line keeping the base's reason", rec(at(sleepB, 3, "# raised: an old reason")), false},
		{"a raised line, a new reason", rec(at(sleepB, 3, "# raised: a second, new reason")), true},
		{"a raised total", rec(at(release, 66)), false},
		{"a raised total, with a reason", rec(at(release, 66, "# raised: the new leaf package is not split yet")), true},
		{"a whole move", rec(at(dbNew, 3, "# moved-from: "+dbOld.String())), true},
		{"a split move", rec(at(dbOld, 1), at(dbNew, 1, "# moved-from: "+dbOld.String()), at(dbOther, 1, "# moved-from: "+dbOld.String())), true},
		{"a move taking more", rec(at(dbNew, 4, "# moved-from: "+dbOld.String())), false},
		{"a split keeping too many", rec(at(dbOld, 2), at(dbNew, 2, "# moved-from: "+dbOld.String())), false},
		{"a move from nowhere", rec(at(dbNew, 1, "# moved-from: internal/x F (*sql.DB).QueryRow")), false},
		{"a move onto a base line", rec(at(dbOld, 4, "# moved-from: "+dbOld.String())), false},
	}
	for _, c := range cases {
		problems, _ := checkAgainstBase(base, c.head)
		if ok := len(problems) == 0; ok != c.ok {
			t.Errorf("%s: problems %v, want ok=%v", c.name, problems, c.ok)
		}
	}
	// A moved-from line already at the base is an old transfer: unchanged,
	// it needs nothing; raised, it is a raise like any other.
	moved := rec(at(dbNew, 3, "# moved-from: "+dbOld.String()))
	if problems, _ := checkAgainstBase(moved, moved); len(problems) > 0 {
		t.Errorf("an unchanged old transfer: %v", problems)
	}
	if problems, _ := checkAgainstBase(moved, rec(at(dbNew, 4, "# moved-from: "+dbOld.String()))); len(problems) == 0 {
		t.Error("an old transfer raised again passed")
	}
}

func TestRecordFormat(t *testing.T) {
	r := rec(at(release, 65), at(sleepB, 2), at(dbNew, 3, "# moved-from: "+dbOld.String()), at(sleepA, 1, "# raised: why"))
	data := r.format()
	back, err := parseRecord(data)
	if err != nil {
		t.Fatal(err)
	}
	if string(back.format()) != string(data) {
		t.Fatal("format does not round-trip")
	}
	// Lines come in the metrics table's order, then by site.
	body := data[strings.Index(string(data), "# metric\t"):]
	var order []string
	for _, line := range strings.Split(string(body), "\n")[1:] {
		if line != "" {
			order = append(order, strings.SplitN(line, "\t", 3)[2])
		}
	}
	if strings.Join(order, ",") != "TestA\ttime.Sleep\t1\t# raised: why,TestB\ttime.Sleep\t2,(*Store).Get\t(*sql.DB).QueryRow\t3\t# moved-from: "+dbOld.String()+",-\t-\t65" {
		t.Errorf("order %q", order)
	}
	for name, line := range map[string]string{
		"unknown metric": "sleeps\tp\tF\ttime.Sleep\t1",
		"zero":           "sleep\tp\tF\ttime.Sleep\t0",
		"four fields":    "sleep\tp\tF\t1",
		"a bare comment": "sleep\tp\tF\ttime.Sleep\t1\t# why",
		"an empty raise": "sleep\tp\tF\ttime.Sleep\t1\t# raised: ",
		"a moved total":  "release-importers\tinternal/release\t-\t-\t1\t# moved-from: a b c",
		"twice":          "sleep\tp\tF\ttime.Sleep\t1\nsleep\tp\tF\ttime.Sleep\t2",
	} {
		if _, err := parseRecord([]byte(line + "\n")); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}
