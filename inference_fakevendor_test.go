package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
)

// TestInferenceFakeVendorRefuses: bare or with a stray word the command
// prints its usage and exits 2; an address that is not loopback is
// refused before anything binds, with the fake vendor's own refusal.
func TestInferenceFakeVendorRefuses(t *testing.T) {
	for _, args := range [][]string{nil, {"-listen", ""}, {"-listen", "127.0.0.1:0", "extra"}} {
		err := runInferenceFakeVendor(args)
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 2 {
			t.Errorf("%q: %v, want exit 2", args, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:9911", ":9911", "localhost:9911", "100.64.0.1:9911"} {
		err := runInferenceFakeVendor([]string{"-listen", addr})
		if err == nil || err.Error() != fmt.Sprintf(fakevendor.MsgNotLoopback, addr) {
			t.Errorf("-listen %s: %v, want the loopback refusal", addr, err)
		}
	}
}
