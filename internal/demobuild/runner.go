package demobuild

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/instancefs"
)

const (
	MemoryMax        int64 = 1073741824
	WorkMax          int64 = 536870912
	TasksMax         int64 = 128
	BuildStopSeconds       = 5
)

var ErrBuild = errors.New("DEMO-BUILD")

func SliceProperties(slots int) map[string]int64 {
	return SlicePropertiesFor(slots, execsandbox.FamilySystemd)
}

func SlicePropertiesFor(slots int, family execsandbox.Family) map[string]int64 {
	if slots < 1 || slots > 4 {
		return nil
	}
	memory, tasks := MemoryMax, TasksMax
	switch family {
	case execsandbox.FamilySystemd:
	case execsandbox.FamilyGVisor:
		memory += execsandbox.GVisorOverhead
		tasks = execsandbox.PhysicalTasks(tasks)
	default:
		return nil
	}
	return map[string]int64{"MemoryMax": int64(slots) * memory, "MemorySwapMax": 0, "TasksMax": int64(slots) * tasks, "CPUQuota": int64(slots) * 50}
}

func BuildEnvironment() []string {
	return []string{"GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOENV=off", "CGO_ENABLED=0", "GOOS=linux", "GOARCH=arm64", "GOFLAGS=", "GOROOT=/opt/carlos/demo-toolchain", "GOMODCACHE=/opt/carlos/demo-toolchain/mod", "GOCACHE=/work/cache", "GOTMPDIR=/work/tmp", "TMPDIR=/work/tmp", "GOPATH=/work/home", "HOME=/work/home", "PATH=/opt/carlos/demo-toolchain/bin", "GOTELEMETRY=off"}
}

// ValidateOutput reads through the binary limit before parsing. Program headers
// must describe an executable AArch64 image without an interpreter.
func ValidateOutput(r io.Reader) (BuildOutput, error) {
	b, err := io.ReadAll(io.LimitReader(r, BinaryMaxBytes+1))
	if err != nil || len(b) > BinaryMaxBytes {
		return BuildOutput{}, ErrBuild
	}
	return validateBinary(b)
}

// readOutput is ValidateOutput for the build's own output file in root. It
// sizes one buffer from the open file instead of growing one as it reads,
// so a transfer holds the output once, and it validates and digests exactly
// the bytes the response will carry. The build has stopped; a file that
// still grows past its size is refused.
func readOutput(f *os.File) (BuildOutput, error) {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > BinaryMaxBytes {
		return BuildOutput{}, ErrBuild
	}
	b := make([]byte, st.Size())
	if _, err = io.ReadFull(f, b); err != nil {
		return BuildOutput{}, ErrBuild
	}
	if n, _ := f.Read(make([]byte, 1)); n != 0 {
		return BuildOutput{}, ErrBuild
	}
	return validateBinary(b)
}

// validateBinary parses the build's own bytes. debug/elf can panic on a
// crafted header; that output is refused like any other bad one, so an
// anonymous build cannot put a stack trace in root's log.
func validateBinary(b []byte) (out BuildOutput, err error) {
	defer func() {
		if recover() != nil {
			out, err = BuildOutput{}, ErrBuild
		}
	}()
	f, err := elf.NewFile(bytes.NewReader(b))
	if err != nil {
		return BuildOutput{}, ErrBuild
	}
	defer f.Close()
	if f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != elf.EM_AARCH64 || f.Type != elf.ET_EXEC || f.Version != elf.EV_CURRENT || (f.OSABI != elf.ELFOSABI_NONE && f.OSABI != elf.ELFOSABI_LINUX) {
		return BuildOutput{}, ErrBuild
	}
	entry := false
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP || p.Off > uint64(len(b)) || p.Filesz > uint64(len(b))-p.Off || p.Memsz < p.Filesz {
			return BuildOutput{}, ErrBuild
		}
		if p.Type == elf.PT_LOAD && p.Flags&elf.PF_X != 0 && f.Entry >= p.Vaddr && f.Entry-p.Vaddr < p.Memsz {
			entry = true
		}
	}
	if !entry {
		return BuildOutput{}, ErrBuild
	}
	h := sha256.Sum256(b)
	return BuildOutput{Binary: b, SHA256: hex.EncodeToString(h[:])}, nil
}

// extractSource writes only the validator's regular-file inventory into a new
// source directory. The parent is root-owned and no build has started yet.
func extractSource(dir string, src Source) error {
	r, err := instancefs.OpenRootBeneath(dir, ".")
	if err != nil {
		return err
	}
	defer r.Close()
	if err = r.Mkdir("src", 0755); err != nil {
		return err
	}
	gz, err := gzip.NewReader(bytes.NewReader(src.Archive))
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	want := map[string]SourceFile{}
	for _, f := range src.Files {
		want[f.Path] = f
	}
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		f, ok := want[h.Name]
		if !ok || !validPath(h.Name) || h.Size != f.Size || h.Typeflag != tar.TypeReg {
			return ErrSource
		}
		p := filepath.Join("src", h.Name)
		if err = r.MkdirAll(filepath.Dir(p), 0755); err != nil {
			return err
		}
		out, e := instancefs.OpenBeneath(dir, p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0444)
		if e != nil {
			return e
		}
		hash := sha256.New()
		n, e := io.Copy(io.MultiWriter(out, hash), io.LimitReader(tr, f.Size+1))
		ce := out.Close()
		if e != nil || ce != nil || n != f.Size || hex.EncodeToString(hash.Sum(nil)) != f.SHA256 {
			return ErrSource
		}
		delete(want, h.Name)
	}
	if len(want) != 0 {
		return ErrSource
	}
	return nil
}

type runContextKey struct{}
type runInvocation struct {
	family    execsandbox.Family
	dir       string
	startWait func(context.Context) error
	stop      func() error
}

// Run is entered only after root has validated a job and prepared its fixed
// mounts. The invocation is private to this package; callers cannot supply
// executable names, arguments, mount sources or an alternate compiler.
func Run(ctx context.Context, workDir string, lock Lock) (BuildOutput, error) {
	i, ok := ctx.Value(runContextKey{}).(*runInvocation)
	if !ok || i.dir != workDir || lock.validate() != nil {
		return BuildOutput{}, buildFailure("runUnit.invocation", ErrBuild)
	}
	runErr := i.startWait(ctx)
	// Stop must prove the entire cgroup empty, including after cancellation.
	if err := i.stop(); err != nil {
		return BuildOutput{}, buildFailure("runUnit.stop", err)
	}
	var out BuildOutput
	d, err := instancefs.OpenBeneath(workDir, "diagnostics", os.O_RDONLY, 0)
	if err == nil {
		raw, e := io.ReadAll(io.LimitReader(d, diagnosticRawMax+1))
		d.Close()
		if e != nil {
			return out, buildFailure("runUnit.read-diagnostics", e)
		}
		if i.family == execsandbox.FamilyGVisor {
			out.Diagnostics, out.DiagnosticsTruncated = trimGVisorBuildDiagnostics(raw)
		} else {
			out.Diagnostics, out.DiagnosticsTruncated = TrimDiagnosticsWithStatus(raw)
		}
	}
	if runErr != nil {
		return out, buildFailure("runUnit.start-wait", runErr)
	}
	// The turn is held from here until the caller releases the output after
	// writing its response. Every other way out hands it back, a panic
	// included: debug/elf runs over the build's own bytes, and net/http
	// recovers a handler's panic and keeps the service, so a turn lost to
	// one would stall every later build until its deadline.
	held, err := AwaitOutputTransfer(ctx)
	if err != nil {
		return out, buildFailure("runUnit.await-transfer", err)
	}
	handedOver := false
	defer func() {
		if !handedOver {
			held.Release()
		}
	}()
	f, err := instancefs.OpenBeneath(workDir, "out/app", os.O_RDONLY, 0)
	if err != nil {
		return out, buildFailure("runUnit.open-output", err)
	}
	defer f.Close()
	validated, err := readOutput(f)
	if err != nil {
		validated = BuildOutput{}
	} else {
		validated.hold, handedOver = held.hold, true
	}
	validated.Diagnostics = out.Diagnostics
	validated.DiagnosticsTruncated = out.DiagnosticsTruncated
	return validated, buildFailure("runUnit.validate-output", err)
}

func showProperties(raw string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = v
		}
	}
	return m
}
