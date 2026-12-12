package fakevendor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// TestCheckListen: only a literal loopback IP with a numeric port is
// accepted; everything else is refused with the one message, before
// anything binds.
func TestCheckListen(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:9911":    "127.0.0.1:9911",
		"127.1.2.3:0":       "127.1.2.3:0",
		"127.255.255.254:1": "127.255.255.254:1",
		"[::1]:9911":        "[::1]:9911",
		"[0:0::1]:65535":    "[::1]:65535",
	} {
		got, err := fakevendor.CheckListen(addr)
		if err != nil || got != want {
			t.Errorf("CheckListen(%q) = %q, %v; want %q", addr, got, err, want)
		}
	}
	for _, addr := range []string{
		"",
		":9911",
		"0.0.0.0:9911",
		"[::]:9911",
		"localhost:9911",
		"example.com:443",
		"10.0.0.5:9911",
		"100.64.0.1:9911",
		"192.168.1.10:9911",
		"[fe80::1]:9911",
		"[::1%lo]:9911",
		"[::ffff:127.0.0.1]:9911",
		"127.0.0.1",
		"127.0.0.1:",
		"127.0.0.1:http",
		"127.0.0.1:65536",
		"127.0.0.1:-1",
		"127.0.0.1:09911",
		"127.0.0.01:9911",
		"*:9911",
	} {
		want := fmt.Sprintf(fakevendor.MsgNotLoopback, addr)
		if got, err := fakevendor.CheckListen(addr); err == nil || err.Error() != want || got != "" {
			t.Errorf("CheckListen(%q) = %q, %v; want the refusal %q", addr, got, err, want)
		}
		if ln, err := fakevendor.Listen(addr); err == nil || err.Error() != want {
			if ln != nil {
				ln.Close()
			}
			t.Errorf("Listen(%q): %v; want the refusal", addr, err)
		}
	}
	if strings.ContainsRune(fakevendor.MsgNotLoopback, '—') {
		t.Error("em dash in the refusal")
	}
}

// serve runs Serve on a loopback port until the test ends, and returns
// the API root and a stop that waits for Serve's result.
func serve(t *testing.T) (string, func() error) {
	t.Helper()
	return serveScripts(t, nil)
}

// serveScripts is serve with scripts.
func serveScripts(t *testing.T, scripts *fakevendor.Scripts) (string, func() error) {
	t.Helper()
	ln, err := fakevendor.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- fakevendor.Serve(ctx, ln, scripts) }()
	stopped := false
	stop := func() error {
		cancel()
		if stopped {
			return nil
		}
		stopped = true
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("Serve did not return within 10 s")
		}
	}
	t.Cleanup(func() { _ = stop() })
	return "http://" + ln.Addr().String() + "/v1", stop
}

func send(t *testing.T, baseURL string, stream bool) *vendor.Response {
	t.Helper()
	v, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: baseURL, Key: func() string { return "dev" }})
	if err != nil {
		t.Fatalf("NewHTTP(%s): %v", baseURL, err)
	}
	body := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	if stream {
		body = `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true}}`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	resp, err := v.Send(ctx, vendor.Request{Body: []byte(body), Stream: stream})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// TestServeAnswersWithUsage: the served fake, reached by the gateway's
// own vendor client over loopback http, answers a stream with the default
// chunks, its usage and [DONE], and a plain request with one body carrying
// the same usage. Serve stops cleanly when its ctx ends, and the port
// closes.
func TestServeAnswersWithUsage(t *testing.T) {
	base, stop := serve(t)

	resp := send(t, base, true)
	sr := wire.NewSSEReader(resp.Body, 1<<20)
	rw := &wire.StreamRewriter{Alias: "alias", ClientUsage: true}
	var content strings.Builder
	var usage *wire.Usage
	done := false
	for {
		ev, err := sr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("stream: %v", err)
		}
		if string(ev) == "[DONE]" {
			done = true
			continue
		}
		out, u, err := rw.Event(ev)
		if err != nil {
			t.Fatalf("event %s: %v", ev, err)
		}
		if u != nil {
			usage = u
		}
		var chunk struct {
			Choices []struct {
				Delta struct{ Content string }
			}
		}
		if err := json.Unmarshal(out, &chunk); err != nil {
			t.Fatalf("chunk %s: %v", out, err)
		}
		for _, c := range chunk.Choices {
			content.WriteString(c.Delta.Content)
		}
	}
	if !done || usage == nil || *usage != fakevendor.DefaultUsage() || content.String() != strings.Join(fakevendor.DefaultChunks(), "") {
		t.Fatalf("stream: done %v, usage %+v, content %q; want [DONE], %+v, %q",
			done, usage, content.String(), fakevendor.DefaultUsage(), strings.Join(fakevendor.DefaultChunks(), ""))
	}
	if resp.RequestID == "" {
		t.Error("no X-Request-Id")
	}

	plain := send(t, base, false)
	b, err := io.ReadAll(plain.Body)
	if err != nil {
		t.Fatal(err)
	}
	if _, u, err := wire.RewriteResponse(b, "alias"); err != nil || u == nil || *u != fakevendor.DefaultUsage() {
		t.Fatalf("RewriteResponse(%s): usage %+v, %v", b, u, err)
	}

	if err := stop(); err != nil {
		t.Fatalf("Serve: %v, want a clean stop", err)
	}
	addr := strings.TrimSuffix(strings.TrimPrefix(base, "http://"), "/v1")
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatalf("%s still accepts connections after Serve returned", addr)
	}
}

// A body of exactly 16 MiB is answered; one byte more is 413 with no
// completion, never an empty 200 (Astra r1 P2-3).
func TestServeBoundsTheBody(t *testing.T) {
	base, _ := serve(t)
	const limit = 16 << 20
	head := `{"model":"m","messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		size int
		want int
	}{{limit, http.StatusOK}, {limit + 1, http.StatusRequestEntityTooLarge}} {
		body := head + strings.Repeat(" ", tc.size-len(head))
		resp, err := http.Post(base+"/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("%d bytes: %v", tc.size, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Fatalf("%d bytes: %d %s, want %d", tc.size, resp.StatusCode, b, tc.want)
		}
		if tc.want == http.StatusOK {
			if _, u, err := wire.RewriteResponse(b, "alias"); err != nil || u == nil {
				t.Fatalf("%d bytes: body %.200s: usage %v, %v", tc.size, b, u, err)
			}
		}
	}
}
