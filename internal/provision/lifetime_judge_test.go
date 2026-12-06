package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

const judgeHost = "shop.example.com"

func judgeRecord() Record {
	return Record{Schema: 1, Account: "bab", App: "shop", Host: judgeHost, Channel: "edge", Environment: "production", Incarnation: 1}
}
func judgeSlot(n uint64, state string) HostIncarnation {
	return HostIncarnation{Account: "bab", App: "shop", Incarnation: n, State: state}
}
func judgePut(t *testing.T, s release.Store, key string, value any) ([]byte, string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	_, tag, err := s.Get(context.Background(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	tag, err = s.Put(context.Background(), key, raw, tag)
	if err != nil {
		t.Fatal(err)
	}
	return raw, tag
}

type judgeStore struct {
	release.Store
	beforeGet func(string)
	afterGet  func(string)
	afterList func(string)
	getError  func(string) error
	puts      int
}

func (s *judgeStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.beforeGet != nil {
		s.beforeGet(key)
	}
	if s.getError != nil {
		if err := s.getError(key); err != nil {
			return nil, "", err
		}
	}
	raw, tag, err := s.Store.Get(ctx, key)
	if s.afterGet != nil {
		s.afterGet(key)
	}
	return raw, tag, err
}
func (s *judgeStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.Store.List(ctx, prefix)
	if s.afterList != nil {
		s.afterList(prefix)
	}
	return keys, err
}
func (s *judgeStore) Put(ctx context.Context, key string, body []byte, tag string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, tag)
}
func judgeObserve(s release.Store, j *LifetimeJudge) Observation {
	return j.Observe(context.Background(), s, "bab", "shop", judgeHost)
}

func TestJudgeReadsRecordThenSlot(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	raw, tag := judgePut(t, base, RecordKey("bab", "shop", judgeHost), judgeRecord())
	_, slotTag := judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotLive))
	var reads []string
	s := &judgeStore{Store: base, beforeGet: func(key string) { reads = append(reads, key) }}
	obs := judgeObserve(s, NewLifetimeJudge())
	if !reflect.DeepEqual(reads, []string{RecordKey("bab", "shop", judgeHost), HostIncarnationKey(judgeHost)}) {
		t.Fatalf("read order %v", reads)
	}
	if obs.Verdict != LifetimeValid || !obs.Present || obs.Rec == nil || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != slotTag {
		t.Fatalf("observation %+v", obs)
	}
	reads = nil
	obs = NewLifetimeJudge().ObserveWith(context.Background(), s, "bab", "shop", judgeHost, raw, tag, nil)
	if !reflect.DeepEqual(reads, []string{HostIncarnationKey(judgeHost)}) || obs.ETag != tag || obs.SlotETag != slotTag {
		t.Fatalf("ObserveWith %+v reads %v", obs, reads)
	}
}

func TestJudgeAcrossConcurrentLifetimeChanges(t *testing.T) {
	for _, transition := range []string{"retire", "recreate", "migrate"} {
		for _, order := range []string{"record-first", "slot-first", "read-straddles", "record-ahead"} {
			t.Run(transition+"/"+order, func(t *testing.T) {
				base := release.NewDirStore(t.TempDir())
				key := RecordKey("bab", "shop", judgeHost)
				old := judgeRecord()
				next := old
				slot := judgeSlot(1, SlotLive)
				switch transition {
				case "retire":
					next.Retired = true
					slot.State = SlotRetired
				case "recreate":
					next.Incarnation = 2
					slot.Incarnation = 2
				case "migrate":
					old.Incarnation = 0
					next = old
					next.IncarnationMigrating = "op-1"
					slot.Intent = "migration op-1"
				}
				_, nextTag := judgePut(t, base, key, next)
				if transition == "migrate" {
					slot.RecordETag = nextTag
				}
				judgePut(t, base, key, old)
				if transition != "migrate" {
					judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotLive))
				}
				var wantRaw []byte
				var wantTag, wantSlotTag string
				installRecord := func() {
					wantRaw, wantTag = judgePut(t, base, key, next)
					if transition == "migrate" {
						slot.RecordETag = wantTag
					}
				}
				installSlot := func() { _, wantSlotTag = judgePut(t, base, HostIncarnationKey(judgeHost), slot) }
				reads := 0
				s := &judgeStore{Store: base}
				switch order {
				case "record-first":
					installRecord()
					s.beforeGet = func(k string) {
						if k == HostIncarnationKey(judgeHost) {
							reads++
							if reads == 1 {
								installSlot()
							}
						}
					}
				case "slot-first":
					installSlot()
					s.afterGet = func(k string) {
						if k == key {
							reads++
							if reads == 1 {
								installRecord()
							}
						}
					}
				case "read-straddles":
					s.afterGet = func(k string) {
						if k == key {
							reads++
							if reads == 1 {
								installRecord()
								installSlot()
							}
						}
					}
				case "record-ahead":
					installRecord()
					// A migration marker with no slot is already valid. For
					// the other transitions, publish the slot after round one.
					if transition == "migrate" {
						installSlot()
					} else {
						s.afterGet = func(k string) {
							if k == HostIncarnationKey(judgeHost) {
								reads++
								if reads == 1 {
									installSlot()
								}
							}
						}
					}
				}
				obs := judgeObserve(s, NewLifetimeJudge())
				verdict := LifetimeValid
				if transition == "retire" {
					verdict = LifetimeStale
				}
				if obs.Verdict != verdict || !obs.Present || obs.Rec == nil || !bytes.Equal(obs.Raw, wantRaw) || obs.ETag != wantTag || obs.SlotETag != wantSlotTag {
					t.Fatalf("observation %+v; want verdict %v, raw %s, tag %s, slot %s", obs, verdict, wantRaw, wantTag, wantSlotTag)
				}
			})
		}
	}
	t.Run("slot changes every round", func(t *testing.T) {
		base := release.NewDirStore(t.TempDir())
		raw, tag := judgePut(t, base, RecordKey("bab", "shop", judgeHost), judgeRecord())
		count := 0
		lastTag := ""
		s := &judgeStore{Store: base, beforeGet: func(k string) {
			if k == HostIncarnationKey(judgeHost) {
				count++
				_, lastTag = judgePut(t, base, k, judgeSlot(uint64(count+1), SlotRetired))
			}
		}}
		obs := judgeObserve(s, NewLifetimeJudge())
		if obs.Verdict != LifetimeUnreadable || !errors.Is(obs.Err, ErrLifetimeUnreadable) || errors.Is(obs.Err, ErrRecordIndexRetry) || !strings.Contains(obs.Err.Error(), judgeHost) || count != 3 || !obs.Present || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != lastTag {
			t.Fatalf("exhaustion %+v rounds %d", obs, count)
		}
	})
}

func TestNilJudgeIsClaimsOn(t *testing.T) {
	for _, mode := range []string{"valid", "absent", "corrupt", "mismatch", "read-error", "retired"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			key := RecordKey("bab", "shop", judgeHost)
			rec := judgeRecord()
			rec.Retired = mode == "retired"
			if mode == "mismatch" {
				rec.App = "other"
			}
			if mode != "absent" {
				judgePut(t, base, key, rec)
			}
			if mode == "corrupt" {
				putReplace(t, base, key, []byte("broken"))
			}
			s := &judgeStore{Store: base, getError: func(k string) error {
				if k == HostIncarnationKey(judgeHost) {
					t.Fatal("nil judge read slot")
				}
				if mode == "read-error" {
					return os.ErrPermission
				}
				return nil
			}}
			got, tag, err := ReadRecordJudged(context.Background(), s, nil, "bab", "shop", judgeHost)
			want, wtag, werr := GetRecordETag(context.Background(), s, "bab", "shop", judgeHost)
			if !reflect.DeepEqual(got, want) || tag != wtag || !sameJudgeError(err, werr) {
				t.Fatalf("judged %v %s %v; raw %v %s %v", got, tag, err, want, wtag, werr)
			}
			obs := judgeObserve(s, nil)
			if mode == "absent" && (obs.Present || obs.Verdict != LifetimeValid) {
				t.Fatalf("absent %+v", obs)
			}
			if (mode == "corrupt" || mode == "mismatch") && (!obs.Present || obs.Rec != nil || len(obs.Raw) == 0 || obs.ETag == "" || obs.Verdict != LifetimeCorrupt) {
				t.Fatalf("corrupt %+v", obs)
			}
			if mode == "read-error" && (obs.Present || obs.Verdict != LifetimeUnreadable || !errors.Is(obs.Err, os.ErrPermission)) {
				t.Fatalf("error %+v", obs)
			}
		})
	}
	ctx := context.Background()
	if WithLifetimes(ctx, nil) != ctx {
		t.Fatal("nil WithLifetimes is not identity")
	}
	j := NewLifetimeJudge()
	ctx = WithLifetimes(ctx, j)
	if JudgeFrom(ctx) != j || ctx.Value(recordSequenceKey{}) != true {
		t.Fatal("lifetime context missing judge or sequence")
	}
	if JudgeFrom(WithJudge(ctx, nil)) != nil {
		t.Fatal("nil judge did not shadow parent")
	}
}
func sameJudgeError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Error() == b.Error()
}

func TestJudgeUnreadableAndExhausted(t *testing.T) {
	for _, mode := range []string{"malformed-slot", "slot-error", "record-error", "record-incarnation", "record-move-seq", "slot-incarnation"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			rec := judgeRecord()
			slot := judgeSlot(1, SlotLive)
			if mode == "record-incarnation" {
				rec.Incarnation = uint64(math.MaxInt64) + 1
			}
			if mode == "record-move-seq" {
				rec.MoveSeq = uint64(math.MaxInt64) + 1
			}
			if mode == "slot-incarnation" {
				slot.Incarnation = uint64(math.MaxInt64) + 1
			}
			judgePut(t, base, RecordKey("bab", "shop", judgeHost), rec)
			judgePut(t, base, HostIncarnationKey(judgeHost), slot)
			if mode == "malformed-slot" {
				putReplace(t, base, HostIncarnationKey(judgeHost), []byte("{}"))
			}
			s := &judgeStore{Store: base, getError: func(k string) error {
				if (mode == "slot-error" && k == HostIncarnationKey(judgeHost)) || (mode == "record-error" && k == RecordKey("bab", "shop", judgeHost)) {
					return os.ErrPermission
				}
				return nil
			}}
			obs := judgeObserve(s, NewLifetimeJudge())
			want := ErrLifetimeExhausted
			if mode == "malformed-slot" {
				want = ErrSlotMalformed
			}
			if mode == "slot-error" || mode == "record-error" {
				want = os.ErrPermission
			}
			if obs.Verdict != LifetimeUnreadable || !errors.Is(obs.Err, want) {
				t.Fatalf("%+v want %v", obs, want)
			}
		})
	}
}

func TestUpdateRecordRefusesAStaleRecordUnderAJudge(t *testing.T) {
	for _, kind := range []string{"seed", "region", "move"} {
		for _, judged := range []bool{false, true} {
			t.Run(kind+"/"+map[bool]string{true: "judged", false: "legacy"}[judged], func(t *testing.T) {
				base := release.NewDirStore(t.TempDir())
				raw, tag := judgePut(t, base, RecordKey("bab", "shop", judgeHost), judgeRecord())
				judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(2, SlotLive))
				s := &judgeStore{Store: base}
				ctx := context.Background()
				if judged {
					ctx = WithJudge(ctx, NewLifetimeJudge())
				}
				called := false
				mut := func(r *Record) error { called = true; r.Region = "region-b"; return nil }
				var err error
				switch kind {
				case "seed":
					_, err = SetRecordSeed(ctx, s, "bab", "shop", judgeHost, mut)
				case "region":
					err = SetRecordRegion(ctx, s, "bab", "shop", judgeHost, "region-b")
				case "move":
					_, err = SetRecordMove(ctx, s, "bab", "shop", judgeHost, mut)
				}
				if judged {
					after, afterTag, _ := base.Get(ctx, RecordKey("bab", "shop", judgeHost))
					if !errors.Is(err, os.ErrNotExist) || called || s.puts != 0 || !bytes.Equal(after, raw) || afterTag != tag {
						t.Fatalf("stale mutated: %v called %v puts %d", err, called, s.puts)
					}
				} else if err != nil || s.puts != 1 {
					t.Fatalf("legacy %v puts %d", err, s.puts)
				}
			})
		}
	}
}

func TestClaimRawUpdateRecordIsJudged(t *testing.T) {
	for _, mode := range []string{"stale", "absent", "corrupt", "unreadable", "valid", "etag-conflict", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			rec := judgeRecord()
			_, tag := judgePut(t, base, RecordKey("bab", "shop", judgeHost), rec)
			slot := judgeSlot(1, SlotLive)
			if mode == "stale" || mode == "legacy" {
				slot.Incarnation = 2
			}
			judgePut(t, base, HostIncarnationKey(judgeHost), slot)
			if mode == "absent" {
				if err := base.Delete(context.Background(), RecordKey("bab", "shop", judgeHost)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "corrupt" {
				putReplace(t, base, RecordKey("bab", "shop", judgeHost), []byte("broken"))
			}
			s := &judgeStore{Store: base, getError: func(k string) error {
				if mode == "unreadable" && k == HostIncarnationKey(judgeHost) {
					return os.ErrPermission
				}
				return nil
			}}
			ctx := WithLifetimes(context.Background(), NewLifetimeJudge())
			if mode == "legacy" {
				ctx = context.Background()
			}
			if mode == "etag-conflict" {
				tag = "wrong"
			}
			rec.Region = "region-b"
			err := claimRawUpdateRecord(ctx, s, rec, tag)
			var want error
			switch mode {
			case "stale", "absent":
				want = os.ErrNotExist
			case "corrupt":
				want = ErrRecordCorrupt
			case "unreadable":
				want = os.ErrPermission
			case "etag-conflict":
				want = release.ErrCASConflict
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v want %v", err, want)
			}
			if want != nil && s.puts != 0 {
				t.Fatal("refusal wrote record")
			}
			if mode == "valid" {
				got, _ := GetRecord(ctx, base, "bab", "shop", judgeHost)
				if got.RecordSeq != 1 {
					t.Fatalf("sequence %d", got.RecordSeq)
				}
			}
		})
	}
}

func TestListedKeyAbsenceIsNotStaleness(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, slotExists := range []bool{false, true} {
			t.Run(map[bool]string{true: "judged", false: "legacy"}[enabled]+map[bool]string{true: "/slot", false: "/no-slot"}[slotExists], func(t *testing.T) {
				base := release.NewDirStore(t.TempDir())
				var j *LifetimeJudge
				if enabled {
					j = NewLifetimeJudge()
				}
				key := RecordKey("bab", "shop", judgeHost)
				if slotExists {
					judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotRetired))
				}
				s := &judgeStore{Store: base, afterList: func(prefix string) {
					if strings.HasPrefix(prefix, "apps/") {
						if err := base.Delete(context.Background(), key); err != nil && !errors.Is(err, os.ErrNotExist) {
							t.Fatal(err)
						}
					}
				}}
				for _, kind := range []string{"strict", "complete", "all-strict", "tolerant"} {
					judgePut(t, base, key, judgeRecord())
					ctx := context.Background()
					switch kind {
					case "strict":
						_, _, err := ListRecordsStrictJudged(ctx, s, j, "bab", "shop", 10)
						if !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("strict %v", err)
						}
					case "complete":
						_, _, skipped, err := ListRecordsCompleteJudged(ctx, s, j, "bab", "shop", 10)
						if err != nil || !reflect.DeepEqual(skipped, []string{judgeHost}) {
							t.Fatalf("complete %v %v", skipped, err)
						}
					case "all-strict":
						_, _, err := ListAllRecordsStrictJudged(ctx, s, j)
						if !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("all strict %v", err)
						}
					case "tolerant":
						_, complete, err := ListAllRecordsTolerantJudged(ctx, s, j)
						if err != nil || complete {
							t.Fatalf("tolerant %v %v", complete, err)
						}
					}
				}
			})
		}
	}
}

func TestJudgedListingsDropStaleKeepValid(t *testing.T) {
	for _, bad := range []string{"none", "unreadable", "corrupt"} {
		t.Run(bad, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			valid := judgeRecord()
			judgePut(t, base, RecordKey(valid.Account, valid.App, valid.Host), valid)
			judgePut(t, base, HostIncarnationKey(valid.Host), judgeSlot(1, SlotLive))
			stale := valid
			stale.Host = "stale.example.com"
			judgePut(t, base, RecordKey(stale.Account, stale.App, stale.Host), stale)
			judgePut(t, base, HostIncarnationKey(stale.Host), judgeSlot(2, SlotLive))
			broken := valid
			broken.Host = "broken.example.com"
			if bad != "none" {
				judgePut(t, base, RecordKey(broken.Account, broken.App, broken.Host), broken)
				if bad == "corrupt" {
					putReplace(t, base, RecordKey(broken.Account, broken.App, broken.Host), []byte("broken"))
				}
			}
			s := &judgeStore{Store: base, getError: func(k string) error {
				if bad == "unreadable" && k == HostIncarnationKey(broken.Host) {
					return os.ErrPermission
				}
				return nil
			}}
			ctx := context.Background()
			j := NewLifetimeJudge()
			check := func(recs []Record) {
				t.Helper()
				if len(recs) != 1 || recs[0].Host != judgeHost {
					t.Fatalf("records %+v", recs)
				}
			}
			recs, truncated, skipped, err := ListRecordsCompleteJudged(ctx, s, j, "bab", "shop", 10)
			check(recs)
			if err != nil || truncated || len(skipped) != map[bool]int{true: 1, false: 0}[bad != "none"] {
				t.Fatalf("complete %v %v %v", truncated, skipped, err)
			}
			recs, truncated, err = ListRecordsJudged(ctx, s, j, "bab", "shop", 10)
			check(recs)
			if err != nil || truncated {
				t.Fatal(err)
			}
			for _, all := range []bool{false, true} {
				var unreadable map[string]bool
				if all {
					recs, unreadable, err = ListAllRecordsStrictJudged(ctx, s, j)
				} else {
					recs, unreadable, err = ListRecordsStrictJudged(ctx, s, j, "bab", "shop", 10)
				}
				if bad == "unreadable" {
					if !errors.Is(err, os.ErrPermission) {
						t.Fatalf("strict error %v", err)
					}
				} else {
					check(recs)
					if err != nil || unreadable[broken.Host] != (bad == "corrupt") {
						t.Fatalf("strict %v %v", unreadable, err)
					}
				}
			}
			recs, complete, err := ListAllRecordsTolerantJudged(ctx, s, j)
			check(recs)
			if err != nil || complete != (bad != "unreadable") {
				t.Fatalf("tolerant %v %v", complete, err)
			}
		})
	}
}

func TestNilJudgeListingsEqualUnjudged(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"valid", "corrupt", "mismatch", "retired", "read-error"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			rec := judgeRecord()
			if mode == "retired" {
				rec.Retired = true
			}
			if mode == "mismatch" {
				rec.App = "other"
			}
			judgePut(t, base, RecordKey("bab", "shop", judgeHost), rec)
			if mode == "corrupt" {
				putReplace(t, base, RecordKey("bab", "shop", judgeHost), []byte("broken"))
			}
			s := &judgeStore{Store: base, getError: func(key string) error {
				if strings.HasPrefix(key, "control/host-incarnations/") {
					t.Error("nil listing read a slot")
					return os.ErrPermission
				}
				if mode == "read-error" && key == RecordKey("bab", "shop", judgeHost) {
					return os.ErrPermission
				}
				return nil
			}}
			for _, cap := range []int{-1, 0, 1, 2} {
				got, gt, gs, ge := ListRecordsCompleteJudged(ctx, s, nil, "bab", "shop", cap)
				want, wt, ws, we := ListRecordsComplete(ctx, s, "bab", "shop", cap)
				if !reflect.DeepEqual(got, want) || gt != wt || !reflect.DeepEqual(gs, ws) || !sameJudgeError(ge, we) {
					t.Fatalf("complete differs: %+v %v %v %v / %+v %v %v %v", got, gt, gs, ge, want, wt, ws, we)
				}
				got, gt, ge = ListRecordsJudged(ctx, s, nil, "bab", "shop", cap)
				want, wt, we = ListRecords(ctx, s, "bab", "shop", cap)
				if !reflect.DeepEqual(got, want) || gt != wt || !sameJudgeError(ge, we) {
					t.Fatal("display differs")
				}
				got, gu, ge := ListRecordsStrictJudged(ctx, s, nil, "bab", "shop", cap)
				want, wu, we := ListRecordsStrict(ctx, s, "bab", "shop", cap)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gu, wu) || !sameJudgeError(ge, we) {
					t.Fatal("strict differs")
				}
			}
			got, gu, ge := ListAllRecordsStrictJudged(ctx, s, nil)
			want, wu, we := ListAllRecordsStrict(ctx, s)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gu, wu) || !sameJudgeError(ge, we) {
				t.Fatal("all strict differs")
			}
			got, gc, ge := ListAllRecordsTolerantJudged(ctx, s, nil)
			want, wc, we := ListAllRecordsTolerant(ctx, s)
			if !reflect.DeepEqual(got, want) || gc != wc || !sameJudgeError(ge, we) {
				t.Fatal("all tolerant differs")
			}
		})
	}
}

func TestJudgeAbsentCorruptAndStableStale(t *testing.T) {
	for _, mode := range []string{"absent-no-slot", "absent-live-slot", "absent-retired-slot", "corrupt", "mismatch", "stale", "tombstone"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			key := RecordKey("bab", "shop", judgeHost)
			var raw []byte
			var tag, slotTag string
			if !strings.HasPrefix(mode, "absent") {
				rec := judgeRecord()
				if mode == "tombstone" {
					rec.Retired = true
				}
				if mode == "mismatch" {
					rec.App = "other"
				}
				raw, tag = judgePut(t, base, key, rec)
			}
			if mode == "corrupt" {
				raw = []byte("broken")
				var err error
				tag, err = base.Put(context.Background(), key, raw, tag)
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode != "absent-no-slot" {
				slot := judgeSlot(2, SlotLive)
				if mode == "absent-retired-slot" {
					slot.State = SlotRetired
				}
				_, slotTag = judgePut(t, base, HostIncarnationKey(judgeHost), slot)
			}
			reads := 0
			s := &judgeStore{Store: base, beforeGet: func(k string) { reads++ }}
			obs := judgeObserve(s, NewLifetimeJudge())
			verdict := LifetimeStale
			rounds := 1
			if mode == "stale" || mode == "tombstone" {
				rounds = 2
			}
			if mode == "absent-no-slot" {
				verdict = LifetimeValid
			}
			if mode == "corrupt" || mode == "mismatch" {
				verdict = LifetimeCorrupt
			}
			if obs.Present != !strings.HasPrefix(mode, "absent") || obs.Verdict != verdict || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != slotTag || reads != 2*rounds {
				t.Fatalf("observation %+v reads %d", obs, reads)
			}
			if (strings.HasPrefix(mode, "absent") || verdict == LifetimeCorrupt) && obs.Rec != nil {
				t.Fatal("absent/corrupt observation has record")
			}
			if verdict == LifetimeCorrupt && !errors.Is(obs.Err, ErrRecordCorrupt) {
				t.Fatalf("corrupt error %v", obs.Err)
			}
		})
	}
}

func TestJudgeRetryReturnsLatestRecordOnThirdRound(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	key := RecordKey("bab", "shop", judgeHost)
	rec := judgeRecord()
	judgePut(t, base, key, rec)
	var raw []byte
	var tag, slotTag string
	round := 0
	s := &judgeStore{Store: base, beforeGet: func(k string) {
		if k == key {
			round++
			if round == 3 {
				rec.Incarnation = 3
				raw, tag = judgePut(t, base, key, rec)
			}
		}
		if k == HostIncarnationKey(judgeHost) && round < 3 {
			_, slotTag = judgePut(t, base, k, judgeSlot(uint64(round+1), SlotLive))
		}
	}}
	obs := judgeObserve(s, NewLifetimeJudge())
	if round != 3 || obs.Verdict != LifetimeValid || !obs.Present || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != slotTag || obs.Rec.Incarnation != 3 {
		t.Fatalf("observation %+v rounds %d", obs, round)
	}
}

type judgeConflictStore struct {
	release.Store
	conflict func()
	puts     int
}

func (s *judgeConflictStore) Put(ctx context.Context, key string, raw []byte, etag string) (string, error) {
	s.puts++
	if s.puts == 1 {
		s.conflict()
		return "", release.ErrCASConflict
	}
	return s.Store.Put(ctx, key, raw, etag)
}
func TestUpdateRecordJudgeRechecksLifetimeAfterCASConflict(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	judgePut(t, base, RecordKey("bab", "shop", judgeHost), judgeRecord())
	judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotLive))
	s := &judgeConflictStore{Store: base, conflict: func() { judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotRetired)) }}
	calls := 0
	_, err := SetRecordMove(WithLifetimes(context.Background(), NewLifetimeJudge()), s, "bab", "shop", judgeHost, func(r *Record) error { calls++; r.Region = "region-b"; return nil })
	if !errors.Is(err, os.ErrNotExist) || calls != 1 || s.puts != 1 {
		t.Fatalf("retry %v calls %d puts %d", err, calls, s.puts)
	}
}

func TestJudgeObserveWithReplacesPrefetchedStaleRead(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	key := RecordKey("bab", "shop", judgeHost)
	oldRaw, oldTag := judgePut(t, base, key, judgeRecord())
	next := judgeRecord()
	next.Incarnation = 2
	raw, tag := judgePut(t, base, key, next)
	_, slotTag := judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(2, SlotLive))
	var reads []string
	s := &judgeStore{Store: base, beforeGet: func(k string) { reads = append(reads, k) }}
	obs := NewLifetimeJudge().ObserveWith(context.Background(), s, "bab", "shop", judgeHost, oldRaw, oldTag, nil)
	if !obs.Present || obs.Verdict != LifetimeValid || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != slotTag || !reflect.DeepEqual(reads, []string{HostIncarnationKey(judgeHost), key, HostIncarnationKey(judgeHost)}) {
		t.Fatalf("observation %+v reads %v", obs, reads)
	}
}

func TestJudgeCounterBoundary(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	rec := judgeRecord()
	rec.Incarnation = math.MaxInt64
	rec.MoveSeq = math.MaxInt64
	raw, tag := judgePut(t, base, RecordKey("bab", "shop", judgeHost), rec)
	_, slotTag := judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(math.MaxInt64, SlotLive))
	obs := judgeObserve(base, NewLifetimeJudge())
	if obs.Verdict != LifetimeValid || !obs.Present || !bytes.Equal(obs.Raw, raw) || obs.ETag != tag || obs.SlotETag != slotTag {
		t.Fatalf("boundary %+v", obs)
	}
	judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(uint64(math.MaxInt64)+1, SlotLive))
	if _, _, err := ReadHostIncarnation(context.Background(), base, judgeHost); !errors.Is(err, ErrLifetimeExhausted) {
		t.Fatalf("slot read %v", err)
	}
}

func TestJudgedListingCapCountsKeys(t *testing.T) {
	base := release.NewDirStore(t.TempDir())
	stale := judgeRecord()
	stale.Host = "a.example.com"
	judgePut(t, base, RecordKey("bab", "shop", stale.Host), stale)
	judgePut(t, base, HostIncarnationKey(stale.Host), judgeSlot(2, SlotLive))
	valid := judgeRecord()
	judgePut(t, base, RecordKey("bab", "shop", judgeHost), valid)
	judgePut(t, base, HostIncarnationKey(judgeHost), judgeSlot(1, SlotLive))
	j := NewLifetimeJudge()
	ctx := context.Background()
	for _, cap := range []int{-1, 0, 1} {
		recs, truncated, skipped, err := ListRecordsCompleteJudged(ctx, base, j, "bab", "shop", cap)
		if len(recs) != 0 || !truncated || len(skipped) != 0 || err != nil {
			t.Fatalf("cap %d: %v %v %v %v", cap, recs, truncated, skipped, err)
		}
		if _, _, err := ListRecordsStrictJudged(ctx, base, j, "bab", "shop", cap); !errors.Is(err, ErrRecordsTruncated) {
			t.Fatalf("strict cap %d: %v", cap, err)
		}
	}
}

func TestJudgedTolerantListingCorruptBodyKeepsCompleteTrue(t *testing.T) {
	for _, mode := range []string{"corrupt", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			rec := judgeRecord()
			key := RecordKey(rec.Account, rec.App, rec.Host)
			judgePut(t, base, key, rec)
			judgePut(t, base, HostIncarnationKey(rec.Host), judgeSlot(1, SlotLive))
			if mode == "corrupt" {
				putReplace(t, base, key, []byte("broken"))
			}
			s := &judgeStore{Store: base, getError: func(k string) error {
				if mode == "unreadable" && k == HostIncarnationKey(rec.Host) {
					return os.ErrPermission
				}
				return nil
			}}
			ctx := context.Background()
			recs, complete, unreadable, _, err := readAllRecordsJudged(ctx, s, NewLifetimeJudge(), false, nil, nil)
			if err != nil || len(recs) != 0 {
				t.Fatalf("recs %+v err %v", recs, err)
			}
			if mode == "corrupt" && (!complete || !unreadable[rec.Host]) {
				t.Fatalf("corrupt body: complete %v unreadable %v", complete, unreadable)
			}
			if mode == "unreadable" && (complete || unreadable[rec.Host]) {
				t.Fatalf("unreadable observation: complete %v unreadable %v", complete, unreadable)
			}
			_, got, err := ListAllRecordsTolerantJudged(ctx, s, NewLifetimeJudge())
			if err != nil || got != (mode == "corrupt") {
				t.Fatalf("tolerant %v %v", got, err)
			}
		})
	}
}

// Restore evidence from instance records is three-valued (self-serve moves
// plan 1, Task 4): a valid record is evidence, a stale body, a tombstone or
// a key gone since the listing is nothing, and a corrupt or unreadable one,
// or more keys than the cap, is unknown.
func TestRecordEvidenceJudgedIsThreeValued(t *testing.T) {
	ctx := context.Background()
	j := NewLifetimeJudge()
	put := func(t *testing.T, s release.Store, host string, slot *HostIncarnation, body any) {
		t.Helper()
		rec := judgeRecord()
		rec.Host = host
		if body == nil {
			judgePut(t, s, RecordKey("bab", "shop", host), rec)
		} else if _, err := s.Put(ctx, RecordKey("bab", "shop", host), body.([]byte), ""); err != nil {
			t.Fatal(err)
		}
		if slot != nil {
			judgePut(t, s, HostIncarnationKey(host), *slot)
		}
	}
	live, retired := judgeSlot(1, SlotLive), judgeSlot(1, SlotRetired)
	cases := []struct {
		name    string
		arrange func(t *testing.T, s release.Store)
		getErr  string
		max     int
		valid   int
		unknown bool
	}{
		{"a valid record", func(t *testing.T, s release.Store) { put(t, s, "a.example.com", &live, nil) }, "", 10, 1, false},
		{"a stale body", func(t *testing.T, s release.Store) { put(t, s, "a.example.com", &retired, nil) }, "", 10, 0, false},
		{"a tombstone", func(t *testing.T, s release.Store) {
			rec := judgeRecord()
			rec.Host = "a.example.com"
			raw, _ := json.Marshal(rec)
			tomb, _ := TombstoneBody(raw)
			put(t, s, "a.example.com", &live, tomb)
		}, "", 10, 0, false},
		{"a corrupt body", func(t *testing.T, s release.Store) { put(t, s, "a.example.com", nil, []byte("{")) }, "", 10, 0, true},
		{"an unreadable key", func(t *testing.T, s release.Store) { put(t, s, "a.example.com", &live, nil) }, "a.example.com", 10, 0, true},
		{"more keys than the cap", func(t *testing.T, s release.Store) {
			put(t, s, "a.example.com", &live, nil)
			put(t, s, "b.example.com", &retired, nil)
		}, "", 1, 1, true},
		{"a valid record beside a stale one", func(t *testing.T, s release.Store) {
			put(t, s, "a.example.com", &live, nil)
			put(t, s, "b.example.com", &retired, nil)
		}, "", 10, 1, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			base := release.NewDirStore(t.TempDir())
			c.arrange(t, base)
			s := &judgeStore{Store: base, getError: func(k string) error {
				if c.getErr != "" && k == RecordKey("bab", "shop", c.getErr) {
					return os.ErrPermission
				}
				return nil
			}}
			recs, unknown, err := RecordEvidenceJudged(ctx, s, j, "bab", "shop", c.max)
			if err != nil || len(recs) != c.valid || unknown != c.unknown {
				t.Fatalf("evidence = %d records, unknown %v, %v; want %d, %v", len(recs), unknown, err, c.valid, c.unknown)
			}
		})
	}
	t.Run("a key gone since the listing", func(t *testing.T) {
		base := release.NewDirStore(t.TempDir())
		put(t, base, "a.example.com", &live, nil)
		s := &judgeStore{Store: base, afterList: func(string) {
			_ = base.Delete(ctx, RecordKey("bab", "shop", "a.example.com"))
		}}
		recs, unknown, err := RecordEvidenceJudged(ctx, s, j, "bab", "shop", 10)
		if err != nil || len(recs) != 0 || unknown {
			t.Fatalf("evidence = %d, unknown %v, %v; want nothing, known", len(recs), unknown, err)
		}
	})
	if _, _, err := RecordEvidenceJudged(ctx, release.NewDirStore(t.TempDir()), nil, "bab", "shop", 10); err == nil {
		t.Fatal("a nil judge gave evidence")
	}
}

func TestInstanceRecordKeyOfIsTheRecordKeyShape(t *testing.T) {
	for key, want := range map[string]bool{
		RecordKey("bab", "shop", "a.example.com"): true,
		"apps/bab/shop/instances.json":            false,
		"apps/bab/shop/instances/x/y.json":        false,
		RecordKey("bab", "web", "a.example.com"):  false,
		"apps/bab/shop/sidecars/job.json":         false,
		"apps/bab/shop/channels/stable.json":      false,
	} {
		if got := IsInstanceRecordKeyOf(key, "bab", "shop"); got != want {
			t.Fatalf("IsInstanceRecordKeyOf(%q) = %v, want %v", key, got, want)
		}
	}
}

// TestListRecordReplicasJudged: the judged replica listing leaves out a
// replica record its slot no longer vouches for; a nil judge is
// ListRecordReplicas.
func TestListRecordReplicasJudged(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	stale := Record{Schema: 1, Account: "bab", App: "shop", Host: judgeHost, Channel: "edge", Role: "replica"}
	legacy := Record{Schema: 1, Account: "bab", App: "shop", Host: "eu." + judgeHost, Channel: "edge", Role: "replica"}
	home := Record{Schema: 1, Account: "bab", App: "shop", Host: "home." + judgeHost, Channel: "edge"}
	for _, rec := range []Record{stale, legacy, home} {
		judgePut(t, s, RecordKey("bab", "shop", rec.Host), rec)
	}
	judgePut(t, s, HostIncarnationKey(judgeHost), judgeSlot(1, SlotRetired))
	hosts := func(recs []Record) []string {
		var out []string
		for _, r := range recs {
			out = append(out, r.Host)
		}
		return out
	}
	judged, err := ListRecordReplicasJudged(ctx, s, NewLifetimeJudge(), "bab", "shop", 10)
	if err != nil || !reflect.DeepEqual(hosts(judged), []string{legacy.Host}) {
		t.Fatalf("judged replicas %v, %v; want only %s", hosts(judged), err, legacy.Host)
	}
	plain, err := ListRecordReplicas(ctx, s, "bab", "shop", 10)
	if err != nil {
		t.Fatal(err)
	}
	nilJudged, err := ListRecordReplicasJudged(ctx, s, nil, "bab", "shop", 10)
	if err != nil || !reflect.DeepEqual(nilJudged, plain) || !reflect.DeepEqual(hosts(plain), []string{legacy.Host, judgeHost}) {
		t.Fatalf("nil judge %v (%v), unjudged %v", hosts(nilJudged), err, hosts(plain))
	}
}

// The catch-all label counts (internal/domains) read the judge through
// domains.InstanceObserverFrom, which WithJudge records beside JudgeFrom: the
// two agree, a nil judge overrides an outer one, and no context ever holds a
// non-nil observer wrapping a nil judge (final review F3).
func TestInstanceObserverFollowsTheJudge(t *testing.T) {
	ctx := context.Background()
	if domains.InstanceObserverFrom(ctx) != nil || InstanceObserver(nil) != nil {
		t.Fatal("an unarmed context, or a nil judge, has an observer")
	}
	j := NewLifetimeJudge()
	on := WithLifetimes(ctx, j)
	if o, ok := domains.InstanceObserverFrom(on).(*LifetimeJudge); !ok || o != j || JudgeFrom(on) != j {
		t.Fatalf("armed: observer %v, judge %v, want both %p", domains.InstanceObserverFrom(on), JudgeFrom(on), j)
	}
	off := WithJudge(on, nil)
	if domains.InstanceObserverFrom(off) != nil || JudgeFrom(off) != nil {
		t.Fatal("a nil judge did not override the outer one for both readers")
	}

	s := release.NewDirStore(t.TempDir())
	verdict := func(host string) domains.InstanceVerdict {
		return j.ObserveInstance(ctx, s, "bab", "shop", host)
	}
	put := func(host string, body []byte) {
		if _, err := s.Put(ctx, RecordKey("bab", "shop", host), body, ""); err != nil {
			t.Fatal(err)
		}
	}
	rec := func(host string, inc uint64) []byte {
		b, _ := json.Marshal(Record{Schema: 1, Host: host, App: "shop", Account: "bab", Channel: "stable", Incarnation: inc})
		return b
	}
	slot := func(host, state string) {
		if _, err := WriteHostIncarnation(ctx, s, host, HostIncarnation{Incarnation: 1, State: state, Account: "bab", App: "shop"}, ""); err != nil {
			t.Fatal(err)
		}
	}
	slot("live.example.com", SlotLive)
	put("live.example.com", rec("live.example.com", 1))
	slot("old.example.com", SlotRetired)
	put("old.example.com", rec("old.example.com", 1))
	put("bad.example.com", []byte("{not a record"))
	for host, want := range map[string]domains.InstanceVerdict{
		"live.example.com": domains.InstanceLive,
		"old.example.com":  domains.InstanceGone,
		"gone.example.com": domains.InstanceGone,
		"bad.example.com":  domains.InstanceUnknown,
	} {
		if got := verdict(host); got != want {
			t.Errorf("%s = %v, want %v", host, got, want)
		}
	}
}
