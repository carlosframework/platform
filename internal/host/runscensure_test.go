package host

import (
	"context"
	"crypto/sha256"
	"fmt"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/release"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func runscTestPin(t *testing.T) (execsandbox.RunscPin, map[string][]byte) {
	t.Helper()
	pin, err := execsandbox.RunscFor("linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	data := map[string][]byte{}
	for i := range pin.Files {
		f := &pin.Files[i]
		data[f.Path] = []byte("test:" + f.Path)
		f.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data[f.Path]))
		if f.Path == "runsc" {
			pin.SHA256 = f.SHA256
		}
	}
	return pin, data
}
func TestRunscEnsure(t *testing.T) {
	if err := ensureRunsc(context.Background(), func(k string) string {
		if k == "CARLOS_EXEC_SANDBOX" {
			return "systemd"
		}
		return ""
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
	pin, data := runscTestPin(t)
	for _, bad := range []bool{false, true} {
		t.Run(fmt.Sprint(bad), func(t *testing.T) {
			root := t.TempDir()
			store := release.NewDirStore(t.TempDir())
			for _, m := range pin.Files {
				b := data[m.Path]
				if bad && m.Path == "runsc" {
					b = []byte("bad")
				}
				if _, err := store.Put(context.Background(), execsandbox.RunscObjectKey("linux-amd64", pin, m.Path), b, ""); err != nil {
					t.Fatal(err)
				}
			}
			err := installRunscSet(context.Background(), root, "linux-amd64", pin, store, func(string) error { return nil }, func(string, execsandbox.RunscPin) error { return nil })
			if (err != nil) != bad {
				t.Fatalf("%v", err)
			}
			entries, _ := os.ReadDir(root)
			if bad && len(entries) != 0 {
				t.Fatal("failed install left artifacts")
			}
			if !bad {
				for _, m := range pin.Files {
					p := filepath.Join(root, pin.SetID(), m.Path)
					b, e := os.ReadFile(p)
					st, _ := os.Stat(p)
					if e != nil || string(b) != string(data[m.Path]) || st.Mode().Perm() != 0755 {
						t.Fatalf("member %s: %v", p, e)
					}
				}
			}
		})
	}
}
func TestRunscGarbageCollection(t *testing.T) {
	for _, scenario := range []string{"free", "loaded", "job", "installed", "failure"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			old := strings.Repeat("a", 64)
			current := strings.Repeat("b", 64)
			os.Mkdir(filepath.Join(root, old), 0755)
			inventory := func(context.Context) ([]byte, error) {
				switch scenario {
				case "failure":
					return nil, fmt.Errorf("enumeration failed")
				case "free":
					return nil, nil
				default:
					return []byte(filepath.Join(root, old, "runsc")), nil
				}
			}
			if err := pruneRunscSets(context.Background(), root, current, inventory, func(string) error { return nil }); err != nil && scenario != "failure" {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(root, old))
			if os.IsNotExist(err) != (scenario == "free") {
				t.Fatalf("%s: %v", scenario, err)
			}
		})
	}
}

type interruptedRunscStore struct{ release.Store }

func (s interruptedRunscStore) Open(context.Context, string) (io.ReadCloser, string, error) {
	return io.NopCloser(&interruptedRunscReader{}), "", nil
}

type interruptedRunscReader struct{ sent bool }

func (r *interruptedRunscReader) Read(p []byte) (int, error) {
	if r.sent {
		return 0, io.ErrUnexpectedEOF
	}
	r.sent = true
	return copy(p, "partial"), nil
}

func TestRunscEnsureRetryAndPinChange(t *testing.T) {
	pin, data := runscTestPin(t)
	root := t.TempDir()
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	publish := func(pin execsandbox.RunscPin) {
		for _, m := range pin.Files {
			if _, err := store.Put(context.Background(), execsandbox.RunscObjectKey("linux-amd64", pin, m.Path), data[m.Path], ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(path string) error {
		st, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !st.IsDir() || st.Mode().Perm()&0022 != 0 {
			return fmt.Errorf("unsafe dir %s: %v", path, st.Mode())
		}
		return nil
	}
	verify := func(path string, pin execsandbox.RunscPin) error {
		for _, m := range pin.Files {
			b, err := os.ReadFile(filepath.Join(filepath.Dir(path), m.Path))
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(b)) != m.SHA256 {
				return fmt.Errorf("bad member")
			}
		}
		return nil
	}
	install := func(pin execsandbox.RunscPin, s release.Store) error {
		return installRunscSet(context.Background(), root, "linux-amd64", pin, s, check, verify)
	}
	publish(pin)
	if err := install(pin, interruptedRunscStore{store}); err == nil {
		t.Fatal("interrupted transfer installed")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatal("partial temp retained")
	}
	if err := install(pin, store); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, pin.SetID(), "runsc")
	os.WriteFile(target, []byte("bad old member"), 0755)
	if err := install(pin, interruptedRunscStore{store}); err == nil {
		t.Fatal("interrupted replacement succeeded")
	}
	if b, _ := os.ReadFile(target); string(b) != "bad old member" {
		t.Fatal("failed transfer altered installed set")
	}
	if err := install(pin, store); err != nil {
		t.Fatal(err)
	}
	if err := verify(target, pin); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{root, filepath.Dir(target), filepath.Join(filepath.Dir(target), "gvisor-bin")} {
		st, _ := os.Stat(dir)
		if st.Mode().Perm() != 0755 {
			t.Fatalf("directory mode %s %v", dir, st.Mode())
		}
	}
	oldID := pin.SetID()
	data["runsc"] = []byte("new runsc")
	pin.Files = append([]execsandbox.RunscFile(nil), pin.Files...)
	for i := range pin.Files {
		if pin.Files[i].Path == "runsc" {
			pin.Files[i].SHA256 = fmt.Sprintf("%x", sha256.Sum256(data["runsc"]))
			pin.SHA256 = pin.Files[i].SHA256
		}
	}
	publish(pin)
	if err := install(pin, store); err != nil {
		t.Fatal(err)
	}
	if oldID == pin.SetID() {
		t.Fatal("pin not changed")
	}
	if _, err := os.Stat(filepath.Join(root, oldID, "runsc")); err != nil {
		t.Fatal("old set removed before inventory")
	}
	if err := verify(filepath.Join(root, pin.SetID(), "runsc"), pin); err != nil {
		t.Fatal(err)
	}
}

func TestRunscRetryBackoff(t *testing.T) {
	started := make(chan struct{}, 1)
	finish := make(chan struct{})
	r := &runscReadiness{systemctl: func(context.Context, ...string) (string, error) { started <- struct{}{}; <-finish; return "", nil }}
	for _, delay := range []time.Duration{2, 4, 8, 16, 30, 30} {
		r.mu.Lock()
		r.next = time.Time{}
		r.mu.Unlock()
		r.retry()
		<-started
		r.retry()
		r.mu.Lock()
		got := r.delay
		active := r.running
		r.mu.Unlock()
		if got != delay*time.Second || !active {
			t.Fatalf("delay %s active=%v", got, active)
		}
		finish <- struct{}{}
		deadline := time.Now().Add(time.Second)
		for {
			r.mu.Lock()
			running := r.running
			r.mu.Unlock()
			if !running {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("retry did not finish")
			}
			time.Sleep(time.Millisecond)
		}
		r.retry()
		select {
		case <-started:
			t.Fatal("retried before backoff")
		default:
		}
	}
}

func TestRunscUnitsAndDirectories(t *testing.T) {
	raw, err := unitsFS.ReadFile("units/carlos-runsc.service")
	if err != nil {
		t.Fatal(err)
	}
	want := "[Unit]\nDescription=carlos pinned runsc installation\nBefore=carlos-instance-control.service\n[Service]\nType=oneshot\nUser=root\nGroup=root\nExecStart=/opt/carlos/carlos system runsc-ensure\nEnvironmentFile=-/etc/carlos/host.env\nTimeoutStartSec=120\nProtectSystem=strict\nReadWritePaths=-/opt/carlos/runsc\nProtectHome=yes\nPrivateDevices=yes\nNoNewPrivileges=yes\nRestrictAddressFamilies=AF_UNIX AF_INET AF_INET6\nUMask=0077\n"
	if string(raw) != want {
		t.Fatal("installer unit differs from contract")
	}
	control, err := unitsFS.ReadFile("units/" + claimControlUnit)
	if err != nil {
		t.Fatal(err)
	}
	for _, settings := range []claimUnitSettings{{}, {enabled: true, data: "/data", opt: "/opt/carlos"}} {
		rendered := string(claimUnitContent(claimControlUnit, control, settings))
		for _, line := range []string{"EnvironmentFile=-/etc/carlos/host.env\n", "Wants=carlos-runsc.service\n", "After=data-instances.mount run-carlos-instances.mount run-carlos-logs.mount carlos-runsc.service\n", "ReadWritePaths=-/var/lib/carlos/oci-rootfs\n"} {
			if strings.Count(rendered, line) != 1 {
				t.Fatalf("control lacks exactly one %q", line)
			}
		}
	}
	root := t.TempDir()
	opt := filepath.Join(root, "opt/carlos")
	if err := ensureSandboxDirectories(root, opt); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{filepath.Join(root, "var/lib/carlos/oci-rootfs"): 0700, filepath.Join(opt, "runsc"): 0755} {
		st, err := os.Lstat(path)
		if err != nil || !st.IsDir() || st.Mode().Perm() != mode {
			t.Fatalf("directory %s: %v", path, err)
		}
	}
	for _, name := range []string{"carlos-runsc.service", "carlos-instance-gvisor@.service", "carlos-instance-gvisor-probe.service", "carlos-demo-build-gvisor@.service"} {
		if !slices.Contains(systemUnitFiles, name) {
			t.Fatalf("repair missing %s", name)
		}
		if slices.Contains(ensureSystemArmed, name) {
			t.Fatalf("armed dormant unit %s", name)
		}
	}
}
