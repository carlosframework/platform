// Command mediaimage assembles the media engine's arm64 OCI image without
// a container runtime, because amadan CI has none. The image is Debian 13's
// base image, Debian's ffmpeg packages and the carlos-media binary.
//
//   - lock pins the packages: it reads the base image's package list and a
//     snapshot.debian.org timestamp, resolves ffmpeg's dependencies and
//     writes deploy/media-image/debs.lock.
//   - build turns the lock and a linux/arm64 carlos-media into an OCI
//     layout. The same inputs give the same bytes.
//   - push copies a layout into a deployment's image repository under a
//     release tag and verifies the digest the registry holds.
//
// deploy/media-image/README.md is the operator's guide.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const usage = "usage: mediaimage <lock|build|push> [flags]"

// errUsage is a command line that names no valid command or flags; the
// flag package has already said why.
var errUsage = errors.New("usage")

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv)
	stop()
	if err != nil {
		if !errors.Is(err, errUsage) {
			fmt.Fprintf(os.Stderr, "mediaimage: %v\n", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return errUsage
	}
	switch args[0] {
	case "lock":
		return runLock(ctx, args[1:], stdout, stderr)
	case "build":
		return runBuild(ctx, args[1:], stdout, stderr)
	case "push":
		return runPush(ctx, args[1:], stdout, stderr, getenv)
	}
	fmt.Fprintln(stderr, usage)
	return errUsage
}

// parseFlags parses a command's flags and refuses stray arguments.
func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer) error {
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return errUsage
	}
	return nil
}

func runLock(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("lock", flag.ContinueOnError)
	var o lockOptions
	fs.StringVar(&o.Snapshot, "snapshot", "", "snapshot.debian.org timestamp, YYYYMMDDTHHMMSSZ")
	fs.StringVar(&o.Base, "base", "", "base image, docker.io/library/debian@sha256:<digest>")
	fs.StringVar(&o.Out, "out", "", "lock file to write")
	fs.StringVar(&o.Keyring, "keyring", "", "Debian archive keyring that authenticates the snapshot")
	fs.StringVar(&o.Cache, "cache", "", "directory that keeps downloads between runs")
	if err := parseFlags(fs, args, stderr); err != nil {
		return err
	}
	if err := writeLock(ctx, o); err != nil {
		return err
	}
	fmt.Fprintln(stdout, o.Out)
	return nil
}

func runBuild(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	var o buildOptions
	fs.StringVar(&o.Lock, "lock", "", "lock file")
	fs.StringVar(&o.Binary, "binary", "", "carlos-media built for linux/arm64")
	fs.StringVar(&o.Created, "created", "", "image creation time, RFC 3339")
	fs.StringVar(&o.Out, "out", "", "directory to write the OCI layout to")
	fs.StringVar(&o.Cache, "cache", "dist/media-image-cache", "directory that keeps downloads between runs")
	if err := parseFlags(fs, args, stderr); err != nil {
		return err
	}
	info, err := buildImage(ctx, o)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, info.Digest)
	return nil
}

func runPush(ctx context.Context, args []string, stdout, stderr io.Writer, getenv func(string) string) error {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	var o pushOptions
	fs.StringVar(&o.Layout, "layout", "", "OCI layout written by build")
	fs.StringVar(&o.Repo, "repo", "", "image repository, <registry>/<repo>")
	fs.StringVar(&o.Tag, "tag", "", "release tag; each release has its own, never reused")
	if err := parseFlags(fs, args, stderr); err != nil {
		return err
	}
	o.Password = getenv(registryPasswordEnv)
	digest, err := pushImage(ctx, o)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, digest)
	return nil
}
