package grouproll

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// boxGolden is testdata/remote-commands.golden.json, written by
// scripts/grouproll-golden/remote_commands.py from the script itself.
type boxGolden struct {
	RemoteCommands []struct {
		Name    string          `json:"name"`
		Verb    string          `json:"verb"`
		Args    json.RawMessage `json:"args"`
		Nonce   string          `json:"nonce"`
		Command string          `json:"command"`
	} `json:"remote_commands"`
	Refusals []struct {
		Name    string          `json:"name"`
		Verb    string          `json:"verb"`
		Args    json.RawMessage `json:"args"`
		Refusal string          `json:"refusal"`
	} `json:"refusals"`
	ShlexQuote []struct {
		Input  string `json:"input"`
		Output string `json:"output"`
	} `json:"shlex_quote"`
	Encoded []struct {
		Value  json.RawMessage `json:"value"`
		Output string          `json:"output"`
	} `json:"encoded"`
	Parse []struct {
		Name      string          `json:"name"`
		Verb      string          `json:"verb"`
		Nonce     string          `json:"nonce"`
		Text      string          `json:"text"`
		Result    json.RawMessage `json:"result"`
		Refusal   string          `json:"refusal"`
		Uncertain *struct {
			Key     string          `json:"key"`
			Details json.RawMessage `json:"details"`
		} `json:"uncertain"`
	} `json:"parse"`
}

func loadBoxGolden(t *testing.T) boxGolden {
	t.Helper()
	raw, err := os.ReadFile("testdata/remote-commands.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g boxGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.RemoteCommands) == 0 || len(g.Refusals) == 0 || len(g.ShlexQuote) == 0 ||
		len(g.Encoded) == 0 || len(g.Parse) == 0 {
		t.Fatal("golden file has an empty section")
	}
	return g
}

// goldenArgs reads a golden case's args through the strict decoder, so the
// permit body holds the same values the engine would hand RemoteCommand.
func goldenArgs(t *testing.T, raw json.RawMessage) BoxArgs {
	t.Helper()
	v, err := decodeStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	m := v.(map[string]any)
	var a BoxArgs
	if s, ok := m["sha256"].(string); ok {
		a.SHA256 = s
	}
	if s, ok := m["transaction"].(string); ok {
		a.Transaction = s
	}
	if p, ok := m["permit"].(map[string]any); ok {
		a.Permit = p
	}
	return a
}

// goldenDrain is the one deliberate divergence from the script's drain
// command (held floor capability ruling, 2026-11-10): the verb always names
// the acknowledgement population, so the script's drain rows run with an
// empty list and gain "--peers= " before the transaction.
func goldenDrain(verb string, a BoxArgs, command string) (BoxArgs, string) {
	if verb != "drain" {
		return a, command
	}
	a.Peers = []string{}
	return a, strings.Replace(command, " drain "+a.Transaction+")", " drain --peers= "+a.Transaction+")", 1)
}

func TestRemoteCommandGolden(t *testing.T) {
	g := loadBoxGolden(t)
	verbs := map[string]bool{}
	for _, c := range g.RemoteCommands {
		t.Run(c.Name, func(t *testing.T) {
			a, want := goldenDrain(c.Verb, goldenArgs(t, c.Args), c.Command)
			got, err := RemoteCommand(c.Verb, a, c.Nonce)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("command differs from the script's\n got: %s\nwant: %s", got, want)
			}
		})
		verbs[c.Verb] = true
	}
	for _, v := range []string{"status", "prepare", "permit", "revoke", "apply", "rollback", "drain",
		"drain-cancel", "fence-clear", "edge-stop"} {
		if !verbs[v] {
			t.Errorf("golden file has no %s command", v)
		}
	}
	for _, c := range g.Refusals {
		t.Run("refuse_"+c.Name, func(t *testing.T) {
			got, err := RemoteCommand(c.Verb, goldenArgs(t, c.Args), "0123456789abcdef0123456789abcdef")
			var r Refusal
			if !errors.As(err, &r) || r.Key != c.Refusal {
				t.Fatalf("got %q, %v; want refusal %s", got, err, c.Refusal)
			}
		})
	}
}

// A permit is required for the permit verb: the script's a["permit"] was a
// KeyError, which main reported as record.
func TestRemoteCommandPermitMissing(t *testing.T) {
	_, err := RemoteCommand("permit", BoxArgs{}, "0123456789abcdef0123456789abcdef")
	var r Refusal
	if !errors.As(err, &r) || r.Key != "record" {
		t.Fatalf("got %v, want record", err)
	}
}

func TestShellQuoteMatchesShlex(t *testing.T) {
	for _, c := range loadBoxGolden(t).ShlexQuote {
		if got := shellQuote(c.Input); got != c.Output {
			t.Errorf("shellQuote(%q) = %q, want %q", c.Input, got, c.Output)
		}
	}
}

func TestPythonEncodedGolden(t *testing.T) {
	for _, c := range loadBoxGolden(t).Encoded {
		v, err := decodeStrict(c.Value)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pythonEncoded(v)
		if err != nil {
			t.Fatalf("%s: %v", c.Value, err)
		}
		if string(got) != c.Output {
			t.Errorf("pythonEncoded(%s)\n got: %s\nwant: %s", c.Value, got, c.Output)
		}
	}
	if _, err := pythonEncoded(map[string]any{"x": json.Number("1.5")}); err == nil {
		t.Error("a non-integer number encoded")
	}
	if _, err := pythonEncoded("\xff"); err == nil {
		t.Error("invalid UTF-8 encoded")
	}
}

// documentPattern is the SSM document's allowedPattern for the tool's own
// commands, built as infra/modules/region-group-operator-document/main.tf
// builds it.
func documentPattern(t *testing.T) *regexp.Regexp {
	t.Helper()
	raw, err := os.ReadFile("../../infra/modules/region-group-operator-document/tool-pattern.txt")
	if err != nil {
		t.Fatal(err)
	}
	re, err := regexp.Compile("^" + strings.TrimSpace(string(raw)) + "$")
	if err != nil {
		t.Fatalf("tool-pattern.txt is not RE2: %v", err)
	}
	return re
}

func TestRemoteCommandMatchesDocumentPattern(t *testing.T) {
	re := documentPattern(t)
	g := loadBoxGolden(t)
	for _, c := range g.RemoteCommands {
		a, _ := goldenDrain(c.Verb, goldenArgs(t, c.Args), c.Command)
		got, err := RemoteCommand(c.Verb, a, c.Nonce)
		if err != nil {
			t.Fatal(err)
		}
		if !re.MatchString(got) {
			t.Errorf("%s: the document pattern refuses %s", c.Name, got)
		}
	}
	rng := rand.New(rand.NewSource(3512))
	hex := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "0123456789abcdef"[rng.Intn(16)]
		}
		return string(b)
	}
	txChars := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
	for i := 0; i < 200; i++ {
		nonce := hex(32)
		tx := string(txChars[rng.Intn(len(txChars)-1)])
		for n := rng.Intn(80); n > 0; n-- {
			tx += string(txChars[rng.Intn(len(txChars))])
		}
		refChars := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
		peers := []string{}
		for n := rng.Intn(6); n > 0; n-- {
			p := string(refChars[rng.Intn(62)])
			for m := rng.Intn(30); m > 0; m-- {
				p += string(refChars[rng.Intn(len(refChars))])
			}
			if !slices.Contains(peers, p) {
				peers = append(peers, p)
			}
		}
		a := BoxArgs{SHA256: hex(64), Transaction: tx, Peers: peers, Permit: map[string]any{
			"v": int64(1), "transaction": tx, "boot_id": hex(8) + "-\u00e9", "expires": rng.Int63(),
			"allow_rollback": rng.Intn(2) == 0}}
		for _, verb := range []string{"status", "prepare", "permit", "revoke", "apply", "rollback", "drain",
			"drain-cancel", "fence-clear", "edge-stop"} {
			got, err := RemoteCommand(verb, a, nonce)
			if err != nil {
				t.Fatalf("%s %+v: %v", verb, a, err)
			}
			if !re.MatchString(got) {
				t.Fatalf("the document pattern refuses %s", got)
			}
		}
	}
	// The pattern is not vacuous: a leading-dash transaction (which
	// RemoteCommand refuses) and an altered frame both fail it.
	drain, _ := RemoteCommand("drain", BoxArgs{Transaction: "t6", Peers: []string{"adi", "g-0123456789abcdef0123"}}, hex(32))
	for _, bad := range []string{
		strings.Replace(drain, "drain --peers=adi,g-0123456789abcdef0123 t6", "drain --peers=adi,g-0123456789abcdef0123 -t6", 1),
		strings.Replace(drain, "--peers=adi,g-0123456789abcdef0123", "--peers=adi;g-0123456789abcdef0123", 1),
		strings.Replace(drain, "--peers=adi,g-0123456789abcdef0123 ", "", 1),
		strings.Replace(drain, "3600s", "3601s", 1),
		strings.Replace(drain, "exit 77", "exit 78", 1),
		drain + "\n",
	} {
		if re.MatchString(bad) {
			t.Errorf("the document pattern accepts %s", bad)
		}
	}
}

// sameJSON compares a Go result with the script's, both read back through
// the strict decoder.
func sameJSON(t *testing.T, got any, want json.RawMessage) bool {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	g, err := decodeStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	w, err := decodeStrict(want)
	if err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(g, w)
}

func TestParseFramed(t *testing.T) {
	g := loadBoxGolden(t)
	names := map[string]bool{}
	for _, c := range g.Parse {
		names[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			got, err := ParseFramed(c.Text, c.Nonce, c.Verb)
			switch {
			case c.Uncertain != nil:
				var u Uncertain
				if !errors.As(err, &u) || u.Key != c.Uncertain.Key || !sameJSON(t, u.Details(), c.Uncertain.Details) {
					t.Fatalf("got %+v, %v; want uncertain %s %s", got, err, c.Uncertain.Key, c.Uncertain.Details)
				}
				var r Refusal
				if errors.As(err, &r) {
					t.Fatal("an uncertain outcome is also a refusal")
				}
			case c.Refusal != "":
				// V15: where the script said "remote" for a verb that exited
				// non-zero (drain keeps its own report parsing), the verb's last
				// printable line is carried
				// (remote_said), when there is one.
				want, detail := c.Refusal, ""
				if want == "remote" && c.Verb != "drain" {
					if m := framedBody(c.Text, c.Nonce); m != nil && m[2] != "0" {
						if detail = remoteDetail(m[1]); detail != "" {
							want = "remote_said"
						}
					}
				}
				var r Refusal
				if !errors.As(err, &r) || r.Key != want || (want == "remote_said" && r.Args["detail"] != detail) {
					t.Fatalf("got %+v, %v; want refusal %s %q", got, err, want, detail)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if got.Verb != c.Verb {
					t.Fatalf("verb %q, want %q", got.Verb, c.Verb)
				}
				if !sameJSON(t, got.Value, c.Result) {
					raw, _ := json.Marshal(got.Value)
					t.Fatalf("result differs from the script's\n got: %.300s\nwant: %.300s", raw, c.Result)
				}
			}
		})
	}
	// The brief's cases, pinned by name so a regenerated golden keeps them.
	for _, n := range []string{"status_two_frames", "drain_two_frames", "drain_timeout", "status_over_cap",
		"status_over_cap_multibyte", "drain_last_report", "drain_cancel_refused_long", "edge_stop_ok",
		"status_crlf", "drain_crlf"} {
		if !names[n] {
			t.Errorf("golden file lost case %s", n)
		}
	}
}

func TestParseFramedTypedFields(t *testing.T) {
	const n = "0123456789abcdef0123456789abcdef"
	frame := func(body, code string) string {
		return "\n" + n + ":BEGIN\n" + body + "\n" + n + ":END:" + code + "\n"
	}
	r, err := ParseFramed(frame("x\n{\"v\":1,\"result\":\"ok\"}", "1"), n, "drain")
	if err != nil || r.Exit != 1 || r.Report["result"] != "ok" {
		t.Fatalf("drain: %+v %v", r, err)
	}
	r, err = ParseFramed(frame("no report", "0"), n, "drain")
	if err != nil || r.Exit != 0 || r.Report != nil {
		t.Fatalf("drain without report: %+v %v", r, err)
	}
	r, err = ParseFramed(frame(" refused ", "1"), n, "drain-cancel")
	if err != nil || r.Exit != 1 || r.Detail != "refused" {
		t.Fatalf("drain-cancel: %+v %v", r, err)
	}
	r, err = ParseFramed(frame("MainPID=7\nActiveState=active", "0"), n, "edge-stop")
	if err != nil || r.MainPID != 7 || r.ActiveState != "active" {
		t.Fatalf("edge-stop: %+v %v", r, err)
	}
	if _, ok := r.Status(); ok {
		t.Fatal("edge-stop result read as a status")
	}
	_, err = ParseFramed(frame("{}", "0"), n, "bogus")
	var ref Refusal
	if !errors.As(err, &ref) || ref.Key != "unsupported" {
		t.Fatalf("unknown verb: %v", err)
	}
}

// TestParseFramedDrainCap pins the 1 MiB drain body cap (kept out of the
// golden file for size): exactly 1 MiB parses, one byte more is remote.
func TestParseFramedDrainCap(t *testing.T) {
	const n = "0123456789abcdef0123456789abcdef"
	report := `{"v":1,"result":"ok"}`
	at := strings.Repeat("x", 1<<20-len(report)-1) + "\n" + report
	if len(at) != 1<<20 {
		t.Fatal(len(at))
	}
	frame := func(body string) string { return "\n" + n + ":BEGIN\n" + body + "\n" + n + ":END:0\n" }
	r, err := ParseFramed(frame(at), n, "drain")
	if err != nil || r.Report["result"] != "ok" {
		t.Fatalf("at the cap: %v", err)
	}
	_, err = ParseFramed(frame("x"+at), n, "drain")
	var ref Refusal
	if !errors.As(err, &ref) || ref.Key != "remote" {
		t.Fatalf("over the cap: %v", err)
	}
	// Exit 124 is uncertain whatever the body size.
	_, err = ParseFramed("\n"+n+":BEGIN\n"+"x"+at+"\n"+n+":END:124\n", n, "drain")
	var u Uncertain
	if !errors.As(err, &u) || !u.Timeout {
		t.Fatalf("124 over the cap: %v", err)
	}
}

// The script decoded the session's bytes as UTF-8 before matching; bytes
// that do not decode stopped it with the record text.
func TestParseFramedInvalidUTF8(t *testing.T) {
	const n = "0123456789abcdef0123456789abcdef"
	_, err := ParseFramed("\n"+n+":BEGIN\n{\"v\":\"\xff\"}\n"+n+":END:0\n", n, "status")
	var r Refusal
	if !errors.As(err, &r) || r.Key != "record" {
		t.Fatalf("got %v, want record", err)
	}
}

func TestBoxStatus(t *testing.T) {
	raw := `{"v":1,"iid":"i-0123456789abcdef0","boot_id":"b","account":"1","region":"r","group":"g",
	"config_digest":"c","box_ref":"g-1","binary_sha256":"s","binary_error":null,"unknown":[1],
	"edge":{"state":"known","pid":42,"start_time":"t","started_at":"2026-11-09T00:00:00Z","identity":"x","extra":true},
	"permit":{"state":"present","transaction":"t6","action":"apply","expires":1762700000.0,"consumed":false,"accepted":true},
	"health":{"state":"healthy","code":200},
	"fence":{"state":"present","transaction":"t6","error":null},
	"drain":{"state":"idle","incarnation":"i","transaction":null,"step":"move","result":"ok"}}`
	v, err := decodeStrict([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s, ok := DecodeBoxStatus(v)
	if !ok {
		t.Fatal("not a status")
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	checks := []struct {
		got, want any
	}{
		{*s.V, int64(1)}, {str(s.IID), "i-0123456789abcdef0"}, {str(s.BootID), "b"}, {str(s.Account), "1"},
		{str(s.Region), "r"}, {str(s.Group), "g"}, {str(s.ConfigDigest), "c"}, {str(s.BoxRef), "g-1"},
		{str(s.BinarySHA256), "s"}, {s.BinaryError == nil, true},
		{str(s.Edge.State), "known"}, {*s.Edge.PID, int64(42)}, {str(s.Edge.StartTime), "t"},
		{str(s.Edge.StartedAt), "2026-11-09T00:00:00Z"}, {str(s.Edge.Identity), "x"}, {s.Edge.Raw["extra"], true},
		{str(s.Permit.State), "present"}, {str(s.Permit.Transaction), "t6"}, {str(s.Permit.Action), "apply"},
		{*s.Permit.Expires, int64(1762700000)}, {*s.Permit.Consumed, false}, {*s.Permit.Accepted, true},
		{s.Permit.RollbackConsumed == nil, true},
		{str(s.Health.State), "healthy"}, {*s.Health.Code, int64(200)},
		{str(s.Fence.State), "present"}, {str(s.Fence.Transaction), "t6"},
		{str(s.Drain.State), "idle"}, {str(s.Drain.Incarnation), "i"}, {s.Drain.Transaction == nil, true},
		{str(s.Drain.Step), "move"}, {str(s.Drain.Result), "ok"},
		{fmt.Sprint(s.Raw["unknown"]), "[1]"},
	}
	for i, c := range checks {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("check %d: got %#v, want %#v", i, c.got, c.want)
		}
	}

	// Wrong types read as absent, except that integers compare as Python's
	// == does (True is 1, 1.0 is 1), and a non-object section is nil.
	v, _ = decodeStrict([]byte(`{"v":true,"iid":7,"permit":[],"health":{"code":"200"},"edge":{"pid":1.5},` +
		`"fence":{"state":"absent","transaction":1}}`))
	s, ok = DecodeBoxStatus(v)
	if !ok || s.V == nil || *s.V != 1 || s.IID != nil || s.Permit != nil || s.Health.Code != nil ||
		s.Edge.PID != nil || s.Fence.Transaction != nil || s.Drain != nil {
		t.Fatalf("lenient read: %+v", s)
	}
	if _, ok := DecodeBoxStatus([]any{}); ok {
		t.Fatal("a list read as a status")
	}

	r, err := ParseFramed("\nN:BEGIN\n"+raw+"\nN:END:0\n", "N", "status")
	if err != nil {
		t.Fatal(err)
	}
	if s, ok := r.Status(); !ok || *s.Health.Code != 200 {
		t.Fatalf("Status(): %+v %v", s, ok)
	}
}

func TestUncertainDetails(t *testing.T) {
	code := 255
	for _, c := range []struct {
		u    Uncertain
		want string
	}{
		{Uncertain{Key: "remote", Timeout: true}, `{"timeout":true}`},
		{Uncertain{Key: "remote"}, `{}`},
		{Uncertain{Key: "api", ExitCode: &code, OutputTooLarge: true}, `{"exit_code":255,"output_too_large":true}`},
		{Uncertain{Key: "api", OutputTooLarge: true}, `{"output_too_large":true}`},
	} {
		got, err := pythonEncoded(c.u.Details())
		if err != nil || string(got) != c.want {
			t.Errorf("%+v: %s %v, want %s", c.u, got, err, c.want)
		}
		if c.u.Error() != Text(c.u.Key) {
			t.Errorf("%+v: message %q", c.u, c.u.Error())
		}
	}
}

// drain always names its acknowledgement population: the exact --peers
// argument, and refusals for no list, a bad reference, a duplicate and too
// many boxes (held floor capability ruling, 2026-11-10).
func TestRemoteCommandDrainPeers(t *testing.T) {
	nonce := "0123456789abcdef0123456789abcdef"
	got, err := RemoteCommand("drain", BoxArgs{Transaction: "t6", Peers: []string{"adi", "g-0123456789abcdef0123", "edge.b_1"}}, nonce)
	if err != nil || !strings.Contains(got, "(/usr/bin/timeout --signal=TERM --kill-after=30s 3600s /opt/carlos/carlos system group-maintenance drain --peers=adi,g-0123456789abcdef0123,edge.b_1 t6);") {
		t.Fatalf("got %s, %v", got, err)
	}
	many := make([]string, MaxDrainPeers+1)
	for i := range many {
		many[i] = fmt.Sprintf("b%d", i)
	}
	for name, peers := range map[string][]string{
		"no list": nil, "blank": {""}, "comma": {"a,b"}, "space": {"a b"}, "dash first": {"-a"},
		"quote": {"a'b"}, "duplicate": {"adi", "adi"}, "too many": many,
	} {
		if _, err := RemoteCommand("drain", BoxArgs{Transaction: "t6", Peers: peers}, nonce); refusalKey(err) != "record" {
			t.Errorf("%s: %v, want record", name, err)
		}
	}
	if _, err := RemoteCommand("drain", BoxArgs{Transaction: "t6", Peers: many[:MaxDrainPeers]}, nonce); err != nil {
		t.Errorf("%d peers: %v", MaxDrainPeers, err)
	}
}

// framedBody is ParseFramed's single frame match (body, exit code), or nil.
func framedBody(text, nonce string) []string {
	frame := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(nonce) + `:BEGIN\r?\n(.*?)\r?\n` +
		regexp.QuoteMeta(nonce) + `:END:([0-9]+)(?:\r?\n|$)`)
	m := frame.FindAllStringSubmatch(text, -1)
	if len(m) != 1 {
		return nil
	}
	return m[0]
}

// The member's own refusal reaches the operator: the last non-empty line,
// non-printable characters (an escape sequence, a bell) made
// spaces, cut to cancelDetail characters; nothing printable keeps "remote".
func TestRemoteDetail(t *testing.T) {
	nonce := strings.Repeat("a", 32)
	frame := func(body, code string) string {
		return "noise\n" + nonce + ":BEGIN\n" + body + "\n" + nonce + ":END:" + code + "\n"
	}
	_, err := ParseFramed(frame("staging\nprepare: pointer artifact does not match requested digest", "1"), nonce, "prepare")
	var r Refusal
	if !errors.As(err, &r) || r.Key != "remote_said" || r.Args["detail"] != "prepare: pointer artifact does not match requested digest" {
		t.Fatalf("prepare refusal: %v", err)
	}
	if got := r.Error(); got != "The command on the member failed: prepare: pointer artifact does not match requested digest" {
		t.Fatalf("text %q", got)
	}
	_, err = ParseFramed(frame("\x1b[31mred\x1b[0m\x07 bad", "1"), nonce, "apply")
	if !errors.As(err, &r) || r.Args["detail"] != "[31mred [0m bad" {
		t.Fatalf("escapes: %q", r.Args["detail"])
	}
	_, err = ParseFramed(frame(strings.Repeat("x", cancelDetail+10)+"END", "1"), nonce, "apply")
	if !errors.As(err, &r) || len([]rune(r.Args["detail"])) != cancelDetail || !strings.HasSuffix(r.Args["detail"], "END") {
		t.Fatalf("long: %d", len(r.Args["detail"]))
	}
	_, err = ParseFramed(frame(" \t\x00", "1"), nonce, "apply")
	if !errors.As(err, &r) || r.Key != "remote" {
		t.Fatalf("blank: %v", err)
	}
}
