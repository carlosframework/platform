package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/rolloutwords"
)

// The deploy watch on a sign-in app (#852; sign-in gate spec
// docs/superpowers/specs/2026-12-07-signin-gate-design.md §7). A sign-in
// host's pass comes from its own door, signin-pass, which issues to people
// only; the legacy gate-pass door refuses a sign-in row with a 409 that an
// older CLI read as "gate open". A probe carrying the pass never takes it to
// another site: in header mode it stops at the first redirect and reads the
// version there, in path mode it follows only a redirect to the exact
// original https origin.

// gateDoor is which pass door, if any, the watch asks for a host.
type gateDoor int

const (
	doorNone     gateDoor = iota // open: no pass
	doorPassword                 // gate-pass, as before sign-in gates
	doorSignin                   // signin-pass
	doorPending                  // a sign-in change is pending: no door issues, the host is not watched
)

// gateDoorFor is the door for one record, from the console's view (Task
// 15's contract, §22 item 3). A pending change wins, by exact comparison,
// before anything else: neither door issues while one is pending (the
// legacy door refuses a protected row, the watch door a row not yet
// issuable), and a pending clear can show no gate at all, as the finisher
// removes the record's gate fields before it finishes the row (Astra T16
// R1 #2). signin_state is the app's, on every record, so every host of an
// app with a pending change is left out. Otherwise gate_kind picks, and an
// older console's gated with no gate_kind is a password gate, as before.
func gateDoorFor(r apiInstanceRecord) gateDoor {
	switch {
	case r.SigninState == "pending":
		return doorPending
	case r.GateKind == "" && (r.Gated == nil || !*r.Gated):
		return doorNone
	case r.GateKind == "signin":
		return doorSignin
	}
	return doorPassword
}

// signinPassConflict is the watch door's 409: the gate cannot issue, with
// the console's cause. Final for the watch, and never errGateOpen.
type signinPassConflict struct{ err error }

func (e *signinPassConflict) Error() string { return e.err.Error() }
func (e *signinPassConflict) Unwrap() error { return e.err }

// signinPassStarting is the watch door's 503 from a console still starting,
// which says when to ask again (Retry-After). Transient.
type signinPassStarting struct {
	err   error
	after time.Duration
}

func (e *signinPassStarting) Error() string { return e.err.Error() }
func (e *signinPassStarting) Unwrap() error { return e.err }

// signinPeopleOnly is the watch door's 403, carried inside a
// *gatePassRefused: the gate lets in people only, so this credential gets
// no pass.
type signinPeopleOnly struct{ err error }

func (e *signinPeopleOnly) Error() string { return e.err.Error() }
func (e *signinPeopleOnly) Unwrap() error { return e.err }

// instanceSigninPass asks the console for the watch pass for one sign-in
// host (handleAPISigninPass). The answer is the whole Cookie header value,
// __Host-carlos_signin=<P>. No console text survives into an error (ruling
// R21): each failure is its status's fixed reason. A 403 is a
// *gatePassRefused around *signinPeopleOnly, a 404 a *gatePassRefused, a
// 409 a *signinPassConflict, a 503 with Retry-After a *signinPassStarting,
// and anything else a *signinPassFailed, which the watch asks again.
func (s *apiSession) instanceSigninPass(ctx context.Context, a apiAcct, app, host string) (string, error) {
	status, hdr, body, err := s.sendJSONHeader(quietRequest(ctx), http.MethodPost, apiPath(a, app, "/instances/"+url.PathEscape(host)+"/signin-pass"), struct{}{}, nil)
	var moved *consoleMovedError
	var ue *url.Error
	switch {
	case errors.As(err, &moved), errors.As(err, &ue) && strings.Contains(ue.Err.Error(), "Location"):
		return "", &signinPassFailed{reasonConsoleRedirect}
	case err != nil:
		return "", &signinPassFailed{reasonConsoleUnreachable}
	case status == http.StatusOK:
	case status == http.StatusForbidden:
		return "", &gatePassRefused{&signinPeopleOnly{reasonPeopleOnly}}
	case status == http.StatusNotFound:
		return "", &gatePassRefused{reasonNoPass}
	case status == http.StatusConflict:
		return "", &signinPassConflict{reasonCannotIssue}
	case status == http.StatusServiceUnavailable && hdr.Get("Retry-After") != "":
		after := gatePassRetry
		if n, err := strconv.Atoi(hdr.Get("Retry-After")); err == nil && n > 0 {
			after = time.Duration(n) * time.Second
		}
		return "", &signinPassStarting{reasonStarting, after}
	case status == http.StatusServiceUnavailable:
		return "", &signinPassFailed{reasonConsoleUnavailable}
	case status/100 == 3:
		return "", &signinPassFailed{reasonConsoleRedirect}
	default:
		return "", &signinPassFailed{reasonConsoleOther}
	}
	var pass struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &pass); err != nil || pass.Name != gate.SigninCookieName {
		return "", &signinPassFailed{reasonConsoleUnreadable}
	}
	cookie, err := passCookie(pass.Name, pass.Value)
	if err != nil {
		return "", &signinPassFailed{reasonConsoleUnreadable}
	}
	return cookie, nil
}

// passCookie is the Cookie header for a pass the console gave, name=value,
// built only when the name is an RFC 6265 token and the value is non-empty
// cookie-octets (ruling R23). Anything else is reasonConsoleUnreadable, and
// http.Cookie.String, whose sanitizer logs the bytes it drops to the
// standard logger, is never called.
func passCookie(name, value string) (string, error) {
	token := func(r rune) bool {
		return r > 0x20 && r < 0x7f && !strings.ContainsRune(`()<>@,;:\"/[]?={}`, r)
	}
	octet := func(r rune) bool {
		return r == 0x21 || r >= 0x23 && r <= 0x2b || r >= 0x2d && r <= 0x3a || r >= 0x3c && r <= 0x5b || r >= 0x5d && r <= 0x7e
	}
	bad := func(ok func(rune) bool) func(rune) bool { return func(r rune) bool { return !ok(r) } }
	if name == "" || value == "" || strings.ContainsFunc(name, bad(token)) || strings.ContainsFunc(value, bad(octet)) {
		return "", reasonConsoleUnreadable
	}
	return name + "=" + value, nil
}

// quietRequestKey marks a request whose answer reaches the terminal only
// as a fixed reason (ruling R21, census finding 3): the watch door's pass
// request. sendJSONHeader makes no console-moved offer for it (a move is
// reasonConsoleRedirect), and planWarningTransport neither asks for plan
// warnings on it nor prints any it carries. Every other request keeps both.
type quietRequestKey struct{}

// quietRequest marks ctx's request quiet.
func quietRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, quietRequestKey{}, true)
}

// isQuietRequest reports whether ctx's request is marked quiet.
func isQuietRequest(ctx context.Context) bool {
	quiet, _ := ctx.Value(quietRequestKey{}).(bool)
	return quiet
}

// watchContext is the context every console request of a watch runs under
// (census round 2): quiet when any of its hosts has a sign-in gate, set or
// pending, so its instance-list polls and diagnostics, like its pass
// fetches, print nothing of the console's (no console-moved offer, no plan
// warning). A password-only or open watch keeps ctx as it is.
func watchContext(ctx context.Context, gated map[string]gateDoor) context.Context {
	if signinGated(gated) {
		return quietRequest(ctx)
	}
	return ctx
}

// signinGated reports whether any host of gated has a sign-in gate, set or
// pending.
func signinGated(gated map[string]gateDoor) bool {
	for _, door := range gated {
		if door == doorSignin || door == doorPending {
			return true
		}
	}
	return false
}

// signinPassFailed is any other failed fetch from the watch door, by its
// fixed reason. Transient: the watch asks again.
type signinPassFailed struct{ reason signinReason }

func (e *signinPassFailed) Error() string { return string(e.reason) }
func (e *signinPassFailed) Unwrap() error { return e.reason }

// watchPass fetches host's pass from the door door names.
func (s *apiSession) watchPass(ctx context.Context, a apiAcct, app string, door gateDoor, host string) (string, error) {
	if door == doorSignin {
		return s.instanceSigninPass(ctx, a, app, host)
	}
	return s.instanceGatePass(ctx, a, app, host)
}

// watchPassFetcher is the static watch's pass fetcher for recs' hosts,
// moved out of runDeploy (it was an inline closure over instanceGatePass)
// and now choosing the door per host. Each fetch runs under the context it
// is given, which gatePasses bounds by the watch's deadline.
func (s *apiSession) watchPassFetcher(a apiAcct, app string, recs []apiInstanceRecord) func(ctx context.Context, host string) (string, error) {
	doors := gatedHosts(recs)
	return func(ctx context.Context, host string) (string, error) {
		return s.watchPass(ctx, a, app, doors[host], host)
	}
}

// What the watch says about a sign-in host (ruling R21: fixed reasons
// only). Every line is one of signinLines, and its only values are the
// host as shown, the version and channel this deploy names, an HTTP status
// number, and a signinReason. No console text, URL, path, header, body or
// error text is ever one of them.
const (
	signinWatchPassLine     = "%s has a sign-in gate. the watch checks the version with a 15-minute pass from the console\n"                                                                                      // copy: watch.signin.pass
	signinWatchServiceLine  = "%s has a sign-in gate, which lets in people only, so a deploy credential cannot watch it\n  %s is on %s. its version can't be checked from outside, so this host is not watched\n" // copy: watch.signin.service
	signinWatchPendingLine  = "%s: the sign-in gate is still switching; this host is not watched\n"                                                                                                               // copy: watch.signin.pending
	signinWatchRefusedLine  = "%s has a sign-in gate and the console could not give the watch a pass: %s\n  %s is on %s. its version can't be checked from outside, so this host is not watched\n"                // copy: watch.signin.refused
	signinWatchStartingLine = "the console is starting, so the sign-in pass for %s is not ready yet. asking again in a minute\n"                                                                                  // copy: watch.signin.starting
	signinWatchRedirectDiag = "%s redirected to %s. the watch does not take its sign-in pass to another site, so the version could not be read there"                                                             // copy: watch.signin.redirect
	signinWatchRetryLine    = "%s has a sign-in gate and the console could not give the watch a pass: %s\n  watching it anyway, and asking again for the pass until the watch times out\n"                        // copy: NEW (the transient case beside watch.signin.refused)
	signinWatchNoPassDiag   = "a sign-in gate is set on this host and the console could not give the watch a pass: %s"                                                                                            // copy: NEW (as the password gate's diagnosis)
	signinWatchProbeUnread  = "the probe answered, but its answer could not be read"                                                                                                                              // copy: NEW
	signinWatchProbeStatus  = "the probe returned HTTP %d"                                                                                                                                                        // copy: NEW
	signinWatchProbeWaiting = "the probe does not report %s yet"                                                                                                                                                  // copy: NEW
	signinWatchBareRedirect = "the probe redirected (HTTP %d) and gave no version header"                                                                                                                         // copy: NEW
	signinWatchOtherBuild   = "serving another build, waiting for %s"                                                                                                                                             // copy: NEW (as "still serving <version>", which names the header)
	signinWatchAppFailing   = "serving %s but HTTP %d — the app is failing"                                                                                                                                       // as checkTarget's
	signinWatchNotServing   = "not serving (HTTP %d) — instance failing to wake, or route not live yet"                                                                                                           // as checkTarget's
	signinWatchNoHeader     = "no X-Carlos-Version header (edge predates this feature — the hourly pass will adopt it)"                                                                                           // as checkTarget's
	signinWatchBoxOther     = "its box has another build installed, not this build"                                                                                                                               // copy: NEW (as watchPendingOther, which names the build)
	signinWatchBoxCannot    = "its box cannot follow this build yet"                                                                                                                                              // copy: NEW (as rolloutwords.Unavailable, which may name the box's code)
	signinOtherSite         = "another site"                                                                                                                                                                      // copy: NEW (watch.signin.redirect's {location}: never the URL)
	watchRedirectFailed     = "could not follow the redirect"                                                                                                                                                     // copy: NEW (Astra T16 R1 #1: names no URL)
	signinWatchFailedOther  = "it failed on its box"                                                                                                                                                              // copy: NEW (as rolloutwords' "it failed (%s)", which carries the box's word)
	signinWatchHeldTail     = "stayed on its last good build because %s failed on this box"                                                                                                                       // copy: NEW (as watchHeldTail, which names the build the box reports)
)

// signinReason is a fixed reason, one of signinReasons: the only kind of
// cause a sign-in line carries. It is an error, so the pass errors wrap it
// and signinRedact finds it.
type signinReason string

func (r signinReason) Error() string { return string(r) }

const (
	reasonPeopleOnly         signinReason = "the console gives sign-in passes to people only"          // copy: NEW (403)
	reasonNoPass             signinReason = "the console has no sign-in pass for this host"            // copy: NEW (404)
	reasonCannotIssue        signinReason = "the sign-in gate cannot issue a pass now"                 // copy: NEW (409)
	reasonStarting           signinReason = "the console is starting"                                  // copy: NEW (503 with Retry-After)
	reasonConsoleUnavailable signinReason = "the console could not check the sign-in gate"             // copy: NEW (503)
	reasonConsoleOther       signinReason = "the console could not give a pass"                        // copy: NEW (any other status, or none fetched)
	reasonConsoleRedirect    signinReason = "the console answered with a redirect"                     // copy: NEW
	reasonConsoleUnreachable signinReason = "the console could not be reached"                         // copy: NEW
	reasonConsoleUnreadable  signinReason = "the console's answer could not be read"                   // copy: NEW
	reasonRedirectFailed     signinReason = watchRedirectFailed                                        // copy: NEW (above)
	reasonTimedOut           signinReason = "unreachable: the request timed out"                       // copy: NEW
	reasonNoName             signinReason = "unreachable: the host name did not resolve"               // copy: NEW
	reasonBadCertificate     signinReason = "unreachable: the host's TLS certificate was not accepted" // copy: NEW
	reasonConnectionFailed   signinReason = "unreachable: the connection failed"                       // copy: NEW
	reasonRequestFailed      signinReason = "unreachable: the request failed"                          // copy: NEW
	reasonConsoleError       signinReason = "the console answered with an error"                       // copy: NEW (the instance list's refusal)
)

// signinReasons is the closed set of fixed reasons, and signinLines every
// line a sign-in host can be given (each a format over the host, version,
// channel, a status number and a signinReason). The tests hold the watch's
// output to them.
var (
	signinReasons = []signinReason{reasonPeopleOnly, reasonNoPass, reasonCannotIssue, reasonStarting,
		reasonConsoleUnavailable, reasonConsoleOther, reasonConsoleRedirect, reasonConsoleUnreachable,
		reasonConsoleUnreadable, reasonRedirectFailed, reasonTimedOut, reasonNoName, reasonBadCertificate,
		reasonConnectionFailed, reasonRequestFailed, reasonConsoleError}
	signinLines = []string{signinWatchPassLine, signinWatchServiceLine, signinWatchPendingLine,
		signinWatchRefusedLine, signinWatchStartingLine, signinWatchRedirectDiag, signinWatchRetryLine,
		signinWatchNoPassDiag, signinWatchProbeUnread, signinWatchProbeStatus, signinWatchProbeWaiting,
		signinWatchBareRedirect, signinWatchOtherBuild, signinWatchAppFailing, signinWatchNotServing,
		signinWatchNoHeader, signinWatchBoxOther, signinWatchBoxCannot, signinWatchFailedOther,
		signinWatchHeldTail, "%s"}
)

// signinRedact maps a failure to its fixed reason (ruling R21): a pass
// error to the reason its status gave it, a poll's request error to a fixed
// reason by kind, and anything else to reasonRequestFailed. It never reads
// an error's text into its answer.
func signinRedact(err error) signinReason {
	var r signinReason
	var ue *url.Error
	var ne net.Error
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var op *net.OpError
	switch {
	case errors.As(err, &r):
		return r
	case !errors.As(err, &ue):
		return reasonRequestFailed
	case strings.Contains(ue.Err.Error(), "Location"):
		return reasonRedirectFailed
	case errors.As(ue.Err, &ne) && ne.Timeout():
		return reasonTimedOut
	case errors.As(ue.Err, &dns):
		return reasonNoName
	case errors.As(ue.Err, &cert):
		return reasonBadCertificate
	case errors.As(ue.Err, &op):
		return reasonConnectionFailed
	}
	return reasonRequestFailed
}

// signinListReason is the fixed reason a rollout watch with a sign-in
// target gives for an instance list that never answered (census finding 3):
// never the console's error text.
func signinListReason(err error) signinReason {
	var moved *consoleMovedError
	var refused *listStatusError
	var ue *url.Error
	switch {
	case errors.As(err, &moved):
		return reasonConsoleRedirect
	case errors.As(err, &refused):
		return reasonConsoleError
	case errors.As(err, &ue):
		return reasonConsoleUnreachable
	}
	return reasonConsoleUnreadable
}

// signinFailedReason is why a sign-in host's build failed: a word this
// binary knows, in its approved wording, else signinWatchFailedOther,
// never the box's own word (census finding 3).
func signinFailedReason(word string) string {
	if rolloutwords.Known(word) {
		return rolloutwords.Reason(word)
	}
	return signinWatchFailedOther
}

// signinDropLine is the reviewed line for a sign-in host the console will
// not give a pass to: people only (403), or refused (404, 409) with that
// status's fixed reason.
func signinDropLine(shown string, err error, ver, channel string) string {
	var people *signinPeopleOnly
	if errors.As(err, &people) {
		return fmt.Sprintf(signinWatchServiceLine, shown, ver, channel)
	}
	return fmt.Sprintf(signinWatchRefusedLine, shown, signinRedact(err), ver, channel)
}

// terminalPassErr reports whether err leaves no way to a pass: a refusal
// or a sign-in 409.
func terminalPassErr(err error) bool {
	var refused *gatePassRefused
	var conflict *signinPassConflict
	return errors.As(err, &refused) || errors.As(err, &conflict)
}

// watchRequestError is a failed poll of a host that is not a sign-in host,
// as the watch reports it, never with a URL: the request's own URL carries
// the cache-buster, and Go's error for a malformed Location quotes it whole
// (Astra T16 R1 #1). A failure on a redirect hop, or in reading one, is the
// fixed reason; any other keeps the "unreachable:" class
// (isConnectionClassFailure) with the cause alone.
func watchRequestError(reqURL string, err error) string {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return "unreachable: " + err.Error()
	}
	// The hop limit is a redirect failure whatever URL it stopped at: a
	// redirect back to the very URL asked, cache-buster and all, stops
	// with ue.URL equal to reqURL.
	if errors.Is(err, errWatchHopLimit) || ue.URL != reqURL || strings.Contains(ue.Err.Error(), "Location") {
		return watchRedirectFailed
	}
	return "unreachable: " + ue.Err.Error()
}

// dropPendingTargets leaves out every target whose sign-in change is
// pending, with the reviewed line for each.
func dropPendingTargets(w io.Writer, targets []watchTarget, gated map[string]gateDoor) []watchTarget {
	out := make([]watchTarget, 0, len(targets))
	for _, t := range targets {
		if gated[t.Host] == doorPending {
			mutedf(w, signinWatchPendingLine, t.shown())
			continue
		}
		out = append(out, t)
	}
	return out
}

// passSigninTarget is passGatedTargets for one sign-in host: its first
// fetch, through passes so a transient failure is asked again each sweep
// of watchVersion (until its deadline), and the line for what came back.
// ok is false when the host is not watched.
func passSigninTarget(w io.Writer, t watchTarget, passes *gatePasses, ver, channel string) (watchTarget, bool) {
	_, err := passes.passState(t.Host)
	var starting *signinPassStarting
	switch {
	case err == nil:
		mutedf(w, signinWatchPassLine, t.shown())
	case terminalPassErr(err):
		mutedf(w, "%s", signinDropLine(t.shown(), err, ver, channel))
		return t, false
	case errors.As(err, &starting):
		mutedf(w, signinWatchStartingLine, t.shown())
	default:
		mutedf(w, signinWatchRetryLine, t.shown(), signinRedact(err))
	}
	return passes.apply(t), true
}

// newWatchClient is the watch's HTTP client, for both watches. Transport is
// left nil, so it is http.DefaultTransport, the transport the console
// client's planWarningTransport wraps too. A request for a sign-in target
// (signinProbe) gets the sign-in redirect rule, a request for any other
// target (watchProbe) the plain one; an unmarked request keeps Go's default.
func newWatchClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second, CheckRedirect: watchRedirect}
}

// signinProbeKey marks a sign-in target's poll; its value is true in header
// mode.
type signinProbeKey struct{}

// signinProbe is req marked as a sign-in target's poll.
func signinProbe(req *http.Request, t watchTarget) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), signinProbeKey{}, t.Probe == ""))
}

// errWatchHopLimit is watchRedirect's refusal of an eleventh hop.
var errWatchHopLimit = errors.New("stopped after 10 redirects")

// watchProbeKey marks a poll of a target that is not a sign-in host; its
// value is true in header mode.
type watchProbeKey struct{}

// watchProbe is req marked as the poll of a target that is not a sign-in
// host.
func watchProbe(req *http.Request, t watchTarget) *http.Request {
	return req.WithContext(context.WithValue(req.Context(), watchProbeKey{}, t.Probe == ""))
}

// watchRedirect is the watch client's redirect rule. A sign-in poll in
// header mode always stops at the first redirect; in path mode it follows
// only a redirect to the exact original https origin. Any other poll does
// the same with its own origin, whatever the scheme: in header mode the
// version is the first answer's, a redirect included, since following one
// reads whatever site it points at (a redirect-only static site sending
// every path to another CARLOS app timed its deploy out on that app's
// version, #2012); in path mode it follows only redirects on the host it
// asked, and a loop on that host is an error at the hop limit, never the
// last redirect handed back (its body quotes the URL it points at, query
// and all, and the probe leg would print it). An unmarked request is Go's
// default (at most 10).
func watchRedirect(req *http.Request, via []*http.Request) error {
	ctx := req.Context()
	header, signin := ctx.Value(signinProbeKey{}).(bool)
	plainHeader, plain := ctx.Value(watchProbeKey{}).(bool)
	switch {
	case signin && (header || len(via) >= 10 || !sameHTTPSOrigin(req.URL, via[0].URL)):
		return http.ErrUseLastResponse
	case plain && (plainHeader || !sameOrigin(req.URL, via[0].URL)):
		return http.ErrUseLastResponse
	case len(via) >= 10:
		return errWatchHopLimit
	}
	return nil
}

// sameOrigin reports whether a and b have the same scheme, host name and
// port: case-insensitive, and with a missing port read as the scheme's
// default, so HOST.test and host.test:443 on https are one site.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) &&
		effectivePort(a) == effectivePort(b)
}

// effectivePort is u's port, or its scheme's default when it names none.
func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// sameHTTPSOrigin reports whether a and b are both https and on exactly the
// same host and port.
func sameHTTPSOrigin(a, b *url.URL) bool {
	return a.Scheme == "https" && b.Scheme == "https" && a.Host == b.Host
}

// checkSigninTarget is checkTarget for a sign-in target: one poll, under
// the sign-in redirect rule (watchRedirect). Its diagnosis is one of
// signinLines over this deploy's version, a status number or a fixed reason
// (ruling R21); it reads a body only to find the version in it.
func checkSigninTarget(client *http.Client, t watchTarget, ver string, n int64) (live bool, diag string) {
	if t.Cookie == "" {
		// No pass, no poll: the gate would only send it to sign in.
		reason := signinReason(t.PassErr)
		if !slices.Contains(signinReasons, reason) {
			reason = reasonConsoleOther
		}
		return false, fmt.Sprintf(signinWatchNoPassDiag, reason)
	}
	path := "/"
	if t.Probe != "" {
		path = t.Probe
	}
	reqURL := fmt.Sprintf("%s%s?carlos-deploy-probe=%d", t.Origin, path, n)
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return false, string(reasonRequestFailed)
	}
	req = signinProbe(req, t)
	req.Header.Set("Cookie", t.Cookie)
	resp, err := client.Do(req)
	if err != nil {
		// A failure on a later hop is a redirect that could not be followed.
		if ue := (*url.Error)(nil); errors.As(err, &ue) && ue.URL != reqURL {
			return false, string(reasonRedirectFailed)
		}
		return false, string(signinRedact(err))
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4096))
	got := resp.Header.Get("X-Carlos-Version")
	if resp.StatusCode/100 == 3 {
		// Header mode reads the version on the redirect itself (§7).
		if t.Probe == "" && got == ver {
			return true, ""
		}
		loc, lerr := resp.Location()
		switch {
		case lerr != nil:
			return false, string(reasonRedirectFailed)
		case !sameHTTPSOrigin(loc, resp.Request.URL):
			return false, fmt.Sprintf(signinWatchRedirectDiag, t.shown(), signinOtherSite)
		case t.Probe != "":
			// Path mode stops at a same-origin redirect only at the hop limit.
			return false, string(reasonRedirectFailed)
		case got == "":
			return false, fmt.Sprintf(signinWatchBareRedirect, resp.StatusCode)
		}
		return false, fmt.Sprintf(signinWatchOtherBuild, ver)
	}
	if t.Probe != "" {
		switch {
		case rerr != nil:
			return false, signinWatchProbeUnread
		case resp.StatusCode/100 != 2:
			return false, fmt.Sprintf(signinWatchProbeStatus, resp.StatusCode)
		case slices.Contains(strings.Fields(string(body)), ver):
			return true, ""
		}
		return false, fmt.Sprintf(signinWatchProbeWaiting, ver)
	}
	switch {
	case got == ver && resp.StatusCode/100 == 2:
		return true, ""
	case got == ver:
		return false, fmt.Sprintf(signinWatchAppFailing, ver, resp.StatusCode)
	case got == "" && resp.StatusCode/100 != 2:
		return false, fmt.Sprintf(signinWatchNotServing, resp.StatusCode)
	case got == "":
		return false, signinWatchNoHeader
	}
	return false, fmt.Sprintf(signinWatchOtherBuild, ver)
}
