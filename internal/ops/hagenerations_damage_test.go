package ops

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/aws/smithy-go"
	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/lease"
)

// #1764 round 3 (Fable): verify names the recovery only for a failure that
// proves the folder damaged. A format failure a broken read explains, or a
// cancelled run, asks for a retry instead: that is the direction that would
// lose writes if it slipped.
func TestVerifyDamagedClassifiesFailures(t *testing.T) {
	read := &smithy.OperationError{ServiceID: "S3", OperationName: "GetObject", Err: errors.New("connection reset")}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"no L0", fmt.Errorf("verify: %w", lease.ErrGenerationNoL0), true},
		{"no plan to the newest L0", fmt.Errorf("restore: %w", litestream.ErrTxNotAvailable), true},
		{"check failed", fmt.Errorf("check: %w", lease.ErrCheckFailed), true},
		{"invalid LTX", fmt.Errorf("restore: %w", ltx.ErrInvalidFile), true},
		{"checksum mismatch", fmt.Errorf("restore: %w", ltx.ErrChecksumMismatch), true},
		{"invalid LTX after a broken read", errors.Join(fmt.Errorf("restore: %w", ltx.ErrInvalidFile), read), false},
		{"checksum after a broken read", errors.Join(fmt.Errorf("restore: %w", ltx.ErrChecksumMismatch), read), false},
		{"storage", fmt.Errorf("list: %w", read), false},
		{"cancelled", fmt.Errorf("restore stopped: %w", context.Canceled), false},
		{"unclassified", errors.New("something else"), false},
	} {
		if got := verifyDamaged(c.err); got != c.want {
			t.Errorf("%s: verifyDamaged(%v) = %v, want %v", c.name, c.err, got, c.want)
		}
	}
}
