// Package mediahandler is the codec container's handler (spec §5.5, §6):
// it reads the payload, downloads the source with the signed transfer,
// sniffs, probes and checks it, converts it, collects the outputs,
// uploads them and writes the result object (run.go).
//
// It never logs a transfer, a URL, a query, a header or the payload, and
// no error it makes carries one (preflight F6): the presigned URLs hold
// the session token and signatures for the whole execution.
//
// It imports no cloud SDK (provider boundary, plan 3 Task 13).
package mediahandler

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// ScratchEnv names the handler's scratch directory; unset, it is
// DefaultScratch. The local runner (plan 3 Task 13) sets it per
// execution.
const ScratchEnv = "CARLOS_MEDIA_SCRATCH"

// FFmpegEnv and FFprobeEnv name the ffmpeg and ffprobe binaries; unset,
// or not an absolute path, they are DefaultFFmpeg and DefaultFFprobe.
// Only tests are meant to set them: the local runner's end-to-end test
// (plan 3 Task 13) points them at a fake. The console never does: the
// media-engine module's task definitions give the codec TMPDIR alone,
// the console's RunTask overrides give it media.PayloadEnv and
// media.ProgressEnv alone (both pinned by their tests,
// media_engine.tftest.hcl and TestRunTaskInput), and the image's
// environment is its base image's. That is convention,
// not enforcement: a revision registered by hand could set them, since
// the refusal gate (media.CheckTaskDefinition) does not read container
// environment. Refusing them there is deferred hardening (plan 3 Task 13
// report).
const (
	FFmpegEnv  = "CARLOS_MEDIA_FFMPEG"
	FFprobeEnv = "CARLOS_MEDIA_FFPROBE"
)

// Defaults for Config's paths.
const (
	DefaultFFmpeg  = "/usr/bin/ffmpeg"
	DefaultFFprobe = "/usr/bin/ffprobe"
	DefaultScratch = "/scratch"
)

// Config is what the handler runs with. Every path it uses is under
// Scratch: <Scratch>/in/source, <Scratch>/out/<name>, <Scratch>/tmp.
type Config struct {
	FFmpeg, FFprobe, Scratch string
	// Progress is media.ProgressEnv's value: the progress PUT's own query
	// (media.Transfers.ProgressTransfer). Empty, the encode reports none.
	Progress string
	// HTTP makes every transfer. Whatever client is given, each request
	// asks for identity encoding and follows no redirect (download.go).
	HTTP *http.Client
	// Now is the clock the grant expiry is compared with.
	Now func() time.Time
	// Logf writes one line to the task's log.
	Logf func(string, ...any)

	// wait sleeps before a resume; nil is a timer that honours ctx.
	// Tests replace it to record the delays without waiting.
	wait func(ctx context.Context, d time.Duration) error
	// idle makes the per-read idle timer; nil is newIdleTimer. Tests
	// replace it to fire the timer by hand.
	idle func(d time.Duration, f func()) idleTimer
	// probeTimeout bounds the probe; 0 is probeTimeout (60 s). Tests
	// shorten it.
	probeTimeout time.Duration
	// extraEnv is appended to every child's environment (childEnv).
	// Tests only: it names the fake ffmpeg's scenario.
	extraEnv []string
	// diskFull reports whether the scratch's file system is full; nil
	// is scratchFull. Tests replace it.
	diskFull func(dir string) bool
	// tlsRoots are the roots selftest's tls-roots case verifies against;
	// nil is the process's own, as every transfer uses. Tests set them
	// so the case does not depend on the machine's roots.
	tlsRoots *x509.CertPool
}

// withDefaults fills every unset field.
func (c Config) withDefaults() Config {
	if c.FFmpeg == "" {
		c.FFmpeg = binaryFromEnv(FFmpegEnv, DefaultFFmpeg)
	}
	if c.FFprobe == "" {
		c.FFprobe = binaryFromEnv(FFprobeEnv, DefaultFFprobe)
	}
	if c.Scratch == "" {
		c.Scratch = os.Getenv(ScratchEnv)
	}
	if c.Scratch == "" {
		c.Scratch = DefaultScratch
	}
	if c.HTTP == nil {
		c.HTTP = defaultHTTPClient()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Logf == nil {
		c.Logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		}
	}
	if c.wait == nil {
		c.wait = waitCtx
	}
	if c.idle == nil {
		c.idle = newIdleTimer
	}
	if c.diskFull == nil {
		c.diskFull = scratchFull
	}
	return c
}

// binaryFromEnv is the named environment variable's value when it is an
// absolute path, else def: runChild starts every child by absolute path.
func binaryFromEnv(name, def string) string {
	if v := os.Getenv(name); filepath.IsAbs(v) {
		return v
	}
	return def
}

// jobError is a named failure: its code is one of media.HandlerCodes,
// and the result object carries it (run.go's finish).
type jobError struct{ code string }

func (e jobError) Error() string { return e.code }

// errGrantExpired is a transfer refused, or not begun, at or after the
// grant's expiry. The result PUT has expired with the same grant, so the
// handler writes no result and exits media.ExitGrantExpired (spec §6,
// astra R7-2).
var errGrantExpired = errors.New("grant expired")

// sourcePath is <scratch>/in/source.
func sourcePath(cfg Config) string { return filepath.Join(cfg.Scratch, "in", "source") }

// parsePayload decodes the payload strictly (no unknown field, nothing
// after the object, at most media.MaxOverrideBytes) and checks it:
// Validate's shape, a positive byte cap and a positive expiry. Its errors
// are fixed strings: none quotes the payload.
func parsePayload(s string) (media.Payload, error) {
	if s == "" {
		return media.Payload{}, errors.New("no payload")
	}
	if len(s) > media.MaxOverrideBytes {
		return media.Payload{}, errors.New("payload is over the override limit")
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.DisallowUnknownFields()
	var p media.Payload
	if err := dec.Decode(&p); err != nil {
		// A json error can quote a fragment of the input: never pass it on.
		return media.Payload{}, errors.New("payload does not decode as a payload")
	}
	if _, err := dec.Token(); err != io.EOF {
		return media.Payload{}, errors.New("payload has data after the object")
	}
	if p.Validate() != nil {
		// Validate names fields, not values, but the log line stays
		// fixed whatever it says (plan 3 Task 2 review, P1).
		return media.Payload{}, errors.New("payload does not have the payload's shape")
	}
	if p.Limits.SourceBytes <= 0 {
		return media.Payload{}, errors.New("payload has no source byte cap")
	}
	if p.Expiry <= 0 {
		return media.Payload{}, errors.New("payload has no grant expiry")
	}
	return p, nil
}

// prepareScratch makes <scratch>/in, out and tmp, each 0700. The scratch
// directory itself must exist (the image holds it, 65534:65534 0700). A
// name already there must be a real directory, not a link.
func prepareScratch(scratch string) error {
	for _, d := range []string{"in", "out", "tmp"} {
		path := filepath.Join(scratch, d)
		err := os.Mkdir(path, 0o700)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		fi, lerr := os.Lstat(path)
		if lerr != nil {
			return lerr
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
	}
	return nil
}
