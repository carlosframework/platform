// The fleet record labels copy keys (spec §9, and the keys the T7 UX pass
// added) are held in the code by their markers: every key must have at least
// one `// draft for copy review (Cnn)` or, once reviewed,
// `// approved copy (Cnn), Luna review by Paul's delegation 2026-11-14` in a
// Go source file, so a string cannot lose its place in the deck unnoticed.
// The approved text itself is held by TestFleetRecordLabelsApprovedCopyApplied.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// instancesLabelCopyKeys is C01-C45 from the spec and plan, then C46-C50
// from the UX pass (docs/drafts/fleet-record-labels/README.md).
var instancesLabelCopyKeys = func() []string {
	var keys []string
	for i := 1; i <= 50; i++ {
		keys = append(keys, fmt.Sprintf("C%02d", i))
	}
	return keys
}()

var instancesLabelCopyMarker = regexp.MustCompile(`(?:draft for copy review \((C[0-9]{2})\)|approved copy \((C[0-9]{2})\), Luna review by Paul's delegation 2026-11-14)`)

// instancesLabelCopyMarks maps each key to the marked lines under root's Go
// sources, test files excluded.
func instancesLabelCopyMarks(t *testing.T, root string) map[string][]string {
	t.Helper()
	marks := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "testdata" || name == "docs") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		lines := strings.Split(string(raw), "\n")
		for i, line := range lines {
			for _, m := range instancesLabelCopyMarker.FindAllStringSubmatch(line, -1) {
				// A marker on a line of its own names the line below.
				text := line
				if strings.HasPrefix(strings.TrimSpace(line), "//") && i+1 < len(lines) {
					text = lines[i+1]
				}
				key := m[1] + m[2] // one of the two forms matched
				marks[key] = append(marks[key], fmt.Sprintf("%s:%d: %s", path, i+1, strings.TrimSpace(text)))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return marks
}

func TestInstancesLabelCopyKeysPresent(t *testing.T) {
	marks := instancesLabelCopyMarks(t, ".")
	var missing []string
	for _, key := range instancesLabelCopyKeys {
		if len(marks[key]) == 0 {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("copy keys with no `draft for copy review (Cnn)` or `approved copy (Cnn), ...` marker in the tree: %s", strings.Join(missing, ", "))
	}
	for key, lines := range marks {
		for _, line := range lines {
			if strings.Contains(line, "—") {
				t.Errorf("%s has an em dash: %s", key, line)
			}
		}
	}
}

// The console's copy of C31's reasons (C46, named by C42) says what the
// CLI's C31 says, word for word: one review covers both.
func TestInstancesLabelConsoleReasonsMatchTheCLI(t *testing.T) {
	reason := regexp.MustCompile(`^"([a-z_]+)":\s*"([^"]*)",`)
	byKey := func(lines []string) map[string]string {
		out := map[string]string{}
		for _, line := range lines {
			_, text, _ := strings.Cut(line, ": ")
			if m := reason.FindStringSubmatch(strings.TrimSpace(text)); m != nil {
				out[m[1]] = m[2]
			}
		}
		return out
	}
	marks := instancesLabelCopyMarks(t, ".")
	cli, console := byKey(marks["C31"]), byKey(marks["C46"])
	if len(console) == 0 {
		t.Fatal("no C46 reasons found")
	}
	for k, text := range console {
		if cli[k] != text {
			t.Errorf("reason %s: console (C46) %q, CLI (C31) %q", k, text, cli[k])
		}
	}
}
