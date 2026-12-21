package edge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Only the candidate needs the queue signal. The baseline uses the same
// fixture and child test, without this driver.
func init() { onRestartQueue = func(e *Edge, notify func()) { e.queueEntered = notify } }

type restartProcess struct {
	cmd     *exec.Cmd
	events  *os.File
	control io.WriteCloser
	output  bytes.Buffer
}

func restartSocket(t *testing.T) *net.TCPListener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.(*net.TCPListener)
}

func (p *restartProcess) expect(t *testing.T, event string, n int) {
	t.Helper()
	if err := p.events.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, n)
	got, err := io.ReadFull(p.events, b)
	if err != nil || string(b) != strings.Repeat(event, n) {
		t.Fatalf("expected %d %q events, got %q: %v", n, event, b[:got], err)
	}
}

func (p *restartProcess) stop(t *testing.T) {
	t.Helper()
	if p.cmd.ProcessState != nil {
		return
	}
	p.control.Close()
	p.cmd.Process.Signal(syscall.SIGTERM)
	err := p.cmd.Wait()
	p.events.Close()
	if err != nil {
		t.Errorf("%s: %v\n%s", p.cmd.Path, err, p.output.String())
	}
}

type restartRun struct {
	store, port, app, base string
}

func (s restartRun) start(t *testing.T, box string, listener *net.TCPListener, updated bool) *restartProcess {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	setting := "on"
	if !updated {
		setting = "off"
		if s.base != "" {
			binary = s.base
		}
	}
	file, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestRestartForwardsChild$", "-test.timeout=80s")
	p := &restartProcess{cmd: cmd, events: reader}
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"CARLOS_RESTART_CHILD=1", "GOMAXPROCS=2", "HOME=" + cmd.Dir, "TMPDIR=" + cmd.Dir,
		"CARLOS_BACKHAUL_QUEUE=" + setting, "CARLOS_BACKHAUL_FAIR_SHARE=observe", "CARLOS_RATE_LIMIT=observe",
		"TEST_APP=" + s.app, "TEST_BOX=" + box, "TEST_PORT=" + s.port, "TEST_STORE=" + s.store}
	cmd.ExtraFiles = []*os.File{file, writer}
	cmd.Stdout, cmd.Stderr = &p.output, &p.output
	p.control, err = cmd.StdinPipe()
	if err != nil {
		reader.Close()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		reader.Close()
		p.control.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { p.stop(t) })
	writer.Close()
	p.expect(t, "R", 1)
	return p
}

func (p *restartProcess) arm(t *testing.T) {
	t.Helper()
	if _, err := io.WriteString(p.control, "1"); err != nil {
		t.Fatal(err)
	}
}

func restartRead(ctx context.Context, addr, path string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+path, nil)
	if err != nil {
		return err
	}
	req.Host = "example.com"
	req.Close = true
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode == 200 && string(body) == path {
		return nil
	}
	if resp.StatusCode == 503 && resp.Header.Get("X-Carlos-Answer") == "backhaul-busy" && resp.Header.Get("Retry-After") == "2" {
		return errRestartBusy
	}
	return fmt.Errorf("%s: %s %q", path, resp.Status, body)
}

var errRestartBusy = errors.New("sender refused at capacity")

// CARLOS_RESTART_TEST=1 go test ./internal/edge -run '^TestRestartForwardsProcesses$' -count=1 -v
// Without CARLOS_RESTART_BASE_TEST this compares queue-off with queue-on.
// To compare the pre-queue base and this branch on Linux, from the repo root:
//
//	d=$(mktemp -d "$HOME/.cache/queue.XXXXXX")
//	git worktree add --detach "$d/base" d566b3da9
//	for name in fixture child; do
//	  file=internal/edge/restart_forwards_${name}_linux_test.go
//	  cp "$file" "$d/base/$file"
//	done
//	(cd "$d/base" && TMPDIR="$d" go test -c -o "$d/old.test" ./internal/edge)
//	TMPDIR="$d" CARLOS_RESTART_BASE_TEST="$d/old.test" CARLOS_RESTART_TEST=1 go test -count=1 -v -run '^TestRestartForwardsProcesses$' ./internal/edge
//	rm "$d/base/internal/edge/restart_forwards_fixture_linux_test.go" "$d/base/internal/edge/restart_forwards_child_linux_test.go"
//	git worktree remove "$d/base"
//	rm "$d/old.test"
//	rmdir "$d"
func TestRestartForwardsProcesses(t *testing.T) {
	if os.Getenv("CARLOS_RESTART_TEST") != "1" {
		t.Skip("set CARLOS_RESTART_TEST=1 for the two-sender restart test")
	}
	base := os.Getenv("CARLOS_RESTART_BASE_TEST")
	if base != "" && !filepath.IsAbs(base) {
		t.Fatal("supply the absolute path to the baseline edge test binary")
	}
	for updated := 0; updated <= 2; updated++ {
		t.Run(fmt.Sprintf("%d-updated", updated), func(t *testing.T) {
			dir := t.TempDir()
			store := release.NewDirStore(dir)
			if err := mintMeshKey(t.Context(), store); err != nil {
				t.Fatal(err)
			}
			putJSON(t, store, "control/edges/home.json", `{"v":1,"box":"home","eip":"127.0.0.1","hosts":{"example.com":{"role":"home","account":"abc","app":"shop"}}}`)
			var seen sync.Map
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, dup := seen.LoadOrStore(r.URL.Path, true); dup {
					t.Errorf("duplicate delivery: %s", r.URL.Path)
				}
				io.WriteString(w, r.URL.Path)
			}))
			t.Cleanup(app.Close)
			home := restartSocket(t)
			run := restartRun{dir, fmt.Sprint(home.Addr().(*net.TCPAddr).Port), app.Listener.Addr().String(), base}
			var senders [2]*restartProcess
			var addresses [2]string
			for i, box := range []string{"sendera", "senderb"} {
				l := restartSocket(t)
				addresses[i] = l.Addr().String()
				senders[i] = run.start(t, box, l, i < updated)
			}
			receiver := run.start(t, "home", home, false)
			receiver.arm(t)
			for i, direction := range []string{"upgrade", "rollback"} {
				ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
				defer cancel()
				if err := restartRead(ctx, addresses[0], "/warm-"+direction); err != nil {
					t.Fatal(err)
				}
				receiver.expect(t, "I", 1)
				receiver.stop(t)
				receiver = run.start(t, "home", home, i == 0)
				// Keep the new activator closed until every slot is occupied
				// and every extra read has either queued or been refused.
				wave := func(from, to int) <-chan error {
					results := make(chan error, (to-from)*2)
					for j, addr := range addresses {
						for k := from; k < to; k++ {
							path := fmt.Sprintf("/%s/%d/%d", direction, j, k)
							go func() { results <- restartRead(ctx, addr, path) }()
						}
					}
					return results
				}
				active := wave(0, 64)
				receiver.expect(t, "I", 128)
				overflow := wave(64, 96)
				for _, sender := range senders[:updated] {
					sender.expect(t, "Q", 32)
				}
				refused := 32 * (2 - updated)
				for range refused {
					if err := <-overflow; !errors.Is(err, errRestartBusy) {
						t.Fatalf("expected busy, got %v", err)
					}
				}
				<-time.After(3 * time.Second)
				receiver.arm(t)
				for range 128 {
					if err := <-active; err != nil {
						t.Fatal(err)
					}
				}
				for range 64 - refused {
					if err := <-overflow; err != nil {
						t.Fatal(err)
					}
				}
				receiver.expect(t, "I", 64-refused)
				t.Logf("%s: %d completed, %d refused", direction, 192-refused, refused)
			}
			receiver.stop(t)
			for _, sender := range senders {
				sender.stop(t)
			}
		})
	}
}
