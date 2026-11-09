package activator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// The page cache's one freshness invariant (edge page cache plan 1, Task
// 6; Paul's "One invariant + gate units"). An exec-backed instance's
// current inputs are its installed build and its two web env layers, read
// from box-local state. A process's launch inputs are the build it runs
// and the env it was handed. The edge serves a cached page only while its
// tag equals the current inputs, and stores one only when the answering
// process's published inputs equal them. Both sides use inputsFingerprint,
// so a fresh spawn with nothing changed publishes exactly CurrentInputs.

// inputsFingerprint is the one encoding of an instance's inputs (R3-2):
// hex sha256 over the build and the env in sorted key order. Every field
// is length-prefixed, so no build or value can be read as the structure
// around it.
func inputsFingerprint(build string, env map[string]string) string {
	h := sha256.New()
	field := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	h.Write([]byte("carlos-inputs-v1\n"))
	field(build)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		field(k)
		field(env[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// launchInputs is a process's inputs at its launch: the build it actually
// executes and fileEnv, the env its spawn read from the instance's files
// (launchEnvLayer's answer), before the platform's own CARLOS_* variables
// are added. Computed once, at the spawn, and carried on the process
// handle, never recomputed. An unknown build is unknown inputs: "".
func launchInputs(build string, fileEnv map[string]string) string {
	if build == "" {
		return ""
	}
	return inputsFingerprint(build, fileEnv)
}

// launchInputsCarrier is a process handle that knows the inputs it was
// started from: childProc and unitProc, set once at their spawn.
type launchInputsCarrier interface {
	launchedFrom() string
}

// procLaunchInputs is p's launch inputs, "" when p does not know them (a
// handle another backend made, or a spawn whose build was not known).
func procLaunchInputs(p Proc) string {
	if c, ok := p.(launchInputsCarrier); ok {
		return c.launchedFrom()
	}
	return ""
}

// inputsPublisher is a backend that publishes a process's launch inputs
// to the edge's cache as it becomes host's current process (noteCurrent).
type inputsPublisher interface {
	publishLaunchInputs(rt registry.Route, p Proc)
}

// publishLaunchInputs records p's launch inputs as rt's current process's.
// A process with none withdraws the host's, so nothing it answers is
// stored. A no-op with no cache.
func (b *ExecBackend) publishLaunchInputs(rt registry.Route, p Proc) {
	if b.Cache == nil {
		return
	}
	b.Cache.NoteProcessInputs(rt.Host, procLaunchInputs(p))
}

// publishLaunchInputs forwards to the exec half for an exec row. A
// unit-backed row publishes nothing: the page cache refuses it (R2-3).
func (b *SplitBackend) publishLaunchInputs(rt registry.Route, p Proc) {
	if rt.Backing == registry.BackingUnit {
		return
	}
	if ip, ok := b.Exec.(inputsPublisher); ok {
		ip.publishLaunchInputs(rt, p)
	}
}

// inputsStampRacy is how recent a file's change may be for its stamp not
// to be kept: a same-size rewrite within one timestamp tick of the read
// would keep the stamp the read took. escrowStampRacy's rule. A var so a
// test can shrink it.
var inputsStampRacy = escrowStampRacy

// currentInputsEntry is one route's cached read of its two env layers,
// valid while both files keep the stamps taken before the read.
type currentInputsEntry struct {
	cfgPath, ownPath   string
	cfgStamp, ownStamp statStamp
	env                map[string]string // mergeEnv of the two layers
	// build and stateless are what fp was computed for.
	build     string
	stateless bool
	fp        string
}

// CurrentInputs is rt's current inputs (R3-4): the fingerprint of
// rt.Version and the instance's two web env layers, read exactly as a
// spawn reads them (instanceEnvParts, then mergeEnv): paths.configEnv,
// the delivered <host>.config.env, under paths.envFile (R3-1). A missing
// file is a valid, empty layer. An unreadable one, or a route with no
// version, is false. A stateless row's spawn hands its process the env
// without CARLOS_DB (statelessLaunchEnv), so this does the same.
//
// It is asked on every page lookup, so the read is cached per route on
// both files' stamps (path, size, mtime, ctime, inode), taken before the
// read, and the files are read again only when one moves. A stamp too
// recent to trust (inputsStampRacy) is not kept.
func (b *ExecBackend) CurrentInputs(rt registry.Route) (string, bool) {
	if rt.Version == "" {
		return "", false
	}
	p := b.pathsFor(rt)
	now := time.Now()
	cfgStamp, err := inputsStamp(p.configEnv, p.layout)
	if err != nil {
		return "", false
	}
	ownStamp, err := inputsStamp(p.envFile, p.layout)
	if err != nil {
		return "", false
	}
	b.inputsMu.Lock()
	e, ok := b.inputsCache[rt.Host]
	if ok && e.cfgPath == p.configEnv && e.ownPath == p.envFile && e.cfgStamp == cfgStamp && e.ownStamp == ownStamp {
		if e.build != rt.Version || e.stateless != rt.Stateless {
			e.build, e.stateless = rt.Version, rt.Stateless
			e.fp = inputsFingerprint(rt.Version, storageVars(rt, e.env))
		}
		fp := e.fp
		b.inputsMu.Unlock()
		return fp, true
	}
	b.inputsMu.Unlock()

	read := b.currentInputsRead
	if read == nil {
		read = b.instanceEnvParts
	}
	cfgEnv, ownEnv, err := read(rt)
	if err != nil {
		return "", false
	}
	env := mergeEnv(cfgEnv, ownEnv)
	fp := inputsFingerprint(rt.Version, storageVars(rt, env))
	cutoff := now.Add(-inputsStampRacy).UnixNano()
	b.inputsMu.Lock()
	defer b.inputsMu.Unlock()
	if stampSettled(cfgStamp, cutoff) && stampSettled(ownStamp, cutoff) {
		if b.inputsCache == nil {
			b.inputsCache = make(map[string]*currentInputsEntry)
		}
		b.inputsCache[rt.Host] = &currentInputsEntry{
			cfgPath: p.configEnv, ownPath: p.envFile,
			cfgStamp: cfgStamp, ownStamp: ownStamp,
			env: env, build: rt.Version, stateless: rt.Stateless, fp: fp,
		}
	} else {
		delete(b.inputsCache, rt.Host)
	}
	return fp, true
}

// RetainInputs drops the cached current-inputs read of every host keep does
// not report: an instance that has left the box (the edge's reload hands
// it the hosts the registry has rows for, Cache.RetainInputs). The cache
// then holds one read per instance on the box, not one per instance ever
// asked about. A read in flight for a departed host may store its entry
// after this; the next reload drops it.
func (b *ExecBackend) RetainInputs(keep func(host string) bool) {
	b.inputsMu.Lock()
	defer b.inputsMu.Unlock()
	for h := range b.inputsCache {
		if !keep(h) {
			delete(b.inputsCache, h)
		}
	}
}

// inputsStamp is path's stamp, absent for a missing file. A nested row's
// files are read without following a link (instanceEnvParts), so the
// stamp is the entry's own; a flat row's read follows one, so its stamp
// is the target's.
func inputsStamp(path string, l Layout) (statStamp, error) {
	stat := os.Stat
	if l == LayoutNested {
		stat = os.Lstat
	}
	fi, err := stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return statStamp{absent: true}, nil
	}
	if err != nil {
		return statStamp{}, err
	}
	return stampOf(fi), nil
}

// stampSettled reports whether st is old enough to keep: absent, or last
// changed before cutoff.
func stampSettled(st statStamp, cutoff int64) bool {
	return st.absent || st.mtime < cutoff && st.ctime < cutoff
}
