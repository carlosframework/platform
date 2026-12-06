package provision_test

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"hash/fnv"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/release"
)

// Every judgediff-based provision test (S3 polling part 4, Tasks 1 and 2)
// lives here, in package provision_test: judgediff imports provision, so a
// package provision test file cannot import it.

// bucketShapedDirStore is a DirStore whose ListDirs answers in the bucket's
// shape, as the S3 store does, so record walks list per account and per app
// as in production. Embedding the concrete store keeps every optional
// interface DirStore implements.
type bucketShapedDirStore struct{ *release.DirStore }

func (s *bucketShapedDirStore) BucketShapedListDirs() bool { return true }

// judgediffBackend is a fresh counting bucket-shaped store and the Backend
// judgediff writes and hooks it through. Put writes the file under the
// store's root directly: a DirStore's ETag is its content's hash and it keeps
// no sidecar, so the store reads it exactly as one it wrote, without the two
// fsyncs a DirStore.Put makes (a hundred puts a seed, three worlds a seed).
// It neither counts nor bumps a change index; a test that needs either uses
// the store's own Put.
func judgediffBackend(t *testing.T) (judgediff.Backend, *bucketShapedDirStore) {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.Requests = &release.RequestCounter{}
	s := &bucketShapedDirStore{DirStore: d}
	return judgediff.Backend{
		Put: func(key string, body []byte) error {
			p := filepath.Join(root, filepath.FromSlash(key))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			return os.WriteFile(p, body, 0o644)
		},
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}, s
}

// walkAllowed is the judged walk's G2 allowlist: a tolerant walk logs every
// record whose observation was unreadable, and the filtered walk does not
// read the slot of a record it skips.
var walkAllowed = []judgediff.Allowed{{
	Pattern:   regexp.MustCompile(`^provision: skipping record \S+: unreadable: `),
	PerRecord: true,
	Why:       "G2: a diagnostic from reading a record the reader no longer reads disappears with the read",
}}

func init() { judgediff.Allowances.Register("walk", walkAllowed) }

// walkSelector picks about two keys in three, by seed.
func walkSelector(seed int64) provision.Selector {
	return func(listed []provision.ListedRecord) map[string]bool {
		out := map[string]bool{}
		for _, lr := range listed {
			h := fnv.New32a()
			fmt.Fprintf(h, "%d/%s", seed, lr.Key)
			if h.Sum32()%3 != 0 {
				out[lr.Key] = true
			}
		}
		return out
	}
}

// walkRef is the reference the walk differential predicts both runs from,
// independently of either: a full tolerant walk of a fresh copy with the
// same failures. It judges every key and never stops early, so it says, key
// by key, what each run should see: the records the slot vouches for, the
// corrupt hosts, and the keys whose observation failed (with the error
// text a strict walk would report for them).
type walkRef struct {
	keys       []string // every listed key, in walk order
	recs       []provision.Record
	unreadable map[string]bool
	failed     map[string]string // key -> error text
}

var refUnreadableLine = regexp.MustCompile(`^provision: skipping record (\S+): unreadable: (.*)$`)

// walkReference runs the reference walk on a fresh world.
func walkReference(t *testing.T, sp judgediff.Spec) walkRef {
	t.Helper()
	b, s := judgediffBackend(t)
	judgediff.Materialize(t, sp, b, nil)
	logs := judgediff.CaptureLogs(t)
	recs, _, unreadable, cov, err := provision.ListAllRecordsSelected(context.Background(), s, provision.NewLifetimeJudge(), false, nil, nil)
	lines := logs.Lines()
	if err != nil || cov.Filtered() {
		t.Fatalf("seed %d: reference walk: %v %+v", sp.Seed, err, cov)
	}
	ref := walkRef{recs: recs, unreadable: unreadable, failed: map[string]string{}}
	for _, r := range sp.Records {
		ref.keys = append(ref.keys, r.Key())
	}
	slices.Sort(ref.keys)
	for _, l := range lines {
		if m := refUnreadableLine.FindStringSubmatch(l); m != nil {
			ref.failed[m[1]] = m[2]
		}
	}
	return ref
}

// firstFailure is the error a strict walk judging the keys judged() admits
// returns: its first failing key in walk order, or nil.
func (r walkRef) firstFailure(judged func(string) bool) error {
	for _, k := range r.keys {
		if e, ok := r.failed[k]; ok && judged(k) {
			return fmt.Errorf("provision: read record %s: %s", k, e)
		}
	}
	return nil
}

// expect checks one run against the reference: its error is the first
// failure among the keys it judged (strict) or none (tolerant); with no
// error, its records are the reference's restricted to the judged keys, its
// unreadable set the reference's, and it is complete exactly when no
// judged key failed.
func (r walkRef) expect(strict bool, cov provision.Coverage, recs []provision.Record, complete bool, unreadable map[string]bool, err error) (want error, problem error) {
	judged := func(k string) bool { return !cov.Skipped[k] }
	if strict {
		want = r.firstFailure(judged)
	}
	if fmt.Sprint(err) != fmt.Sprint(want) {
		return want, fmt.Errorf("error %v, the reference predicts %v", err, want)
	}
	if err != nil {
		return want, nil
	}
	var wantRecs []provision.Record
	for _, rec := range r.recs {
		if judged(provision.RecordKey(rec.Account, rec.App, rec.Host)) {
			wantRecs = append(wantRecs, rec)
		}
	}
	if !reflect.DeepEqual(recs, wantRecs) {
		return want, fmt.Errorf("records %v, the reference predicts %v", recs, wantRecs)
	}
	if !maps.Equal(unreadable, r.unreadable) {
		return want, fmt.Errorf("unreadable %v, the reference predicts %v", unreadable, r.unreadable)
	}
	wantComplete := r.firstFailure(judged) == nil
	if complete != wantComplete {
		return want, fmt.Errorf("complete %v, the reference predicts %v", complete, wantComplete)
	}
	return want, nil
}

func skippedNames(cov provision.Coverage) map[string]bool {
	out := maps.Clone(cov.Skipped)
	if out == nil {
		out = map[string]bool{}
	}
	maps.Copy(out, cov.SkippedHosts)
	return out
}

type walkOutcome struct {
	strict     bool
	recs       []provision.Record
	complete   bool
	unreadable map[string]bool
	err        error
	cov        provision.Coverage
	ref        func() walkRef // set on the off run only
}

// Equal checks both runs against the reference (a skipped record's failure
// cannot hide a wrong answer for a selected one), then the strict error
// rule with the reference's prediction.
func (off walkOutcome) Equal(o judgediff.Outcome) error {
	on := o.(walkOutcome)
	ref := off.ref()
	if _, err := ref.expect(off.strict, off.cov, off.recs, off.complete, off.unreadable, off.err); err != nil {
		return fmt.Errorf("filter-off run: %w", err)
	}
	want, err := ref.expect(on.strict, on.cov, on.recs, on.complete, on.unreadable, on.err)
	if err != nil {
		return fmt.Errorf("filtered run: %w", err)
	}
	return judgediff.StrictErrorAllowedWithReference(off.err, on.err, want, skippedNames(on.cov))
}

func TestJudgedWalkDifferential(t *testing.T) {
	ctx := context.Background()
	judgediff.Run(t, "walk", judgediff.DefaultOptions(), func(t *testing.T, sp judgediff.Spec, filtered bool) (judgediff.Outcome, provision.Coverage) {
		b, s := judgediffBackend(t)
		judgediff.Materialize(t, sp, b, nil)
		strict := sp.Seed%2 == 0
		recs, complete, unreadable, cov, err := provision.ListAllRecordsSelected(ctx, s, provision.NewLifetimeJudge(), strict, nil, walkSelector(sp.Seed))
		out := walkOutcome{strict: strict, recs: recs, complete: complete, unreadable: unreadable, err: err, cov: cov}
		if !filtered {
			out.ref = func() walkRef { return walkReference(t, sp) }
		}
		if err == nil && cov.Listed != len(sp.Records) {
			t.Fatalf("listed %d of %d records", cov.Listed, len(sp.Records))
		}
		if err == nil && cov.Certifies(complete) == cov.Filtered() && complete {
			t.Fatalf("Certifies(%v) = %v with coverage %+v", complete, cov.Certifies(complete), cov)
		}
		return out, cov
	})
}

// TestWalkOracleRejectsWrongSelectedOutcomes: the full strict run stops on
// skipped record A, so it says nothing about selected record B; the
// reference still does, and the oracle refuses a filtered run that drops B,
// gets completeness wrong, or fails with an error unrelated to the
// reference (Astra Task 1 review, finding 1).
func TestWalkOracleRejectsWrongSelectedOutcomes(t *testing.T) {
	keyA := provision.RecordKey("bac", "app0", "a.example.com")
	keyB := provision.RecordKey("bac", "app0", "b.example.com")
	recB := provision.Record{Schema: 1, Account: "bac", App: "app0", Host: "b.example.com", Channel: "edge", Incarnation: 1}
	errA := fmt.Errorf("provision: read record %s: %v", keyA, judgediff.ErrInjected)
	ref := walkRef{
		keys:       []string{keyA, keyB},
		recs:       []provision.Record{recB},
		unreadable: map[string]bool{},
		failed:     map[string]string{keyA: judgediff.ErrInjected.Error()},
	}
	full := provision.Coverage{Listed: 2, Judged: 2}
	filtered := provision.Coverage{Listed: 2, Judged: 1, Skipped: map[string]bool{keyA: true}, SkippedHosts: map[string]bool{"a.example.com": true}}
	for _, strict := range []bool{true, false} {
		off := walkOutcome{strict: strict, cov: full, ref: func() walkRef { return ref }, unreadable: map[string]bool{}}
		if strict {
			off.err = errA
		} else {
			off.recs = []provision.Record{recB}
		}
		good := walkOutcome{strict: strict, cov: filtered, recs: []provision.Record{recB}, complete: true, unreadable: map[string]bool{}}
		if err := off.Equal(good); err != nil {
			t.Fatalf("strict %v: the right filtered outcome is refused: %v", strict, err)
		}
		dropped := good
		dropped.recs = nil
		incomplete := good
		incomplete.complete = false
		unrelated := walkOutcome{strict: strict, cov: filtered, err: fmt.Errorf("provision: list apps: boom")}
		for name, on := range map[string]walkOutcome{"selected record B dropped": dropped, "completeness wrong": incomplete, "unrelated replacement error": unrelated} {
			if err := off.Equal(on); err == nil {
				t.Errorf("strict %v: %s accepted", strict, name)
			}
		}
	}
}

// TestJudgedWalkStrictFallsBackOnUnreadBody: a strict walk with a selector
// judges every key once any listed body is undecodable, so it reads (and
// fails on) exactly what today's walk would.
func TestJudgedWalkStrictFallsBackOnUnreadBody(t *testing.T) {
	ctx := context.Background()
	sp := judgediff.Generate(1, judgediff.Options{Accounts: 1, Apps: 2, Records: 3})
	sp.Records[0].Body = judgediff.BodyUndecodable
	none := func([]provision.ListedRecord) map[string]bool { return map[string]bool{} }
	for _, strict := range []bool{true, false} {
		b, s := judgediffBackend(t)
		judgediff.Materialize(t, sp, b, nil)
		_, _, _, cov, err := provision.ListAllRecordsSelected(ctx, s, provision.NewLifetimeJudge(), strict, nil, none)
		if err != nil {
			t.Fatal(err)
		}
		if strict && (cov.Filtered() || cov.Judged != len(sp.Records)) {
			t.Fatalf("strict: %+v", cov)
		}
		if !strict && (cov.Judged != 1 || !cov.Filtered()) {
			t.Fatalf("tolerant: %+v", cov)
		}
	}
}

func TestDiffLogsRejectsUnexpectedFilteredLine(t *testing.T) {
	skipped := map[string]bool{"h1.example.com": true}
	allow := []judgediff.Allowed{{
		Pattern:   regexp.MustCompile(`^skipping record .*: unreadable`),
		PerRecord: true,
		Why:       "G2",
	}}
	cases := []struct {
		name    string
		off, on []string
		ok      bool
	}{
		{"identical", []string{"a", "b"}, []string{"b", "a"}, true},
		{"a line only the filtered run has", []string{"a"}, []string{"a", "skipping record h1.example.com: unreadable"}, false},
		{"a skipped host's line no pattern allows", []string{"something about h1.example.com"}, nil, false},
		{"an allowed line about a skipped host", []string{"skipping record h1.example.com: unreadable: x"}, nil, true},
		{"an allowed pattern about a judged host", []string{"skipping record h2.example.com: unreadable: x"}, nil, false},
		{"a longer host is not the skipped one", []string{"skipping record h11.example.com: unreadable: x"}, nil, false},
		{"counts matter", []string{"a", "a"}, []string{"a"}, false},
	}
	for _, c := range cases {
		err := judgediff.DiffLogs(judgediff.LogsOf(c.off...), judgediff.LogsOf(c.on...), skipped, judgediff.PassFacts{}, allow)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestDiffLogsAggregateConditions(t *testing.T) {
	const warning = "console: run sweep: some records could not be read"
	allow := []judgediff.Allowed{{
		Pattern:             regexp.MustCompile(`some records could not be read`),
		NeedsSkippedFailure: true,
		When:                func(f judgediff.PassFacts) bool { return !f.Housekeeping },
		Why:                 "G2: the run sweep's non-housekeeping warning",
	}}
	off, on := []string{warning}, []string(nil)
	cases := []struct {
		name  string
		facts judgediff.PassFacts
		ok    bool
	}{
		{"non-housekeeping with a skipped failure", judgediff.PassFacts{SkippedFailures: 1}, true},
		{"housekeeping", judgediff.PassFacts{Housekeeping: true, SkippedFailures: 1}, false},
		{"no skipped failure", judgediff.PassFacts{}, false},
	}
	for _, c := range cases {
		err := judgediff.DiffLogs(judgediff.LogsOf(off...), judgediff.LogsOf(on...), nil, c.facts, allow)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestStrictErrorAllowed(t *testing.T) {
	skipped := map[string]bool{"apps/x/a/instances/h1.example.com.json": true}
	offSkipped := fmt.Errorf("provision: read record apps/x/a/instances/h1.example.com.json: boom")
	offJudged := fmt.Errorf("provision: read record apps/x/a/instances/h2.example.com.json: boom")
	cases := []struct {
		name    string
		off, on error
		ok      bool
	}{
		{"both nil", nil, nil, true},
		{"same", offJudged, fmt.Errorf("%s", offJudged.Error()), true},
		{"off on a skipped key, on clean", offSkipped, nil, true},
		{"off on a skipped key, a replacement with no reference", offSkipped, offJudged, false},
		{"off on a judged key, on clean", offJudged, nil, false},
		{"on fails, off clean", nil, offJudged, false},
	}
	for _, c := range cases {
		if err := judgediff.StrictErrorAllowed(c.off, c.on, skipped); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	unrelated := fmt.Errorf("provision: list apps: boom")
	refCases := []struct {
		name          string
		off, on, want error
		ok            bool
	}{
		{"the predicted replacement", offSkipped, offJudged, offJudged, true},
		{"predicted clean", offSkipped, nil, nil, true},
		{"an unrelated replacement error", offSkipped, unrelated, offJudged, false},
		{"a replacement where success is predicted", offSkipped, offJudged, nil, false},
		{"clean where a failure is predicted", offSkipped, nil, offJudged, false},
		{"off on a judged key", offJudged, nil, nil, false},
		{"on fails, off clean, whatever the reference", nil, offJudged, offJudged, false},
	}
	for _, c := range refCases {
		if err := judgediff.StrictErrorAllowedWithReference(c.off, c.on, c.want, skipped); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestJudgediffImportsNoRelease(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(gobin, "list", "-deps=false", "-f", "{{.Imports}}", "./judgediff").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "internal/provision") {
		t.Fatalf("go list printed no imports: %s", out)
	}
	if strings.Contains(string(out), "internal/release") {
		t.Fatalf("judgediff imports internal/release (the release-importers ratchet): %s", out)
	}
}

func TestJudgediffNotImportedByProduction(t *testing.T) {
	const path = "github.com/carlosframework/platform/internal/provision/judgediff"
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root %s: %v", root, err)
	}
	var bad []string
	importers := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !bytes.Contains(src, []byte(strconv.Quote(path))) {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, src, parser.ImportsOnly)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(f.Imports, func(s *ast.ImportSpec) bool { return s.Path.Value == strconv.Quote(path) }) {
			return nil
		}
		importers++
		rel, _ := filepath.Rel(root, p)
		switch {
		case !strings.HasSuffix(p, "_test.go"):
			bad = append(bad, rel+": a non-test file")
		case f.Name.Name == "provision":
			bad = append(bad, rel+": a package provision test file")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if importers == 0 {
		t.Fatal("found no importer at all: the scan is not looking where the tests are")
	}
	if len(bad) > 0 {
		t.Fatalf("judgediff imported by:\n  %s", strings.Join(bad, "\n  "))
	}
}
