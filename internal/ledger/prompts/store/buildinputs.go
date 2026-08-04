package store

import (
	"encoding/json"
	"fmt"
	"path/filepath"
)

// buildInputsSchema versions the record below. It is local state, not a wire
// shape, but it is read by a later invocation of a possibly newer binary, and
// a version is what lets that binary say "rebuild" instead of guessing.
const buildInputsSchema = 1

// InputFile is one control file as the build saw it: where it was read from
// and what it hashed to. Never its CONTENT — the personal budget is the
// contributor's own strings, and this file lives beside a corpus that gets
// uploaded wholesale, so recording the strings here would publish the very
// material they exist to keep out.
//
// An empty Path is a recorded fact and not a gap: it means the build was given
// no such file, which is a different thing from a build whose file has since
// been deleted, and only a recorded value can tell the two apart.
type InputFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// BuildInputs is what the LAST promoted build was scanned against
// (<slug>/build-inputs.json, 0600, outside the corpus directory).
//
// It exists because the publish re-runs leakscan over the bytes going up and
// must run it with the SAME rules the build used. Three of leakscan's classes
// — the personal budget, the CLAUDE.local.md sentinels and the crown-jewel
// terms — are literal sets no pattern rule can stand in for (one of the four
// legs the scanner's independence rests on), and they come from files this
// machine holds rather than from the corpus. Recording their paths and hashes
// lets the publish rebuild exactly that configuration, and turns the ordinary
// workflow hazard — corpus built Monday, a new crown-jewel term merged
// Wednesday, publish Friday — into a refusal that asks for a rebuild instead
// of a publish nobody objected to.
type BuildInputs struct {
	Schema    int       `json:"schema"`
	Personal  InputFile `json:"personal"`
	Terms     InputFile `json:"terms"`
	Sentinels string    `json:"sentinels_sha256"`
	Threshold int       `json:"threshold"`
}

func (s *Store) buildInputsPath() string { return filepath.Join(s.slugDir(), "build-inputs.json") }

// BuildInputs reads the record. A machine whose corpus predates it reports
// through os.IsNotExist — the same shape Contributor and Build use for "this
// has not happened yet" — because the caller's answer differs: a publish
// refuses and asks for a rebuild, and only the caller knows that.
func (s *Store) BuildInputs() (BuildInputs, error) {
	data, err := readFileChecked(s.buildInputsPath(), fileMode)
	if err != nil {
		return BuildInputs{}, err
	}
	var b BuildInputs
	if err := json.Unmarshal(data, &b); err != nil {
		return BuildInputs{}, fmt.Errorf("store: decoding %s: %w", s.buildInputsPath(), err)
	}
	return b, nil
}

// SaveBuildInputs replaces the record. It is written by a build that PROMOTED,
// and only then: a record describing a corpus that was never promoted would
// send the next publish looking for drift against files the live corpus was
// never scanned with.
func (s *Store) SaveBuildInputs(b BuildInputs) error {
	b.Schema = buildInputsSchema
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return fmt.Errorf("store: encoding build-inputs.json: %w", err)
	}
	return writeFileAtomic(s.buildInputsPath(), data, fileMode)
}
