// The wrong-program check — D2 of the console release defences (spec
// 2026-10-06-console-release-defences-design.md §3).
//
// On 2026-10-06 the public carlos CLI binary was shipped as the console. Its
// architecture and its version stamp were both right, so nothing objected;
// what was wrong was the program. A Go binary records its main package path
// in its build info, readable from stripped bytes for any architecture
// without running them, so a ship can compare it with the app's previous
// release and a box can compare it with what its route has run.
package release

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// ArtifactProgram extracts the Go main package path from a binary's debug/buildinfo,
// returning "" if the bytes are not a Go binary or buildinfo is unreadable.
func ArtifactProgram(b []byte) string {
	bi, err := buildinfo.Read(bytes.NewReader(b))
	if err != nil {
		return ""
	}
	return bi.Path
}

// BuildStampFlag is the linker flag that stamps a carlos build's version
// (internal/version.Build). Its value is a release build's tag.
const BuildStampFlag = "github.com/carlosframework/platform/internal/version.Build"

// ArtifactBuild is the version.Build stamp a linux-arm64 Go binary's build
// info records: the value of the one "-X <BuildStampFlag>=<v>" in its
// recorded -ldflags. It is "" when the bytes fail CheckELFBounds, have no
// build info, or record the flag absent, more than once or in any other
// form, so a caller that needs a stamp refuses all of those alike.
//
// It reads the RECORDED flag, not the linked value of version.Build: a
// release binary is stripped (-s -w), so there is no symbol table to read
// the variable from, and a build's recorded flags could be edited without
// changing its linked value. Its caller (claims publish-identity) relies on
// the release key's authentication of the artefact: the signed pointer,
// manifest digest and sha256 only the operator can produce. Owed before
// production cohorts: trusted build attestation tied to the artefact digest
// (controller ruling F2, accepted as a trial gap).
func ArtifactBuild(b []byte) string {
	if CheckELFBounds(b) != nil {
		return ""
	}
	bi, err := buildinfo.Read(bytes.NewReader(b))
	if err != nil {
		return ""
	}
	ldflags := ""
	for _, s := range bi.Settings {
		if s.Key == "-ldflags" {
			ldflags = s.Value
		}
	}
	fields := strings.Fields(ldflags)
	stamp, seen := "", 0
	for i, f := range fields {
		if strings.Contains(f, BuildStampFlag) {
			seen++
			if i > 0 && fields[i-1] == "-X" && strings.HasPrefix(f, BuildStampFlag+"=") {
				stamp = strings.TrimPrefix(f, BuildStampFlag+"=")
			}
		}
	}
	if seen != 1 {
		return ""
	}
	return stamp
}

// FileProgram extracts the Go main package path from a file at path,
// returning "" if the file is not a Go binary or buildinfo is unreadable.
func FileProgram(path string) string {
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	return bi.Path
}

// ReleaseProgram is the one program every Go artifact in files reports, ""
// when none is Go.
func ReleaseProgram(files map[string][]byte) (string, error) {
	seen := map[string][]string{}
	for name, b := range files {
		if p := ArtifactProgram(b); p != "" {
			seen[p] = append(seen[p], name)
		}
	}
	if len(seen) > 1 {
		var parts []string
		for p, names := range seen {
			sort.Strings(names)
			parts = append(parts, fmt.Sprintf("%s is %s", strings.Join(names, ", "), p))
		}
		sort.Strings(parts)
		return "", fmt.Errorf("this release's artifacts are different programs: %s", strings.Join(parts, "; "))
	}
	for p := range seen {
		return p, nil
	}
	return "", nil
}

// PreviousProgram is the program of the newest release (among the 20 newest)
// whose manifest declares one, and that release's version. It skips missing
// manifests (os.ErrNotExist) and manifests that don't parse or validate
// (logging each), returning store errors to fail the check closed.
//
// The manifests are read previousProgramReads at a time (console-slow-writes:
// one after another they were most of a ship's console time), and then
// judged in the listing's order, exactly as when each was judged as it was
// read: the first store error in that order fails the check, and the skips
// before it are logged as they were. Only the waiting overlaps.
//
// What is held is bounded, not only the requests: each manifest is
// streamed and read no further than maxProgramManifestBytes and one byte,
// so at most previousProgramReads bodies of that size are in memory at
// once, and once a manifest is judged its worker keeps only the three
// fields the comparison reads (program, built-at and version). A manifest
// over the cap fails the check closed, as a store error does: nothing in
// validateManifest limits a manifest's size, so one too large to read may
// be a valid release declaring a program, and skipping it would let a
// mismatched ship through. No ship door writes one within a hundredth of
// the cap.
func PreviousProgram(ctx context.Context, s Store, acct, app string) (string, string, error) {
	vers, _, err := VersionCandidates(ctx, s, acct, app, 20)
	if err != nil {
		return "", "", err
	}
	reads := make([]programRead, len(vers))
	forEachBounded(len(vers), previousProgramReads, func(i int) {
		reads[i] = readProgramManifest(ctx, s, acct, app, vers[i])
	})
	var best *programRead
	for i, v := range vers {
		r := &reads[i]
		switch {
		case r.storeErr != nil:
			// Store error; fail closed.
			return "", "", r.storeErr
		case r.missing:
			// In-flight release with no manifest yet; skip it.
			continue
		case r.skip != "":
			log.Printf("program check: manifest %s/%s: %s", app, v, r.skip)
			continue
		}
		if r.program == "" {
			continue
		}
		if best == nil || r.builtAt > best.builtAt {
			best = r
		}
	}
	if best == nil {
		return "", "", nil
	}
	return best.program, best.version, nil
}

// previousProgramReads bounds how many manifests PreviousProgram has in
// flight at once: the console's own fan-out width (its readConcurrency),
// which is the AWS SDK's idle connections per host.
const previousProgramReads = 10

// maxProgramManifestBytes is the most of one manifest PreviousProgram
// reads. A ship door's manifest is a few kilobytes: its largest field,
// Notes, is capped at MaxNotesLen, and the console's meta part at
// MaxNotesLen and 8 KiB.
const maxProgramManifestBytes = 1 << 20

// programRead is one manifest PreviousProgram read: a store error, a
// missing manifest, a skip (the log line's tail), or the three fields of a
// valid manifest that the comparison reads.
type programRead struct {
	storeErr                  error
	missing                   bool
	skip                      string
	program, builtAt, version string
}

// readProgramManifest reads and judges one version's manifest for
// PreviousProgram, separating parse errors (skipped) from store errors
// and over-cap manifests (which fail closed). It opens the manifest with
// OpenQualified, the same key and the same not-found answer GetManifest's
// GetQualified gives, and reads no further than maxProgramManifestBytes
// and one byte.
func readProgramManifest(ctx context.Context, s Store, acct, app, v string) programRead {
	rc, _, err := OpenQualified(ctx, s, ManifestKey(acct, app, v))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return programRead{missing: true}
		}
		return programRead{storeErr: err}
	}
	raw, err := io.ReadAll(io.LimitReader(rc, maxProgramManifestBytes+1))
	rc.Close()
	if err != nil {
		return programRead{storeErr: err}
	}
	if len(raw) > maxProgramManifestBytes {
		return programRead{storeErr: fmt.Errorf("manifest %s/%s is over %d bytes, more than the program check reads", app, v, maxProgramManifestBytes)}
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return programRead{skip: fmt.Sprintf("decode error: %v", err)}
	}
	if err := validateManifest(&m); err != nil {
		return programRead{skip: fmt.Sprintf("validation error: %v", err)}
	}
	if m.App != app || m.Version != v {
		return programRead{skip: "declares wrong app/version"}
	}
	return programRead{program: m.Program, builtAt: m.BuiltAt, version: m.Version}
}

// forEachBounded runs fn(i) for every i in [0, n), at most limit at a time,
// and returns when all have. A panic in one is raised again on the caller's
// goroutine once all have returned, as it would have been had the calls run
// in sequence.
func forEachBounded(n, limit int, fn func(i int)) {
	if n <= 0 {
		return
	}
	limit = max(1, min(limit, n))
	var (
		next     atomic.Int64
		wg       sync.WaitGroup
		panicked atomic.Pointer[any]
	)
	for range limit {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if v := recover(); v != nil {
					panicked.CompareAndSwap(nil, &v)
				}
			}()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
	if v := panicked.Load(); v != nil {
		panic(*v)
	}
}

// ProgramMismatchError is returned when a release attempts to ship a different program
// than the app's previous releases without the --program-change override.
//
// The message names `carlos ship` because `carlos deploy` and canary meet
// this refusal too and do not take the flag. Nothing was written, so the
// same version can be shipped again.
type ProgramMismatchError struct{ App, Got, Want, WantVersion string }

func (e *ProgramMismatchError) Error() string {
	return fmt.Sprintf("this artifact is %s; %s's releases are %s (%s). If the app really is changing program, ship again with carlos ship --program-change",
		e.Got, e.App, e.Want, e.WantVersion)
}

// StampProgram records a binary release's Go program on m, and the operator's
// --program-change as m.ProgramChange. A static release, or one with no Go
// artifact, is left unstamped. It errors only when the artifacts are
// different programs.
//
// The flag is recorded whenever it was given, not only when the release
// differs from the newest one: a box decides by its own route's history, and a
// box that missed the release which changed the program (ship A, ship B1 with
// the flag, a box still on A) must find the consent on B2 too.
//
// It is the half of CheckShipProgram that does not read the store, so the
// direct-bucket door can stamp a re-ship of an existing version exactly as
// its first ship was stamped (the version's manifest is compared byte for
// byte by release.Ship) without judging it against the history again.
func StampProgram(m *Manifest, files map[string][]byte, allowChange bool) error {
	if m.Kind != "binary" {
		return nil
	}
	prog, err := ReleaseProgram(files)
	if err != nil || prog == "" {
		return err
	}
	m.Program = prog
	m.ProgramChange = allowChange
	return nil
}

// CheckShipProgram is the one ship-side rule both ship doors call before
// release.Ship for a new version. It stamps m (StampProgram), then refuses a
// release whose program differs from the app's previous release unless
// allowChange: the comparison only decides whether a ship WITHOUT the flag
// refuses.
func CheckShipProgram(ctx context.Context, s Store, acct string, m *Manifest, files map[string][]byte, allowChange bool) error {
	if err := StampProgram(m, files, allowChange); err != nil || m.Program == "" {
		return err
	}
	prog := m.Program
	prev, prevVer, err := PreviousProgram(ctx, s, acct, m.App)
	if err != nil {
		return fmt.Errorf("reading %s's previous releases: %w", m.App, err)
	}
	if prev == "" || prev == prog || allowChange {
		return nil
	}
	return &ProgramMismatchError{App: m.App, Got: prog, Want: prev, WantVersion: prevVer}
}
