package lease

import (
	"context"
	"errors"
	"testing"
)

// A promotion replaces the destination, so it deletes nothing until every
// copy has landed (#2053, review round 5, P1-3). A staged object that
// changes between the listing and its copy defers that copy: an ordinary
// round counts it and still deletes, for its next round to finish; a
// promotion stops before the delete phase, and every file the destination
// had is still there.
func TestMirrorPrefixPromoteDeletesNothingWhenACopyIsDeferred(t *testing.T) {
	for _, promote := range []bool{false, true} {
		f := newFakeMirror()
		f.put("b", "moves/h/ltx/0/0000000000000001-0000000000000007.ltx", "s1")
		f.put("b", "moves/h/ltx/0/0000000000000008-0000000000000008.ltx", "s2")
		old := []string{
			"instances/h/ltx/0/0000000000000001-0000000000000004.ltx",
			"instances/h/ltx/0/0000000000000005-0000000000000005.ltx",
		}
		for i, k := range old {
			f.put("b", k, "d"+string(rune('1'+i)))
		}
		f.beforeCopy = func(srcKey string) {
			if srcKey == "moves/h/ltx/0/0000000000000008-0000000000000008.ltx" {
				f.put("b", srcKey, "s2-rewritten")
			}
		}
		var round MirrorRound
		var err error
		if promote {
			round, err = MirrorPrefixPromote(context.Background(), f, "b", "moves/h/", "b", "instances/h", Receipts{})
		} else {
			round, err = MirrorPrefix(context.Background(), f, "b", "moves/h/", "b", "instances/h", Receipts{})
		}
		if round.Deferred != 1 {
			t.Fatalf("promote=%v: deferred %d, want 1", promote, round.Deferred)
		}
		kept := 0
		for _, k := range old {
			if _, ok := f.object("b", k); ok {
				kept++
			}
		}
		switch {
		case !promote && (err != nil || kept != 0):
			t.Fatalf("an ordinary round = %v, kept %d of the old files; want its deletes to run as before", err, kept)
		case promote && (!errors.Is(err, ErrPromotionIncomplete) || !errors.Is(err, ErrCopySourceChanged)):
			t.Fatalf("a promotion with a deferred copy = %v, want ErrPromotionIncomplete", err)
		case promote && kept != len(old):
			t.Fatalf("a promotion with a deferred copy deleted %d of the destination's files", len(old)-kept)
		}
	}
}
