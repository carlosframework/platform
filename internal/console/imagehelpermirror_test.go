package console

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/imagehelper"
	"github.com/carlosframework/platform/internal/release"
)

func TestMirrorsTheImageHelper(t *testing.T) {
	t.Parallel()
	helper := map[string][]byte{"linux-amd64": []byte("ELF carlos-image amd64"), "linux-arm64": []byte("ELF carlos-image arm64")}
	key := func(platform string) string {
		return imagehelper.ObjectKey(platform, fmt.Sprintf("%x", sha256.Sum256(helper[platform])))
	}
	for _, kind := range []string{"present", "absent", "already-there", "changed", "collision"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			fx := newConsoleFixture(t)
			assets, _ := runscReleaseFixture(t, "linux-arm64")
			assets["carlos-linux-arm64"] = []byte("ELF carlos")
			if kind != "absent" {
				assets["carlos-image-linux-arm64"] = helper["linux-arm64"]
			}
			systemFeed(t, fx, assets)
			fetched := 0
			fx.srv.cfg.SystemFeed.Client = &http.Client{Transport: runscCountingTransport(func(r *http.Request) (*http.Response, error) {
				res, err := http.DefaultTransport.RoundTrip(r)
				if err == nil && strings.HasSuffix(r.URL.Path, "/carlos-image-linux-arm64") {
					fetched++
					if kind == "changed" {
						res.Body.Close()
						res.Body = io.NopCloser(strings.NewReader("another helper"))
					}
				}
				return res, err
			})}
			switch kind {
			case "already-there":
				if _, err := fx.rel.Put(t.Context(), key("linux-arm64"), helper["linux-arm64"], ""); err != nil {
					t.Fatal(err)
				}
			case "collision":
				if _, err := fx.rel.Put(t.Context(), key("linux-arm64"), []byte("wrong"), ""); err != nil {
					t.Fatal(err)
				}
			}
			job := &systemJob{}
			fx.srv.runSystemUpdate(t.Context(), "test", job, "paul@keymail.dev", systemUpdateRequest{Component: "router", Channel: "canary", Version: "v0.18.0"}, 0, nil)

			failed := kind == "changed" || kind == "collision"
			if (job.Err != "") != failed {
				t.Fatalf("job error %q, want failure %v", job.Err, failed)
			}
			_, _, err := release.GetSystemPointer(t.Context(), fx.rel, fx.pub, "router", "canary")
			if failed != errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pointer: %v, want promoted %v", err, !failed)
			}
			keys, err := fx.rel.List(t.Context(), "bootstrap/router/image-helper-")
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "absent":
				if len(keys) != 0 || fetched != 0 {
					t.Errorf("a release with no helper mirrored %v after %d fetches", keys, fetched)
				}
			case "present", "already-there":
				body, _, err := fx.rel.Get(t.Context(), key("linux-arm64"))
				if err != nil || string(body) != string(helper["linux-arm64"]) || len(keys) != 1 {
					t.Errorf("mirrored %v, %q, %v", keys, body, err)
				}
				if want := map[string]int{"present": 1, "already-there": 0}[kind]; fetched != want {
					t.Errorf("fetched the helper %d times, want %d", fetched, want)
				}
			}
		})
	}
}
