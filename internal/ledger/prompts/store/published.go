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
	Entries []PublishedEntry `json:"entries"`
}

// PublishedEntry is one publish: where it went, the manifest's hash (what the
// chain entry carries) and the sha256 this machine last uploaded for each
// logical corpus file, so a re-publish can skip re-uploading a blob it
// already put up (blob addressing means "already uploaded" is exactly "same
// sha").
//
// The TARGET is part of the entry rather than of the file, and that is the
// load-bearing detail: blob storage is per app
// (ledgers/<account>/<app>/<ledger>/blobs/<sha>), so "this sha is already
// uploaded" is a fact about ONE app's namespace. A record keyed by the
// machine alone would let a publish to a second app skip a blob that app has
// never stored, and the entry appended after it would name an object nobody
// can fetch — the one failure an append-only chain cannot survive.
type PublishedEntry struct {
	TS             string            `json:"ts"`
	Account        string            `json:"account"`
	App            string            `json:"app"`
	Ledger         string            `json:"ledger"`
	ManifestSHA256 string            `json:"manifest_sha256"`
	Files          map[string]string `json:"files"` // logical name → sha256
}

// LastFor is the newest entry recorded for one target, or the zero
// PublishedEntry when this machine has published nothing there. A zero value
// is the honest answer: it has no Files, so a publish reading it skips
// nothing and uploads the whole corpus, which is the safe direction (a blob
// PUT is create-only and idempotent, so re-uploading costs bandwidth, while
// wrongly skipping costs an entry naming an object that app has never
// stored).
func (p Published) LastFor(account, app, name string) PublishedEntry {
	for i := len(p.Entries) - 1; i >= 0; i-- {
		e := p.Entries[i]
		if e.Account == account && e.App == app && e.Ledger == name {
			return e
		}
	}
	return PublishedEntry{}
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
//
// A record that cannot be read is REPLACED rather than refused. Its contents
// are already lost to every reader, this file is an optimisation by its own
// definition, and refusing would make one corrupt local file a permanent
// blocker on publishing — while the thing being recorded (a chain entry that
// has already landed) is not something a later run can redo. The caller reads
// the record first and is the one that can say so out loud; this is the write
// side of that same judgment.
func (s *Store) RecordPublish(e PublishedEntry) error {
	p, err := s.Published()
	if err != nil {
		p = Published{}
	}
	p.Entries = append(p.Entries, e)
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encoding published.json: %w", err)
	}
	return writeFileAtomic(s.publishedPath(), b, fileMode)
}
