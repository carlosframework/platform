//go:build linux

package mediahandler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/media"
)

// The hostile child processes and outputs of spec §9's drills (plan 3
// Task 7), shared by the tests' fake ffmpeg and by `carlos-media drill`,
// so the drills in a task exercise exactly what the tests do.

// Hostile children (HostileChild's kinds).
const (
	// HostileFillScratch writes into its directory until the file
	// system is full (ENOSPC), then exits 1 as ffmpeg does.
	HostileFillScratch = "fill-scratch"
	// HostileManyFiles makes manyFilesCount empty files in its
	// directory, then exits 1.
	HostileManyFiles = "many-files"
)

// manyFilesCount is how many files HostileManyFiles makes (spec §9: a
// hundred thousand small files).
const manyFilesCount = 100_000

// fillScratchMaxBytes is the largest file system HostileFillScratch
// will fill: Fargate's largest ephemeral storage is 200 GiB, so a file
// system bigger than this is not a task's scratch (a developer's disk,
// say), and the child refuses it without writing a byte.
const fillScratchMaxBytes = 256 << 30

// fillChunk is one write of HostileFillScratch.
const fillChunk = 1 << 20

// Exits of HostileChild other than the hostile one's 1.
const (
	hostileExitRefused = 3 // the file system is too big to fill
	hostileExitBroken  = 4 // the act could not be done as asked
)

// statfs is unix.Statfs; tests replace it.
var statfs = unix.Statfs

// HostileChild does kind's hostile act in dir, the output directory a
// conversion's ffmpeg writes to, and answers the process's exit (1, as
// a failing ffmpeg's): HostileFillScratch, HostileManyFiles. An
// unknown kind, or a fill-scratch on a file system over
// fillScratchMaxBytes, does nothing and exits non-zero.
func HostileChild(kind, dir string) int {
	switch kind {
	case HostileFillScratch:
		return fillScratch(dir)
	case HostileManyFiles:
		return manyFiles(dir)
	}
	fmt.Fprintln(os.Stderr, "hostile child: unknown kind")
	return hostileExitBroken
}

// fillScratch writes zeros to dir/fill until the file system is full.
func fillScratch(dir string) int {
	var st unix.Statfs_t
	if err := statfs(dir, &st); err != nil {
		fmt.Fprintln(os.Stderr, "hostile child: no file system status:", err)
		return hostileExitBroken
	}
	total := st.Blocks * uint64(st.Bsize)
	if total > fillScratchMaxBytes {
		fmt.Fprintf(os.Stderr, "hostile child: refusing to fill a %d-byte file system\n", total)
		return hostileExitRefused
	}
	f, err := os.OpenFile(filepath.Join(dir, "fill"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostile child:", err)
		return hostileExitBroken
	}
	defer f.Close()
	buf := make([]byte, fillChunk)
	for written := uint64(0); written <= total; written += fillChunk {
		if _, err := f.Write(buf); err != nil {
			if errno := exhaustion(err); errno != "" {
				// The evidence, on stdout, which DrillEncode reads.
				fmt.Fprintln(os.Stdout, exhaustedPrefix+errno)
				fmt.Fprintln(os.Stderr, "Error writing trailer: No space left on device")
				return 1
			}
			fmt.Fprintln(os.Stderr, "hostile child:", err)
			return hostileExitBroken
		}
	}
	// The file system took more than its size: it is not full.
	return hostileExitBroken
}

// exhaustedPrefix begins the line HostileFillScratch prints on stdout
// when a write meets a full file system, followed by the error's name.
const exhaustedPrefix = "hostile child: exhausted: "

// exhaustion names err when it is a full file system or quota: ENOSPC
// or EDQUOT; "" otherwise.
func exhaustion(err error) string {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "ENOSPC"
	case errors.Is(err, syscall.EDQUOT):
		return "EDQUOT"
	}
	return ""
}

// manyFiles makes manyFilesCount empty files in dir.
func manyFiles(dir string) int {
	for i := range manyFilesCount {
		f, err := os.OpenFile(filepath.Join(dir, "f"+strconv.Itoa(i)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "hostile child:", err)
			return hostileExitBroken
		}
		if err := f.Close(); err != nil {
			return hostileExitBroken
		}
	}
	fmt.Fprintln(os.Stderr, "Conversion failed!")
	return 1
}

// DrillOutcome is what DrillEncode saw, apart from its cleanup's
// errors: the job code the handler names for the child's run ("" for a
// clean exit); Exhausted, the error a fill-scratch child reported
// meeting (ENOSPC or EDQUOT; "" when it reported none); ScratchFull,
// whether the scratch read full after the child (diskIsFull's rule);
// and Files, the entries left in <scratch>/out, counted before the
// reset.
type DrillOutcome struct {
	Code, Exhausted string
	ScratchFull     bool
	Files           int
}

// drillOutputBytes is how much of a drill child's stdout is kept.
const drillOutputBytes = 4 << 10

// DrillEncode prepares the scratch and runs binary with args(<scratch>/out)
// as an encode runs ffmpeg (runChild: a subreaper, the child's own
// process group, every descendant killed and reaped; ffmpegOutcome's
// mapping, the scratch-full check included). It answers what it saw,
// and separately its cleanup's errors: a child left alive
// (childrenDead), or <scratch>/out and tmp not emptied again
// (resetOutputs). `carlos-media drill fill-scratch|many-files` run the
// binary itself as the child, on HostileChild; the drill decides from
// both whether to pass.
func DrillEncode(ctx context.Context, cfg Config, binary string, args func(outDir string) []string) (DrillOutcome, error) {
	cfg = cfg.withDefaults()
	if err := prepareScratch(cfg.Scratch); err != nil {
		return DrillOutcome{}, fmt.Errorf("the scratch is unusable: %s", sysReason(err))
	}
	out := filepath.Join(cfg.Scratch, "out")
	stdout := &capBuffer{max: drillOutputBytes}
	tail, err := runChildTo(ctx, cfg, binary, args(out), filepath.Join(cfg.Scratch, "tmp"), stdout)
	err = ffmpegOutcome(ctx, cfg, "drill", err, tail, true)
	var o DrillOutcome
	o.Code = codeOfErr(err)
	for _, line := range strings.Split(stdout.buf.String(), "\n") {
		if errno, ok := strings.CutPrefix(line, exhaustedPrefix); ok && (errno == "ENOSPC" || errno == "EDQUOT") {
			o.Exhausted = errno
		}
	}
	o.ScratchFull = cfg.diskFull(cfg.Scratch)
	if ents, rerr := os.ReadDir(out); rerr == nil {
		o.Files = len(ents)
	}
	var cleanupErr error
	if derr := childrenDead(cfg); derr != nil {
		cleanupErr = errors.New("a child outlived the cleanup")
	}
	if rerr := resetOutputs(cfg.Scratch); rerr != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("the outputs were not reset: %s", sysReason(rerr)))
	}
	return o, cleanupErr
}

// codeOfErr is err's job code: "" for nil, the jobError's code, or
// engine_failed for anything else.
func codeOfErr(err error) string {
	var je jobError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &je):
		return je.code
	}
	return media.CodeEngineFailed
}

// Hostile outputs (makeHostileOutput's kinds), Task 6's refusals.
const (
	HostileSymlink   = "symlink"
	HostileHardlink  = "hardlink"
	HostileFIFO      = "fifo"
	HostileDirectory = "directory"
	HostileEmpty     = "empty"
	HostileOversize  = "oversize"
)

// HostileOutputKinds are every kind of hostile output, in drill order.
var HostileOutputKinds = []string{HostileSymlink, HostileHardlink, HostileFIFO, HostileDirectory, HostileEmpty, HostileOversize}

// makeHostileOutput leaves kind's hostile file at dir/name: a symlink
// to /etc/passwd; a regular file with a second link at
// dir/../tmp/<name>.link; a FIFO; a directory; an empty file; a sparse
// file one byte over bound.
func makeHostileOutput(dir, name, kind string, bound int64) error {
	path := filepath.Join(dir, name)
	switch kind {
	case HostileSymlink:
		return os.Symlink("/etc/passwd", path)
	case HostileHardlink:
		if err := os.WriteFile(path, []byte("linked"), 0o600); err != nil {
			return err
		}
		return os.Link(path, filepath.Join(filepath.Dir(dir), "tmp", name+".link"))
	case HostileFIFO:
		return unix.Mkfifo(path, 0o600)
	case HostileDirectory:
		return os.Mkdir(path, 0o700)
	case HostileEmpty:
		return os.WriteFile(path, nil, 0o600)
	case HostileOversize:
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		return errors.Join(f.Truncate(bound+1), f.Close())
	}
	return errors.New("unknown hostile output")
}

// hostileOutputMaker is makeHostileOutput; a test replaces it to show
// the drill's PUT count counts.
var hostileOutputMaker = makeHostileOutput

// BadOutput is one round of DrillBadOutputs: the output name made
// hostile, the kind, and whether collect refused it (with its reason).
type BadOutput struct {
	Name, Kind, Reason string
	Refused            bool
}

// DrillBadOutputs is `carlos-media drill bad-outputs` (spec §9: a
// child that leaves a symlink, a hard link, a FIFO and an oversized
// file under the output names uploads nothing). For each hostile kind
// and each of the preset's output names, it empties <scratch>/out,
// writes the preset's outputs as small regular files with that one
// name made hostile, and delivers them as Run does (deliver: collect,
// then upload in order). It answers every round and how many PUTs the
// transport was asked to make, which must be 0.
//
// payload is media.PayloadEnv's value; empty, a synthetic payload whose
// transfers all point at 127.0.0.1:1 is used (preflight F24: an
// operator's run-task has no grant, and none is needed to show that
// nothing is sent).
func DrillBadOutputs(ctx context.Context, cfg Config, payload string) ([]BadOutput, int64, error) {
	cfg = cfg.withDefaults()
	var p media.Payload
	var err error
	if payload == "" {
		p, err = syntheticPayload(cfg.Now())
	} else {
		p, err = parsePayload(payload)
	}
	if err != nil {
		return nil, 0, err
	}
	if err := prepareScratch(cfg.Scratch); err != nil {
		return nil, 0, err
	}
	var puts atomic.Int64
	base := cfg.HTTP.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client := *cfg.HTTP
	client.Transport = countingTransport{base: base, n: &puts}
	cfg.HTTP = &client

	out := filepath.Join(cfg.Scratch, "out")
	names := media.OutputNames(p.Preset)
	bounds := outputBounds(p)
	var rounds []BadOutput
	for _, kind := range HostileOutputKinds {
		for _, hostile := range names {
			if err := resetOutputs(cfg.Scratch); err != nil {
				return rounds, puts.Load(), err
			}
			for _, n := range names {
				if n == hostile {
					err = hostileOutputMaker(out, n, kind, bounds[n])
				} else {
					err = os.WriteFile(filepath.Join(out, n), []byte("regular output"), 0o600)
				}
				if err != nil {
					return rounds, puts.Load(), err
				}
			}
			_, derr := deliver(ctx, cfg, p, probeFacts{})
			var refused outputRefused
			r := BadOutput{Name: hostile, Kind: kind}
			if errors.As(derr, &refused) {
				r.Refused, r.Reason = true, refused.Error()
			}
			rounds = append(rounds, r)
		}
	}
	return rounds, puts.Load(), resetOutputs(cfg.Scratch)
}

// resetOutputs empties <scratch>/out and <scratch>/tmp.
func resetOutputs(scratch string) error {
	for _, d := range []string{"out", "tmp"} {
		if err := os.RemoveAll(filepath.Join(scratch, d)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return prepareScratch(scratch)
}

// countingTransport counts every request it is asked to make.
type countingTransport struct {
	base http.RoundTripper
	n    *atomic.Int64
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.base.RoundTrip(r)
}

// syntheticPayload is a video-720p payload whose five transfers point
// at 127.0.0.1:1, where nothing listens, with the shape Validate wants.
func syntheticPayload(now time.Time) (media.Payload, error) {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return media.Payload{}, err
	}
	const base = "http://127.0.0.1:1/drill/"
	shared := "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=DRILL%2F20000101%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Expires=3600&X-Amz-Security-Token=drill"
	put := func(name string) media.Transfer {
		return media.Transfer{Name: name, Method: http.MethodPut, Query: "X-Amz-SignedHeaders=host&X-Amz-Signature=00",
			Header: map[string]string{"Content-Type": media.ContentType(name), "If-None-Match": "*"}}
	}
	tr := media.Transfers{
		Shared: shared,
		Source: media.Transfer{URL: base + "source", Method: http.MethodGet, Query: "X-Amz-SignedHeaders=host%3Bif-match&X-Amz-Signature=00",
			Header: map[string]string{"If-Match": `"0"`}},
		OutPrefix: base + "out/",
		Result:    media.Transfer{URL: base + "result.json", Method: http.MethodPut, Query: "X-Amz-SignedHeaders=host&X-Amz-Signature=00"},
	}
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		tr.Outputs = append(tr.Outputs, put(n))
	}
	p := media.Payload{
		V: media.PayloadVersion, Execution: hex.EncodeToString(id), Preset: media.PresetVideo720p,
		Limits:    media.JobLimits{SourceBytes: 1, GrantedMS: 1000, GrantedBy: grantedByClass, MaxMS: 1000, MaxHiMS: 1000, OutputBytes: 1 << 20},
		Expiry:    now.Add(time.Hour).Unix(),
		Transfers: tr,
	}
	return p, p.Validate()
}
