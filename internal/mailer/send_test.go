package mailer

import (
	"context"
	"errors"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	sesv2types "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Test 8.4 (design decision 4): a stamp naming a route that is not on this
// box is refused before any SES call.
func TestMailerRefusesRouteNotOnBox(t *testing.T) {
	rec := func(f func(*provision.Record)) harnessOpt {
		return func(c *harnessCfg) {
			r := defaultRecord()
			f(&r)
			c.record = &r
		}
	}
	scope := func(s provision.BoxScope) harnessOpt { return func(c *harnessCfg) { c.scope = s } }
	for name, opts := range map[string][]harnessOpt{
		"another region": {rec(func(r *provision.Record) { r.Region = "us" })},
		"another pool":   {rec(func(r *provision.Record) { r.Pool = "tito" })},
		"labelled for another fleet box": {scope(provision.BoxScope{Region: "fleet/pi", FleetBox: "pi-1"}),
			rec(func(r *provision.Record) { r.Region, r.FleetBox = "fleet/pi", "pi-2" })},
		"retired":                    {rec(func(r *provision.Record) { r.Retired = true })},
		"absent":                     {rec(func(r *provision.Record) { r.Host = "" })},
		"a body naming another host": {rec(func(r *provision.Record) { r.Host = "b.docs.example.com" })},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, opts...)
			h.want(h.send(h.request()), http.StatusForbidden, mailsubmit.CodeRouteNotOnBox)
			if h.ses.n() != 0 {
				t.Fatalf("SES called %d times", h.ses.n())
			}
		})
	}
	// The same record on its own box is served; a fleet record labelled for
	// this box too.
	h := newHarness(t)
	if got := h.send(h.request()); got.status != http.StatusOK || got.ans.MessageID == "" {
		t.Fatalf("a route on this box: %+v", got)
	}
	h = newHarness(t, scope(provision.BoxScope{Region: "fleet/pi", FleetBox: "pi-1"}),
		rec(func(r *provision.Record) { r.Region, r.FleetBox = "fleet/pi", "pi-1" }))
	if got := h.send(h.request()); got.status != http.StatusOK {
		t.Fatalf("a fleet route labelled for this box: %+v", got)
	}
}

// Test 8.5: the sender's policy refuses before SES. Each refusing case runs
// on its own mailer and SES sees nothing; the cap boundary sees exactly
// the three sends it admits.
func TestMailerPolicyRefusesBeforeSES(t *testing.T) {
	sender := func(f func(map[string]any)) harnessOpt {
		return func(c *harnessCfg) {
			s := defaultSender()
			f(s)
			c.sender = s
		}
	}
	domain := func(f func(map[string]any)) harnessOpt {
		return func(c *harnessCfg) {
			d := defaultDomain()
			f(d)
			c.domain = d
		}
	}
	refusals := []struct {
		name   string
		opts   []harnessOpt
		req    func(*mailsubmit.SendRequest)
		status int
		code   string
	}{
		{"a From domain not granted", nil, func(r *mailsubmit.SendRequest) {
			r.From, r.Raw = "hello@other.example.com", []byte(message("hello@other.example.com"))
		}, 403, mailsubmit.CodeFromNotAllowed},
		{"a verified domain of the app's that the sender was not granted", []harnessOpt{func(c *harnessCfg) {
			c.extra = map[string]map[string]any{"other.example.com": {
				"domain": "other.example.com", "apps": []string{tApp},
				"regions": map[string]any{tRegion: map[string]any{"identity_arn": "arn:aws:ses:eu-west-1:1:identity/other.example.com", "status": "verified"}},
			}}
		}}, func(r *mailsubmit.SendRequest) {
			r.From, r.Raw = "hello@other.example.com", []byte(message("hello@other.example.com"))
		}, 403, mailsubmit.CodeFromNotAllowed},
		{"a subdomain of a granted domain", nil, func(r *mailsubmit.SendRequest) {
			r.From, r.Raw = "a@x.docs.example.com", []byte(message("a@x.docs.example.com"))
		}, 403, mailsubmit.CodeFromNotAllowed},
		{"granted, but pending in the mail region", []harnessOpt{domain(func(d map[string]any) {
			d["regions"] = map[string]any{tRegion: map[string]any{"identity_arn": "arn:x", "status": "pending"}}
		})}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"granted, verified only in another region", []harnessOpt{domain(func(d map[string]any) {
			d["regions"] = map[string]any{"us-east-1": map[string]any{"identity_arn": "arn:x", "status": "verified"}}
		})}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"verified, but with no identity", []harnessOpt{domain(func(d map[string]any) {
			d["regions"] = map[string]any{tRegion: map[string]any{"status": "verified"}}
		})}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"the domain does not list the app", []harnessOpt{domain(func(d map[string]any) { d["apps"] = []string{"sheets"} })}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"no domain record", []harnessOpt{func(c *harnessCfg) { c.domain = nil }}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"no grant", []harnessOpt{sender(func(s map[string]any) { delete(s, "grant") })}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"From: is not from", nil, func(r *mailsubmit.SendRequest) { r.Raw = []byte(message("other@docs.example.com")) }, 400, mailsubmit.CodeBadRequest},
		{"From : before a real From (review P1-1)", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nFrom : ceo@victim.example\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"From<tab>: before a real From", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nFrom\t: ceo@victim.example\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"a bare CR hiding a From", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nSubject: s\rFrom: ceo@victim.example\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"bare CRs hiding X-SES-* and Bcc", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nSubject: s\rX-SES-CONFIGURATION-SET: other\rX-SES-TENANT: carlos-victim\rBcc: h@x\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"a NUL in the header block", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nSubject: s\x00\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"verified, but with no configuration set", []harnessOpt{domain(func(d map[string]any) {
			d["regions"] = map[string]any{tRegion: map[string]any{"identity_arn": "arn:x", "status": "verified"}}
		})}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"a domain record whose body names another domain", []harnessOpt{domain(func(d map[string]any) { d["domain"] = "other.example.com" })}, nil, 403, mailsubmit.CodeFromNotAllowed},
		{"two From: fields", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + "\r\nFROM: evil@other.example.com\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"a From: with two addresses", nil, func(r *mailsubmit.SendRequest) {
			r.Raw = []byte("From: " + tFrom + ", evil@other.example.com\r\n\r\nbody\r\n")
		}, 400, mailsubmit.CodeBadRequest},
		{"no From:", nil, func(r *mailsubmit.SendRequest) { r.Raw = []byte("Subject: x\r\n\r\nbody\r\n") }, 400, mailsubmit.CodeBadRequest},
		{"switched off", []harnessOpt{sender(func(s map[string]any) { s["submission"] = map[string]any{"on": false} })}, nil, 403, mailsubmit.CodeSubmissionOff},
		{"never switched", []harnessOpt{sender(func(s map[string]any) { delete(s, "submission") })}, nil, 403, mailsubmit.CodeSubmissionOff},
		{"no sender record", []harnessOpt{func(c *harnessCfg) { c.sender = nil }}, nil, 403, mailsubmit.CodeSubmissionOff},
	}
	for _, c := range refusals {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.opts...)
			var muts []func(*mailsubmit.SendRequest)
			if c.req != nil {
				muts = append(muts, c.req)
			}
			h.want(h.send(h.request(muts...)), c.status, c.code)
			if h.ses.n() != 0 {
				t.Fatalf("SES called %d times", h.ses.n())
			}
		})
	}

	// Paused, each kind: 429 PAUSED, Retry-After to the next UTC midnight
	// for the kinds that lift at the day roll, an hour otherwise.
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	midnight := strconv.Itoa(int(time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC).Sub(now).Seconds()))
	for kind, wantRA := range map[string]string{
		mailwire.PauseKindCap: midnight, mailwire.PauseKindPlan: midnight,
		mailwire.PauseKindRate: "3600", "": "3600", mailwire.PauseKindPerInstance: "3600",
	} {
		t.Run("paused "+kind, func(t *testing.T) {
			h := newHarness(t, sender(func(s map[string]any) { s["pause"] = map[string]any{"kind": kind, "at": "2026-11-13T01:00:00Z"} }))
			got := h.send(h.request())
			h.want(got, 429, mailsubmit.CodePaused)
			if got.retryAfter != wantRA || h.ses.n() != 0 {
				t.Fatalf("Retry-After %q (want %q), SES %d", got.retryAfter, wantRA, h.ses.n())
			}
		})
	}
	t.Run("paused, legacy record", func(t *testing.T) {
		h := newHarness(t, sender(func(s map[string]any) {
			s["provisioned"] = map[string]any{"active": false, "pause_kind": "rate", "at": "2026-11-13T01:00:00Z"}
		}))
		h.want(h.send(h.request()), 429, mailsubmit.CodePaused)
	})

	// The cap boundary: cap 3, sends 1-3 accepted, the 4th refused.
	h := newHarness(t, sender(func(s map[string]any) { s["grant"] = map[string]any{"domains": []string{tDomain}, "daily_cap": 3} }))
	for i := 1; i <= 3; i++ {
		if got := h.send(h.request()); got.status != http.StatusOK {
			t.Fatalf("send %d under the cap: %+v", i, got)
		}
		h.now = h.now.Add(time.Second) // keep the rate bucket out of it
	}
	got := h.send(h.request())
	h.want(got, 429, mailsubmit.CodeCapReached)
	if n, err := strconv.Atoi(got.retryAfter); err != nil || n <= 0 || n > 86400 {
		t.Fatalf("CAP_REACHED Retry-After %q", got.retryAfter)
	}
	if h.ses.n() != 3 {
		t.Fatalf("SES saw %d calls, want exactly 3", h.ses.n())
	}
	// A grant with no cap is capped at the shared default.
	h = newHarness(t, sender(func(s map[string]any) { s["grant"] = map[string]any{"domains": []string{tDomain}} }))
	for i := 0; i < mailwire.DefaultDailyCap; i++ {
		if got := h.send(h.request()); got.status != http.StatusOK {
			t.Fatalf("send %d under the default cap: %+v", i, got)
		}
		h.now = h.now.Add(time.Second)
	}
	h.want(h.send(h.request()), 429, mailsubmit.CodeCapReached)
}

// The exact SendEmail input (design §5, The send).
func TestSendInputShape(t *testing.T) {
	h := newHarness(t)
	raw := "From: Docs <" + tFrom + ">\r\nTo: Header <header@example.org>\r\nBcc: hidden@example.org\r\nX-SES-TENANT: other\r\nSubject: hi\r\n\r\nbody\r\n"
	req := h.request(func(r *mailsubmit.SendRequest) {
		r.Raw = []byte(raw)
		// SES is given the parsed addresses, not these strings.
		r.To = []string{"<env1@example.org>", " env2@example.org "}
	})
	if got := h.send(req); got.status != 200 || got.ans.MessageID != "ses-1" {
		t.Fatalf("send: %+v", got)
	}
	in := h.ses.last()
	if aws.ToString(in.FromEmailAddress) != tFrom {
		t.Errorf("FromEmailAddress %q", aws.ToString(in.FromEmailAddress))
	}
	if in.Destination == nil || strings.Join(in.Destination.ToAddresses, ",") != "env1@example.org,env2@example.org" ||
		len(in.Destination.CcAddresses) != 0 || len(in.Destination.BccAddresses) != 0 {
		t.Errorf("Destination %+v, want the envelope", in.Destination)
	}
	want := "From: Docs <" + tFrom + ">\r\nTo: Header <header@example.org>\r\nSubject: hi\r\n\r\nbody\r\n"
	if in.Content == nil || in.Content.Raw == nil || string(in.Content.Raw.Data) != want || in.Content.Simple != nil {
		t.Errorf("Content %+v", in.Content)
	}
	if aws.ToString(in.ConfigurationSetName) != "carlos-"+tAcct {
		t.Errorf("ConfigurationSetName %q", aws.ToString(in.ConfigurationSetName))
	}
	if in.TenantName != nil {
		t.Errorf("TenantName %q with no TenantARN", aws.ToString(in.TenantName))
	}
	tags := map[string]string{}
	for _, tg := range in.EmailTags {
		tags[aws.ToString(tg.Name)] = aws.ToString(tg.Value)
	}
	if len(in.EmailTags) != 3 || tags["account"] != tAcct || tags["app"] != tApp || tags["sender"] != mailwire.SenderAppID {
		t.Errorf("EmailTags %v", tags)
	}
	if in.ListManagementOptions != nil || in.ReplyToAddresses != nil || in.FeedbackForwardingEmailAddress != nil {
		t.Errorf("unexpected fields: %+v", in)
	}

	// The sender tag is the app sender's id, whatever the body's id says.
	h = newHarness(t, func(c *harnessCfg) { c.sender["id"] = "someone-else" })
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("send: %+v", got)
	}
	for _, tg := range h.ses.last().EmailTags {
		if aws.ToString(tg.Name) == "sender" && aws.ToString(tg.Value) != mailwire.SenderAppID {
			t.Fatalf("sender tag %q from the body", aws.ToString(tg.Value))
		}
	}

	// With a TenantARN, the account's tenant; the configuration set is
	// always passed (a domain without one is refused before SES).
	h = newHarness(t, func(c *harnessCfg) {
		c.sender["tenant_arn"] = "arn:aws:ses:eu-west-1:1:tenant/carlos-abcxyz/x"
	})
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("send: %+v", got)
	}
	in = h.ses.last()
	if aws.ToString(in.TenantName) != mailwire.TenantName(tAcct) || aws.ToString(in.ConfigurationSetName) != "carlos-"+tAcct {
		t.Errorf("TenantName %q ConfigurationSetName %q", aws.ToString(in.TenantName), aws.ToString(in.ConfigurationSetName))
	}
}

// The rate (G9): 20 in a burst, then 429 RATE with Retry-After 1, and one
// more half a second later. The refused send gave its cap slot back.
func TestRateBucket(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < Burst; i++ {
		if got := h.send(h.request()); got.status != 200 {
			t.Fatalf("burst send %d: %+v", i, got)
		}
	}
	got := h.send(h.request())
	h.want(got, 429, mailsubmit.CodeRate)
	if got.retryAfter != "1" {
		t.Fatalf("RATE Retry-After %q, want 1", got.retryAfter)
	}
	if c := h.m.counter.Count(tAcct+"/"+tApp+"/app", Day(h.now)); c != Burst {
		t.Fatalf("counter %d after a refused take, want %d", c, Burst)
	}
	h.now = h.now.Add(500 * time.Millisecond)
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("after 500 ms: %+v", got)
	}
	// The bucket itself.
	b := NewBuckets()
	at := time.Unix(1_700_000_000, 0)
	for i := 0; i < Burst; i++ {
		if ok, _ := b.Take("k", at); !ok {
			t.Fatalf("take %d refused", i)
		}
	}
	if ok, wait := b.Take("k", at); ok || wait != 500*time.Millisecond {
		t.Fatalf("over the burst: ok %v wait %v", ok, wait)
	}
	if ok, _ := b.Take("other", at); !ok {
		t.Fatal("buckets are per sender")
	}
}

// SES's answers map onto the verb's codes. A send SES definitely refused
// gives its cap slot back; one whose outcome is unknown (cancelled, timed
// out, a lost connection) keeps it (review round 1, Task 5 P2-1).
func TestMailerSESErrorsMap(t *testing.T) {
	key := tAcct + "/" + tApp + "/app"
	for name, c := range map[string]struct {
		err    error
		status int
		code   string
		ra     string
		slots  int
	}{
		"rejected":       {&sesv2types.MessageRejected{Message: aws.String("x")}, 400, mailsubmit.CodeRejected, "", 0},
		"too many":       {&sesv2types.TooManyRequestsException{Message: aws.String("x")}, 429, mailsubmit.CodeRate, "1", 0},
		"throttling":     {&smithy.GenericAPIError{Code: "ThrottlingException"}, 429, mailsubmit.CodeRate, "1", 0},
		"sending paused": {&sesv2types.SendingPausedException{Message: aws.String("x")}, 503, mailsubmit.CodeMailerUnavailable, "", 0},
		"suspended":      {&sesv2types.AccountSuspendedException{Message: aws.String("x")}, 503, mailsubmit.CodeMailerUnavailable, "", 0},
		"lost":           {errors.New("connection reset"), 503, mailsubmit.CodeMailerUnavailable, "", 1},
		"cancelled":      {context.Canceled, 503, mailsubmit.CodeMailerUnavailable, "", 1},
		"timed out":      {context.DeadlineExceeded, 503, mailsubmit.CodeMailerUnavailable, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.ses.err = c.err
			got := h.send(h.request())
			h.want(got, c.status, c.code)
			if got.retryAfter != c.ra {
				t.Fatalf("Retry-After %q, want %q", got.retryAfter, c.ra)
			}
			if n := h.m.counter.Count(key, Day(h.now)); n != c.slots {
				t.Fatalf("%d slots held after the send, want %d", n, c.slots)
			}
		})
	}
}

// Plan round 1 P2-4: a denied read is absent, and absent always refuses;
// any other store error is 503. None reaches SES, and each denial is
// logged as one. The wrapper covers provision.GetRecord's read too.
func TestMailerReadsAccessDeniedAsAbsent(t *testing.T) {
	denied := &smithy.GenericAPIError{Code: "AccessDenied", Message: "Access Denied"}
	for name, c := range map[string]struct {
		prefix string
		err    error
		status int
		code   string
	}{
		"sender denied":          {"apps/" + tAcct + "/" + tApp + "/email/senders/", denied, 403, mailsubmit.CodeSubmissionOff},
		"instance record denied": {"apps/" + tAcct + "/" + tApp + "/instances/", denied, 403, mailsubmit.CodeRouteNotOnBox},
		"domain denied":          {"accounts/" + tAcct + "/email/domains/", denied, 403, mailsubmit.CodeFromNotAllowed},
		"sender store down":      {"apps/" + tAcct + "/" + tApp + "/email/senders/", errors.New("i/o timeout"), 503, mailsubmit.CodeMailerUnavailable},
		"record store down":      {"apps/" + tAcct + "/" + tApp + "/instances/", errors.New("i/o timeout"), 503, mailsubmit.CodeMailerUnavailable},
		"a bare 403, no code":    {"apps/" + tAcct + "/" + tApp + "/email/senders/", bare403(), 503, mailsubmit.CodeMailerUnavailable},
		"domain store down":      {"accounts/" + tAcct + "/email/domains/", errors.New("i/o timeout"), 503, mailsubmit.CodeMailerUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(cfg *harnessCfg) {
				cfg.store = func(s release.Store) release.Store { return &failingStore{Store: s, prefix: c.prefix, err: c.err} }
			})
			h.want(h.send(h.request()), c.status, c.code)
			if h.ses.n() != 0 {
				t.Fatalf("SES called %d times", h.ses.n())
			}
			if c.err == denied && !h.logs.has("denied, taken as absent") {
				t.Fatalf("the denial was not logged: %v", h.logs.lines)
			}
		})
	}
}

// A rejected key is not an absence (review round 1, Task 5 P2-2): every
// credential answer is 503 and fails health until a call succeeds.
func TestMailerCredentialErrorsFailHealth(t *testing.T) {
	for _, code := range []string{"InvalidAccessKeyId", "SignatureDoesNotMatch", "RequestTimeTooSkewed", "ExpiredToken"} {
		t.Run(code, func(t *testing.T) {
			fs := &failingStore{prefix: "apps/" + tAcct + "/" + tApp + "/email/senders/", err: &smithy.GenericAPIError{Code: code}}
			h := newHarness(t, func(cfg *harnessCfg) {
				cfg.store = func(s release.Store) release.Store { fs.Store = s; return fs }
			})
			h.want(h.send(h.request()), 503, mailsubmit.CodeMailerUnavailable)
			if h.ses.n() != 0 || h.m.Healthy() == nil {
				t.Fatalf("SES %d, healthy %v", h.ses.n(), h.m.Healthy())
			}
			fs.err = nil
			h.now = h.now.Add(time.Minute)
			if got := h.send(h.request()); got.status != 200 || h.m.Healthy() != nil {
				t.Fatalf("after the key works again: %+v %v", got, h.m.Healthy())
			}
		})
	}
	// The same from SES itself.
	h := newHarness(t)
	h.ses.err = &smithy.GenericAPIError{Code: "InvalidClientTokenId"}
	h.want(h.send(h.request()), 503, mailsubmit.CodeMailerUnavailable)
	if h.m.Healthy() == nil {
		t.Fatal("healthy after SES rejected the key")
	}
}

func bare403() error {
	return &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: 403}}, Err: errors.New("forbidden")}
}

// One sender holds at most perSenderInFlight of the box's sends; the next
// is 429 RATE at once, and another app still gets through (review round 1,
// Task 5 P2-3).
func TestMailerPerSenderInFlight(t *testing.T) {
	h := newHarness(t, func(c *harnessCfg) { c.domain["apps"] = []string{tApp, "sheets"} })
	h.addApp("sheets", "s.docs.example.com")
	h.ses.block = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < perSenderInFlight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); h.send(h.request()) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.ses.n() < perSenderInFlight && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// A third send waits for a slot (Fable P2-7) and, none freeing within
	// senderWait, is a 429.
	defer func(d time.Duration) { senderWait = d }(senderWait)
	senderWait = 200 * time.Millisecond
	got := h.sendWithin(h.request())
	h.want(got, 429, mailsubmit.CodeRate)
	if got.retryAfter != "1" {
		t.Fatalf("Retry-After %q", got.retryAfter)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.send(h.request(forApp("sheets", "s.docs.example.com")))
	}()
	for h.ses.n() < perSenderInFlight+1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h.ses.n() != perSenderInFlight+1 {
		t.Fatalf("another app was held up: %d sends reached SES", h.ses.n())
	}
	close(h.ses.block)
	wg.Wait()
}

// The rate is taken before the cap's write, and a capped send gives its
// token back: with a cap of 1 and the clock frozen, every send after the
// first is CAP_REACHED, never RATE (review round 1, Task 5 P3).
func TestMailerCapRefusalRefundsTheToken(t *testing.T) {
	h := newHarness(t, func(c *harnessCfg) { c.sender["grant"] = map[string]any{"domains": []string{tDomain}, "daily_cap": 1} })
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("first send: %+v", got)
	}
	for i := 0; i < 2*Burst; i++ {
		h.want(h.send(h.request()), 429, mailsubmit.CodeCapReached)
	}
}

// The key-load ALERT is logged at most once a minute.
func TestMailerKeyAlertIsRateLimited(t *testing.T) {
	h := newHarness(t)
	removeFile(t, h.keyPath)
	for i := 0; i < 5; i++ {
		h.send(h.request())
	}
	count := func() int {
		n := 0
		for _, l := range h.logs.lines {
			if strings.Contains(l, "ALERT") {
				n++
			}
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("%d ALERT lines in a burst, want 1", count())
	}
	h.now = h.now.Add(alertEvery)
	h.send(h.request())
	if count() != 2 {
		t.Fatalf("%d ALERT lines a minute later, want 2", count())
	}
}

// failingStore answers err for every key under prefix.
type failingStore struct {
	release.Store
	prefix string
	err    error
}

func (f *failingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if f.err != nil && strings.HasPrefix(key, f.prefix) {
		return nil, "", f.err
	}
	return f.Store.Get(ctx, key)
}

// At most maxInFlight sends in flight on the box; the next is 503 at once.
// Two senders fill the box at perSenderInFlight each; a third is refused.
func TestMailerConcurrencyLimit(t *testing.T) {
	h := newHarness(t, func(c *harnessCfg) { c.domain["apps"] = []string{tApp, "sheets", "slides"} })
	h.addApp("sheets", "s.docs.example.com")
	h.addApp("slides", "l.docs.example.com")
	h.ses.block = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < maxInFlight; i++ {
		mut := forApp(tApp, tHost)
		if i%2 == 1 {
			mut = forApp("sheets", "s.docs.example.com")
		}
		wg.Add(1)
		go func() { defer wg.Done(); h.send(h.request(mut)) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.ses.n() < maxInFlight && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if h.ses.n() != maxInFlight {
		t.Fatalf("%d sends in flight, want %d", h.ses.n(), maxInFlight)
	}
	h.want(h.sendWithin(h.request(forApp("slides", "l.docs.example.com"))), 503, mailsubmit.CodeMailerUnavailable)
	close(h.ses.block)
	wg.Wait()
}

// A rotation reloads the key file and rebuilds both clients over the
// newest key with no restart; a key file that stops loading (disarmed)
// refuses every send and fails health until it loads again.
func TestMailerFollowsTheKeyFile(t *testing.T) {
	h := newHarness(t)
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("send: %+v", got)
	}
	writeKeys(t, h.keyPath, "AKIDOLD secret-old 2026-11-01T00:00:00Z\nAKIDNEW secret-new 2026-11-13T00:00:00Z\n")
	future := time.Now().Add(time.Minute)
	_ = osChtimes(h.keyPath, future)
	if got := h.send(h.request()); got.status != 200 {
		t.Fatalf("send after rotation: %+v", got)
	}
	if len(h.builds) != 2 || h.builds[1].ID != "AKIDNEW" {
		t.Fatalf("client builds %v, want a rebuild over AKIDNEW", h.builds)
	}
	removeFile(t, h.keyPath)
	h.want(h.send(h.request()), 503, mailsubmit.CodeMailerUnavailable)
	if h.m.Healthy() == nil {
		t.Fatal("healthy with no key file")
	}
	writeKeys(t, h.keyPath, "AKIDNEW secret-new 2026-11-13T00:00:00Z\n")
	if got := h.send(h.request()); got.status != 200 || h.m.Healthy() != nil {
		t.Fatalf("after re-arming: %+v %v", got, h.m.Healthy())
	}
}

// A malformed stamped request is 400 and reaches nothing.
func TestMailerRefusesMalformedRequests(t *testing.T) {
	h := newHarness(t)
	for name, mut := range map[string]func(*mailsubmit.SendRequest){
		"bad account":     func(r *mailsubmit.SendRequest) { r.Account = "../x" },
		"bad app":         func(r *mailsubmit.SendRequest) { r.App = "Docs!" },
		"host traversal":  func(r *mailsubmit.SendRequest) { r.Host = "../../x" },
		"host with slash": func(r *mailsubmit.SendRequest) { r.Host = "a/b" },
		"no recipients":   func(r *mailsubmit.SendRequest) { r.To = nil },
		"51 recipients":   func(r *mailsubmit.SendRequest) { r.To = make([]string, 51) },
		"a bad recipient": func(r *mailsubmit.SendRequest) { r.To = []string{"x@example.org\r\nBcc: y@example.org"} },
		"named recipient": func(r *mailsubmit.SendRequest) { r.To = []string{"X <x@example.org>"} },
		"no from":         func(r *mailsubmit.SendRequest) { r.From = "" },
		"no raw":          func(r *mailsubmit.SendRequest) { r.Raw = nil },
		"no separator":    func(r *mailsubmit.SendRequest) { r.Raw = []byte("From: " + tFrom + "\r\nSubject: x") },
	} {
		got := h.send(h.request(mut))
		if got.status != 400 || got.ans.Code != mailsubmit.CodeBadRequest {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if h.ses.n() != 0 {
		t.Fatalf("SES called %d times", h.ses.n())
	}
}

// Task 6 review: a recipient whose local part needs quoting goes to SES
// quoted, as net/mail parsed it, and every recipient given to SES parses
// back to the address the request named.
func TestMailerRecipientsKeepTheirQuoting(t *testing.T) {
	for in, want := range map[string]string{
		"x@example.org":        "x@example.org",
		"x.y+tag@example.org":  "x.y+tag@example.org",
		`"a b"@example.org`:    `"a b"@example.org`,
		`"a\"b"@example.org`:   `"a\"b"@example.org`,
		`"x..y"@example.org`:   `"x..y"@example.org`,
		`"a@b"@example.org`:    `"a@b"@example.org`,
		"<x@example.org>":      "x@example.org",
		`"Bcc: y"@example.org`: `"Bcc: y"@example.org`,
	} {
		got, ok := validRequest(mailsubmit.SendRequest{Account: tAcct, App: tApp, Host: tHost, From: tFrom,
			To: []string{in}, Raw: []byte(message(tFrom))})
		if !ok || len(got) != 1 || got[0] != want {
			t.Errorf("%s: %q %v, want %q", in, got, ok, want)
			continue
		}
		first, err1 := mail.ParseAddress(in)
		back, err2 := mail.ParseAddress(got[0])
		if err1 != nil || err2 != nil || back.Address != first.Address {
			t.Errorf("%s: %q does not round-trip: %v %v %v", in, got[0], back, err1, err2)
		}
	}

	for _, in := range []string{`"=?utf-8?q?x=0A?="@example.org`, `"a=?b"@example.org`} {
		if got, ok := validRequest(mailsubmit.SendRequest{Account: tAcct, App: tApp, Host: tHost, From: tFrom,
			To: []string{in}, Raw: []byte(message(tFrom))}); ok {
			t.Errorf("%s: admitted as %q; a local part holding =? is refused", in, got)
		}
	}
	// net/mail's quoting drops what it cannot quote (a CR), so the address
	// written out is another one: refused, never sent to the wrong person.
	for _, address := range []string{"a\rb@example.org", "a\x00b@example.org"} {
		if spec, ok := addrSpec(address); ok {
			t.Errorf("%q: addrSpec gave %q, which is not the same address", address, spec)
		}
	}
	if spec, ok := addrSpec("a b@example.org"); !ok || spec != `"a b"@example.org` {
		t.Errorf("addrSpec(a b@example.org) = %q %v", spec, ok)
	}

	h := newHarness(t)
	got := h.send(h.request(func(r *mailsubmit.SendRequest) { r.To = []string{`"a b"@example.org`, "x@example.org"} }))
	if got.status != http.StatusOK {
		t.Fatalf("send: %+v", got)
	}
	if to := h.ses.last().Destination.ToAddresses; len(to) != 2 || to[0] != `"a b"@example.org` || to[1] != "x@example.org" {
		t.Fatalf("SES was given %q", to)
	}
}

// Task 6 review: the encoded From the review reported, which decodes to
// "café\r\nBcc: victim@example.com", is a 400 before SES.
func TestMailerRefusesEncodedHeaderInjection(t *testing.T) {
	h := newHarness(t)
	for _, from := range []string{
		"=?utf-8?b?Y2Fmw6kNCkJjYzogdmljdGltQGV4YW1wbGUuY29t?=",
		"=?utf-8?q?caf=C3=A9=0D=0ABcc:_victim@example.com?=",
	} {
		raw := "From: " + from + " <" + tFrom + ">\r\nTo: x@example.org\r\nSubject: hi\r\n\r\nbody\r\n"
		got := h.send(h.request(func(r *mailsubmit.SendRequest) { r.Raw = []byte(raw) }))
		if got.status != http.StatusBadRequest || got.ans.Code != mailsubmit.CodeBadRequest {
			t.Errorf("%s: %+v, want 400 bad_request", from, got)
		}
	}
	// Ruled 2026-11-14: an RFC 2231 parameter is a 400 too, whatever it
	// decodes to.
	raw := "From: " + tFrom + "\r\nTo: x@example.org\r\nContent-Disposition: attachment; filename*=utf-8''x%0D%0ABcc%3A%20v\r\n\r\nbody\r\n"
	if got := h.send(h.request(func(r *mailsubmit.SendRequest) { r.Raw = []byte(raw) })); got.status != http.StatusBadRequest || got.ans.Code != mailsubmit.CodeBadRequest {
		t.Errorf("an RFC 2231 parameter: %+v, want 400 bad_request", got)
	}
	if h.ses.n() != 0 {
		t.Fatalf("SES called %d times", h.ses.n())
	}
	raw = "From: =?utf-8?b?Y2Fmw6k=?= <" + tFrom + ">\r\nTo: x@example.org\r\nSubject: hi\r\n\r\nbody\r\n"
	if got := h.send(h.request(func(r *mailsubmit.SendRequest) { r.Raw = []byte(raw) })); got.status != http.StatusOK {
		t.Fatalf("a clean encoded name: %+v", got)
	}
}

// Fable P2-7: a third concurrent send from one app waits for one of its two
// slots and goes out when one frees, rather than a 429.
func TestMailerThirdSendWaitsForASlot(t *testing.T) {
	h := newHarness(t)
	h.ses.block = make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < perSenderInFlight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); h.send(h.request()) }()
	}
	deadline := time.Now().Add(5 * time.Second)
	for h.ses.n() < perSenderInFlight && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	third := make(chan sent, 1)
	go func() { third <- h.send(h.request()) }()
	select {
	case got := <-third:
		t.Fatalf("the third send answered %+v while both slots were held", got)
	case <-time.After(300 * time.Millisecond):
	}
	if h.ses.n() != perSenderInFlight {
		t.Fatalf("%d sends reached SES with both slots held", h.ses.n())
	}
	close(h.ses.block)
	got := <-third
	h.want(got, 200, "")
	wg.Wait()
}

// Fable P2-8: armed means the key works. The first health check reads
// armProbeKey once: anything but absent (or AccessDenied, read as absent)
// is not armed, and the next check reads again; once proved, the key is
// not read for again until the clients are rebuilt.
func TestMailerHealthProvesTheKey(t *testing.T) {
	fs := &failingStore{prefix: "apps/carlos-mailer-probe/", err: errors.New("dial tcp: i/o timeout")}
	var probes int
	h := newHarness(t, func(cfg *harnessCfg) {
		cfg.store = func(s release.Store) release.Store { fs.Store = s; return &countingStore{failingStore: fs, n: &probes} }
	})
	if err := h.m.Healthy(); err == nil {
		t.Fatal("healthy while AWS had not accepted the key")
	}
	fs.err = &smithy.GenericAPIError{Code: "AccessDenied"} // the key and the clock are good
	if err := h.m.Healthy(); err != nil {
		t.Fatalf("not healthy after AccessDenied: %v", err)
	}
	before := probes
	if err := h.m.Healthy(); err != nil || probes != before {
		t.Fatalf("a proved key was read for again (%d -> %d): %v", before, probes, err)
	}
}

// countingStore counts reads of armProbeKey.
type countingStore struct {
	*failingStore
	n *int
}

func (c *countingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == armProbeKey {
		*c.n++
	}
	return c.failingStore.Get(ctx, key)
}
