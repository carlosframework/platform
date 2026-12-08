// Package vendor is the gateway's one seam to a model provider: the
// Vendor interface, and the plain HTTP adapter for an OpenAI-compatible
// chat-completions endpoint (spec §11: no SDK, so it lives in core).
//
// A vendor's own words never travel through this package's errors. A
// refusal keeps the status, the Retry-After and a checked param name; the
// body is drained and dropped. A transport failure keeps its cause for
// errors.Is, but its text is fixed, because Go's transport errors can
// quote the bytes a vendor sent.
package vendor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/carlosframework/platform/internal/inference/wire"
)

// Request is one upstream call: the body wire.(*Request).Upstream built,
// and whether it asks for an event stream.
type Request struct {
	Body   []byte
	Stream bool
}

// Response is a 2xx answer. Body is the vendor's, unread; the caller reads
// it (bounded by Send's ctx) and closes it. RequestID is the vendor's
// x-request-id when it is short printable ASCII, else "".
type Response struct {
	Body      io.ReadCloser
	RequestID string
}

// RefusedError is a non-2xx answer, which always arrives before any body
// byte. Status is the vendor's; RetryAfter its Retry-After (0 when absent
// or unreadable); Param the body's error.param when it is a plain field
// name. The body itself is drained and dropped, and Error() names only the
// status.
type RefusedError struct {
	Status     int
	RetryAfter time.Duration
	Param      string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("inference vendor: refused with status %d", e.Status)
}

// ErrUnreachable is every failure to get an answer: no usable key, a dial
// or TLS failure, a malformed response, or Send's ctx ending first (that
// error also matches ctx.Err() under errors.Is).
var ErrUnreachable = errors.New("inference vendor: unreachable")

// Vendor is a model provider.
type Vendor interface {
	// Caps is what the vendor takes beyond the common body (R11: plan 3's
	// key file supplies it).
	Caps() wire.Caps
	// Send makes one call. ctx bounds the whole exchange, the Response
	// body's reads included. The error is a *RefusedError or
	// ErrUnreachable.
	Send(ctx context.Context, req Request) (*Response, error)
}
