package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
)

// The golden corpus (spec E1-E2): argv lists derived from the command
// tree, run against the base commit's binary once (-record) and replayed
// against this tree's binary on every run after. Each later step re-records
// from the same base and must change no existing line.
var (
	goldenRecord = flag.Bool("record", false, "TestCLIGolden: build -base and rewrite "+goldenFile+" from its output")
	goldenBase   = flag.String("base", "", "TestCLIGolden -record: the commit to build and record from")
)

const (
	goldenFile        = "testdata/clireg-golden.jsonl"
	goldenCaseLimit   = 10 * time.Second
	goldenConcurrency = 8
)

// goldenWhenEnv is, by node ID, the variables that make each When node's
// condition true in the child process. A When node missing here is an
// error: the generator cannot read a condition's switch from a func.
var goldenWhenEnv = map[string]map[string]string{
	"ops host": {"CARLOS_HOST_CLAIM": "1"},
}

// goldenExtra is a case the generator does not derive and a task names
// explicitly: argv as typed, the variables it runs with, and a note that
// tells two cases with one argv apart.
type goldenExtra struct {
	Argv []string
	Env  map[string]string
	Note string
}

// goldenExtras are the explicit cases, keyed "<argv> | extra" (plus
// " (<note>)" when Note is set).
var goldenExtras = []goldenExtra{
	// Task 4: config destinations' default and fallback, apps source's.
	{Argv: []string{"config", "destinations", "--global"}},
	{Argv: []string{"config", "destinations", "zz"}},
	{Argv: []string{"apps", "source", "delete"}},
	// Task 5: defaults fed an unknown word or a path, an alias with -h,
	// channels digests' first-argument-only on|off, move's request default
	// and offline fallback, version's default.
	{Argv: []string{"instances", "foo"}},
	{Argv: []string{"canary", "./site"}},
	{Argv: []string{"canary", "list", "-h"}},
	{Argv: []string{"channels", "digests", "on", "-h"}},
	{Argv: []string{"channels", "digests", "--account-id", "x", "on"}},
	{Argv: []string{"channels", "digests", "zz", "--zz"}},
	{Argv: []string{"move", "--host", "h", "status"}},
	{Argv: []string{"move", "offline", "zz"}},
	{Argv: []string{"version", "foo"}},
	// Task 6: ops host exists only with CARLOS_HOST_CLAIM set; without it
	// the word reaches ops's unknown-verb fallback.
	{Argv: []string{"ops", "host", "resolve", "-h"}, Env: map[string]string{"CARLOS_HOST_CLAIM": "1"}, Note: "host claim on"},
	{Argv: []string{"ops", "host", "resolve", "-h"}, Note: "host claim off"},
	{Argv: []string{"ops", "zz"}},
	// Task 7: system's transparent router and its fallback's three
	// messages; demos' single invalid message whichever of a bad verb and
	// a bad flag comes first; the families' fallbacks; roleArgs after
	// `role`; guard-exec's unknown word under both key configurations
	// (the key is internal/release's golden root key; the bucket stays
	// unset, so the floor refuses before any disk is read); the spelling
	// guard-exec re-execs.
	{Argv: []string{"system", "router"}},
	{Argv: []string{"system", "router", "router"}},
	{Argv: []string{"system", "router", "update", "-h"}},
	{Argv: []string{"system", "router", "help"}},
	{Argv: []string{"system", "demos", "foo", "--bar"}},
	{Argv: []string{"system", "demos", "--bar", "foo"}},
	{Argv: []string{"system", "demos", "help"}},
	{Argv: []string{"system", "demos", "help", "x"}},
	{Argv: []string{"system", "demos", "status", "--host=x"}},
	{Argv: []string{"system", "demos", "serving", "maybe"}},
	{Argv: []string{"system", "demos", "reports", "zz"}},
	{Argv: []string{"system", "demos", "reports", "resolve"}},
	{Argv: []string{"system", "antivirus"}},
	{Argv: []string{"system", "antivirus", "zz"}},
	{Argv: []string{"system", "geoip"}},
	{Argv: []string{"system", "layout", "-h"}},
	{Argv: []string{"system", "box", "role", "x"}},
	{Argv: []string{"system", "group", "role", "x", "y", "--zz", "z"}},
	{Argv: []string{"system", "guard-exec", "zz"}, Note: "release key unset"},
	{Argv: []string{"system", "guard-exec", "zz"}, Env: map[string]string{"CARLOS_RELEASE_PUBKEY": "ebVWLo/mVPlAeLES6KmLp5AfhTrmlb7X4OORC60ElmQ="}, Note: "release key set"},
	{Argv: []string{"system", "apply", "--recover", "-h"}},
	// Media conversion plan 2: one refusal per new verb, each before any
	// console is asked. convert and uploads enable refuse a bad app name
	// (the returned error, exit 1); status and system media status refuse a
	// missing or extra argument (the usage, exit 2).
	{Argv: []string{"media", "convert", "uploads/a.mov", "--app", "Bad_Name"}},
	{Argv: []string{"media", "status", "--app", "shop"}},
	{Argv: []string{"system", "media", "status", "zz"}},
	{Argv: []string{"store", "uploads", "enable", "--app", "Bad_Name"}},
}

// goldenExtraCases turns goldenExtras into cases.
func goldenExtraCases() []goldenCase {
	var out []goldenCase
	for _, e := range goldenExtras {
		key := strings.Join(e.Argv, " ") + " | extra"
		if e.Note != "" {
			key += " (" + e.Note + ")"
		}
		env := map[string]string{}
		for k, v := range e.Env {
			env[k] = v
		}
		out = append(out, goldenCase{Case: key, Argv: append([]string{}, e.Argv...), Env: env})
	}
	return out
}

// goldenCase is one invocation, or one node the corpus skips (Skipped set,
// Argv nil).
type goldenCase struct {
	Case    string
	Argv    []string
	Env     map[string]string
	Skipped string
}

// The kinds of case: a branch gets all six, a leaf (and an unnamed default)
// the last two.
var (
	goldenBranchKinds = []string{"bare", "help", "-h", "--help", "zz-unknown", "--zz-unknown-flag"}
	goldenLeafKinds   = []string{"-h", "--zz-unknown-flag"}
)

// goldenKindArgs is what a kind appends to the typed words.
func goldenKindArgs(kind string) []string {
	if kind == "bare" {
		return nil
	}
	return []string{kind}
}

// goldenCases derives the corpus's cases from the tree under root, sorted
// by Case:
//
//   - every branch (a node with children or a default; the root's bare case
//     is plain `carlos`): bare (unless Golden.SkipBare), help, -h, --help,
//     an unknown word and an unknown flag;
//   - every leaf and unnamed default: -h and an unknown flag (an unnamed
//     default's cases are its branch's, so they coincide);
//   - every alias: its node's cases spelled with the alias;
//   - every transparent word: its parent's branch cases prefixed with the
//     word (the word alone is the bare one), plus the word twice;
//   - every When node: its cases with whenEnv's switch on and off; its
//     descendants with it on;
//   - a node with Golden.Skip: one skipped case and nothing below it;
//   - a branch whose default (named or unnamed) has Golden.Skip: each case
//     DefaultOn would send to it is a skipped case instead; with
//     Golden.SkipBare, the bare one only.
//
// A case is keyed "<typed words> | <kind>", "<root>" for no words, with "
// (when on)" or " (when off)" after a When node's kinds.
func goldenCases(root *clireg.Node, whenEnv map[string]map[string]string) ([]goldenCase, error) {
	g := &goldenGen{whenEnv: whenEnv, cases: map[string]goldenCase{}}
	g.visit(root, nil, nil, nil)
	if g.err != nil {
		return nil, g.err
	}
	out := make([]goldenCase, 0, len(g.cases))
	for _, c := range g.cases {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Case < out[j].Case })
	return out, nil
}

type goldenGen struct {
	whenEnv map[string]map[string]string
	cases   map[string]goldenCase
	err     error
}

// goldenSpelling is one way to type a node: the words up to and including
// it, the variables its case runs with, and the key suffix.
type goldenSpelling struct {
	typed  []string
	env    map[string]string
	suffix string
}

func (g *goldenGen) fail(format string, a ...any) {
	if g.err == nil {
		g.err = fmt.Errorf(format, a...)
	}
}

func (g *goldenGen) add(typed []string, kind string, suffix string, argv []string, env map[string]string, skipped string) {
	name := strings.Join(typed, " ")
	if name == "" {
		name = "<root>"
	}
	c := goldenCase{Case: name + " | " + kind + suffix, Skipped: skipped}
	if skipped == "" {
		c.Argv = append([]string{}, argv...)
		c.Env = map[string]string{}
		for k, v := range env {
			c.Env[k] = v
		}
	}
	if prev, ok := g.cases[c.Case]; ok {
		if !reflect.DeepEqual(prev, c) {
			g.fail("golden: case %q generated twice, differently: %v and %v", c.Case, prev, c)
		}
		return
	}
	g.cases[c.Case] = c
}

// spellings is every way to type n after parent's words: its name and each
// alias, each with n's When switch on and off when it has one.
func (g *goldenGen) spellings(n *clireg.Node, parentTyped, canon []string, env map[string]string) []goldenSpelling {
	words := append([]string{n.Name}, n.Aliases...)
	var on map[string]string
	if n.When != nil {
		id := strings.Join(canon, " ")
		var ok bool
		if on, ok = g.whenEnv[id]; !ok {
			g.fail("golden: %q has When but goldenWhenEnv has no switch for it", id)
		}
	}
	var out []goldenSpelling
	for _, w := range words {
		typed := append(append([]string{}, parentTyped...), w)
		if n.When == nil {
			out = append(out, goldenSpelling{typed, env, ""})
			continue
		}
		out = append(out,
			goldenSpelling{typed, goldenMerge(env, on), " (when on)"},
			goldenSpelling{typed, env, " (when off)"})
	}
	return out
}

func goldenMerge(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

func goldenIsBranch(n *clireg.Node) bool {
	return len(n.Children) > 0 || n.DefaultLeaf != nil || n.Default != ""
}

// nodeCases adds n's own cases for one spelling.
func (g *goldenGen) nodeCases(n *clireg.Node, s goldenSpelling) {
	if n.Golden.Skip != "" {
		g.add(s.typed, "skipped", s.suffix, nil, nil, n.Golden.Skip)
		return
	}
	if goldenIsBranch(n) {
		g.branchCases(n, s, n.Golden.SkipBare)
		if d := n.DefaultLeaf; d != nil {
			if d.Golden.Skip != "" {
				g.add(s.typed, "default skipped", s.suffix, nil, nil, d.Golden.Skip)
			} else {
				g.kindCases(goldenLeafKinds, s, "")
			}
		}
		return
	}
	if n.Run != nil {
		g.kindCases(goldenLeafKinds, s, "")
	}
}

// branchCases adds the six branch kinds at spelling s. A kind is a skipped
// record instead when skipBare is set (bare only), or when it would reach
// n's default and that default carries Golden.Skip (any kind) or
// Golden.SkipBare (bare only).
func (g *goldenGen) branchCases(n *clireg.Node, s goldenSpelling, skipBare string) {
	for _, kind := range goldenBranchKinds {
		if why := goldenDefaultSkip(n, goldenKindArgs(kind)); why != "" {
			g.add(s.typed, kind, s.suffix, nil, nil, why)
			continue
		}
		if kind == "bare" && skipBare != "" {
			g.add(s.typed, kind, s.suffix, nil, nil, skipBare)
			continue
		}
		g.add(s.typed, kind, s.suffix, append(append([]string{}, s.typed...), goldenKindArgs(kind)...), s.env, "")
	}
}

// goldenDefault is the node n's default runs: its unnamed DefaultLeaf or
// the child Default names; nil when it has neither.
func goldenDefault(n *clireg.Node) *clireg.Node {
	if n.DefaultLeaf != nil {
		return n.DefaultLeaf
	}
	if n.Default == "" {
		return nil
	}
	for _, c := range n.Children {
		if c != nil && !c.Transparent && c.Name == n.Default {
			return c
		}
	}
	return nil
}

// goldenDefaultSkip is why a case whose arguments after n's words are args
// must not run because it would reach n's default ("" when it may run). A
// word that a child always matches (no When) never reaches the default;
// one a When child matches might, so it counts.
func goldenDefaultSkip(n *clireg.Node, args []string) string {
	d := goldenDefault(n)
	if d == nil {
		return ""
	}
	var on clireg.On
	switch {
	case len(args) == 0:
		on = clireg.OnAbsent
	case strings.HasPrefix(args[0], "-"):
		on = clireg.OnFlag
	default:
		on = clireg.OnWord
		if goldenChildAlwaysMatches(n, args[0]) {
			return ""
		}
	}
	if n.DefaultOn&on == 0 {
		return ""
	}
	if d.Golden.Skip != "" {
		return d.Golden.Skip
	}
	if on == clireg.OnAbsent {
		return d.Golden.SkipBare
	}
	return ""
}

// goldenChildAlwaysMatches reports whether a non-transparent child of n
// with no When condition is spelled word.
func goldenChildAlwaysMatches(n *clireg.Node, word string) bool {
	for _, c := range n.Children {
		if c == nil || c.Transparent || c.When != nil {
			continue
		}
		if c.Name == word {
			return true
		}
		for _, a := range c.Aliases {
			if a == word {
				return true
			}
		}
	}
	return false
}

func (g *goldenGen) kindCases(kinds []string, s goldenSpelling, skipBare string) {
	for _, kind := range kinds {
		if kind == "bare" && skipBare != "" {
			g.add(s.typed, kind, s.suffix, nil, nil, skipBare)
			continue
		}
		g.add(s.typed, kind, s.suffix, append(append([]string{}, s.typed...), goldenKindArgs(kind)...), s.env, "")
	}
}

// visit adds the cases of n (reached by spelling s) and everything below it.
// canon is n's ID words.
func (g *goldenGen) visit(n *clireg.Node, typed, canon []string, env map[string]string) {
	spells := []goldenSpelling{{typed, env, ""}}
	if len(canon) > 0 {
		spells = g.spellings(n, typed[:len(typed)-1], canon, env)
		if n.When != nil {
			env = goldenMerge(env, g.whenEnv[strings.Join(canon, " ")])
		}
	}
	for _, s := range spells {
		g.nodeCases(n, s)
	}
	if n.Golden.Skip != "" {
		return
	}
	for _, c := range n.Children {
		if c == nil || !c.Transparent {
			continue
		}
		// The transparent word's spellings, keyed as typed after n.
		for _, s := range g.spellings(c, typed, append(append([]string{}, canon...), c.Name), env) {
			if c.Golden.Skip != "" {
				g.add(s.typed, "skipped", s.suffix, nil, nil, c.Golden.Skip)
				continue
			}
			g.branchCases(n, s, c.Golden.SkipBare)
			w := s.typed[len(s.typed)-1]
			twice := append(append([]string{}, s.typed...), w)
			// The second word is not dropped again: it reaches n as a word.
			if why := goldenDefaultSkip(n, []string{w}); why != "" {
				g.add(twice, "bare", s.suffix, nil, nil, why)
				continue
			}
			g.add(twice, "bare", s.suffix, twice, s.env, "")
		}
	}
	for _, c := range n.Children {
		if c == nil || c.Transparent {
			continue
		}
		g.visit(c, append(append([]string{}, typed...), c.Name), append(append([]string{}, canon...), c.Name), env)
	}
}

// goldenLine is one line of the corpus file.
type goldenLine struct {
	Case    string            `json:"case"`
	Skipped string            `json:"skipped,omitempty"`
	Argv    []string          `json:"argv,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Exit    *int              `json:"exit,omitempty"`
	Stdout  *string           `json:"stdout,omitempty"`
	Stderr  *string           `json:"stderr,omitempty"`
}

// goldenResult is what one run of a case printed and returned.
type goldenResult struct {
	Exit           int
	Stdout, Stderr string
	TimedOut       bool
	Err            error // the binary did not start
}

var goldenTimestamp = regexp.MustCompile(`(?m)^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `)

// goldenNormalise strips log's date-time prefix at each line start and
// writes the case directory as $DIR. Nothing else.
func goldenNormalise(s, dir string) string {
	s = goldenTimestamp.ReplaceAllString(s, "")
	return strings.ReplaceAll(s, dir, "$DIR")
}

// runGoldenCase runs c with bin in a fresh directory under parent: an empty
// environment plus PATH, HOME, TMPDIR, LANG=C, a closed proxy,
// CARLOS_DATA_DIR and the case's own variables; stdin empty; argv[0]
// "carlos", so a usage line naming it reads the same from any binary.
func runGoldenCase(bin, parent string, c goldenCase) goldenResult {
	dir, err := os.MkdirTemp(parent, "case-")
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err == nil {
		err = os.Mkdir(filepath.Join(dir, "tmp"), 0o755)
	}
	if err != nil {
		return goldenResult{Err: err}
	}
	defer os.RemoveAll(dir)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"TMPDIR=" + filepath.Join(dir, "tmp"),
		"LANG=C",
		"HTTP_PROXY=http://127.0.0.1:9",
		"HTTPS_PROXY=http://127.0.0.1:9",
		"CARLOS_DATA_DIR=" + filepath.Join(dir, "data"),
	}
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+c.Env[k])
	}
	ctx, cancel := context.WithTimeout(context.Background(), goldenCaseLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, c.Argv...)
	cmd.Args[0] = "carlos"
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	r := goldenResult{
		Stdout: goldenNormalise(stdout.String(), dir),
		Stderr: goldenNormalise(stderr.String(), dir),
	}
	if ctx.Err() != nil {
		r.TimedOut = true
		return r
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		r.Err = err
		return r
	}
	r.Exit = cmd.ProcessState.ExitCode()
	return r
}

// gitAbove is the first .git (directory or file) at dir or above it, over
// the path as written and with its symlinks resolved; "" when there is
// none. Anything but "does not exist" counts as there.
func gitAbove(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	starts := []string{dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil && resolved != dir {
		starts = append(starts, resolved)
	}
	for _, d := range starts {
		for {
			path := filepath.Join(d, ".git")
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return path
			}
			parent := filepath.Dir(d)
			if parent == d {
				break
			}
			d = parent
		}
	}
	return ""
}

// runGoldenCases runs every non-skipped case, at most goldenConcurrency at
// once, and returns the results by case.
func runGoldenCases(t *testing.T, bin string, cases []goldenCase) map[string]goldenResult {
	parent := t.TempDir()
	// The CLI's config discovery walks up from the working directory: a
	// .carlos/config above the cases would change what they print. TestMain
	// moves the temp root away from one; this holds it to that.
	if p := configAbove(parent); p != "" {
		t.Fatalf("%s is above the cases' directory %s", p, parent)
	}
	// Some commands (canary) run git, whose discovery also walks up: a
	// repository above the cases would change what they print, and the
	// corpus was recorded outside one. Refused rather than fenced with
	// GIT_CEILING_DIRECTORIES, which would change the cases' environment.
	if p := gitAbove(parent); p != "" {
		t.Fatalf("%s is above the cases' directory %s: git would find that repository; set TMPDIR to a directory outside any git checkout", p, parent)
	}
	out := map[string]goldenResult{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, goldenConcurrency)
	for _, c := range cases {
		if c.Skipped != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r := runGoldenCase(bin, parent, c)
			mu.Lock()
			out[c.Case] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// checkGoldenRun fails the test for each case that timed out or did not
// start.
func checkGoldenRun(t *testing.T, results map[string]goldenResult) {
	t.Helper()
	keys := make([]string, 0, len(results))
	for k := range results {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r := results[k]
		switch {
		case r.TimedOut:
			t.Errorf("case %q ran past %s (mark its node Golden.SkipBare or Golden.Skip with a reason)", k, goldenCaseLimit)
		case r.Err != nil:
			t.Errorf("case %q: %v", k, r.Err)
		}
	}
}

func TestCLIGolden(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the binary once per corpus case")
	}
	cases, err := goldenCases(commandRoot(), goldenWhenEnv)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.Case] = true
	}
	for _, c := range goldenExtraCases() {
		if seen[c.Case] {
			t.Fatalf("extra case %q twice", c.Case)
		}
		seen[c.Case] = true
		cases = append(cases, c)
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].Case < cases[j].Case })
	if *goldenRecord {
		recordGolden(t, cases)
		return
	}
	replayGolden(t, cases)
}

// recordGolden builds -base, runs every case twice, fails on any case whose
// two runs differ, and writes the corpus.
func recordGolden(t *testing.T, cases []goldenCase) {
	if *goldenBase == "" {
		t.Fatal("-record needs -base <commit>")
	}
	bin := buildGoldenBase(t, *goldenBase)
	first := runGoldenCases(t, bin, cases)
	checkGoldenRun(t, first)
	second := runGoldenCases(t, bin, cases)
	checkGoldenRun(t, second)
	for _, c := range cases {
		if c.Skipped != "" {
			continue
		}
		if a, b := first[c.Case], second[c.Case]; !reflect.DeepEqual(a, b) {
			t.Errorf("case %q is not deterministic: two runs differ (exit %d/%d, stdout %q/%q, stderr %q/%q): mark its node Golden.Skip with the reason",
				c.Case, a.Exit, b.Exit, a.Stdout, b.Stdout, a.Stderr, b.Stderr)
		}
	}
	if t.Failed() {
		t.Fatalf("%s not written", goldenFile)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, c := range cases {
		line := goldenLine{Case: c.Case, Skipped: c.Skipped}
		if c.Skipped == "" {
			r := first[c.Case]
			line.Argv, line.Env = c.Argv, c.Env
			line.Exit, line.Stdout, line.Stderr = &r.Exit, &r.Stdout, &r.Stderr
		}
		if err := enc.Encode(line); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(goldenFile, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("recorded %d cases from %s into %s", len(cases), *goldenBase, goldenFile)
}

// buildGoldenBase extracts base with git archive into a fresh directory
// under the temp root and builds the binary there. The directory goes when
// the test ends, failed or not.
func buildGoldenBase(t *testing.T, base string) string {
	dir, err := os.MkdirTemp("", "clireg-golden-base-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	src := filepath.Join(dir, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := exec.Command("git", "archive", base)
	archive.Dir = moduleRoot
	untar := exec.Command("tar", "-x", "-C", src)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	untar.Stdin = pipe
	var archiveErr, untarErr bytes.Buffer
	archive.Stderr, untar.Stderr = &archiveErr, &untarErr
	if err := untar.Start(); err != nil {
		t.Fatal(err)
	}
	if err := archive.Run(); err != nil {
		untar.Wait()
		t.Fatalf("git archive %s: %v\n%s", base, err, archiveErr.Bytes())
	}
	if err := untar.Wait(); err != nil {
		t.Fatalf("tar: %v\n%s", err, untarErr.Bytes())
	}
	bin := filepath.Join(dir, "carlos")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, ".")
	build.Dir = src
	build.Env = carlosBuildEnv
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", base, err, out)
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	return bin
}

// replayGolden runs every case against this tree's binary and reports each
// difference from the corpus, plus cases only one side has.
func replayGolden(t *testing.T, cases []goldenCase) {
	want, err := readGolden(goldenFile)
	if err != nil {
		t.Fatalf("%v (record it: go test . -run '^TestCLIGolden$' -record -base <commit>)", err)
	}
	generated := map[string]bool{}
	var run []goldenCase
	for _, c := range cases {
		generated[c.Case] = true
		w, ok := want[c.Case]
		if !ok {
			t.Errorf("case %q: the tree generates it, %s lacks it (re-record)", c.Case, goldenFile)
			continue
		}
		if w.Skipped != c.Skipped || !reflect.DeepEqual(w.Argv, nilIfEmpty(c.Argv)) || !reflect.DeepEqual(w.Env, nilIfEmptyMap(c.Env)) {
			t.Errorf("case %q: file has skipped=%q argv=%q env=%v, the tree generates skipped=%q argv=%q env=%v (re-record)",
				c.Case, w.Skipped, w.Argv, w.Env, c.Skipped, c.Argv, c.Env)
			continue
		}
		run = append(run, c)
	}
	for k := range want {
		if !generated[k] {
			t.Errorf("case %q: in %s, the tree no longer generates it", k, goldenFile)
		}
	}
	got := runGoldenCases(t, sharedCarlos(t), run)
	checkGoldenRun(t, got)
	for _, c := range run {
		if c.Skipped != "" {
			continue
		}
		w, g := want[c.Case], got[c.Case]
		if g.TimedOut || g.Err != nil {
			continue
		}
		if w.Exit == nil || w.Stdout == nil || w.Stderr == nil {
			t.Errorf("case %q: line in %s has no exit, stdout or stderr", c.Case, goldenFile)
			continue
		}
		if *w.Exit != g.Exit {
			t.Errorf("case %q: exit: want %d, got %d", c.Case, *w.Exit, g.Exit)
		}
		if *w.Stdout != g.Stdout {
			t.Errorf("case %q: stdout: %s", c.Case, goldenDiff(*w.Stdout, g.Stdout))
		}
		if *w.Stderr != g.Stderr {
			t.Errorf("case %q: stderr: %s", c.Case, goldenDiff(*w.Stderr, g.Stderr))
		}
	}
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

func nilIfEmptyMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return m
}

// goldenDiff names the first line where want and got part.
func goldenDiff(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g || i >= len(wl) || i >= len(gl) {
			return fmt.Sprintf("line %d: want %q, got %q", i+1, w, g)
		}
	}
	return fmt.Sprintf("want %q, got %q", want, got)
}

func readGolden(path string) (map[string]goldenLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]goldenLine{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for n := 1; sc.Scan(); n++ {
		var l goldenLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("%s:%d: %v", path, n, err)
		}
		if _, dup := out[l.Case]; dup {
			return nil, fmt.Errorf("%s:%d: case %q twice", path, n, l.Case)
		}
		out[l.Case] = l
	}
	return out, sc.Err()
}

// The generator against a small tree with every shape the real one will
// have: a leaf with an alias, a branch with a named default, a branch with
// an unnamed default, a transparent word, a When node, a skipped node and a
// branch whose bare case is skipped.
func TestGoldenCasesGenerator(t *testing.T) {
	run := func(*clireg.Invocation) error { return nil }
	leaf := func(name string, aliases ...string) *clireg.Node {
		return &clireg.Node{Name: name, Aliases: aliases, Run: run}
	}
	root := &clireg.Node{
		Fallback: func(args, consumed []string) {},
		Children: []*clireg.Node{
			leaf("a", "aa"),
			{
				Name:     "b",
				Fallback: func(args, consumed []string) {},
				Children: []*clireg.Node{
					leaf("c"),
					{Name: "r", Transparent: true},
				},
				DefaultLeaf: &clireg.Node{Run: run},
				DefaultOn:   clireg.OnAbsent,
			},
			{
				Name:      "d",
				Children:  []*clireg.Node{leaf("list", "ls")},
				Default:   "list",
				DefaultOn: clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
			},
			{
				Name:     "w",
				When:     func() bool { return false },
				Fallback: func(args, consumed []string) {},
				Children: []*clireg.Node{leaf("x")},
			},
			{Name: "s", Run: run, Golden: clireg.Golden{Skip: "touches the box"}},
			{
				Name:     "q",
				Fallback: func(args, consumed []string) {},
				Children: []*clireg.Node{leaf("y")},
				Golden:   clireg.Golden{SkipBare: "starts a daemon"},
			},
			// A named default with Skip, admitting absent and word: the
			// help child takes "help" before the default can.
			{
				Name:     "e",
				Fallback: func(args, consumed []string) {},
				Children: []*clireg.Node{
					{Name: "run", Run: run, Golden: clireg.Golden{Skip: "opens a browser"}},
					leaf("help"),
					{Name: "t", Transparent: true},
				},
				Default:   "run",
				DefaultOn: clireg.OnAbsent | clireg.OnWord,
			},
			// An unnamed default with Skip, admitting absent and flag.
			{
				Name:        "f",
				Fallback:    func(args, consumed []string) {},
				Children:    []*clireg.Node{leaf("g")},
				DefaultLeaf: &clireg.Node{Run: run, Golden: clireg.Golden{Skip: "prompts"}},
				DefaultOn:   clireg.OnAbsent | clireg.OnFlag,
			},
			// A named default with SkipBare, admitting everything.
			{
				Name:      "h",
				Children:  []*clireg.Node{{Name: "k", Run: run, Golden: clireg.Golden{SkipBare: "waits on stdin"}}},
				Default:   "k",
				DefaultOn: clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
			},
			// An unnamed default with SkipBare, admitting everything.
			{
				Name:        "u",
				DefaultLeaf: &clireg.Node{Run: run, Golden: clireg.Golden{SkipBare: "tails a log"}},
				DefaultOn:   clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
			},
		},
	}
	got, err := goldenCases(root, map[string]map[string]string{"w": {"W_ON": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	byCase := map[string]goldenCase{}
	var keys []string
	for _, c := range got {
		byCase[c.Case] = c
		keys = append(keys, c.Case)
	}
	if !sort.StringsAreSorted(keys) {
		t.Errorf("cases not sorted: %q", keys)
	}
	type want struct {
		argv    []string
		env     map[string]string
		skipped string
	}
	wants := map[string]want{
		"<root> | bare":                   {argv: []string{}},
		"<root> | help":                   {argv: []string{"help"}},
		"<root> | --zz-unknown-flag":      {argv: []string{"--zz-unknown-flag"}},
		"a | -h":                          {argv: []string{"a", "-h"}},
		"a | --zz-unknown-flag":           {argv: []string{"a", "--zz-unknown-flag"}},
		"aa | -h":                         {argv: []string{"aa", "-h"}},
		"aa | --zz-unknown-flag":          {argv: []string{"aa", "--zz-unknown-flag"}},
		"b | bare":                        {argv: []string{"b"}},
		"b | zz-unknown":                  {argv: []string{"b", "zz-unknown"}},
		"b | -h":                          {argv: []string{"b", "-h"}},
		"b c | -h":                        {argv: []string{"b", "c", "-h"}},
		"b r | bare":                      {argv: []string{"b", "r"}},
		"b r | -h":                        {argv: []string{"b", "r", "-h"}},
		"b r | zz-unknown":                {argv: []string{"b", "r", "zz-unknown"}},
		"b r r | bare":                    {argv: []string{"b", "r", "r"}},
		"d | bare":                        {argv: []string{"d"}},
		"d list | -h":                     {argv: []string{"d", "list", "-h"}},
		"d ls | --zz-unknown-flag":        {argv: []string{"d", "ls", "--zz-unknown-flag"}},
		"w | bare (when on)":              {argv: []string{"w"}, env: map[string]string{"W_ON": "1"}},
		"w | bare (when off)":             {argv: []string{"w"}},
		"w | -h (when off)":               {argv: []string{"w", "-h"}},
		"w x | -h":                        {argv: []string{"w", "x", "-h"}, env: map[string]string{"W_ON": "1"}},
		"s | skipped":                     {skipped: "touches the box"},
		"q | bare":                        {skipped: "starts a daemon"},
		"q | -h":                          {argv: []string{"q", "-h"}},
		"q y | --zz-unknown-flag":         {argv: []string{"q", "y", "--zz-unknown-flag"}},
		"b | --zz-unknown-flag":           {argv: []string{"b", "--zz-unknown-flag"}},
		"<root> | -h":                     {argv: []string{"-h"}},
		"w | zz-unknown (when on)":        {argv: []string{"w", "zz-unknown"}, env: map[string]string{"W_ON": "1"}},
		"b r | --zz-unknown-flag":         {argv: []string{"b", "r", "--zz-unknown-flag"}},
		"d list | --zz-unknown-flag":      {argv: []string{"d", "list", "--zz-unknown-flag"}},
		"w x | --zz-unknown-flag":         {argv: []string{"w", "x", "--zz-unknown-flag"}, env: map[string]string{"W_ON": "1"}},
		"w | --zz-unknown-flag (when on)": {argv: []string{"w", "--zz-unknown-flag"}, env: map[string]string{"W_ON": "1"}},
	}
	for k, w := range wants {
		c, ok := byCase[k]
		if !ok {
			t.Errorf("no case %q", k)
			continue
		}
		if c.Skipped != w.skipped {
			t.Errorf("%q: skipped %q, want %q", k, c.Skipped, w.skipped)
		}
		if w.skipped != "" {
			if c.Argv != nil {
				t.Errorf("%q: skipped case has argv %q", k, c.Argv)
			}
			continue
		}
		if !reflect.DeepEqual(c.Argv, w.argv) {
			t.Errorf("%q: argv %q, want %q", k, c.Argv, w.argv)
		}
		if !reflect.DeepEqual(nilIfEmptyMap(c.Env), w.env) {
			t.Errorf("%q: env %v, want %v", k, c.Env, w.env)
		}
	}
	// Six cases per branch spelling, two per leaf spelling (an unnamed
	// default's coincide with its branch's), one per skip.
	counts := map[string]int{}
	for _, k := range keys {
		counts[strings.SplitN(k, " | ", 2)[0]]++
	}
	wantCounts := map[string]int{
		"<root>": 6, "a": 2, "aa": 2, "b": 6, "b c": 2, "b r": 6, "b r r": 1,
		"d": 6, "d list": 2, "d ls": 2, "w": 12, "w x": 2, "s": 1, "q": 6, "q y": 2,
		"e": 6, "e run": 1, "e help": 2, "e t": 6, "e t t": 1, "f": 7, "f g": 2,
		"h": 6, "h k": 2, "u": 6,
	}
	if !reflect.DeepEqual(counts, wantCounts) {
		t.Errorf("cases per spelling: %v, want %v", counts, wantCounts)
	}
	for _, k := range keys {
		if strings.HasPrefix(k, "s ") && k != "s | skipped" {
			t.Errorf("skipped node produced %q", k)
		}
	}

	// Defaults' skips, exactly: every case under e, f, h and u, with the
	// reason when it is skipped ("" when it runs).
	defaultCases := map[string]string{
		"e | bare":                   "opens a browser",
		"e | help":                   "", // the help child, not the default
		"e | -h":                     "",
		"e | --help":                 "",
		"e | zz-unknown":             "opens a browser",
		"e | --zz-unknown-flag":      "",
		"e run | skipped":            "opens a browser",
		"e help | -h":                "",
		"e help | --zz-unknown-flag": "",
		"e t | bare":                 "opens a browser",
		"e t | help":                 "",
		"e t | -h":                   "",
		"e t | --help":               "",
		"e t | zz-unknown":           "opens a browser",
		"e t | --zz-unknown-flag":    "",
		"e t t | bare":               "opens a browser",
		"f | bare":                   "prompts",
		"f | help":                   "",
		"f | -h":                     "prompts",
		"f | --help":                 "prompts",
		"f | zz-unknown":             "",
		"f | --zz-unknown-flag":      "prompts",
		"f | default skipped":        "prompts",
		"f g | -h":                   "",
		"f g | --zz-unknown-flag":    "",
		"h | bare":                   "waits on stdin",
		"h | help":                   "",
		"h | -h":                     "",
		"h | --help":                 "",
		"h | zz-unknown":             "",
		"h | --zz-unknown-flag":      "",
		"h k | -h":                   "",
		"h k | --zz-unknown-flag":    "",
		"u | bare":                   "tails a log",
		"u | help":                   "",
		"u | -h":                     "",
		"u | --help":                 "",
		"u | zz-unknown":             "",
		"u | --zz-unknown-flag":      "",
	}
	gotDefault := map[string]string{}
	for _, c := range got {
		switch strings.SplitN(c.Case, " ", 2)[0] {
		case "e", "f", "h", "u":
			gotDefault[c.Case] = c.Skipped
			if (c.Skipped == "") == (c.Argv == nil) {
				t.Errorf("%q: skipped %q with argv %q", c.Case, c.Skipped, c.Argv)
			}
		}
	}
	if !reflect.DeepEqual(gotDefault, defaultCases) {
		t.Errorf("default-skip cases:\n got %v\nwant %v", gotDefault, defaultCases)
	}

	// A When node with no switch is an error, not a silent pair of cases.
	if _, err := goldenCases(root, nil); err == nil {
		t.Error("goldenCases: no error for a When node missing from whenEnv")
	}
}

// gitAbove finds a .git (a directory, or a worktree's file) above a nested
// directory, and nothing when there is none.
func TestGoldenCasesGitAbove(t *testing.T) {
	root := t.TempDir()
	if p := gitAbove(root); p != "" {
		t.Fatalf("gitAbove(%s) = %q before any .git exists (the temp root is inside a repository)", root, p)
	}
	nested := filepath.Join(root, "repo", "a", "b")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if p := gitAbove(nested); p != "" {
		t.Errorf("gitAbove(%s) = %q, want none", nested, p)
	}
	for _, asDir := range []bool{true, false} {
		git := filepath.Join(root, "repo", ".git")
		var err error
		if asDir {
			err = os.Mkdir(git, 0o755)
		} else {
			err = os.WriteFile(git, []byte("gitdir: elsewhere\n"), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		if p := gitAbove(nested); p != git {
			t.Errorf("gitAbove(%s) with .git (dir %v) = %q, want %q", nested, asDir, p, git)
		}
		if err := os.RemoveAll(git); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGoldenNormalise(t *testing.T) {
	dir := "/var/tmp/x/case-1"
	in := "2026/11/09 10:11:12 open " + dir + "/data/registry.db: no\nkept 2026/11/09 10:11:12 mid-line\n"
	want := "open $DIR/data/registry.db: no\nkept 2026/11/09 10:11:12 mid-line\n"
	if got := goldenNormalise(in, dir); got != want {
		t.Errorf("goldenNormalise = %q, want %q", got, want)
	}
}
