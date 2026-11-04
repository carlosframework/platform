package activator

import (
	"errors"
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/replicas"
)

func TestSwapResultPreservesWrappedCause(t *testing.T) {
	cause := fmt.Errorf("acquire coordinator: %w", replicas.ErrConsoleUnreachable)
	for _, result := range []SwapResult{abandon(cause), failSwap(cause)} {
		if !errors.Is(result.Err, replicas.ErrConsoleUnreachable) || result.Reason != cause.Error() {
			t.Fatalf("lost diagnostic or wrapped cause: %+v", result)
		}
	}
	if result := abandon(errors.New(replicas.ErrConsoleUnreachable.Error())); errors.Is(result.Err, replicas.ErrConsoleUnreachable) {
		t.Fatal("diagnostic text was treated as the sentinel")
	}
}
