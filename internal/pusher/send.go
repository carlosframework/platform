package pusher

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/pushsubmit"
)

// maxInFlight is how many pushes the pusher has at Apple at once (design
// §5, "Policy before sending"). The next is answered 503
// PUSHER_UNAVAILABLE.
const maxInFlight = 32

// Apple's reasons for refusing the platform's provider token: the
// instance can do nothing about them, so they are 503 APNS_UNAVAILABLE
// and an ALERT line, never passed on (design decision 8).
const (
	reasonExpiredProviderToken        = "ExpiredProviderToken"
	reasonInvalidProviderToken        = "InvalidProviderToken"
	reasonMissingProviderToken        = "MissingProviderToken"
	reasonTooManyProviderTokenUpdates = "TooManyProviderTokenUpdates"
)

// ConfSource is what the pipeline reads its configuration from:
// ConfWatch.
type ConfSource interface {
	Current() (*Armed, error)
}

// Pipeline is the pusher's POST /v1/send (design §5): the request's shape
// again, the grant, the key, the host's and then the key's bucket and the
// in-flight bound, each with no call to Apple; then the provider token and
// Apple, whose answer comes back unchanged in a 200 (decision 8).
//
// Nothing here logs, or puts in an error or an answer, a device token or a
// payload, nor anything derived from either (decision 11).
type Pipeline struct {
	conf  ConfSource
	apns  APNs
	now   func() time.Time
	logf  func(string, ...any)
	hosts *Buckets
	keys  *Buckets

	inflight chan struct{}

	alertMu   sync.Mutex
	lastAlert time.Time
}

// NewPipeline is the send pipeline over conf and apns. logf is the
// journal; nil discards.
func NewPipeline(conf ConfSource, apns APNs, logf func(string, ...any)) *Pipeline {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Pipeline{
		conf: conf, apns: apns, now: time.Now, logf: logf,
		hosts:    NewBuckets(HostRate, HostBurst),
		keys:     NewBuckets(KeyRate, KeyBurst),
		inflight: make(chan struct{}, maxInFlight),
	}
}

// outcome is one send's log fields beyond the request's own.
type outcome struct {
	code   string
	reply  Reply
	passed bool
}

func (p *Pipeline) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := p.now()
	var req pushsubmit.SendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, pushsubmit.MaxSendBody)).Decode(&req); err != nil {
		req = pushsubmit.SendRequest{Account: "-", App: "-", Host: "-"}
		p.refuse(w, req, start, http.StatusBadRequest, pushsubmit.CodeBadRequest, "", 0)
		return
	}
	if !controlname.ValidAccount(req.Account) || !controlname.ValidApp(req.App) || !controlname.ValidHostShape(req.Host) {
		// The stamp is the agent's; a malformed one is never logged.
		req.Account, req.App, req.Host = "-", "-", "-"
		p.refuse(w, req, start, http.StatusBadRequest, pushsubmit.CodeBadRequest, "", 0)
		return
	}
	payload, code := req.Validate()
	if code != "" {
		p.refuse(w, req, start, http.StatusBadRequest, code, "", 0)
		return
	}
	armed, err := p.conf.Current()
	if err != nil {
		p.refuse(w, req, start, http.StatusServiceUnavailable, pushsubmit.CodePusherUnavailable, pushsubmit.RetryPusherUnavailable, 0)
		return
	}
	bundle := pushsubmit.Bundle(req.Topic)
	if !armed.Conf.Granted(req.Account, req.App, bundle) {
		p.refuse(w, req, start, http.StatusForbidden, pushsubmit.CodeTopicNotAllowed, "", 0)
		return
	}
	key, ok := armed.Conf.KeyFor(req.Environment, bundle)
	if !ok {
		p.refuse(w, req, start, http.StatusForbidden, pushsubmit.CodeEnvironmentNotArmed, "", 0)
		return
	}
	hostKey := req.Account + "/" + req.App + "/" + req.Host
	now := p.now()
	if ok, _ := p.hosts.Take(hostKey, now); !ok {
		p.refuse(w, req, start, http.StatusTooManyRequests, pushsubmit.CodeRate, pushsubmit.RetryRate, 0)
		return
	}
	if ok, _ := p.keys.Take(key.ID, now); !ok {
		p.hosts.Refund(hostKey)
		p.refuse(w, req, start, http.StatusTooManyRequests, pushsubmit.CodeRate, pushsubmit.RetryRate, 0)
		return
	}
	select {
	case p.inflight <- struct{}{}:
		defer func() { <-p.inflight }()
	default:
		p.hosts.Refund(hostKey)
		p.keys.Refund(key.ID)
		p.refuse(w, req, start, http.StatusServiceUnavailable, pushsubmit.CodePusherUnavailable, pushsubmit.RetryPusherUnavailable, 0)
		return
	}
	reply, note, ok := p.send(r.Context(), armed, key, req, payload)
	if !ok {
		p.alert(req, note)
		p.refuse(w, req, start, http.StatusServiceUnavailable, pushsubmit.CodeAPNsUnavailable, pushsubmit.RetryAPNsUnavailable, reply.Status)
		return
	}
	ans := pushsubmit.Answer{Status: reply.Status, APNsID: reply.APNsID, Reason: reply.Reason}
	if reply.Status == http.StatusGone {
		ans.Timestamp = reply.Timestamp
	}
	p.log(req, len(payload), start, outcome{reply: reply, passed: true})
	write(w, http.StatusOK, ans, "")
}

// send is the provider token and Apple. ok is false when the answer is
// the platform's fault, not the instance's: no answer from Apple, or a
// refusal of the provider token that one re-mint did not cure. note says
// which, for the ALERT line; it never carries the request.
func (p *Pipeline) send(ctx context.Context, armed *Armed, key *Key, req pushsubmit.SendRequest, payload []byte) (Reply, string, bool) {
	tokens := armed.Tokens(key)
	tok, err := tokens.Get(p.now())
	if err != nil {
		return Reply{}, "the provider token could not be signed for key " + key.ID, false
	}
	reply, err := p.apns.Push(ctx, key, tok, req, payload)
	if err != nil {
		return Reply{}, err.Error(), false
	}
	if reply.Status == http.StatusForbidden && reply.Reason == reasonExpiredProviderToken {
		fresh, retry := tokens.Expired(p.now(), tok)
		if !retry {
			return reply, "Apple refused key " + key.ID + "'s provider token as expired, and it is too young to re-mint", false
		}
		reply, err = p.apns.Push(ctx, key, fresh, req, payload)
		if err != nil {
			return Reply{}, err.Error(), false
		}
	}
	switch {
	case reply.Status == http.StatusForbidden && (reply.Reason == reasonExpiredProviderToken || reply.Reason == reasonInvalidProviderToken || reply.Reason == reasonMissingProviderToken),
		reply.Status == http.StatusTooManyRequests && reply.Reason == reasonTooManyProviderTokenUpdates:
		return reply, "Apple refused key " + key.ID + "'s provider token: " + reply.Reason, false
	}
	return reply, "", true
}

// refuse answers the platform's refusal and logs it.
func (p *Pipeline) refuse(w http.ResponseWriter, req pushsubmit.SendRequest, start time.Time, status int, code, retryAfter string, appleStatus int) {
	n := -1
	if code == pushsubmit.CodeBadRequest {
		// A malformed request's fields are not known to be what they say,
		// so none of them is logged (a token in the topic field, say).
		req.Topic, req.PushType, req.Environment, req.Priority = "-", "-", "-", 0
	} else {
		n = compactLen(req)
	}
	p.log(req, n, start, outcome{code: code, reply: Reply{Status: appleStatus}})
	write(w, status, pushsubmit.Answer{Code: code}, retryAfter)
}

// compactLen is the size of req's payload as sent, for the log.
func compactLen(req pushsubmit.SendRequest) int {
	payload, _ := req.Validate()
	return len(payload)
}

// log is the one line per send (plan Task 3): metadata only.
func (p *Pipeline) log(req pushsubmit.SendRequest, bytes int, start time.Time, o outcome) {
	ms := p.now().Sub(start).Milliseconds()
	if o.passed {
		p.logf("push acct=%s app=%s host=%s topic=%s type=%s prio=%d env=%s bytes=%d apns_id=%s status=%d reason=%s ms=%d",
			safe(req.Account), safe(req.App), safe(req.Host), safe(req.Topic), safe(req.PushType), req.Priority, safe(req.Environment), bytes, safe(o.reply.APNsID), o.reply.Status, safe(o.reply.Reason), ms)
		return
	}
	p.logf("push acct=%s app=%s host=%s topic=%s type=%s prio=%d env=%s bytes=%d refused=%s apple_status=%d ms=%d",
		safe(req.Account), safe(req.App), safe(req.Host), safe(req.Topic), safe(req.PushType), req.Priority, safe(req.Environment), bytes, o.code, o.reply.Status, ms)
}

// safe is a log field: printable ASCII without spaces, at most 128 bytes,
// or "-". Every field that reaches it is either checked by Validate or
// Apple's; this keeps a malformed one from forging a line.
func safe(s string) string {
	if s == "" {
		return "-"
	}
	if len(s) > 128 {
		s = s[:128]
	}
	b := []byte(s)
	for i, c := range b {
		if c <= ' ' || c > '~' {
			b[i] = '?'
		}
	}
	return string(b)
}

// alert is the ALERT line for a send the platform could not make, at most
// one a minute.
func (p *Pipeline) alert(req pushsubmit.SendRequest, note string) {
	now := p.now()
	p.alertMu.Lock()
	report := p.lastAlert.IsZero() || now.Sub(p.lastAlert) >= alertEvery
	if report {
		p.lastAlert = now
	}
	p.alertMu.Unlock()
	if report {
		p.logf("ALERT pusher: a push for %s/%s could not be sent to Apple: %s", safe(req.Account), safe(req.App), note)
	}
}

// write writes ans as JSON with status, and Retry-After when one is set.
func write(w http.ResponseWriter, status int, ans pushsubmit.Answer, retryAfter string) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ans)
}

// Build is the production pusher over dir: the watched grant file, the
// APNs client its loads keep in step (Sync), and the pipeline. run polls
// the files and reloads on each hup until ctx ends.
func Build(dir string, logf func(string, ...any)) (send http.Handler, healthy func() error, run func(ctx context.Context, hup <-chan os.Signal)) {
	apns := newAPNsClient()
	watch := OpenConfWatch(dir, logf, apns.Sync)
	run = func(ctx context.Context, hup <-chan os.Signal) { watch.Run(ctx, WatchEvery, hup) }
	return NewPipeline(watch, apns, logf), watch.Healthy, run
}
