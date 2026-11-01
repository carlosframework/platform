package hostfiles

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/release"
)

type baselinePUTStore struct {
	release.Store
	puts int
}

func (s *baselinePUTStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, match)
}

func TestCopyAndSeedRefuseRawSecretBaselines(t *testing.T) {
	for _, name := range []string{"instance.key", "report.token", EnvItem, "tenant.txt"} {
		t.Run(name, func(t *testing.T) {
			s := &baselinePUTStore{Store: release.NewDirStore(t.TempDir())}
			p := open(t, s)
			if name == EnvItem {
				if err := p.StagePlatform(t.Context(), name, []byte("historical")); err != nil {
					t.Fatal(err)
				}
			} else {
				stage(t, p, name, "historical")
			}
			commit(t, p)
			m, _, err := Load(t.Context(), s, pfx)
			if err != nil {
				t.Fatal(err)
			}
			root, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			for label, attempt := range map[string]func() error{
				"copy":          func() error { _, err := NewFromCopy(s, pfx2, m, []string{pfx}); return err },
				"copy manifest": func() error { _, err := CopyManifest(t.Context(), s, pfx, pfx2, 0, nil); return err },
				"seed": func() error {
					_, err := Seed(t.Context(), p, root, WakeState{V: 1, Host: "shop.example", Timers: []WakeTimer{}}, nil)
					return err
				},
			} {
				s.puts = 0
				before := p.Baseline()
				err := attempt()
				if name == "tenant.txt" {
					if err != nil {
						t.Errorf("%s clean: %v", label, err)
					}
					continue
				}
				if !errors.Is(err, pubclass.ErrSecretPath) {
					t.Errorf("%s admitted %s: %v", label, name, err)
				}
				var refusal *ErrRawSecretBaseline
				if !errors.As(err, &refusal) {
					t.Errorf("%s: untyped refusal: %v", label, err)
				}
				if !reflect.DeepEqual(before, p.Baseline()) || p.dirty {
					t.Errorf("%s: refusal staged changes", label)
				}
				if s.puts != 0 {
					t.Errorf("%s: %d PUTs", label, s.puts)
				}
			}
		})
	}
}

func TestRawSecretBaselineClassification(t *testing.T) {
	for _, tc := range []struct {
		name string
		m    Manifest
		raw  bool
	}{
		{"cleaned alias", Manifest{Entries: map[string]Entry{"sub/../instance.key": {}}}, true},
		{"tombstone", Manifest{Entries: map[string]Entry{"report.token": {Deleted: true}}}, true},
		{"platform tombstone", Manifest{Platform: map[string]Entry{EnvItem: {Deleted: true}}}, true},
		{"nested app file", Manifest{Entries: map[string]Entry{"uploads/instance.key": {}}}, false},
		{"sealed and marker", Manifest{Platform: map[string]Entry{CutoverItem: {}, "sealed/host.env": {}, "sealed/instance.key": {}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := RefuseRawSecretBaseline(pfx, tc.m)
			if errors.Is(err, pubclass.ErrSecretPath) != tc.raw {
				t.Fatalf("raw=%v: %v", tc.raw, err)
			}
		})
	}
}
