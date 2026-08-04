// Package store owns this machine's registry state. Layout, under
// $CARLOS_PROMPTS_DIR else ~/.carlos/prompts (0700, files 0600):
//
//	state.json                     {schema, contributor, slug, created_at}
//	<slug>/sessions/<id>.jsonl     the RETAINED REDACTED session, one turn per line
//	<slug>/summaries.json          {"<id>:<turns>": "…"} session lines
//	<slug>/gists/<id>.json         {"<n>": "…"} reply gists
//	<slug>/published.json          {account, app, ledger, entries:[{ts, manifest_sha256, files:{name:sha}}]}
//	<slug>/staging/                the in-progress build; moved into place only after leakscan passes
//
// NOTHING here is unredacted. Raw transcripts are read and discarded inside one
// build; what is retained has already been through the chain — which is what
// lets a rebuild re-pass the WHOLE corpus through today's rules (§5.2) after
// the raw material has been pruned, and what makes this directory safe to back
// up. A session pruned from ~/.claude/projects therefore stays in the corpus
// instead of silently disappearing from the next manifest.
package store

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/ledger/carbon"
	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
)

const (
	// dirMode and fileMode are the whole of the Global Constraint: "Local
	// state holds redacted material only" — 0700 dir, 0600 files, and never
	// anything looser, whether this package just wrote it or is about to
	// trust something already on disk.
	dirMode  = 0o700
	fileMode = 0o600

	stateSchema = 1
)

// Store is a handle on one contributor's registry state under Root. It
// carries no open file descriptors and no cache — every method is a fresh
// read or an atomic write, so a Store is cheap to construct and safe to keep
// around for a whole CLI invocation.
type Store struct {
	Root string
	Slug string
}

// stateFile is state.json's shape.
type stateFile struct {
	Schema      int    `json:"schema"`
	Contributor string `json:"contributor"`
	Slug        string `json:"slug"`
	CreatedAt   string `json:"created_at"`
}

// sessionIDRe is the same shape control.sessionIDRe pins: a Claude Code
// transcript's basename is either a lowercase UUID, or — 92%+ of files on a
// real machine — an agent-<hex> subagent transcript. Duplicated rather than
// imported: store has no reason to depend on control, and a session id's
// shape is cheap enough to state twice that the independence costs nothing.
//
// This is also this package's WHOLE path-traversal defence: every id this
// package path-joins is checked against this pattern FIRST, and a `/`, a
// `..`, or an uppercase letter simply does not match it — the check happens
// before any path is built, so a crafted id never reaches a filesystem call.
// sessionIDRe's hex runs are bounded, not just floored ({6,64}, not {6,}):
// this pattern is also this package's whole path-traversal defence, and an
// unbounded quantifier lets a crafted id be arbitrarily long for no
// legitimate reason — 64 comfortably covers every real agent-<hex> basename
// (observed: 17 hex characters) with headroom to spare.
var sessionIDRe = regexp.MustCompile(`^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|agent-[0-9a-f]{6,64})$`)

// slugSep is every run of characters Slugify does not keep.
var slugSep = regexp.MustCompile(`[^a-z0-9]+`)

const maxSlugLen = 64

// Slugify kebab-cases a contributor name into the directory-safe slug their
// registry state lives under. It returns "" when nothing alphanumeric
// survives — any name with no Latin letters or digits at all ("李雷"), or
// one that is pure punctuation — rather than inventing a fallback slug
// itself. A single fixed literal fallback here would merge EVERY such
// contributor, on every machine that ever ran this tool, into one shared,
// indistinguishable published identity: Index.Slug/Manifest.Slug/
// Payload.Slug are unioned across the whole chain by the viewer, so two
// unrelated contributors both landing on the same literal slug is not a
// cosmetic collision, it is one contributor's corpus silently absorbing
// another's. Open is where an empty result gets a fallback, because only
// Open can reach for something anonymous but per-MACHINE
// (carbon.SourceLabel()) — Slugify itself stays a pure function of its
// argument.
func Slugify(contributor string) string {
	kebab := slugSep.ReplaceAllString(strings.ToLower(contributor), "-")
	kebab = strings.Trim(kebab, "-")
	if len(kebab) > maxSlugLen {
		kebab = strings.Trim(kebab[:maxSlugLen], "-")
	}
	return kebab
}

// DefaultDir mirrors carbon.SourceFile's resolution for this package's own
// root: $CARLOS_PROMPTS_DIR if set, else ~/.carlos/prompts — the rule the
// package doc above promises. Open itself deliberately does NOT resolve
// this (it takes a fully-resolved dir so its own tests never depend on
// $HOME or the environment); a caller — the CLI — calls DefaultDir first.
func DefaultDir() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("CARLOS_PROMPTS_DIR")); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("store: cannot locate the home directory holding ~/.carlos/prompts: %w", err)
	}
	return filepath.Join(home, ".carlos", "prompts"), nil
}

// readState reads and parses state.json at path. A missing file reports
// (stateFile{}, false, nil) — not an error — so both Open and the
// package-level Contributor helper can tell "never initialised" apart from
// every other failure with one shared implementation.
func readState(path string) (stateFile, bool, error) {
	data, err := readFileChecked(path, fileMode)
	if err != nil {
		if os.IsNotExist(err) {
			return stateFile{}, false, nil
		}
		return stateFile{}, false, err
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return stateFile{}, false, fmt.Errorf("store: decoding %s: %w", path, err)
	}
	return sf, true, nil
}

// Contributor reads back the contributor name state.json already remembers
// for dir, without opening or creating anything — the read side of the
// plan's "-contributor is required on a first build and remembered after."
// A dir with no state.json yet reports through os.IsNotExist, the same
// shape Build uses for "nothing promoted yet": both are normal states on a
// fresh or not-yet-built machine, not faults.
func Contributor(dir string) (string, error) {
	statePath := filepath.Join(dir, "state.json")
	sf, exists, err := readState(statePath)
	if err != nil {
		return "", err
	}
	if !exists {
		// A real *os.PathError, not a fmt.Errorf-wrapped one: os.IsNotExist
		// only unwraps a handful of concrete types (it predates errors.Is),
		// so a %w-wrapped os.ErrNotExist would silently fail every
		// os.IsNotExist check a caller makes — this is the same shape
		// os.Stat itself returns for a missing file.
		return "", &os.PathError{Op: "open", Path: statePath, Err: os.ErrNotExist}
	}
	return sf.Contributor, nil
}

// Peek reads back state.json's contributor AND slug together, without
// opening or creating anything — Contributor's sibling, for a caller that
// needs the SLUG state.json already recorded rather than re-deriving it
// through Slugify(contributor). Open re-derives on purpose (a build wants to
// CATCH a drifted -contributor), but that re-derivation has a side effect a
// read-only caller must never trigger: when Slugify returns "" its fallback
// is carbon.SourceLabel(), which GENERATES a fresh salt file on a machine
// that has never run carbon accrue. `carlos ledger check` only ever reads,
// so it calls Peek, never Open. A dir with no state.json yet reports through
// os.IsNotExist, the same shape Contributor and Build use for "this has not
// happened yet".
func Peek(dir string) (contributor, slug string, err error) {
	statePath := filepath.Join(dir, "state.json")
	sf, exists, err := readState(statePath)
	if err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", &os.PathError{Op: "open", Path: statePath, Err: os.ErrNotExist}
	}
	return sf.Contributor, sf.Slug, nil
}

// Open resolves Root=dir and Slug=Slugify(contributor) (falling back, only
// when Slugify returns "", to this machine's carbon.SourceLabel() — see
// Slugify's doc for why that fallback does NOT live in Slugify itself),
// creating state.json and the slug directory on first use. dir must already
// be the fully resolved root (DefaultDir, or $CARLOS_PROMPTS_DIR / the
// caller's own choice) — Open itself never reads the environment.
//
// A second Open against the same dir is idempotent ONLY when contributor
// resolves to the slug state.json already recorded: an existing state.json
// is parsed and its Slug compared against what THIS call resolves to.
// A mismatch is a hard error naming both, refused before anything is
// touched — a typo'd -contributor ("Ada Lovelace" vs "Ada L") would
// otherwise silently open a second, empty slug directory next to the real
// one, and every following build would look like it has zero sessions and
// go on to publish a manifest that appears to withdraw the whole corpus.
func Open(dir, contributor string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("store: no root directory given")
	}
	if err := ensureDir(dir, dirMode); err != nil {
		return nil, err
	}

	statePath := filepath.Join(dir, "state.json")
	existing, exists, err := readState(statePath)
	if err != nil {
		return nil, err
	}

	slug := Slugify(contributor)
	if slug == "" {
		label, lerr := carbon.SourceLabel()
		if lerr != nil {
			return nil, fmt.Errorf("store: %q has no usable slug (no Latin letters or digits) and this machine has no source label to fall back to: %w", contributor, lerr)
		}
		slug = label
	}

	if exists {
		if existing.Slug != slug {
			return nil, fmt.Errorf("store: %s already records slug %q for contributor %q, but %q resolves to slug %q — refusing: continuing would silently start a second, empty corpus next to the retained one. Pass the same -contributor as before (or the recorded one, %q), or move the existing state aside deliberately if the contributor genuinely changed",
				statePath, existing.Slug, existing.Contributor, contributor, slug, existing.Contributor)
		}
		st := &Store{Root: dir, Slug: slug}
		if err := ensureDir(st.slugDir(), dirMode); err != nil {
			return nil, err
		}
		return st, nil
	}

	st := &Store{Root: dir, Slug: slug}
	if err := ensureDir(st.slugDir(), dirMode); err != nil {
		return nil, err
	}
	sf := stateFile{
		Schema:      stateSchema,
		Contributor: contributor,
		Slug:        slug,
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	b, err := json.MarshalIndent(sf, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("store: encoding state.json: %w", err)
	}
	if err := writeFileAtomic(statePath, b, fileMode); err != nil {
		return nil, err
	}
	return st, nil
}

// Exists reports whether this machine has any registry state at all — "is
// this a registry machine?" (check's silence gate, design decision 10). It
// is a pure filesystem stat: no creation, no mutation, so `carlos ledger
// check` can ask the question on a machine that has never opted in without
// the asking itself creating an opt-in, the same posture
// carbon.PeekSourceLabel takes for exactly the same reason.
func (s *Store) Exists() bool {
	_, err := os.Stat(filepath.Join(s.Root, "state.json"))
	return err == nil
}

func (s *Store) slugDir() string { return filepath.Join(s.Root, s.Slug) }

func (s *Store) sessionsDir() string { return filepath.Join(s.slugDir(), "sessions") }

// sessionPath validates id's SHAPE (never its existence) and returns the
// path it maps to. Every exported function that takes a session id calls
// this — or gistsPath, its twin in cache.go — before touching the
// filesystem, which is what makes a crafted id (a `..`, a `/`, an uppercase
// UUID) fail closed before any path is even built.
func (s *Store) sessionPath(id string) (string, error) {
	if !sessionIDRe.MatchString(id) {
		return "", fmt.Errorf("store: %q is not a session id — want a lowercase UUID or an agent-<hex> basename", id)
	}
	return filepath.Join(s.sessionsDir(), id+".jsonl"), nil
}

// SaveSession retains turns (already redacted by the caller — this package
// never redacts) as the session's cumulative, one-turn-per-line record.
// Overwrites whatever was there: the caller is expected to pass the WHOLE
// re-passed session (design decision 3), not a diff.
func (s *Store) SaveSession(id string, turns []transcript.Turn) error {
	path, err := s.sessionPath(id)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, t := range turns {
		b, err := json.Marshal(t)
		if err != nil {
			return fmt.Errorf("store: encoding turn %d of session %s: %w", t.N, id, err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	return writeFileAtomic(path, buf.Bytes(), fileMode)
}

// LoadSession reads back a session SaveSession retained. A session never
// saved is reported through the same os.IsNotExist a caller already checks
// for a missing file — store invents no sentinel error of its own for it.
func (s *Store) LoadSession(id string) ([]transcript.Turn, error) {
	path, err := s.sessionPath(id)
	if err != nil {
		return nil, err
	}
	data, err := readFileChecked(path, fileMode)
	if err != nil {
		return nil, err
	}
	var turns []transcript.Turn
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), transcript.MaxLineBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var t transcript.Turn
		if err := json.Unmarshal(line, &t); err != nil {
			return nil, fmt.Errorf("store: decoding retained session %s: %w", id, err)
		}
		turns = append(turns, t)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("store: reading retained session %s: %w", id, err)
	}
	return turns, nil
}

// SessionIDs lists every session this machine has retained, sorted — the
// set a rebuild diffs transcript.Discover's output against to find what's
// new (design decision 3).
func (s *Store) SessionIDs() ([]string, error) {
	entries, err := os.ReadDir(s.sessionsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("store: listing sessions: %w", err)
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(name, ".jsonl")
		if !sessionIDRe.MatchString(id) {
			continue // defensive: nothing this package wrote looks like this
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func (s *Store) stagingDir() string { return filepath.Join(s.slugDir(), "staging") }

// buildLink is the live, promoted corpus Promote atomically swaps staging
// into — not part of the layout comment above, because Task 5 only provides
// the mechanism and a later task's build gives it content. It is a symlink
// to a content directory rather than being one itself, mirroring
// internal/release/versions.go's PointLive: a rename that only has to move
// one directory entry (the link) is the one rename that can never be
// observed half-done, whereas renaming a directory itself over a non-empty
// one of the same name is not something rename(2) can do atomically at all.
// The symlink's TARGET is written relative (just the content dir's
// basename, resolved against buildLink's own directory) rather than an
// absolute path, so a copied or restored ~/.carlos/prompts still resolves
// correctly at a different absolute location.
func (s *Store) buildLink() string { return filepath.Join(s.slugDir(), "build") }

// Build returns the resolved, real path of the currently-promoted corpus —
// buildLink's symlink target, followed via filepath.EvalSymlinks rather
// than handed back as the symlink path itself. That distinction matters to
// a caller: leakscan.ScanDir (and anything else that walks the corpus with
// filepath.WalkDir) does not follow a symlinked ROOT — given the link path
// directly it reads the link as a single file rather than walking into what
// it points at. A machine that has never promoted a build reports through
// os.IsNotExist — "nothing to publish yet," the same shape Contributor uses
// for "never opted in."
func (s *Store) Build() (string, error) {
	resolved, err := filepath.EvalSymlinks(s.buildLink())
	if err != nil {
		return "", err
	}
	return resolved, nil
}

// Staging returns a fresh, empty staging directory — the in-progress build
// area a corpus build writes into before leakscan re-scans it. Any leftover
// content from an aborted previous build is discarded: a half-written prior
// attempt is not something a new build should silently merge with.
func (s *Store) Staging() (string, error) {
	dir := s.stagingDir()
	if err := os.RemoveAll(dir); err != nil {
		return "", fmt.Errorf("store: clearing staging: %w", err)
	}
	if err := ensureDir(dir, dirMode); err != nil {
		return "", err
	}
	return dir, nil
}

// Promote atomically replaces the live build with what Staging returned,
// once the caller (leakscan, in the real pipeline) has cleared it. It fails
// — leaving the existing live build completely untouched — when nothing is
// staged: Staging must be called first for every promotion, so a Promote
// called twice in a row without an intervening Staging is refused rather
// than promoting stale or absent content.
//
// The swap itself is: rename staging to a freshly-reserved directory name
// (a same-directory rename of a directory to a name that does not yet
// exist, which is atomic and cannot partially apply), then flip buildLink's
// symlink target to it via the same temp-symlink-then-rename PointLive
// uses. Only after the pointer has moved is the OLD content directory
// removed — so a crash at any point before the final rename leaves the old
// live build exactly as it was.
func (s *Store) Promote() error {
	staging := s.stagingDir()
	if fi, err := os.Stat(staging); err != nil || !fi.IsDir() {
		return fmt.Errorf("store: nothing staged to promote — call Staging first")
	}

	link := s.buildLink()
	// Lstat, not Stat: a REAL directory sitting at the build path (a
	// partially restored backup that didn't restore the symlink, or
	// something that landed there by hand) must be caught here, before
	// staging is touched at all. Left undetected, the rename below would
	// fail every time Promote is ever called again on this machine — a
	// symlink cannot be renamed over an existing non-empty directory — and
	// nothing about that failure would tell an operator what to fix.
	if fi, err := os.Lstat(link); err == nil && fi.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("store: %s exists and is a real directory, not the live-build symlink this package manages (a partially restored backup is the likely cause) — move it aside by hand before promoting again", link)
	}

	slugDir := s.slugDir()
	tmpDir, err := os.MkdirTemp(slugDir, ".build-*")
	if err != nil {
		return fmt.Errorf("store: reserving a build slot: %w", err)
	}
	if err := os.Remove(tmpDir); err != nil {
		// Only the NAME was needed; staging moves into it next. Removing
		// the reserved (empty) directory can't fail in practice, but leave
		// nothing dangling if it somehow does.
		return fmt.Errorf("store: preparing a build slot: %w", err)
	}
	if err := os.Rename(staging, tmpDir); err != nil {
		return fmt.Errorf("store: promoting staged build: %w", err)
	}
	rel := filepath.Base(tmpDir)

	oldRel, _ := os.Readlink(link) // "" if this machine has never promoted before
	tmpLink := link + ".tmp"
	_ = os.Remove(tmpLink) // a leftover temp link from a crashed swap
	if err := os.Symlink(rel, tmpLink); err != nil {
		return fmt.Errorf("store: staging the live-build pointer: %w", err)
	}
	if err := os.Rename(tmpLink, link); err != nil {
		_ = os.Remove(tmpLink)
		return fmt.Errorf("store: swapping the live-build pointer: %w", err)
	}
	if oldRel != "" && oldRel != rel {
		_ = os.RemoveAll(filepath.Join(slugDir, oldRel)) // best-effort; the pointer has already moved
	}
	return nil
}

// ensureDir creates path at mode if it doesn't exist, or verifies an
// existing one is exactly mode — refusing a directory that is more
// permissive than that rather than silently trusting it, the same posture
// carbon.validateSaltFile takes for the salt file it reads.
func ensureDir(path string, mode os.FileMode) error {
	fi, err := os.Stat(path)
	switch {
	case err == nil:
		if !fi.IsDir() {
			return fmt.Errorf("store: %s exists and is not a directory", path)
		}
		if perm := fi.Mode().Perm(); perm != mode {
			return fmt.Errorf("store: %s is mode %04o, want %04o — this directory holds redacted material and must not be group- or world-accessible; run: chmod %04o %s", path, perm, mode, mode, path)
		}
		return nil
	case os.IsNotExist(err):
		if err := os.MkdirAll(path, mode); err != nil {
			return fmt.Errorf("store: creating %s: %w", path, err)
		}
		// MkdirAll's mode is masked by the caller's umask (the same gotcha
		// internal/release/versions.go's StageArtifact documents and
		// forces); force it explicitly rather than trust the umask agrees.
		if err := os.Chmod(path, mode); err != nil {
			return fmt.Errorf("store: chmod %s: %w", path, err)
		}
		return nil
	default:
		return fmt.Errorf("store: stat %s: %w", path, err)
	}
}

// readFileChecked reads path back only after confirming its mode is exactly
// want — refusing to trust redacted local state that arrived (by backup
// restore, by a copy between machines, by an earlier tool) more permissive
// than this package ever writes it. A missing file's error is passed
// through unwrapped so a caller's os.IsNotExist keeps working.
func readFileChecked(path string, want os.FileMode) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if perm := fi.Mode().Perm(); perm != want {
		return nil, fmt.Errorf("store: %s is mode %04o, want %04o — refusing to trust redacted local state that is group- or world-accessible; run: chmod %04o %s", path, perm, want, want, path)
	}
	return os.ReadFile(path)
}

// writeFileAtomic writes data to path via a temp file in the same
// directory, chmod'd to mode BEFORE anything is written to it (never
// after — carbon.newSalt's rule, for the same reason: this file's only job
// is to never be group- or world-readable, not even for the instant between
// create and chmod), then renamed into place so a reader never observes a
// half-written file and a crash mid-write leaves the previous content, if
// any, exactly as it was.
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := ensureDir(dir, dirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("store: creating a temp file in %s: %w", dir, err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return fmt.Errorf("store: chmod %s: %w", tmp.Name(), err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("store: writing %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("store: closing %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("store: renaming into %s: %w", path, err)
	}
	return nil
}
