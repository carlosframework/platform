package ledger

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func chainOf(t *testing.T, st release.Store, n int) {
	t.Helper()
	for i := range n {
		at := func() time.Time { return fixedNow().Add(time.Duration(i) * time.Minute) }
		if _, err := Append(context.Background(), st, "bab", "platform", "carbon",
			"w", json.RawMessage(`{"i":`+string(rune('0'+i))+`}`), at); err != nil {
			t.Fatal(err)
		}
	}
}

func TestVerifyGoodChain(t *testing.T) {
	st := release.NewDirStore(t.TempDir())
	chainOf(t, st, 3)
	res, err := Verify(context.Background(), StoreGetter(st), "bab", "platform", "carbon")
	if err != nil {
		t.Fatal(err)
	}
	if res.Count != 3 {
		t.Fatalf("count = %d, want 3", res.Count)
	}
}

func TestVerifyDetectsTamper(t *testing.T) {
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	chainOf(t, st, 3)
	// Flip one byte in the OLDEST entry's stored file, behind the store's
	// back — exactly the mutation a hash chain exists to catch.
	keys, err := st.List(context.Background(), Prefix("bab", "platform", "carbon")+"entries/")
	if err != nil || len(keys) != 3 {
		t.Fatalf("entries: %v %v", keys, err)
	}
	p := filepath.Join(dir, filepath.FromSlash(keys[0]))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-2] ^= 1
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(context.Background(), StoreGetter(st), "bab", "platform", "carbon"); err == nil {
		t.Fatal("tampered chain verified clean")
	}
}

func TestVerifyOverHTTP(t *testing.T) {
	dir := t.TempDir()
	st := release.NewDirStore(dir)
	chainOf(t, st, 2)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _, err := st.Get(r.Context(), strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	defer ts.Close()
	res, err := Verify(context.Background(), HTTPGetter(ts.Client(), ts.URL), "bab", "platform", "carbon")
	if err != nil || res.Count != 2 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}
