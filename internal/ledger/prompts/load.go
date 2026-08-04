package prompts

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// Corpus is a promoted corpus read back off disk: the bytes, their hashes, the
// manifest they are named by, and the index they describe.
//
// It exists because ruling 12 splits the two verbs — the build never publishes
// and the publish never builds — so the publish has no BuildResult in hand and
// must recover everything it appends from the corpus itself. Deriving the
// chain entry lives HERE, beside buildPayload and beside the contract test
// that IS the payload's wire schema, rather than in the CLI: the arithmetic
// that turns a corpus into a published row is one thing, and two copies of it
// is one copy that goes stale the first time a count is added.
type Corpus struct {
	Dir            string
	Manifest       Manifest
	ManifestSHA256 string
	Index          Index
	Names          []string          // logical names, sorted; the manifest is NOT one of them
	Files          map[string][]byte // every file in Dir, including the manifest
	SHAs           map[string]string // name → sha256 of the bytes ON DISK
	Bytes          int               // the whole corpus, manifest included — what staging.bytes() counted
}

// LoadCorpus reads dir as a corpus and refuses anything it cannot fully
// account for. dir must be the RESOLVED build directory (store.Build()), not
// the symlink that points at it.
//
// The manifest is checked against the bytes on disk in BOTH directions — every
// name the manifest lists must be present with exactly that sha, and every
// file present must be listed — because those bytes are what a publish
// uploads and that manifest is what the chain commits to. A corpus whose
// manifest disagrees with its own files (a hand edit, a partial restore, a
// half-finished copy) would otherwise publish an entry naming an object nobody
// ever stored, which is the one error an append-only chain cannot survive.
// leakscan is the other half of that gate and runs first; this is the half
// that catches an edit with no secret in it.
func LoadCorpus(dir string) (*Corpus, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	c := &Corpus{
		Dir:   dir,
		Files: make(map[string][]byte, len(entries)),
		SHAs:  make(map[string]string, len(entries)),
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			// A corpus is a flat set of regular files. Anything else — a
			// subdirectory, a symlink, a device node — is something a build
			// did not put there, and a publish is not the place to decide what
			// it means.
			return nil, fmt.Errorf("prompts: %s is not a regular file, so %s is not a corpus this can publish — rebuild with carlos ledger prompts build", filepath.Join(dir, e.Name()), dir)
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		c.Files[e.Name()] = data
		c.SHAs[e.Name()] = sha256Hex(data)
		c.Bytes += len(data)
	}

	manRaw, ok := c.Files[ManifestFile]
	if !ok {
		return nil, fmt.Errorf("prompts: %s has no %s — rebuild with carlos ledger prompts build", dir, ManifestFile)
	}
	c.ManifestSHA256 = c.SHAs[ManifestFile]
	if err := json.Unmarshal(manRaw, &c.Manifest); err != nil {
		return nil, fmt.Errorf("prompts: decoding %s: %w", filepath.Join(dir, ManifestFile), err)
	}
	idxRaw, ok := c.Files[IndexFile]
	if !ok {
		return nil, fmt.Errorf("prompts: %s has no %s — rebuild with carlos ledger prompts build", dir, IndexFile)
	}
	if err := json.Unmarshal(idxRaw, &c.Index); err != nil {
		return nil, fmt.Errorf("prompts: decoding %s: %w", filepath.Join(dir, IndexFile), err)
	}

	for name, sha := range c.Manifest.Files {
		got, ok := c.SHAs[name]
		if !ok {
			return nil, fmt.Errorf("prompts: the manifest names %s, which is not in %s — the corpus and its manifest disagree, so rebuild rather than publish", name, dir)
		}
		if got != sha {
			return nil, fmt.Errorf("prompts: %s hashes to %s and the manifest names %s — the corpus has been edited since it was built, so rebuild rather than publish a manifest that commits to bytes nobody has", name, got[:12], sha[:12])
		}
		c.Names = append(c.Names, name)
	}
	for name := range c.Files {
		// The manifest cannot name its own hash, so it is never in its own
		// Files map; everything else must be.
		if name == ManifestFile {
			continue
		}
		if _, ok := c.Manifest.Files[name]; !ok {
			return nil, fmt.Errorf("prompts: %s is in %s and not in the manifest — a corpus directory is not a place to keep notes, and an unnamed file is not something a publish should guess about", name, dir)
		}
	}
	sort.Strings(c.Names)
	return c, nil
}

// Payload is the chain entry this corpus publishes, with generatedAt as the
// publish's own clock — the one clock in the whole shape, and the one place it
// is safe (Manifest's doc has the argument).
//
// Every count comes off the manifest's own totals or the index's own rows, so
// the row a reader sees is arithmetic over bytes that are going up rather than
// a second tally kept beside them.
func (c *Corpus) Payload(generatedAt string) Payload {
	return buildPayload(c.Manifest, c.ManifestSHA256, c.Bytes, c.redacted(), generatedAt)
}

// redacted rebuilds the per-category aggregate the build published: the whole
// vocabulary zeroed, plus every published row's own counts, plus one
// session-withheld per tombstone — whose unit is a SESSION, which is why it is
// counted here rather than summed out of a row that publishes no counts at all
// (§6.3's tombstone carries a date, a prompt count and a reason and nothing
// else). Unknown categories in a row are carried through rather than dropped:
// wire shapes are additive forever, and a corpus built by a later version must
// still publish its own numbers.
func (c *Corpus) redacted() map[string]int {
	out := allCategories()
	for _, row := range c.Index.Sessions {
		if row.Withheld != "" {
			out[string(redact.SessionWithheld)]++
			continue
		}
		out = addCounts(out, row.Redacted)
	}
	return out
}
