package host

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func (w *demoWorker) retireDemo(ctx context.Context, wire []byte) error {
	r, err := demobuild.VerifyRetirement(w.pub, wire)
	if err != nil {
		return err
	}
	if r.Box != w.box || w.cfg.ValidateBinding(r.Demo, r.Account, r.App, r.Demo.Host, r.Demo.Lifetime, r.Fleet) != nil || w.reg == nil || w.purge == nil || w.acknowledge == nil || w.complete == nil || w.data == nil {
		return demo.ErrPolicy
	}
	if err := w.fenceDemoServing(ctx, demo.TrafficIdentity{ID: r.Demo.ID, Lifetime: r.Demo.Lifetime, Host: r.Demo.Host}); err != nil {
		return err
	}
	if w.store == nil {
		return demo.ErrPolicy
	}
	stored, _, err := w.store.Get(ctx, release.AppPrefix(r.Account, r.App)+"demo-retire.json")
	if err != nil {
		return err
	}
	if !bytes.Equal(stored, wire) {
		return demo.ErrPolicy
	}
	tomb, err := release.ReadAppTombstone(ctx, w.store, r.Account, r.App)
	if err != nil {
		return err
	}
	if tomb == nil || tomb.DeletedAt.Unix() != r.Tombstone {
		return demo.ErrPolicy
	}
	rt, err := w.reg.Get(r.Demo.Host)
	if err != nil {
		return err
	}
	op := "demo-retire/" + r.Demo.ID
	if rt != nil {
		if rt.DemoExpiresAt != r.Demo.ExpiresAt || rt.DemoID != r.Demo.ID || rt.DemoLifetime != r.Demo.Lifetime || rt.DemoHost != r.Demo.Host || rt.Account != r.Account || rt.App != r.App || (rt.FleetBox != "" && rt.FleetBox != w.box) || rt.Region != "fleet/"+r.Fleet {
			return demo.ErrPolicy
		}
		var held bool
		provision.WithHostHoldLock(rt.Host, func() {
			// The verified retirement and durable tombstone above supersede a
			// reversible claim hold. No other operation's hold may be taken.
			if strings.HasPrefix(rt.HoldOp, "demo-claim/") {
				held, err = w.reg.HandHold(rt.Host, "releasing", op, rt.HoldOp)
			} else {
				held, err = w.reg.SetHoldIf(rt.Host, "releasing", op, rt.HoldOp)
			}
		})
		if err != nil {
			return err
		}
		if !held {
			return demo.ErrPolicy
		}
		if w.notify != nil {
			w.notify()
		}
	}
	id := demo.TrafficIdentity{ID: r.Demo.ID, Lifetime: r.Demo.Lifetime, Host: r.Demo.Host}
	if w.traffic == nil || w.stopTraffic == nil {
		return demo.ErrTrafficUnavailable
	}
	if err = w.stopTraffic(ctx, id); err != nil {
		return err
	}
	if err = w.purge(ctx, instancectl.DemoPurgeRequest{Demo: r.Demo, Jobs: r.Jobs}); err != nil {
		return err
	}
	if rt != nil {
		if ok, err := w.reg.DeleteIfHoldWithTimers(rt.Host, op); err != nil {
			return err
		} else if !ok {
			return demo.ErrPolicy
		}
	}
	if w.notify != nil {
		w.notify()
	}
	if err = w.traffic.Purge(ctx, id); err != nil {
		return err
	}
	if err = w.acknowledge(ctx, wire); err != nil {
		return err
	}
	// The first acknowledgment is durable before initialization evidence goes.
	key := path.Join(w.dataPrefix, r.Demo.Host, "demo-initialized", r.Demo.ID+".json")
	if _, _, err = w.data.Get(ctx, key); err == nil {
		if err = w.data.Delete(ctx, key); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return w.complete(ctx, wire)
}

func (w *demoWorker) acknowledgeDemoHTTP(ctx context.Context, wire []byte) error {
	return w.acknowledgeDemoPhaseHTTP(ctx, wire, false)
}
func (w *demoWorker) acknowledgeDemoPhaseHTTP(ctx context.Context, wire []byte, complete bool) error {
	suffix := ""
	if complete {
		suffix = "?complete=1"
	}
	req, err := http.NewRequestWithContext(ctx, "POST", w.base+"/api/box/demo-retirements/ack"+suffix, bytes.NewReader(wire))
	if err != nil {
		return err
	}
	req.Header, err = w.headers()
	if err != nil {
		return err
	}
	res, err := w.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	if res.StatusCode != 204 {
		return demo.ErrPolicy
	}
	return nil
}

// Retirement delivery is serial, and this state survives reconnects. Only verified IDs
// occupy it; idle entries expire after the maximum backoff to bound retention.
type demoRetirementRetry struct {
	next  time.Time
	delay time.Duration
}

func (w *demoWorker) deliverDemoRetirement(ctx context.Context, wire []byte, now time.Time) {
	r, err := demobuild.VerifyRetirement(w.pub, wire)
	if err != nil || r.Box != w.box || w.cfg.ValidateBinding(r.Demo, r.Account, r.App, r.Demo.Host, r.Demo.Lifetime, r.Fleet) != nil {
		return
	}
	if w.retirements == nil {
		w.retirements = map[string]demoRetirementRetry{}
	}
	retry := w.retirements[r.Demo.ID]
	if now.Before(retry.next) {
		return
	}
	for id, old := range w.retirements {
		if now.After(old.next.Add(5 * time.Minute)) {
			delete(w.retirements, id)
		}
	}
	started := time.Now()
	attempt, cancel := context.WithTimeout(ctx, 60*time.Second)
	err = w.retireDemo(attempt, wire)
	cancel()
	delay := 5 * time.Minute
	if err != nil {
		delay = min(max(30*time.Second, retry.delay*2), 5*time.Minute)
		log.Printf("agent: DEMO-EXPIRED: cleanup failed demo=%s host=%s box=%s retry=%s: %v", r.Demo.ID, r.Demo.Host, w.box, delay, err)
	}
	// Also suppress successful duplicates already buffered on the connection.
	// Measure from completion so slow attempts cannot consume their own backoff.
	w.retirements[r.Demo.ID] = demoRetirementRetry{next: now.Add(time.Since(started)).Add(delay), delay: delay}
}
