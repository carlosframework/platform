package activator

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// #451: a systemctl that fails at shutdown said only "exit status 1"; its
// own reason (a lost D-Bus, say) is what tells the cause apart.
func TestUnitStateErrorCarriesStderr(t *testing.T) {
	_, err := exec.Command("sh", "-c", `echo "Failed to connect to bus: No such file or directory" >&2; exit 1`).Output()
	got := unitStateError(err)
	var ee *exec.ExitError
	if !strings.Contains(got.Error(), "Failed to connect to bus") || !errors.As(got, &ee) {
		t.Fatalf("%v", got)
	}

	_, err = exec.Command("sh", "-c", `head -c 1024 /dev/zero | tr '\0' q >&2; exit 1`).Output()
	if got := unitStateError(err).Error(); strings.Count(got, "q") != 200 {
		t.Fatalf("stderr not cut to 200 bytes: %d", strings.Count(got, "q"))
	}

	plain := errors.New("context deadline exceeded")
	if got := unitStateError(plain); got != plain {
		t.Fatalf("a non-exit error changed: %v", got)
	}
}
