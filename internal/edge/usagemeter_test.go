package edge

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestUsageMeterRecordAndDrain(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", App: "hello", Account: "bab"}
	m.Record(rt, 1, 100)
	m.Record(rt, 1, 50)
	m.Record(registry.Route{Host: "b.example.com", App: "site"}, 1, 10) // Account "" -> release.OpsAccount

	got := m.Drain()
	a := got["a.example.com"]
	if a.Requests != 2 || a.BytesOut != 150 || a.Account != "bab" || a.App != "hello" {
		t.Fatalf("a row = %+v", a)
	}
	if got["b.example.com"].Account != release.OpsAccount {
		t.Fatalf("b row = %+v", got["b.example.com"])
	}
	if again := m.Drain(); len(again) != 0 {
		t.Fatalf("drain did not reset: %+v", again)
	}
}

func TestUsageMeterConcurrent(t *testing.T) {
	m := NewUsageMeter()
	rt := registry.Route{Host: "a.example.com", App: "hello", Account: "bab"}
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				m.Record(rt, 1, 10)
			}
		}()
	}
	wg.Wait()
	row := m.Drain()["a.example.com"]
	if row.Requests != 5000 || row.BytesOut != 50000 {
		t.Fatalf("row = %+v", row)
	}
}

func TestCountingWriterCountsBytes(t *testing.T) {
	var n int64
	rec := httptest.NewRecorder()
	w := &countingWriter{ResponseWriter: rec, n: &n}
	w.WriteHeader(http.StatusTeapot)
	w.Write([]byte("hello "))
	w.Write([]byte("world"))
	if n != 11 {
		t.Fatalf("counted %d bytes", n)
	}
	if rec.Code != http.StatusTeapot || rec.Body.String() != "hello world" {
		t.Fatalf("forwarding broken: %d %q", rec.Code, rec.Body.String())
	}
}
