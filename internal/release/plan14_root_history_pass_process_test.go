package release

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

type historyPassCrashStore struct {
	*healthyRetryStore
	boundary string
	armed    bool
}

func (s *historyPassCrashStore) Write(key string, raw []byte) error {
	if err := s.healthyRetryStore.Write(key, raw); err != nil {
		return err
	}
	var r historyRecord
	if json.Unmarshal(raw, &r) == nil && r.Binding.Host != "" {
		if r.Attempt != nil {
			s.armed = true
			if s.boundary == "intent" {
				os.Exit(91)
			}
		} else if s.armed && s.boundary == "settled" {
			os.Exit(91)
		}
	}
	return nil
}

func TestPlan14RootHistoryPassProcessCrash(t *testing.T) {
	if dir := os.Getenv("CARLOS_TEST_HISTORY_PASS_DIR"); dir != "" {
		boundary := os.Getenv("CARLOS_TEST_HISTORY_PASS_BOUNDARY")
		b := HistoryBinding{Host: proofHost, Account: "bab", App: "console"}
		h := &RootHistory{Store: &historyPassCrashStore{healthyRetryStore: &healthyRetryStore{dir: filepath.Join(dir, "state")}, boundary: boundary}}
		pub, err := ParsePublicKey(os.Getenv("CARLOS_TEST_HISTORY_PASS_PUB"), "test")
		if err != nil {
			t.Fatal(err)
		}
		reg, err := registry.Open(filepath.Join(dir, "registry.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer reg.Close()
		deps := &RootHistoryPass{History: h, Resolve: func(context.Context, registry.Route) (HistoryBinding, string, error) { return b, "record", nil }, Installed: func(context.Context, registry.Route, string) (string, error) { return "", nil }}
		err = Pass(context.Background(), reg, NewDirStore(filepath.Join(dir, "store")), pub, filepath.Join(dir, "opt"), func(string) error {
			if boundary == "restart" {
				os.Exit(91)
			}
			return nil
		}, BakeDir(filepath.Join(dir, "legacy")), WithRootHistory(deps))
		if err != nil {
			t.Fatal(err)
		}
		t.Fatal("crash boundary was not reached")
	}
	for _, boundary := range []string{"intent", "restart", "settled"} {
		t.Run(boundary, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "state"), 0700); err != nil {
				t.Fatal(err)
			}
			h, _, b := rootHistoryFixture(t)
			r, err := h.read(b)
			if err != nil {
				t.Fatal(err)
			}
			h.Store = &healthyRetryStore{dir: filepath.Join(dir, "state")}
			if err := h.write(r); err != nil {
				t.Fatal(err)
			}
			seedRootBake(t, h, b, time.Now().UTC().Add(-time.Hour))
			reg, err := registry.Open(filepath.Join(dir, "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			addRoute(t, reg, b.Host, b.App, "canary/x", false)
			if err := reg.Close(); err != nil {
				t.Fatal(err)
			}
			st := NewDirStore(filepath.Join(dir, "store"))
			priv, pub := testKeys(t)
			shipRelease(t, st, b.Account, b.App, "new", adoptPlatform, []byte("new"))
			if err := Promote(context.Background(), st, priv, b.Account, b.App, "canary/x", "new"); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestPlan14RootHistoryPassProcessCrash$")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CARLOS_TEST_HISTORY_PASS_DIR="+dir, "CARLOS_TEST_HISTORY_PASS_BOUNDARY="+boundary, "CARLOS_TEST_HISTORY_PASS_PUB="+base64.StdEncoding.EncodeToString(pub))
			out, err := cmd.CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 91 {
				t.Fatalf("child: %v\n%s", err, out)
			}
			r, err = h.read(b)
			if err != nil {
				t.Fatal(err)
			}
			live, _ := LiveVersion(filepath.Join(dir, "opt"), b.Host)
			if boundary == "settled" {
				if r.Attempt != nil || live != "new" {
					t.Fatal("settled result lost")
				}
			} else {
				if r.Attempt == nil {
					t.Fatal("interrupted adoption lost its attempt")
				}
				if _, err := h.Refusals(b); err == nil {
					t.Fatal("interrupted adoption allowed mint")
				}
				if boundary == "intent" && live != "" {
					t.Fatal("link changed before durable intent")
				}
				if boundary == "restart" && live != "new" {
					t.Fatal("did not crash after live-link change")
				}
			}
		})
	}
}
