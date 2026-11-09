package instancectl

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
)

var _ interface {
	BuildDemo(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error)
	DemoBuildReadiness(context.Context) (demobuild.WorkerReady, error)
} = (*Client)(nil)

func TestDemoBuildOff(t *testing.T) {
	s := new(Server)
	for _, p := range []string{"/demo-build", "/demo-build/ready"} {
		r := httptest.NewRequest("POST", p, strings.NewReader("{}"))
		if strings.HasSuffix(p, "ready") {
			r.Method = "GET"
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("off route: %s: %d", p, w.Code)
		}
	}
}

type startupBuilder struct {
	entered chan struct{}
	release chan struct{}
	done    chan struct{}
	fail    bool
	ready   atomic.Bool
}

func (b *startupBuilder) Initialize(ctx context.Context) error {
	defer close(b.done)
	close(b.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
	}
	if b.fail {
		return demobuild.ErrBuild
	}
	b.ready.Store(true)
	return nil
}
func (b *startupBuilder) Readiness(context.Context) (demobuild.WorkerReady, error) {
	if !b.ready.Load() {
		return demobuild.WorkerReady{}, demobuild.ErrBuild
	}
	return demobuild.WorkerReady{Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("b", 64), Slots: 1}, nil
}
func (b *startupBuilder) GrantDeadline([]byte) (time.Time, error) {
	return time.Time{}, demobuild.ErrJob
}
func (b *startupBuilder) Build(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error) {
	return demobuild.BuildOutput{}, demobuild.ErrBuild
}

func TestDemoBuildStartupKeepsInstanceVerbsServed(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "unavailable", "cancel"} {
		t.Run(outcome, func(t *testing.T) {
			b := &startupBuilder{entered: make(chan struct{}), release: make(chan struct{}), done: make(chan struct{}), fail: outcome == "failure"}
			s := &Server{CgroupRoot: t.TempDir(), DropInDir: t.TempDir(), removeSandbox: func(string) error { return nil }, DemoBox: true, PeerOK: func(net.Conn) error { return nil }, Systemctl: new(fakeCtl).run}
			if outcome != "unavailable" {
				s.DemoBuilder = b
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			stopped := make(chan error, 1)
			go func() { stopped <- s.Serve(ctx, ln) }()
			t.Cleanup(func() {
				cancel()
				ln.Close()
				if err := <-stopped; err != nil {
					t.Error(err)
				}
			})
			c := &http.Client{Timeout: time.Second}
			defer c.CloseIdleConnections()
			url := "http://" + ln.Addr().String()
			check := func(method, path string, want int) string {
				t.Helper()
				req, _ := http.NewRequest(method, url+path, nil)
				resp, err := c.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != want {
					t.Fatalf("%s: status=%d want=%d body=%s", path, resp.StatusCode, want, body)
				}
				return string(body)
			}
			ordinary := func() {
				t.Helper()
				check("POST", "/stop?host=shop.example.com&role=run", http.StatusNoContent)
				check("POST", "/reset?host=shop.example.com&role=run", http.StatusNoContent)
			}
			ordinary()
			if outcome != "unavailable" {
				select {
				case <-b.entered:
				case <-time.After(time.Second):
					t.Fatal("Serve did not initialize worker")
				}
			}
			if body := check("GET", "/demo-build/ready", 503); strings.Contains(body, "anonymous-demo-v1") {
				t.Fatal("advertised while pending")
			}
			check("POST", "/demo-build", 503)
			if outcome == "unavailable" {
				return
			}
			if outcome == "cancel" {
				cancel()
				select {
				case <-b.done:
				case <-time.After(time.Second):
					t.Fatal("worker initialization survived server cancellation")
				}
				if b.ready.Load() {
					t.Fatal("canceled initialization advertised ready")
				}
				return
			}
			close(b.release)
			<-b.done
			ordinary()
			want := 503
			if outcome == "success" {
				want = 200
			}
			body := check("GET", "/demo-build/ready", want)
			if strings.Contains(body, "anonymous-demo-v1") != (outcome == "success") {
				t.Fatal("wrong capability", body)
			}
			if outcome == "failure" {
				check("POST", "/demo-build", 503)
			}
		})
	}
}
