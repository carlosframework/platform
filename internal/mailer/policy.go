package mailer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/mail"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
)

// senderTTL is how long a sender record is kept: a pause or a switch-off
// the console writes is honoured within it.
const senderTTL = 2 * time.Second

// How long a domain record answer is kept.
const (
	domainTTL       = 30 * time.Second
	domainAbsentTTL = 5 * time.Second
)

// decision is admit's answer: a refusal (status and code, with
// Retry-After when it has one), or an admitted message with what the send
// needs. An admitted message holds a counter slot, which the caller
// releases if SES does not take it.
type decision struct {
	status     int
	code       string
	retryAfter string

	sender     *mailwire.SenderView
	senderID   string   // the chosen sender's id: "app", or the route's instance id
	tenant     string   // the SES tenant to name, from the APP sender ("" for none)
	from       string   // the bare From address
	to         []string // the parsed envelope recipients
	configSet  string
	counterKey string
	day        string
}

func refuse(status int, code string) decision { return decision{status: status, code: code} }

func (d decision) admitted() bool { return d.status == 0 }

type cached[T any] struct {
	v  *T
	at time.Time
}

type viewCache[T any] struct {
	mu sync.Mutex
	m  map[string]cached[T]
}

func (c *viewCache[T]) get(k string, now time.Time, ttl, absentTTL time.Duration) (*T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	if !ok {
		return nil, false
	}
	limit := ttl
	if e.v == nil {
		limit = absentTTL
	}
	if now.Sub(e.at) >= limit {
		return nil, false
	}
	return e.v, true
}

func (c *viewCache[T]) put(k string, v *T, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[k] = cached[T]{v: v, at: now}
}

// readJSON reads key through the mailer's store and decodes it into a new
// T. An absent object (a denied read included) is nil and no error.
func readJSON[T any](ctx context.Context, m *Mailer, key string) (*T, error) {
	body, _, err := m.storeNow().Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v := new(T)
	if err := json.Unmarshal(body, v); err != nil {
		return nil, fmt.Errorf("mailer: %s: %w", key, err)
	}
	return v, nil
}

// admit applies the sender's policy to a stamped request before any SES
// call, in the plan's order (Task 5, policy.go):
//
//  1. the route is on this box, else 403 ROUTE_NOT_ON_BOX;
//  2. the app sender exists and is switched to submission, else 403
//     SUBMISSION_OFF;
//  3. it is not paused, else 429 PAUSED;
//  4. raw has exactly one From: whose address is req.From, else 400;
//  5. that address's domain is one the sender was granted, whose domain
//     record lists the app and is verified in the mail region, else 403
//     FROM_NOT_ALLOWED;
//  6. a token of the sender's rate is taken, else 429 RATE;
//  7. a slot of the sender's daily cap is reserved, else 429 CAP_REACHED,
//     and the token is given back.
//
// Steps 6 and 7 are in the reverse of the plan's order (review round 1,
// Task 5 P3): the rate is checked before the cap's fsynced write.
//
// A store error at any step is 503 MAILER_UNAVAILABLE, never an admit.
func (m *Mailer) admit(ctx context.Context, req mailsubmit.SendRequest) decision {
	now := m.now()
	unavailable := refuse(http.StatusServiceUnavailable, mailsubmit.CodeMailerUnavailable)

	// 1. Box-local routes only (decision 4, test 8.4).
	here, err := m.routeHere(ctx, req.Account, req.App, req.Host)
	if err != nil {
		m.logf("mailer: route %s/%s/%s: %v", req.Account, req.App, req.Host, err)
		return unavailable
	}
	if !here {
		return refuse(http.StatusForbidden, mailsubmit.CodeRouteNotOnBox)
	}

	// 2. The app sender, and its switch.
	sender, err := m.sender(ctx, req.Account, req.App, now)
	if err != nil {
		m.logf("mailer: sender %s/%s: %v", req.Account, req.App, err)
		return unavailable
	}
	if sender == nil || sender.Submission == nil || !sender.Submission.On {
		return refuse(http.StatusForbidden, mailsubmit.CodeSubmissionOff)
	}

	// 2b. Per-instance mode (instance senders design, decision 2 and §6):
	// the sender is the stamped route's own, never the app sender, and an
	// instance with no live sender of its own is refused. The app sender
	// stays in hand for the From rule's domain grant and the tenant.
	appSender := sender
	senderID := mailwire.SenderAppID
	if appSender.PerInstance {
		id := provision.InstanceID(req.Host)
		inst, err := m.senderByID(ctx, req.Account, req.App, id, now)
		if err != nil {
			m.logf("mailer: sender %s/%s/%s: %v", req.Account, req.App, id, err)
			return unavailable
		}
		if inst == nil || inst.ID != id || inst.Scope != mailwire.ScopeInstance || inst.Host != req.Host || inst.Removing != nil {
			return refuse(http.StatusForbidden, mailsubmit.CodeNoSender)
		}
		sender, senderID = inst, id
	}

	// 3. Pause, on the record (decision 8). An instance sender's own pause,
	// else the app sender's hold over every instance (decision 16 (a)); the
	// app sender's per-instance pause is never read for an instance.
	p := sender.EffectivePause()
	if p == nil && senderID != mailwire.SenderAppID {
		p = appSender.InstancesPause
	}
	if p != nil {
		d := refuse(http.StatusTooManyRequests, mailsubmit.CodePaused)
		d.retryAfter = "3600"
		if p.LiftsAtDayRoll() {
			d.retryAfter = secondsToMidnight(now)
		}
		return d
	}

	// 4. from is the one From: header (§4).
	from, ok := oneFrom(req.Raw, req.From)
	if !ok {
		return refuse(http.StatusBadRequest, mailsubmit.CodeBadRequest)
	}

	// 5. The From domain, by the one rule (mailwire.CheckFromDomain): granted,
	// its record lists the app, verified with an identity and a
	// configuration set in the mail region. Every send names a
	// configuration set (§9.0: an absent parameter lets a header choose one,
	// and the set carries the events that count and attribute the send); a
	// verified identity has none only on a deployment with no SNS topic,
	// where a send through the account's set fails outright, so it is
	// refused (review round 1, Task 5 P1-1).
	at := strings.LastIndexByte(from, '@')
	domain := strings.ToLower(from[at+1:])
	// The domain grant is always the app sender's: an instance sender's
	// address grants live on its app's domains (decision 4 (b)).
	var granted []string
	if appSender.Grant != nil {
		granted = appSender.Grant.Domains
	}
	var dv *mailwire.DomainView
	if slices.Contains(granted, domain) {
		if dv, err = m.domain(ctx, req.Account, domain, now); err != nil {
			m.logf("mailer: domain %s/%s: %v", req.Account, domain, err)
			return unavailable
		}
	}
	verdict := mailwire.CheckFromDomain(granted, domain, req.App, m.mailRegion, dv)
	if senderID != mailwire.SenderAppID {
		verdict = mailwire.CheckInstanceFrom(sender, appSender, from, req.App, m.mailRegion, dv)
	}
	switch verdict {
	case mailwire.FromSendable:
	case mailwire.FromNoConfigSet:
		m.logf("mailer: %s/%s: domain %s has no configuration set in %s (no event destination on this deployment); submission refused", req.Account, req.App, domain, m.mailRegion)
		return refuse(http.StatusForbidden, mailsubmit.CodeFromNotAllowed)
	default:
		return refuse(http.StatusForbidden, mailsubmit.CodeFromNotAllowed)
	}
	region := dv.Regions[m.mailRegion]

	// The sender is the one chosen above, read from its own key: the key and
	// the tag name it by that id, never by the body's.
	key := req.Account + "/" + req.App + "/" + senderID
	day := Day(now)

	// 6. The per-sender rate (G9), before the cap's fsynced write, so a
	// sender over its rate costs the box no disk write (review round 1,
	// Task 5 P3).
	if ok, wait := m.buckets.Take(key, now); !ok {
		d := refuse(http.StatusTooManyRequests, mailsubmit.CodeRate)
		d.retryAfter = strconv.Itoa(max(1, int(math.Ceil(wait.Seconds()))))
		return d
	}

	// 7. The per-box daily cap (decision 9, §4.1 (a)): messages, not
	// recipients, as the console counts Send events. A refusal gives the
	// rate token back: a capped sender is not also rate-limited.
	limit := 0
	if sender.Grant != nil {
		limit = sender.Grant.DailyCap
	}
	if limit <= 0 {
		limit = mailwire.DefaultDailyCap
	}
	reserved, err := m.counter.Reserve(key, day, limit)
	if err != nil {
		m.buckets.Refund(key)
		m.logf("mailer: cap counter for %s: %v", key, err)
		return unavailable
	}
	if !reserved {
		m.buckets.Refund(key)
		d := refuse(http.StatusTooManyRequests, mailsubmit.CodeCapReached)
		d.retryAfter = secondsToMidnight(now)
		return d
	}
	tenant := ""
	if appSender.TenantARN != "" {
		tenant = mailwire.TenantName(req.Account)
	}
	return decision{sender: sender, senderID: senderID, tenant: tenant, from: from, configSet: region.ConfigSet, counterKey: key, day: day}
}

// sender is the app sender record, cached senderTTL.
func (m *Mailer) sender(ctx context.Context, acct, app string, now time.Time) (*mailwire.SenderView, error) {
	return m.senderByID(ctx, acct, app, mailwire.SenderAppID, now)
}

// senderByID is one sender record by id, cached senderTTL.
func (m *Mailer) senderByID(ctx context.Context, acct, app, id string, now time.Time) (*mailwire.SenderView, error) {
	key := mailwire.SenderKey(acct, app, id)
	if v, ok := m.senders.get(key, now, senderTTL, senderTTL); ok {
		return v, nil
	}
	v, err := readJSON[mailwire.SenderView](ctx, m, key)
	if err != nil {
		return nil, err
	}
	m.senders.put(key, v, now)
	return v, nil
}

// domain is one domain record, read by key (never listed), cached.
func (m *Mailer) domain(ctx context.Context, acct, domain string, now time.Time) (*mailwire.DomainView, error) {
	key := mailwire.DomainKey(acct, domain)
	if v, ok := m.domains.get(key, now, domainTTL, domainAbsentTTL); ok {
		return v, nil
	}
	v, err := readJSON[mailwire.DomainView](ctx, m, key)
	if err != nil {
		return nil, err
	}
	if v != nil && v.Domain != domain {
		// A body that disagrees with its key is no record of this domain.
		v = nil
	}
	m.domains.put(key, v, now)
	return v, nil
}

// oneFrom is the address of raw's From: header when there is exactly one
// From: field naming exactly one address, and it equals envelopeFrom's
// address case-insensitively. The header block must parse.
func oneFrom(raw []byte, envelopeFrom string) (string, bool) {
	want, err := mail.ParseAddress(envelopeFrom)
	if err != nil || !strings.Contains(want.Address, "@") {
		return "", false
	}
	header, err := headerBlock(raw)
	if err != nil {
		return "", false
	}
	msg, err := mail.ReadMessage(bytes.NewReader(append(append([]byte(nil), header...), "\r\n"...)))
	if err != nil {
		return "", false
	}
	froms := msg.Header["From"]
	if len(froms) != 1 {
		return "", false
	}
	list, err := mail.ParseAddressList(froms[0])
	if err != nil || len(list) != 1 || !strings.EqualFold(list[0].Address, want.Address) {
		return "", false
	}
	addr := list[0].Address
	at := strings.LastIndexByte(addr, '@')
	if at <= 0 || at == len(addr)-1 {
		return "", false
	}
	return addr, true
}

// secondsToMidnight is Retry-After to the next UTC midnight, at least 1.
func secondsToMidnight(now time.Time) string {
	u := now.UTC()
	next := time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
	return strconv.Itoa(max(1, int(math.Ceil(next.Sub(u).Seconds()))))
}
