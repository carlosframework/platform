package dbdoor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/replicagen"
)

// genBinding is the generation one Client's read is bound to (spec
// 2026-11-12 §6.1). It starts unbound; the first listing that names a
// generation binds it (a 200's ListResponse.Generation, or a 409's
// GenerationBody.Generation), and every later list and GET sends it as
// gen, so a head.json that moves mid-read cannot move the read. A console
// from before generations names none, and the client stays unbound, on
// today's protocol byte for byte.
type genBinding struct {
	mu  sync.Mutex
	gen string // "" until a listing names one
	// at is the as-of time an unbound listing sends (zero: the newest), so
	// the door resolves the generation that was current then (§6.2).
	at time.Time
	// gone is set when the door answered that the bound generation was
	// retired; restoreAt reads and clears it.
	gone bool
}

// setAt sets the time the next unbound listing resolves for.
func (g *genBinding) setAt(at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at = at
}

// listQuery is the generation as sent on a listing, and its query: gen
// when bound, else at for an as-of read, else nothing at all.
func (g *genBinding) listQuery() (gen, query string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case g.gen != "":
		return g.gen, "?" + GenParam + "=" + url.QueryEscape(g.gen)
	case !g.at.IsZero():
		return "", "?" + AtParam + "=" + url.QueryEscape(g.at.UTC().Format(time.RFC3339Nano))
	}
	return "", ""
}

// bound is the generation the read is bound to, "" when unbound.
func (g *genBinding) bound() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gen
}

// getQuery is a download's query: gen when bound, else nothing.
func (g *genBinding) getQuery() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.gen == "" {
		return ""
	}
	return "?" + GenParam + "=" + url.QueryEscape(g.gen)
}

// bind binds name, which must be a generation name, unless the read is
// already bound to another: that is ErrGenerationChanged.
func (g *genBinding) bind(name string) error {
	if !replicagen.Valid(name) {
		return fmt.Errorf("dbdoor: the console named %q, which is not a replica generation", name)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch g.gen {
	case "":
		g.gen = name
	case name:
	default:
		return fmt.Errorf("%w: bound to %s, the listing named %s", ErrGenerationChanged, g.gen, name)
	}
	return nil
}

// named checks a 200 listing's generation against the one its request
// sent: an unbound request binds what the listing names; a bound one must
// be answered with the same name.
func (g *genBinding) named(sent, name string) error {
	switch {
	case sent == "" && name == "":
		return nil // a console from before generations
	case sent == "":
		return g.bind(name)
	case name != sent:
		return fmt.Errorf("%w: bound to %s, the listing named %q", ErrGenerationChanged, sent, name)
	}
	return nil
}

// takeGone reports, and clears, whether the door answered that the bound
// generation was gone.
func (g *genBinding) takeGone() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	gone := g.gone
	g.gone = false
	return gone
}

// unbind is a read's one restart after ErrGenerationGone: the next listing
// is unbound again and binds what head.json names now.
func (g *genBinding) unbind() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gen = ""
}

func (g *genBinding) markGone() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gone = true
}

// checkBinding asks the door whether the bound generation is still
// current or in head.json's history (a check=1 listing): nil when it
// answers that generation's listing,
// ErrGenerationGone when it was retired, and any other answer (the door
// could not read head.json, a refusal, the network) as the error it is,
// never as "not gone". Unbound, there is nothing to check.
func (c *Client) checkBinding(ctx context.Context) error {
	gen := c.gen.bound()
	if gen == "" {
		return nil
	}
	tail := ListTail(MaxLevel) + "?" + GenParam + "=" + url.QueryEscape(gen) + "&" + CheckParam + "=1"
	res, err := c.do(ctx, tail, http.Header{})
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return c.refusal(res)
	}
	// "Still live" is a listing of the bound generation, read as an
	// ordinary listing is: a body that does not decode, or names another
	// generation or none, is an error, never live.
	var list ListResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&list); err != nil {
		return fmt.Errorf("dbdoor: unreadable generation check: %w", err)
	}
	return c.gen.named(gen, list.Generation)
}

// refusal reads a non-2xx answer. A 410 is the bound door's own
// (GenerationBody): the bound generation is gone (ErrGenerationGone), or
// an as-of time is before every kept generation (*BeforeHistoryError).
// Everything else is doorError's.
func (c *Client) refusal(res *http.Response) error {
	if res.StatusCode != http.StatusGone {
		return doorError(res)
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var body GenerationBody
	if json.Unmarshal(raw, &body) == nil {
		switch {
		case body.GenerationGone != "":
			c.gen.markGone()
			return fmt.Errorf("%w: %s", ErrGenerationGone, body.GenerationGone)
		case body.Oldest != nil:
			return &BeforeHistoryError{Oldest: body.Oldest.UTC()}
		}
	}
	return &DoorError{Status: res.StatusCode, Message: strings.TrimSpace(body.Error)}
}
