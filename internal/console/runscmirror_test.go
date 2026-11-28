package console

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
)

func runscReleaseFixture(t *testing.T, platform string) (map[string][]byte, execsandbox.RunscPin) {
	t.Helper()
	pin, err := execsandbox.RunscFor(platform)
	if err != nil {
		t.Fatal(err)
	}
	assets := map[string][]byte{}
	for i := range pin.Files {
		f := &pin.Files[i]
		body := []byte("new target pin " + platform + " " + f.Path)
		assets[publicrelease.RunscMemberAssetName(platform, f.Path)] = body
		f.SHA256 = fmt.Sprintf("%x", sha256.Sum256(body))
		if f.Path == "runsc" {
			pin.SHA256 = f.SHA256
		}
	}
	return assets, pin
}

type runscRaceStore struct {
	release.Store
	key       string
	body      []byte
	disappear bool
}

func (s *runscRaceStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	if key == s.key {
		if !s.disappear {
			if _, err := s.Store.Put(ctx, key, s.body, ""); err != nil {
				return "", err
			}
		}
		return "", release.ErrCASConflict
	}
	return s.Store.Put(ctx, key, body, match)
}

func TestRunscMirror(t *testing.T) {
	ctx := context.Background()
	t.Run("release-set-and-history", func(t *testing.T) {
		for _, kind := range []string{"present", "historical", "partial", "corrupt", "missing", "collision", "upload"} {
			t.Run(kind, func(t *testing.T) {
				fx := newConsoleFixture(t)
				assets, pin := runscReleaseFixture(t, "linux-arm64")
				if kind == "historical" || kind == "upload" {
					assets = map[string][]byte{}
				}
				if kind == "partial" {
					delete(assets, "gvisor-sentry-linux-arm64")
				}
				assets["carlos-linux-arm64"] = []byte("ELF carlos")
				systemFeed(t, fx, assets)
				if kind == "corrupt" || kind == "missing" {
					fx.srv.cfg.SystemFeed.Client = &http.Client{Transport: runscFeedTransport{kind: kind}}
				}
				if kind == "collision" {
					_, err := fx.rel.Put(ctx, execsandbox.RunscObjectKey("linux-arm64", pin, "runsc"), []byte("wrong"), "")
					if err != nil {
						t.Fatal(err)
					}
				}
				in := systemUpdateRequest{Component: "router", Channel: "canary", Version: "v0.18.0"}
				if kind == "upload" {
					fx.srv.cfg.SystemFeed.DownloadBase = "http://127.0.0.1:1/never"
					fx.srv.systemUploads = map[string]systemUpload{"test": {version: "v0.18.0", platform: "linux-arm64", data: []byte("local")}}
					in.Upload = "test"
				}
				job := &systemJob{}
				fx.srv.runSystemUpdate(ctx, "test", job, "paul@keymail.dev", in, 0, nil)
				failed := kind == "partial" || kind == "corrupt" || kind == "missing" || kind == "collision"
				if (job.Err != "") != failed {
					t.Fatalf("job error=%s expected failure=%v", job.Err, failed)
				}
				_, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "canary")
				if failed {
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("promoted failed mirror: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				keys, err := fx.rel.List(ctx, "bootstrap/router/runsc-")
				if err != nil {
					t.Fatal(err)
				}
				if kind != "present" {
					if len(keys) != 0 {
						t.Fatalf("historical/upload mirrored %v", keys)
					}
					return
				}
				if len(keys) != 5 {
					t.Fatalf("mirrored keys: %v", keys)
				}
				for _, f := range pin.Files {
					key := execsandbox.RunscObjectKey("linux-arm64", pin, f.Path)
					body, _, err := fx.rel.Get(ctx, key)
					if err != nil || string(body) != string(assets[publicrelease.RunscMemberAssetName("linux-arm64", f.Path)]) {
						t.Fatalf("%s: %v", key, err)
					}
				}
			})
		}
	})
	t.Run("immutable-cas", func(t *testing.T) {
		for _, kind := range []string{"new", "identical", "collision", "race-same", "race-different", "race-gone", "bad-input-hash", "bad-member", "bad-platform"} {
			t.Run(kind, func(t *testing.T) {
				fx := newConsoleFixture(t)
				assets, pin := runscReleaseFixture(t, "linux-amd64")
				member, plat := "runsc", "linux-amd64"
				body := assets[publicrelease.RunscAssetName(plat)]
				sha := pin.SHA256
				key := execsandbox.RunscObjectKey(plat, pin, member)
				switch kind {
				case "identical", "collision":
					b := body
					if kind == "collision" {
						b = []byte("wrong")
					}
					if _, err := fx.rel.Put(ctx, key, b, ""); err != nil {
						t.Fatal(err)
					}
				case "race-same", "race-different", "race-gone":
					b := body
					if kind == "race-different" {
						b = []byte("wrong")
					}
					fx.srv.cfg.Releases = &runscRaceStore{Store: fx.rel, key: key, body: b, disappear: kind == "race-gone"}
				case "bad-input-hash":
					body = []byte("wrong")
				case "bad-member":
					member = "../escape"
				case "bad-platform":
					plat = "../../escape"
				}
				err := fx.srv.mirrorRunscArtifact(ctx, plat, pin, member, body, sha)
				wantErr := kind != "new" && kind != "identical" && kind != "race-same"
				if (err != nil) != wantErr {
					t.Fatalf("err=%v expected failure=%v", err, wantErr)
				}
			})
		}
	})
}

type runscFeedTransport struct{ kind string }

func (tr runscFeedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && strings.HasSuffix(r.URL.Path, "/gvisor-sentry-linux-arm64") {
		if tr.kind == "missing" {
			res.StatusCode = 404
		} else {
			res.Body.Close()
			res.Body = io.NopCloser(strings.NewReader("wrong"))
		}
	}
	return res, err
}

type runscCountingTransport func(*http.Request) (*http.Response, error)

func (f runscCountingTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRunscMirrorUsesOneVerifiedManifest(t *testing.T) {
	for _, kind := range []string{"present", "historical", "changed-during-mirror"} {
		t.Run(kind, func(t *testing.T) {
			fx := newConsoleFixture(t)
			assets, _ := runscReleaseFixture(t, "linux-arm64")
			if kind == "historical" {
				assets = map[string][]byte{"carlos-linux-arm64": []byte("old release")}
			}
			systemFeed(t, fx, assets)
			requests := map[string]int{}
			fx.srv.cfg.SystemFeed.Client = &http.Client{Transport: runscCountingTransport(func(r *http.Request) (*http.Response, error) {
				name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				requests[name]++
				if (name == "SHA256SUMS.txt" || name == "SHA256SUMS.txt.sig") && requests[name] > 1 {
					return nil, fmt.Errorf("manifest fetched twice")
				}
				res, err := http.DefaultTransport.RoundTrip(r)
				if err == nil && kind == "changed-during-mirror" && name == "runsc-linux-arm64" {
					res.Body.Close()
					res.Body = io.NopCloser(strings.NewReader("replacement release runtime"))
				}
				return res, err
			})}
			err := fx.srv.mirrorRunscRelease(t.Context(), fx.srv.cfg.SystemFeed, "v0.18.0", "linux-arm64")
			if kind == "changed-during-mirror" {
				if err == nil || !strings.Contains(err.Error(), "signed checksum") {
					t.Fatalf("changed runtime: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if requests["SHA256SUMS.txt"] != 1 || requests["SHA256SUMS.txt.sig"] != 1 {
				t.Fatalf("manifest requests: %v", requests)
			}
			for name := range assets {
				want := 1
				if kind == "historical" {
					want = 0
				}
				if requests[name] != want {
					t.Fatalf("%s requests=%d want %d", name, requests[name], want)
				}
			}
		})
	}
}
