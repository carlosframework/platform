//go:build linux && rootrunner

package lease

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
)

// The root runner's role may Get and Put under this prefix and nothing
// else, so the witness's lock object is left in place (one small object
// per run, under the runner's own prefix).
const (
	witnessBucket = "carlos-dev-640012953448"
	witnessRegion = "eu-west-1"
	witnessChild  = "CARLOS_LEASE_PAUSE_WITNESS_PREFIX"
)

// TestRootPausedHolderStopWitness replays G2 drill 2 with production
// wiring: the production AcquireTTL at the production LeaseTTL and pause
// limit, against real S3, in a real systemd unit. The holder is SIGSTOPped
// right after it acquires, kept stopped past its first renewal (TTL/3)
// but well inside its safe deadline, and then stopped by `systemctl stop`,
// which sends SIGTERM and SIGCONT exactly as the box's shutdown did. The
// holder must not renew on resume: the lock object in S3 keeps the ETag
// and expiry its acquire wrote, and the holder's own journal says it gave
// the lease up as paused.
func TestRootPausedHolderStopWitness(t *testing.T) {
	if prefix := os.Getenv(witnessChild); prefix != "" {
		pausedWitnessChild(prefix)
		return
	}
	if os.Geteuid() != 0 {
		t.Fatal("the witness needs root (systemd-run)")
	}
	if pauseLimitFor(LeaseTTL) != pauseLimit || pauseLimit >= LeaseTTL/3 {
		t.Fatalf("production pause limit %s against renewal every %s: the witness assumes a limit shorter than the renewal interval", pauseLimitFor(LeaseTTL), LeaseTTL/3)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var b [6]byte
	rand.Read(b[:])
	run := hex.EncodeToString(b[:])
	prefix := "root-runner/lease-pause-witness/" + run
	unit := "carlos-lease-pause-witness-" + run
	ctx := context.Background()
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(witnessRegion))
	if err != nil {
		t.Fatal(err)
	}
	client := s3.NewFromConfig(cfg)
	readLock := func() (string, litestream.Lease) {
		t.Helper()
		out, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(witnessBucket), Key: aws.String(prefix + "/lock.json")})
		if err != nil {
			t.Fatalf("read the lock: %v", err)
		}
		defer out.Body.Close()
		raw, _ := io.ReadAll(out.Body)
		var l litestream.Lease
		if err := json.Unmarshal(raw, &l); err != nil {
			t.Fatalf("lock body %q: %v", raw, err)
		}
		return aws.ToString(out.ETag), l
	}

	start := exec.Command("systemd-run", "--unit="+unit, "--collect", "--quiet",
		"--setenv="+witnessChild+"="+prefix,
		self, "-test.run=^TestRootPausedHolderStopWitness$", "-test.v")
	if out, err := start.CombinedOutput(); err != nil {
		t.Fatalf("systemd-run: %v: %s", err, out)
	}
	defer exec.Command("systemctl", "kill", "--signal=SIGKILL", unit).Run()
	journal := func() string {
		out, _ := exec.Command("journalctl", "-u", unit, "-o", "cat", "--no-pager").CombinedOutput()
		return string(out)
	}
	waitFor := func(what string, limit time.Duration) {
		t.Helper()
		for deadline := time.Now().Add(limit); !strings.Contains(journal(), what); time.Sleep(200 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("no %q in the unit's journal:\n%s", what, journal())
			}
		}
	}
	waitFor("witness held", time.Minute)
	// Signal the unit's main process through systemd, never a PID read
	// back: a PID of 0 would stop this runner's own process group.
	if out, err := exec.Command("systemctl", "kill", "--kill-whom=main", "--signal=SIGSTOP", unit).CombinedOutput(); err != nil {
		t.Fatalf("SIGSTOP the unit: %v: %s", err, out)
	}
	if out, _ := exec.Command("systemctl", "show", "-P", "SubState", unit).Output(); strings.TrimSpace(string(out)) != "running" {
		t.Fatalf("the witness unit is %q, not running, after SIGSTOP", strings.TrimSpace(string(out)))
	}
	if st, _ := exec.Command("sh", "-c", "ps -o stat= -p \"$(systemctl show -P MainPID "+unit+")\"").Output(); !strings.HasPrefix(strings.TrimSpace(string(st)), "T") {
		t.Fatalf("the witness's main process is not stopped (ps stat %q)", strings.TrimSpace(string(st)))
	}
	stoppedAt := time.Now()
	etag0, lock0 := readLock()
	t.Logf("held: lock etag %s, expires %s; stopped at %s", etag0, lock0.ExpiresAt.UTC().Format(time.RFC3339Nano), stoppedAt.UTC().Format(time.RFC3339))
	// Past the first renewal (TTL/3 after the acquire), well inside the
	// safe deadline (TTL - margin): drill 2 was 112 s overdue.
	hold := LeaseTTL/3 + 60*time.Second
	time.Sleep(hold)
	if e, _ := readLock(); e != etag0 {
		t.Fatal("the lock changed while the holder was stopped")
	}
	stop := exec.Command("systemctl", "stop", unit)
	resumedAt := time.Now()
	if out, err := stop.CombinedOutput(); err != nil {
		t.Fatalf("systemctl stop: %v: %s", err, out)
	}
	t.Logf("systemctl stop returned after %s", time.Since(resumedAt).Round(time.Millisecond))
	j := journal()
	t.Logf("unit journal:\n%s", j)
	etag1, lock1 := readLock()
	if etag1 != etag0 || !lock1.ExpiresAt.Equal(lock0.ExpiresAt) {
		t.Fatalf("the resumed holder renewed: etag %s -> %s, expiry %s -> %s", etag0, etag1,
			lock0.ExpiresAt.UTC().Format(time.RFC3339Nano), lock1.ExpiresAt.UTC().Format(time.RFC3339Nano))
	}
	for _, want := range []string{
		"giving the lease up unrenewed",
		"witness SIGTERM",
		"witness verdict lost=true paused=true",
	} {
		if !strings.Contains(j, want) {
			t.Fatalf("the unit's journal has no %q", want)
		}
	}
	t.Logf("PASS: stopped %s (renewal due after %s, pause limit %s); no renewal after SIGTERM+SIGCONT; lock expiry unchanged at %s",
		resumedAt.Sub(stoppedAt).Round(time.Second), LeaseTTL/3, pauseLimit, lock1.ExpiresAt.UTC().Format(time.RFC3339Nano))
}

// pausedWitnessChild holds the lease in the unit and reports, on SIGTERM,
// what its handle says. It never releases: the parent reads the lock the
// stop left behind.
func pausedWitnessChild(prefix string) {
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	h, err := Acquire(context.Background(), witnessBucket, prefix, witnessRegion)
	if err != nil {
		fmt.Println("witness acquire failed:", err)
		os.Exit(1)
	}
	fmt.Println("witness held")
	<-term
	fmt.Println("witness SIGTERM")
	// The edge's shutdown takes this long and more before it reaches a
	// lease; the renewer must already have stood down.
	time.Sleep(2 * time.Second)
	err = h.Err()
	lost := false
	select {
	case <-h.Lost():
		lost = true
	default:
	}
	fmt.Printf("witness verdict lost=%t paused=%t err=%v\n", lost, errors.Is(err, ErrPaused), err)
	os.Exit(0)
}

// TestRootRenewalAgainstRealS3 checks renewLease, the renewer's own
// conditional write, against real S3: a short-TTL lease renews (the ETag
// moves, the expiry moves forward by the renewals) and stays healthy, and
// a renewal against a stale ETag is refused as not held.
func TestRootRenewalAgainstRealS3(t *testing.T) {
	var b [6]byte
	rand.Read(b[:])
	prefix := "root-runner/lease-renew-witness/" + hex.EncodeToString(b[:])
	ctx := context.Background()
	ttl := 30 * time.Second
	h, err := AcquireTTL(ctx, witnessBucket, prefix, witnessRegion, ttl)
	if err != nil {
		t.Fatal(err)
	}
	// The renewer is stopped on every path (stop is idempotent): no
	// background writes outlive the test.
	t.Cleanup(func() { h.rn.stop() })
	cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(witnessRegion))
	if err != nil {
		t.Fatal(err)
	}
	client := s3.NewFromConfig(cfg)
	read := func() (string, litestream.Lease) {
		t.Helper()
		out, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(witnessBucket), Key: aws.String(prefix + "/lock.json")})
		if err != nil {
			t.Fatal(err)
		}
		defer out.Body.Close()
		raw, _ := io.ReadAll(out.Body)
		var l litestream.Lease
		if err := json.Unmarshal(raw, &l); err != nil {
			t.Fatal(err)
		}
		return aws.ToString(out.ETag), l
	}
	etag0, l0 := read()
	time.Sleep(ttl/3*2 + 3*time.Second) // two renewals
	if err := h.Err(); err != nil {
		t.Fatalf("renewing holder unhealthy: %v", err)
	}
	etag1, l1 := read()
	if etag1 == etag0 || !l1.ExpiresAt.After(l0.ExpiresAt.Add(ttl/2)) || l1.Generation != l0.Generation || l1.Owner != l0.Owner {
		t.Fatalf("no renewal landed: %s %+v -> %s %+v", etag0, l0, etag1, l1)
	}
	// Stop and join the renewer before the stale write, so no ordinary
	// renewal can change the lock under the assertion below; take the
	// baseline after it has stopped.
	h.rn.stop()
	etag1, _ = read()
	stale := &litestream.Lease{Generation: l0.Generation, ETag: etag0, Owner: l0.Owner}
	if _, _, err := renewLease(ctx, h.rn.client, h.leaser, stale, "", 0, time.Now().Add(ttl), nil); !errors.Is(err, litestream.ErrLeaseNotHeld) {
		t.Fatalf("a renewal on a stale ETag: %v, want ErrLeaseNotHeld", err)
	}
	if e, _ := read(); e != etag1 {
		t.Fatal("the stale renewal changed the lock")
	}
	t.Logf("PASS: renewed %s -> %s, expiry %s -> %s; stale ETag refused", etag0, etag1, l0.ExpiresAt.UTC().Format(time.RFC3339Nano), l1.ExpiresAt.UTC().Format(time.RFC3339Nano))
	// Release needs DeleteObject, which the runner's role lacks; with the
	// renewer stopped the lock lapses in 30 s under the runner's own prefix.
}
