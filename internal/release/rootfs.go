package release

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The rootfs kind: a release whose artifact is a squashfs root filesystem and
// whose manifest names the processes to run inside it (rootfs apps Plan 1,
// spec §5). The manifest fields below are additive to schema 1 and valid only
// when Kind is KindRootfs.
const (
	KindRootfs         = "rootfs"
	RootfsArtifactKey  = "rootfs-linux-arm64"
	RootfsArtifactFile = "rootfs.squashfs"
)

// The process names. web is required, release and console are optional and
// at most one each, and workers take any other valid name (ValidWorkerName).
const (
	ProcessWeb     = "web"
	ProcessRelease = "release"
	ProcessConsole = "console"
	MaxWorkers     = 4
)

const (
	// DefaultReleaseTimeoutSec applies when the release process sets no
	// timeout_sec. MaxReleaseTimeoutSec is the carlos run maximum
	// (runs.MaxTimeout, pinned by a test in package runs).
	DefaultReleaseTimeoutSec = 600
	MaxReleaseTimeoutSec     = 6 * 60 * 60
	// MaxProcessesBytes bounds the JSON encoding of the processes object.
	MaxProcessesBytes = 32 << 10
	// MaxRootfsBytes bounds the rootfs image of one release.
	MaxRootfsBytes int64 = 2 << 30
	// RootfsHealthTimeout is how long a rootfs web process has to answer its
	// first health check.
	RootfsHealthTimeout = 120 * time.Second
)

// Process is one command a rootfs release runs.
type Process struct {
	Command    []string          `json:"command"`
	Env        map[string]string `json:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"` // release only
}

// ErrRootfsFieldsOnly refuses processes or hibernate on a release that is
// not a rootfs release. jit is ValidateJIT's.
//
// COPY: BJ-C2
var ErrRootfsFieldsOnly = errors.New("processes and hibernate belong to rootfs releases only")

// ErrRootfsCapabilities refuses a capability block on a rootfs release. The
// ship door answers it before the image is read.
var ErrRootfsCapabilities = errors.New("a rootfs release cannot declare capabilities")

var (
	errProcessesNull      = errors.New("processes: null. a rootfs release needs its processes, starting with web")
	errProcessesMalformed = errors.New("malformed processes block. want the processes object: web, any workers, release and console")

	workerNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}$`)
	envNameRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ValidWorkerName reports whether name can name a worker process: lower-case
// letters, digits and hyphens, up to 16 characters, starting with a letter,
// and not one of the names the platform keeps for itself.
func ValidWorkerName(name string) bool {
	if !workerNameRe.MatchString(name) {
		return false
	}
	switch name {
	case ProcessWeb, ProcessRelease, ProcessConsole, "seed":
		return false
	}
	return true
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ValidateProcesses returns the first refusal for a processes object, or nil.
// The order is fixed so one bad object always gets the same sentence: web,
// the names, the worker count, each process in name order, then the size.
func ValidateProcesses(procs map[string]Process) error {
	if _, ok := procs[ProcessWeb]; !ok {
		return errors.New("the processes declare no web process. a rootfs release needs exactly one, named web")
	}
	names := sortedKeys(procs)
	workers := 0
	for _, name := range names {
		switch {
		case name == ProcessWeb, name == ProcessRelease, name == ProcessConsole:
		case name == "seed":
			return fmt.Errorf("%q is reserved, so no process can use that name", name)
		case ValidWorkerName(name):
			workers++
		default:
			return fmt.Errorf("%q is not a process name. use web, release, console, or a worker name: lower-case letters, digits and hyphens, up to 16 characters, starting with a letter", name)
		}
	}
	if workers > MaxWorkers {
		return fmt.Errorf("a rootfs release can declare at most 4 worker processes, and this one declares %d", workers)
	}
	for _, name := range names {
		if err := validateProcess(name, procs[name]); err != nil {
			return err
		}
	}
	enc, err := json.Marshal(procs)
	if err != nil {
		return err
	}
	if len(enc) > MaxProcessesBytes {
		return fmt.Errorf("the processes are %d bytes, over the limit of %d", len(enc), MaxProcessesBytes)
	}
	return nil
}

func validateProcess(name string, p Process) error {
	if len(p.Command) == 0 || p.Command[0] == "" {
		return fmt.Errorf("the %s process needs a command: a list of words whose first word is not empty", name)
	}
	hasNUL := slices.ContainsFunc(p.Command, func(w string) bool { return strings.Contains(w, "\x00") }) ||
		strings.Contains(p.WorkingDir, "\x00")
	for k, v := range p.Env {
		hasNUL = hasNUL || strings.Contains(k, "\x00") || strings.Contains(v, "\x00")
	}
	if hasNUL {
		return fmt.Errorf("the %s process contains a NUL byte, which no command or variable can hold", name)
	}
	for _, k := range sortedKeys(p.Env) {
		if !envNameRe.MatchString(k) {
			return fmt.Errorf("the %s process sets %q in env, which is not a variable name", name, k)
		}
		if strings.HasPrefix(k, "CARLOS_") {
			return fmt.Errorf("the %s process sets %s in env. names that start with CARLOS_ belong to the platform", name, k)
		}
	}
	if wd := p.WorkingDir; wd != "" && (!path.IsAbs(wd) || path.Clean(wd) != wd) {
		return fmt.Errorf("the %s process's working_dir must be an absolute path, and %q is not", name, wd)
	}
	if p.TimeoutSec != 0 {
		if name != ProcessRelease {
			return errors.New("only the release process takes timeout_sec")
		}
		if p.TimeoutSec < 1 || p.TimeoutSec > MaxReleaseTimeoutSec {
			return fmt.Errorf("the release process's timeout_sec must be between 1 and %d seconds", MaxReleaseTimeoutSec)
		}
	}
	return nil
}

// DecodeProcesses reads the processes object strictly: an unknown field, a
// wrong type or trailing data is malformed. Empty input and null both mean
// the object is missing, so the door and the CLI refuse a missing processes
// block with one sentence (preflight 1.13).
func DecodeProcesses(raw []byte) (map[string]Process, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errProcessesNull
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var procs map[string]Process
	if err := dec.Decode(&procs); err != nil {
		return nil, errProcessesMalformed
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errProcessesMalformed
	}
	if procs == nil {
		return nil, errProcessesNull
	}
	return procs, nil
}

// ProcessesEqual compares two processes objects by their canonical JSON
// (encoding/json sorts map keys), as shipCapabilitiesMatch compares
// capability blocks.
func ProcessesEqual(a, b map[string]Process) bool {
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(ja, jb)
}

// validateRootfsShape is validateManifest's rule for the rootfs fields, run
// right after the kind check. Another kind carries none of them. A rootfs
// release carries exactly its image and its processes: no capability block
// (Plan 5 widens that to egress) and no program stamp, which only a binary
// has.
func validateRootfsShape(m *Manifest) error {
	if m.Kind != KindRootfs {
		if m.Processes != nil || m.Hibernate {
			return ErrRootfsFieldsOnly
		}
		return nil
	}
	art, ok := m.Artifacts[RootfsArtifactKey]
	if len(m.Artifacts) != 1 || !ok || art.File != RootfsArtifactFile {
		return errors.New("a rootfs release carries one artifact, rootfs-linux-arm64, and nothing else")
	}
	if m.Capabilities != nil {
		return ErrRootfsCapabilities
	}
	if m.Program != "" || m.ProgramChange {
		return errors.New("a rootfs release has no program stamp")
	}
	return ValidateProcesses(m.Processes)
}
