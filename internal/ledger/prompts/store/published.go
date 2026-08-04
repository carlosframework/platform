package store

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Published is the record of what this machine last put up — an
// OPTIMISATION, never a source of truth. A blob PUT is create-only and
// idempotent (Plan 1's write door), so a publish that ran but whose record
// this file lost to a crash costs the next publish some re-uploaded
// bandwidth and nothing else: no blob is corrupted, no chain entry is
// duplicated by re-appending the same bytes, because the console door's own
// idempotency is what actually protects correctness here, not this file.
type Published struct {
	Account string           `json:"account"`
	App     string           `json:"app"`
	Ledger  string           `json:"ledger"`
	Entries []PublishedEntry `json:"entries"`
}

// PublishedEntry is one publish: the manifest's hash (what the chain entry
// carries) and the sha256 this machine last uploaded for each logical
// corpus file, so a re-publish can skip re-uploading a blob it already put
// up (blob addressing means "already uploaded" is exactly "same sha").
type PublishedEntry struct {
	TS             string            `json:"ts"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Files          map[string]string `json:"files"` // logical name → sha256
}

func (s *Store) publishedPath() string { return filepath.Join(s.slugDir(), "published.json") }

// Published reads the record. A machine that has never published gets a
// zero-value Published and no error — there being nothing to skip-upload
// yet is a normal state, not a fault.
func (s *Store) Published() (Published, error) {
	data, err := readFileChecked(s.publishedPath(), fileMode)
	if err != nil {
		if os.IsNotExist(err) {
			return Published{}, nil
		}
		return Published{}, err
	}
	var p Published
	if err := json.Unmarshal(data, &p); err != nil {
		return Published{}, fmt.Errorf("store: decoding %s: %w", s.publishedPath(), err)
	}
	return p, nil
}

// RecordPublish appends e to the record. It is read-append-write, not a
// diff: losing a race against a concurrent publish from the same machine is
// not a case this package guards against, because publishing is a
// one-contributor, one-machine, operator-run action (§3.3) — never a
// background process two invocations could overlap on.
func (s *Store) RecordPublish(e PublishedEntry) error {
	p, err := s.Published()
	if err != nil {
		return err
	}
	p.Entries = append(p.Entries, e)
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encoding published.json: %w", err)
	}
	return writeFileAtomic(s.publishedPath(), b, fileMode)
}
