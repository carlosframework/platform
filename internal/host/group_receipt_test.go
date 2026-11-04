package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/awsregiongroup"
	"github.com/carlosframework/platform/internal/groupadmission"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type groupCompleteFunc func(context.Context, groupadmission.Launch) error

func (f groupCompleteFunc) Complete(c context.Context, l groupadmission.Launch) error { return f(c, l) }
func groupLaunchFixture(t *testing.T, call groupCompleteFunc) *groupReceiptCompleter {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	b := groupReceiptBinding{Account: "123456789012", Region: "eu-west-1", Instance: "i-0123456789abcdef0", Group: "dev-ie", Hook: "carlos-initial-launch", Digest: "digest"}
	j := groupLaunchJournal{V: 1, Binding: b, BootID: "boot", Deadline: time.Now().Add(time.Minute).Unix()}
	if err := writeGroupReceiptFile(dir, "attempt.json", j); err != nil {
		t.Fatal(err)
	}
	return &groupReceiptCompleter{dir: dir, binding: b, bootID: "boot", complete: call, now: time.Now, wait: func(context.Context, time.Duration) error { return nil }}
}
func TestGroupAdmissionReceiptCrash(t *testing.T) {
	for _, mode := range []string{"success", "lost", "persist", "rejected", "absent", "corrupt", "identity", "boot"} {
		t.Run(mode, func(t *testing.T) {
			var n atomic.Int32
			c := groupLaunchFixture(t, func(context.Context, groupadmission.Launch) error {
				n.Add(1)
				switch mode {
				case "lost":
					return errors.New("response lost")
				case "rejected":
					return awsregiongroup.ErrRejected
				}
				return nil
			})
			// The persistence case creates a directory at the receipt leaf after the call.
			if mode == "persist" {
				c.complete = groupCompleteFunc(func(context.Context, groupadmission.Launch) error {
					n.Add(1)
					return os.Mkdir(filepath.Join(c.dir, "receipt.json"), 0700)
				})
			}
			switch mode {
			case "absent":
				os.Remove(filepath.Join(c.dir, "attempt.json"))
			case "corrupt":
				os.WriteFile(filepath.Join(c.dir, "attempt.json"), []byte("bad"), 0600)
			case "identity":
				c.binding.Instance = "other"
			case "boot":
				c.bootID = "other"
			}
			err := c.Complete(t.Context(), c.binding.launch())
			if (err == nil) != (mode == "success") {
				t.Fatal(mode, err)
			}
			// A new wrapper cannot reset attempts or resolve an ambiguous result.
			again := &groupReceiptCompleter{dir: c.dir, binding: c.binding, bootID: c.bootID, complete: c.complete, now: c.now, wait: c.wait}
			err = again.Complete(t.Context(), c.binding.launch())
			want := int32(1)
			if mode == "rejected" {
				want = 4
			}
			if mode == "absent" || mode == "corrupt" || mode == "identity" || mode == "boot" {
				want = 0
			}
			if n.Load() != want || (err == nil) != (mode == "success") {
				t.Fatalf("calls=%d want=%d err=%v", n.Load(), want, err)
			}
		})
	}
}

func TestGroupReceiptReuse(t *testing.T) {
	for _, field := range []string{"account", "region", "iid", "group", "hook", "digest"} {
		t.Run(field, func(t *testing.T) {
			calls := 0
			c := groupLaunchFixture(t, func(context.Context, groupadmission.Launch) error { calls++; return nil })
			if err := c.Complete(t.Context(), c.binding.launch()); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "account":
				c.binding.Account = "other"
			case "region":
				c.binding.Region = "other"
			case "iid":
				c.binding.Instance = "other"
			case "group":
				c.binding.Group = "other"
			case "hook":
				c.binding.Hook = "other"
			case "digest":
				c.binding.Digest = "other"
			}
			if c.Complete(t.Context(), c.binding.launch()) == nil || calls != 1 {
				t.Fatal("foreign receipt reused")
			}
		})
	}
}

func TestGroupLaunchCancellation(t *testing.T) {
	for _, phase := range []string{"before", "backoff", "in-flight", "expired"} {
		t.Run(phase, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := groupLaunchFixture(t, func(context.Context, groupadmission.Launch) error {
				calls++
				if phase == "in-flight" {
					cancel()
					return ctx.Err()
				}
				return nil
			})
			var j groupLaunchJournal
			if err := readGroupReceiptFile(c.dir, "attempt.json", &j); err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "before":
				cancel()
			case "backoff":
				j.Next = time.Now().Add(time.Minute).UnixNano()
				c.wait = func(context.Context, time.Duration) error { cancel(); return ctx.Err() }
			case "expired":
				j.Deadline = time.Now().Add(-time.Second).Unix()
			}
			if err := writeGroupReceiptFile(c.dir, "attempt.json", j); err != nil {
				t.Fatal(err)
			}
			err := c.Complete(ctx, c.binding.launch())
			want, wantCalls := "group_launch_cancelled", 0
			if phase == "expired" {
				want = "group_launch_deadline_passed"
			}
			if phase == "in-flight" {
				want, wantCalls = "group_launch_outcome_unknown", 1
			}
			if groupLaunchFailureCode(err) != want || calls != wantCalls {
				t.Fatalf("reason=%s calls=%d want %s/%d err=%v", groupLaunchFailureCode(err), calls, want, wantCalls, err)
			}
			if phase == "before" || phase == "backoff" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("lost cancellation: %v", err)
				}
			}
		})
	}
}
