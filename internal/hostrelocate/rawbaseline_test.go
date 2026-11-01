package hostrelocate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/release"
)

type rawBaselinePUTStore struct {
	release.Store
	puts int
}

func (s *rawBaselinePUTStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, match)
}

func TestRelocationPinRefusesRawBaselineBeforeAnyPUT(t *testing.T) {
	for _, name := range []string{"instance.key", hostfiles.EnvItem, "instance.key with env"} {
		t.Run(name, func(t *testing.T) {
			claims := &rawBaselinePUTStore{Store: release.NewDirStore(t.TempDir())}
			data := &rawBaselinePUTStore{Store: release.NewDirStore(t.TempDir())}
			m := hostfiles.Manifest{V: hostfiles.ManifestVersion, Seq: 1, Entries: map[string]hostfiles.Entry{}, Platform: map[string]hostfiles.Entry{}}
			e := hostfiles.Entry{Object: pinLocation + "/files/g-g3/objects/0000000000000001-" + strings.Repeat("a", 64), SHA256: strings.Repeat("a", 64), Size: 32, Mode: 0600, Seq: 1}
			if name != "instance.key" {
				m = withPlatformItems(m)
			}
			if name == hostfiles.EnvItem {
				m.Platform[name] = e
			} else {
				m.Entries[InstanceKeyPath] = e
			}
			sourceKey, source := putManifest(t, data, "g3", m)
			claims.puts, data.puts = 0, 0
			var logs bytes.Buffer
			old := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(old)
			p := StorePinner{Claims: claims, Data: data, Release: routeRelease, Bucket: "data", Region: "ie", SelectDB: selectAt(0)}
			_, err := p.Pin(t.Context(), pinClaim(), time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC))
			var raw *hostfiles.ErrRawSecretBaseline
			expected := hostfiles.EnvItem
			if name == "instance.key" {
				expected = InstanceKeyPath
			}
			if !errors.As(err, &raw) || raw.Item != expected {
				t.Errorf("pin did not refuse %s with ErrRawSecretBaseline: %v", name, err)
			}
			if claims.puts != 0 || data.puts != 0 {
				t.Errorf("refused pin made %d claims PUTs and %d data PUTs", claims.puts, data.puts)
			}
			if keys, err := claims.List(t.Context(), ""); err != nil || len(keys) != 0 {
				t.Errorf("pin wrote claims objects: %v %v", keys, err)
			}
			if _, _, err := data.Get(t.Context(), hostfiles.ManifestKey(pinLocation+"/files/g-P1/")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("P manifest exists: %v", err)
			}
			if got, _, err := data.Get(t.Context(), sourceKey); err != nil || !bytes.Equal(got, source) {
				t.Errorf("source manifest changed: %v", err)
			}
			if !strings.Contains(logs.String(), expected) || !strings.Contains(logs.String(), pinLocation) {
				t.Errorf("missing operator refusal log: %s", logs.String())
			}
		})
	}
}

func TestCopyPinnedManifestRefusesRawBaselineBeforeAnyPUT(t *testing.T) {
	for _, name := range []string{"instance.key", hostfiles.EnvItem, "tenant.txt"} {
		t.Run(name, func(t *testing.T) {
			claims := release.NewDirStore(t.TempDir())
			data := &rawBaselinePUTStore{Store: release.NewDirStore(t.TempDir())}
			pin, m := pinnedManifest(t, claims, data, "g3", pinLocation+"/files/g-g1/", 3)
			if name == hostfiles.EnvItem {
				m.Platform[name] = m.Entries["a.txt"]
			} else {
				m.Entries[name] = m.Entries["a.txt"]
			}
			body, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(body)
			pin.SHA256 = hex.EncodeToString(sum[:])
			pin.Retained = RetainedManifestKey(host, "rel-1", pin.SHA256)
			if _, err := claims.Put(t.Context(), pin.Retained, body, ""); err != nil {
				t.Fatal(err)
			}
			data.puts = 0
			target := pinLocation + "/files/g-P1/"
			_, err = CopyPinnedManifest(t.Context(), claims, data, pin, target)
			if name == "tenant.txt" {
				if err != nil || data.puts != 1 {
					t.Fatalf("clean copy: %v (%d PUTs)", err, data.puts)
				}
				return
			}
			var raw *hostfiles.ErrRawSecretBaseline
			if !errors.As(err, &raw) || raw.Item != name {
				t.Errorf("copy did not refuse %s: %v", name, err)
			}
			if data.puts != 0 {
				t.Errorf("refused copy made %d PUTs", data.puts)
			}
			if _, _, err := data.Get(t.Context(), hostfiles.ManifestKey(target)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("P manifest exists: %v", err)
			}
		})
	}
}

// Only tests that actually reach the parked raw-baseline refusal skip their
// later assertions. Clean copies and evidenced empty pins still run.
func skipParkedRawPin(t *testing.T, err error) {
	t.Helper()
	var raw *hostfiles.ErrRawSecretBaseline
	if errors.As(err, &raw) {
		t.Skip("parked by durability plan 3a (Paul's refusal ruling): " + err.Error())
	}
}
