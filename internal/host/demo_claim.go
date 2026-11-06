package host

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
)

// These transport methods do not freeze, resume or open source data. The
// claim executor must hold its lifecycle lock through the current decision
// and the local transition, and recheck before every later side effect.
func (w *demoWorker) demoClaimRequest(ctx context.Context, work democlaim.Work, verb string, body io.Reader) (*http.Request, error) {
	if work.Box != w.box || w.cfg.ValidateBinding(work.Demo, work.Account, work.App, work.Demo.Host, work.Demo.Lifetime, work.Fleet) != nil || w.credentials == nil {
		return nil, democlaim.ErrWork
	}
	path, err := democlaim.BoxPath(work.ID, verb)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", w.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header, err = w.headers()
	if err != nil {
		return nil, err
	}
	return req, nil
}

func (w *demoWorker) doDemoClaim(req *http.Request) (*http.Response, error) {
	if w.http == nil {
		return nil, democlaim.ErrWork
	}
	// Never forward box credentials to a redirect target, even when a test
	// or an embedding caller supplied a client with permissive defaults.
	client := *w.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client.Do(req)
}

func (w *demoWorker) pickupDemoClaimHTTP(ctx context.Context, work democlaim.Work) (democlaim.PickupResponse, error) {
	var result democlaim.PickupResponse
	raw, err := json.Marshal(democlaim.PickupRequest{Action: work.Action, Generation: work.Generation})
	if err != nil {
		return result, err
	}
	req, err := w.demoClaimRequest(ctx, work, "pickup", bytes.NewReader(raw))
	if err != nil {
		return result, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := w.doDemoClaim(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return result, democlaim.ErrWork
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 2*democlaim.MaxWorkWire+1))
	if err != nil || len(b) > 2*democlaim.MaxWorkWire || demobuild.DecodeMessage(b, &result) != nil {
		return democlaim.PickupResponse{}, democlaim.ErrWork
	}
	current, err := democlaim.VerifyWork(w.pub, result.Work, time.Now())
	if err != nil || work.MatchCurrent(current) != nil || (current.Action == "abort" && !result.RollbackProven) {
		return democlaim.PickupResponse{}, democlaim.ErrWork
	}
	return result, nil
}

func (w *demoWorker) uploadDemoClaimHTTP(ctx context.Context, work democlaim.Work, db io.Reader, size int64, digest string) error {
	if work.Action != "export" || size <= 0 || size > democlaim.MaxSnapshotBytes || !demobuild.ValidDigest(digest) || db == nil {
		return democlaim.ErrWork
	}
	ctx, cancel := context.WithTimeout(ctx, democlaim.SnapshotWindow)
	defer cancel()
	req, err := w.demoClaimRequest(ctx, work, "snapshot", io.LimitReader(db, size))
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/vnd.sqlite3")
	req.Header.Set(democlaim.SnapshotSHA256Header, digest)
	req.Header.Set(democlaim.SnapshotBytesHeader, strconv.FormatInt(size, 10))
	return w.demoClaimNoContent(req)
}

func (w *demoWorker) ackDemoClaimHTTP(ctx context.Context, work democlaim.Work) error {
	raw, err := json.Marshal(democlaim.AckRequest{Action: work.Action, Generation: work.Generation})
	if err != nil {
		return err
	}
	req, err := w.demoClaimRequest(ctx, work, "ack", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return w.demoClaimNoContent(req)
}

func (w *demoWorker) demoClaimNoContent(req *http.Request) error {
	res, err := w.doDemoClaim(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return democlaim.ErrWork
	}
	return nil
}
