package console

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPDFLimitsParse(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  pdfLimits
		bad   bool
	}{
		{"", pdfLimits{4, 60, 20, 16, 8}, false},
		// Four numbers keep their old meaning: the first caps each app and the account.
		{"2,10,5,8", pdfLimits{2, 10, 5, 8, 2}, false},
		{"2,10,5,8,6", pdfLimits{2, 10, 5, 8, 6}, false}, {"2,10,5,8,0", pdfLimits{2, 10, 5, 8, 0}, false},
		{"2,10,5", pdfLimits{}, true}, {"0,1,1,1", pdfLimits{}, true}, {"a,1,1,1", pdfLimits{}, true},
		{"1,2,3,4,5,6", pdfLimits{}, true}, {"1,-2,3,4", pdfLimits{}, true}, {"1,2,3,", pdfLimits{}, true},
		{"1,2,3,4,", pdfLimits{}, true}, {"1,2,3,4,-1", pdfLimits{}, true}, {"0,2,3,4,5", pdfLimits{}, true},
		{"1,2,3,4, 5", pdfLimits{}, true}, {"12, 120,40,16", pdfLimits{}, true},
		{"1,2,3,999999999999999999999999", pdfLimits{}, true}, {"1,2,3,1.5", pdfLimits{}, true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			got, err := parsePDFLimits(tc.input)
			if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
				t.Fatalf("parse(%q) = %+v, %v; want %+v, bad=%v", tc.input, got, err, tc.want, tc.bad)
			}
			if tc.bad && err.Error() != pdfText("pdf.limits_invalid") {
				t.Fatalf("parse(%q) error = %q", tc.input, err)
			}
		})
	}
}

// pdfAcquire and pdfWantRefusal name a caller as "account" or
// "account/app"; a bare account stands for its app "web".
func pdfCaller(who string) (string, string) {
	if account, app, ok := strings.Cut(who, "/"); ok {
		return account, app
	}
	return who, "web"
}

func pdfAcquire(t *testing.T, l *pdfLimiter, who string, now time.Time) func() {
	t.Helper()
	account, app := pdfCaller(who)
	release, refusal := l.acquire(account, app, now)
	if refusal != nil || release == nil {
		t.Fatalf("acquire(%s): release=%v refusal=%+v", who, release != nil, refusal)
	}
	return release
}

func pdfWantRefusal(t *testing.T, l *pdfLimiter, who string, now time.Time, want pdfRefusal) {
	t.Helper()
	account, app := pdfCaller(who)
	release, got := l.acquire(account, app, now)
	if release != nil || got == nil || *got != want {
		t.Fatalf("acquire(%s): release=%v refusal=%+v; want %+v", who, release != nil, got, want)
	}
}

func TestPDFLimiterAppInflight(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 16, 0})
	now := time.Now()
	other := pdfAcquire(t, l, "acct2", now)
	defer other()
	var releases []func()
	for i := 0; i < 4; i++ {
		releases = append(releases, pdfAcquire(t, l, "acct1/shop", now))
	}
	pdfWantRefusal(t, l, "acct1/shop", now, pdfRefusal{429, 2, pdfText("pdf.busy_app", 4), pdfReasonAppInflight})
	// A sibling app in the same account has its own four.
	for i := 0; i < 4; i++ {
		releases = append(releases, pdfAcquire(t, l, "acct1/invoices", now))
	}
	pdfWantRefusal(t, l, "acct1/invoices", now, pdfRefusal{429, 2, pdfText("pdf.busy_app", 4), pdfReasonAppInflight})
	pdfAcquire(t, l, "acct2", now)()
	releases[0]()
	pdfAcquire(t, l, "acct1/shop", now)()
	for _, release := range releases {
		release()
	}
	// The refusals spent neither a rate token nor a slot: nine admitted
	// so far, eleven more empty the burst of twenty.
	for i := 0; i < 11; i++ {
		pdfAcquire(t, l, "acct1/shop", now)()
	}
	pdfWantRefusal(t, l, "acct1/invoices", now, pdfRefusal{429, 1, pdfText("pdf.rate", 60), pdfReasonRate})
}

func TestPDFLimiterAccountCap(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 16, 6})
	now := time.Now()
	var releases []func()
	for i := 0; i < 4; i++ {
		releases = append(releases, pdfAcquire(t, l, "acct1/shop", now))
	}
	for i := 0; i < 2; i++ {
		releases = append(releases, pdfAcquire(t, l, "acct1/invoices", now))
	}
	// invoices is under its own four, but the account holds its six.
	pdfWantRefusal(t, l, "acct1/invoices", now, pdfRefusal{429, 2, pdfText("pdf.busy_account", 6), pdfReasonAccountInflight})
	pdfWantRefusal(t, l, "acct1/third", now, pdfRefusal{429, 2, pdfText("pdf.busy_account", 6), pdfReasonAccountInflight})
	// The app limit is checked first and names the app.
	pdfWantRefusal(t, l, "acct1/shop", now, pdfRefusal{429, 2, pdfText("pdf.busy_app", 4), pdfReasonAppInflight})
	pdfAcquire(t, l, "acct2", now)()
	releases[0]()
	pdfAcquire(t, l, "acct1/invoices", now)()
	for _, release := range releases[1:] {
		release()
	}
	if got := l.inflight(); got != 0 {
		t.Fatalf("inflight after releases = %d", got)
	}
}

func TestPDFLimiterFourNumberCompat(t *testing.T) {
	// A four-number value caps the account at its first number, as before.
	limits, err := parsePDFLimits("2,60,20,16")
	if err != nil {
		t.Fatal(err)
	}
	l := newPDFLimiter(limits)
	now := time.Now()
	a := pdfAcquire(t, l, "acct/a", now)
	b := pdfAcquire(t, l, "acct/b", now)
	pdfWantRefusal(t, l, "acct/c", now, pdfRefusal{429, 2, pdfText("pdf.busy_account", 2), pdfReasonAccountInflight})
	a()
	b()
}

func TestPDFLimiterAppsAreAccountScoped(t *testing.T) {
	// Two accounts with an app of the same name do not share its slots.
	l := newPDFLimiter(pdfLimits{1, 60, 20, 16, 0})
	now := time.Now()
	a := pdfAcquire(t, l, "acct1/web", now)
	b := pdfAcquire(t, l, "acct2/web", now)
	a()
	b()
	if len(l.accounts["acct1"].apps) != 0 {
		t.Fatalf("released app entries kept: %+v", l.accounts["acct1"].apps)
	}
}

func TestPDFLimiterRate(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 16, 4})
	now := time.Now()
	for i := 0; i < 20; i++ {
		pdfAcquire(t, l, "acct1", now)()
	}
	pdfWantRefusal(t, l, "acct1", now, pdfRefusal{429, 1, pdfText("pdf.rate", 60), pdfReasonRate})
	pdfAcquire(t, l, "acct2", now)()
	pdfAcquire(t, l, "acct1", now.Add(time.Second))()
	pdfWantRefusal(t, l, "acct1", now.Add(time.Second), pdfRefusal{429, 1, pdfText("pdf.rate", 60), pdfReasonRate})
}

func TestPDFLimiterRateRoundsUp(t *testing.T) {
	l := newPDFLimiter(pdfLimits{1, 10, 1, 2, 1})
	now := time.Now()
	pdfAcquire(t, l, "acct", now)()
	pdfWantRefusal(t, l, "acct", now.Add(100*time.Millisecond), pdfRefusal{429, 6, pdfText("pdf.rate", 10), pdfReasonRate})
	pdfWantRefusal(t, l, "acct", now.Add(5500*time.Millisecond), pdfRefusal{429, 1, pdfText("pdf.rate", 10), pdfReasonRate})
	pdfAcquire(t, l, "acct", now.Add(6*time.Second))()
}

func TestPDFLimiterTotal(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 3, 4})
	now := time.Now()
	var releases []func()
	for _, account := range []string{"a", "b", "c"} {
		releases = append(releases, pdfAcquire(t, l, account, now))
	}
	pdfWantRefusal(t, l, "d", now, pdfRefusal{503, 2, pdfText("pdf.busy_engine"), pdfReasonTotalInflight})
	releases[0]()
	for i := 0; i < 20; i++ {
		pdfAcquire(t, l, "d", now)()
	}
	for _, release := range releases {
		release()
	}
}

func TestPDFLimiterRefusalOrder(t *testing.T) {
	l := newPDFLimiter(pdfLimits{1, 60, 1, 1, 1})
	now := time.Now()
	release := pdfAcquire(t, l, "a", now)
	pdfWantRefusal(t, l, "a", now, pdfRefusal{503, 2, pdfText("pdf.busy_engine"), pdfReasonTotalInflight})
	release()
	l = newPDFLimiter(pdfLimits{1, 60, 1, 2, 1})
	release = pdfAcquire(t, l, "a", now)
	pdfWantRefusal(t, l, "a", now, pdfRefusal{429, 2, pdfText("pdf.busy_app", 1), pdfReasonAppInflight})
	pdfWantRefusal(t, l, "a/other", now, pdfRefusal{429, 2, pdfText("pdf.busy_account", 1), pdfReasonAccountInflight})
	release()
	pdfWantRefusal(t, l, "a", now, pdfRefusal{429, 1, pdfText("pdf.rate", 60), pdfReasonRate})
}

func TestPDFLimiterReleaseIdempotent(t *testing.T) {
	l := newPDFLimiter(pdfLimits{2, 60, 20, 2, 2})
	now := time.Now()
	first := pdfAcquire(t, l, "a", now)
	second := pdfAcquire(t, l, "a", now)
	first()
	first()
	third := pdfAcquire(t, l, "a", now)
	pdfWantRefusal(t, l, "b", now, pdfRefusal{503, 2, pdfText("pdf.busy_engine"), pdfReasonTotalInflight})
	second()
	third()
}

func TestPDFLimiterConcurrent(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 16, 4})
	now := time.Now()
	var wg sync.WaitGroup
	releases := make(chan func(), 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, refusal := l.acquire("a", "web", now)
			if refusal == nil {
				releases <- release
			}
		}()
	}
	wg.Wait()
	close(releases)
	if len(releases) != 4 {
		t.Fatalf("admitted %d, want 4", len(releases))
	}
	for release := range releases {
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); release() }()
		}
	}
	wg.Wait()
	for i := 0; i < 4; i++ {
		defer pdfAcquire(t, l, "a", now)()
	}
}

func TestPDFLimiterReclaimsIdleAccounts(t *testing.T) {
	l := newPDFLimiter(pdfLimits{4, 60, 20, 16, 4})
	now := time.Now()
	pdfAcquire(t, l, "idle", now)()
	active := pdfAcquire(t, l, "active", now)
	defer active()
	pdfAcquire(t, l, "new", now.Add(time.Minute))()
	if _, ok := l.accounts["idle"]; ok {
		t.Fatal("idle full bucket was retained")
	}
	if _, ok := l.accounts["active"]; !ok {
		t.Fatal("active account was removed")
	}
	// Cleanup must retain an idle bucket that has not replenished.
	l = newPDFLimiter(pdfLimits{4, 1, 20, 16, 4})
	for i := 0; i < 20; i++ {
		pdfAcquire(t, l, "slow", now)()
	}
	pdfAcquire(t, l, "new", now.Add(time.Minute))()
	pdfAcquire(t, l, "slow", now.Add(time.Minute))()
	pdfWantRefusal(t, l, "slow", now.Add(time.Minute), pdfRefusal{429, 60, pdfText("pdf.rate", 1), pdfReasonRate})
}

func TestPDFLimitsServerConfig(t *testing.T) {
	limits := pdfLimits{2, 10, 5, 8, 2}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(cfg *Config) { cfg.PDFLimits = limits }})
	now := time.Now()
	for i := 0; i < 2; i++ {
		defer pdfAcquire(t, fx.srv.pdfLimiter, "acct", now)()
	}
	pdfWantRefusal(t, fx.srv.pdfLimiter, "acct", now, pdfRefusal{429, 2, pdfText("pdf.busy_app", 2), pdfReasonAppInflight})
}

func TestPDFRateCopy(t *testing.T) {
	want := "this account has asked for more than 60 PDFs in a minute. try again in a moment"
	if got := pdfText("pdf.rate", 60); got != want {
		t.Fatalf("rate copy = %q, want %q", got, want)
	}
}

func TestPDFLimitsSettle(t *testing.T) {
	for _, tc := range []struct {
		in, want pdfLimits
		bad      bool
	}{
		{pdfLimits{}, pdfLimits{4, 60, 20, 16, 8}, false},
		{pdfLimits{2, 10, 5, 8, 0}, pdfLimits{2, 10, 5, 8, 0}, false},
		{pdfLimits{2, 10, 5, 8, -1}, pdfLimits{}, true},
		{pdfLimits{0, 10, 5, 8, 2}, pdfLimits{}, true},
	} {
		cfg := Config{PDFLimits: tc.in}
		err := cfg.settleMeteredLimits()
		if (err != nil) != tc.bad || (!tc.bad && cfg.PDFLimits != tc.want) {
			t.Fatalf("settle(%+v) = %+v, %v", tc.in, cfg.PDFLimits, err)
		}
		if tc.bad && err.Error() != pdfText("pdf.limits_invalid") {
			t.Fatalf("settle(%+v) error = %q", tc.in, err)
		}
	}
}
