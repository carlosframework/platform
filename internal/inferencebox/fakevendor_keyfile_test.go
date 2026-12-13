package inferencebox

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/fakevendor"
	"github.com/carlosframework/platform/internal/inference/vendor"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// A dev box's key file names the fake vendor (carlos inference
// fake-vendor) at its loopback http URL: the file loads, and the vendor
// Serve builds from it reaches the fake and gets its usage.
func TestKeyFileLoadsTheFakeVendor(t *testing.T) {
	ln, err := fakevendor.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- fakevendor.Serve(ctx, ln, nil) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})

	rootOwned(t)
	p := keyFilePath(t)
	base := "http://" + ln.Addr().String() + "/v1"
	writeFile(t, p, doc(t, base, "dev", &wire.Caps{}), 0o640)
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatalf("LoadKeyFile with base_url %s: %v", base, err)
	}
	if got := k.BaseURL("openai"); got != base {
		t.Fatalf("BaseURL = %q, want %q", got, base)
	}
	v, err := vendor.NewHTTP(vendor.HTTPConfig{BaseURL: k.BaseURL("openai"), Key: k.Key("openai"), Caps: k.Caps("openai")})
	if err != nil {
		t.Fatalf("NewHTTP: %v", err)
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	resp, err := v.Send(sctx, vendor.Request{Body: []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if _, u, err := wire.RewriteResponse(b, "alias"); err != nil || u == nil || *u != fakevendor.DefaultUsage() {
		t.Fatalf("the fake's answer %s: usage %+v, %v", b, u, err)
	}
}
