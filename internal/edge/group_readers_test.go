package edge

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

type groupReaderStore struct {
	release.Store
	badList, badGet bool
	reads           int
	missingKey      string
}

func (s *groupReaderStore) List(ctx context.Context, key string) ([]string, error) {
	s.reads++
	if s.badList {
		return nil, errors.New("list failed")
	}
	return s.Store.List(ctx, key)
}
func (s *groupReaderStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.reads++
	if s.badGet && key == edgesfile.Key("peer") || key == s.missingKey {
		return nil, "", os.ErrNotExist
	}
	return s.Store.Get(ctx, key)
}

func TestGroupReadersReadyCachedFold(t *testing.T) {
	s := &groupReaderStore{Store: release.NewDirStore(t.TempDir())}
	key := edgesfile.Key("peer")
	body := []byte(`{"v":1,"box":"peer","region":"far","placement":"different-pool","capabilities":["names-2"],"generation":"2000-01-01T00:00:00Z","hosts":{}}`)
	etag, err := s.Put(t.Context(), key, body, "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m := newHomeMap(s, "self")
	m.now = func() time.Time { return now }
	e := &Edge{}
	e.homes.Store(m)
	ready := func() bool { return edgesfile.GroupReadersReady(e.GroupReaderSnapshot(), "self", now) }
	if ready() {
		t.Fatal("unread cache admitted")
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	reads := s.reads
	if !ready() {
		t.Fatal("complete upgraded fold refused")
	}
	if reads != s.reads {
		t.Fatal("predicate performed I/O")
	}
	now = now.Add(6 * time.Minute)
	if ready() {
		t.Fatal("stale cache admitted")
	}
	if err := m.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !ready() {
		t.Fatal("fresh read of unchanged capability refused")
	}
	// A fixed box rewrites on changes, not a heartbeat. Its old generation
	// does not retire it or make freshly read capability bytes untrustworthy.
	if _, err := s.Put(t.Context(), key, []byte(`{"v":`), etag); err != nil {
		t.Fatal(err)
	}
	_ = m.Refresh(t.Context())
	if ready() {
		t.Fatal("carried-forward parse granted completeness")
	}
	if len(e.GroupReaderSnapshot().Files) != 1 {
		t.Fatal("lost retained peer")
	}
	s.badList = true
	_ = m.Refresh(t.Context())
	if ready() {
		t.Fatal("failed listing admitted")
	}
	s.badList = false
	s.badGet = true
	_ = m.Refresh(t.Context())
	if ready() {
		t.Fatal("known listed publisher missing its file admitted")
	}
}

func TestGroupReadersObservedAcrossFailedFolds(t *testing.T) {
	for _, tc := range []string{"parsed", "corrupt-first-read", "missing-first-read", "box-field"} {
		t.Run(tc, func(t *testing.T) {
			s := &groupReaderStore{Store: release.NewDirStore(t.TempDir())}
			ref := "g-0123456789abcdef0123"
			key := edgesfile.Key(ref)
			body := []byte(`{"v":1,"box":"` + ref + `","hosts":{}}`)
			if tc == "corrupt-first-read" {
				body = []byte(`{"v":`)
			}
			if tc == "box-field" {
				key = edgesfile.Key("peer")
			}
			if _, err := s.Put(t.Context(), key, body, ""); err != nil {
				t.Fatal(err)
			}
			if tc == "missing-first-read" {
				s.missingKey = key
			}
			m := newHomeMap(s, "self")
			e := &Edge{}
			e.homes.Store(m)
			_ = m.Refresh(t.Context())
			if !e.GroupReaderSnapshot().GroupObserved {
				t.Fatal("group observation lost")
			}
			if err := s.Delete(t.Context(), key); err != nil {
				t.Fatal(err)
			}
			_ = m.Refresh(t.Context())
			s.badList = true
			_ = m.Refresh(t.Context())
			snap := e.GroupReaderSnapshot()
			if !snap.GroupObserved || snap.Complete || len(snap.Files) != 0 {
				t.Fatalf("history after incomplete empty fold: %+v", snap)
			}
		})
	}
}
