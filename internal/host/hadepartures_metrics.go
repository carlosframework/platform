package host

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

var metricsDepartures atomic.Pointer[Controller]

type departureTelemetry struct {
	mu     sync.Mutex
	sample metrics.DepartureSample
}

func (t *departureTelemetry) transfer(c *Controller, h provision.DepartureHost, d registry.HADeparture, result string, latency time.Duration) {
	t.mu.Lock()
	t.sample.Transfers++
	t.sample.TransferLatencyMS += latency.Milliseconds()
	if result == "deferred" {
		t.sample.TransferErrors++
	}
	t.mu.Unlock()
	c.logf("ha_departure_transfer host=%s lifetime=%s dead_ref=%s dead_iid=%s scan_id=%s result=%s latency_ms=%d", h.Host, h.Lifetime, d.Box.Ref, d.Box.InstanceID, d.ID, result, latency.Milliseconds())
}
func (t *departureTelemetry) confirmation(c *Controller, ref, iid, id, result string, latency time.Duration) {
	t.mu.Lock()
	t.sample.Confirmations++
	t.sample.ConfirmationLatencyMS += latency.Milliseconds()
	if result != "enrolled" {
		t.sample.ConfirmationErrors++
	}
	t.mu.Unlock()
	c.logf("ha_departure_confirmation host= lifetime= dead_ref=%s dead_iid=%s scan_id=%s result=%s latency_ms=%d", ref, iid, id, result, latency.Milliseconds())
}
func (c *Controller) Metrics(ctx context.Context) (metrics.DepartureSample, error) {
	c.telemetry.mu.Lock()
	s := c.telemetry.sample
	c.telemetry.mu.Unlock()
	if c.consumer != nil {
		select {
		case <-c.consumer.Started():
			s.Started = true
		default:
		}
		s.Running = s.Started && c.consumer.Running()
	}
	summary, err := c.cfg.Registry.DepartureSummary(ctx)
	if err != nil {
		s.Error = "journal"
		return s, err
	}
	s.Pending = summary.Count
	if !summary.Oldest.IsZero() {
		s.OldestPendingSeconds = max(0, c.now().Sub(summary.Oldest).Seconds())
	}
	return s, nil
}
func sampleDepartures() *metrics.DepartureSample {
	c := metricsDepartures.Load()
	if c == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, _ := c.Metrics(ctx)
	return &s
}

// armedPeerDeparted is the armed departure controller's PeerDeparted, false
// while none is armed (the drain driver's departed, #1192).
func armedPeerDeparted(ctx context.Context, ref string) bool {
	return metricsDepartures.Load().PeerDeparted(ctx, ref)
}
