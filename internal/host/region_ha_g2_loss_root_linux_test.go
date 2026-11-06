//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

type g2LossFaultEvent struct {
	g2S3Event
	CancelledAt time.Time
	RestoredAt  time.Time
}

type g2LossFault struct {
	arrivals       []g2S3Event
	mu             sync.Mutex
	source, prefix string
	open           chan struct{}
	events         []g2LossFaultEvent
}

func newG2LossFault() *g2LossFault { return &g2LossFault{} }
func (f *g2LossFault) arm(source, prefix string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open != nil {
		panic("fault already armed")
	}
	f.source, f.prefix, f.open = source, prefix, make(chan struct{})
}
func (f *g2LossFault) restore() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open != nil {
		close(f.open)
		f.open = nil
	}
}
func (f *g2LossFault) snapshot() []g2LossFaultEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}
func (f *g2LossFault) wait(ctx context.Context, event g2S3Event) bool {
	f.mu.Lock()
	f.arrivals = append(f.arrivals, event)
	if f.open == nil || event.Source != f.source || !strings.HasPrefix(event.Path, f.prefix) {
		f.mu.Unlock()
		return false
	}
	open, index := f.open, len(f.events)
	f.events = append(f.events, g2LossFaultEvent{g2S3Event: event})
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		f.mu.Lock()
		f.events[index].CancelledAt = time.Now()
		f.mu.Unlock()
		return true
	case <-open:
		f.mu.Lock()
		f.events[index].RestoredAt = time.Now()
		f.mu.Unlock()
		return false
	}
}

const (
	g2LossRenewalBudget    = 30 * time.Second
	g2LossObservationSlack = time.Second
)

func g2LossAcquisitionObservation(events []g2S3Event, source, host, etag string) (time.Time, error) {
	etag = strings.Trim(etag, "\"")
	for _, event := range events {
		if etag != "" && event.Source == source && event.Path == "/"+g2Data+"/instances/"+host+"/lock.json" &&
			event.Method == "PUT" && !event.Release && event.Status >= 200 && event.Status < 300 &&
			strings.Trim(event.ResultETag, "\"") == etag && !event.At.IsZero() {
			return event.At, nil
		}
	}
	return time.Time{}, fmt.Errorf("missing proxy acquisition observation: source=%s host=%s etag=%s", source, host, etag)
}

func g2LossRenewalTiming(renewal g2LossFaultEvent, observedSafeUntil time.Time) error {
	// The proxy observes cancellation after the renewal timer fires. Allow one
	// second for that observation. The horizon also uses the proxy's clock,
	// starting at acquisition arrival, not the holder's serialized expiry.
	if elapsed := renewal.CancelledAt.Sub(renewal.At); elapsed > g2LossRenewalBudget+g2LossObservationSlack || elapsed < 29*time.Second || !renewal.CancelledAt.Before(observedSafeUntil) {
		return fmt.Errorf("renew attempt outside budget: start=%s cancellation=%s elapsed=%s observed_safe_until=%s", renewal.At, renewal.CancelledAt, elapsed, observedSafeUntil)
	}
	return nil
}

func g2LossRefusal(response g2Response) error {
	if err := g2C1(response); err != nil {
		return fmt.Errorf("G2_LOSS_LATENCY: %w", err)
	}
	if response.Elapsed >= time.Second {
		return fmt.Errorf("G2_LOSS_LATENCY: refusal took %s", response.Elapsed)
	}
	return nil
}

func g2LossClient(t *testing.T, ca, ip string) *http.Client {
	client := g2Client(t, ca)
	transport := client.Transport.(*http.Transport)
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, network, net.JoinHostPort(ip, "443"))
	}
	return client
}
func g2LossRequest(ctx context.Context, client *http.Client, host, path, method, id string) g2Response {
	started := time.Now()
	request, err := http.NewRequestWithContext(ctx, method, "https://"+host+path, strings.NewReader(id))
	if err != nil {
		return g2Response{Err: err}
	}
	// Avoid the edge's ordinary response cache in every witness observation.
	request.Header.Set("Cache-Control", "no-cache")
	response, err := client.Do(request)
	if err != nil {
		return g2Response{Err: err, Elapsed: time.Since(started)}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return g2Response{Status: response.StatusCode, Headers: response.Header.Clone(), Body: body, Err: err, Elapsed: time.Since(started)}
}

func g2LossLBHealth(ctx context.Context, client *http.Client, ip string) g2Response {
	started := time.Now()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(ip, "80")+"/.carlos/lb-health", nil)
	if err != nil {
		return g2Response{Err: err}
	}
	request.Host = ip
	probe := *client
	probe.Timeout = 2 * time.Second
	probe.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	response, err := probe.Do(request)
	if err != nil {
		return g2Response{Err: err, Elapsed: time.Since(started)}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	return g2Response{Status: response.StatusCode, Headers: response.Header.Clone(), Body: body, Err: err, Elapsed: time.Since(started)}
}

func g2LossLBHealthUnchanged(before, during g2Response) error {
	if before.Err != nil || during.Err != nil || before.Status != during.Status || !slices.Equal(before.Body, during.Body) {
		return fmt.Errorf("LB health changed during lease loss: before_status=%d before_body=%q before_error=%v during_status=%d during_body=%q during_error=%v", before.Status, before.Body, before.Err, during.Status, during.Body, during.Err)
	}
	return nil
}

func g2LossReads(events []g2S3Event, source, host string, since time.Time) int {
	count := 0
	for _, event := range events {
		if !event.At.Before(since) && event.Source == source && event.Method == "GET" && event.Path == "/"+g2Data+"/instances/"+host+"/lock.json" {
			count++
		}
	}
	return count
}

func g2LossQuietCalls(events []g2S3Event, source, host string, since time.Time) (int, []g2S3Event) {
	prefix := "/" + g2Data + "/instances/" + host + "/"
	attempts := 0
	var otherReads []g2S3Event
	for _, event := range events {
		if event.Source != source || event.At.Before(since) {
			continue
		}
		// Discovery reads the lock; acquisition and owed markers write it.
		// Count arrivals even when the request fails or never completes.
		if event.Path == prefix+"lock.json" && (event.Method == "GET" || event.Method == "PUT") {
			attempts++
			continue
		}
		if (event.Method == "GET" || event.Method == "HEAD") && (strings.HasPrefix(event.Path, prefix) || strings.HasSuffix(event.Path, "/"+host+".json")) {
			otherReads = append(otherReads, event)
		}
	}
	return attempts, otherReads
}

func g2LossCheck(t *testing.T, client *http.Client, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	response := g2LossRequest(ctx, client, g2Host, "/", "POST", name)
	g2LogResponse(t, name, response)
	g2Must(t, g2LossRefusal(response))
}

func g2LossSlowResponse(response g2Response, ref string) error {
	delivery, err := g2ServedDelivery(response, ref)
	if err != nil {
		return err
	}
	wait, err := time.ParseDuration(response.Headers.Get("X-G2-Slow-Wait"))
	if err != nil || wait < 20*time.Second {
		return fmt.Errorf("G2_SLOW_POST: fixture wait=%s parse=%v", wait, err)
	}
	// Check each clock independently; the client's response must not be cut short.
	if response.Elapsed < 15*time.Second {
		return fmt.Errorf("G2_SLOW_POST: client elapsed=%s fixture wait=%s", response.Elapsed, wait)
	}
	if delivery.Deliveries["slow-post"] != 1 {
		return fmt.Errorf("G2_SLOW_POST: POST deliveries=%v", delivery.Deliveries)
	}
	return nil
}

func g2LossSlow(t *testing.T, storage *g2Storage, client, direct *http.Client, ref string) {
	t.Helper()
	const host = g2AbsentOldHost
	g2Served(t, direct, "slow-holder-ready", host, ref, func() {})
	// First forwarding request learns the holder; the next must use that cache.
	g2Served(t, client, "slow-ingress-ready", host, ref, func() {})
	since := time.Now()
	slow := make(chan g2Response, 1)
	go func() { slow <- g2LossRequest(t.Context(), client, host, "/slow", "POST", "slow-post") }()
	// At 3 s the production header observer marks suspicion. There are no
	// successful responses until the following cancellation has been classified.
	time.Sleep(2500 * time.Millisecond)
	cancelledCtx, cancel := context.WithTimeout(t.Context(), time.Second)
	cancelled := g2LossRequest(cancelledCtx, client, host, "/slow", "POST", "cancel-post")
	cancel()
	if cancelled.Err == nil || cancelled.Elapsed < 900*time.Millisecond || cancelled.Elapsed > 2*time.Second {
		t.Fatalf("client cancellation was not observed at 1 s: %+v", cancelled)
	}
	g2LogResponse(t, "cancel-at-one-second", cancelled)
	// The cancellation arrives after the first request's 3 s silence signal,
	// without itself having supplied either a header or a lock reread.
	if reads := g2LossReads(storage.snapshot(), os.Getenv("G2_A_IP"), host, since); reads != 0 {
		t.Fatalf("unexpected lock read before demand: %d", reads)
	}
	second := make(chan g2Response, 1)
	go func() { second <- g2LossRequest(t.Context(), client, host, "/slow", "GET", "") }()
	// A reset by the old cancellation classifier suppresses this immediate
	// reread. Do not wait until second's own 3 s timer can hide that defect.
	until := time.Now().Add(2 * time.Second)
	reads := 0
	for time.Now().Before(until) {
		reads = g2LossReads(storage.snapshot(), os.Getenv("G2_A_IP"), host, since)
		if reads != 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if reads != 1 {
		t.Fatalf("G2_CANCEL_CONFIRMED: post-cancel demand lock_reads=%d, want 1", reads)
	}
	t.Logf("CASE cancel-does-not-confirm PASS cancelled=1s window_reads=%d", reads)
	// A further silence report within the spent window must not spend again.
	time.Sleep(3500 * time.Millisecond)
	probe := make(chan g2Response, 1)
	go func() { probe <- g2LossRequest(t.Context(), client, host, "/slow", "GET", "") }()
	time.Sleep(500 * time.Millisecond)
	if reads = g2LossReads(storage.snapshot(), os.Getenv("G2_A_IP"), host, since); reads != 1 {
		t.Fatalf("G2_SILENCE_READS: first window made %d reads, want 1", reads)
	}
	// No response arrives before t=20s. Start a new silent request after the
	// t=3s window expires at t=13s, then another demand after its own timer.
	if delay := time.Until(since.Add(13500 * time.Millisecond)); delay > 0 {
		time.Sleep(delay)
	}
	next := make(chan g2Response, 1)
	go func() { next <- g2LossRequest(t.Context(), client, host, "/slow", "GET", "") }()
	time.Sleep(3500 * time.Millisecond)
	last := make(chan g2Response, 1)
	go func() { last <- g2LossRequest(t.Context(), client, host, "/slow", "GET", "") }()
	time.Sleep(500 * time.Millisecond)
	reads = g2LossReads(storage.snapshot(), os.Getenv("G2_A_IP"), host, since)
	if reads != 2 {
		t.Fatalf("G2_SILENCE_READS: two windows made %d reads, want 2", reads)
	}
	for i, answer := range []<-chan g2Response{slow, second, probe, next, last} {
		response := <-answer
		g2LogResponse(t, fmt.Sprintf("slow-%d", i), response)
		t.Logf("SLOW_POST_TIMING client_elapsed=%s fixture_wait=%s", response.Elapsed, response.Headers.Get("X-G2-Slow-Wait"))
		g2Must(t, g2LossSlowResponse(response, ref))
	}
	final := g2LossRequest(t.Context(), direct, host, "/", "GET", "")
	delivery, err := g2ServedDelivery(final, ref)
	g2Must(t, err)
	if delivery.Deliveries["slow-post"] != 1 || delivery.Deliveries["cancel-post"] != 1 {
		t.Fatalf("unexpected POST counts: %+v", delivery)
	}
	t.Logf("CASE slow-post-once PASS deliveries=%v refusals=0", delivery.Deliveries)
	t.Logf("CASE one-reread-per-window PASS lock_reads=%d", reads)
}

func TestRootG2LostLeaseResponses(t *testing.T) {
	g2Prereqs(t, "A")
	g2Wait(t, "peer fixture control", 30*time.Second, func() bool {
		request, _ := http.NewRequest("POST", "http://"+os.Getenv("G2_B_IP")+":9444/", strings.NewReader(`{"Action":"ready"}`))
		request.Header.Set("Authorization", "Bearer "+os.Getenv("G2_TOKEN"))
		response, err := (&http.Client{Timeout: time.Second}).Do(request)
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == 200
	})
	fault := newG2LossFault()
	storage := g2MinIOWithFault(t, fault)
	defer fault.restore()
	config, mesh := g2Seed(t, storage)
	config.Idle = "30m"
	a := g2NewBox(t, "A", config)
	b := g2Peer(t, g2RPC{Action: "configure", Config: config})
	t.Cleanup(func() {
		t.Logf("S3 request census %s", g2JSON(t, storage.snapshot()))
		t.Logf("S3 fault census %s", g2JSON(t, fault.snapshot()))
		g2Peer(t, g2RPC{Action: "thaw-control"})
		// Shutdown returns a boolean, unlike the state RPCs.
		request, _ := http.NewRequest("POST", "http://"+os.Getenv("G2_B_IP")+":9444/", strings.NewReader(`{"Action":"shutdown"}`))
		request.Header.Set("Authorization", "Bearer "+os.Getenv("G2_TOKEN"))
		response, err := (&http.Client{Timeout: 90 * time.Second}).Do(request)
		if err != nil {
			t.Error(err)
		} else {
			response.Body.Close()
		}
	})
	client := g2LossClient(t, config.CA, os.Getenv("G2_A_IP"))
	direct := g2LossClient(t, config.CA, os.Getenv("G2_B_IP"))
	b = g2Peer(t, g2RPC{Action: "start"})
	g2Must(t, a.start())
	g2WaitBoxSnapshots(t, storage.deploy, a.state().Ref, b.Ref)
	g2Serial(t, storage.deploy)
	g2WaitPeer(t, storage.deploy, b.Ref, []string{"ha"})
	if os.Getenv("G2_CASE") != "loss" {
		g2LossSlow(t, storage, client, direct, b.Ref)
	}
	if os.Getenv("G2_CASE") == "slow" {
		return
	}
	g2Served(t, direct, "loss-holder-ready", g2Host, b.Ref, func() {})
	g2Served(t, client, "loss-ingress-ready", g2Host, b.Ref, func() {})
	// Audit reads bypass the fault proxy and never count as production discovery.
	audit := &release.S3Store{Client: storage.direct, Bucket: g2Data}
	initial := g2Lock(t, audit, g2Host)
	t.Logf("INITIAL_LOCK %s", g2JSON(t, initial))
	owner, ok := hafresh.ParseOwner(initial.Lock.Owner)
	if !ok || owner.IID != b.IID || initial.Lock.Release != nil {
		t.Fatalf("wrong initial holder: %+v", initial)
	}
	if lease.LeaseTTL != 15*time.Minute {
		t.Fatalf("production TTL changed: ttl=%s", lease.LeaseTTL)
	}
	acquisition, err := g2LossAcquisitionObservation(storage.snapshot(), os.Getenv("G2_B_IP"), g2Host, initial.ETag)
	g2Must(t, err)
	t.Logf("LEASE_TIMING acquisition_observed=%s holder_expires_at=%s ttl=%s", acquisition, initial.Lock.ExpiresAt, lease.LeaseTTL)
	healthIP := os.Getenv("G2_B_IP")
	healthClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	beforeHealth := g2LossLBHealth(t.Context(), healthClient, healthIP)
	g2LogResponse(t, "lb-health-before-fault", beforeHealth)
	g2Must(t, beforeHealth.Err)
	// Root control is stopped only after both production isolation verdicts.
	// The edge and HTTP peer remain live, so loss must refuse before stop finishes.
	cursor := g2Peer(t, g2RPC{Action: "journal-cursor"}).AgentJournal
	g2Peer(t, g2RPC{Action: "freeze-control"})
	fault.arm(os.Getenv("G2_B_IP"), "/"+g2Data+"/instances/"+g2Host+"/")
	var renewal g2LossFaultEvent
	g2Wait(t, "real five-minute renewal cancellation", 6*time.Minute, func() bool {
		for _, event := range fault.snapshot() {
			if event.Method == "PUT" && strings.HasSuffix(event.Path, "/lock.json") && !event.Release && !event.CancelledAt.IsZero() {
				renewal = event
				return true
			}
		}
		return false
	})
	safeUntil := initial.Lock.ExpiresAt.Add(-lease.RenewMargin)
	observedSafeUntil := acquisition.Add(lease.LeaseTTL - lease.RenewMargin)
	elapsed := renewal.CancelledAt.Sub(renewal.At)
	t.Logf("RENEWAL_TIMING elapsed=%s budget=%s observation_slack=%s overshoot=%s", elapsed, g2LossRenewalBudget, g2LossObservationSlack, max(time.Duration(0), elapsed-g2LossRenewalBudget))
	g2Must(t, g2LossRenewalTiming(renewal, observedSafeUntil))
	if cadence := renewal.At.Sub(acquisition); cadence < 295*time.Second || cadence > 305*time.Second {
		t.Fatalf("renew cadence changed: %s", cadence)
	}
	t.Logf("CASE renewal-budget PASS start=%s cancellation=%s observed_safe_until=%s holder_safe_until=%s", renewal.At, renewal.CancelledAt, observedSafeUntil, safeUntil)
	g2Wait(t, "holder loss latch in sweep journal", 30*time.Second, func() bool {
		journal := g2Peer(t, g2RPC{Action: "journal", Value: cursor}).AgentJournal
		return strings.Contains(journal, "LEASE LOST for "+g2Host)
	})
	g2LossCheck(t, direct, "direct-loss-refusal")
	t.Log("CASE direct-loss-refusal PASS basis=holder-own-latched-loss")
	g2LossCheck(t, client, "forwarded-loss-refusal")
	t.Log("CASE forwarded-loss-refusal PASS basis=holder-own-C1-not-silence")
	state := g2Peer(t, g2RPC{Action: "state"})
	t.Logf("PENDING_STOP %s", g2JSON(t, state))
	if state.TenantPIDs[g2Host] == "0" || !strings.Contains(state.TenantCgroups[g2Host], "populated 1") {
		t.Fatal("stop completed before refusal assertion")
	}
	for range 3 {
		g2LossCheck(t, direct, "pending-stop")
	}
	t.Log("CASE pending-stop-refusal PASS")
	since := time.Now()
	g2LossCheck(t, client, "cache-drop-discovery")
	if g2LossReads(storage.snapshot(), os.Getenv("G2_A_IP"), g2Host, since) != 1 {
		t.Fatal("holder-none did not drop cache and rediscover")
	}
	t.Log("CASE holder-none-cache-drop PASS lock_reads=1")
	health := g2LossLBHealth(t.Context(), healthClient, healthIP)
	g2LogResponse(t, "lb-health", health)
	g2Must(t, g2LossLBHealthUnchanged(beforeHealth, health))
	t.Logf("CASE lb-health PASS ip=%s port=80 before_status=%d before_body=%q during_status=%d during_body=%q", healthIP, beforeHealth.Status, beforeHealth.Body, health.Status, health.Body)
	g2Stopped(t, a.state(), g2Host)
	if err := g2ZeroAcquire(storage.snapshot(), os.Getenv("G2_A_IP"), g2Host); err != nil {
		t.Fatal(err)
	}
	unchanged := g2Lock(t, audit, g2Host)
	if unchanged.ETag != initial.ETag {
		t.Fatal("lock changed while holder S3 unavailable")
	}
	t.Log("CASE no-second-writer PASS")
	// With no demand, a latched entry must not start additional discovery. Count
	// attempted as well as completed requests, including blocked proxy arrivals.
	quietStart := time.Now()
	time.Sleep(65 * time.Second)
	quietEnd := time.Now()
	reads := g2LossReads(storage.snapshot(), os.Getenv("G2_B_IP"), g2Host, quietStart)
	for _, event := range fault.snapshot() {
		if !event.At.Before(quietStart) && event.Method == "GET" && strings.HasSuffix(event.Path, "/lock.json") {
			reads++
		}
	}
	if reads != 0 {
		t.Fatalf("latched host without demand made %d lock reads", reads)
	}
	quietCalls := 0
	quietWindow := quietStart.Add(60 * time.Second)
	for _, event := range storage.snapshot() {
		if event.Source == os.Getenv("G2_B_IP") && !event.At.Before(quietWindow) && strings.HasPrefix(event.Path, "/"+g2Data+"/instances/"+g2Host+"/") {
			quietCalls++
		}
	}
	for _, event := range fault.snapshot() {
		if !event.At.Before(quietWindow) {
			quietCalls++
		}
	}
	if quietCalls != 0 {
		t.Fatalf("latched host made %d S3 calls without demand", quietCalls)
	}
	t.Logf("NO_DEMAND_STOPPING start=%s demand_expired=%s end=%s discovery_reads=0 s3_calls_after_expiry=0", quietStart, quietWindow, quietEnd)
	// Let the real process stop and replication finish, but withhold only
	// the marker. This can expose a removed entry with durable release work.
	storage.mu.Lock()
	storage.releaseSource, storage.blockRelease = os.Getenv("G2_B_IP"), true
	storage.mu.Unlock()
	fault.restore()
	g2Peer(t, g2RPC{Action: "thaw-control"})
	owed := false
	cleanupStart := time.Now()
	for time.Since(cleanupStart) < 180*time.Second {
		state = g2Peer(t, g2RPC{Action: "state"})
		if state.TenantPIDs[g2Host] == "0" && g2LossOwed(state.Owed, g2Host) {
			owed = true
			break
		}
		g2LossCheck(t, direct, "cleanup-pending")
		time.Sleep(time.Second)
	}
	if !owed {
		g2LossBoundary(t, state)
		return
	}
	t.Logf("PENDING_RELEASE %s", g2JSON(t, state))
	// A discovery GET proves the production gate passed old.stopped and the
	// entry-absent check. The marker stays refused, so reacquisition cannot win.
	discoveryStart := time.Now()
	g2Wait(t, "removed-entry recovery discovery", 60*time.Second, func() bool {
		g2LossCheck(t, direct, "removed-entry")
		return g2LossReads(storage.snapshot(), os.Getenv("G2_B_IP"), g2Host, discoveryStart) > 0
	})
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	for _, event := range storage.snapshot() {
		if event.At.After(renewal.At) && event.Path == "/"+g2Data+"/instances/"+g2Host+"/lock.json" && event.Method == "PUT" && !event.Release {
			t.Fatal("second acquire before outstanding release completed")
		}
	}
	t.Log("ENTRY_REMOVAL_WITH_OWED_RELEASE verified: real recovery discovery, C1, zero writer")
	storage.block(false)
	recovered := false
	recoveryStart := time.Now()
	var final hafresh.View
	for time.Since(recoveryStart) < 60*time.Second {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		response := g2LossRequest(ctx, direct, g2Host, "/", "POST", "recover")
		cancel()
		g2LogResponse(t, "recovery", response)
		if response.Err == nil && response.Status == 200 {
			_, err := g2ServedDelivery(response, b.Ref)
			g2Must(t, err)
			final = g2Lock(t, audit, g2Host)
			if final.Lock.Generation <= initial.Lock.Generation || final.Lock.Release != nil {
				t.Fatal("recovery did not conditionally reacquire")
			}
			recovered = true
			break
		}
		g2Must(t, g2LossRefusal(response))
		time.Sleep(time.Second)
	}
	if !recovered {
		t.Fatal("fresh acquire did not recover within 60 s of demand after cleanup")
	}
	var marker, acquire time.Time
	markerETag := ""
	for _, event := range storage.snapshot() {
		if event.Source == os.Getenv("G2_B_IP") && event.Path == "/"+g2Data+"/instances/"+g2Host+"/lock.json" && event.Method == "PUT" && event.Status >= 200 && event.Status < 300 && event.At.After(renewal.At) {
			if event.Release {
				marker = event.AcceptedAt
				markerETag = event.ResultETag
			} else {
				acquire = event.AcceptedAt
				if event.IfMatch == "" || strings.Trim(event.IfMatch, "\"") != strings.Trim(markerETag, "\"") {
					t.Fatal("acquire did not use marker ETag")
				}
			}
		}
	}
	if marker.IsZero() || acquire.IsZero() || !acquire.After(marker) {
		t.Fatal("recovery lacks release-before-acquire evidence")
	}
	t.Logf("CASE recovery-or-g5-boundary PASS recovered=true release=%s acquire=%s lock=%s", marker, acquire, g2JSON(t, final))
	g2LossNoDemand(t, storage, audit, a, b, client, direct, mesh, initial.Lock.Generation)

}

func g2LossG5Stack(journal string) bool {
	// Require the final-sync chain and mutex wait in one goroutine, not an
	// unrelated periodic sync elsewhere in the dump.
	for _, stack := range strings.Split(journal, "goroutine ") {
		if strings.Contains(stack, "(*Replica).Sync(") && strings.Contains(stack, "(*DB).SyncAndWait(") &&
			strings.Contains(stack, "(*Replicator).finalize(") &&
			(strings.Contains(stack, "(*Mutex).Lock(") || strings.Contains(stack, "(*Mutex).lockSlow(")) {
			return true
		}
	}
	return false
}

func g2LossBoundary(t *testing.T, state g2State) {
	t.Helper()
	t.Logf("RECOVERY_PENDING %s", g2JSON(t, state))
	if state.TenantPIDs[g2Host] != "0" {
		t.Fatal("cleanup blocked outside final sync: tenant still running")
	}
	// All live refusals have passed. SIGQUIT captures real stacks and ends this
	// disposable agent; no recovery is claimed after that diagnostic.
	stacks := g2Peer(t, g2RPC{Action: "diagnose-stalled-sync"}).AgentJournal
	t.Logf("RECOVERY_STACKS %s", stacks)
	if !g2LossG5Stack(stacks) {
		t.Fatal("stalled cleanup without proven G5 sync boundary")
	}
	t.Log("BLOCKED-BY-G5: final sync waits on litestream sync mutex; recovery not proved")
	t.Log("CASE recovery-or-g5-boundary PASS recovered=false boundary=BLOCKED-BY-G5")
	t.Log("CASE no-demand-no-s3 PASS scope=stopping-only completed-stop-boundary=BLOCKED-BY-G5")
}

func g2LossOwed(raw []string, host string) bool {
	for _, data := range raw {
		var obligation lease.Obligation
		if json.Unmarshal([]byte(data), &obligation) == nil && obligation.Bucket == g2Data && obligation.Key == "instances/"+host+"/lock.json" {
			return true
		}
	}
	return false
}

const g2LossNewHolderID = "new-holder-after-marker"

func g2LossHopClient(client *http.Client, mesh []byte, now func() time.Time) *http.Client {
	signed := *client
	signed.Transport = g2RoundTripFunc(func(request *http.Request) (*http.Response, error) {
		request = request.Clone(request.Context())
		// Each attempt needs a fresh proof: hop skew is 30s, readiness is 60s.
		timestamp := strconv.FormatInt(now().Unix(), 10)
		mac := hmac.New(sha256.New, mesh)
		mac.Write([]byte(request.URL.Hostname() + "\n" + timestamp))
		request.Header.Set("X-Carlos-Hop", "1")
		request.Header.Set("X-Carlos-Hop-Auth", timestamp+":"+hex.EncodeToString(mac.Sum(nil)))
		return client.Transport.RoundTrip(request)
	})
	return &signed
}

func g2LossNewHolderResponse(response g2Response, ref string) error {
	delivery, err := g2ServedDelivery(response, ref)
	if err != nil {
		return err
	}
	if delivery.Deliveries[g2LossNewHolderID] != 1 {
		return fmt.Errorf("new holder POST deliveries=%v", delivery.Deliveries)
	}
	return nil
}

func g2LossPauseRelease(released hafresh.View, b g2State, previousGeneration int64) error {
	m := released.Lock.Release
	if released.Absent || m == nil || m.IID != b.IID || m.Box != b.Ref || released.Lock.Owner != hafresh.MarkerOwner(*m) || released.Lock.Generation <= previousGeneration || strings.Trim(released.ETag, "\"") == "" {
		return fmt.Errorf("second loss did not produce B's release marker above generation %d: %+v", previousGeneration, released)
	}
	return nil
}

func g2LossNoDemand(t *testing.T, storage *g2Storage, audit release.Store, a *g2Box, b g2State, ingress, direct *http.Client, mesh []byte, previousGeneration int64) {
	t.Helper()
	// Establish a second loss using the real pause detector, then let the real
	// stop finish. The new A holder acquires only B's actual release marker.
	g2Peer(t, g2RPC{Action: "freeze"})
	time.Sleep(35 * time.Second)
	g2Peer(t, g2RPC{Action: "thaw"})
	// The sweep latches this loss without demand. A request here could
	// legitimately schedule B to reacquire before A obtains the marker.
	var released hafresh.View
	g2Wait(t, "real pause-loss release", 60*time.Second, func() bool {
		released = g2Lock(t, audit, g2Host)
		return !released.Absent && released.Lock.Release != nil && released.Lock.Release.IID == b.IID
	})
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	g2Must(t, g2LossPauseRelease(released, b, previousGeneration))
	t.Logf("PAUSE_LOSS_RELEASE ref=%s iid=%s generation=%d previous_generation=%d clean=%t marker_etag=%s", b.Ref, b.IID, released.Lock.Generation, previousGeneration, released.Lock.Release.Clean, released.ETag)
	// Keep the releaser unreachable until A owns the new generation.
	// The peer RPC remains available while the edge MainPID is frozen.
	g2Stopped(t, g2Peer(t, g2RPC{Action: "freeze"}), g2Host)
	frozen := true
	defer func() {
		if frozen {
			g2Peer(t, g2RPC{Action: "thaw"})
		}
	}()
	g2Must(t, a.pools("ha"))
	g2Must(t, a.isolationReady("no-demand/new-holder"))
	g2WaitRemintedRow(t, a, storage.deploy, "no-demand/new-holder")
	signed := g2LossHopClient(ingress, mesh, time.Now)
	self := a.state().Ref
	started := time.Now()
	g2Outcome(t, signed, g2LossNewHolderID, g2Host, "POST", g2LossNewHolderID, "", func(response g2Response) error {
		return g2LossNewHolderResponse(response, self)
	}, func() { g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host) })
	first200 := time.Since(started)
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	acquired := g2Lock(t, audit, g2Host)
	owner, ok := hafresh.ParseOwner(acquired.Lock.Owner)
	if !ok || owner.IID != a.iid || acquired.Lock.Generation <= released.Lock.Generation || acquired.Lock.Release != nil {
		t.Fatal("foreign holder lacks new lease")
	}
	matched := false
	for _, event := range storage.snapshot() {
		if !event.At.Before(started) && !event.Release && event.Owner == acquired.Lock.Owner && event.Source == os.Getenv("G2_A_IP") && event.Path == "/"+g2Data+"/instances/"+g2Host+"/lock.json" && event.Method == "PUT" && event.Status == 200 && strings.Trim(event.IfMatch, "\"") == strings.Trim(released.ETag, "\"") {
			matched = true
		}
	}
	if !matched {
		t.Fatal("foreign acquisition did not condition on B's release marker")
	}
	t.Logf("NEW_HOLDER ref=%s iid=%s generation=%d released_generation=%d marker_etag=%s first_200=%s deliveries=1", self, a.iid, acquired.Lock.Generation, released.Lock.Generation, released.ETag, first200)
	g2Stopped(t, g2Peer(t, g2RPC{Action: "thaw"}), g2Host)
	frozen = false
	// One request provides demand. The latched B host discovers the real A
	// lease and then must make no more lease-recovery calls without another request.
	start := time.Now()
	g2LossCheck(t, direct, "foreign-discovery-demand")
	t.Log("FROZEN_HOLDER_REFUSAL basis=holder-own-C1-after-pause-loss-and-resume")
	g2Wait(t, "first foreign discovery", 5*time.Second, func() bool {
		return g2LossReads(storage.snapshot(), os.Getenv("G2_B_IP"), g2Host, start) > 0
	})
	// The observer records completion after proxying the response. Allow its
	// worker to consume that response; do not send another tenant request.
	time.Sleep(250 * time.Millisecond)
	quiet := time.Now()
	time.Sleep(65 * time.Second)
	storage.loss.mu.Lock()
	arrivals := slices.Clone(storage.loss.arrivals)
	storage.loss.mu.Unlock()
	attempts, otherReads := g2LossQuietCalls(arrivals, os.Getenv("G2_B_IP"), g2Host, quiet)
	for _, event := range otherReads {
		t.Logf("NO_DEMAND_OTHER_HOST_READ method=%s path=%s at=%s", event.Method, event.Path, event.At.UTC().Format(time.RFC3339Nano))
	}
	reads := g2LossReads(storage.snapshot(), os.Getenv("G2_B_IP"), g2Host, start)
	if attempts != 0 || reads != 1 {
		t.Fatalf("no-demand foreign holder: first_attempt_reads=%d later_s3_calls=%d counter_scope=lease-recovery", reads, attempts)
	}
	t.Logf("CASE no-demand-no-s3 PASS scope=completed-stop first_attempt_reads=%d later_s3_calls=%d counter_scope=lease-recovery other_host_reads=%d window=65s", reads, attempts, len(otherReads))
	delivery := g2Served(t, direct, "foreign-holder-http-recovery", g2Host, self, func() { g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host) })
	g2Stopped(t, g2Peer(t, g2RPC{Action: "state"}), g2Host)
	if delivery.Deliveries[g2LossNewHolderID] != 1 {
		t.Fatalf("new holder POST replayed after B thawed: %v", delivery.Deliveries)
	}
}
