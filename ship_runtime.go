package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/carlosframework/platform/internal/rootfsimage"
)

// The local container runtime (rootfs apps Plan 1 Task 10): Docker or
// Podman, found on this machine. carlos ship --rootfs needs one for two
// things only: to export a local image named instead of saved (a source that
// is not a path), and to run the image for --check. Shipping an OCI layout,
// a save archive or a directory needs none.

// errNoRuntime is --check's refusal when neither Docker nor Podman is
// installed (RFS-1-C57).
var errNoRuntime = errors.New("--check runs the image with Docker or Podman, and neither is installed here")

// runnerFunc runs the runtime's binary with args, feeding it stdin (nil for
// none), and answers its stdout, also when it fails (--check's probe exits 1
// with its findings on stdout). A failure carries the runtime's stderr. For
// logs, whose stdout and stderr are the container's two streams, the answer
// is both streams in one. The binary always runs in this process's own
// environment: no release or image variable is ever put there (--check
// passes a container's variables on argv).
type runnerFunc func(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error)

// containerRuntime is the runtime found: name is "docker" or "podman", and
// run runs its binary.
type containerRuntime struct {
	name string
	run  runnerFunc
}

// findContainerRuntime is the runtime to use: the one CARLOS_CONTAINER_RUNTIME
// names, else docker on PATH, else podman. When none can be run it is
// errNoRuntime.
func findContainerRuntime() (containerRuntime, error) {
	names := []string{"docker", "podman"}
	if v := os.Getenv("CARLOS_CONTAINER_RUNTIME"); v != "" {
		if v != "docker" && v != "podman" {
			return containerRuntime{}, errors.New("the CARLOS_CONTAINER_RUNTIME value must be docker or podman")
		}
		names = []string{v}
	}
	for _, name := range names {
		if bin, err := exec.LookPath(name); err == nil {
			return containerRuntime{name: name, run: execRunner(bin)}, nil
		}
	}
	return containerRuntime{}, errNoRuntime
}

// execRunner runs the binary at bin. Its error is the runtime's own
// message, the last of its stderr, so a caller can show why it failed. The
// child is an outside writer of the ship's stop lifecycle when ctx carries
// one: a stop cancels ctx, which kills the child, and waits here for it to
// be reaped before the scratch it may be writing to is removed.
func execRunner(bin string) runnerFunc {
	return func(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
		release, err := holdShipStop(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Stdin = stdin
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if len(args) > 0 && args[0] == "logs" {
			// One writer for both, so the lines keep the order the
			// runtime wrote them in.
			cmd.Stderr = &stdout
		}
		if err := cmd.Run(); err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return stdout.Bytes(), errors.New(msg)
			}
			return stdout.Bytes(), err
		}
		return stdout.Bytes(), nil
	}
}

// saveImage exports the local image ref to the archive file out: docker
// save writes the archive Docker makes, podman save an OCI archive.
// Failure is RFS-1-C59.
func (rt containerRuntime) saveImage(ctx context.Context, ref, out string) error {
	args := []string{"save", "-o", out, ref}
	if rt.name == "podman" {
		args = []string{"save", "--format", "oci-archive", "-o", out, ref}
	}
	if _, err := rt.run(ctx, nil, args...); err != nil {
		return fmt.Errorf("could not export %s with %s: %s", ref, rt.name, err)
	}
	return nil
}

// importTree imports t into the runtime as the image name, built for
// linux/arm64: WriteTar piped to the runtime's import. The tree is
// normalised in place by WriteTar.
func (rt containerRuntime) importTree(ctx context.Context, t *rootfsimage.Tree, name string) error {
	args := []string{"import", "--platform", "linux/arm64", "-", name}
	if rt.name == "podman" {
		args = []string{"import", "--os", "linux", "--arch", "arm64", "-", name}
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := t.WriteTar(pw)
		pw.CloseWithError(err) // nil closes it as EOF
		done <- err
	}()
	_, err := rt.run(ctx, pr, args...)
	// A runtime that stopped reading must not leave the writer blocked.
	pr.CloseWithError(io.ErrClosedPipe)
	if werr := <-done; err == nil && werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		err = werr
	}
	return err
}

var (
	// Docker's grammar for a reference, in the parts carlos accepts: a
	// registry host with an optional port, lower-case path components, a
	// tag and a sha256 digest.
	imageRefHost   = `[A-Za-z0-9]+([.-][A-Za-z0-9]+)*(:[0-9]+)?`
	imageRefPath   = `[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*`
	imageRefTag    = `[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}`
	imageRefDigest = `sha256:[0-9a-f]{64}`
	imageRefRE     = regexp.MustCompile(`^(` + imageRefHost + `/)?` + imageRefPath + `(:` + imageRefTag + `)?(@` + imageRefDigest + `)?$`)
)

// looksLikeImageRef reports whether s can name a local image: an optional
// host[:port]/, path components of lower-case letters and digits joined by
// ".", "_" or "-" and separated by "/", an optional :tag and an optional
// @sha256:<digest>. It leaves out anything that starts like a path or a
// flag ("./shop", "/abs", "-x").
func looksLikeImageRef(s string) bool {
	return imageRefRE.MatchString(s)
}

// openRootfsSource opens src as a tree: an existing path as
// rootfsimage.Open does (an OCI layout, a save archive or a directory), else
// a local image name, exported with the local runtime to <scratch>/image.tar
// and opened from there. The tree's spool is <scratch>/spool. Everything it
// writes is under scratch, which the caller removes.
func openRootfsSource(ctx context.Context, src, scratch string) (*rootfsimage.Tree, error) {
	spool := filepath.Join(scratch, "spool")
	_, err := os.Stat(src)
	switch {
	case err == nil:
		if err := os.Mkdir(spool, 0o700); err != nil {
			return nil, err
		}
		return rootfsimage.Open(src, spool)
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	case !looksLikeImageRef(src):
		return nil, fmt.Errorf("%s is not a file, a directory or a local image", src)
	}

	rt, err := findContainerRuntime()
	if err != nil {
		if errors.Is(err, errNoRuntime) {
			return nil, fmt.Errorf("%s is not a file or a directory, and there is no Docker or Podman here to export it as an image", src)
		}
		return nil, err
	}
	archive := filepath.Join(scratch, "image.tar")
	if err := rt.saveImage(ctx, src, archive); err != nil {
		return nil, err
	}
	if err := os.Mkdir(spool, 0o700); err != nil {
		return nil, err
	}
	return rootfsimage.OpenArchive(archive, spool)
}
