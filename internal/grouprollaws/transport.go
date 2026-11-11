package grouprollaws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// outputCap is the script's 4 MiB bound on a provider answer (invoke reads
// 4 MiB + 1 and refuses more). It applies to success and error bodies alike.
const outputCap = 4 << 20

// bodyReadTimeout is the script's --cli-read-timeout 2: no read of a
// response body may wait longer for data.
var bodyReadTimeout = readTimeout

// errOutputTooLarge is a response body past outputCap. It is an error, never
// a truncated EOF, so a decoder cannot read a cut answer as a whole one.
var errOutputTooLarge = errors.New("grouprollaws: provider output over 4 MiB")

// readTimeoutError is a body read that waited past bodyReadTimeout.
type readTimeoutError struct{}

func (readTimeoutError) Error() string   { return "grouprollaws: response body read timed out" }
func (readTimeoutError) Timeout() bool   { return true }
func (readTimeoutError) Temporary() bool { return true }

// frozenClient is the service clients' HTTP client. It is not a
// BuildableClient, so no SDK defaults mode can replace its 2 s connect, TLS
// and header timeouts.
type frozenClient struct {
	next aws.HTTPClient
	// from is the BuildableClient the frozen client was built from (nil when
	// the client was not buildable); it records the timeouts in force.
	from *awshttp.BuildableClient
}

// freeze freezes a BuildableClient (Freeze: "prevent the SDK from applying
// DefaultMode configuration values to a buildable client").
func freeze(h aws.HTTPClient) aws.HTTPClient {
	switch c := h.(type) {
	case *frozenClient:
		return c
	case *awshttp.BuildableClient:
		return &frozenClient{next: c.Freeze(), from: c}
	}
	return &frozenClient{next: h}
}

func (c *frozenClient) Do(req *http.Request) (*http.Response, error) { return c.next.Do(req) }

// boundBodyID names the body-bounding middleware.
const boundBodyID = "grouprollaws.BoundBody"

// boundBodyOption is an aws.Config APIOption: every client built from the
// config, including the credential clients the SDK builds while loading
// (STS AssumeRole, SSO, SSO OIDC), reads its answers through it. It is a
// middleware, not an HTTP client wrapper, because the SDK applies a CA
// bundle (AWS_CA_BUNDLE, allow-listed) only to a BuildableClient.
func boundBodyOption(stack *middleware.Stack) error {
	if _, ok := stack.Deserialize.Get(boundBodyID); ok {
		return nil
	}
	// After: innermost in the deserialize step, so it reads the raw answer
	// before the operation's deserializer (success or error) sees it.
	return stack.Deserialize.Add(boundBody{}, middleware.After)
}

// boundBody reads the whole answer before the SDK decodes it, as the script
// read the CLI's whole output: a decoder that stops early (the XML decoders
// stop after the result element) must not leave an over-cap tail unseen.
// Each read waits at most 2 s for data, and more than 4 MiB is an error,
// never a truncated EOF.
type boundBody struct{}

func (boundBody) ID() string { return boundBodyID }

func (boundBody) HandleDeserialize(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (
	middleware.DeserializeOutput, middleware.Metadata, error) {
	out, md, err := next.HandleDeserialize(ctx, in)
	if err != nil {
		return out, md, err
	}
	resp, ok := out.RawResponse.(*smithyhttp.Response)
	if !ok || resp.Body == nil {
		return out, md, nil
	}
	body := &boundedBody{rc: resp.Body}
	data, err := io.ReadAll(body)
	body.Close()
	if err != nil {
		return out, md, err
	}
	resp.Body = &bufferedBody{Reader: bytes.NewReader(data), data: data}
	resp.ContentLength = int64(len(data))
	return out, md, nil
}

// bufferedBody is the whole bounded answer (a pointer, so bodies stay
// comparable; Fable P3-3): the operation's deserializer
// reads it, and a middleware outside boundBody can take its bytes without
// another read (TemplateData's captureBody).
type bufferedBody struct {
	*bytes.Reader
	data []byte
}

func (*bufferedBody) Close() error { return nil }

type boundedBody struct {
	rc       io.ReadCloser
	n        int64
	timedOut atomic.Bool
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.n > outputCap {
		return 0, errOutputTooLarge
	}
	if b.timedOut.Load() {
		return 0, readTimeoutError{}
	}
	// Read at most one byte past the cap, to tell "at the cap" from "over".
	if room := outputCap + 1 - b.n; int64(len(p)) > room {
		p = p[:room]
	}
	timer := time.AfterFunc(bodyReadTimeout, func() {
		b.timedOut.Store(true)
		b.rc.Close() // unblocks the pending Read
	})
	n, err := b.rc.Read(p)
	if !timer.Stop() && b.timedOut.Load() {
		return 0, readTimeoutError{}
	}
	b.n += int64(n)
	if b.n > outputCap {
		return 0, errOutputTooLarge
	}
	return n, err
}

func (b *boundedBody) Close() error { return b.rc.Close() }
