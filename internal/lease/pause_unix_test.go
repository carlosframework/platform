//go:build unix

package lease

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// pauseHelperEnv carries the fake store's URL to the child process
// TestPausedHolderDoesNotRenewOnResume re-executes this test binary as.
const pauseHelperEnv = "CARLOS_LEASE_PAUSE_HELPER"

// TestPausedHolderDoesNotRenewOnResume is G2 drill 2 in one test binary
// (2026-11-05): a holder whose process is SIGSTOPped past its renewal
// time, then sent SIGTERM and SIGCONT together (what systemd's stop does
// to a stopped unit), must not renew on resume. Before the fix the
// overdue ticker fired the moment the process ran again and the PUT
// pushed the lock's expiry a whole TTL past the outage bound.
//
// The holder runs in a child process so the kernel really stops it: no
// goroutine of the renewer can run while it is stopped, exactly as on the
// box. The fake S3 store lives in this process and records every renewal
// (If-Match PUT) with the time it landed.
func TestPausedHolderDoesNotRenewOnResume(t *testing.T) {
	if url := os.Getenv(pauseHelperEnv); url != "" {
		pausedHolderChild(url)
		return
	}
	var mu sync.Mutex
	var renewals []time.Time
	backend := &lockStore{beforePut: func(ctx context.Context, p *s3.PutObjectInput) error {
		if p.IfMatch != nil {
			mu.Lock()
			renewals = append(renewals, time.Now())
			mu.Unlock()
		}
		return nil
	}}
	srv := httptest.NewServer(backend)
	defer srv.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestPausedHolderDoesNotRenewOnResume$")
	cmd.Env = append(os.Environ(), pauseHelperEnv+"="+srv.URL)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	expect := func(prefix string) string {
		t.Helper()
		for {
			select {
			case l, ok := <-lines:
				if !ok {
					t.Fatalf("child exited before %q", prefix)
				}
				if strings.HasPrefix(l, prefix) {
					return l
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("timed out waiting for %q", prefix)
			}
		}
	}
	expect("held")
	renewalCount := func() int { mu.Lock(); defer mu.Unlock(); return len(renewals) }
	// Stop the holder just after a renewal, so its next one falls due
	// while it is stopped.
	for deadline := time.Now().Add(5 * time.Second); renewalCount() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("the holder never renewed before the pause")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	stoppedAt := time.Now()
	before := renewalCount()
	// pauseChildTTL/3 is the renewal interval: stopped for 1.5 of them,
	// the next renewal is overdue at resume while the lease is still valid
	// (well inside SafeUntil), which is drill 2's shape.
	time.Sleep(pauseChildTTL / 2)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	resumedAt := time.Now()
	if renewalCount() != before {
		t.Fatal("a renewal landed while the holder was stopped")
	}
	verdict := expect("verdict")
	// One full renewal interval after resume: long enough for an overdue
	// tick and the next scheduled one.
	time.Sleep(pauseChildTTL/3 + 100*time.Millisecond)
	mu.Lock()
	after := append([]time.Time(nil), renewals[before:]...)
	mu.Unlock()
	t.Logf("stopped %s; %s", resumedAt.Sub(stoppedAt).Round(time.Millisecond), verdict)
	if len(after) != 0 {
		t.Fatalf("the resumed holder renewed %d time(s), first %s after SIGCONT: a paused holder extended its lease", len(after), after[0].Sub(resumedAt).Round(time.Millisecond))
	}
	if !strings.Contains(verdict, "lost=true") || !strings.Contains(verdict, "paused=true") {
		t.Fatalf("the resumed holder did not stand down as paused: %s", verdict)
	}
}

// pauseChildTTL is short so the test runs in seconds; pauseChildLimit is
// the pause the child tolerates, well under the 0.5 TTL stop above.
const (
	pauseChildTTL   = 3 * time.Second
	pauseChildLimit = 400 * time.Millisecond
)

// pausedHolderChild is the child: it holds a lease through the production
// AcquireTTL against the parent's store, then reports what its handle
// says once SIGTERM arrives (delivered with the SIGCONT that resumes it).
func pausedHolderChild(url string) {
	os.Setenv("AWS_ACCESS_KEY_ID", "test-key")
	os.Setenv("AWS_SECRET_ACCESS_KEY", "test-secret")
	os.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	os.Setenv("CARLOS_S3_ENDPOINT", url)
	pauseLimitFor = func(time.Duration) time.Duration { return pauseChildLimit }
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	h, err := AcquireTTL(context.Background(), "test-bucket", "one.example", "test-region", pauseChildTTL)
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	fmt.Println("held")
	<-term
	// A shutdown takes a moment before it reaches the lease; the renewer
	// must already have stood down by then, without help from the signal.
	time.Sleep(50 * time.Millisecond)
	err = h.Err()
	lost := false
	select {
	case <-h.Lost():
		lost = true
	default:
	}
	fmt.Printf("verdict lost=%t paused=%t err=%v\n", lost, errors.Is(err, ErrPaused), err)
	// Stay up (as a draining edge would) until the parent kills us.
	time.Sleep(time.Minute)
}
