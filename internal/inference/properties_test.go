package inference

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// ---- §17 properties: concurrent holds ----
//
// §17's kill property ("a kill between hold and settle charges the hold
// at restart once the first byte had arrived, and never leaks") is Task
// 13's TestKillBetweenHoldAndSettle, on killServer; the day-object one is
// plan 5's.

// The property runs: each sends propRequests requests at once, the
// account's default in-flight cap, so all of them may be in flight
// together.
const propRequests = DefaultAccountInflight

var propSeeds = []uint64{1, 2, 3, 4}

// The property aliases. The input cap is small and the output large, so
// a request's hold dwarfs §8.3's per-request bound: an admission that
// ignored the balance or the cap would overdraw far past the bound.
const (
	propInputCap  = 500  // tokens: bodies of at most 2000 bytes
	propMaxTokens = 4000 // every request asks for this; the fake completes all of it
	propMinBody   = 200
	trueRatio     = 0.5 // §8.3: bytes/4 under-estimates by up to twofold
)

// perRequestBound is §8.3's per-request bound, input_cap x (true_ratio /
// 0.25 - 1) x input_price, for an input price per 1M tokens, rounded up.
func perRequestBound(inputCap int64, inputPrice Micro, ratio float64) Micro {
	return Micro(math.Ceil(float64(inputCap) * (ratio/0.25 - 1) * float64(inputPrice) / 1e6))
}

// propReq is one planned request: its alias (and so its own fake), body
// and estimate, and the figures its fake answers with. A drain request is
// a stream whose client leaves after the first chunk while its vendor is
// held, so it keeps its hold while it no longer has a grant slot.
type propReq struct {
	alias  string
	body   string
	est    int64
	stream bool
	drain  bool
	usage  wire.Usage
}

// holdAmount is the request's hold at the property aliases' price.
func (p propReq) holdAmount() Micro { return holdOf(len(p.body), propMaxTokens) }

// propResult is what one request's client saw.
type propResult struct {
	status  int
	code    string
	drained bool // a drain request that got its 200 and left
}

// propServer is a relay server where every planned request has its own
// alias on its own fake, so each fake's script is that request's whatever
// the order the requests arrive in.
type propServer struct {
	*relayServer
	fakes []*vendortest.Fake
}

func propAlias(i int) string { return fmt.Sprintf("p%02d", i) }

func newPropServer(t *testing.T, credit Micro) *propServer {
	t.Helper()
	fakes := make([]*vendortest.Fake, propRequests)
	for i := range fakes {
		fakes[i] = vendortest.New(t)
	}
	rs := serveRelay(t, vendortest.New(t), relayConfig(func(c *Config) {
		for i, f := range fakes {
			c.Vendors[fmt.Sprintf("v%02d", i)] = f.Vendor(wire.Caps{})
		}
	}))
	for i := range fakes {
		al := Alias{Name: propAlias(i), Vendor: fmt.Sprintf("v%02d", i), Model: "vendor-model-1",
			InputCap: propInputCap, MaxTokensDefault: propMaxTokens, MaxTokensCap: propMaxTokens}
		rs.auth.SetAlias(al, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	}
	rs.setCurrency("acme", "eur")
	rs.credit("acme", "eur", credit)
	rs.key = rs.addApp("acme", "shop")
	return &propServer{relayServer: rs, fakes: fakes}
}

// planProps draws the requests: random body sizes up to the input cap,
// streaming or not, and the fake's prompt tokens between the bytes/4
// estimate and twice it (half the time exactly twice), with the whole
// of max_tokens completed, so every charge is at least its hold. With
// drains, about a quarter are drain requests.
func planProps(t *testing.T, r *rand.Rand, drains bool) []propReq {
	t.Helper()
	plan := make([]propReq, propRequests)
	for i := range plan {
		p := propReq{alias: propAlias(i), stream: r.IntN(2) == 0, drain: drains && r.IntN(4) == 0}
		if p.drain {
			p.stream = true
		}
		extra := ""
		if p.stream {
			extra = `"stream":true,"stream_options":{"include_usage":true}`
		}
		n := propMinBody + r.IntN(4*propInputCap-propMinBody+1)
		p.body = padTo(t, chatBody(p.alias, extra), n)
		p.est = estimateTokens(n)
		prompt := p.est + r.Int64N(p.est+1)
		if r.IntN(2) == 0 {
			prompt = 2 * p.est
		}
		p.usage = wire.Usage{Prompt: prompt, Completion: propMaxTokens, Reasoning: r.Int64N(propMaxTokens + 1)}
		plan[i] = p
	}
	return plan
}

// run scripts each fake, sends every request at once with bearer, and,
// once every client is done, lets the held drain requests' vendors go.
func (ps *propServer) run(t *testing.T, plan []propReq, bearer string) []propResult {
	t.Helper()
	rel := make(chan struct{})
	for i, p := range plan {
		s := vendortest.Script{NonStream: !p.stream, Usage: &p.usage}
		if p.drain {
			s.Gate, s.Release = 1, rel
		}
		ps.fakes[i].Push(s)
	}
	results := make([]propResult, len(plan))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, p := range plan {
		wg.Go(func() {
			<-start
			results[i] = ps.send(t, bearer, p)
		})
	}
	close(start)
	wg.Wait()
	close(rel)
	return results
}

// maxAttempts bounds a client's retries of a 429.
const maxAttempts = 10_000

// send is one client: a whole request, or a drain request's stream read
// to its first chunk and then abandoned. A 429 is retried at once, as an
// SDK would (after its backoff), so every request passes the slot checks
// in the end and is either admitted or refused for money.
func (ps *propServer) send(t *testing.T, bearer string, p propReq) propResult {
	for range maxAttempts {
		if r := ps.attempt(t, bearer, p); r.status != http.StatusTooManyRequests {
			return r
		}
	}
	t.Errorf("%s: still 429 after %d attempts", p.alias, maxAttempts)
	return propResult{}
}

func (ps *propServer) attempt(t *testing.T, bearer string, p propReq) propResult {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if !p.drain {
		r := newClient().send(ctx, ps.url, bearer, strings.NewReader(p.body), nil)
		if r.err != nil {
			t.Errorf("%s: %v", p.alias, r.err)
		}
		return propResult{status: r.status, code: errorCode(r.body)}
	}
	sr := newClient().open(ctx, ps.url, bearer, p.body)
	if sr.err != nil {
		t.Errorf("%s: %v", p.alias, sr.err)
		return propResult{}
	}
	defer sr.body.Close()
	if sr.status != http.StatusOK {
		b, _ := io.ReadAll(sr.body)
		return propResult{status: sr.status, code: errorCode(b)}
	}
	if _, err := sr.sr.Next(); err != nil {
		t.Errorf("%s: the first chunk: %v", p.alias, err)
	}
	return propResult{status: http.StatusOK, drained: true}
}

// errorCode is an error envelope's code, "" for anything else.
func errorCode(body []byte) string {
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &env)
	return env.Error.Code
}

// tally checks every result is a 200 or one of the refusals allowed, and
// counts them by code ("ok" for a 200) and the drained 200s.
func tally(t *testing.T, results []propResult, allowed map[string]int) (map[string]int, int) {
	t.Helper()
	counts, drained := map[string]int{}, 0
	for _, r := range results {
		code := r.code
		if r.status == http.StatusOK {
			code = "ok"
		}
		if st, ok := allowed[code]; !ok || st != r.status {
			t.Fatalf("a client got %d %q; allowed %v", r.status, r.code, allowed)
		}
		counts[code]++
		if r.drained {
			drained++
		}
	}
	return counts, drained
}

// wantCharge is the request's charge on its scripted figures at the
// property aliases' price, worked out here rather than read back: 2 micro
// per prompt token (none cached) and 4 per completion token, uncapped by
// the hold (F12).
func (p propReq) wantCharge() Micro { return Micro(2*p.usage.Prompt + 4*p.usage.Completion) }

// wantSettledAll matches each settlement to its planned request by alias
// (one alias per request) and checks that exactly the 200s settled, each
// once, usage on its scripted figures, at its own hold, charging exactly
// wantCharge, within the per-request bound of its hold. It returns the
// expected charges' sum and estimate errors' sum (each charge less its
// hold), both from the plan, and fails unless some charge ran past its
// hold, so an F12 cap at the hold cannot pass unseen.
func wantSettledAll(t *testing.T, rs *relayServer, plan []propReq, results []propResult, bound Micro) (charged, overdraw Micro) {
	t.Helper()
	byAlias := map[string]int{}
	for i, p := range plan {
		byAlias[p.alias] = i
	}
	seen := map[int]bool{}
	past := 0
	for id, st := range rs.settlements() {
		i, ok := byAlias[st.Alias]
		if !ok || seen[i] {
			t.Fatalf("%s settled on alias %q: not a planned request, or its second settlement", id, st.Alias)
		}
		seen[i] = true
		p := plan[i]
		if results[i].status != http.StatusOK {
			t.Fatalf("%s (%s) settled but its client got %d", id, p.alias, results[i].status)
		}
		want := store.Usage{Input: p.usage.Prompt, Output: p.usage.Completion, Reasoning: p.usage.Reasoning}
		if st.Reason != store.ReasonUsage || st.Usage != want {
			t.Fatalf("%s (%s) settled %s on %+v, want usage on the scripted %+v", id, p.alias, st.Reason, st.Usage, want)
		}
		if st.Hold != p.holdAmount() || st.Charge != p.wantCharge() {
			t.Fatalf("%s (%s) hold %d charge %d, want hold %d and the uncapped charge %d",
				id, p.alias, st.Hold, st.Charge, p.holdAmount(), p.wantCharge())
		}
		over := p.wantCharge() - p.holdAmount()
		if over > bound {
			t.Fatalf("%s (%s) charged %d over its hold %d, past the per-request bound %d", id, p.alias, over, st.Hold, bound)
		}
		if over > 0 {
			past++
		}
		charged += p.wantCharge()
		overdraw += over
	}
	for i, r := range results {
		if r.status == http.StatusOK && !seen[i] {
			t.Fatalf("%s got 200 and has no settlement", plan[i].alias)
		}
	}
	if past == 0 {
		t.Fatal("no admitted request's vendor figures ran past its hold: the uncapped charge went untested")
	}
	return charged, overdraw
}

// TestConcurrentHoldsNeverExceedBalancePlusBound (§17, §8.3): propRequests
// requests at once against a balance that covers about two in five of
// them. However they interleave, the balance never ends below -(the
// per-request bound x AccountInflight) (§8.3's formula, true_ratio 0.5),
// nor below minus the admitted requests' estimate errors; every 200 is
// settled once, and every refusal is a 402 that held nothing.
func TestConcurrentHoldsNeverExceedBalancePlusBound(t *testing.T) {
	bound := perRequestBound(propInputCap, fastSell.Input, trueRatio)
	for _, seed := range propSeeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, seed))
			plan := planProps(t, r, false)
			var holds Micro
			for _, p := range plan {
				holds += p.holdAmount()
			}
			// Every charge is at least its hold, so a balance under the
			// sum of all holds must refuse at least one (else the last
			// admitted saw the others' holds or charges, and its own,
			// within the balance).
			credit := holds * 2 / 5
			ps := newPropServer(t, credit)
			results := ps.run(t, plan, ps.key)
			counts, _ := tally(t, results, map[string]int{"ok": 200, "insufficient_balance": 402})
			ps.quiesce()
			charged, overdraw := wantSettledAll(t, ps.relayServer, plan, results, bound)
			got := ps.available("acme")
			if got != credit-charged {
				t.Fatalf("balance %d, want the credit %d less the charges %d", got, credit, charged)
			}
			if floor := -bound * DefaultAccountInflight; got < floor {
				t.Fatalf("balance %d, below -(bound %d x AccountInflight %d) = %d", got, bound, DefaultAccountInflight, floor)
			}
			// Tighter, as every charge here is at least its hold: the last
			// request admitted saw the balance cover its hold, the others'
			// open holds and the charges already settled, so the balance
			// ends above minus the estimate errors (charge less hold).
			if got < -overdraw {
				t.Fatalf("balance %d, below minus the estimate errors %d", got, overdraw)
			}
			if counts["ok"] == 0 || counts["insufficient_balance"] == 0 {
				t.Fatalf("outcomes %v: want both 200s and 402s", counts)
			}
			t.Logf("credit %d, %v, balance %d, bound %d", credit, counts, got, bound)
		})
	}
}

// propMaxInflight is the grant's max_inflight in the grant property.
const propMaxInflight = 8

// TestConcurrentGrantNeverExceedsCapPlusBound (§17, §8.3): the same
// through one grant's token, max_inflight 8, with a balance far above a
// cap that covers about two in five of the requests; a 429 is retried.
// About a quarter of the requests drain: their clients leave after the
// first chunk, which frees their grant slots while their holds stay. The
// grant's spend never passes its cap plus the bound x (max_inflight +
// those draining), nor its cap plus the estimate errors, and every hold
// settles.
func TestConcurrentGrantNeverExceedsCapPlusBound(t *testing.T) {
	bound := perRequestBound(propInputCap, fastSell.Input, trueRatio)
	for _, seed := range propSeeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, ^seed))
			plan := planProps(t, r, true)
			var holds Micro
			for _, p := range plan {
				holds += p.holdAmount()
			}
			// Every request passes the slot checks in the end (a 429 is
			// retried), and every charge is at least its hold, so a cap
			// under the sum of all holds must refuse at least one 402.
			grantCap := holds * 2 / 5
			ps := newPropServer(t, startBalance)
			g := ps.mint(ps.key, fmt.Sprintf(`{"cap":%q,"max_inflight":%d}`, FormatMicro(grantCap), propMaxInflight))
			results := ps.run(t, plan, g.Token)
			counts, drained := tally(t, results, map[string]int{"ok": 200, "spend_cap_reached": 402})
			ps.quiesce()
			charged, overdraw := wantSettledAll(t, ps.relayServer, plan, results, bound)
			gs, open, ok, err := ps.st.Grant(t.Context(), g.Grant)
			if err != nil || !ok {
				t.Fatalf("Grant: %v %v", ok, err)
			}
			gr := gs.Grant
			if open.Sum != 0 || open.Count != 0 || gr.Spent != charged {
				t.Fatalf("grant spent %d held %+v, want the charges %d and nothing held", gr.Spent, open, charged)
			}
			if limit := gr.Cap + bound*Micro(propMaxInflight+drained); gr.Spent > limit {
				t.Fatalf("grant spent %d, past cap %d + bound %d x (max_inflight %d + draining %d) = %d",
					gr.Spent, gr.Cap, bound, propMaxInflight, drained, limit)
			}
			// Tighter, as in the account property: the cap plus the
			// estimate errors.
			if gr.Spent > gr.Cap+overdraw {
				t.Fatalf("grant spent %d, past cap %d + the estimate errors %d", gr.Spent, gr.Cap, overdraw)
			}
			if counts["ok"] == 0 || counts["spend_cap_reached"] == 0 {
				t.Fatalf("outcomes %v: want both 200s and 402s", counts)
			}
			if got := ps.available("acme"); got != startBalance-charged {
				t.Fatalf("balance %d, want %d", got, startBalance-charged)
			}
			t.Logf("cap %d, %v, %d drained, spent %d, bound %d", grantCap, counts, drained, gr.Spent, bound)
		})
	}
}

// ---- §17 properties: no body byte or label in a log line ----

// The canaries: in every message the clients send, in the vendor's
// replies, in a grant's labels, as an unknown field's name and as a model
// name. The vendor fake's error bodies carry vendortest.Canary.
const (
	bodyCanary   = "body-canary-5d1e"
	replyCanary  = "reply-canary-0c7b"
	fieldCanary  = "fieldcanary_7b4e"
	modelCanary  = "model-canary-3f9a"
	personCanary = "person-canary-8a2c"
	taskCanary   = "task-canary-8a2c"
)

// canaryBody is a completion for model with bodyCanary in every message,
// the tool call's arguments and the tool's description; extra members
// (each "key":value) are appended.
func canaryBody(model, extra string) string {
	b := `{"model":"` + model + `","messages":[` +
		`{"role":"system","content":"` + bodyCanary + ` system"},` +
		`{"role":"user","content":[{"type":"text","text":"` + bodyCanary + ` user"}]},` +
		`{"role":"assistant","content":null,"reasoning_content":"` + bodyCanary + ` thought",` +
		`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"` + bodyCanary + `\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"` + bodyCanary + ` tool"}],` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"` + bodyCanary + ` tool","parameters":{"type":"object"}}}]`
	if extra != "" {
		b += "," + extra
	}
	return b + "}"
}

const canaryStream = `"stream":true,"stream_options":{"include_usage":true}`

// replyScript is a stream (or a body) whose content and tool call carry
// replyCanary.
func replyScript() vendortest.Script {
	return vendortest.Script{Chunks: []string{replyCanary, " " + replyCanary},
		ToolCall: &wire.ToolCall{ID: "call_2", Name: "read_file", Arguments: `{"path":"` + replyCanary + `"}`}}
}

// codesSeen records every §2.3 code the clients were answered with.
type codesSeen map[string]bool

// want checks r is status with code, and records the code.
func (c codesSeen) want(t *testing.T, r response, status int, code string) {
	t.Helper()
	if r.err != nil || r.status != status || errorCode(r.body) != code {
		t.Fatalf("got %d %v %s, want %d %s", r.status, r.err, r.body, status, code)
	}
	c[code] = true
}

// wantW is want for a handler's recorder.
func (c codesSeen) wantW(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	c.want(t, response{status: w.Code, body: w.Body.Bytes()}, status, code)
}

// logsServer is the log property's server: acme/shop as ever, the alias
// slow beside fast, a poor account that cannot pay, and a 64 KiB body cap.
type logsServer struct {
	*relayServer
	poorKey string
	secrets []string // every key and token handed out
	codes   codesSeen
}

func newLogsServer(t *testing.T) *logsServer {
	t.Helper()
	rs := newRelayServer(t, relayConfig(func(c *Config) { c.MaxBody = 64 << 10 }))
	slow := fastAlias()
	slow.Name = "slow"
	rs.auth.SetAlias(slow, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	rs.setCurrency("poor", "eur")
	rs.credit("poor", "eur", 1)
	ls := &logsServer{relayServer: rs, poorKey: rs.addApp("poor", "shop"), codes: codesSeen{}}
	ls.secrets = []string{rs.key, ls.poorKey}
	return ls
}

// mintLabelled mints a grant labelled with the canaries; extra adds
// members.
func (ls *logsServer) mintLabelled(cap, extra string) minted {
	body := `{"cap":"` + cap + `","labels":{"person":"` + personCanary + `","task":"` + taskCanary + `"}`
	if extra != "" {
		body += "," + extra
	}
	g := ls.mint(ls.key, body+"}")
	ls.secrets = append(ls.secrets, g.Token)
	return g
}

// TestNoBodyOrLabelInLogs (§17): with a canary in every message, a label,
// an unknown field's name, a model name, the vendor's replies and its
// error bodies, every §2.3 code, a cut, a revoke, a failed revoke, a
// failed settle and first-byte save, a sweep, Recover and Drain are
// driven. No line Logf received carries a canary, a key or a token.
func TestNoBodyOrLabelInLogs(t *testing.T) {
	ls := newLogsServer(t)
	logsRefusals(t, ls)
	logsGrants(t, ls)
	logsVendor(t, ls)
	logsStoreFaults(t, ls)
	nrs := logsLifecycle(t, ls)

	for code := range wire.StatusOf {
		if !ls.codes[code] {
			t.Errorf("§2.3 code %s was never driven", code)
		}
	}
	canaries := append([]string{bodyCanary, replyCanary, fieldCanary, modelCanary, personCanary, taskCanary,
		vendortest.Canary}, ls.secrets...)
	var lines []string
	for _, ts := range []*testServer{ls.testServer, nrs.testServer} {
		lines = append(lines, ts.logs.Lines()...)
	}
	for _, line := range lines {
		for _, c := range canaries {
			if strings.Contains(line, c) {
				t.Errorf("log line carries %q: %s", c, line)
			}
		}
	}
	// The paths that log did log, so the check above saw them.
	for _, subs := range [][]string{
		{"revoke", "not saved"}, {"settle", "queued"}, {"first byte not saved"}, {"vendor refused"},
		{"vendor stream ended before [DONE]"}, {"vendor body read failed"}, {"sweep: holds"},
	} {
		if !ls.logs.has(subs...) {
			t.Errorf("no log line has %q", subs)
		}
	}
	t.Logf("%d log lines checked", len(lines))
}

// logsRefusals drives the model plane's refusals before any vendor call.
func logsRefusals(t *testing.T, ls *logsServer) {
	t.Helper()
	c := ls.codes
	c.want(t, ls.post(ls.key, canaryBody("fast", `"`+fieldCanary+`":1`)), 400, "invalid_request_error")
	c.want(t, ls.post(ls.key, canaryBody("fast", `"temperature":"`+bodyCanary+`"`)), 400, "invalid_request_error")
	c.want(t, ls.post("cik_"+bodyCanary, canaryBody("fast", "")), 401, "invalid_api_key")
	c.want(t, ls.post(ls.poorKey, canaryBody("fast", "")), 402, "insufficient_balance")
	c.want(t, ls.post(ls.key, canaryBody(modelCanary, "")), 404, "model_not_found")
	huge := canaryBody("fast", `"user":"`+strings.Repeat(bodyCanary, 5000)+`"`)
	c.want(t, ls.post(ls.key, huge), 413, "request_too_large")
}

// logsGrants drives the management plane and the grant refusals: a
// labelled grant at its cap, a model it does not allow, a task token on a
// management path, an unknown grant, a renewal of a revoked grant, a bad
// label, a token past its expiry, and a grant's in-flight cap, whose
// stream a revoke then cuts.
func logsGrants(t *testing.T, ls *logsServer) {
	t.Helper()
	c := ls.codes
	tiny := ls.mintLabelled("0.000001", `"models":["fast"]`)
	c.want(t, ls.post(tiny.Token, canaryBody("fast", "")), 402, "spend_cap_reached")
	c.want(t, ls.post(tiny.Token, canaryBody("slow", "")), 403, "permission_denied")
	c.wantW(t, ls.do(http.MethodGet, "/carlos/v1/usage", tiny.Token), 403, "permission_denied")
	c.wantW(t, ls.do(http.MethodGet, "/carlos/v1/grants/"+modelCanary, ls.key), 404, "not_found")
	c.wantW(t, ls.doBody(http.MethodPost, "/carlos/v1/grants", ls.key,
		`{"cap":"1","labels":{"person":"`+personCanary+` x"}}`), 400, "invalid_request_error")
	c.wantW(t, ls.doBody(http.MethodPost, "/carlos/v1/grants", ls.key,
		`{"cap":"1","labels":{"`+fieldCanary+`":"`+taskCanary+`"}}`), 400, "invalid_request_error")

	closed := ls.mintLabelled("1", "")
	if w := ls.do(http.MethodDelete, "/carlos/v1/grants/"+closed.Grant, ls.key); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	c.wantW(t, ls.renewW(ls.key, closed.Grant, ""), 409, "grant_closed")

	// One stream fills a grant's single slot; the next request is 429; the
	// revoke cuts the stream.
	one := ls.mintLabelled("1", `"max_inflight":1`)
	rel := make(chan struct{})
	s := replyScript()
	s.Gate, s.Release = 1, rel
	ls.fake.Push(s)
	st := ls.startStream(one.Token, canaryBody("fast", canaryStream))
	st.next(t)
	recv(t, ls.fake.Gated(), "the gated stream")
	c.want(t, ls.post(one.Token, canaryBody("fast", "")), 429, "rate_limit_exceeded")
	if code, body := ls.revokeTimed(one.Grant, revokeBound()); code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", code, body)
	}
	st.wantStreamAborted(t)
	close(rel)
	ls.quiesce()

	// Every other token is 900 s; this one expires after 60.
	short := ls.mintLabelled("1", `"token_ttl":60`)
	ls.clock.Advance(61 * time.Second)
	c.want(t, ls.post(short.Token, canaryBody("fast", "")), 401, "token_expired")
}

// logsVendor drives the vendor's answers: a 429 and a 400 before the
// first byte, a non-streaming body cut off (502), an in-stream error
// event, a stream cut off, and a client that leaves mid-stream.
func logsVendor(t *testing.T, ls *logsServer) {
	t.Helper()
	c := ls.codes
	ls.fake.Push(vendortest.Script{Status: http.StatusTooManyRequests})
	c.want(t, ls.post(ls.key, canaryBody("fast", "")), 503, "service_unavailable")
	ls.fake.Push(vendortest.Script{Status: http.StatusBadRequest, Param: fieldCanary})
	c.want(t, ls.post(ls.key, canaryBody("fast", "")), 400, "invalid_request_error")

	s := replyScript()
	s.NonStream, s.FailAfter = true, 40
	ls.fake.Push(s)
	c.want(t, ls.post(ls.key, canaryBody("fast", "")), 502, "vendor_error")

	for _, fail := range []func(*vendortest.Script){
		func(s *vendortest.Script) { s.ErrorEvent = true },
		func(s *vendortest.Script) { s.FailAfter = 1 },
	} {
		s := replyScript()
		fail(&s)
		ls.fake.Push(s)
		st := ls.startStream(ls.key, canaryBody("fast", canaryStream))
		wantInStreamError(t, st) // the approved event: code vendor_error
		c["vendor_error"] = true
	}
	ls.quiesce() // every earlier handler done: the next flight is the only one

	rel := make(chan struct{})
	s = replyScript()
	s.Gate, s.Release = 1, rel
	ls.fake.Push(s)
	st := ls.startStream(ls.key, canaryBody("fast", canaryStream))
	st.next(t)
	recv(t, ls.fake.Gated(), "the gated stream")
	clientLeaves(t, ls.relayServer, st)
	close(rel)
	ls.quiesce()
}

// logsStoreFaults drives the store failures that log: a revoke whose
// commit fails, a settlement queued then retried, a first byte saved only
// on the second try, and a sweep that fails, then one that settles.
func logsStoreFaults(t *testing.T, ls *logsServer) {
	t.Helper()
	c := ls.codes
	g := ls.mintLabelled("1", "")
	ls.ledger.failTimes("RevokeGrant", 1, errBoom)
	c.wantW(t, ls.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, ls.key), 503, "service_unavailable")
	if w := ls.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, ls.key); w.Code != http.StatusOK {
		t.Fatalf("DELETE again: %d %s", w.Code, w.Body)
	}

	ls.ledger.failTimes("Settle", 1, errBoom)
	s := replyScript()
	s.NonStream = true
	ls.fake.Push(s)
	wantOK(t, ls.post(ls.key, canaryBody("fast", "")))
	ls.clock.advanceTo(t, retryFirst)
	ls.quiesce()

	ls.ledger.failTimes("MarkFirstByte", 1, errBoom)
	ls.fake.Push(replyScript())
	ch := ls.postAsync(ls.key, canaryBody("fast", canaryStream))
	ls.clock.advanceTo(t, firstByteWaits[1])
	wantOK(t, recv(t, ch, "the stream"))
	ls.quiesce()

	ls.directHold("sweep-charged", true, time.Minute)
	ls.directHold("sweep-released", false, time.Minute)
	ls.clock.Advance(2 * time.Minute)
	ls.ledger.failTimes("ExpiredHolds", 1, errBoom)
	ls.s.sweepTick(t.Context())
	ls.s.sweepTick(t.Context())
	wantSettled(t, ls.testServer, "sweep-charged", store.ReasonSweep, directAmount)
	wantSettled(t, ls.testServer, "sweep-released", store.ReasonSweepRelease, 0)
}

// logsLifecycle drops the server with a stream mid-flight and an orphan
// hold, recovers on a new one, and drains it with a stream open past
// DrainFor. It returns the new server, whose log is checked too.
func logsLifecycle(t *testing.T, ls *logsServer) *relayServer {
	t.Helper()
	s := replyScript()
	s.Gate, s.Release = 1, make(chan struct{}) // never released: the kill ends it
	ls.fake.Push(s)
	st := ls.startStream(ls.key, canaryBody("fast", canaryStream))
	st.next(t)
	recv(t, ls.fake.Gated(), "the stream before the kill")
	ls.directHold("orphan", true, time.Hour)

	nrs := ls.restart()
	if n := len(nrs.openHolds()); n != 0 {
		t.Fatalf("%d holds after Recover, want none", n)
	}
	wantSettled(t, nrs.testServer, "orphan", store.ReasonRestart, directAmount)

	s = replyScript()
	s.Gate, s.Release = 1, make(chan struct{}) // never released: Drain's exit ends it
	ls.fake.Push(s)
	ds := nrs.startStream(nrs.key, canaryBody("fast", canaryStream))
	ds.next(t)
	recv(t, ls.fake.Gated(), "the stream before Drain")
	drained := make(chan struct{})
	go func() { nrs.s.Drain(t.Context()); close(drained) }()
	nrs.clock.waitTimer(t, DrainFor)
	ls.codes.want(t, nrs.post(nrs.key, canaryBody("fast", "")), 503, "service_unavailable")
	nrs.clock.Advance(DrainFor)
	recv(t, drained, "Drain")
	ds.wantStreamAborted(t)
	nrs.quiesce()
	return nrs
}
