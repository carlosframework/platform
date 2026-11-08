package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sourceCLIArchive(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	body := []byte("package main\nfunc main() {}\n")
	if err := tw.WriteHeader(&tar.Header{Name: "main.go", Mode: 0600, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestAppsSourcePull(t *testing.T) {
	b := sourceCLIArchive(t)
	sum := sha256.Sum256(b)
	for _, mode := range []string{"ok", "digest", "length", "oversize", "archive", "timestamp", "encoding", "redirect", "truncated", "exists", "symlink", "unauthorized", "cancel", "racing-output"} {
		t.Run(mode, func(t *testing.T) {
			targetCalls := 0
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetCalls++; t.Error("cross-origin redirect followed") }))
			defer target.Close()
			requests := 0
			dir := t.TempDir()
			out := filepath.Join(dir, "source.tar.gz")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if _, err := os.Lstat(out); !os.IsNotExist(err) {
					t.Error("output visible before verification", err)
				}
				if mode == "unauthorized" {
					http.Error(w, "not signed in", 401)
					return
				}
				if mode == "cancel" {
					cancel()
					return
				}
				if mode == "racing-output" {
					if err := os.WriteFile(out, []byte("keep"), 0600); err != nil {
						t.Error(err)
					}
				}
				if r.URL.Path != "/api/cli/apps/account/demo/source" || r.Header.Get("Authorization") != "Bearer local-token" {
					t.Error("wrong request")
				}
				if mode == "redirect" {
					http.Redirect(w, r, target.URL, 302)
					return
				}
				w.Header().Set("Content-Type", "application/gzip")
				w.Header().Set("Content-Length", fmt.Sprint(len(b)))
				w.Header().Set("X-Carlos-Source-SHA256", hex.EncodeToString(sum[:]))
				w.Header().Set("X-Carlos-Source-Claimed-At", "2026-11-07T12:00:00Z")
				switch mode {
				case "digest":
					w.Header().Set("X-Carlos-Source-SHA256", strings.Repeat("0", 64))
				case "length":
					w.Header().Set("Content-Length", fmt.Sprint(len(b)+1))
				case "oversize":
					w.Header().Set("Content-Length", "5000001")
				case "timestamp":
					w.Header().Set("X-Carlos-Source-Claimed-At", "bad")
				case "encoding":
					w.Header().Set("Content-Encoding", "gzip")
				case "archive":
					bad := bytes.Repeat([]byte("x"), len(b))
					h := sha256.Sum256(bad)
					w.Header().Set("X-Carlos-Source-SHA256", hex.EncodeToString(h[:]))
					_, _ = w.Write(bad)
					return
				case "truncated":
					_, _ = w.Write(b[:len(b)/2])
					return
				}
				_, _ = w.Write(b)
			}))
			defer server.Close()
			if mode == "exists" {
				if err := os.WriteFile(out, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "symlink" {
				if err := os.Symlink(filepath.Join(dir, "missing"), out); err != nil {
					t.Fatal(err)
				}
			}
			at, err := pullAppSource(ctx, newConsoleClient(server.URL, "local-token"), "/api/cli/apps/account/demo/source", out)
			if mode == "ok" {
				if err != nil || at != "2026-11-07T12:00:00Z" {
					t.Fatal(at, err)
				}
				got, e := os.ReadFile(out)
				if e != nil || !bytes.Equal(got, b) {
					t.Fatal("bytes changed", e)
				}
				st, e := os.Stat(out)
				if e != nil || st.Mode().Perm() != 0600 {
					t.Fatal("mode", e)
				}
			} else {
				if err == nil {
					t.Fatal("accepted bad download")
				}
				if mode == "unauthorized" && err.Error() != "Sign in with `carlos auth login --console "+server.URL+"`." {
					t.Fatal("wrong sign-in refusal", err)
				}
				if mode == "racing-output" {
					got, readErr := os.ReadFile(out)
					if readErr != nil || string(got) != "keep" || err.Error() != sourceExists {
						t.Fatal("raced output clobbered", string(got), err, readErr)
					}
				} else if mode == "exists" || mode == "symlink" {
					if requests != 0 {
						t.Fatal("clobber attempted")
					}
				} else if _, err := os.Lstat(out); !os.IsNotExist(err) {
					t.Fatal("partial file survived", err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "source.tar.gz" {
					t.Errorf("temporary file survived: %s", entry.Name())
				}
			}
			if targetCalls != 0 {
				t.Fatal(targetCalls)
			}
		})
	}
}

func TestAppsSourceSignInCopy(t *testing.T) {
	bin := buildCarlos(t)
	dir := t.TempDir()
	cmd := exec.Command(bin, "apps", "source", "pull", "--console", "http://127.0.0.1:1", "--account-id", "bab", "--app", "kept")
	cmd.Dir = dir
	cmd.Env = carlosTestEnv(t, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Sign in with `carlos auth login --console http://127.0.0.1:1`.") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err = os.Stat(filepath.Join(dir, "kept-source.tar.gz")); !os.IsNotExist(err) {
		t.Fatal("output before sign-in", err)
	}
}
