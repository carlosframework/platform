package console

import (
	"context"
	"testing"
	"time"
)

func TestCapLevels(t *testing.T) {
	for _, c := range []struct {
		cap  capID
		used int64
		want capLevel
	}{
		{capRunningThings, 79, levelOK}, {capRunningThings, 80, levelWarn}, {capRunningThings, 100, levelWarn},
		{capRunningThings, 101, levelOver}, {capEmail, 200, levelCeiling}, {capStorage, 200, levelOver},
		{capBandwidth, 250, levelCeiling}, {capAwakeHours, 199, levelOver},
	} {
		if got := evaluateCap(nil, c.cap, c.used, 100, planNow).Level; got != c.want {
			t.Errorf("%s used %d of 100 = %s, want %s", c.cap, c.used, got, c.want)
		}
	}
}

func TestEvaluateCapGraceEnds(t *testing.T) {
	now := planNow.UTC()
	day := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	month := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		cap  capID
		want time.Time
	}{
		{capRunningThings, now.Add(7 * 24 * time.Hour)}, {capStorage, now.Add(7 * 24 * time.Hour)},
		{capEmail, day}, {capBandwidth, month}, {capAwakeHours, month},
	} {
		st := evaluateCap(nil, c.cap, 150, 100, now)
		if !st.GraceEnds.Equal(c.want) || !st.FirstOver.Equal(now) {
			t.Errorf("%s: FirstOver %v GraceEnds %v, want %v and %v", c.cap, st.FirstOver, st.GraceEnds, now, c.want)
		}
	}
}

func TestEvaluateCapKeepsFirstOverWhileOver(t *testing.T) {
	first := evaluateCap(nil, capRunningThings, 4, 3, planNow)
	later := evaluateCap(&first, capRunningThings, 5, 3, planNow.Add(3*24*time.Hour))
	if !later.FirstOver.Equal(first.FirstOver) || !later.GraceEnds.Equal(first.GraceEnds) {
		t.Fatalf("still over: FirstOver %v GraceEnds %v, want %v %v", later.FirstOver, later.GraceEnds, first.FirstOver, first.GraceEnds)
	}
}

func TestEvaluateCapUnderClearsClocks(t *testing.T) {
	over := evaluateCap(nil, capStorage, 150, 100, planNow)
	over.NoticeAt = planNow
	under := evaluateCap(&over, capStorage, 90, 100, planNow.Add(time.Hour))
	if under.Level != levelWarn || !under.FirstOver.IsZero() || !under.GraceEnds.IsZero() || !under.NoticeAt.IsZero() {
		t.Fatalf("back under: %+v, want warn with clocks cleared", under)
	}
}

func TestEvaluateCapNewPeriodClears(t *testing.T) {
	now := planNow.UTC()
	email := evaluateCap(nil, capEmail, 150, 100, now.Add(-24*time.Hour))
	email.WarnedAt, email.NoticeAt = now.Add(-24*time.Hour), now.Add(-24*time.Hour)
	if got := evaluateCap(&email, capEmail, 10, 100, now); got.Level != levelOK || !got.WarnedAt.IsZero() || !got.NoticeAt.IsZero() {
		t.Errorf("email on a new day = %+v, want a fresh row", got)
	}
	bw := evaluateCap(nil, capBandwidth, 150, 100, now.AddDate(0, -1, 0))
	bw.NoticeAt = bw.FirstOver
	if got := evaluateCap(&bw, capBandwidth, 150, 100, now); !got.NoticeAt.IsZero() || !got.FirstOver.Equal(now) {
		t.Errorf("bandwidth in a new month = %+v, want clocks from now", got)
	}
	rt := evaluateCap(nil, capRunningThings, 4, 3, now.AddDate(0, -1, 0))
	if got := evaluateCap(&rt, capRunningThings, 4, 3, now); !got.FirstOver.Equal(rt.FirstOver) {
		t.Errorf("running things a month on: FirstOver %v, want %v (counts never roll)", got.FirstOver, rt.FirstOver)
	}
}

func TestEvaluateCapIsStable(t *testing.T) {
	first := evaluateCap(nil, capEmail, 150, 100, planNow)
	first.NoticeAt, first.WarnedAt, first.RemindedAt = planNow, planNow, planNow
	again := evaluateCap(&first, capEmail, 150, 100, planNow.Add(time.Minute))
	if !again.FirstOver.Equal(first.FirstOver) || !again.GraceEnds.Equal(first.GraceEnds) || !again.NoticeAt.Equal(first.NoticeAt) ||
		!again.WarnedAt.Equal(first.WarnedAt) || !again.RemindedAt.Equal(first.RemindedAt) {
		t.Fatalf("re-evaluated = %+v, want the clocks of %+v", again, first)
	}
}

func TestAfterGraceDue(t *testing.T) {
	st := evaluateCap(nil, capStorage, 150, 100, planNow)
	ended := st.GraceEnds
	if afterGraceDue(st, ended.Add(-time.Second)) {
		t.Error("due before grace ended")
	}
	if afterGraceDue(st, ended) {
		t.Error("due with no notice")
	}
	st.NoticeAt = ended.Add(-71 * time.Hour)
	if afterGraceDue(st, ended) {
		t.Error("due with notice 71h old")
	}
	st.NoticeAt = ended.Add(-72 * time.Hour)
	if !afterGraceDue(st, ended) {
		t.Error("not due with grace ended and notice 72h old")
	}
}

func TestCapStateRoundTrip(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capBandwidth, 150, 100, planNow)
	st.AccountID, st.WarnedAt = acct.ID, planNow
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	got, err := fx.st.CapStates(acct.ID)
	if err != nil || len(got) != 1 {
		t.Fatalf("CapStates = %v, %v", got, err)
	}
	g := got[0]
	if g.Cap != capBandwidth || g.Level != levelOver || g.Used != 150 || g.Limit != 100 || g.Period != st.Period ||
		!g.FirstOver.Equal(st.FirstOver.Truncate(time.Second)) || !g.GraceEnds.Equal(st.GraceEnds) ||
		!g.WarnedAt.Equal(planNow) || !g.NoticeAt.IsZero() {
		t.Fatalf("round trip = %+v, want %+v", g, st)
	}
	if err := fx.st.DeleteCapState(acct.ID, capBandwidth); err != nil {
		t.Fatal(err)
	}
	if got, _ := fx.st.CapStates(acct.ID); len(got) != 0 {
		t.Fatalf("after delete = %v", got)
	}
}

func TestRecordCapNoticeOnlyWhenOver(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	warn := evaluateCap(nil, capEmail, 85, 100, planNow)
	over := evaluateCap(nil, capStorage, 150, 100, planNow)
	warn.AccountID, over.AccountID = acct.ID, acct.ID
	for _, s := range []capState{warn, over} {
		if err := fx.st.PutCapState(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.st.RecordCapNotice(context.Background(), acct.ID, []capState{warn, over}, planNow); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordCapNotice(context.Background(), acct.ID, []capState{over}, planNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := fx.st.CapStates(acct.ID)
	for _, g := range got {
		switch g.Cap {
		case capEmail:
			if !g.NoticeAt.IsZero() {
				t.Errorf("warn row got notice %v", g.NoticeAt)
			}
		case capStorage:
			if !g.NoticeAt.Equal(planNow) {
				t.Errorf("over row notice = %v, want the first, %v", g.NoticeAt, planNow)
			}
		}
	}
}

// Astra plans-4a finding 1: the pass's snapshot upsert must not erase
// notice recorded between its read and its write, within one episode.
func TestPutCapStateKeepsConcurrentNotice(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	st := evaluateCap(nil, capStorage, 150, 100, planNow)
	st.AccountID = acct.ID
	if err := fx.st.PutCapState(st); err != nil {
		t.Fatal(err)
	}
	snapshot := st // the pass read this before the owner's page view
	if err := fx.st.RecordCapNotice(context.Background(), acct.ID, []capState{st}, planNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	snapshot.Used, snapshot.UpdatedAt = 160, planNow.Add(2*time.Minute)
	if err := fx.st.PutCapState(snapshot); err != nil {
		t.Fatal(err)
	}
	if got, _ := capRow(t, fx, acct, capStorage); !got.NoticeAt.Equal(planNow.Add(time.Minute).UTC().Truncate(time.Second)) {
		t.Fatalf("notice after a stale upsert = %v, want the recorded one", got.NoticeAt)
	}
	// A new episode (a different first over) replaces it.
	fresh := evaluateCap(nil, capStorage, 150, 100, planNow.Add(48*time.Hour))
	fresh.AccountID = acct.ID
	if err := fx.st.PutCapState(fresh); err != nil {
		t.Fatal(err)
	}
	if got, _ := capRow(t, fx, acct, capStorage); !got.NoticeAt.IsZero() {
		t.Fatalf("new episode kept the old notice %v", got.NoticeAt)
	}
}

// Finding 2: notice counts only for the episode the owner was shown.
func TestRecordCapNoticeMatchesTheEpisodeShown(t *testing.T) {
	fx := newConsoleFixture(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	yesterday := evaluateCap(nil, capEmail, 150, 100, planNow.Add(-24*time.Hour))
	yesterday.AccountID = acct.ID
	if err := fx.st.PutCapState(yesterday); err != nil {
		t.Fatal(err)
	}
	today := evaluateCap(nil, capEmail, 150, 100, planNow)
	today.AccountID = acct.ID
	if err := fx.st.PutCapState(today); err != nil { // the pass rolled the day after the page read yesterday's row
		t.Fatal(err)
	}
	if err := fx.st.RecordCapNotice(context.Background(), acct.ID, []capState{yesterday}, planNow); err != nil {
		t.Fatal(err)
	}
	if got, _ := capRow(t, fx, acct, capEmail); !got.NoticeAt.IsZero() {
		t.Fatalf("yesterday's warning counted as notice for today: %v", got.NoticeAt)
	}
	if err := fx.st.RecordCapNotice(context.Background(), acct.ID, []capState{today}, planNow.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := capRow(t, fx, acct, capEmail); !got.NoticeAt.IsZero() {
		t.Fatalf("notice dated before the first over counted: %v", got.NoticeAt)
	}
}

// Finding 4: a daily or monthly row from an ended period is never due,
// and is not shown.
func TestExpiredPeriodIsNotDueOrShown(t *testing.T) {
	oct := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	st := evaluateCap(nil, capBandwidth, 150, 100, oct)
	st.NoticeAt = oct.Add(5 * 24 * time.Hour)
	nov := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if afterGraceDue(st, nov) {
		t.Error("October's bandwidth row is due in November")
	}
	if got := planNoticesOf([]capState{st}, nov, nil); len(got) != 0 {
		t.Errorf("October's row shown in November: %v", got)
	}
	if got := planNoticesOf([]capState{st}, oct.Add(time.Hour), nil); len(got) != 1 {
		t.Errorf("current row not shown: %v", got)
	}
}

func TestLeftoverLevels(t *testing.T) {
	for _, c := range []struct {
		cap         capID
		used, limit int64
		want        capLevel
	}{
		{capSidecars, 0, 1, levelOK}, {capSidecars, 1, 1, levelOver}, {capSidecars, 4, 5, levelOver},
		{capSidecars, 400, 1, levelOver}, {capCustomDomains, 0, 0, levelOK}, {capCustomDomains, 2, 0, levelOver},
	} {
		st := evaluateCap(nil, c.cap, c.used, c.limit, planNow)
		if st.Level != c.want {
			t.Errorf("%s used %d limit %d = %s, want %s", c.cap, c.used, c.limit, st.Level, c.want)
		}
		if st.Level.over() && (!st.GraceEnds.Equal(planNow.Add(7*24*time.Hour)) || st.Period != "") {
			t.Errorf("%s: grace ends %v period %q, want planNow+7d and no period", c.cap, st.GraceEnds, st.Period)
		}
	}
	if !leftoverCap(capSidecars) || !leftoverCap(capCustomDomains) || leftoverCap(capRunningThings) {
		t.Fatal("leftoverCap classifies wrongly")
	}
}
