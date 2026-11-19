// Command gitleaks-gate is `make gitleaks` (.amadan/ci.d/80-gitleaks): it
// proves the scan still finds planted keys, then scans the tracked files.
//
// gitleaks does the finding, with its default rules less the exact values
// .gitleaks.toml allows. This program decides what is scanned and what a
// finding means, as scripts/govulncheck-gate does for govulncheck: every
// tracked file is scanned except the ones notscanned.go names by exact path,
// and every finding fails the step except the key the gate plants itself.
//
// Anything it cannot establish is a failure: the wrong binary, a config
// gitleaks will not load, a report it cannot read, or a scan that did not
// find the key planted beside the tracked files.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

const (
	gitleaksModule = "github.com/zricethezav/gitleaks/v8"

	// exitFindings is the status gitleaks is told to use for "found
	// something", so that its own failures (status 1) cannot be mistaken
	// for a scan that finished.
	exitFindings = 3
)

// finding is the part of gitleaks' JSON report the gate reads.
type finding struct {
	RuleID    string
	File      string
	Secret    string
	StartLine int
}

func main() {
	bin := flag.String("gitleaks", "", "path to the gitleaks binary")
	version := flag.String("version", "", "the version the gitleaks binary must be")
	config := flag.String("config", ".gitleaks.toml", "path to the gitleaks config")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *bin, *version, *config)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gitleaks-gate:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, bin, version, config string) error {
	if err := checkBinary(bin, version); err != nil {
		return err
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		return err
	}
	if config, err = filepath.Abs(config); err != nil {
		return err
	}
	if err := selfTest(ctx, bin, config); err != nil {
		return fmt.Errorf("self-test: %w", err)
	}
	return scanTracked(ctx, bin, config)
}

// checkBinary refuses anything but the pinned gitleaks. The version comes
// from the build information, because a `go install` build prints a
// placeholder for `gitleaks version`.
func checkBinary(bin, version string) error {
	if bin == "" || version == "" {
		return errors.New("-gitleaks and -version are required")
	}
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return fmt.Errorf("read the gitleaks binary: %w", err)
	}
	if info.Main.Path != gitleaksModule || info.Main.Version != version {
		return fmt.Errorf("%s is %s %s, want %s %s", bin, info.Main.Path, info.Main.Version, gitleaksModule, version)
	}
	return nil
}

// scan runs gitleaks over dir and returns everything it reported. Any end
// other than a finished scan with a report that agrees with its exit status
// is an error.
func scan(ctx context.Context, bin, config, dir string) ([]finding, error) {
	reportDir, err := os.MkdirTemp("", "gitleaks-gate-report-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(reportDir)
	report := filepath.Join(reportDir, "report.json")

	// --ignore-gitleaks-allow: a `gitleaks:allow` comment would otherwise
	// hide a finding on its line with no review of the value.
	cmd := exec.CommandContext(ctx, bin, "dir",
		"--no-banner", "--no-color", "--log-level", "error",
		"--ignore-gitleaks-allow",
		"--config", config,
		"--report-format", "json", "--report-path", report,
		"--exit-code", strconv.Itoa(exitFindings),
		".")
	cmd.Dir = dir
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	status := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, fmt.Errorf("run gitleaks: %w", err)
		}
		status = exit.ExitCode()
	}
	if status != 0 && status != exitFindings {
		return nil, fmt.Errorf("gitleaks exited %d: %s", status, strings.TrimSpace(output.String()))
	}
	data, err := os.ReadFile(report)
	if err != nil {
		return nil, fmt.Errorf("read the gitleaks report: %w", err)
	}
	var findings []finding
	if err := json.Unmarshal(data, &findings); err != nil {
		return nil, fmt.Errorf("parse the gitleaks report: %w", err)
	}
	if (status == exitFindings) != (len(findings) > 0) {
		return nil, fmt.Errorf("gitleaks exited %d with %d findings in its report", status, len(findings))
	}
	return findings, nil
}

// scanTracked scans the tracked files of the repository in the current
// directory and fails on every finding.
func scanTracked(ctx context.Context, bin, config string) error {
	tree, err := scanTree(ctx, bin, config, ".")
	if err != nil {
		return err
	}
	fmt.Printf("gitleaks: scanned %d tracked files; %d not scanned, by exact path (scripts/gitleaks-gate/notscanned.go)\n",
		tree.scanned, tree.skipped)
	if len(tree.standing) == 0 {
		fmt.Println("gitleaks: clean")
		return nil
	}
	for _, f := range tree.standing {
		// Never the value: this goes to the CI log.
		fmt.Printf("%s:%d: %s\n", f.File, f.StartLine, f.RuleID)
	}
	return fmt.Errorf("%d findings above: remove the value and rotate it if it was ever real; a fake a test needs is allowed by exact value in .gitleaks.toml", len(tree.standing))
}

// treeScan is what scanTree found in one repository.
type treeScan struct {
	scanned  int       // tracked files copied and scanned
	skipped  int       // tracked files left out because notScanned names them
	standing []finding // every finding but the planted sentinel, by file and line
}

// scanTree copies the tracked files of repo into a scratch directory, adds a
// sentinel key beside them, scans the lot and returns every finding but the
// sentinel's. A scan that does not report the sentinel is an error.
//
// The sentinel goes in a file whose name is random for each run and which is
// created only if nothing is there, so it can never replace or hide a tracked
// file: a tracked file of any name, gitleaks-gate-sentinel.env included, is
// copied and scanned like the rest. Only the sentinel's own finding, its
// exact value in its own file, is set aside.
func scanTree(ctx context.Context, bin, config, repo string) (treeScan, error) {
	dir, err := os.MkdirTemp("", "gitleaks-gate-tree-")
	if err != nil {
		return treeScan{}, err
	}
	defer os.RemoveAll(dir)

	scanned, skipped, err := copyTracked(ctx, repo, dir)
	if err != nil {
		return treeScan{}, err
	}
	sentinel := newKey(40)
	sentinelFile := "gitleaks-gate-sentinel-" + newKey(12) + ".env"
	out, err := os.OpenFile(filepath.Join(dir, sentinelFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return treeScan{}, fmt.Errorf("plant the sentinel: %w", err)
	}
	_, err = fmt.Fprintf(out, "api_key = \"%s\"\n", sentinel)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return treeScan{}, fmt.Errorf("plant the sentinel: %w", err)
	}

	findings, err := scan(ctx, bin, config, dir)
	if err != nil {
		return treeScan{}, err
	}
	tree := treeScan{scanned: scanned, skipped: skipped}
	sawSentinel := false
	for _, f := range findings {
		if f.File == sentinelFile && f.Secret == sentinel {
			sawSentinel = true
			continue
		}
		tree.standing = append(tree.standing, f)
	}
	if !sawSentinel {
		return treeScan{}, errors.New("the scan did not report the key planted beside the tracked files")
	}
	sort.Slice(tree.standing, func(a, b int) bool {
		if tree.standing[a].File != tree.standing[b].File {
			return tree.standing[a].File < tree.standing[b].File
		}
		return tree.standing[a].StartLine < tree.standing[b].StartLine
	})
	return tree, nil
}

// copyTracked copies every tracked regular file of repo into dir, except the
// ones notScanned names, and returns how many it copied and how many it left
// out. It reads the list from the index and the bytes from the working tree,
// so an uncommitted edit is scanned and an untracked file is not. git archive
// would do the copying but honours export-ignore, which would let a tracked
// .gitattributes take files out of the scan.
//
// Every notScanned entry has to be a tracked file: one that is not is an
// error, so the list cannot keep a path that a new file could later take.
func copyTracked(ctx context.Context, repo, dir string) (copied, skipped int, err error) {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "-z", "--stage")
	cmd.Dir = repo
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, fmt.Errorf("list tracked files: %w", err)
	}
	excluded := map[string]bool{}
	for _, path := range notScanned {
		excluded[path] = false
	}
	seen := map[string]bool{}
	for _, entry := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(entry, "\t")
		if !ok || seen[path] {
			continue
		}
		seen[path] = true
		if filepath.Base(path) == ".gitleaksignore" {
			return 0, 0, fmt.Errorf("%s is tracked: findings are allowed in .gitleaks.toml, by value, and not by fingerprint", path)
		}
		// Symlinks (120000) and submodules (160000) have no content here.
		if !strings.HasPrefix(meta, "100") {
			continue
		}
		if _, listed := excluded[path]; listed {
			excluded[path] = true
			skipped++
			continue
		}
		source := filepath.Join(repo, filepath.FromSlash(path))
		info, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted in the working tree: nothing left to scan
		}
		if err != nil {
			return 0, 0, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return 0, 0, err
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return 0, 0, err
		}
		if err := os.WriteFile(target, data, 0o600); err != nil {
			return 0, 0, err
		}
		copied++
	}
	for _, path := range notScanned {
		if !excluded[path] {
			return 0, 0, fmt.Errorf("notscanned.go names %s, which is not a tracked file: take it off the list", path)
		}
	}
	if copied == 0 {
		return 0, 0, errors.New("git lists no tracked files to scan")
	}
	return copied, skipped, nil
}

// newKey returns a random credential-shaped value of n characters. Its
// alphabet leaves out vowels and the letters of gitleaks' short stopwords
// (http, sync, vpn and the like), any of which would make the generic rule
// wave the value through and the test prove nothing.
func newKey(n int) string {
	const letters = "BCDFGJKLNPRSTZbcdfgjklnprstz"
	const digits = "2346789"
	alphabet := letters + digits
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	key := make([]byte, n)
	for i, b := range raw {
		// A value of letters alone is also waved through, so every
		// fourth character is a digit.
		if i%4 == 3 {
			key[i] = digits[int(b)%len(digits)]
		} else {
			key[i] = alphabet[int(b)%len(alphabet)]
		}
	}
	return string(key)
}

// newDigest returns 64 random lowercase hex characters that gitleaks' generic
// rule will report: no stopword inside it, and enough entropy.
func newDigest() string {
	for {
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			panic(err)
		}
		digest := hex.EncodeToString(raw)
		if strings.Contains(digest, "dead") || strings.Contains(digest, "feed") ||
			strings.Contains(digest, "000000") || strings.Contains(digest, "aaaaaa") {
			continue
		}
		if entropy(digest) > 3.6 {
			return digest
		}
	}
}

// entropy is the Shannon entropy gitleaks' generic rule requires above 3.5.
func entropy(s string) float64 {
	counts := map[rune]int{}
	for _, r := range s {
		counts[r]++
	}
	total := 0.0
	for _, n := range counts {
		p := float64(n) / float64(len(s))
		total -= p * math.Log2(p)
	}
	return total
}
