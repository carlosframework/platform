package provision

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestPlan14ProofRecordLookup(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Host: "console.example.com", Account: "bab", App: "console", Addr: "127.0.0.1:4000", Unit: "console.service"}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	key := RecordKey(rec.Account, rec.App, rec.Host)
	etag, err := s.Put(ctx, key, raw, "")
	if err != nil {
		t.Fatal(err)
	}
	got, tag, err := FindRecordByHost(ctx, s, rec.Host)
	if err != nil || got.Account != rec.Account || got.App != rec.App || tag != etag {
		t.Fatalf("lookup: %+v, %q, %v", got, tag, err)
	}
	if _, _, err := FindRecordByHost(ctx, s, "missing.example.com"); err == nil {
		t.Fatal("missing record bound")
	}
	duplicate := RecordKey("bab", "other", rec.Host)
	if _, err := s.Put(ctx, duplicate, []byte("malformed"), ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindRecordByHost(ctx, s, rec.Host); err == nil {
		t.Fatal("malformed competing key was ignored")
	}
	if err := s.Delete(ctx, duplicate); err != nil {
		t.Fatal(err)
	}
	rec.Account = "bap"
	raw, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FindRecordByHost(ctx, s, rec.Host); err == nil {
		t.Fatal("key/body mismatch bound")
	}
}

// errCandidateRead is a candidate read failure distinct from the ambiguity
// error Find returns for two live candidates.
var errCandidateRead = errors.New("candidate read failed")

func TestIndexFindJudgesCandidates(t *testing.T) {
	for _, mode := range []string{"successor", "two-legacy", "corrupt", "mismatch", "unreadable", "all-stale", "nil-ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			ctx := WithJudge(context.Background(), NewLifetimeJudge())
			if mode == "nil-ambiguous" {
				ctx = context.Background()
			}
			base := release.NewDirStore(t.TempDir())
			old := judgeRecord()
			next := old
			next.App = "successor"
			if mode == "two-legacy" {
				old.Incarnation = 0
				next.Incarnation = 0
			}
			judgePut(t, base, RecordKey(old.Account, old.App, old.Host), old)
			_, tag := judgePut(t, base, RecordKey(next.Account, next.App, next.Host), next)
			slot := judgeSlot(1, SlotLive)
			slot.App = next.App
			if mode == "all-stale" {
				slot.State = SlotRetired
			}
			if mode != "two-legacy" {
				judgePut(t, base, HostIncarnationKey(judgeHost), slot)
			}
			if mode == "corrupt" {
				putReplace(t, base, RecordKey(old.Account, old.App, old.Host), []byte("broken"))
			}
			if mode == "mismatch" {
				old.Host = "wrong.example.com"
				judgePut(t, base, RecordKey("bab", "shop", judgeHost), old)
			}
			s := &judgeStore{Store: base, getError: func(key string) error {
				if mode == "unreadable" && key == RecordKey("bab", "shop", judgeHost) {
					return errCandidateRead
				}
				return nil
			}}
			index, err := IndexRecords(ctx, s)
			if err != nil {
				t.Fatal(err)
			}
			for _, find := range []func(context.Context, release.Store, string) (*Record, string, error){index.Find, FindRecordByHost} {
				rec, gotTag, err := find(ctx, s, judgeHost)
				switch mode {
				case "successor":
					if err != nil || rec.App != next.App || gotTag != tag {
						t.Fatalf("successor %+v %s %v", rec, gotTag, err)
					}
				case "two-legacy", "nil-ambiguous":
					if !errors.Is(err, os.ErrPermission) {
						t.Fatalf("got %v", err)
					}
				case "unreadable":
					if !errors.Is(err, errCandidateRead) || errors.Is(err, os.ErrPermission) {
						t.Fatalf("got %v, want the candidate's own error", err)
					}
				case "corrupt", "mismatch":
					if !errors.Is(err, ErrRecordCorrupt) {
						t.Fatalf("got %v", err)
					}
				case "all-stale":
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("got %v", err)
					}
				}
			}
			if mode == "successor" {
				slot.State = SlotRetired
				judgePut(t, base, HostIncarnationKey(judgeHost), slot)
				if _, _, err := index.Find(ctx, s, judgeHost); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("index cached verdict: %v", err)
				}
			}
		})
	}
}
