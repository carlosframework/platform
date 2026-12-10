package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

// pdfHealthEvery is how long one engine answer serves every health check,
// and pdfHealthTimeout bounds asking the engine.
const (
	pdfHealthEvery   = 10 * time.Second
	pdfHealthTimeout = 3 * time.Second
)

// handleAPIPDFHealth answers GET and POST .../pdf/health (#1870): the
// door's own check, for an app's start-up probe. The credential is checked
// exactly as for a render (the route's role gate, then apiAccountApp), and
// nothing else a render costs is spent: no plan check, no admission slot,
// no rate token and no pdf_renders row. The answer is 200 with the engine's
// state in the body, so a client that only asks whether the door is
// reachable passes whether or not the engine is up.
func (s *Server) handleAPIPDFHealth(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	// apiAccountApp refuses a demo app only on methods that change
	// something. A render is a POST, so it is refused there; GET must be
	// refused here too, or the check would call a door healthy that
	// refuses every render.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if ref := s.demoMutationRefusal(r.Context(), acct, app); ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	out := map[string]string{"door": "ok", "engine": "ok"}
	if s.cfg.PDFEngine == "" {
		out["engine"], out["error"] = "not_configured", pdfText("pdf.unconfigured")
	} else if err := s.pdfLimiter.health.check(r.Context(), s.cfg.PDFEngine); err != nil {
		out["engine"], out["error"] = "not_answering", pdfText("pdf.engine_down")
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// pdfEngineCheck shares one engine probe between health checks. An answer
// is reused for pdfHealthEvery, and while one probe is out every other
// check waits for it, so however many apps probe the door the engine is
// asked at most once per interval. The zero value is ready to use.
type pdfEngineCheck struct {
	mu      sync.Mutex
	probing chan struct{} // closed when the probe in flight ends; nil when none
	addr    string
	at      time.Time
	err     error
}

func (c *pdfEngineCheck) check(ctx context.Context, addr string) error {
	for {
		c.mu.Lock()
		if age := time.Since(c.at); c.addr == addr && !c.at.IsZero() && age >= 0 && age < pdfHealthEvery {
			err := c.err
			c.mu.Unlock()
			return err
		}
		if wait := c.probing; wait != nil {
			c.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		c.probing = done
		c.mu.Unlock()
		return c.probe(ctx, addr, done)
	}
}

var errPDFEngineCheckUnfinished = errors.New("console: PDF engine check did not finish")

func (c *pdfEngineCheck) probe(ctx context.Context, addr string, done chan struct{}) (err error) {
	defer func() {
		c.mu.Lock()
		c.addr, c.at, c.err, c.probing = addr, time.Now(), err, nil
		c.mu.Unlock()
		close(done)
	}()
	// Detached from the caller: the answer is shared, so one caller
	// hanging up must not become every waiting caller's "not answering".
	// The timeout still bounds it.
	probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), pdfHealthTimeout)
	defer cancel()
	// Set first, so a panic below is never cached as a healthy answer.
	err = errPDFEngineCheckUnfinished
	if _, err = systemPDFEngineStatus(probe, addr); err != nil {
		log.Printf("console: pdf health: engine not answering: %v", err)
	}
	return err
}
