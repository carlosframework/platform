package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// probeSocketDir is a short directory for a unix socket: t.TempDir() can
// pass the 104-byte limit of a socket path on macOS.
func probeSocketDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the probe dials a unix socket inside a linux container")
	}
	dir, err := os.MkdirTemp("", "cp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestCheckProbeAnswersOnTheFirstHealthyStatus(t *testing.T) {
	sock := filepath.Join(probeSocketDir(t), "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/" || r.Host != checkHost {
			t.Errorf("probe asked %s %s for %s", r.Method, r.URL.Path, r.Host)
		}
		if hits.Add(1) <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	out := captureStdout(t)
	if code := runRootfsCheckProbe([]string{"--socket", sock, "--timeout", "10s"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["status"] != float64(200) {
		t.Fatalf("probe said %q (%v)", out, err)
	}
	if _, ok := got["after_ms"]; !ok || len(got) != 2 {
		t.Errorf("probe said %q, want status and after_ms only", out)
	}
	if n := hits.Load(); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
}

// A Rails app with force_ssl redirects plain http to https. The probe says
// https, as the edge does, and a redirect is an answer under 500: following
// it would start TLS on the plain socket and time out (discussion #845).
func TestCheckProbeSaysHTTPSAndStopsAtARedirect(t *testing.T) {
	sock := filepath.Join(probeSocketDir(t), "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var proto atomic.Value
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(r.Header.Get("X-Forwarded-Proto"))
		http.Redirect(w, r, "https://"+r.Host+"/", http.StatusMovedPermanently)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	out := captureStdout(t)
	if code := runRootfsCheckProbe([]string{"--socket", sock, "--timeout", "2s"}); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["status"] != float64(http.StatusMovedPermanently) {
		t.Fatalf("probe said %q (%v), want status 301", out, err)
	}
	if p, _ := proto.Load().(string); p != "https" {
		t.Errorf("X-Forwarded-Proto %q, want https", p)
	}
}

const sampleProcNetTCP = `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000 65534        0 12345 1 0000000000000000 100 0 0 10 0
   1: 0100007F:1F90 0100007F:D431 01 00000000:00000000 00:00000000 00000000 65534        0 12346 1 0000000000000000 20 4 30 10 -1
`

const sampleProcNetTCP6 = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 65534        0 22345 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 65534        0 22346 1 0000000000000000 100 0 0 10 0
`

func TestCheckProbeTimesOutAndNamesListeningPorts(t *testing.T) {
	dir := probeSocketDir(t)
	tcp, tcp6 := filepath.Join(dir, "tcp"), filepath.Join(dir, "tcp6")
	if err := os.WriteFile(tcp, []byte(sampleProcNetTCP), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := listeningPorts([]string{tcp}); !slices.Equal(got, []int{3000}) {
		t.Errorf("ports = %v, want the LISTEN row's 3000 and not the ESTABLISHED 8080", got)
	}
	if err := os.WriteFile(tcp6, []byte(sampleProcNetTCP6), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := listeningPorts([]string{tcp, tcp6, filepath.Join(dir, "missing")}); !slices.Equal(got, []int{80, 3000}) {
		t.Errorf("ports = %v, want 80 and 3000, each once", got)
	}

	old := checkProbeProcNet
	checkProbeProcNet = []string{tcp}
	t.Cleanup(func() { checkProbeProcNet = old })

	// Nothing on the socket.
	out := captureStdout(t)
	if code := runRootfsCheckProbe([]string{"--socket", filepath.Join(dir, "none.sock"), "--timeout", "300ms"}); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got, want := out.String(), `{"status":0,"ports":[3000]}`+"\n"; got != want {
		t.Errorf("probe said %q, want %q", got, want)
	}

	// A server that only fails: its last status is named.
	sock := filepath.Join(dir, "app.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	out.Reset()
	if code := runRootfsCheckProbe([]string{"--socket", sock, "--timeout", "600ms"}); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got, want := out.String(), `{"status":502,"ports":[3000]}`+"\n"; got != want {
		t.Errorf("probe said %q, want %q", got, want)
	}

	if code := runRootfsCheckProbe(nil); code != 2 {
		t.Errorf("no --socket: exit %d, want 2", code)
	}
}

// probeTestELF is an ELF64 executable with one program header: PT_INTERP
// for a dynamic build, PT_LOAD for a static one.
func probeTestELF(t *testing.T, path string, dynamic bool) {
	t.Helper()
	h := make([]byte, 64+56)
	copy(h, "\x7fELF")
	h[4], h[5], h[6] = 2, 1, 1 // 64-bit, little-endian, version 1
	le := binary.LittleEndian
	le.PutUint16(h[16:], uint16(elf.ET_EXEC))
	le.PutUint16(h[18:], uint16(elf.EM_AARCH64))
	le.PutUint32(h[20:], 1)
	le.PutUint64(h[32:], 64) // program headers right after this header
	le.PutUint16(h[52:], 64)
	le.PutUint16(h[54:], 56)
	le.PutUint16(h[56:], 1)
	typ := elf.PT_LOAD
	if dynamic {
		typ = elf.PT_INTERP
	}
	le.PutUint32(h[64:], uint32(typ))
	if err := os.WriteFile(path, h, 0o755); err != nil {
		t.Fatal(err)
	}
}

// probeSeams sets the platform, the running executable and the cache dir.
func probeSeams(t *testing.T, goos, goarch, exe, cache string) {
	t.Helper()
	oldOS, oldArch, oldExe, oldCache := checkProbeGOOS, checkProbeGOARCH, checkProbeExecutable, checkProbeCacheDir
	checkProbeGOOS, checkProbeGOARCH = goos, goarch
	checkProbeExecutable = func() (string, error) { return exe, nil }
	checkProbeCacheDir = func() (string, error) { return cache, nil }
	t.Cleanup(func() {
		checkProbeGOOS, checkProbeGOARCH, checkProbeExecutable, checkProbeCacheDir = oldOS, oldArch, oldExe, oldCache
	})
	t.Setenv("CARLOS_CHECK_PROBE", "")
}

// probeFeed serves v0.8.0's signed checksum list and the given assets, with
// the update tests' seams (updateDownloadBase, cliUpdatePubKey) pointed at
// it, and counts each asset's downloads.
func probeFeed(t *testing.T, assets map[string][]byte) map[string]*atomic.Int32 {
	t.Helper()
	return probeFeedGated(t, assets, nil)
}

// probeFeedGated is probeFeed with gate run before each asset is served,
// so a test can hold a download.
func probeFeedGated(t *testing.T, assets map[string][]byte, gate func(r *http.Request, name string)) map[string]*atomic.Int32 {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var sums strings.Builder
	hits := map[string]*atomic.Int32{}
	for name, body := range assets {
		s := sha256.Sum256(body)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(s[:]), name)
		hits[name] = &atomic.Int32{}
	}
	sig := ed25519.Sign(priv, []byte(sums.String()))
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, "/v0.8.0/")
		switch {
		case !ok:
			http.NotFound(w, r)
		case name == "SHA256SUMS.txt":
			w.Write([]byte(sums.String()))
		case name == "SHA256SUMS.txt.sig":
			w.Write([]byte(base64.StdEncoding.EncodeToString(sig)))
		case assets[name] != nil:
			hits[name].Add(1)
			if gate != nil {
				gate(r, name)
			}
			w.Write(assets[name])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	oldBase, oldKey := updateDownloadBase, cliUpdatePubKey
	updateDownloadBase, cliUpdatePubKey = ts.URL, base64.StdEncoding.EncodeToString(pub)
	t.Cleanup(func() { updateDownloadBase, cliUpdatePubKey = oldBase, oldKey })
	return hits
}

func TestCheckProbeBinaryOrder(t *testing.T) {
	dir := t.TempDir()
	static, dynamic := filepath.Join(dir, "static"), filepath.Join(dir, "dynamic")
	probeTestELF(t, static, false)
	probeTestELF(t, dynamic, true)
	ctx := context.Background()
	c76 := "--check needs a linux build of carlos to probe the socket from inside the container, and this one is a development build. use a released carlos, or set CARLOS_CHECK_PROBE to a linux carlos binary"

	t.Run("CARLOS_CHECK_PROBE wins", func(t *testing.T) {
		probeSeams(t, "linux", "arm64", static, t.TempDir())
		t.Chdir(dir)
		t.Setenv("CARLOS_CHECK_PROBE", "probe")
		got, err := checkProbeBinary(ctx)
		if want, _ := filepath.Abs("probe"); err != nil || got != want {
			t.Errorf("got %q, %v; want %q", got, err, want)
		}
	})
	t.Run("a static linux binary is used as is", func(t *testing.T) {
		probeSeams(t, "linux", "arm64", static, t.TempDir())
		useVersion(t, "dev")
		got, err := checkProbeBinary(ctx)
		if want, _ := filepath.EvalSymlinks(static); err != nil || got != want {
			t.Errorf("got %q, %v; want %q", got, err, want)
		}
	})
	t.Run("a dynamic development build is C76", func(t *testing.T) {
		probeSeams(t, "linux", "arm64", dynamic, t.TempDir())
		useVersion(t, "dev")
		if _, err := checkProbeBinary(ctx); err == nil || err.Error() != c76 {
			t.Errorf("err = %v, want C76", err)
		}
	})
	t.Run("a development build off Linux is C76", func(t *testing.T) {
		probeSeams(t, "darwin", "arm64", static, t.TempDir())
		useVersion(t, "dev")
		if _, err := checkProbeBinary(ctx); err == nil || err.Error() != c76 {
			t.Errorf("err = %v, want C76", err)
		}
	})
	t.Run("a release fetches linux-arm64 once", func(t *testing.T) {
		cache := t.TempDir()
		probeSeams(t, "darwin", "arm64", static, cache)
		useVersion(t, "v0.8.0")
		body := []byte("the arm64 carlos")
		hits := probeFeed(t, map[string][]byte{"carlos-linux-arm64": body})
		want := filepath.Join(cache, "carlos", "check-probe", "v0.8.0", "carlos-linux-arm64")
		for i := range 2 {
			got, err := checkProbeBinary(ctx)
			if err != nil || got != want {
				t.Fatalf("call %d: %q, %v; want %q", i+1, got, err, want)
			}
		}
		if n := hits["carlos-linux-arm64"].Load(); n != 1 {
			t.Errorf("%d downloads, want 1: the second use is the cache", n)
		}
		if b, err := os.ReadFile(want); err != nil || !bytes.Equal(b, body) {
			t.Errorf("cached %q, %v", b, err)
		}
		if fi, err := os.Stat(want); err != nil || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("the cached probe is not executable: %v, %v", fi, err)
		}
		// A damaged copy no longer matches its digest and is fetched again.
		if err := os.WriteFile(want, []byte("damaged"), 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := checkProbeBinary(ctx); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(want); !bytes.Equal(b, body) || hits["carlos-linux-arm64"].Load() != 2 {
			t.Errorf("a damaged copy was used: %q", b)
		}
	})
	t.Run("a dynamic linux release fetches its own architecture", func(t *testing.T) {
		probeSeams(t, "linux", "amd64", dynamic, t.TempDir())
		useVersion(t, "v0.8.0")
		hits := probeFeed(t, map[string][]byte{"carlos-linux-amd64": []byte("amd64"), "carlos-linux-arm64": []byte("arm64")})
		got, err := checkProbeBinary(ctx)
		if err != nil || filepath.Base(got) != "carlos-linux-amd64" {
			t.Fatalf("%q, %v", got, err)
		}
		if hits["carlos-linux-arm64"].Load() != 0 {
			t.Error("fetched arm64 for an amd64 Linux host")
		}
	})
	t.Run("a failed fetch is C77", func(t *testing.T) {
		probeSeams(t, "darwin", "arm64", static, t.TempDir())
		useVersion(t, "v0.8.0")
		probeFeed(t, map[string][]byte{"carlos-linux-amd64": []byte("amd64")})
		_, err := checkProbeBinary(ctx)
		want := "could not fetch the linux build of carlos for the check: no carlos-linux-arm64 in the release's checksum list"
		if err == nil || err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	})
}

// Final review finding 5: the probe's preparation runs under the ship's
// stop lifecycle. A stop during the download ends it with nothing in the
// cache, and a stop that has begun refuses the cache's atomic write before
// its temp file exists.
func TestCheckProbeFetchStoppedLeavesNothingInTheCache(t *testing.T) {
	cache := t.TempDir()
	probeSeams(t, "darwin", "arm64", filepath.Join(t.TempDir(), "none"), cache)
	useVersion(t, "v0.8.0")
	downloading := make(chan struct{})
	probeFeedGated(t, map[string][]byte{"carlos-linux-arm64": []byte("the arm64 carlos")}, func(r *http.Request, _ string) {
		close(downloading)
		<-r.Context().Done()
	})
	parent, cancel := context.WithCancel(context.Background())
	s := newShipStop(parent)
	t.Cleanup(s.close)
	s.exit = func(int) {}
	errc := make(chan error, 1)
	go func() {
		_, err := checkProbeBinary(s.ctx)
		errc <- err
	}()
	<-downloading
	cancel() // the stop signal
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("the stopped fetch answered a probe")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the fetch did not end on the stop")
	}
	if left := filesUnder(t, cache); len(left) != 0 {
		t.Errorf("the cache holds %v after a stopped fetch, want nothing", left)
	}
}

func TestWriteFileAtomicRefusesAfterAStopBegan(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	s := newShipStop(parent)
	t.Cleanup(s.close)
	s.exit = func(int) {}
	cancel()
	waitStopping(t, s)
	dir := t.TempDir()
	if err := writeFileAtomic(s.ctx, filepath.Join(dir, "bin"), []byte("x"), 0o755); err == nil {
		t.Fatal("a write after the stop began was accepted")
	}
	if left := filesUnder(t, dir); len(left) != 0 {
		t.Errorf("the write left %v", left)
	}
	// Without a stop the write is as before.
	if err := writeFileAtomic(context.Background(), filepath.Join(dir, "bin"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if left := filesUnder(t, dir); len(left) != 1 || filepath.Base(left[0]) != "bin" {
		t.Errorf("after a write: %v, want bin alone", left)
	}
}

// filesUnder is every regular file below dir.
func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
