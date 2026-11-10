//go:build !(linux || darwin)

package grouprollaws

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/grouproll"
)

// pty is unsupported here: the session transport needs a Unix
// pseudo-terminal and process groups.
type pty struct{}

func openPTY() (*pty, error) { return nil, grouproll.Refusal{Key: "windows"} }

func (p *pty) close() {}

func (p *pty) run(context.Context, string, []string, []string, time.Time, func(string)) ([]byte, error) {
	return nil, grouproll.Refusal{Key: "windows"}
}

func runVersion(context.Context, string, []string, time.Duration) (string, error) {
	return "", grouproll.Refusal{Key: "windows"}
}
