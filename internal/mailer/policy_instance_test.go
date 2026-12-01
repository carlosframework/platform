package mailer

import (
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mailsubmit"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
)

const tHostB = "b.docs.example.com"

// perInstanceApp is the app sender as SetPerInstance leaves it: switched,
// per-instance, the fail-closed per-instance pause, and an account tenant.
func perInstanceApp() map[string]any {
	s := defaultSender()
	s["per_instance"] = true
	s["pause"] = map[string]any{"kind": mailwire.PauseKindPerInstance, "at": "2026-11-13T00:00:00Z"}
	s["tenant_arn"] = "arn:aws:ses:eu-west-1:1:tenant/carlos-" + tAcct + "/x"
	return s
}

func instanceSender(host string, addrs ...string) map[string]any {
	return map[string]any{
		"id": provision.InstanceID(host), "scope": mailwire.ScopeInstance, "host": host,
		"grant": map[string]any{"domains": []string{}, "daily_cap": 3, "addresses": addrs},
	}
}

func perInstanceHarness(t *testing.T, extra ...harnessOpt) *harness {
	t.Helper()
	opts := append([]harnessOpt{func(c *harnessCfg) { c.sender = perInstanceApp() }}, extra...)
	h := newHarness(t, opts...)
	recB := defaultRecord()
	recB.Host, recB.Slug = tHostB, "b"
	putJSON(t, h.store, provision.RecordKey(tAcct, tApp, tHostB), recB)
	putJSON(t, h.store, mailwire.SenderKey(tAcct, tApp, provision.InstanceID(tHost)), instanceSender(tHost, "paul@"+tDomain))
	putJSON(t, h.store, mailwire.SenderKey(tAcct, tApp, provision.InstanceID(tHostB)), instanceSender(tHostB, "dana@"+tDomain))
	return h
}

func fromAs(addr string) func(*mailsubmit.SendRequest) {
	return func(r *mailsubmit.SendRequest) { r.From, r.Raw = addr, []byte(message(addr)) }
}

func TestAdmitPerInstanceChoosesRouteSender(t *testing.T) {
	h := perInstanceHarness(t)
	got := h.send(h.request(func(r *mailsubmit.SendRequest) {
		r.From = "PAUL@" + tDomain
		r.Raw = []byte("From: \"Paul\" <PAUL@DOCS.EXAMPLE.COM>\r\nTo: x@example.org\r\nSubject: hi\r\n\r\nbody\r\n")
	}))
	if got.status != http.StatusOK {
		t.Fatalf("send as A's own address: %d %+v", got.status, got.ans)
	}
	in := h.ses.last()
	var tag string
	for _, mt := range in.EmailTags {
		if *mt.Name == mailwire.TagSender {
			tag = *mt.Value
		}
	}
	if tag != mailwire.SenderTag(provision.InstanceID(tHost)) {
		t.Errorf("sender tag %q", tag)
	}
	if in.TenantName == nil || *in.TenantName != mailwire.TenantName(tAcct) {
		t.Errorf("tenant %v, want the app's account tenant", in.TenantName)
	}
	if n := h.m.counter.Count(tAcct+"/"+tApp+"/"+provision.InstanceID(tHost), Day(h.now)); n != 1 {
		t.Errorf("A's counter = %d, want 1", n)
	}
}

func TestAdmitPerInstanceNoFallback(t *testing.T) {
	removing := instanceSender(tHost, "paul@"+tDomain)
	removing["removing"] = "2026-11-13T00:00:00Z"
	wrongHost := instanceSender(tHost, "paul@"+tDomain)
	wrongHost["host"] = tHostB
	noScope := instanceSender(tHost, "paul@"+tDomain)
	delete(noScope, "scope")
	for name, rec := range map[string]map[string]any{"removing": removing, "host mismatch": wrongHost, "no scope": noScope, "absent": nil} {
		h := perInstanceHarness(t)
		key := mailwire.SenderKey(tAcct, tApp, provision.InstanceID(tHost))
		if rec == nil {
			if err := h.store.Delete(t.Context(), key); err != nil {
				t.Fatal(err)
			}
		} else {
			putJSON(t, h.store, key, rec)
		}
		h.want(h.send(h.request(fromAs("paul@"+tDomain))), http.StatusForbidden, mailsubmit.CodeNoSender)
		// Not even the app's own declared From goes out as the app sender.
		h.want(h.send(h.request()), http.StatusForbidden, mailsubmit.CodeNoSender)
		if h.ses.n() != 0 {
			t.Fatalf("%s: SES was called", name)
		}
	}
}

func TestAdmitInstanceFromRules(t *testing.T) {
	h := perInstanceHarness(t)
	h.want(h.send(h.request(fromAs("someone@"+tDomain))), http.StatusForbidden, mailsubmit.CodeFromNotAllowed)
	h.want(h.send(h.request(fromAs("dana@"+tDomain))), http.StatusForbidden, mailsubmit.CodeFromNotAllowed) // B's address
	h.want(h.send(h.request()), http.StatusForbidden, mailsubmit.CodeFromNotAllowed)                        // the app's From
	// The app's domain loses verification after the grant.
	d := defaultDomain()
	d["regions"] = map[string]any{tRegion: map[string]any{"identity_arn": "arn:x", "config_set": "carlos-" + tAcct, "status": "pending"}}
	putJSON(t, h.store, mailwire.DomainKey(tAcct, tDomain), d)
	h.now = h.now.Add(time.Minute) // past the domain cache
	h.want(h.send(h.request(fromAs("paul@"+tDomain))), http.StatusForbidden, mailsubmit.CodeFromNotAllowed)
	if h.ses.n() != 0 {
		t.Fatal("SES was called")
	}
}

func TestAdmitInstancePauses(t *testing.T) {
	h := perInstanceHarness(t)
	paused := instanceSender(tHost, "paul@"+tDomain)
	paused["pause"] = map[string]any{"kind": mailwire.PauseKindRate, "at": "2026-11-13T00:00:00Z"}
	putJSON(t, h.store, mailwire.SenderKey(tAcct, tApp, provision.InstanceID(tHost)), paused)
	h.want(h.send(h.request(fromAs("paul@"+tDomain))), http.StatusTooManyRequests, mailsubmit.CodePaused)

	h2 := perInstanceHarness(t)
	app := perInstanceApp()
	app["instances_pause"] = map[string]any{"kind": mailwire.PauseKindPlan, "at": "2026-11-13T00:00:00Z"}
	putJSON(t, h2.store, mailwire.SenderKey(tAcct, tApp, mailwire.SenderAppID), app)
	h2.want(h2.send(h2.request(fromAs("paul@"+tDomain))), http.StatusTooManyRequests, mailsubmit.CodePaused)

	// The app sender's own per-instance pause is not read for an instance:
	// the default per-instance harness sends.
	h3 := perInstanceHarness(t)
	if got := h3.send(h3.request(fromAs("paul@" + tDomain))); got.status != http.StatusOK {
		t.Fatalf("per-instance pause read for an instance: %d %+v", got.status, got.ans)
	}
}

func TestAdmitRateAndCapPerInstance(t *testing.T) {
	h := perInstanceHarness(t)
	reqB := func(r *mailsubmit.SendRequest) { r.Host = tHostB; fromAs("dana@" + tDomain)(r) }
	for i := 0; i < 3; i++ { // A's cap is 3
		if got := h.send(h.request(fromAs("paul@" + tDomain))); got.status != http.StatusOK {
			t.Fatalf("A send %d: %d %+v", i, got.status, got.ans)
		}
	}
	h.want(h.send(h.request(fromAs("paul@"+tDomain))), http.StatusTooManyRequests, mailsubmit.CodeCapReached)
	if got := h.send(h.request(reqB)); got.status != http.StatusOK {
		t.Fatalf("B blocked by A's cap: %d %+v", got.status, got.ans)
	}
	// Rate: drain A's bucket (Burst) on a fresh harness with a high cap.
	h2 := perInstanceHarness(t)
	big := instanceSender(tHost, "paul@"+tDomain)
	big["grant"].(map[string]any)["daily_cap"] = 1000
	putJSON(t, h2.store, mailwire.SenderKey(tAcct, tApp, provision.InstanceID(tHost)), big)
	for i := 0; i < Burst; i++ {
		if got := h2.send(h2.request(fromAs("paul@" + tDomain))); got.status != http.StatusOK {
			t.Fatalf("A burst %d: %d %+v", i, got.status, got.ans)
		}
	}
	h2.want(h2.send(h2.request(fromAs("paul@"+tDomain))), http.StatusTooManyRequests, mailsubmit.CodeRate)
	if got := h2.send(h2.request(reqB)); got.status != http.StatusOK {
		t.Fatalf("B rate-limited by A: %d %+v", got.status, got.ans)
	}
}

// Decision 2's fail-closed property: today's admit order (read the app
// sender, then its pause) refuses the app sender per-instance mode writes,
// so a mailer that predates instance senders never sends as the app sender.
// (internal/mail pins that SetPerInstance writes exactly this shape.)
func TestPreInstanceAdmitFailsClosed(t *testing.T) {
	h := perInstanceHarness(t)
	app, err := h.m.sender(t.Context(), tAcct, tApp, h.now)
	if err != nil || app == nil {
		t.Fatal(err)
	}
	// admitPreInstance: steps 2-3 as they were before this design.
	admitPreInstance := func() string {
		if app.Submission == nil || !app.Submission.On {
			return mailsubmit.CodeSubmissionOff
		}
		if app.EffectivePause() != nil {
			return mailsubmit.CodePaused
		}
		return ""
	}
	if got := admitPreInstance(); got != mailsubmit.CodePaused {
		t.Fatalf("a pre-instance mailer would answer %q, want PAUSED", got)
	}
}
