package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Summaries and Gists are the two caches design decision 4 describes:
//
//   - A session SUMMARY is a function of ALL of that session's prompts, so
//     it must invalidate when the session grows. Summaries live in one
//     shared file (summaries.json) keyed by the composite "<id>:<turns>" —
//     the turn count is baked into the key, so a grown session's fresh
//     build simply writes a new key and the old one goes stale by disuse.
//   - A reply GIST is a function of one turn whose bytes never change once
//     appended, so the turn ordinal alone is a permanent key. Gists live
//     one file per session (gists/<id>.json) — the id is already the file,
//     so the map inside it needs only "<n>" as the key.
//
// Both survive transcript pruning because they live here, in
// ~/.carlos/prompts, never in ~/.claude/projects; and both re-pass through
// today's redaction rules on every load, same as the retained sessions do —
// this package stores exactly what the caller hands it and redacts nothing
// itself either way.

func (s *Store) summariesPath() string { return filepath.Join(s.slugDir(), "summaries.json") }

// Summaries reads the whole shared cache. A machine that has never
// summarised anything gets an empty, non-nil map and no error — an absent
// cache is a normal state on a fresh build, not a fault.
func (s *Store) Summaries() (map[string]string, error) {
	data, err := readFileChecked(s.summariesPath(), fileMode)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("store: decoding %s: %w", s.summariesPath(), err)
	}
	return m, nil
}

// SaveSummaries overwrites the whole shared cache with m — the caller reads
// Summaries, merges in what a build produced, and writes the result back;
// store keeps no state of its own to merge with.
func (s *Store) SaveSummaries(m map[string]string) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encoding summaries: %w", err)
	}
	return writeFileAtomic(s.summariesPath(), b, fileMode)
}

// gistsPath validates id's shape exactly as sessionPath does — the same
// path-traversal defence, applied to the other file an id names.
func (s *Store) gistsPath(id string) (string, error) {
	if !sessionIDRe.MatchString(id) {
		return "", fmt.Errorf("store: %q is not a session id — want a lowercase UUID or an agent-<hex> basename", id)
	}
	return filepath.Join(s.slugDir(), "gists", id+".json"), nil
}

// Gists reads one session's cached reply gists, keyed by turn ordinal alone
// ("<n>", never "<id>:<n>" — the id is already this file). A session with
// no cached gists yet gets an empty, non-nil map and no error.
func (s *Store) Gists(id string) (map[string]string, error) {
	path, err := s.gistsPath(id)
	if err != nil {
		return nil, err
	}
	data, err := readFileChecked(path, fileMode)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	m := map[string]string{}
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("store: decoding %s: %w", path, err)
	}
	return m, nil
}

// SaveGists overwrites one session's cached gists with g.
func (s *Store) SaveGists(id string, g map[string]string) error {
	path, err := s.gistsPath(id)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(g, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encoding gists for %s: %w", id, err)
	}
	return writeFileAtomic(path, b, fileMode)
}
