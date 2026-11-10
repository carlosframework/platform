package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/version"
)

// The health probe of carlos ship --check (rootfs apps Plan 1 Task 11). A
// unix socket made inside a container cannot be dialed from the host when
// the runtime is a VM (macOS, Windows, Docker Desktop on Linux), so the
// probe runs inside the web container: a linux carlos binary bind-mounted
// at checkProbeMount, run with `exec` as the hidden verb
// __rootfs-check-probe. Its one JSON line on stdout is a diagnostic for
// runRootfsCheck, not text a person reads.

// checkProbeMount is where the probe binary is mounted in every check
// container: the path where a box binds its trampoline.
const checkProbeMount = "/opt/carlos/carlos"

// checkProbeInterval is how often the probe asks GET / again.
const checkProbeInterval = 250 * time.Millisecond

// checkProbeProcNet are the kernel's TCP socket tables the probe reads for
// the ports web listens on instead of the socket. A var so a test can point
// it at a sample.
var checkProbeProcNet = []string{"/proc/net/tcp", "/proc/net/tcp6"}

// checkProbeAnswer is the probe's line when web answered below 500.
type checkProbeAnswer struct {
	Status  int   `json:"status"`
	AfterMS int64 `json:"after_ms"`
}

// checkProbeTimeout is the probe's line when it gave up: the last status
// web answered (0 for none) and the TCP ports in LISTEN.
type checkProbeTimeout struct {
	Status int   `json:"status"`
	Ports  []int `json:"ports"`
}

// runRootfsCheckProbe is __rootfs-check-probe: it asks GET / over the unix
// socket at --socket every checkProbeInterval until an answer below 500
// (exit 0) or --timeout (exit 1). A flag error is exit 2.
func runRootfsCheckProbe(args []string) int {
	fs := flag.NewFlagSet("__rootfs-check-probe", flag.ContinueOnError)
	socket := fs.String("socket", "", "the unix socket web serves on")
	timeout := fs.Duration("timeout", release.RootfsHealthTimeout, "how long web has to answer")
	if err := fs.Parse(args); err != nil || *socket == "" || fs.NArg() > 0 {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", *socket)
		},
		DisableKeepAlives: true,
	},
		// A redirect is an answer under 500. Following one from an app with
		// force_ssl starts TLS on the plain socket and times out (#845), as
		// the activator's own health check did.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	start := time.Now()
	last := 0
	tick := time.NewTicker(checkProbeInterval)
	defer tick.Stop()
	for {
		if status, err := checkProbeGet(ctx, client); err == nil {
			last = status
			if status < 500 {
				writeProbeLine(checkProbeAnswer{Status: status, AfterMS: time.Since(start).Milliseconds()})
				return 0
			}
		}
		select {
		case <-ctx.Done():
			writeProbeLine(checkProbeTimeout{Status: last, Ports: listeningPorts(checkProbeProcNet)})
			return 1
		case <-tick.C:
		}
	}
}

// runRootfsCheckPrepare is __rootfs-check-prepare, run in the check's
// prepare container as root with CAP_CHOWN alone: it makes the directory at
// --dir mode 0700 and owned by --uid, as user and group (prepareCheckDir).
// Exit 0 when done, 1 when refused or failed (the reason on stderr, which
// the check shows as the container's last lines), 2 on a flag error.
func runRootfsCheckPrepare(args []string) int {
	fs := flag.NewFlagSet("__rootfs-check-prepare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "the directory to prepare")
	uid := fs.Int("uid", -1, "its owner, as user and group")
	if err := fs.Parse(args); err != nil || *dir == "" || *uid < 0 || fs.NArg() > 0 {
		return 2
	}
	if err := prepareCheckDir(*dir, *uid, *uid); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// checkChmod and checkLchown are prepareCheckDir's two changes. Vars so a
// test can pin their order and arguments: CI has no root to give a
// directory away. Production never changes them.
var (
	checkChmod  = os.Chmod
	checkLchown = os.Lchown
)

// prepareCheckDir makes dir mode 0700 and owned by uid:gid: dir alone,
// never what is in it, and never through a symlink, which Lstat refuses
// with anything else that is not a directory. The mode goes first: once
// the directory is another user's, root without CAP_FOWNER could no longer
// change it.
func prepareCheckDir(dir string, uid, gid int) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := checkChmod(dir, 0o700); err != nil {
		return err
	}
	return checkLchown(dir, uid, gid)
}

// checkProbeGet asks GET / once, for the check's host, and answers the
// status.
func checkProbeGet(ctx context.Context, client *http.Client) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+checkHost+"/", nil)
	if err != nil {
		return 0, err
	}
	// Every real request reaches the app over TLS at the edge, which says
	// so; the probe says the same, so the app takes its normal path (#845).
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	res.Body.Close()
	return res.StatusCode, nil
}

func writeProbeLine(v any) {
	line, _ := json.Marshal(v)
	fmt.Fprintf(stdout, "%s\n", line)
}

// listeningPorts is every local port in LISTEN (st 0A) in the given
// /proc/net/tcp-format tables, sorted, each once. A table that cannot be
// read adds nothing.
func listeningPorts(tables []string) []int {
	ports := []int{}
	for _, table := range tables {
		f, err := os.Open(table)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Scan() // the header
		for sc.Scan() {
			// sl local_address rem_address st ...
			fields := strings.Fields(sc.Text())
			if len(fields) < 4 || fields[3] != "0A" {
				continue
			}
			i := strings.LastIndexByte(fields[1], ':')
			port, err := strconv.ParseUint(fields[1][i+1:], 16, 16)
			if i < 0 || err != nil {
				continue
			}
			if !slices.Contains(ports, int(port)) {
				ports = append(ports, int(port))
			}
		}
		f.Close()
	}
	slices.Sort(ports)
	return ports
}

// The probe binary's seams: the tests set the platform, the running
// executable and the cache directory. Production never changes them.
var (
	checkProbeGOOS       = runtime.GOOS
	checkProbeGOARCH     = runtime.GOARCH
	checkProbeExecutable = os.Executable
	checkProbeCacheDir   = os.UserCacheDir
)

// errCheckProbeDev is a development build with no linux carlos to probe
// with (RFS-1-C76).
var errCheckProbeDev = errors.New("--check needs a linux build of carlos to probe the socket from inside the container, and this one is a development build. use a released carlos, or set CARLOS_CHECK_PROBE to a linux carlos binary")

// checkProbeBinary is the host path of the linux carlos binary --check
// mounts at checkProbeMount, in order: CARLOS_CHECK_PROBE; on Linux this
// binary itself when it is static (a dynamic one may not find its loader in
// the image); else the signed release of this version for linux-arm64, or
// for this machine's architecture on a Linux host, fetched once into the
// user's cache.
func checkProbeBinary(ctx context.Context) (string, error) {
	if p := os.Getenv("CARLOS_CHECK_PROBE"); p != "" {
		return filepath.Abs(p)
	}
	platform := "linux-arm64"
	if checkProbeGOOS == "linux" {
		if exe, err := checkProbeExecutable(); err == nil {
			if exe, err = filepath.EvalSymlinks(exe); err == nil && staticELF(exe) {
				return exe, nil
			}
		}
		platform = "linux-" + checkProbeGOARCH
	}
	if !releaseBuild(version.Build) {
		return "", errCheckProbeDev
	}
	p, err := cachedCheckProbe(ctx, version.Build, publicrelease.AssetName(platform))
	if err != nil {
		return "", fmt.Errorf("could not fetch the linux build of carlos for the check: %v", err)
	}
	return p, nil
}

// staticELF reports whether path is an ELF file with no program
// interpreter (PT_INTERP), so it runs in an image without a loader.
func staticELF(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			return false
		}
	}
	return true
}

// cachedCheckProbe is <cache>/carlos/check-probe/<tag>/<asset>: fetched from
// the self-update feed (signature and checksum verified) when it is absent,
// and hashed again against the digest recorded beside it on every use, so
// a damaged copy is fetched again rather than mounted.
func cachedCheckProbe(ctx context.Context, tag, asset string) (string, error) {
	base, err := checkProbeCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "carlos", "check-probe", tag)
	bin := filepath.Join(dir, asset)
	sumFile := bin + ".sha256"
	if want, err := os.ReadFile(sumFile); err == nil {
		if got, err := fileSHA256(bin); err == nil && got == strings.TrimSpace(string(want)) {
			return bin, nil
		}
	}
	data, sum, err := updateFeed().Asset(ctx, tag, asset, 256<<20)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// The binary first, then its digest: a copy cut short between the two
	// has no matching digest and is fetched again.
	if err := writeFileAtomic(ctx, bin, data, 0o755); err != nil {
		return "", err
	}
	if err := writeFileAtomic(ctx, sumFile, []byte(sum+"\n"), 0o644); err != nil {
		return "", err
	}
	return bin, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeFileAtomic writes data to a temp file beside path and renames it
// over path. It is an outside writer of the ship's stop lifecycle when ctx
// carries one: a stop that has begun refuses it before the temp file is
// made, and one that arrives during the write waits for the rename or the
// removal of the temp file, so no .carlos-check-probe-* is left behind.
func writeFileAtomic(ctx context.Context, path string, data []byte, mode os.FileMode) error {
	release, err := holdShipStop(ctx)
	if err != nil {
		return err
	}
	defer release()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".carlos-check-probe-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
