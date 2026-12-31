package console

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The billing page's usage (2026-10-29): what the plan-limits pass last
// stored in plan_cap_state, beside the packs, the plan cards and, where no
// pack row carries it, in the summary. Read from the console database
// only; a page view measures nothing.

const gib = int64(1) << 30

// putCapRows stores the plan-limits pass's rows for the fixture's account.
func putCapRows(t *testing.T, pf *billingPageFixture, rows ...capState) {
	t.Helper()
	for _, st := range rows {
		st.AccountID = pf.acct.ID
		if st.Level == "" {
			st.Level = levelOK
		}
		if err := pf.st.PutCapState(st); err != nil {
			t.Fatal(err)
		}
	}
}

// usageRow is a row for c measured at `at`, in at's period.
func usageRow(c capID, used int64, at time.Time) capState {
	return capState{Cap: c, Period: capPeriod(c, at), Used: used, UpdatedAt: at}
}

// changeRow is the paid view's pack row for name.
func changeRow(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<tr data-pack="` + name + `">(.*?)</tr>`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no pack row %q:\n%s", name, body)
	}
	return m[1]
}

// markupTags matches every tag, attributes and all, to read a row's text.
var markupTags = regexp.MustCompile(`<[^>]*>`)

// useSpan is the usage element a row or card carries, "" for none.
var useSpan = regexp.MustCompile(`<(?:span|dd) class="[^"]*\buse\b[^"]*">[^<]*</(?:span|dd)>`)

func useOf(t *testing.T, markup string) string {
	t.Helper()
	return useSpan.FindString(markup)
}

func usageAsOf(at time.Time) string {
	return fmt.Sprintf(billingCopy["usage.as_of"], at.UTC().Format("2006-01-02 15:04 UTC"))
}

// TestBillingPageUsageFromCapRows: a paid Personal account with packs sees,
// on each pack row, its use of the limit that pack raises, from the pass's
// rows: low plain, 80% and up warned, past the limit over; disk the limit
// alone; and one "as of" line, the oldest measurement shown.
func TestBillingPageUsageFromCapRows(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "personal", map[string]int{"apps": 2, "email": 1}, nil)
	now := time.Now().UTC()
	older := now.Add(-50 * time.Minute)
	bandwidth := usageRow(capBandwidth, 60*gib, older) // 60 GB of 50 GB: over
	bandwidth.Period = capPeriod(capBandwidth, now)    // measured this month, an earlier pass
	putCapRows(t, pf,
		usageRow(capRunningThings, 12, now), // 12 of 35: low
		usageRow(capEmail, 1700, now),       // 1,700 of 2,000: 85%, near
		bandwidth,
		usageRow(capStorage, 3*gib, now), // 3 GB of 25 GB: low
		usageRow(capAwakeHours, 10, now), // no pack raises it
	)
	_, body := pf.page(t, "")

	for _, c := range []struct {
		pack, text, class string
	}{
		{"apps", fmt.Sprintf(billingCopy["usage.of"], "12", "35"), "use"},
		{"email", fmt.Sprintf(billingCopy["usage.of_today"], "1,700", "2,000"), "use use-warn"},
		{"bandwidth", fmt.Sprintf(billingCopy["usage.of_month"], "60 GB", "50 GB"), "use use-over"},
		{"storage", fmt.Sprintf(billingCopy["usage.of"], "3 GB", "25 GB"), "use"},
	} {
		got := useOf(t, changeRow(t, body, c.pack))
		want := `<span class="small ` + c.class + `">` + esc(c.text) + `</span>`
		if got != want {
			t.Errorf("pack %s: usage %q, want %q", c.pack, got, want)
		}
	}
	// Disk per app is not measured centrally: its limit alone.
	disk := changeRow(t, body, "disk")
	if got, want := useOf(t, disk), `<span class="small use">`+esc(fmt.Sprintf(billingCopy["usage.disk"], "10 GB"))+`</span>`; got != want {
		t.Errorf("disk: usage %q, want %q", got, want)
	}
	if strings.Contains(disk, esc(" used")) {
		t.Errorf("disk shows a use it has no measure of:\n%s", disk)
	}
	// One "as of" line, at the oldest row shown.
	if n := strings.Count(body, esc(usageAsOf(older))); n != 1 {
		t.Errorf("want one %q, got %d", usageAsOf(older), n)
	}
	if strings.Contains(body, esc(usageAsOf(now))) {
		t.Error("the as-of line names the newest row, not the oldest")
	}
	// Pack rows carry it, so the summary does not repeat it.
	if strings.Contains(body, `class="billing-usage"`) {
		t.Error("the summary repeats the usage the pack rows show")
	}
}

// TestBillingPageUsageStalePeriodUnknown: a row from an earlier UTC day
// (email) or month (bandwidth) is not this period's use: it shows as not
// known, never as its old figure or as zero. A cap with no row is not
// known either.
func TestBillingPageUsageStalePeriodUnknown(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "personal", map[string]int{}, nil)
	now := time.Now().UTC()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	yesterday := now.AddDate(0, 0, -1)
	putCapRows(t, pf,
		usageRow(capRunningThings, 4, now),
		usageRow(capEmail, 999, yesterday),
		usageRow(capBandwidth, 70*gib, lastMonth),
	)
	_, body := pf.page(t, "")
	unknown := `<span class="small use">` + esc(billingCopy["usage.unknown"]) + `</span>`
	for _, pack := range []string{"email", "bandwidth", "storage"} {
		row := changeRow(t, body, pack)
		if got := useOf(t, row); got != unknown {
			t.Errorf("%s: usage %q, want %q", pack, got, unknown)
		}
		// The row's visible text, not its markup: a form's CSRF token or an
		// attribute value contains "999" now and then, which failed this
		// test by chance on CI (main at a23423b7).
		text := markupTags.ReplaceAllString(row, " ")
		if strings.Contains(text, "999") || strings.Contains(text, "70 GB") || strings.Contains(text, esc(fmt.Sprintf(billingCopy["usage.of_today"], "0", "1,000"))) {
			t.Errorf("%s: a stale row shows as a figure:\n%s", pack, row)
		}
	}
	if got, want := useOf(t, changeRow(t, body, "apps")), `<span class="small use">`+esc(fmt.Sprintf(billingCopy["usage.of"], "4", "25"))+`</span>`; got != want {
		t.Errorf("apps: usage %q, want %q", got, want)
	}
	// The as-of line names only what is shown: the fresh row.
	if !strings.Contains(body, esc(usageAsOf(now))) || strings.Contains(body, esc(usageAsOf(lastMonth))) || strings.Contains(body, esc(usageAsOf(yesterday))) {
		t.Errorf("as-of line wrong:\n%s", body)
	}

	// Every row stale: nothing is known, so the page shows no usage at all.
	pf2 := newBillingPageFixture(t)
	pf2.payFor(t, "personal", map[string]int{}, nil)
	putCapRows(t, pf2, usageRow(capEmail, 5, yesterday))
	_, body = pf2.page(t, "")
	if useOf(t, body) != "" || strings.Contains(body, esc(fmt.Sprintf(billingCopy["usage.as_of"], ""))) {
		t.Errorf("only stale rows: want no usage:\n%s", body)
	}
}

// TestBillingPageUsageNoRowsNoUsage: before the pass has measured anything
// the page is as it was: no usage, no as-of line.
func TestBillingPageUsageNoRowsNoUsage(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "personal", map[string]int{"apps": 1}, nil)
	_, body := pf.page(t, "")
	if useOf(t, body) != "" || strings.Contains(body, `class="small usage-asof"`) {
		t.Errorf("no rows: want no usage:\n%s", body)
	}
}

// TestBillingPageUsageBuyView: a free account choosing a plan sees its use
// against the free plan's limits on the pack rows, and beside each plan
// card's apps and instances, at that plan's limit: near Personal's 25 at
// 22, and plain against a larger plan's.
func TestBillingPageUsageBuyView(t *testing.T) {
	pf := newBillingPageFixture(t)
	now := time.Now().UTC()
	putCapRows(t, pf, usageRow(capRunningThings, 22, now), usageRow(capEmail, 10, now))
	_, body := pf.page(t, "")
	form := htmlForm(body, `<form class="buy"`)
	if form == "" {
		t.Fatalf("no purchase form:\n%s", body)
	}
	// Pack rows: against the account's limits today (free: 3, 50 a day).
	if got, want := useOf(t, changeRow(t, form, "apps")), `<span class="small use use-over">`+esc(fmt.Sprintf(billingCopy["usage.of"], "22", "3"))+`</span>`; got != want {
		t.Errorf("apps: usage %q, want %q", got, want)
	}
	if got, want := useOf(t, changeRow(t, form, "email")), `<span class="small use">`+esc(fmt.Sprintf(billingCopy["usage.of_today"], "10", "50"))+`</span>`; got != want {
		t.Errorf("email: usage %q, want %q", got, want)
	}
	// Plan cards: beside the plan's own apps and instances.
	cards := regexp.MustCompile(`(?s)<div class="plan-card">(.*?)</ul>`).FindAllStringSubmatch(form, -1)
	if len(cards) == 0 {
		t.Fatalf("no plan cards:\n%s", form)
	}
	youUse := esc(fmt.Sprintf(billingCopy["usage.you_use"], "22"))
	seen := map[string]string{}
	for _, c := range cards {
		name := regexp.MustCompile(`data-plan="([^"]+)"`).FindStringSubmatch(c[1])[1]
		seen[name] = useOf(t, c[1])
	}
	if got, want := seen["personal"], `<span class="small use use-warn">`+youUse+`</span>`; got != want {
		t.Errorf("personal card: usage %q, want %q", got, want)
	}
	for name, got := range seen {
		if name == "personal" {
			continue
		}
		if got != `<span class="small use">`+youUse+`</span>` {
			t.Errorf("%s card: usage %q, want plain %q", name, got, youUse)
		}
	}
	if n := strings.Count(body, `class="small usage-asof"`); n != 1 {
		t.Errorf("want one as-of line, got %d", n)
	}
	// The usage spans never read as prices to the currency rules.
	assertBuyFormPriced(t, pf, body)
}

// TestBillingPageUsageMember: a member sees the account's usage, in the
// summary since no pack row is theirs, with no form to change anything.
func TestBillingPageUsageMember(t *testing.T) {
	pf := newBillingPageFixture(t)
	pf.payFor(t, "personal", map[string]int{"apps": 2}, nil)
	now := time.Now().UTC()
	putCapRows(t, pf, usageRow(capRunningThings, 34, now), usageRow(capStorage, 30*gib, now))
	if err := pf.st.AddMember(pf.acct.ID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member, _ := signInAs(t, pf.consoleFixture, "member@example.com", "code-billing-usage-member")
	_, _, body := get(t, member, pf.ts.URL+pf.billingPath(""))
	i := strings.Index(body, `class="billing-usage"`)
	if i < 0 {
		t.Fatalf("a member sees no usage:\n%s", body)
	}
	strip := body[i:]
	strip = strip[:strings.Index(strip, "</dl>")]
	for _, want := range []string{
		esc(billingCopy["usage.label.running"]),
		`<dd class="use use-warn">` + esc(fmt.Sprintf(billingCopy["usage.of"], "34", "35")) + `</dd>`,
		esc(billingCopy["usage.label.storage"]),
		`<dd class="use use-over">` + esc(fmt.Sprintf(billingCopy["usage.of"], "30 GB", "25 GB")) + `</dd>`,
		esc(billingCopy["usage.label.email"]),
		`<dd class="use">` + esc(billingCopy["usage.unknown"]) + `</dd>`,
	} {
		if !strings.Contains(strip, want) {
			t.Errorf("member's usage is missing %q:\n%s", want, strip)
		}
	}
	if !strings.Contains(body, esc(usageAsOf(now))) {
		t.Errorf("member's page has no as-of line:\n%s", body)
	}
	for _, refused := range []string{`/billing/change"`, `/billing/checkout"`, `/billing/renewal"`, `name="pack"`, `name="quantity"`, `type="number"`} {
		if strings.Contains(body, refused) {
			t.Errorf("a member's billing page carries %q", refused)
		}
	}
}

// billingReadCounter counts every deployment-store request once armed.
type billingReadCounter struct {
	release.Store
	armed atomic.Bool
	mu    sync.Mutex
	calls []string
}

func (c *billingReadCounter) note(op, key string) {
	if c.armed.Load() {
		c.mu.Lock()
		c.calls = append(c.calls, op+" "+key)
		c.mu.Unlock()
	}
}

func (c *billingReadCounter) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.note("get", key)
	return c.Store.Get(ctx, key)
}

func (c *billingReadCounter) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.note("put", key)
	return c.Store.Put(ctx, key, body, ifMatch)
}

func (c *billingReadCounter) List(ctx context.Context, prefix string) ([]string, error) {
	c.note("list", prefix)
	return c.Store.List(ctx, prefix)
}

func (c *billingReadCounter) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	c.note("listdirs", prefix)
	return c.Store.ListDirs(ctx, prefix)
}

func (c *billingReadCounter) Delete(ctx context.Context, key string) error {
	c.note("delete", key)
	return c.Store.Delete(ctx, key)
}

// TestBillingPageUsageMakesNoRequests: a page view showing usage makes no
// provider request and no deployment-store request: the figures are the
// pass's rows, never a fresh measure.
func TestBillingPageUsageMakesNoRequests(t *testing.T) {
	counter := &billingReadCounter{}
	pf := newBillingPageFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		counter.Store = s
		return counter
	}})
	pf.payFor(t, "personal", map[string]int{"apps": 2, "storage": 1}, nil)
	now := time.Now().UTC()
	putCapRows(t, pf, usageRow(capRunningThings, 30, now), usageRow(capStorage, 80*gib, now),
		usageRow(capEmail, 3, now), usageRow(capBandwidth, gib, now))
	pf.fake.Lock()
	pf.fake.CallsBy = map[string]int{}
	pf.fake.Unlock()
	counter.armed.Store(true)
	_, body := pf.page(t, "")
	counter.armed.Store(false)
	if useOf(t, body) == "" {
		t.Fatalf("the page shows no usage:\n%s", body)
	}
	pf.fake.Lock()
	for k, n := range pf.fake.CallsBy {
		if n != 0 {
			t.Errorf("the billing page made %d %s provider requests, want none", n, k)
		}
	}
	pf.fake.Unlock()
	counter.mu.Lock()
	defer counter.mu.Unlock()
	if len(counter.calls) != 0 {
		t.Errorf("the billing page made %d deployment-store requests, want none: %v", len(counter.calls), counter.calls)
	}
}

func TestBillingPageUsagePDF(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "buy"
		if paid {
			name = "paid"
		}
		t.Run(name, func(t *testing.T) {
			pf := newBillingPageFixture(t)
			pf.srv.cfg.PlanCatalog = pdfPlanCatalog(t, 100)
			if paid {
				pf.payFor(t, "personal", map[string]int{"email": 1}, nil)
			}
			now := time.Now().UTC()
			putCapRows(t, pf, usageRow(capPDF, 85, now), usageRow(capEmail, 10, now))
			_, body := pf.page(t, "")
			for _, want := range []string{"PDFs", "85 of 100 PDFs this month", "100 PDFs a month"} {
				if !strings.Contains(body, want) {
					t.Errorf("page missing %q", want)
				}
			}
			if !strings.Contains(body, `<dd class="use use-warn">85 of 100 PDFs this month</dd>`) {
				t.Error("PDF usage not warned at 85 percent")
			}
			putCapRows(t, pf, usageRow(capPDF, 85, now.AddDate(0, 0, -now.Day())))
			_, body = pf.page(t, "")
			if strings.Contains(body, "85 of 100 PDFs this month") {
				t.Error("stale PDF count displayed")
			}
		})
	}
}

// TestBillingPageUsageMedia: media minutes beside their limit, digits
// grouped as the deck asks (pre-flight F10), warned from 80%. With no
// media pack row (a member's view, or a plan without the pack) the summary
// lists them; an owner's media pack row carries them instead, once.
func TestBillingPageUsageMedia(t *testing.T) {
	for _, paid := range []bool{false, true} {
		name := "buy"
		if paid {
			name = "paid"
		}
		t.Run(name, func(t *testing.T) {
			pf := newBillingPageFixture(t)
			pf.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 600)
			if paid {
				pf.payFor(t, "personal", map[string]int{"email": 1}, nil)
			}
			now := time.Now().UTC()
			putCapRows(t, pf, usageRow(capMedia, 540, now), usageRow(capEmail, 10, now))
			_, body := pf.page(t, "")
			for _, want := range []string{"<dt>Media minutes</dt>", "600 media minutes a month",
				`<dd class="use use-warn">540 of 600 media minutes this month</dd>`} {
				if !strings.Contains(body, want) {
					t.Errorf("page missing %q", want)
				}
			}
			putCapRows(t, pf, usageRow(capMedia, 540, now.AddDate(0, 0, -now.Day())))
			_, body = pf.page(t, "")
			if strings.Contains(body, "540 of 600 media minutes this month") {
				t.Error("stale media count displayed")
			}
		})
	}
	for _, tc := range []struct {
		plan  string
		packs map[string]int
		used  int64
		use   string
	}{
		{"personal", map[string]int{"media": 1}, 540, `<span class="small use">540 of 1,600 media minutes this month</span>`},
		{"business", nil, 9600, `<span class="small use use-warn">9,600 of 12,000 media minutes this month</span>`},
	} {
		t.Run("pack/"+tc.plan, func(t *testing.T) {
			pf := newBillingPageFixture(t)
			cat := mediaPlanCatalog(t)
			cfg, _ := testBillingConfigFrom(t, cat, mediaBookFixture)
			cfg.Provider = pf.srv.cfg.Billing.Provider
			pf.srv.cfg.PlanCatalog, pf.srv.cfg.Billing, pf.srv.billing = cat, cfg, newBillingRuntime(cfg)
			pf.srv.billing.ready.Store(true)
			pf.payFor(t, tc.plan, tc.packs, func(b *billingAccount) { b.Book = cfg.Book.Version })
			putCapRows(t, pf, usageRow(capMedia, tc.used, time.Now().UTC()))
			_, body := pf.page(t, "")
			row := changeRow(t, body, "media")
			for _, want := range []string{"Adds 1,000 media minutes a month", tc.use} {
				if !strings.Contains(row, want) {
					t.Errorf("media pack row missing %q:\n%s", want, row)
				}
			}
			if strings.Contains(body, "<dt>Media minutes</dt>") {
				t.Error("the summary repeats what the media pack row shows")
			}
		})
	}
}
