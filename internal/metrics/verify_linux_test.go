//go:build linux

package metrics

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbverify"
)

// TestReadVerifyRefusesUnsafe: the agent reads the drill's local copy
// only as a regular file with one link, reached without a symlink, and at
// most dbverify.LocalMax bytes. Anything else is no reading and an error,
// never another file's contents.
func TestReadVerifyRefusesUnsafe(t *testing.T) {
	good := `{"v":2,"box":"jolly-otter","checked_at":"2026-11-11T03:00:00Z","hosts":{}}`
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, path string)
	}{
		{"symlink to a good record", func(t *testing.T, path string) {
			src := filepath.Join(t.TempDir(), "verify.json")
			if err := os.WriteFile(src, []byte(good), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(src, path); err != nil {
				t.Fatal(err)
			}
		}},
		{"over the cap", func(t *testing.T, path string) {
			big := good[:len(good)-1] + `,"pad":"` + strings.Repeat("x", dbverify.LocalMax) + `"}`
			if err := os.WriteFile(path, []byte(big), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"fifo", func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"dir", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "verify.json")
			tc.plant(t, path)
			type result struct {
				v   *VerifyReading
				err error
			}
			done := make(chan result, 1)
			go func() { v, err := ReadVerify(path, time.Now()); done <- result{v, err} }()
			select {
			case r := <-done:
				if r.v != nil || !errors.Is(r.err, boxself.ErrUnsafe) {
					t.Fatalf("ReadVerify = %+v, %v; want no reading and ErrUnsafe", r.v, r.err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("ReadVerify blocked (opened a FIFO?)")
			}
		})
	}
	// A good record still reads.
	path := filepath.Join(t.TempDir(), "verify.json")
	if err := os.WriteFile(path, []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVerify(path, time.Now()); v == nil || err != nil {
		t.Fatalf("a good record: %+v, %v", v, err)
	}
}

// TestReadVerifyTakesExactlyOneValue: json.Unmarshal accepts one value
// and white space only, so a record with anything after it is refused.
func TestReadVerifyTakesExactlyOneValue(t *testing.T) {
	good := `{"v":2,"box":"jolly-otter","checked_at":"2026-11-11T03:00:00Z","hosts":{}}`
	for name, body := range map[string]string{"trailing }": good + "}", "trailing ]": good + "]", "bad suffix": good + "x", "two values": good + "{}"} {
		path := filepath.Join(t.TempDir(), "verify.json")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if v, err := ReadVerify(path, time.Now()); v != nil || err == nil {
			t.Errorf("%s: ReadVerify = %+v, %v; want a refusal", name, v, err)
		}
	}
	path := filepath.Join(t.TempDir(), "verify.json")
	if err := os.WriteFile(path, []byte(good+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVerify(path, time.Now()); v == nil || err != nil {
		t.Fatalf("one value with a newline: %+v, %v", v, err)
	}
}
