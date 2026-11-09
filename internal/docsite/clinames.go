package docsite

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strings"
)

// TopLevelNames returns the top-level commands a reader can type: the
// first word of every command in parity/cli.tsv whose audience is not
// internal, deduplicated and sorted.
//
// The file is the projection of the binary's command tree (written by
// package main's TestCLIProjection), not the usage text: the tree is the
// CLI and the usage text is prose about it. A gate against the prose would
// prove only that the docs agree with a second copy of the docs, which is
// exactly the drift worth catching. A branch such as `apps` has no line of
// its own, only its descendants, hence the first word.
func TopLevelNames(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(f)
	n := 0
	header := false
	for sc.Scan() {
		n++
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if !header {
			if cols[0] != "id" {
				return nil, fmt.Errorf("%s:%d: want the header line first", path, n)
			}
			header = true
			continue
		}
		if len(cols) < 2 || cols[0] == "" {
			return nil, fmt.Errorf("%s:%d: want an id and an audience", path, n)
		}
		if cols[1] == "internal" {
			continue
		}
		word, _, _ := strings.Cut(cols[0], " ")
		if !seen[word] {
			seen[word] = true
			out = append(out, word)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
