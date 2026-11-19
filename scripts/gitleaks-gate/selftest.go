package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// The self-test runs inside the gitleaks step because it needs the binary.
// It plants keys generated at run time, so none is ever committed.
//
// Each single-file case is scanned twice:
//
//   - with gitleaks' default rules alone, the control: the planted value has
//     to be found there, or the case proves nothing;
//   - with the real config: the planted key must still be reported.
//
// Then a whole repository is built and put through scanTree, the path the
// real scan takes, to prove what is and is not scanned (trackedTest).
const ordinaryFile = "internal/widgets/pump.go"

// selfCase is one file to scan and the value that must be reported on line.
type selfCase struct {
	name   string
	file   string
	body   string
	line   int
	secret string
}

func selfTest(ctx context.Context, bin, config string) error {
	cases := selfCases()

	control, err := os.MkdirTemp("", "gitleaks-gate-control-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(control)
	defaults := filepath.Join(control, "defaults.toml")
	if err := os.WriteFile(defaults, []byte("[extend]\nuseDefault = true\n"), 0o600); err != nil {
		return err
	}

	results := make([]error, len(cases))
	slots := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, c := range cases {
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			results[i] = c.run(ctx, bin, defaults, config)
		}()
	}
	wg.Wait()

	var failed []error
	planted := 0
	for i, c := range cases {
		verdict := "reported"
		if results[i] != nil {
			failed = append(failed, fmt.Errorf("%s: %w", c.name, results[i]))
			verdict = "FAILED"
		} else {
			planted++
		}
		fmt.Printf("self-test: %-8s %s\n", verdict, c.name)
	}
	tracked, err := trackedTest(ctx, bin, config, control)
	if err != nil {
		failed = append(failed, fmt.Errorf("tracked files: %w", err))
	}
	closed, err := failClosed(ctx, bin, config, control)
	if err != nil {
		failed = append(failed, err)
	}
	if len(failed) > 0 {
		return errors.Join(failed...)
	}
	fmt.Printf("self-test: %d planted keys reported, %d tracked files judged, %d broken setups refused\n",
		planted, tracked, closed)
	return nil
}

func (c selfCase) run(ctx context.Context, bin, defaults, config string) error {
	dir, err := os.MkdirTemp("", "gitleaks-gate-case-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, filepath.FromSlash(c.file))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(c.body), 0o600); err != nil {
		return err
	}

	found, err := scan(ctx, bin, defaults, dir)
	if err != nil {
		return fmt.Errorf("control scan: %w", err)
	}
	if !c.reported(found) {
		return fmt.Errorf("the default rules do not flag line %d, so this case proves nothing", c.line)
	}
	if found, err = scan(ctx, bin, config, dir); err != nil {
		return err
	}
	if !c.reported(found) {
		return errors.New("THE PLANTED KEY WAS HIDDEN")
	}
	return nil
}

// reported says whether findings include this case's value on its line.
func (c selfCase) reported(findings []finding) bool {
	for _, f := range findings {
		if f.File == c.file && f.StartLine == c.line && strings.Contains(f.Secret, c.secret) {
			return true
		}
	}
	return false
}

// trackedTest builds a git repository and scans it with scanTree, as the
// real scan does, to prove three things:
//
//   - a tracked file named gitleaks-gate-sentinel.env, the sentinel's old
//     fixed name, is scanned and its key reported: the sentinel cannot
//     replace or hide a tracked file;
//   - every file notScanned names is left out, and nothing else: the same
//     key under a near miss of each name (another directory above it, a
//     suffix, a prefix on the file name) is reported, as is one in a census
//     file the list does not name;
//   - a list entry that git does not track is refused.
//
// It returns how many tracked files it judged.
func trackedTest(ctx context.Context, bin, config, scratch string) (int, error) {
	repo := filepath.Join(scratch, "repo")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		return 0, err
	}
	want := map[string]string{} // file: the key that must be reported in it
	hidden := map[string]bool{} // files whose key must not be reported
	plant := func(file string) (string, error) {
		key := newKey(40)
		target := filepath.Join(repo, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return "", err
		}
		return key, os.WriteFile(target, []byte("api_key = \""+key+"\"\n"), 0o600)
	}
	expect := func(file string) error {
		key, err := plant(file)
		want[file] = key
		return err
	}

	if err := expect("gitleaks-gate-sentinel.env"); err != nil {
		return 0, err
	}
	if err := expect("internal/provision/zz_planted_census_test.go"); err != nil {
		return 0, err
	}
	for _, p := range notScanned {
		if _, err := plant(p); err != nil {
			return 0, err
		}
		hidden[p] = true
		dir, base := path.Split(p)
		for _, near := range []string{"x/" + p, p + ".orig", dir + "zz_" + base} {
			if err := expect(near); err != nil {
				return 0, err
			}
		}
	}
	if err := git(ctx, repo, "init", "-q"); err != nil {
		return 0, err
	}
	if err := git(ctx, repo, "add", "-A"); err != nil {
		return 0, err
	}

	tree, err := scanTree(ctx, bin, config, repo)
	if err != nil {
		return 0, err
	}
	if tree.skipped != len(notScanned) {
		return 0, fmt.Errorf("%d files left out, want the %d notscanned.go names", tree.skipped, len(notScanned))
	}
	got := map[string]bool{}
	for _, f := range tree.standing {
		switch {
		case hidden[f.File]:
			return 0, fmt.Errorf("%s is listed in notscanned.go but was scanned", f.File)
		case want[f.File] == "" || f.Secret != want[f.File] || f.StartLine != 1:
			return 0, fmt.Errorf("unexpected finding at %s:%d", f.File, f.StartLine)
		}
		got[f.File] = true
	}
	var missed []string
	for file := range want {
		if !got[file] {
			missed = append(missed, file)
		}
	}
	sort.Strings(missed)
	if len(missed) > 0 {
		return 0, fmt.Errorf("THE PLANTED KEY WAS HIDDEN in %s", strings.Join(missed, ", "))
	}
	fmt.Printf("self-test: %-8s a tracked file named gitleaks-gate-sentinel.env\n", "reported")
	fmt.Printf("self-test: %-8s %d near misses of the names notscanned.go lists\n", "reported", len(want)-1)
	fmt.Printf("self-test: %-8s the %d files notscanned.go lists\n", "skipped", len(hidden))

	// Untrack one listed file: the list now names a path git does not
	// track, which must be refused.
	if err := git(ctx, repo, "rm", "-q", "--cached", notScanned[0]); err != nil {
		return 0, err
	}
	if _, _, err := copyTracked(ctx, repo, filepath.Join(scratch, "stale")); err == nil {
		return 0, fmt.Errorf("a notscanned.go entry git does not track (%s) was not refused", notScanned[0])
	}
	fmt.Printf("self-test: %-8s a notscanned.go entry git does not track\n", "refused")
	return len(want) + len(hidden), nil
}

// git runs git in repo with no inherited repository settings, so it can
// only act on repo.
func git(ctx context.Context, repo string, args ...string) error {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = repo
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// failClosed checks that a setup that cannot scan is an error, never a pass.
func failClosed(ctx context.Context, bin, config, scratch string) (int, error) {
	dir := filepath.Join(scratch, "tree")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	broken := filepath.Join(scratch, "broken.toml")
	if err := os.WriteFile(broken, []byte("[[allowlists]\nregexes = ["), 0o600); err != nil {
		return 0, err
	}
	setups := []struct{ name, bin, config string }{
		{"a config that does not parse", bin, broken},
		{"a config that does not exist", bin, filepath.Join(scratch, "missing.toml")},
		{"a missing gitleaks binary", filepath.Join(scratch, "missing-gitleaks"), config},
	}
	for _, s := range setups {
		if _, err := scan(ctx, s.bin, s.config, dir); err == nil {
			return 0, fmt.Errorf("%s did not fail the scan", s.name)
		}
		fmt.Printf("self-test: %-8s %s\n", "refused", s.name)
	}
	if err := checkBinary(filepath.Join(scratch, "missing-gitleaks"), "v0.0.0"); err == nil {
		return 0, errors.New("a missing gitleaks binary passed the version check")
	}
	return len(setups), nil
}

func selfCases() []selfCase {
	key, digest := newKey(40), newDigest()
	ordinary := func(name, line, secret string) selfCase {
		body := "package widgets\n\n" + line + "\n"
		return selfCase{name: name, file: ordinaryFile, body: body, line: 3, secret: secret}
	}
	return []selfCase{
		ordinary("source file: a key", `const apiKey = "`+key+`"`, key),
		ordinary("source file: a 64-hex key", `const signingSecret = "`+digest+`"`, digest),
		ordinary("source file: a census-shaped entry", `{"internal/console/auth.go", "Pump.Start", "nonrecord", "key:RecordKey", "`+digest+`"},`, digest),
		ordinary("source file: a key marked gitleaks:allow", `const apiKey = "`+key+`" // gitleaks:allow`, key),
		ordinary("source file: a test's fake value outside tests", `const token = "tok-`+`flagship-2"`, "tok-"+"flagship-2"),
		{
			name: "allowed file: another key beside its allowed value", file: "internal/console/testdata/configseal_vectors.json",
			body: "{\n  \"note\": \"vectors\",\n  \"api_key\": \"" + key + "\"\n}\n", line: 3, secret: key,
		},
	}
}
