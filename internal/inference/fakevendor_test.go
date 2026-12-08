package inference

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/vendor"
)

// The dev fake vendor, served as carlos inference fake-vendor serves it
// (fakevendor.Listen and Serve on a loopback port), behind the real
// gateway through the real vendor client over plain http: a stream
// arrives whole under the alias, with the fake's usage, and a plain
// request answers 200 with its usage; both settle on the fake's figures.
func TestGatewayAgainstFakeVendor(t *testing.T) {
	ln, err := fakevendor.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- fakevendor.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	v, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: "http://" + ln.Addr().String() + "/v1", Key: func() string { return "dev" }})
	if err != nil {
		t.Fatal(err)
	}
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.Vendors["v"] = v }))

	s := rs.startStream(rs.key, streamBody(true))
	var content strings.Builder
	var usage *struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
	}
	for _, ev := range s.wantCleanEnd(t) {
		if string(ev) == "[DONE]" {
			continue
		}
		var c struct {
			Model   string
			Choices []struct{ Delta struct{ Content string } }
			Usage   *struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
			}
		}
		if err := json.Unmarshal(ev, &c); err != nil || c.Model != "fast" {
			t.Fatalf("event %s: %v, want a chunk under the alias fast", ev, err)
		}
		for _, ch := range c.Choices {
			content.WriteString(ch.Delta.Content)
		}
		if c.Usage != nil {
			usage = c.Usage
		}
	}
	du := fakevendor.DefaultUsage()
	if content.String() != strings.Join(fakevendor.DefaultChunks(), "") || usage == nil ||
		usage.Prompt != du.Prompt || usage.Completion != du.Completion {
		t.Fatalf("stream content %q usage %+v, want %q and the fake's usage", content.String(), usage, strings.Join(fakevendor.DefaultChunks(), ""))
	}

	r := rs.post(rs.key, chatBody("fast", ""))
	wantOK(t, r)
	var body struct {
		Usage *struct {
			Prompt int64 `json:"prompt_tokens"`
		}
	}
	if err := json.Unmarshal(r.body, &body); err != nil || body.Usage == nil || body.Usage.Prompt != du.Prompt {
		t.Fatalf("plain body %s: %v, want the fake's usage", r.body, err)
	}
	rs.quiesce()
	all := rs.settlements()
	if len(all) != 2 {
		t.Fatalf("%d settlements, want 2", len(all))
	}
	for _, st := range all {
		wantUsage75(t, st)
	}
	if got := rs.available("acme"); got != startBalance-2*75 {
		t.Fatalf("available %d, want %d", got, startBalance-2*75)
	}
}
