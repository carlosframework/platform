package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/rootfsimage"
)

// A mountinfo with the squashfs image at "/", systemd's inaccessible node
// over /home, and a tmpfs at /tmp, as a rootfs unit shows it.
const fixtureMountinfo = `1 1 7:0 / / ro,nodev,relatime - squashfs /dev/loop0 ro
30 1 0:45 /systemd/inaccessible/dir /home ro,nosuid,nodev,noexec,relatime master:2 - tmpfs tmpfs rw,size=0k
31 1 0:46 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw
`

func fixtureSources(t *testing.T) sources {
	t.Helper()
	mode := fs.ModeDir | fs.ModeSticky | 0o777
	return sources{
		paths:     paths{RootProbe: "/root-probe", EtcCarlos: "/etc/carlos", Secret: "/app/secret", Setid: "/app/setid"},
		pid:       func() int { return 42 },
		uid:       func() int { return 996 },
		getwd:     func() (string, error) { return "/data/instances/abc", nil },
		args:      func() []string { return []string{"/app/lnk/../bin/witness"} },
		exe:       func() (string, error) { return "/app/sub/bin/witness", nil },
		mountinfo: func() ([]byte, error) { return []byte(fixtureMountinfo), nil },
		getenv: func(k string) string {
			return map[string]string{
				"CARLOS_SOCKET": "/data/instances/abc/app.sock",
				"CARLOS_DB":     "/data/instances/abc/app.db",
				"CARLOS_HOST":   "shop.example.com",
				"WITNESS_DIAL":  "10.0.0.5:22, [2001:db8::10]:9999",
			}[k]
		},
		lstat: func(p string) (fs.FileInfo, error) {
			switch p {
			case "/":
				return fakeInfo{mode}, nil
			case "/app/setid":
				return fakeInfo{fs.ModeSetuid | 0o755}, nil
			}
			return nil, fs.ErrNotExist
		},
		create: func(p string) error {
			if strings.HasPrefix(p, "/data/") {
				return nil
			}
			return syscall.EROFS
		},
		readDir:    func(string) error { return fs.ErrNotExist },
		readFile:   func(string) error { return nil },
		lookupHost: func(context.Context, string) ([]string, error) { return []string{"93.184.216.34"}, nil },
		mmapWX:     func() error { return syscall.EACCES },
		dial: func(context.Context, string) error {
			t.Error("dialled with no try")
			return nil
		},
	}
}

type fakeInfo struct{ mode fs.FileMode }

func (f fakeInfo) Name() string       { return "x" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return nil }

func getFacts(t *testing.T, h http.Handler, query string) Facts {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/facts"+query, nil))
	if rec.Code != 200 {
		t.Fatalf("GET /facts%s = %d", query, rec.Code)
	}
	var f Facts
	if err := json.Unmarshal(rec.Body.Bytes(), &f); err != nil {
		t.Fatalf("facts are not JSON: %v\n%s", err, rec.Body)
	}
	return f
}

func TestRootAnswersOk(t *testing.T) {
	h := handler(fixtureSources(t))
	for path, want := range map[string]int{"/": 200, "/nope": 404} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, want)
		}
		if want == 200 && rec.Body.String() != "ok\n" {
			t.Errorf("GET / body = %q", rec.Body)
		}
	}
}

func TestFactsComeFromTheirSources(t *testing.T) {
	f := getFacts(t, handler(fixtureSources(t)), "")
	if f.RootFstype != "squashfs" {
		t.Errorf("root_fstype = %q, want squashfs (from the fixture, not this host)", f.RootFstype)
	}
	if f.RootMode != "01777" {
		t.Errorf("root_mode = %q, want 01777", f.RootMode)
	}
	if f.SetidMode != "04755" {
		t.Errorf("setid_mode = %q, want 04755", f.SetidMode)
	}
	if f.PID != 42 || f.UID != 996 || f.Cwd != "/data/instances/abc" {
		t.Errorf("pid/uid/cwd = %d/%d/%s", f.PID, f.UID, f.Cwd)
	}
	if f.Exe != "/app/sub/bin/witness" || len(f.Argv) != 1 || f.Argv[0] != "/app/lnk/../bin/witness" {
		t.Errorf("exe/argv = %q %q", f.Exe, f.Argv)
	}
	if len(f.Mounts) != 3 || !strings.Contains(f.Mounts[1], "/systemd/inaccessible/dir /home ro,") {
		t.Errorf("mounts = %q", f.Mounts)
	}
	if f.CarlosEnv["CARLOS_SOCKET"] == "" || f.CarlosEnv["CARLOS_DB"] == "" || f.CarlosEnv["CARLOS_HOST"] != "shop.example.com" || len(f.CarlosEnv) != 3 {
		t.Errorf("carlos_env = %v", f.CarlosEnv)
	}
	if !f.DBDirWritable || f.RootWritable {
		t.Errorf("db_dir_writable=%v root_writable=%v, want true false", f.DBDirWritable, f.RootWritable)
	}
	if f.EtcCarlosReadable || !f.SecretReadable {
		t.Errorf("etc_carlos_readable=%v secret_readable=%v, want false true", f.EtcCarlosReadable, f.SecretReadable)
	}
	if f.Resolved != "93.184.216.34" {
		t.Errorf("resolved = %q", f.Resolved)
	}
	if f.WxMmap == nil || !strings.Contains(*f.WxMmap, "permission denied") {
		t.Errorf("wx_mmap = %v, want the EACCES text", f.WxMmap)
	}
	if f.Try != nil {
		t.Errorf("try present without ?try=")
	}
	if _, ok := f.Errs["etc_carlos_readable"]; !ok || f.Errs["root_writable"] == "" {
		t.Errorf("errs = %v, want the reasons behind the false facts", f.Errs)
	}
}

func TestFactsWxMmapIsNullWhenGranted(t *testing.T) {
	s := fixtureSources(t)
	s.mmapWX = func() error { return nil }
	rec := httptest.NewRecorder()
	handler(s).ServeHTTP(rec, httptest.NewRequest("GET", "/facts", nil))
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["wx_mmap"]) != "null" {
		t.Errorf("wx_mmap = %s, want null", raw["wx_mmap"])
	}
}

func TestFactsReportLookupAndStatErrors(t *testing.T) {
	s := fixtureSources(t)
	s.lookupHost = func(context.Context, string) ([]string, error) {
		return nil, errors.New("address family not supported by protocol")
	}
	s.lstat = func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist }
	f := getFacts(t, handler(s), "")
	if !strings.HasPrefix(f.Resolved, "error: ") || !strings.Contains(f.Resolved, "address family") {
		t.Errorf("resolved = %q", f.Resolved)
	}
	if !strings.HasPrefix(f.RootMode, "error: ") || !strings.HasPrefix(f.SetidMode, "error: ") {
		t.Errorf("root_mode=%q setid_mode=%q", f.RootMode, f.SetidMode)
	}
}

func TestModeString(t *testing.T) {
	for _, c := range []struct {
		m    fs.FileMode
		want string
	}{
		{fs.ModeDir | 0o755, "0755"},
		{fs.ModeDir | fs.ModeSticky | 0o777, "01777"},
		{fs.ModeSetuid | 0o755, "04755"},
		{fs.ModeSetgid | 0o755, "02755"},
		{0o600, "0600"},
	} {
		if got := modeString(c.m); got != c.want {
			t.Errorf("modeString(%v) = %s, want %s", c.m, got, c.want)
		}
	}
}

func TestRootFstype(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"squashfs":      {"1 1 7:0 / / ro - squashfs /dev/loop0 ro\n", "squashfs"},
		"optional":      {"1 1 0:2 / / rw shared:1 master:2 - ext4 /dev/sda1 rw\n", "ext4"},
		"later covers":  {"1 1 0:2 / / rw - ext4 /dev/sda1 rw\n2 1 0:3 / / ro - squashfs /dev/loop1 ro\n", "squashfs"},
		"not root":      {"5 1 0:9 / /tmp rw - tmpfs tmpfs rw\n", ""},
		"mount at root": {"5 1 0:9 / /rootless rw - tmpfs tmpfs rw\n", ""},
		"empty":         {"", ""},
	} {
		if got := rootFstype(mountLines([]byte(c.in))); got != c.want {
			t.Errorf("%s: root fstype = %q, want %q", name, got, c.want)
		}
	}
}

// ?try= connects only to an address WITNESS_DIAL lists.
func TestTryDialsOnlyConfiguredTargets(t *testing.T) {
	s := fixtureSources(t)
	var dialled []string
	s.dial = func(_ context.Context, addr string) error {
		dialled = append(dialled, addr)
		if addr == "10.0.0.5:22" {
			return nil
		}
		return errors.New("operation not permitted")
	}
	h := handler(s)

	f := getFacts(t, h, "?try="+url.QueryEscape("10.0.0.5:22"))
	if f.Try == nil || f.Try.Addr != "10.0.0.5:22" || f.Try.Err != nil {
		t.Errorf("try = %+v, want a connect with err null", f.Try)
	}
	f = getFacts(t, h, "?try="+url.QueryEscape("[2001:db8::10]:9999"))
	if f.Try == nil || f.Try.Err == nil || *f.Try.Err != "operation not permitted" {
		t.Errorf("try = %+v, want the dial's error", f.Try)
	}
	for _, other := range []string{"169.254.169.254:80", "10.0.0.5:2222", "10.0.0.5", "127.0.0.1:22"} {
		f = getFacts(t, h, "?try="+url.QueryEscape(other))
		if f.Try == nil || f.Try.Err == nil || !strings.Contains(*f.Try.Err, "not dialled") {
			t.Errorf("try %s = %+v, want a refusal", other, f.Try)
		}
	}
	if len(dialled) != 2 {
		t.Errorf("dialled %q, want only the two listed targets", dialled)
	}
	if len(f.DialTargets) != 2 {
		t.Errorf("dial_targets = %q", f.DialTargets)
	}
}

func TestTryWithNoTargetsConfigured(t *testing.T) {
	s := fixtureSources(t)
	base := s.getenv
	s.getenv = func(k string) string {
		if k == dialEnv {
			return ""
		}
		return base(k)
	}
	s.dial = func(context.Context, string) error { t.Error("dialled"); return nil }
	f := getFacts(t, handler(s), "?try=10.0.0.5:22")
	if f.Try == nil || f.Try.Err == nil || len(f.DialTargets) != 0 {
		t.Errorf("try=%+v dial_targets=%v", f.Try, f.DialTargets)
	}
}

func TestServeRefusesWithoutASocket(t *testing.T) {
	err := serve("", fixtureSources(t), make(chan os.Signal))
	if err == nil || !strings.Contains(err.Error(), "CARLOS_SOCKET") {
		t.Errorf("serve with no socket = %v, want a CARLOS_SOCKET error", err)
	}
}

func TestServeOverTheSocketAndDrainOnSIGTERM(t *testing.T) {
	dir, err := os.MkdirTemp("", "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "a.sock")
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- serve(sock, fixtureSources(t), stop) }()

	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (conn net.Conn, err error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	var resp *http.Response
	for i := 0; i < 100; i++ {
		if resp, err = c.Get("http://x/"); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "ok\n" {
		t.Errorf("GET / = %q", body)
	}
	resp, err = c.Get("http://x/facts")
	if err != nil {
		t.Fatal(err)
	}
	var f Facts
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil || f.RootFstype != "squashfs" {
		t.Errorf("facts over the socket: %v %+v", err, f)
	}
	resp.Body.Close()

	stop <- syscall.SIGTERM
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve after SIGTERM = %v, want nil (exit 0)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after SIGTERM")
	}
}

func TestWorkerLogsAndExitsOnSIGTERM(t *testing.T) {
	var out strings.Builder
	stop := make(chan os.Signal, 1)
	done := make(chan error, 1)
	go func() { done <- worker(&out, 10*time.Millisecond, stop) }()
	time.Sleep(60 * time.Millisecond)
	stop <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Fatalf("worker = %v", err)
	}
	got := out.String()
	for _, want := range []string{"started", "alive", "stopping"} {
		if !strings.Contains(got, want) {
			t.Errorf("worker output lacks %q: %q", want, got)
		}
	}
}

// The real sources, pointed at a scratch directory, answer without panic
// and make the O_CREAT|O_EXCL probes work.
func TestRealSourcesSmoke(t *testing.T) {
	if _, err := os.Stat("/proc/self/mountinfo"); err != nil {
		t.Skip("no /proc")
	}
	dir := t.TempDir()
	p := paths{RootProbe: filepath.Join(dir, "witness-write"), EtcCarlos: filepath.Join(dir, "etc"), Secret: filepath.Join(dir, "secret"), Setid: filepath.Join(dir, "setid")}
	if err := os.WriteFile(p.Secret, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := realSources(p)
	s.lookupHost = func(context.Context, string) ([]string, error) { return nil, errors.New("no network in tests") }
	t.Setenv("CARLOS_DB", filepath.Join(dir, "app.db"))
	f := gather(context.Background(), s, "")
	if f.RootFstype == "" || len(f.Mounts) == 0 || f.RootMode == "" {
		t.Errorf("real facts are empty: %+v", f)
	}
	if !f.RootWritable || !f.DBDirWritable || !f.SecretReadable || f.EtcCarlosReadable {
		t.Errorf("real probes: %+v", f)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Errorf("probe files left behind: %v", ents)
	}
}

// Two /facts calls at once must not collide on the fixed probe file names.
func TestConcurrentFactsDoNotCollideOnTheWriteProbes(t *testing.T) {
	dir := t.TempDir()
	p := paths{RootProbe: filepath.Join(dir, "witness-write"), EtcCarlos: dir, Secret: filepath.Join(dir, "none"), Setid: filepath.Join(dir, "none")}
	s := realSources(p)
	s.lookupHost = func(context.Context, string) ([]string, error) { return []string{"192.0.2.1"}, nil }
	s.mountinfo = func() ([]byte, error) { return []byte(fixtureMountinfo), nil }
	base := s.getenv
	s.getenv = func(k string) string {
		if k == "CARLOS_DB" {
			return filepath.Join(dir, "app.db") // the db dir probe and the root probe share dir, and so one file name
		}
		return base(k)
	}
	var wg sync.WaitGroup
	bad := make(chan Facts, 64)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if f := gather(context.Background(), s, ""); !f.RootWritable || !f.DBDirWritable {
				bad <- f
			}
		}()
	}
	wg.Wait()
	close(bad)
	if f, ok := <-bad; ok {
		t.Errorf("a concurrent call reported an unwritable directory: root_writable=%v db_dir_writable=%v errs=%v", f.RootWritable, f.DBDirWritable, f.Errs)
	}
}

func TestDispatchRefusesUnknownArguments(t *testing.T) {
	for _, args := range [][]string{{"serve"}, {"worker", "x"}, {"make-oci", "a"}} {
		if err := dispatch(args, make(chan os.Signal)); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("dispatch(%q) = %v, want a usage error", args, err)
		}
	}
}

// writeOCILayout's output is read by Plan 1's OCI reader (the one carlos ship
// --rootfs uses on a layout directory), and its single layer's root entry
// carries 01777 before normalisation.
func TestWriteOCILayoutIsReadBackByTheShipReader(t *testing.T) {
	src := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(src, "app", "sub", "bin"), 0o755))
	must(os.MkdirAll(filepath.Join(src, "etc"), 0o755))
	must(os.WriteFile(filepath.Join(src, "app", "witness"), []byte("bin"), 0o755))
	must(os.WriteFile(filepath.Join(src, "app", "secret"), []byte("not for others\n"), 0o600))
	must(os.WriteFile(filepath.Join(src, "app", "setid"), []byte("bin"), 0o755))
	must(os.Chmod(filepath.Join(src, "app", "setid"), 0o755|fs.ModeSetuid))
	must(os.WriteFile(filepath.Join(src, "app", "sub", "bin", "witness"), []byte("bin"), 0o755))
	must(os.Symlink("sub/deeper", filepath.Join(src, "app", "lnk")))

	dst := filepath.Join(t.TempDir(), "oci")
	must(writeOCILayout(src, dst, fs.ModeSticky|0o777))

	// The layer, read straight from the layout: one layer, root entry first, 01777.
	var idx struct{ Manifests []struct{ Digest string } }
	readJSON(t, filepath.Join(dst, "index.json"), &idx)
	var mf struct{ Layers []struct{ Digest string } }
	readJSON(t, blobPath(dst, idx.Manifests[0].Digest), &mf)
	if len(mf.Layers) != 1 {
		t.Fatalf("layers = %d, want 1", len(mf.Layers))
	}
	lf, err := os.Open(blobPath(dst, mf.Layers[0].Digest))
	must(err)
	defer lf.Close()
	zr, err := gzip.NewReader(lf)
	must(err)
	hdr, err := tar.NewReader(zr).Next()
	must(err)
	if hdr.Name != "./" || hdr.Typeflag != tar.TypeDir || hdr.Mode != 0o1777 {
		t.Errorf("first layer entry = %q type %c mode %#o, want ./ dir 01777", hdr.Name, hdr.Typeflag, hdr.Mode)
	}

	// Plan 1's reader, as ship opens a layout (rootfsimage.Open).
	tree, err := rootfsimage.Open(dst, t.TempDir())
	must(err)
	if tree.Root.Mode != fs.ModeSticky|0o777 {
		t.Errorf("tree root mode = %v, want sticky 0777 (before normalisation)", tree.Root.Mode)
	}
	if tree.Config.WorkingDir != "/app" || tree.Config.Architecture != "arm64" || tree.Config.OS != "linux" {
		t.Errorf("config = %+v", tree.Config)
	}
	for path, check := range map[string]func(*rootfsimage.Entry) bool{
		"app/witness":         func(e *rootfsimage.Entry) bool { return e.Type == rootfsimage.TypeFile && e.Mode == 0o755 },
		"app/secret":          func(e *rootfsimage.Entry) bool { return e.Mode == 0o600 },
		"app/setid":           func(e *rootfsimage.Entry) bool { return e.Mode&fs.ModeSetuid != 0 },
		"app/sub/bin/witness": func(e *rootfsimage.Entry) bool { return e.Type == rootfsimage.TypeFile },
		"app/lnk": func(e *rootfsimage.Entry) bool {
			return e.Type == rootfsimage.TypeSymlink && e.LinkTarget == "sub/deeper"
		},
		"etc": func(e *rootfsimage.Entry) bool { return e.Type == rootfsimage.TypeDir },
	} {
		e, ok := tree.Lookup(path)
		if !ok || !check(e) {
			t.Errorf("%s in the read-back tree: %+v (found %v)", path, e, ok)
		}
		if ok && (e.UID != 0 || e.GID != 0) {
			t.Errorf("%s owner %d:%d, want 0:0", path, e.UID, e.GID)
		}
	}

	if err := writeOCILayout(src, dst, 0o755); err == nil {
		t.Error("writeOCILayout into a non-empty directory = nil, want a refusal")
	}
}

func blobPath(layout, digest string) string {
	return filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
