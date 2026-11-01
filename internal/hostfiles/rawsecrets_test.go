package hostfiles

import (
	"context"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// RawAfterSealed answers only for a manifest that has crossed the cutover,
// and only with live raw secret items in their reserved places.
func TestRawAfterSealed(t *testing.T) {
	live := Entry{Object: "o", SHA256: "s", Seq: 1}
	cut := map[string]Entry{CutoverItem: live}
	with := func(base map[string]Entry, extra map[string]Entry) map[string]Entry {
		out := map[string]Entry{}
		for k, v := range base {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	cases := []struct {
		name string
		m    Manifest
		want []string
	}{
		{"an old manifest: only raw items, no cutover", Manifest{
			Platform: map[string]Entry{EnvItem: live},
			Entries:  map[string]Entry{"instance.key": live, "report.token": live},
		}, nil},
		{"cutover and a live raw env", Manifest{
			Platform: with(cut, map[string]Entry{EnvItem: live, SealedEnvItem: live}),
			Entries:  map[string]Entry{},
		}, []string{"host.env"}},
		{"cutover and a tombstoned raw instance key", Manifest{
			Platform: cut,
			Entries:  map[string]Entry{"instance.key": {Seq: 2, Deleted: true}},
		}, nil},
		{"cutover and the app's own entries of secret-like names", Manifest{
			Platform: cut,
			Entries:  map[string]Entry{"sub/x.env": live, "sub/instance.key": live, "host.env": live},
		}, nil},
		{"cutover and every raw kind, sorted", Manifest{
			Platform: with(cut, map[string]Entry{EnvItem: live}),
			Entries:  map[string]Entry{"report.token": live, "instance.key": live, "a.txt": live},
		}, []string{"host.env", "instance.key", "report.token"}},
		{"nil maps", Manifest{}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RawAfterSealed(c.m); !slices.Equal(got, c.want) {
				t.Fatalf("RawAfterSealed = %q, want %q", got, c.want)
			}
		})
	}
}

// Deleting every sealed item (as HA's absent rule does) keeps the cutover
// marker, so a raw env an older publisher writes afterwards is still
// found.
func TestCutoverEvidenceSurvivesDeletingEverySealedItem(t *testing.T) {
	ctx := context.Background()
	st := release.NewDirStore(t.TempDir())
	s := newSealer(t, newKey(t), shopBinding, sealHost)
	p := open(t, st)
	trio := []string{sealHost + ".env", sealHost + "/instance.key", sealHost + "/report.token"}
	for _, rel := range trio {
		stageSealed(t, p, sealedRel(t, rel), "secret of "+rel, s)
	}
	commit(t, p)
	for _, rel := range trio {
		if err := p.StagePlatformDelete(sealedRel(t, rel).Item()); err != nil {
			t.Fatal(err)
		}
	}
	commit(t, p)
	m := loadM(t, st)
	for _, rel := range trio {
		if _, ok := m.Platform[sealedRel(t, rel).Item()]; ok {
			t.Fatalf("%s survived its deletion", rel)
		}
	}
	if _, ok := m.Platform[CutoverItem]; !ok {
		t.Fatal("deleting every sealed item removed the cutover marker")
	}

	// An older publisher, opened on that manifest, publishes the raw env.
	old := open(t, st)
	if err := old.StagePlatform(ctx, EnvItem, []byte("CARLOS_ADMIN_TOKEN=t1\n")); err != nil {
		t.Fatal(err)
	}
	commit(t, old)
	m = loadM(t, st)
	if _, ok := m.Platform[CutoverItem]; !ok {
		t.Fatal("the older publisher's commit lost the cutover marker")
	}
	if got := RawAfterSealed(m); !slices.Equal(got, []string{EnvItem}) {
		t.Fatalf("RawAfterSealed = %q, want [host.env]", got)
	}
}
