package console

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/plans"
)

// The email an account's owners get when an operator raises a limit by
// hand: an app's daily email cap (carlos email cap) or the account's plan,
// packs or sponsorship (carlos accounts plan). It goes by default and the
// operator can leave it out. A customer buying a plan never gets it, and
// nor does a change that raises nothing.

//go:embed emails/limits_raised.html
var limitsRaisedHTML string

var limitsRaisedTemplate = template.Must(template.New("limits_raised").Parse(limitsRaisedHTML))

// limitNoticeTimeout bounds the whole notice, every owner included: the
// operator's command waits for it and the change together
// (limitChangeTimeout in the CLI).
const limitNoticeTimeout = 20 * time.Second

// noticeWanted is false when the request says to email nobody
// (?notify=false). It is in the query, not the body, so a console without
// the notice, which refuses a body field it does not know, still makes the
// change.
func noticeWanted(r *http.Request) bool { return r.URL.Query().Get("notify") != "false" }

// limitRise is one limit that went up, as the email's table shows it.
type limitRise struct{ Label, Before, Now string }

// limitNoticeResult is who was told, in the operator's reply. Nil when no
// email was called for.
type limitNoticeResult struct {
	Emailed []string `json:"emailed"`
	Failed  []string `json:"failed,omitempty"`
}

// noLimitFrom is where a figure stands for "no limit": sponsored accounts
// carry numbers past any real allowance.
const noLimitFrom = 1 << 60

// limitRises is each limit that went up from was to now, in the order the
// billing page lists them. Zero is no limit, except for a limit whose zero
// means none of it; those never fall to zero on a raise.
func limitRises(was, now plans.Limits) []limitRise {
	var out []limitRise
	add := func(key string, was, now int64, show func(int64) string) {
		unlimited := func(n int64) bool { return n == 0 || n >= noLimitFrom }
		if unlimited(was) || (!unlimited(now) && now <= was) {
			return
		}
		to := limitNoticeCopy["value.unlimited"]
		if !unlimited(now) {
			to = show(now)
		}
		out = append(out, limitRise{limitNoticeCopy[key], show(was), to})
	}
	add("row.apps", int64(was.RunningThings), int64(now.RunningThings), billingCount)
	add("row.workers", int64(was.SidecarsPerApp), int64(now.SidecarsPerApp), billingCount)
	add("row.disk", was.DiskBytes, now.DiskBytes, billingBytes)
	add("row.storage", was.StorageBytes, now.StorageBytes, billingBytes)
	add("row.email", int64(was.EmailPerDay), int64(now.EmailPerDay), billingCount)
	add("row.email_hour", int64(was.EmailPerHour), int64(now.EmailPerHour), billingCount)
	add("row.pdf", int64(was.PDFRendersMonth), int64(now.PDFRendersMonth), billingCount)
	add("row.media", int64(was.MediaMinutesMonth), int64(now.MediaMinutesMonth), billingCount)
	add("row.bandwidth", was.BandwidthBytesMonth, now.BandwidthBytesMonth, billingBytes)
	add("row.awake", int64(was.AwakeHoursMonth), int64(now.AwakeHoursMonth), billingCount)
	return out
}

// limitNotice is one notice before it is written for a recipient.
type limitNotice struct {
	Heading, Intro, Button, ButtonURL string
	Rows                              []limitRise
}

// noticeEmailCap tells acct's owners that an app, or with host one of its
// instances, may send more a day. Nil when the cap did not go up, or when
// it is not the one the app's mail runs under.
//
// The rule, held here and nowhere else: an email goes only for the cap that
// decides what may be sent (internal/mailer/policy.go, step 2b). An app in
// per-instance mode sends under its instances' caps and never its own; any
// other app sends under its own and never an instance's.
func (s *Server) noticeEmailCap(ctx context.Context, acct *Account, app, host string, was, now int) *limitNoticeResult {
	rises := limitRises(plans.Limits{EmailPerDay: was}, plans.Limits{EmailPerDay: now})
	if len(rises) == 0 {
		return nil
	}
	// The cap is in place, so the request's own deadline must not end this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limitNoticeTimeout)
	defer cancel()
	appSender, _, err := mail.GetSender(ctx, s.cfg.Releases, acct.Sqid, app, mail.SenderAppID)
	if err != nil || appSender == nil {
		log.Printf("console: limit notice %s/%s: which sender is in use: %v", acct.Sqid, app, err)
		return &limitNoticeResult{Emailed: []string{}, Failed: []string{"account " + acct.Sqid}}
	}
	if appSender.PerInstance != (host != "") {
		return nil
	}
	sender := app
	if host != "" {
		sender = host
	}
	return s.sendLimitNotice(ctx, acct, limitNotice{
		Heading:   fmt.Sprintf(limitNoticeCopy["cap.heading"], sender, billingCount(int64(now))),
		Intro:     limitNoticeCopy["cap.intro"],
		Button:    fmt.Sprintf(limitNoticeCopy["cap.button"], app),
		ButtonURL: s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(app),
		Rows:      rises,
	})
}

// noticePlanRaise tells acct's owners which limits went up. Nil when none
// did, or when either side has no plan.
func (s *Server) noticePlanRaise(ctx context.Context, acct *Account, was, now *plans.Limits) *limitNoticeResult {
	if was == nil || now == nil {
		return nil
	}
	rises := limitRises(*was, *now)
	if len(rises) == 0 {
		return nil
	}
	return s.sendLimitNotice(ctx, acct, limitNotice{
		Heading:   fmt.Sprintf(limitNoticeCopy["plan.heading"], acct.Name),
		Intro:     limitNoticeCopy["plan.intro"],
		Button:    fmt.Sprintf(limitNoticeCopy["plan.button"], acct.Name),
		ButtonURL: s.cfg.Origin + "/a/" + url.PathEscape(acct.Sqid) + "/",
		Rows:      rises,
	})
}

// sendLimitNotice emails the people planNoticeRecipients names. The limit
// is already in place, so nothing here fails the operator's change: a
// notice that did not go out is reported in the result and logged. It
// outlives the request (WithoutCancel), so a dropped connection does not
// lose the email for a raise that happened.
func (s *Server) sendLimitNotice(ctx context.Context, acct *Account, n limitNotice) *limitNoticeResult {
	out := &limitNoticeResult{Emailed: []string{}}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limitNoticeTimeout)
	defer cancel()
	owners, platform, err := s.planNoticeRecipients(ctx, acct)
	if err != nil {
		log.Printf("console: limit notice %s: recipients: %v", acct.Sqid, err)
		out.Failed = []string{"account " + acct.Sqid}
		return out
	}
	foot := fmt.Sprintf(limitNoticeCopy["foot.owner"], acct.Name)
	if platform != nil {
		// The platform's owners cannot open the customer's account.
		foot = fmt.Sprintf(limitNoticeCopy["foot.platform"], platform.Name, acct.Name)
		n.Button, n.ButtonURL = "", ""
	}
	text, html, err := s.renderLimitNotice(n, foot)
	if err != nil {
		log.Printf("console: limit notice %s: %v", acct.Sqid, err)
		out.Failed = owners
		return out
	}
	for i, to := range owners {
		// An even share of what is left, so one stuck owner leaves time
		// for the rest.
		deadline, _ := ctx.Deadline()
		share := time.Until(deadline) / time.Duration(len(owners)-i)
		dctx, cancel := context.WithTimeout(ctx, share)
		_, err := s.deliverHTML(dctx, to, n.Heading, text, html, share*3/5)
		cancel()
		if err != nil {
			log.Printf("console: limit notice %s: to %s: %v", acct.Sqid, to, err)
			out.Failed = append(out.Failed, to)
			continue
		}
		out.Emailed = append(out.Emailed, to)
	}
	return out
}

// renderLimitNotice is the notice as plain text and as HTML.
func (s *Server) renderLimitNotice(n limitNotice, foot string) (text, html string, err error) {
	host := OriginHost(s.cfg.Origin)
	lines := []string{n.Heading, "", n.Intro, ""}
	for _, r := range n.Rows {
		lines = append(lines, fmt.Sprintf("%s: %s -> %s", r.Label, r.Before, r.Now))
	}
	if n.ButtonURL != "" {
		lines = append(lines, "", n.Button+":", n.ButtonURL)
	}
	lines = append(lines, "", foot, host)
	var b bytes.Buffer
	err = limitsRaisedTemplate.Execute(&b, map[string]any{
		"Heading": n.Heading, "Intro": n.Intro, "Rows": n.Rows, "Button": n.Button, "ButtonURL": n.ButtonURL,
		"Before": limitNoticeCopy["table.before"], "Now": limitNoticeCopy["table.now"], "Foot": foot, "Host": host,
	})
	return strings.Join(lines, "\n") + "\n", b.String(), err
}
