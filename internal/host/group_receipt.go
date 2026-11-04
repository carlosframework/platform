package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/awsregiongroup"
	"github.com/carlosframework/platform/internal/groupadmission"
	"os"
	"sync"
	"time"
)

const groupReceiptDir = "/data/carlos/group-admission"

var errGroupLaunch = errors.New("group_launch_unacknowledged")
var errGroupLaunchUnknown = errors.New("group_launch_outcome_unknown")
var errGroupLaunchExhausted = errors.New("group_launch_attempts_exhausted")
var errGroupLaunchReceipt = errors.New("group_launch_receipt_invalid")
var errGroupLaunchCancelled = errors.New("group_launch_cancelled")
var errGroupLaunchExpired = errors.New("group_launch_deadline_passed")

type groupReceiptBinding struct {
	Account  string `json:"account"`
	Region   string `json:"region"`
	Instance string `json:"instance"`
	Group    string `json:"group"`
	Hook     string `json:"hook"`
	Digest   string `json:"digest"`
}

func (b groupReceiptBinding) launch() groupadmission.Launch {
	return groupadmission.Launch{Group: b.Group, Hook: b.Hook, Instance: b.Instance}
}

type groupLaunchJournal struct {
	V        int                 `json:"v"`
	Binding  groupReceiptBinding `json:"binding"`
	BootID   string              `json:"boot_id"`
	Deadline int64               `json:"deadline"`
	Attempts int                 `json:"attempts"`
	Unknown  bool                `json:"unknown"`
	Next     int64               `json:"next"`
}
type groupLaunchReceipt struct {
	V            int                 `json:"v"`
	Binding      groupReceiptBinding `json:"binding"`
	Acknowledged bool                `json:"acknowledged"`
}

// This is agent-owned state. No root entry reads it or uses it as a permit.
type groupReceiptCompleter struct {
	eligible func() bool
	mu       sync.Mutex
	dir      string
	binding  groupReceiptBinding
	bootID   string
	complete groupadmission.Completer
	now      func() time.Time
	wait     func(context.Context, time.Duration) error
}

func (c *groupReceiptCompleter) Complete(ctx context.Context, l groupadmission.Launch) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if l != c.binding.launch() || c.complete == nil {
		return errGroupLaunch
	}
	return withGroupReceiptLock(c.dir, func() error { return c.completeLocked(ctx, l) })
}
func (c *groupReceiptCompleter) completeLocked(ctx context.Context, l groupadmission.Launch) error {
	var receipt groupLaunchReceipt
	err := readGroupReceiptFile(c.dir, "receipt.json", &receipt)
	if err == nil {
		if receipt.V != 1 || !receipt.Acknowledged || receipt.Binding != c.binding {
			return errGroupLaunchReceipt
		}
		return nil // Suppresses the original action only. Readiness still recurs.
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(errGroupLaunchReceipt, err)
	}
	var j groupLaunchJournal
	if err := readGroupReceiptFile(c.dir, "attempt.json", &j); err != nil {
		return errors.Join(errGroupLaunchReceipt, err)
	}
	if j.V != 1 || j.Binding != c.binding || j.BootID != c.bootID || j.Attempts < 0 || j.Attempts > 4 {
		return errGroupLaunchReceipt
	}
	if j.Unknown {
		return errGroupLaunchUnknown
	}
	for j.Attempts < 4 {
		now := c.now()
		if err := ctx.Err(); err != nil {
			return errors.Join(errGroupLaunchCancelled, err)
		}
		if !now.Before(time.Unix(j.Deadline, 0)) {
			return errGroupLaunchExpired
		}
		if pause := time.Unix(0, j.Next).Sub(now); pause > 0 {
			if err := c.wait(ctx, pause); err != nil {
				if ctx.Err() != nil {
					return errors.Join(errGroupLaunchCancelled, ctx.Err())
				}
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(errGroupLaunchCancelled, err)
		}
		if !c.now().Add(2 * time.Second).Before(time.Unix(j.Deadline, 0)) {
			return errGroupLaunchExpired
		}
		if c.eligible != nil && !c.eligible() {
			return errGroupLaunch
		}
		j.Attempts++
		j.Unknown = true
		if err := writeGroupReceiptFile(c.dir, "attempt.json", j); err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := c.complete.Complete(call, l)
		// A nil response after our deadline is not an acknowledgment.
		if err == nil {
			err = call.Err()
		}
		cancel()
		if err == nil {
			if err := writeGroupReceiptFile(c.dir, "receipt.json", groupLaunchReceipt{V: 1, Binding: c.binding, Acknowledged: true}); err != nil {
				return errors.Join(errGroupLaunchUnknown, err)
			}
			return nil
		}
		if !errors.Is(err, awsregiongroup.ErrRejected) {
			return errors.Join(errGroupLaunchUnknown, err)
		}
		j.Unknown = false
		j.Next = c.now().Add(time.Second * time.Duration(1<<uint(j.Attempts-1))).UnixNano()
		if e := writeGroupReceiptFile(c.dir, "attempt.json", j); e != nil {
			return e
		}
	}
	return errGroupLaunchExhausted
}
func groupLaunchWait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func decodeGroupReceipt(b []byte, out any) error {
	// Re-marshal equality is not required; unknown fields still refuse.
	return strictGroupJSON(b, out)
}

func groupLaunchFailureCode(err error) string {
	for _, code := range []error{errGroupLaunchUnknown, errGroupLaunchExhausted, errGroupLaunchReceipt, errGroupLaunchExpired, errGroupLaunchCancelled} {
		if errors.Is(err, code) {
			return code.Error()
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return errGroupLaunchCancelled.Error()
	}
	return "group_launch_unacknowledged"
}
