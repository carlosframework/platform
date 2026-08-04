// Package summarise turns REDACTED prompts and REDACTED assistant text into
// the one-line summaries the registry publishes (spec §8). Nothing
// unredacted ever leaves this machine: the redactor runs before this package
// is called, and everything this package returns is re-passed through the
// redactor before it is written — once here, defensively, over whatever the
// model returned, and again by the caller before it is persisted (§5.2's
// "cached material re-passes" applies at every hop, not just the last one).
package summarise

import (
	"context"

	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
)

// Model is spec §8's model, by its bare current id — no date suffix.
const Model = "claude-haiku-4-5"

const (
	Endpoint        = "https://api.anthropic.com/v1/messages"
	APIVersion      = "2023-06-01"
	MaxSessionChars = 90
	MaxGistChars    = 80
	GistBatch       = 12 // replies per call, matching Eleven's batching
	Concurrency     = 4
	SummaryTokens   = 120
	GistTokens      = 800
	PromptWindow    = 8000 // chars of prompts handed to one session summary
	MaxRetries      = 3
)

// Summariser is the seam. A nil Summariser IS the no-key path: the caller
// falls back to first-line text and the build succeeds. `carlos` must build
// and run with no key, on a box, forever.
type Summariser interface {
	Session(ctx context.Context, prompts []string) (string, error)
	Gists(ctx context.Context, replies []string) ([]string, error)
}

// Haiku structurally satisfies Summariser — a compile-time proof that this
// package's own client can stand in for its own seam. Task 8 additionally
// binds it to internal/ledger/prompts.Summariser.
var _ Summariser = (*Haiku)(nil)

// baseRedactor is this package's own defence-in-depth re-redaction pass: no
// personal budget, no CLAUDE.local.md sentinels, just today's mechanical
// chain (§6.2). It cannot fail — an empty PersonalBudget and a nil sentinel
// list never trip redact.New's validation — so the error is asserted away
// once, here, rather than threaded through every call site.
var baseRedactor = mustBaseRedactor()

func mustBaseRedactor() *redact.Redactor {
	r, err := redact.New(redact.PersonalBudget{}, nil)
	if err != nil {
		panic("summarise: building the base redactor: " + err.Error())
	}
	return r
}
