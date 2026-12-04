//go:build unix

package schedule

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// signallingDeliverer is fakeDeliverer that also says, on sent, which host
// each delivery was for.
type signallingDeliverer struct {
	fakeDeliverer
	sent chan string
}

func (d *signallingDeliverer) Deliver(ctx context.Context, rt registry.Route, req *http.Request) (int, error) {
	st, err := d.fakeDeliverer.Deliver(ctx, rt, req)
	d.sent <- rt.Host
	return st, err
}

// unblockFIFO opens path for writing without blocking and closes it, so a
// reader still parked on the FIFO's open returns (at EOF).
func unblockFIFO(path string) {
	if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		w.Close()
	}
}

// Same family as hunt H2-M5: the token read opens the instance's own
// <host>.env, which the tenant can replace (a flat tenant runs as the
// agent's uid; a nested one owns its instance directory). A FIFO there is
// refused at once rather than parking the read until a writer appears.
func TestTokenReadRefusesAFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.example.com.env")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	t.Cleanup(func() { unblockFIFO(path) })
	token := TokenFromEnvPaths(func(host string) string { return filepath.Join(dir, host+".env") })
	done := make(chan error, 1)
	go func() {
		_, err := token("f.example.com")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the token read accepted a FIFO as an env file")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("the token read of %s blocked for 3s on a FIFO", path)
	}
}

// A <host>.env that is a symlink is refused, not followed: the token would
// otherwise come from whatever file the tenant pointed it at.
func TestTokenReadDoesNotFollowASymlink(t *testing.T) {
	dir := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "other.env")
	if err := os.WriteFile(elsewhere, []byte("CARLOS_ADMIN_TOKEN=planted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(dir, "s.example.com.env")); err != nil {
		t.Fatal(err)
	}
	token := TokenFromEnvPaths(func(host string) string { return filepath.Join(dir, host+".env") })
	if tok, err := token("s.example.com"); err == nil || tok == "planted" {
		t.Fatalf("the token read followed the symlink: %q, %v", tok, err)
	}
	// A regular file still reads.
	if err := os.WriteFile(filepath.Join(dir, "r.example.com.env"), []byte("CARLOS_ADMIN_TOKEN=tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := token("r.example.com"); err != nil || tok != "tok" {
		t.Fatalf("a regular env file: %q, %v", tok, err)
	}
}

// One tenant's refused env file must not stop the scheduler serving the
// others. The token read sits inside a host's slot and has no deadline of
// its own, so before the fix a FIFO at each of MaxParallelHosts tenants'
// env files held every slot for good and no other host was ever delivered.
// Now each is recorded as "no instance token" (a retry) and its slot comes
// back at once.
func TestARefusedEnvFileDoesNotStopTheOtherHosts(t *testing.T) {
	d := &signallingDeliverer{fakeDeliverer: fakeDeliverer{status: 204}, sent: make(chan string, 8)}
	reg, r := runnerFixture(t, d)
	dir := t.TempDir()
	r.Token = TokenFromEnvPaths(func(host string) string { return filepath.Join(dir, host+".env") })
	now := at("2026-08-23T13:07:00Z")
	r.Now = func() time.Time { return now }

	var fifos []string
	for i := 0; i < MaxParallelHosts; i++ {
		h := "fifo" + string(rune('a'+i)) + ".bab.oncarlos.com"
		fifos = append(fifos, h)
		if err := reg.Upsert(registry.Route{Host: h, Kind: "instance", Account: "bab", App: "app", Status: "ready"}); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, h+".env")
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		t.Cleanup(func() { unblockFIFO(p) })
		// Due first, so they take every slot before the good host.
		reg.UpsertTimer(registry.Timer{Host: h, Name: "j", Kind: KindSchedule, Spec: "every 1h0m0s", Path: "/j", NextAt: now.Unix() - 100 + int64(i)})
	}
	good := "good.bab.oncarlos.com"
	if err := reg.Upsert(registry.Route{Host: good, Kind: "instance", Account: "bab", App: "app", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, good+".env"), []byte("CARLOS_ADMIN_TOKEN=tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg.UpsertTimer(registry.Timer{Host: good, Name: "j", Kind: KindSchedule, Spec: "every 1h0m0s", Path: "/j", NextAt: now.Unix() - 10})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Tick(ctx); close(done) }()
	t.Cleanup(func() {
		// Release anything still parked so every goroutine ends before
		// the test does.
		cancel()
		for _, h := range fifos {
			unblockFIFO(filepath.Join(dir, h+".env"))
		}
		<-done
		r.wait()
	})

	select {
	case h := <-d.sent:
		if h != good {
			t.Fatalf("delivered to %s, want only %s", h, good)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("the good host was not delivered within 5s while %d tenants had a FIFO at their env file (fired %v)", len(fifos), d.firedHosts())
	}
	<-done
	r.wait()
	if tm, _ := reg.GetTimer(good, "j"); tm == nil || tm.LastStatus != "204" {
		t.Fatalf("good host row = %+v, want 204", tm)
	}
	for _, h := range fifos {
		tm, _ := reg.GetTimer(h, "j")
		if tm == nil || !strings.HasPrefix(tm.LastStatus, "no instance token: ") {
			t.Fatalf("%s: %+v, want a no-instance-token retry", h, tm)
		}
	}
	if n := d.firedHosts()[good]; n != 1 {
		t.Fatalf("good host delivered %d times, want 1", n)
	}
}
