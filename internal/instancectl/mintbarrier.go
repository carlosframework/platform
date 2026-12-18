package instancectl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

const mintBarrierPath = "/mint-barrier"

// ErrMintFenced identifies only the pre-dispatch 409, including for a
// delayed request whose connection was accepted before the fence lifted.
var ErrMintFenced = errors.New("instance start deferred during host reassignment")

// ErrMintStarting means the controller is reachable but admission is busy.
var ErrMintStarting = errors.New("instance start in progress")

// register also covers egress (seq zero). Count under the sweep tracker's
// mutex. A start remains counted until its handler, including any detached
// retry, has returned. A restart stays counted through try-restart.
func (f *startsInFlight) register(iid string, seq uint64) (func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed[iid] || (seq != 0 && seq <= f.through[iid]) {
		return nil, false
	}
	if f.running == nil {
		f.running = make(map[string]int)
	}
	f.running[iid]++
	return sync.OnceFunc(func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.running[iid]--
		if f.running[iid] == 0 {
			delete(f.running, iid)
		}
	}), true
}

func (s *Server) closeMintBarrier(iid string) (func(), bool) {
	f := &s.starts
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed[iid] || f.running[iid] != 0 {
		return nil, false
	}
	if f.closed == nil {
		f.closed = make(map[string]bool)
		f.through = make(map[string]uint64)
	}
	f.closed[iid] = true
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		// Serve uses one connection per request. Include handlers still
		// parsing a request that arrived while the barrier was held (#292).
		f.through[iid] = s.connSeq.Load()
		delete(f.closed, iid)
	}, true
}

// The peer-checked connection owns the barrier. A failed response or
// disappearing agent releases it without a second request or a stale token.
func (s *Server) handleMintBarrier(w http.ResponseWriter, r *http.Request) {
	req, err := parseRequest(r, verbShape{})
	if err != nil || r.ContentLength != 0 || len(r.URL.Query()) != 1 || len(r.URL.Query()["host"]) != 1 {
		http.Error(w, "expected one host", http.StatusBadRequest)
		return
	}
	release, ok := s.closeMintBarrier(provision.InstanceID(req.host))
	if !ok {
		http.Error(w, ErrMintStarting.Error(), http.StatusConflict)
		return
	}
	defer release()
	// A stalled peer must not hold off root's egress revokes indefinitely.
	// Serve disables keep-alives, so returning closes this connection.
	ctx, cancel := context.WithTimeout(r.Context(), DeadlineControl)
	defer cancel()
	rc := http.NewResponseController(w)
	deadline, _ := ctx.Deadline()
	_ = rc.SetWriteDeadline(deadline)
	w.Header().Set("X-Carlos-Mint-Barrier", "clear")
	if err := rc.Flush(); err != nil {
		return
	}
	<-ctx.Done()
}

// MintBarrier is held by one open response. If the controller exits
// during the systemd checks the agent must discard the result.
type MintBarrier struct {
	done   chan struct{}
	cancel context.CancelFunc
}

func (b *MintBarrier) Release() {
	b.cancel()
	<-b.done
}

func (b *MintBarrier) Lost() bool {
	select {
	case <-b.done:
		return true
	default:
		return false
	}
}

// HoldMintBarrier bounds setup only. After admission, even caller
// cancellation must leave the barrier up until the registry write ends.
func (c *Client) HoldMintBarrier(ctx context.Context, host string) (*MintBarrier, error) {
	hold, cancel := context.WithCancel(context.WithoutCancel(ctx))
	req, err := http.NewRequestWithContext(hold, http.MethodPost, "http://control"+mintBarrierPath+"?"+url.Values{"host": {host}}.Encode(), nil)
	if err != nil {
		cancel()
		return nil, err
	}
	timer := time.AfterFunc(DeadlineReady, cancel)
	stop := context.AfterFunc(ctx, cancel)
	resp, err := c.httpClient().Do(req)
	stopped := stop()
	timely := timer.Stop()
	if err != nil {
		cancel()
		return nil, err
	}
	if !stopped || !timely || resp.StatusCode != http.StatusOK || resp.Header.Get("X-Carlos-Mint-Barrier") != "clear" || resp.ContentLength == 0 {
		cancel()
		resp.Body.Close()
		if resp.StatusCode == http.StatusConflict {
			return nil, ErrMintStarting
		}
		return nil, fmt.Errorf("instance control mint barrier: %d", resp.StatusCode)
	}
	b := &MintBarrier{done: make(chan struct{}), cancel: cancel}
	go func() {
		// No payload is expected. Any byte, EOF or error ends the hold.
		var buf [1]byte
		_, _ = resp.Body.Read(buf[:])
		resp.Body.Close()
		close(b.done)
	}()
	return b, nil
}

// Register before the JIT gate even for rootfs and unnamed slices. Do
// not hold the copy mutex across a mint: worker stop needs that mutex.
func (s *Server) mintRestartGate(ctx context.Context, host, slice, unit string) (func(), error) {
	iid, ok := sliceInstanceID(slice)
	if !ok {
		return s.restartGate(ctx, host, slice, unit)
	}
	end, ok := s.starts.register(iid, 0)
	if !ok {
		return nil, ErrMintFenced
	}
	release, err := s.restartGate(ctx, host, slice, unit)
	if err != nil {
		end()
		return nil, err
	}
	return func() { release(); end() }, nil
}
