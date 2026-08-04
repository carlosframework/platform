package transcript

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Discover walks root recursively — subagent transcripts live at
// <project>/<session>/subagents/*.jsonl and 92% of files are down there —
// and returns every .jsonl path, sorted. Unlike carbon's scan there is NO
// mtime window: a build is cumulative over whatever is still on disk, and a
// file untouched since the last build still has to be diffed against the
// retained corpus.
//
// More than max files is a hard error and no list at all, the same refusal
// carbon makes and for the same reason: a partial file list is a corpus that
// silently loses sessions, and §6.1's "omitted, never zeroed or guessed"
// applies to a truncated walk exactly as it does to a truncated count. max
// <= 0 means MaxFiles.
func Discover(root string, max int) ([]string, error) {
	if max <= 0 {
		max = MaxFiles
	}
	var files []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), transcriptExt) {
			return nil
		}
		if len(files) >= max {
			return fmt.Errorf("transcript: more than %d %s files under %s — refusing to build a corpus from a walk that would have to stop early", max, transcriptExt, root)
		}
		files = append(files, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Sorted so a build over the same tree twice sees the same order, and so
	// nothing downstream depends on directory iteration order.
	sort.Strings(files)
	return files, nil
}

// DefaultRoot mirrors carbon.DefaultRoot's resolution ($CLAUDE_PROJECTS_DIR,
// else ~/.claude/projects) WITHOUT importing carbon — see the package doc.
// The duplication is the point: the import edge it avoids is the one
// separation_test.go exists to forbid, and eight lines is a cheap price for a
// proof.
func DefaultRoot() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_PROJECTS_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("transcript: cannot locate the home directory holding ~/.claude/projects: %w", err)
	}
	return filepath.Join(home, ".claude", "projects"), nil
}
