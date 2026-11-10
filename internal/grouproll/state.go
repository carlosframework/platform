package grouproll

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// State is one group's directory under the operator account's state
// directory (script State, :884-987, with spec V1 and V4): the group
// directory is hex(sha256(group_arn))[:32], journals are <tx>.v2.jsonl, the
// open transaction is named by active-v2.json, and group.lock serializes
// every writing verb. The script's active.json and <tx>.jsonl are never
// read.
type State struct {
	config    Config
	owner     int
	directory string
	held      bool

	// fsync, when set, replaces every file and directory fsync this state
	// and its journals make (tests: the seeded simulation runs thousands
	// of transactions; the fsync-before-write witness traces them). nil is
	// the real fsync.
	fsync func(f *os.File) error
}

// flockGroup takes the group lock; a test seam for the ignored-lock
// mutation.
var flockGroup = lockExclusive

// syncFile fsyncs f, or calls the state's fsync seam.
func (s *State) syncFile(f *os.File) error {
	if s.fsync != nil {
		return s.fsync(f)
	}
	return f.Sync()
}

// syncDir fsyncs a directory, or calls the state's fsync seam with nil.
func (s *State) syncDir(path string) error {
	if s.fsync != nil {
		return s.fsync(nil)
	}
	return syncDirectory(path)
}

// Header is a transaction's begin row: the script's header dict. Kind is
// "" for a roll and replace, remove or probe otherwise; as in the script it
// is recorded as {"header": {"kind": Kind}}. New is the roll's artifact
// SHA-256 and is omitted when empty. The config is the State's.
type Header struct {
	Kind        string
	Transaction string
	IID         string
	New         string
	AttendedBy  string
	// CallerUserID is the provider identity the transaction's calls run
	// as (spec V9), recorded as caller_user_id when set.
	CallerUserID string
}

const (
	activeFile      = "active-v2.json"
	journalSuffix   = ".v2.jsonl"
	lockFile        = "group.lock"
	observationFile = "provider-observation.json"
	divergenceFile  = "provider-divergence.json"
	smallFileCap    = 65536
)

// currentOwner is the uid that must own the state: the process's
// effective uid (V1). Tests replace it.
var currentOwner = os.Geteuid

// ancestorStop, when set, ends the ancestor walk at that directory, which
// is still checked. Production walks to /. Tests set it to their temporary
// directory, whose own ancestors are the test machine's.
var ancestorStop = ""

// ResolveStateDir is the operator account's one state directory (V4):
// $XDG_STATE_HOME/carlos/group, else $HOME/.local/state/carlos/group.
// A relative XDG_STATE_HOME is ignored, as the XDG base directory spec
// says. An empty or relative HOME is refused. There is no override.
func ResolveStateDir(env func(string) string) (string, error) {
	if x := env("XDG_STATE_HOME"); x != "" && filepath.IsAbs(x) {
		return filepath.Join(x, "carlos", "group"), nil
	}
	home := env("HOME")
	if home == "" || !filepath.IsAbs(home) {
		return "", refuse("unsafe_state")
	}
	return filepath.Join(home, ".local", "state", "carlos", "group"), nil
}

// OpenState opens config's group directory under dir, the directory
// ResolveStateDir returned. dir must exist, be owned by the effective uid
// and be 0700 ("state_dir"); no ancestor may be a symlink, group- or
// world-writable, or owned by anyone but root or that uid ("unsafe_state").
// Unless readonly, the group directory is created when missing.
func OpenState(dir string, c Config, readonly bool) (*State, error) {
	owner := currentOwner()
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return nil, refuse("state_dir", "path", dir)
	}
	info, err := lstatOwner(dir)
	if err != nil {
		return nil, refuse("state_dir", "path", dir)
	}
	if info.symlink {
		return nil, refuse("unsafe_state")
	}
	if !info.dir || info.uid != owner || info.perm != 0o700 {
		return nil, refuse("state_dir", "path", dir)
	}
	// Do not follow even an ancestor symlink (script :890-896).
	for part := filepath.Dir(dir); ; part = filepath.Dir(part) {
		if ancestorStop != "" && !strings.HasPrefix(part+"/", filepath.Clean(ancestorStop)+"/") {
			break
		}
		a, err := lstatOwner(part)
		if err != nil {
			return nil, refuse("unsafe_state")
		}
		if a.symlink || !a.dir || (a.uid != 0 && a.uid != owner) || a.perm&0o022 != 0 {
			return nil, refuse("unsafe_state")
		}
		if part == filepath.Dir(part) {
			break
		}
	}
	sum := sha256.Sum256([]byte(c.GroupARN))
	s := &State{config: c, owner: owner, directory: filepath.Join(dir, hex.EncodeToString(sum[:])[:32])}
	if !readonly {
		switch err := os.Mkdir(s.directory, 0o700); {
		case err == nil:
			if err := syncDirectory(dir); err != nil {
				return nil, refuse("record")
			}
		case errors.Is(err, fs.ErrExist):
		default:
			return nil, refuse("record")
		}
	}
	g, err := lstatOwner(s.directory)
	if err != nil {
		return nil, refuse("record")
	}
	if g.symlink || !g.dir || g.uid != owner || g.perm != 0o700 {
		return nil, refuse("unsafe_state")
	}
	return s, nil
}

// Directory is the group directory.
func (s *State) Directory() string { return s.directory }

// ObservationPath is the controller's provider-observation.json.
func (s *State) ObservationPath() string { return filepath.Join(s.directory, observationFile) }

// DivergencePath is provider-divergence.json, which blocks further rolls.
func (s *State) DivergencePath() string { return filepath.Join(s.directory, divergenceFile) }

// Held reports whether this process holds the group lock.
func (s *State) Held() bool { return s.held }

// Lock takes the group lock without waiting; another holder is "busy".
// unlock releases it.
func (s *State) Lock() (unlock func(), err error) {
	f, err := privateFile(filepath.Join(s.directory, lockFile), os.O_RDWR|os.O_CREATE, s.owner)
	if err != nil {
		return nil, err
	}
	if err := flockGroup(f); err != nil {
		f.Close()
		return nil, err
	}
	s.held = true
	done := false
	return func() {
		if !done {
			done = true
			s.held = false
			f.Close()
		}
	}, nil
}

// Read decodes a small state file (at most 65,536 bytes, script State.read).
func (s *State) Read(path string) (any, error) {
	f, err := privateFile(path, os.O_RDONLY, s.owner)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, smallFileCap+1))
	if err != nil || len(raw) > smallFileCap {
		return nil, refuse("record")
	}
	v, err := decodeStrict(raw)
	if err != nil {
		return nil, refuse("record")
	}
	return v, nil
}

// Write replaces a small state file atomically under the lock (script
// State.write): a private temporary file, fsync, rename, directory fsync.
func (s *State) Write(path string, value map[string]any) error {
	if !s.held {
		return refuse("busy")
	}
	raw, err := encodeRow(value)
	if err != nil {
		return refuse("record")
	}
	temp := filepath.Join(s.directory, ".write-"+randomHex())
	defer os.Remove(temp)
	f, err := privateFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, s.owner)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(raw, '\n'))
	serr := s.syncFile(f)
	cerr := f.Close()
	if werr != nil || serr != nil || cerr != nil {
		return refuse("record")
	}
	if err := os.Rename(temp, path); err != nil {
		return refuse("record")
	}
	if err := s.syncDir(s.directory); err != nil {
		return refuse("record")
	}
	return nil
}

func (s *State) activePath() string { return filepath.Join(s.directory, activeFile) }

func (s *State) journalPath(tx string) string {
	return filepath.Join(s.directory, tx+journalSuffix)
}

// ActiveID is the open transaction, or "" when none (script active_id):
// active-v2.json and the unfinished format 2 journals must agree.
func (s *State) ActiveID() (string, error) {
	current := ""
	if _, err := os.Lstat(s.activePath()); err == nil {
		v, err := s.Read(s.activePath())
		if err != nil {
			return "", err
		}
		m, _ := v.(map[string]any)
		tx, ok := m["transaction"].(string)
		if !ok || !TX.MatchString(tx) {
			return "", refuse("record")
		}
		current = tx
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", refuse("record")
	}
	entries, err := os.ReadDir(s.directory)
	if err != nil {
		return "", refuse("record")
	}
	var unfinished []string
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, journalSuffix) {
			continue
		}
		j, err := openJournal(filepath.Join(s.directory, name), s.owner, false, true)
		if err != nil {
			return "", err
		}
		if _, done := j.Last("done", nil); !done {
			unfinished = append(unfinished, strings.TrimSuffix(name, journalSuffix))
		}
		j.Close()
	}
	if current == "" {
		if len(unfinished) != 0 {
			return "", refuse("record")
		}
		return "", nil
	}
	if !(len(unfinished) == 0 || (len(unfinished) == 1 && unfinished[0] == current)) {
		return "", refuse("record")
	}
	if _, err := os.Lstat(s.journalPath(current)); err != nil {
		return "", refuse("record")
	}
	return current, nil
}

// Create opens a new transaction under the lock: its journal with the
// begin row, then active-v2.json naming it (script State.create).
func (s *State) Create(header Header) (*Journal, error) {
	if !s.held {
		return nil, refuse("active")
	}
	active, err := s.ActiveID()
	if err != nil {
		return nil, err
	}
	if active != "" {
		return nil, refuse("active")
	}
	if !TX.MatchString(header.Transaction) {
		return nil, refuse("record")
	}
	j, err := openJournal(s.journalPath(header.Transaction), s.owner, true, false)
	if err != nil {
		return nil, err
	}
	j.fsync = s.fsync
	fields := map[string]any{
		"transaction": header.Transaction, "config": s.config.Map(),
		"iid": header.IID, "attended_by": header.AttendedBy,
	}
	if header.New != "" {
		fields["new"] = header.New
	}
	if header.Kind != "" {
		fields["header"] = map[string]any{"kind": header.Kind}
	}
	if header.CallerUserID != "" {
		fields["caller_user_id"] = header.CallerUserID
	}
	if _, err := j.Add("begin", fields); err != nil {
		j.Close()
		return nil, err
	}
	if err := s.syncDir(s.directory); err != nil {
		j.Close()
		return nil, refuse("record")
	}
	if err := s.Write(s.activePath(), map[string]any{"transaction": header.Transaction}); err != nil {
		j.Close()
		return nil, err
	}
	return j, nil
}

// CreatePlanLog opens a new plan inspection log, plan-<hex>.log, under the
// lock (script Operator.plan). The caller writes its begin row.
func (s *State) CreatePlanLog() (*Journal, error) {
	if !s.held {
		return nil, refuse("busy")
	}
	j, err := openJournal(filepath.Join(s.directory, "plan-"+randomHex()+".log"), s.owner, true, false)
	if err != nil {
		return nil, err
	}
	j.fsync = s.fsync
	return j, nil
}

// Load opens transaction tx's journal. Its begin row's config must equal
// this State's config ("scope").
func (s *State) Load(tx string, readonly bool) (*Journal, error) {
	if !TX.MatchString(tx) {
		return nil, refuse("record")
	}
	j, err := openJournal(s.journalPath(tx), s.owner, false, readonly)
	if err != nil {
		return nil, err
	}
	j.fsync = s.fsync
	if !sameValue(j.rows[0]["config"], s.config.Map()) {
		j.Close()
		return nil, refuse("scope")
	}
	return j, nil
}

// Finish closes the open transaction by removing active-v2.json.
func (s *State) Finish() error {
	if !s.held {
		return refuse("busy")
	}
	if err := os.Remove(s.activePath()); err != nil {
		return refuse("record")
	}
	if err := s.syncDir(s.directory); err != nil {
		return refuse("record")
	}
	return nil
}

// randomHex is uuid.uuid4().hex's role: 32 random hex digits.
func randomHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// fileInfo is what OpenState checks of a path, without following it.
type fileInfo struct {
	dir, symlink bool
	uid          int
	perm         uint32 // permission and set-id/sticky bits, as S_IMODE
}
