package main

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KarpelesLab/squashfs"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootfsimage"
)

// rootfsTestELF is a 64-byte little-endian ELF64 header for machine: enough
// for rootfsimage.CheckProgramsArch, which reads only the header.
func rootfsTestELF(machine elf.Machine) []byte {
	h := make([]byte, 64)
	copy(h, "\x7fELF")
	h[4], h[5], h[6] = 2, 1, 1 // 64-bit, little-endian, version 1
	binary.LittleEndian.PutUint16(h[16:], 2)
	binary.LittleEndian.PutUint16(h[18:], uint16(machine))
	return h
}

// rootfsRailsDir is a directory source shaped like a Rails app on arm64:
// rails/bin/rails and usr/bin/ruby are aarch64 programs, and
// rails/config/application.rb makes FillConsole see Rails. It returns the
// directory and a processes file whose web runs bin/rails from /rails.
func rootfsRailsDir(t *testing.T) (dir, procs string) {
	t.Helper()
	dir = t.TempDir()
	files := []struct {
		path string
		body []byte
		mode os.FileMode
	}{
		{"rails/bin/rails", rootfsTestELF(elf.EM_AARCH64), 0o755},
		{"rails/config/application.rb", []byte("module Shop; end\n"), 0o644},
		{"usr/bin/ruby", rootfsTestELF(elf.EM_AARCH64), 0o755},
	}
	for _, f := range files {
		p := filepath.Join(dir, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, f.body, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	procs = filepath.Join(t.TempDir(), "processes.json")
	if err := os.WriteFile(procs, []byte(`{"web": {"command": ["bin/rails", "server"], "working_dir": "/rails"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, procs
}

// rootfsStoredFiles is every regular file in a DirStore bucket.
func rootfsStoredFiles(t *testing.T, bucket string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(bucket, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// rootfsScratchLeft is every entry of dir named carlos-rootfs-*.
func rootfsScratchLeft(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "carlos-rootfs-") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestShipRootfsFlagRefusals(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, procs := rootfsRailsDir(t)
	caps := filepath.Join(t.TempDir(), "caps.json")
	if err := os.WriteFile(caps, []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"check without rootfs", []string{"-app", "shop", "--check"}, "--check works only with --rootfs"},
		{"hibernate without rootfs", []string{"-app", "shop", "--hibernate", "x"}, "--hibernate works only with --rootfs"},
		{"jit without rootfs", []string{"-app", "shop", "--jit", "x"}, "--jit works only with --rootfs"},
		{"processes without rootfs", []string{"-app", "shop", "--processes", procs, "x"}, "--processes works only with --rootfs"},
		{"rootfs with kind", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--kind", "static"}, "--rootfs cannot be combined with --kind"},
		{"rootfs with target", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--target", "linux-arm64"}, "--rootfs cannot be combined with --target"},
		{"rootfs with capabilities", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--capabilities", caps}, "--rootfs cannot be combined with --capabilities"},
		{"rootfs with program-change", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--program-change"}, "--rootfs cannot be combined with --program-change"},
		{"rootfs with mail", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--mail", "submit"}, "--rootfs cannot be combined with --mail"},
		{"rootfs with positional arguments", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "extra"}, "--rootfs takes the image or directory as its value, so leave the other arguments off"},
		{"rootfs without processes", []string{"-app", "shop", "--rootfs", dir}, "--rootfs needs --processes, a JSON file holding the release's processes"},
		{"rootfs without an app", []string{"--rootfs", dir, "--processes", procs}, "usage: carlos ship --app <a> --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit]"},
		// --assets meets the binary path's grammar before anything is built,
		// and --check, which ships nothing, refuses it rather than ignore it.
		{"rootfs with a bad asset folder", []string{"-app", "shop", "--rootfs", dir, "--processes", procs, "--assets", "/"}, eac4Text},
		{"check with assets", []string{"--rootfs", dir, "--processes", procs, "--check", "--assets", "/assets/"}, "--check ships nothing, so it cannot be combined with --assets"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := run(append([]string{"ship"}, c.args...)...)
			if err == nil {
				t.Fatalf("ship %v succeeded:\n%s", c.args, out)
			}
			if !strings.Contains(out, c.want) {
				t.Fatalf("ship %v does not say %q:\n%s", c.args, c.want, out)
			}
		})
	}
	if files := rootfsStoredFiles(t, bucket); len(files) != 0 {
		t.Errorf("refused ships stored %v", files)
	}

	out, _ := run("ship", "-h")
	if want := "let this rootfs release's processes run a JIT compiler, as Node, Bun, Deno, the JVM and Ruby's YJIT need. without it a box never lets memory be writable and executable at once"; !strings.Contains(out, want) {
		t.Errorf("ship -h does not give --jit's help:\n%s", out)
	}
}

func TestReadProcessesFileIsStrict(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	unknown := write("unknown.json", `{"web": {"command": ["serve"], "cwd": "/app"}}`)
	_, err := readProcessesFile(unknown)
	if want := "--processes " + unknown + ": malformed processes block. want the processes object: web, any workers, release and console"; err == nil || err.Error() != want {
		t.Errorf("unknown key: %v, want %q", err, want)
	}

	null := write("null.json", `null`)
	_, err = readProcessesFile(null)
	if want := "--processes " + null + ": processes: null. a rootfs release needs its processes, starting with web"; err == nil || err.Error() != want {
		t.Errorf("null: %v, want %q", err, want)
	}

	_, err = readProcessesFile(filepath.Join(dir, "missing.json"))
	if err == nil || !strings.HasPrefix(err.Error(), "--processes "+filepath.Join(dir, "missing.json")+": ") || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}

	valid := write("valid.json", `{"web": {"command": ["bin/rails", "server"], "working_dir": "/rails"}, "jobs": {"command": ["bin/jobs"]}}`)
	procs, err := readProcessesFile(valid)
	if err != nil {
		t.Fatalf("valid: %v", err)
	}
	if len(procs) != 2 || procs["web"].WorkingDir != "/rails" || procs["jobs"].Command[0] != "bin/jobs" {
		t.Errorf("valid decoded as %+v", procs)
	}
}

func TestShipRootfsDirectFromADirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, procs := rootfsRailsDir(t)

	out, err := run("ship", "-app", "shop", "-version", "0.1.0-1", "--rootfs", dir, "--processes", procs)
	if err != nil {
		t.Fatalf("ship --rootfs: %v\n%s", err, out)
	}
	if want := "filled in console: bin/rails console, because this looks like a Rails app. declare console in --processes to choose another"; !strings.Contains(out, want) {
		t.Errorf("ship does not say %q:\n%s", want, out)
	}
	if !strings.Contains(out, "built the rootfs image: ") || !strings.Contains(out, "shipped shop 0.1.0-1") {
		t.Errorf("ship output:\n%s", out)
	}

	st := release.NewDirStore(bucket)
	ctx := context.Background()
	m, err := release.GetManifest(ctx, st, release.OpsAccount, "shop", "0.1.0-1")
	if err != nil {
		t.Fatalf("manifest 0.1.0-1: %v", err)
	}
	if m.Kind != release.KindRootfs || m.JIT || m.Hibernate {
		t.Errorf("manifest kind %q, jit %v, hibernate %v", m.Kind, m.JIT, m.Hibernate)
	}
	art, ok := m.Artifacts[release.RootfsArtifactKey]
	if len(m.Artifacts) != 1 || !ok || art.File != release.RootfsArtifactFile {
		t.Fatalf("artifacts %+v", m.Artifacts)
	}
	console, ok := m.Processes[release.ProcessConsole]
	if !ok || strings.Join(console.Command, " ") != "bin/rails console" || console.WorkingDir != "/rails" {
		t.Errorf("console %+v (filled: %v)", console, ok)
	}
	if !strings.HasPrefix(m.BuiltBy, "carlos ") {
		t.Errorf("built by %q", m.BuiltBy)
	}

	out, err = run("ship", "-app", "shop", "-version", "0.1.0-2", "--rootfs", dir, "--processes", procs, "--jit")
	if err != nil {
		t.Fatalf("ship --rootfs --jit: %v\n%s", err, out)
	}
	m2, err := release.GetManifest(ctx, st, release.OpsAccount, "shop", "0.1.0-2")
	if err != nil {
		t.Fatalf("manifest 0.1.0-2: %v", err)
	}
	if !m2.JIT {
		t.Error("--jit did not reach the manifest")
	}

	img := filepath.Join(bucket, release.ArtifactKey(release.OpsAccount, "shop", "0.1.0-1", release.RootfsArtifactFile))
	f, err := os.Open(img)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		t.Fatalf("stored image: %v", err)
	}
	if fi.Size() != art.Size {
		t.Fatalf("stored image is %d bytes, the manifest says %d", fi.Size(), art.Size)
	}
	sb, err := squashfs.New(f)
	if err != nil {
		t.Fatalf("squashfs.New: %v", err)
	}
	want := append([]string{"rails/bin/rails", "rails/config/application.rb", "usr/bin/ruby"}, rootfsimage.MountPoints...)
	want = append(want, rootfsimage.MountFiles...)
	want = append(want, "etc/hosts")
	for _, p := range want {
		if _, err := fs.Stat(sb, p); err != nil {
			t.Errorf("image lacks %s: %v", p, err)
		}
	}
	if hosts, err := fs.ReadFile(sb, "etc/hosts"); err != nil || string(hosts) != rootfsimage.DefaultHosts {
		t.Errorf("etc/hosts in the image: %v, %q", err, hosts)
	}
	body, err := fs.ReadFile(sb, "rails/bin/rails")
	if err != nil || !bytes.Equal(body, rootfsTestELF(elf.EM_AARCH64)) {
		t.Errorf("rails/bin/rails in the image: %v, %q", err, body)
	}
}

func TestShipRootfsRefusesAnAmd64Directory(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, procs := rootfsRailsDir(t)
	if err := os.WriteFile(filepath.Join(dir, "usr/bin/ruby"), rootfsTestELF(elf.EM_X86_64), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := run("ship", "-app", "shop", "-version", "0.1.0-1", "--rootfs", dir, "--processes", procs)
	if err == nil {
		t.Fatalf("ship of an amd64 directory succeeded:\n%s", out)
	}
	if want := "usr/bin/ruby is a program built for linux/amd64, and boxes run linux/arm64. build the directory's programs for linux/arm64"; !strings.Contains(out, want) {
		t.Errorf("ship does not say %q:\n%s", want, out)
	}
	if files := rootfsStoredFiles(t, bucket); len(files) != 0 {
		t.Errorf("a refused ship stored %v", files)
	}
}

func TestShipRootfsRefusesAnOversizedImageBeforeShipping(t *testing.T) {
	old, oldOut := shipRootfsMaxBytes, stdout
	t.Cleanup(func() { shipRootfsMaxBytes, stdout = old, oldOut })
	shipRootfsMaxBytes = 1
	var out bytes.Buffer
	stdout = &out

	dir, procsFile := rootfsRailsDir(t)
	procs, err := readProcessesFile(procsFile)
	if err != nil {
		t.Fatal(err)
	}
	bucket := t.TempDir()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	err = shipRootfsRun(context.Background(), rootfsShipOpts{
		src: dir, procs: procs, app: "shop", ver: "0.1.0-1",
		st: release.NewDirStore(bucket), acctName: release.OpsAccount,
	})
	if err == nil || !strings.HasPrefix(err.Error(), "the rootfs image is ") ||
		!strings.HasSuffix(err.Error(), ", over the 2 GiB one release can carry. make the image smaller and ship again") {
		t.Fatalf("shipRootfsRun: %v, want the size refusal", err)
	}
	if !strings.Contains(out.String(), "built the rootfs image: ") {
		t.Errorf("the image was not built first:\n%s", out.String())
	}
	if _, err := release.GetManifest(context.Background(), release.NewDirStore(bucket), release.OpsAccount, "shop", "0.1.0-1"); err == nil {
		t.Error("an oversized image left a manifest")
	}
	if files := rootfsStoredFiles(t, bucket); len(files) != 0 {
		t.Errorf("an oversized image stored %v", files)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("scratch left behind: %v", left)
	}
}

func TestShipRootfsRemovesItsScratch(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, _ := versioningCLI(t)
	dir, procs := rootfsRailsDir(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	if out, err := run("ship", "-app", "shop", "-version", "0.1.0-1", "--rootfs", dir, "--processes", procs); err != nil {
		t.Fatalf("ship --rootfs: %v\n%s", err, out)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("a ship left its scratch: %v", left)
	}

	// A refusal after the scratch exists: a command the image does not have.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"web": {"command": ["bin/puma"], "working_dir": "/rails"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("ship", "-app", "shop", "-version", "0.1.0-2", "--rootfs", dir, "--processes", bad)
	if err == nil || !strings.Contains(out, "the web process runs bin/puma, which the image does not have") {
		t.Fatalf("ship with a missing command: %v\n%s", err, out)
	}
	if left := rootfsScratchLeft(t, tmp); len(left) != 0 {
		t.Errorf("a refused ship left its scratch: %v", left)
	}
}

// TestShipRootfsDirectCarriesAssetsAndBackfills: direct-mode ship --rootfs
// --assets writes the folders into the stored manifest and, as the binary
// path does, gives every instance record of the app without an asset
// generation one, keeping a generation already drawn (edge asset cache
// design §6). Real binary, real bucket.
func TestShipRootfsDirectCarriesAssetsAndBackfills(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, bucket := versioningCLI(t)
	dir, procs := rootfsRailsDir(t)
	st := release.NewDirStore(bucket)
	ctx := context.Background()
	putDirectAssetRecord(t, st, release.OpsAccount, "shop.example.com", "")
	putDirectAssetRecord(t, st, release.OpsAccount, "shop-2.example.com", "0123456789abcdef")

	out, err := run("ship", "-app", "shop", "-version", "0.1.0-1", "--rootfs", dir, "--processes", procs, "--assets", "/assets/")
	if err != nil {
		t.Fatalf("ship --rootfs --assets: %v\n%s", err, out)
	}
	m, err := release.GetManifest(ctx, st, release.OpsAccount, "shop", "0.1.0-1")
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	if m.Assets == nil || len(m.Assets.Paths) != 1 || m.Assets.Paths[0] != "/assets/" {
		t.Fatalf("stored assets %+v, want [/assets/]", m.Assets)
	}
	if got := directAssetGen(t, st, release.OpsAccount, "shop.example.com"); !directAssetGenRE.MatchString(got) {
		t.Fatalf("the record without a generation holds %q after the ship", got)
	}
	if got := directAssetGen(t, st, release.OpsAccount, "shop-2.example.com"); got != "0123456789abcdef" {
		t.Fatalf("a record with a generation was given %q", got)
	}
}
