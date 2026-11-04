package host

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/boxroles"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/groupadmission"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

func TestGroupReadersReady(t *testing.T) {
	t.Run("admission", testGroupReadersReadyAdmission)
	s := release.NewDirStore(t.TempDir())
	reg := edgesTestRegistry(t)
	var last []byte
	if err := edgesFilePass(t.Context(), s, reg, edgesFile{Box: "fixed", Capabilities: edgesFileCapabilities(func(string) string { return "" })}, "192.0.2.1", &last); err != nil {
		t.Fatal(err)
	}
	body, _, err := s.Get(t.Context(), edgesfile.Key("fixed"))
	if err != nil {
		t.Fatal(err)
	}
	var f edgesfile.PlacementView
	if err := json.Unmarshal(body, &f); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.Capabilities, "names-2") {
		t.Fatalf("upgraded writer capabilities = %v, missing names-2", f.Capabilities)
	}
}

// readerFold uses the production home map, including its complete deployment
// LIST/GET and parser, with no request-time store reads.
func readerFold(t *testing.T, store release.Store) *edge.Edge {
	t.Helper()
	e, err := edge.New(edgesTestRegistry(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(store, nil, "")
	e.ArmHomeMap()
	return e
}

type readerStore struct {
	release.Store
	puts, gets, lists int
	badKey            string
	listErr           bool
}

func (s *readerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	if key == s.badKey {
		return nil, "", os.ErrNotExist
	}
	return s.Store.Get(ctx, key)
}
func (s *readerStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.lists++
	if s.listErr {
		return nil, errors.New("unreadable")
	}
	return s.Store.List(ctx, prefix)
}
func (s *readerStore) Put(ctx context.Context, key string, body []byte, match string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, match)
}

type readerCompleter struct{ calls int }

func (c *readerCompleter) Complete(context.Context, groupadmission.Launch) error {
	c.calls++
	return nil
}

func testGroupReadersReadyAdmission(t *testing.T) {
	for _, tc := range []string{"all-upgraded", "peer-downgraded-before-continue", "old-other-region", "old-other-pool", "malformed", "malformed-null-element", "missing-listed-file", "incomplete-list", "unknown-freshness", "stale-fold", "known-missing", "self-old", "empty-new-launch", "unknown-identity"} {
		t.Run(tc, func(t *testing.T) {
			s := &readerStore{Store: release.NewDirStore(t.TempDir())}
			body := `{"v":1,"box":"peer","region":"other-region","placement":"other-pool","capabilities":["names-2"],"hosts":{}}`
			if strings.HasPrefix(tc, "old-") {
				body = strings.ReplaceAll(body, `"names-2"`, `"lifetimes-1"`)
			}
			if tc == "malformed" {
				body = strings.ReplaceAll(body, `["names-2"]`, `{}`)
			}
			if tc == "malformed-null-element" {
				body = strings.ReplaceAll(body, `["names-2"]`, `["names-2",null]`)
			}
			if tc == "self-old" {
				body = strings.ReplaceAll(strings.ReplaceAll(body, `"peer"`, `"self"`), `"names-2"`, `"old"`)
			}
			key := edgesfile.Key("peer")
			if tc == "self-old" {
				key = edgesfile.Key("self")
			}
			if tc == "unknown-identity" {
				body = strings.ReplaceAll(body, `"box":"peer"`, `"box":"someone-else"`)
			}
			if tc != "empty-new-launch" {
				if _, err := s.Put(t.Context(), key, []byte(body), ""); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "missing-listed-file" {
				s.badKey = key
			}
			if tc == "incomplete-list" {
				s.listErr = true
			}
			e := readerFold(t, s)
			sn := e.GroupReaderSnapshot()
			if tc == "unknown-freshness" {
				sn.CheckedAt = time.Time{}
			}
			if tc == "stale-fold" {
				sn.CheckedAt = time.Now().Add(-6 * time.Minute)
			}
			if tc == "known-missing" {
				sn.KnownReaders = []string{"live-without-file"}
			}
			a := &fixedAdmission{group: true, readerSelf: "self", readers: func() edgesfile.ReaderSnapshot { return sn }, health: admissionHealth(), opened: make(chan struct{}), known: true, role: boxroles.Serve}
			a.observe(groupadmission.Facts{EnvLoaded: true, Reconciled: true, TerminationStarted: true})
			reg := edgesTestRegistry(t)
			puts, gets, lists := s.puts, s.gets, s.lists
			var last []byte
			err := edgesFilePass(t.Context(), s, reg, edgesFile{Box: "self", RoleSource: a}, "192.0.2.1", &last)
			want := tc == "all-upgraded" || tc == "peer-downgraded-before-continue" || tc == "self-old" || tc == "empty-new-launch"
			if (err == nil) != want {
				t.Fatalf("publication err=%v want permitted=%v", err, want)
			}
			// A previously successful booting write is already latched when
			// readiness is checked again for CONTINUE or maintenance admission.
			a.observe(groupadmission.Facts{RolePublished: true})
			if tc == "peer-downgraded-before-continue" {
				sn.Files[0].Capabilities = nil
				want = false
				puts, gets, lists = s.puts, s.gets, s.lists
			}
			completer := &readerCompleter{}
			// Task 3 supplies the real hook. Its common predicate is exercised at
			// the same State.Admit boundary now, before any CONTINUE.
			err = a.state.Admit(t.Context(), &groupadmission.Launch{}, completer, func() bool { return a.groupReadersReady(time.Now()) })
			if (err == nil) != want || (completer.calls == 1) != want {
				t.Fatalf("admit=%v CONTINUE=%d", err, completer.calls)
			}
			if !want && (s.puts != puts || s.gets != gets || s.lists != lists) {
				t.Fatalf("refusal performed store I/O: puts=%d gets=%d lists=%d", s.puts-puts, s.gets-gets, s.lists-lists)
			}
			if want {
				// The latch survives loss of shared evidence.
				sn.Complete = false
				a.tick(t.Context())
				if !a.state.Admitted() {
					t.Fatal("dependency failure cleared admission")
				}
			}
		})
	}
}
