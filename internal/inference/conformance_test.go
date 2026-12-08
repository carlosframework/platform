package inference

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/vendortest"
	"github.com/carlosframework/platform/internal/inference/wire"
)

// ---- §17 harness conformance (G4) ----

// piDir holds the Pi fixtures: the hand-written bodies (Task 6) at the
// top, refused/ beside them and recorded/, the bodies a pinned Pi sent
// (Task 15a).
const piDir = "testdata/pi"

// The aliases PROVENANCE names. Their cap takes the 16384 Pi 1.7.0 really
// sends (recorded/): §2.2's models.json sets no maxTokens, so Pi asks for
// its default. Below that cap every Pi request is a 400 on
// max_completion_tokens; that is a finding against §2.2's published block,
// not something this test hides (Task 15a's report).
func piAliases() []Alias {
	return []Alias{
		{Name: "fast", Vendor: "v", Model: "vendor-fast-1", InputCap: 100_000, MaxTokensDefault: 1000, MaxTokensCap: 16384},
		{Name: "think", Vendor: "v", Model: "vendor-think-1", InputCap: 100_000, MaxTokensDefault: 1000, MaxTokensCap: 16384,
			Reasoning: true, ReasoningEfforts: []string{"low", "medium", "high"}, ReasoningInCap: true},
	}
}

// piCaps are the OpenAI-compatible vendors the fixtures go to: one that
// takes only reasoning_content back (OpenAI-style), so the other two echo
// fields must be dropped, and one that takes every echo field.
var piCaps = []struct {
	name string
	caps wire.Caps
}{
	{"openai", wire.Caps{DeveloperRole: true, PromptCacheKey: true, PromptCacheRetention: true, StoreFalse: true,
		ReasoningEcho: []string{"reasoning_content"}, MaxTokensField: "max_completion_tokens"}},
	{"every echo", wire.Caps{StoreFalse: true, ReasoningEcho: []string{"reasoning_content", "reasoning", "reasoning_text"},
		MaxTokensField: "max_tokens"}},
}

var reasoningEchoFields = []string{"reasoning_content", "reasoning", "reasoning_text"}

// newPiServer is a relay server whose vendor v is the fake with caps, and
// whose aliases are fast and think. Nothing has been sent yet, so the
// vendor map may still change.
func newPiServer(t *testing.T, caps wire.Caps) *relayServer {
	t.Helper()
	rs := newRelayServer(t)
	for _, al := range piAliases() {
		rs.auth.SetAlias(al, fastVendor, map[string]Price{"eur": fastSell}, "vp1")
	}
	rs.s.vendors["v"] = rs.fake.Vendor(caps)
	return rs
}

// piFixtures is every *.json directly in dir, sorted.
func piFixtures(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

// jsonObject decodes b as one JSON object, a level deep.
func jsonObject(t *testing.T, what string, b []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil || m == nil {
		t.Fatalf("%s is not a JSON object: %v: %s", what, err, b)
	}
	return m
}

// messagesOf decodes an object's messages array, each a level deep.
func messagesOf(t *testing.T, what string, o map[string]json.RawMessage) []map[string]json.RawMessage {
	t.Helper()
	var ms []map[string]json.RawMessage
	if err := json.Unmarshal(o["messages"], &ms); err != nil {
		t.Fatalf("%s messages: %v", what, err)
	}
	return ms
}

func jsonString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// isNull: present and JSON null.
func isNull(raw json.RawMessage) bool {
	return raw != nil && string(bytes.TrimSpace(raw)) == "null"
}

// conformance counts what the fixtures exercised, so no assertion below
// passes for want of a case.
type conformance struct {
	echoesIn  map[string]int // reasoning field -> assistant turns carrying it in the fixtures
	nullTurns int            // assistant turns with content null or absent
}

// TestPiConformance sends every Pi body (§17: the hand-written fixtures
// and recorded/) through an app key and a task token
// to the fake with OpenAI-compatible caps. Each is a 200 whose every chunk
// names the alias; upstream the model is the vendor's, a stream asks for
// usage, store is false, an assistant turn without content keeps
// "content": null, a reasoning echo goes back only in a field the caps
// take, and metadata and user are gone.
func TestPiConformance(t *testing.T) {
	sets := []struct {
		name  string
		dir   string
		files []string
	}{
		{"hand-written", piDir, piFixtures(t, piDir)},
		{"recorded", filepath.Join(piDir, "recorded"), nil},
	}
	if len(sets[0].files) == 0 {
		t.Fatal("no Pi fixtures in testdata/pi")
	}
	for i := range sets {
		set := &sets[i]
		t.Run(set.name, func(t *testing.T) {
			if set.files == nil {
				if set.files = piFixtures(t, set.dir); len(set.files) == 0 {
					t.Fatal("testdata/pi/recorded/ exists but holds no bodies")
				}
			}
			for _, pc := range piCaps {
				t.Run(pc.name, func(t *testing.T) {
					c := &conformance{echoesIn: map[string]int{}}
					rs := newPiServer(t, pc.caps)
					g := rs.mint(rs.key, `{"cap":"10"}`)
					sent := 0
					for _, cred := range []struct{ name, bearer string }{{"app key", rs.key}, {"task token", g.Token}} {
						for _, file := range set.files {
							t.Run(cred.name+"/"+filepath.Base(file), func(t *testing.T) {
								conformOne(t, rs, pc.caps, cred.bearer, file, c)
							})
							sent++
						}
					}
					rs.quiesce()
					if n := rs.ledger.settledCount(); n != sent {
						t.Fatalf("%d settlements, want one per body (%d)", n, sent)
					}
					for id, st := range rs.settlements() {
						if st.Reason != store.ReasonUsage {
							t.Fatalf("%s settled %s, want usage", id, st.Reason)
						}
					}
					// §17's cases are all here: the assistant turn with
					// content null, and the echo fields. Pi echoes in the
					// field the vendor used; the recorder used
					// reasoning_content, so recorded/ has only that one.
					echoes := reasoningEchoFields
					if set.name == "recorded" {
						echoes = []string{"reasoning_content"}
					}
					for _, f := range echoes {
						if c.echoesIn[f] == 0 {
							t.Errorf("no %s fixture echoes %s", set.name, f)
						}
					}
					if c.nullTurns == 0 {
						t.Errorf("no %s fixture has an assistant turn without content", set.name)
					}
				})
			}
		})
	}
}

// conformOne sends one fixture and checks the client's answer and the
// vendor's recorded body.
func conformOne(t *testing.T, rs *relayServer, caps wire.Caps, bearer, file string, c *conformance) {
	t.Helper()
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	in := jsonObject(t, file, body)
	alias := jsonString(in["model"])
	var vendorModel string
	for _, al := range piAliases() {
		if al.Name == alias {
			vendorModel = al.Model
		}
	}
	if vendorModel == "" {
		t.Fatalf("%s: model %q is neither fast nor think", file, alias)
	}
	var stream bool
	_ = json.Unmarshal(in["stream"], &stream)

	before := len(rs.fake.Requests())
	r := rs.post(bearer, string(body))
	wantOK(t, r)
	wantAliasEverywhere(t, r, alias, stream)

	reqs := rs.fake.Requests()
	if len(reqs) != before+1 {
		t.Fatalf("the fake recorded %d requests, want 1", len(reqs)-before)
	}
	up := jsonObject(t, "the upstream body", reqs[before].Body)
	if got := jsonString(up["model"]); got != vendorModel {
		t.Fatalf("upstream model %q, want the vendor's %q", got, vendorModel)
	}
	if stream {
		var so struct {
			IncludeUsage *bool `json:"include_usage"`
		}
		if err := json.Unmarshal(up["stream_options"], &so); err != nil || so.IncludeUsage == nil || !*so.IncludeUsage {
			t.Fatalf("upstream stream_options %s, want include_usage true", up["stream_options"])
		}
	}
	if string(up["store"]) != "false" {
		t.Fatalf("upstream store %s, want false", up["store"])
	}
	for _, k := range []string{"metadata", "user"} {
		if v, ok := up[k]; ok {
			t.Fatalf("upstream carries %s: %s", k, v)
		}
	}
	wantMessagesConform(t, file, in, up, caps, c)
}

// wantAliasEverywhere checks every chunk of a stream (or the one body)
// names the alias, and that the stream ended with [DONE].
func wantAliasEverywhere(t *testing.T, r response, alias string, stream bool) {
	t.Helper()
	if !stream {
		if got := jsonString(jsonObject(t, "the response", r.body)["model"]); got != alias {
			t.Fatalf("response model %q, want %q", got, alias)
		}
		return
	}
	sr := wire.NewSSEReader(bufio.NewReader(bytes.NewReader(r.body)), 1<<20)
	var evs [][]byte
	for {
		ev, err := sr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("reading the stream: %v: %s", err, r.body)
		}
		evs = append(evs, ev)
	}
	if len(evs) < 2 || string(evs[len(evs)-1]) != "[DONE]" {
		t.Fatalf("stream %q, want chunks then [DONE]", evs)
	}
	for _, ev := range evs[:len(evs)-1] {
		if got := jsonString(jsonObject(t, "a chunk", ev)["model"]); got != alias {
			t.Fatalf("chunk model %q, want %q: %s", got, alias, ev)
		}
	}
}

// wantMessagesConform compares the fixture's messages with the upstream
// ones turn by turn: an assistant turn with content null or absent keeps
// "content": null, and a reasoning echo survives only in a field the caps
// take, never moved to another.
func wantMessagesConform(t *testing.T, file string, in, up map[string]json.RawMessage, caps wire.Caps, c *conformance) {
	t.Helper()
	ins, ups := messagesOf(t, file, in), messagesOf(t, "the upstream body", up)
	if len(ins) != len(ups) {
		t.Fatalf("upstream has %d messages, the fixture %d", len(ups), len(ins))
	}
	nulls := 0
	for i, m := range ins {
		if jsonString(m["role"]) != "assistant" {
			continue
		}
		u := ups[i]
		if content, ok := m["content"]; !ok || isNull(content) {
			c.nullTurns++
			nulls++
			if !isNull(u["content"]) {
				t.Fatalf("messages[%d]: upstream content %s, want null", i, u["content"])
			}
		}
		for _, f := range reasoningEchoFields {
			has := m[f] != nil && !isNull(m[f])
			if has {
				c.echoesIn[f]++
			}
			want := has && slices.Contains(caps.ReasoningEcho, f)
			if got := u[f] != nil; got != want {
				t.Fatalf("messages[%d]: upstream %s present %v, want %v (fixture has it %v, caps %v)",
					i, f, got, want, has, caps.ReasoningEcho)
			}
			if want && !bytes.Equal(u[f], m[f]) {
				t.Fatalf("messages[%d]: upstream %s %s, want the fixture's %s", i, f, u[f], m[f])
			}
		}
	}
	if filepath.Base(file) == "tools-result.json" && nulls == 0 {
		t.Fatal("tools-result.json has no assistant turn with content null")
	}
}

// TestPiRefusedThroughServer: each refused/ body is a 400 naming the
// TSV's param, through an app key and a task token. Nothing reaches the
// vendor, no hold is opened and nothing is settled.
func TestPiRefusedThroughServer(t *testing.T) {
	dir := filepath.Join(piDir, "refused")
	tsv, err := os.ReadFile(filepath.Join(dir, "expect.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(tsv)), "\n") {
		file, param, ok := strings.Cut(line, "\t")
		if !ok || param == "" {
			t.Fatalf("expect.tsv line %q is not <file>\\t<param>", line)
		}
		want[file] = param
	}
	files := piFixtures(t, dir)
	if len(files) != len(want) {
		t.Fatalf("%d refused bodies, %d expect.tsv lines", len(files), len(want))
	}

	rs := newPiServer(t, piCaps[0].caps)
	g := rs.mint(rs.key, `{"cap":"10"}`)
	for _, cred := range []struct{ name, bearer string }{{"app key", rs.key}, {"task token", g.Token}} {
		for _, file := range files {
			name := filepath.Base(file)
			t.Run(cred.name+"/"+name, func(t *testing.T) {
				param, ok := want[name]
				if !ok {
					t.Fatalf("%s is not in expect.tsv", name)
				}
				body, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				r := rs.post(cred.bearer, string(body))
				if r.err != nil || r.status != http.StatusBadRequest {
					t.Fatalf("got %d %v %s, want 400", r.status, r.err, r.body)
				}
				var env struct {
					Error struct {
						Code  string  `json:"code"`
						Param *string `json:"param"`
					} `json:"error"`
				}
				if err := json.Unmarshal(r.body, &env); err != nil || env.Error.Code != "invalid_request_error" ||
					env.Error.Param == nil || *env.Error.Param != param {
					t.Fatalf("body %s, want invalid_request_error with param %q", r.body, param)
				}
			})
		}
	}
	rs.quiesce()
	if n := len(rs.fake.Requests()); n != 0 {
		t.Fatalf("the fake recorded %d requests, want none", n)
	}
	if n, m := rs.ledger.count("OpenHold"), rs.ledger.count("Settle"); n != 0 || m != 0 {
		t.Fatalf("%d OpenHold and %d Settle calls, want none", n, m)
	}
	facts, err := rs.st.RestoreFacts(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !facts.LastSettlementAt.IsZero() {
		t.Fatalf("a settlement row exists (last at %v)", facts.LastSettlementAt)
	}
	if got := rs.available("acme"); got != startBalance {
		t.Fatalf("available %d, want %d", got, startBalance)
	}
}

// ---- §17 the vendor fake ----

// matrixRow is one of §17's fake items: drive sends the request and
// checks what the client saw; the settlement must then be reason, and
// charge(hold) its charge.
type matrixRow struct {
	name   string
	drive  func(t *testing.T, rs *relayServer, body string)
	stream bool
	reason string
	charge func(hold Micro) Micro
	usage  *store.Usage // the settled figures, when the row has them
}

func atHold(hold Micro) Micro { return hold }
func nothing(Micro) Micro     { return 0 }
func exactly(m Micro) func(Micro) Micro {
	return func(Micro) Micro { return m }
}

// DefaultUsage's settlement on fast: 15 x 2 + 5 x 1 + 10 x 4.
var usage75 = &store.Usage{Input: 20, CachedInput: 5, Output: 10, Reasoning: 3}

// TestFakeMatrix is §17's fake list, one row each, every row asserting
// the settlement's reason, its charge and the balance after it.
func TestFakeMatrix(t *testing.T) {
	cachedReasoning := wire.Usage{Prompt: 1000, Cached: 400, Completion: 300, Reasoning: 120}
	// 600 x 2 + 400 x 1 + 300 x 4: reasoning is inside completion, charged
	// once at the output price, never again.
	const cachedReasoningCharge Micro = 2800
	// Vendor figures past the hold (a prompt far over bytes/4): usage is
	// charged on them uncapped, F12; never min(charge, hold).
	overHold := wire.Usage{Prompt: 10_000, Completion: 1000}
	const overHoldCharge Micro = 10_000*2 + 1000*4
	rows := []matrixRow{
		{name: "usage past the hold, non-streaming", reason: store.ReasonUsage,
			charge: exactly(overHoldCharge), usage: &store.Usage{Input: 10_000, Output: 1000},
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{NonStream: true, Usage: &overHold})
				wantOK(t, rs.post(rs.key, body))
			}},
		{name: "usage past the hold, stream", stream: true, reason: store.ReasonUsage,
			charge: exactly(overHoldCharge), usage: &store.Usage{Input: 10_000, Output: 1000},
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{Usage: &overHold})
				rs.startStream(rs.key, body).wantCleanEnd(t)
			}},
		{name: "usage present", reason: store.ReasonUsage, charge: exactly(75), usage: usage75,
			drive: func(t *testing.T, rs *relayServer, body string) {
				r := rs.post(rs.key, body)
				wantOK(t, r)
				if !bytes.Contains(r.body, []byte(`"prompt_tokens":20`)) {
					t.Fatalf("body %s, want the usage", r.body)
				}
			}},
		{name: "usage absent", reason: store.ReasonNoUsage, charge: atHold,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{NonStream: true, OmitUsage: true})
				wantOK(t, rs.post(rs.key, body))
			}},
		{name: "stream with the usage chunk", stream: true, reason: store.ReasonUsage, charge: exactly(75), usage: usage75,
			drive: func(t *testing.T, rs *relayServer, body string) {
				s := rs.startStream(rs.key, body)
				s.wantCleanEnd(t)
				if !strings.Contains(s.headers(t).raw.String(), `"usage":{`) {
					t.Fatal("the client asked for the usage chunk and got none")
				}
			}},
		{name: "stream without the usage chunk", stream: true, reason: store.ReasonNoUsage, charge: atHold,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{OmitUsage: true})
				rs.startStream(rs.key, body).wantCleanEnd(t)
			}},
		{name: "disconnect mid-stream", stream: true, reason: store.ReasonUsage, charge: exactly(75), usage: usage75,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rel := make(chan struct{})
				rs.fake.Push(vendortest.Script{Gate: 1, Release: rel})
				s := rs.startStream(rs.key, body)
				s.next(t)
				recv(t, rs.fake.Gated(), "the gate after chunk 1")
				clientLeaves(t, rs, s)
				close(rel)
			}},
		{name: "disconnect before the first byte", stream: true, reason: store.ReasonUsage, charge: exactly(75), usage: usage75,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rel := make(chan struct{})
				rs.fake.Push(vendortest.Script{Gate: vendortest.BeforeHeaders, Release: rel})
				s := rs.startStream(rs.key, body)
				recv(t, rs.fake.Gated(), "the gate before the headers")
				clientLeaves(t, rs, s)
				if r := recv(t, s.resp, "the client's end"); r.err == nil {
					t.Fatalf("the client got %d, want its request cancelled", r.status)
				}
				close(rel) // the vendor answers only now: read to the end, charged actual
			}},
		{name: "5xx after partial output, stream error event", stream: true, reason: store.ReasonVendorError, charge: atHold,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{ErrorEvent: true})
				wantInStreamError(t, rs.startStream(rs.key, body))
			}},
		{name: "5xx after partial output, stream cut off", stream: true, reason: store.ReasonVendorError, charge: atHold,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{FailAfter: 1})
				wantInStreamError(t, rs.startStream(rs.key, body))
			}},
		{name: "5xx after partial output, non-streaming", reason: store.ReasonVendorError, charge: atHold,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{NonStream: true, FailAfter: 20})
				wantRefusal(t, rs.post(rs.key, body), wire.MsgVendorError.Err(""))
			}},
		{name: "429 before the first byte, stream", stream: true, reason: store.ReasonVendorRefused, charge: nothing,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{Status: http.StatusTooManyRequests, RetryAfter: "7"})
				wantRefusal(t, rs.post(rs.key, body), refusal(wire.MsgVendorRefused, 7*time.Second))
			}},
		{name: "429 before the first byte, non-streaming", reason: store.ReasonVendorRefused, charge: nothing,
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{Status: http.StatusTooManyRequests})
				wantRefusal(t, rs.post(rs.key, body), refusal(wire.MsgVendorRefused, wire.DefaultRetryAfter))
			}},
		{name: "cached and reasoning accounting, stream", stream: true, reason: store.ReasonUsage,
			charge: exactly(cachedReasoningCharge), usage: &store.Usage{Input: 1000, CachedInput: 400, Output: 300, Reasoning: 120},
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{Usage: &cachedReasoning})
				s := rs.startStream(rs.key, body)
				s.wantCleanEnd(t)
				wantDetails(t, s.headers(t).raw.Bytes())
			}},
		{name: "cached and reasoning accounting, non-streaming", reason: store.ReasonUsage,
			charge: exactly(cachedReasoningCharge), usage: &store.Usage{Input: 1000, CachedInput: 400, Output: 300, Reasoning: 120},
			drive: func(t *testing.T, rs *relayServer, body string) {
				rs.fake.Push(vendortest.Script{NonStream: true, Usage: &cachedReasoning})
				r := rs.post(rs.key, body)
				wantOK(t, r)
				wantDetails(t, r.body)
			}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rs := newRelayServer(t)
			body := chatBody("fast", "")
			if row.stream {
				body = streamBody(true)
			}
			row.drive(t, rs, body)
			rs.quiesce()
			st := rs.settledOnly()
			hold := holdOf(len(body), fastAlias().MaxTokensDefault)
			if st.Hold != hold {
				t.Fatalf("hold %d, want %d", st.Hold, hold)
			}
			if want := row.charge(hold); st.Reason != row.reason || st.Charge != want {
				t.Fatalf("settled %s charge %d, want %s charge %d", st.Reason, st.Charge, row.reason, want)
			}
			if row.usage != nil && st.Usage != *row.usage {
				t.Fatalf("settled figures %+v, want %+v", st.Usage, *row.usage)
			}
			if got := rs.available("acme"); got != startBalance-st.Charge {
				t.Fatalf("available %d, want %d less the charge %d", got, startBalance, st.Charge)
			}
		})
	}
}

// clientLeaves cancels s's client and waits until the gateway has seen
// it: the one flight cut by the client, its handler finished.
func clientLeaves(t *testing.T, rs *relayServer, s *stream) {
	t.Helper()
	f := rs.onlyFlight()
	s.cancel()
	recv(t, f.done, "the handler's finish")
	if f.cutReason != "client" {
		t.Fatalf("cut reason %q, want client", f.cutReason)
	}
}

// wantInStreamError: a 200 stream that ends with the approved in-stream
// error event and a clean close, never [DONE] or the vendor's words.
func wantInStreamError(t *testing.T, s *stream) {
	t.Helper()
	if _, err := s.rest(t); !errors.Is(err, io.EOF) {
		t.Fatalf("stream ended with %v, want a clean close", err)
	}
	raw := s.headers(t).raw.Bytes()
	if !bytes.HasSuffix(raw, wire.StreamError(wire.MsgStreamVendorError.Err(""))) ||
		bytes.Contains(raw, []byte("[DONE]")) || bytes.Contains(raw, []byte(vendortest.Canary)) {
		t.Fatalf("stream %q, want the in-stream error last, no [DONE], no vendor words", raw)
	}
}

// wantDetails: the client's usage carries the cached and reasoning counts
// Pi reads (§8.4).
func wantDetails(t *testing.T, raw []byte) {
	t.Helper()
	for _, want := range []string{`"cached_tokens":400`, `"reasoning_tokens":120`, `"prompt_tokens":1000`, `"completion_tokens":300`} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatalf("the client's usage lacks %s: %s", want, raw)
		}
	}
}
