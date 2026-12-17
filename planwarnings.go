package main

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
)

// planWarningTransport tells the console this CLI prints plan warnings,
// and prints each warning the console sends back, once per run (plans 4a).
// The console counts a warning an owner's CLI printed as notice received,
// so the request header is a promise this transport keeps.
type planWarningTransport struct {
	base http.RoundTripper
	out  io.Writer

	mu   sync.Mutex
	seen map[string]bool
}

func (t *planWarningTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	// A quiet request (the sign-in watch door's) prints nothing but fixed
	// reasons, so it makes no promise to print a warning and prints none.
	if isQuietRequest(req.Context()) {
		return base.RoundTrip(req)
	}
	req = req.Clone(req.Context())
	req.Header.Set("X-Carlos-Plan-Warnings", "1")
	resp, err := base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, w := range resp.Header.Values("X-Carlos-Plan-Warning") {
		if t.seen == nil {
			t.seen = map[string]bool{}
		}
		if t.seen[w] {
			continue
		}
		t.seen[w] = true
		// Preserve the full notice, escaping terminal controls only when needed.
		if cleanConsoleText(w, len(w)) == "" {
			w = strconv.Quote(w)
		}
		fmt.Fprintf(t.out, "warning: %s\n", w)
	}
	return resp, nil
}
