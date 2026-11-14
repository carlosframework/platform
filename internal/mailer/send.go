package mailer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// maxInFlight is how many sends the mailer runs at once; above it the
// answer is 503 MAILER_UNAVAILABLE at once, which the app retries.
//
// Memory (review round 1, Task 5 P3): one 10 MiB message peaks at about
// 48 MiB in this process (the 14 MiB request body, the decoded raw, its
// stripped copy, and the SDK's base64 request body), so four are about
// 190 MiB live. carlos-mailer.service sets GOMEMLIMIT=288MiB under
// MemoryHigh=320M and MemoryMax=384M, so the collector works hard well
// before the kernel throttles or kills.
const maxInFlight = 4

// perSenderInFlight is how many of those one sender may hold (review round
// 1, Task 5 P2-3), so one app cannot take every slot on the box. A send
// above it waits for a slot, up to senderWait and no longer than its
// request's context (Fable P2-7: three concurrent sends from one app are
// ordinary), and only then is answered 429 RATE, Retry-After 1.
const perSenderInFlight = 2

// senderWait is how long a send waits for one of its sender's slots.
var senderWait = 5 * time.Second

// alertEvery is the least time between two key-load ALERT lines.
const alertEvery = time.Minute

// Options configure a Mailer.
type Options struct {
	// Scope is this box's scope, by the agent's rule (host.BoxScopeFromEnv).
	Scope provision.BoxScope
	// MailRegion is CARLOS_MAIL_REGION: SES's region, and the region whose
	// identity status a From domain must have.
	MailRegion string
	// Keys is the loaded key file.
	Keys *KeyFile
	// Counter is the per-box daily counter.
	Counter *Counter
	// Clients builds the SES client and the deployment store over a key
	// (AWSClients in production). The store is wrapped in
	// absentOnDeniedStore here, whatever builds it.
	Clients func(context.Context, Key) (SES, release.Store, error)
	// Logf is the journal; nil discards.
	Logf func(string, ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Mailer is the send pipeline behind POST /v1/send.
type Mailer struct {
	scope      provision.BoxScope
	mailRegion string
	keys       *KeyFile
	counter    *Counter
	clients    func(context.Context, Key) (SES, release.Store, error)
	logf       func(string, ...any)
	now        func() time.Time

	buckets *Buckets
	sem     chan struct{}
	cred    *credState

	senderMu   sync.Mutex
	inflight   map[string]int // per account/app
	senderFree chan struct{}  // closed, and replaced, as a sender slot frees
	lastAlert  time.Time      // under mu
	routes     routeCache
	senders    viewCache[mailwire.SenderView]
	domains    viewCache[mailwire.DomainView]

	mu     sync.Mutex
	ses    SES
	store  release.Store
	proved release.Store // the store whose key armProbe has proved
	broken error         // the key file changed and did not reload: refuse everything
}

// New builds a Mailer and its clients over the newest key.
func New(ctx context.Context, o Options) (*Mailer, error) {
	if o.Keys == nil || o.Counter == nil || o.Clients == nil || o.MailRegion == "" {
		return nil, errors.New("mailer: keys, counter, clients and mail region are required")
	}
	m := &Mailer{scope: o.Scope, mailRegion: o.MailRegion, keys: o.Keys, counter: o.Counter, clients: o.Clients,
		logf: o.Logf, now: o.Now, buckets: NewBuckets(), sem: make(chan struct{}, maxInFlight),
		cred: &credState{}, inflight: map[string]int{}, senderFree: make(chan struct{})}
	if m.logf == nil {
		m.logf = func(string, ...any) {}
	}
	if m.now == nil {
		m.now = time.Now
	}
	m.routes.answers = map[[3]string]routeAnswer{}
	m.senders.m = map[string]cached[mailwire.SenderView]{}
	m.domains.m = map[string]cached[mailwire.DomainView]{}
	if err := m.buildClients(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

// buildClients (re)builds both clients over the newest key. m.mu is not
// held.
func (m *Mailer) buildClients(ctx context.Context) error {
	ses, store, err := m.clients(ctx, m.keys.Newest())
	if err != nil {
		return fmt.Errorf("mailer: build clients: %w", err)
	}
	m.mu.Lock()
	wrapped := newAbsentOnDeniedStore(store, m.logf)
	wrapped.cred = m.cred
	m.ses, m.store = ses, wrapped
	m.mu.Unlock()
	return nil
}

func (m *Mailer) storeNow() release.Store {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store
}

func (m *Mailer) sesNow() SES {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ses
}

// refreshKeys reloads the key file and rebuilds both clients when it has
// changed on disk (a rotation, design §5). A file that no longer loads (an
// operator removing the key to disarm, or writing a bad one) leaves the
// mailer refusing every send, and unhealthy, until it loads again.
func (m *Mailer) refreshKeys(ctx context.Context) error {
	if !m.keys.Changed() {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.broken
	}
	err := m.keys.Reload()
	if err == nil {
		err = m.buildClients(ctx)
	}
	m.mu.Lock()
	m.broken = err
	alert := err != nil && (m.lastAlert.IsZero() || m.now().Sub(m.lastAlert) >= alertEvery)
	if alert {
		m.lastAlert = m.now()
	}
	m.mu.Unlock()
	if err != nil {
		if alert {
			m.logf("mailer: ALERT: key file changed and did not load; refusing every send until it does: %v", err)
		}
		return err
	}
	m.logf("mailer: key file changed; clients rebuilt over key %s", m.keys.Newest().ID)
	return nil
}

// Healthy is GET /v1/health's answer: the key file loads, the clients are
// built, the last AWS call did not reject the key itself, and AWS has
// accepted the key once (armProbe): "armed" means the key works.
func (m *Mailer) Healthy() error {
	if err := m.refreshKeys(context.Background()); err != nil {
		return err
	}
	if err := m.cred.current(); err != nil {
		return fmt.Errorf("mailer: AWS refuses the mailer's key: %w", err)
	}
	return m.armProbe()
}

// armProbeKey is a key under the pattern the mailer may read (an instance
// record), which no app has: its read answers absent, or AccessDenied,
// which the store reads as absent.
const armProbeKey = "apps/carlos-mailer-probe/arm-probe/instances/arm-probe.invalid.json"

// armProbe proves the key on the first health check after the clients are
// built (Fable P2-8): one read of armProbeKey. Absent, or AccessDenied (an
// authorisation answer, given only to a signature AWS accepted at a sane
// clock), proves both the key and the clock; anything else (a bad key, a
// skewed clock, no network) is not armed, and the next check reads again.
func (m *Mailer) armProbe() error {
	st := m.storeNow()
	m.mu.Lock()
	proved := st != nil && m.proved == st
	m.mu.Unlock()
	if proved {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := st.Get(ctx, armProbeKey); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("mailer: AWS has not accepted the mailer's key yet: %w", err)
	}
	m.mu.Lock()
	m.proved = st
	m.mu.Unlock()
	return nil
}

// takeSender takes one of a sender's in-flight slots, or reports none free.
func (m *Mailer) takeSender(ctx context.Context, key string) bool {
	wait := time.NewTimer(senderWait)
	defer wait.Stop()
	for {
		m.senderMu.Lock()
		if m.inflight[key] < perSenderInFlight {
			m.inflight[key]++
			m.senderMu.Unlock()
			return true
		}
		free := m.senderFree
		m.senderMu.Unlock()
		select {
		case <-free:
		case <-wait.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (m *Mailer) giveSender(key string) {
	m.senderMu.Lock()
	defer m.senderMu.Unlock()
	if m.inflight[key]--; m.inflight[key] <= 0 {
		delete(m.inflight, key)
	}
	close(m.senderFree)
	m.senderFree = make(chan struct{})
}

// ServeHTTP is POST /v1/send: one stamped message from the agent, answered
// synchronously with SES's result or the coded refusal (design §4).
func (m *Mailer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	default:
		answer(w, http.StatusServiceUnavailable, mailsubmit.Answer{Code: mailsubmit.CodeMailerUnavailable}, "")
		return
	}
	var req mailsubmit.SendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mailsubmit.MaxBody)).Decode(&req); err != nil {
		answer(w, http.StatusBadRequest, mailsubmit.Answer{Code: mailsubmit.CodeBadRequest}, "")
		return
	}
	to, ok := validRequest(req)
	if !ok {
		answer(w, http.StatusBadRequest, mailsubmit.Answer{Code: mailsubmit.CodeBadRequest}, "")
		return
	}
	sender := req.Account + "/" + req.App
	if !m.takeSender(r.Context(), sender) {
		answer(w, http.StatusTooManyRequests, mailsubmit.Answer{Code: mailsubmit.CodeRate}, "1")
		return
	}
	defer m.giveSender(sender)
	ctx := r.Context()
	if err := m.refreshKeys(ctx); err != nil {
		answer(w, http.StatusServiceUnavailable, mailsubmit.Answer{Code: mailsubmit.CodeMailerUnavailable}, "")
		return
	}
	d := m.admit(ctx, req)
	d.to = to
	if !d.admitted() {
		m.logf("mailer: %s/%s %s: %d %s", req.Account, req.App, req.Host, d.status, d.code)
		answer(w, d.status, mailsubmit.Answer{Code: d.code}, d.retryAfter)
		return
	}
	stripped, err := StripHeaders(req.Raw)
	if err != nil {
		m.counter.Release(d.counterKey, d.day)
		answer(w, http.StatusBadRequest, mailsubmit.Answer{Code: mailsubmit.CodeBadRequest}, "")
		return
	}
	out, err := m.sesNow().SendEmail(ctx, sendInput(req, d, stripped))
	m.cred.note(err)
	if err != nil {
		// Only a definite refusal gives the slot back (review round 1,
		// Task 5 P2-1): a cancelled or lost call may have been sent.
		if definiteRefusal(err) {
			m.counter.Release(d.counterKey, d.day)
		}
		status, code, retryAfter := sesRefusal(err)
		m.logf("mailer: %s/%s %s: SES refused: %d %s: %v", req.Account, req.App, req.Host, status, code, err)
		answer(w, status, mailsubmit.Answer{Code: code}, retryAfter)
		return
	}
	id := aws.ToString(out.MessageId)
	m.logf("mailer: %s/%s %s: sent %s to %d recipients", req.Account, req.App, req.Host, id, len(req.To))
	answer(w, http.StatusOK, mailsubmit.Answer{MessageID: id}, "")
}

// validRequest is the stamped request's shape: names the bucket keys can
// be built from, a from, 1 to 50 recipients that each parse as one
// address with no display name, and a raw message within the limit. The
// agent checked most of it; the mailer does not rely on that. It returns
// the parsed recipient addresses, which are what SES is given (review
// round 1, Task 5 P3), never the strings as they came. Each is written
// out again as an addr-spec, its local part quoted where RFC 5322 needs
// it (Task 6 review): net/mail's Address drops the quotes, so "a b"@x
// would go out as a b@x. One that does not parse back to itself is
// refused, as is one holding "=?".
func validRequest(req mailsubmit.SendRequest) ([]string, bool) {
	if !release.ValidAccount(req.Account) || !release.ValidApp(req.App) || !validHost(req.Host) {
		return nil, false
	}
	if req.From == "" || len(req.To) == 0 || len(req.To) > mailsubmit.MaxRecipients || len(req.Raw) == 0 || len(req.Raw) > mailsubmit.MaxRaw {
		return nil, false
	}
	to := make([]string, 0, len(req.To))
	for _, raw := range req.To {
		a, err := mail.ParseAddress(raw)
		// An address holding "=?" could be read as an encoded word by
		// whatever writes it into a header (Task 6 review P3).
		if err != nil || a.Name != "" || !strings.Contains(a.Address, "@") || strings.Contains(a.Address, "=?") {
			return nil, false
		}
		spec, ok := addrSpec(a.Address)
		if !ok {
			return nil, false
		}
		to = append(to, spec)
	}
	return to, true
}

// addrSpec is address (net/mail's unquoted local@domain) written as an
// RFC 5322 addr-spec, by net/mail's own quoting rule, when that parses
// back to the same address with no display name.
func addrSpec(address string) (string, bool) {
	spec := (&mail.Address{Address: address}).String()
	spec, ok := strings.CutPrefix(spec, "<")
	if !ok {
		return "", false
	}
	if spec, ok = strings.CutSuffix(spec, ">"); !ok {
		return "", false
	}
	back, err := mail.ParseAddress(spec)
	if err != nil || back.Name != "" || back.Address != address {
		return "", false
	}
	return spec, true
}

// validHost is a hostname a record key may be built from: no path
// separators, no traversal.
func validHost(h string) bool {
	return h != "" && len(h) <= 253 && !strings.ContainsAny(h, "/\\ \t\r\n") && !strings.Contains(h, "..")
}

// answer writes the mailer's answer as JSON.
func answer(w http.ResponseWriter, status int, ans mailsubmit.Answer, retryAfter string) {
	w.Header().Set("Content-Type", "application/json")
	if retryAfter != "" {
		w.Header().Set("Retry-After", retryAfter)
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ans)
}
