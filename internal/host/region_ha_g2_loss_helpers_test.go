//go:build linux && rootrunner

package host

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
)

func TestG2LossPauseRelease(t *testing.T) {
	b := g2State{Ref: "B", IID: "i-b"}
	for _, tt := range []struct {
		name    string
		change  func(*hafresh.View)
		wantErr bool
	}{
		{"clean", func(*hafresh.View) {}, false},
		{"unclean-after-pause", func(v *hafresh.View) { v.Lock.Release.Clean = false }, false},
		{"absent", func(v *hafresh.View) { v.Absent = true }, true},
		{"held", func(v *hafresh.View) { v.Lock.Release = nil }, true},
		{"wrong-iid", func(v *hafresh.View) { v.Lock.Release.IID = "i-a" }, true},
		{"wrong-box", func(v *hafresh.View) { v.Lock.Release.Box = "A" }, true},
		{"wrong-owner", func(v *hafresh.View) { v.Lock.Owner = "held-by-B" }, true},
		{"old-generation", func(v *hafresh.View) { v.Lock.Generation = 0 }, true},
		{"previous-generation", func(v *hafresh.View) { v.Lock.Generation = 1 }, true},
		{"missing-etag", func(v *hafresh.View) { v.ETag = "" }, true},
		{"empty-quoted-etag", func(v *hafresh.View) { v.ETag = `""` }, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := hafresh.Marker{V: 1, Box: b.Ref, IID: b.IID, Clean: true}
			v := hafresh.View{Lock: hafresh.Lock{Generation: 2, Owner: hafresh.MarkerOwner(m), Release: &m}, ETag: `"marker-etag"`}
			tt.change(&v)
			if err := g2LossPauseRelease(v, b, 1); (err != nil) != tt.wantErr {
				t.Fatalf("error=%v wantErr=%t", err, tt.wantErr)
			}
		})
	}
}

func TestG2LossHopClientRefreshesSignature(t *testing.T) {
	mesh := []byte("fixture-mesh-key")
	now := time.Unix(1000, 0)
	calls := 0
	client := &http.Client{Transport: g2RoundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		timestamp, signature, ok := strings.Cut(request.Header.Get("X-Carlos-Hop-Auth"), ":")
		mac := hmac.New(sha256.New, mesh)
		mac.Write([]byte(g2Host + "\n" + timestamp))
		if !ok || request.Header.Get("X-Carlos-Hop") != "1" || timestamp != strconv.FormatInt(now.Unix(), 10) || signature != hex.EncodeToString(mac.Sum(nil)) {
			t.Errorf("stale or invalid hop at %s: %v", now, request.Header)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok"))}, nil
	})}
	signed := g2LossHopClient(client, mesh, func() time.Time { return now })
	request, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+g2Host+"/", nil)
	g2Must(t, err)
	for _, seconds := range []int64{0, 31, 59} {
		now = time.Unix(1000+seconds, 0)
		response, err := signed.Do(request)
		g2Must(t, err)
		response.Body.Close()
	}
	if calls != 3 || request.Header.Get("X-Carlos-Hop-Auth") != "" {
		t.Fatalf("calls=%d original headers=%v", calls, request.Header)
	}
}

func TestG2LossNewHolderResponse(t *testing.T) {
	for _, tt := range []struct {
		name, ref string
		count     int
		wantErr   bool
	}{
		{"once-on-A", "A", 1, false},
		{"missing", "A", 0, true},
		{"replayed", "A", 2, true},
		{"wrong-holder", "B", 1, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := g2Response{Status: http.StatusOK, Body: []byte(fmt.Sprintf(
				`{"ref":%q,"pid":7,"cgroup":"carlos-instance","deliveries":{%q:%d}}`, tt.ref, g2LossNewHolderID, tt.count))}
			if err := g2LossNewHolderResponse(response, "A"); (err != nil) != tt.wantErr {
				t.Fatalf("response=%s error=%v wantErr=%t", response.Body, err, tt.wantErr)
			}
		})
	}
}

func TestG2LossLBHealthRequest(t *testing.T) {
	const ip = "10.0.0.2"
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodGet || r.Host != ip || r.URL.Path != "/.carlos/lb-health" || r.TLS != nil {
					t.Errorf("not an NLB health request: method=%s host=%s url=%s tls=%v", r.Method, r.Host, r.URL, r.TLS)
				}
				w.Header().Set("Location", "/tenant")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("health"))
			}))
			defer server.Close()
			transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != net.JoinHostPort(ip, "80") {
					t.Errorf("health dial=%s, want %s:80", address, ip)
				}
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}}
			defer transport.CloseIdleConnections()
			response := g2LossLBHealth(t.Context(), &http.Client{Transport: transport}, ip)
			if response.Err != nil || response.Status != status || string(response.Body) != "health" || requests != 1 {
				t.Fatalf("health response=%+v requests=%d", response, requests)
			}
		})
	}
}

func TestG2LossLBHealthUnchanged(t *testing.T) {
	healthy := g2Response{Status: http.StatusOK, Body: []byte("ok\n")}
	hosting := g2Response{Status: http.StatusServiceUnavailable, Body: []byte("unavailable: hosting\n")}
	for _, tt := range []struct {
		name           string
		before, during g2Response
		wantErr        bool
	}{
		{"healthy", healthy, healthy, false},
		{"hosting-before-and-during-loss", hosting, hosting, false},
		{"status-changed", healthy, g2Response{Status: http.StatusServiceUnavailable, Body: healthy.Body}, true},
		{"status-improved", hosting, g2Response{Status: http.StatusOK, Body: hosting.Body}, true},
		{"body-changed", healthy, g2Response{Status: http.StatusOK, Body: []byte("unavailable: hosting\n")}, true},
		{"condition-changed", hosting, g2Response{Status: http.StatusServiceUnavailable, Body: []byte("unavailable: draining\n")}, true},
		{"body-whitespace-changed", healthy, g2Response{Status: http.StatusOK, Body: []byte("ok")}, true},
		{"baseline-read-error", g2Response{Status: http.StatusOK, Body: healthy.Body, Err: io.ErrUnexpectedEOF}, healthy, true},
		{"loss-read-error", healthy, g2Response{Status: http.StatusOK, Body: healthy.Body, Err: io.ErrUnexpectedEOF}, true},
		{"both-transport-errors", g2Response{Err: context.DeadlineExceeded}, g2Response{Err: context.DeadlineExceeded}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := g2LossLBHealthUnchanged(tt.before, tt.during); (err != nil) != tt.wantErr {
				t.Fatalf("before=%+v during=%+v error=%v wantErr=%v", tt.before, tt.during, err, tt.wantErr)
			}
		})
	}
}

func TestG2LossRenewalTiming(t *testing.T) {
	start := time.Now()
	for _, tt := range []struct {
		name      string
		elapsed   time.Duration
		safeAfter time.Duration
		wantErr   bool
	}{
		{"lower-bound", 29 * time.Second, time.Minute, false},
		{"too-early", 29*time.Second - time.Nanosecond, time.Minute, true},
		{"exact-budget", 30 * time.Second, time.Minute, false},
		{"run-5", 30001728686 * time.Nanosecond, time.Minute, false},
		{"slack-limit", 31 * time.Second, time.Minute, false},
		{"beyond-slack", 31*time.Second + time.Nanosecond, time.Minute, true},
		{"before-safe-until", 31 * time.Second, 31*time.Second + time.Nanosecond, false},
		{"at-safe-until", 30 * time.Second, 30 * time.Second, true},
		{"after-safe-until", 30 * time.Second, 30*time.Second - time.Nanosecond, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			renewal := g2LossFaultEvent{
				g2S3Event:   g2S3Event{At: start},
				CancelledAt: start.Add(tt.elapsed),
			}
			if err := g2LossRenewalTiming(renewal, start.Add(tt.safeAfter)); (err != nil) != tt.wantErr {
				t.Fatalf("elapsed=%s safe_after=%s error=%v wantErr=%v", tt.elapsed, tt.safeAfter, err, tt.wantErr)
			}
		})
	}
}

func TestG2LossLatencyAssertion(t *testing.T) {
	response := g2Response{Status: 503, Headers: http.Header{"Retry-After": {"10"}, "X-Carlos-Holder": {"none"}}, Body: []byte(g2C1Body), Elapsed: time.Millisecond}
	if err := g2LossRefusal(response); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"slow", "body", "status", "holder", "retry"} {
		t.Run(mode, func(t *testing.T) {
			bad := response
			bad.Headers = response.Headers.Clone()
			switch mode {
			case "slow":
				bad.Elapsed = time.Second
			case "body":
				bad.Body = []byte("wrong")
			case "status":
				bad.Status = 200
			case "holder":
				bad.Headers.Set("X-Carlos-Holder", "somewhere")
			case "retry":
				bad.Headers.Set("Retry-After", "1")
			}
			if g2LossRefusal(bad) == nil {
				t.Fatal("invalid refusal accepted")
			}
		})
	}
}

func TestG2LossFaultScopeAndCancellation(t *testing.T) {
	fault := newG2LossFault()
	fault.arm("10.0.0.2", "/bucket/instances/host/")
	for _, tc := range []struct {
		source, path string
		blocked      bool
	}{
		{"10.0.0.2", "/bucket/instances/host/lock.json", true},
		{"10.0.0.1", "/bucket/instances/host/lock.json", false},
		{"10.0.0.2", "/bucket/instances/other/lock.json", false},
		{"10.0.0.2", "/deployment/status/boxes/b.json", false},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		event := g2S3Event{Source: tc.source, Path: tc.path, Method: "PUT", At: time.Now()}
		blocked := fault.wait(ctx, event)
		if blocked != tc.blocked {
			t.Fatalf("%+v: blocked %t", tc, blocked)
		}
	}
	events := fault.snapshot()
	if len(events) != 1 || events[0].CancelledAt.IsZero() {
		t.Fatalf("cancellation not recorded: %+v", events)
	}
	fault.restore()
	if fault.wait(context.Background(), g2S3Event{Source: "10.0.0.2", Path: "/bucket/instances/host/lock.json"}) {
		t.Fatal("restore left fault armed")
	}
}

func TestG2LossG5Attribution(t *testing.T) {
	chain := "goroutine 1 [sync.Mutex.Lock]:\nsync.(*Mutex).lockSlow(\n" +
		"github.com/benbjohnson/litestream.(*Replica).Sync(\n" +
		"github.com/benbjohnson/litestream.(*DB).SyncAndWait(\n" +
		"github.com/carlosframework/platform/internal/lease.(*Replicator).finalize(\n"
	if !g2LossG5Stack(chain) {
		t.Fatal("real final sync chain not recognized")
	}
	for _, fragment := range []string{"(*Mutex).lockSlow(", "(*Replica).Sync(", "(*DB).SyncAndWait(", "(*Replicator).finalize("} {
		if g2LossG5Stack(strings.ReplaceAll(chain, fragment, "other")) {
			t.Fatalf("accepted missing %s", fragment)
		}
	}
	if g2LossG5Stack(strings.ReplaceAll(chain, "github.com/carlosframework", "goroutine 2 [running]:\ngithub.com/carlosframework")) {
		t.Fatal("combined unrelated goroutines into G5 evidence")
	}
}

func TestG2LossRequestCensus(t *testing.T) {
	now := time.Now()
	events := []g2S3Event{
		{At: now, Source: "peer", Method: "GET", Path: "/" + g2Data + "/instances/h/lock.json"},
		{At: now.Add(-time.Second), Source: "peer", Method: "GET", Path: "/" + g2Data + "/instances/h/lock.json"},
		{At: now, Source: "audit", Method: "GET", Path: "/" + g2Data + "/instances/h/lock.json"},
		{At: now, Source: "peer", Method: "PUT", Path: "/" + g2Data + "/instances/h/lock.json"},
		{At: now, Source: "peer", Method: "GET", Path: "/" + g2Data + "/instances/other/lock.json"},
	}
	if got := g2LossReads(events, "peer", "h", now); got != 1 {
		t.Fatalf("reads=%d", got)
	}
}

func TestG2LossQuietCalls(t *testing.T) {
	now := time.Now()
	prefix := "/" + g2Data + "/instances/h/"
	for _, tt := range []struct {
		name, method, path, source string
		at                         time.Time
		release                    bool
		status, attempts, reads    int
	}{
		{"discovery", "GET", prefix + "lock.json", "peer", now, false, 200, 1, 0},
		{"failed-discovery", "GET", prefix + "lock.json", "peer", now, false, 503, 1, 0},
		{"unfinished-discovery", "GET", prefix + "lock.json", "peer", now, false, 0, 1, 0},
		{"acquire", "PUT", prefix + "lock.json", "peer", now, false, 200, 1, 0},
		{"refused-acquire", "PUT", prefix + "lock.json", "peer", now, false, 412, 1, 0},
		{"owed-marker", "PUT", prefix + "lock.json", "peer", now, true, 0, 1, 0},
		{"build-state-refresh", "GET", prefix + "build-state.json", "peer", now, false, 200, 0, 1},
		{"files-read", "GET", prefix + "files/manifest.json", "peer", now, false, 0, 0, 1},
		{"metadata-read", "HEAD", prefix + "build-state.json", "peer", now, false, 200, 0, 1},
		{"instance-record", "GET", "/" + g2Deploy + "/apps/" + g2Account + "/" + g2App + "/instances/h.json", "peer", now, false, 200, 0, 1},
		{"incarnation", "GET", "/" + g2Deploy + "/control/host-incarnations/h.json", "peer", now, false, 200, 0, 1},
		{"other-host", "GET", "/" + g2Data + "/instances/h-other/lock.json", "peer", now, false, 200, 0, 0},
		{"other-record", "GET", "/" + g2Deploy + "/control/host-incarnations/other-h.json", "peer", now, false, 200, 0, 0},
		{"other-source", "PUT", prefix + "lock.json", "audit", now, false, 200, 0, 0},
		{"other-source-read", "GET", prefix + "build-state.json", "audit", now, false, 200, 0, 0},
		{"before-window", "GET", prefix + "lock.json", "peer", now.Add(-time.Nanosecond), false, 200, 0, 0},
		{"read-before-window", "GET", prefix + "build-state.json", "peer", now.Add(-time.Nanosecond), false, 200, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			event := g2S3Event{At: tt.at, Source: tt.source, Method: tt.method, Path: tt.path, Release: tt.release, Status: tt.status}
			attempts, reads := g2LossQuietCalls([]g2S3Event{event}, "peer", "h", now)
			if attempts != tt.attempts || len(reads) != tt.reads {
				t.Fatalf("attempts=%d other_reads=%d, want %d/%d", attempts, len(reads), tt.attempts, tt.reads)
			}
			if len(reads) != 0 && reads[0] != event {
				t.Fatalf("read evidence changed: got %+v want %+v", reads[0], event)
			}
		})
	}
}

func TestG2LossSlowResponseTiming(t *testing.T) {
	for _, tt := range []struct {
		name    string
		elapsed time.Duration
		wait    string
		count   int
		status  int
		wantErr bool
	}{
		{"run-3", 20009475044 * time.Nanosecond, "20s", 1, 200, false},
		{"run-4", 19978219634 * time.Nanosecond, "20s", 1, 200, false},
		{"run-11", 19833863379 * time.Nanosecond, "20.000157656s", 1, 200, false},
		{"independent-clocks", 19 * time.Second, "21s", 1, 200, false},
		{"lower-bound", 15 * time.Second, "20s", 1, 200, false},
		{"early-client", 15*time.Second - time.Nanosecond, "20s", 1, 200, true},
		{"delayed-client", 25*time.Second + time.Nanosecond, "20s", 1, 200, false},
		{"short-fixture-wait", 20 * time.Second, "19.99s", 1, 200, true},
		{"missing-fixture-wait", 20 * time.Second, "", 1, 200, true},
		{"invalid-fixture-wait", 20 * time.Second, "invalid", 1, 200, true},
		{"replay", 20 * time.Second, "20s", 2, 200, true},
		{"missing-commit", 20 * time.Second, "20s", 0, 200, true},
		{"refusal", 20 * time.Second, "20s", 1, 503, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := g2Response{
				Status: tt.status, Elapsed: tt.elapsed,
				Headers: http.Header{"X-G2-Slow-Wait": {tt.wait}},
				Body:    []byte(fmt.Sprintf(`{"ref":"holder","pid":7,"cgroup":"carlos-instance","deliveries":{"slow-post":%d,"cancel-post":1}}`, tt.count)),
			}
			if err := g2LossSlowResponse(response, "holder"); (err != nil) != tt.wantErr {
				t.Fatalf("error=%v, wantErr=%v", err, tt.wantErr)
			}
		})
	}
}

func TestG2LossTenantCommitsBeforeSlowHeaders(t *testing.T) {
	dir := t.TempDir()
	socket, dbpath := filepath.Join(dir, "slow.sock"), filepath.Join(dir, "slow.db")
	binary, err := os.Executable()
	g2Must(t, err)
	cmd := exec.Command(binary, "--db", dbpath, "--socket", socket)
	cmd.Dir, cmd.Env = dir, []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	g2Must(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 25 * time.Second}
	g2Wait(t, "fixture tenant", 10*time.Second, func() bool {
		response, err := client.Get("http://tenant/")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == 200
	})
	db, err := sql.Open("sqlite", dbpath)
	g2Must(t, err)
	defer db.Close()
	completed := make(chan error, 1)
	start := time.Now()
	go func() {
		response, err := client.Post("http://tenant/slow", "text/plain", strings.NewReader("slow-once"))
		if err == nil {
			response.Body.Close()
			if response.StatusCode != 200 {
				err = fmt.Errorf("status %d", response.StatusCode)
			}
			wait, parseErr := time.ParseDuration(response.Header.Get("X-G2-Slow-Wait"))
			if parseErr != nil || wait < 20*time.Second {
				err = fmt.Errorf("fixture wait=%s parse=%v", wait, parseErr)
			}
		}
		completed <- err
	}()
	g2Wait(t, "commit before headers", 2*time.Second, func() bool {
		var n int
		return db.QueryRow("SELECT deliveries FROM deliveries WHERE id='slow-once'").Scan(&n) == nil && n == 1
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "POST", "http://tenant/slow", strings.NewReader("cancel-once"))
	g2Must(t, err)
	response, err := client.Do(request)
	if err == nil {
		response.Body.Close()
		t.Fatal("slow request did not cancel")
	}
	select {
	case err := <-completed:
		t.Fatalf("headers arrived early after %s: %v", time.Since(start), err)
	default:
	}
	g2Must(t, <-completed)
	if elapsed := time.Since(start); elapsed < 20*time.Second || elapsed > 25*time.Second {
		t.Fatalf("slow headers elapsed=%s", elapsed)
	}
	for _, id := range []string{"slow-once", "cancel-once"} {
		var n int
		g2Must(t, db.QueryRow("SELECT deliveries FROM deliveries WHERE id=?", id).Scan(&n))
		if n != 1 {
			t.Fatalf("id=%s count=%d", id, n)
		}
	}
}

func TestG2LossOwedHostScope(t *testing.T) {
	raw := `{"Bucket":"g2fix-data","Key":"instances/one/lock.json"}`
	if !g2LossOwed([]string{raw}, "one") || g2LossOwed([]string{raw}, "two") || g2LossOwed([]string{"invalid"}, "one") {
		t.Fatal("owed host scope mismatch")
	}
}

func TestG2LossAcquisitionObservation(t *testing.T) {
	at := time.Now()
	good := g2S3Event{At: at, Source: "peer", Method: "PUT", Path: "/" + g2Data + "/instances/" + g2Host + "/lock.json", Status: 200, ResultETag: `"initial"`}
	for _, mode := range []string{"match", "source", "host", "method", "failed", "unfinished", "release", "etag", "missing-time", "missing-etag"} {
		t.Run(mode, func(t *testing.T) {
			event := good
			etag := "initial"
			switch mode {
			case "source":
				event.Source = "other"
			case "host":
				event.Path = "/" + g2Data + "/instances/other/lock.json"
			case "method":
				event.Method = "GET"
			case "failed":
				event.Status = 503
			case "unfinished":
				event.Status = 0
			case "release":
				event.Release = true
			case "etag":
				event.ResultETag = "other"
			case "missing-time":
				event.At = time.Time{}
			case "missing-etag":
				event.ResultETag, etag = "", ""
			}
			got, err := g2LossAcquisitionObservation([]g2S3Event{event}, "peer", g2Host, etag)
			if mode == "match" {
				if err != nil || got != at {
					t.Fatalf("got=%s error=%v", got, err)
				}
			} else if err == nil {
				t.Fatalf("accepted %s: %s", mode, got)
			}
		})
	}
	if _, err := g2LossAcquisitionObservation(nil, "peer", g2Host, "initial"); err == nil {
		t.Fatal("accepted missing acquisition")
	}
}
