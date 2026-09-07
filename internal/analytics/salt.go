package analytics

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const saltPrefix = "analytics-salt-"

// DaySalt returns the box's visitor salt for date (YYYY-MM-DD), creating
// <dir>/analytics-salt-<date> with 32 random bytes at 0600 when absent and
// deleting any other day's file (spec §3.3: restart-stable within the day,
// gone on rotation, never in the bucket). dir is the box data directory.
func DaySalt(dir, date string) ([]byte, error) {
	path := filepath.Join(dir, saltPrefix+date)
	if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
		return b, nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) { // a sibling process won the race
			return os.ReadFile(path)
		}
		return nil, err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		os.Remove(path)
		return nil, errors.Join(werr, cerr)
	}
	// Rotation: every other day's salt goes, so nothing on disk can join a
	// hash across days.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, saltPrefix) && n != saltPrefix+date {
			os.Remove(filepath.Join(dir, n))
		}
	}
	return b, nil
}
