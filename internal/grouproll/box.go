package grouproll

// The box protocol: the one shell command the roll tool sends a member
// through Session Manager for each maintenance verb, and the parsers for
// its framed output. Both are ports of the script (scripts/region-group-
// roll.py): AWS.remote_command builds the command, AWS.request's session
// branch matches the frame, and AWS.drain_output / AWS.edge_stop_output
// read the drain and edge-stop bodies. The command must stay byte for byte
// the script's, because the SSM document's allowedPattern
// (infra/modules/region-group-operator-document/tool-pattern.txt) accepts
// only those forms; testdata/remote-commands.golden.json holds the
// script's own output for every verb.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The script's bounds (region-group-roll.py :225-227) and the body caps
// of AWS.request and AWS.drain_output.
const (
	DrainBound    = 3600 // seconds; the box-side timeout on the drain verb
	EdgeStopBound = 120  // seconds; the box-side timeout on systemctl stop
	CancelBound   = 300  // seconds; the box-side timeout on drain --cancel

	StatusBodyCap = 8192    // bytes; status-shaped bodies
	DrainBodyCap  = 1 << 20 // bytes; the drain verb's body
	cancelDetail  = 512     // characters kept from a refused drain-cancel
)

const carlosBinary = "/opt/carlos/carlos"

var boxVerbs = map[string]bool{
	"status": true, "prepare": true, "permit": true, "revoke": true, "apply": true, "rollback": true,
	"drain": true, "drain-cancel": true, "fence-clear": true, "edge-stop": true,
}

// BoxArgs are the verb's arguments: SHA256 for prepare, Transaction for
// drain, drain-cancel and fence-clear, Permit (the permit body) for permit.
type BoxArgs struct {
	SHA256      string
	Transaction string
	Permit      map[string]any
	// Peers is drain's acknowledgement population (region HA §25.4 step
	// 1): every box the floor counted, the member excluded, read once by
	// the verb. drain refuses nil; an empty list is a floor that counted
	// no other box.
	Peers []string
}

// MaxDrainPeers bounds the boxes one drain request names (the member's
// drain socket and the session command carry the list whole).
const MaxDrainPeers = 256

// drainPeersArg is drain's --peers argument for peers: references in the
// edges-key grammar, comma separated, no duplicates, at most
// MaxDrainPeers. Every character is shell-safe. ok is false otherwise.
func drainPeersArg(peers []string) (string, bool) {
	if peers == nil || len(peers) > MaxDrainPeers {
		return "", false
	}
	seen := map[string]bool{}
	for _, p := range peers {
		if !boxRef.MatchString(p) || seen[p] {
			return "", false
		}
		seen[p] = true
	}
	return "--peers=" + strings.Join(peers, ","), true
}

// Box runs one maintenance verb on a member. Run reports each Session
// Manager session id to onSession as soon as it is seen (the engine
// journals session-opened), and returns ParseFramed's result. An
// Uncertain error with Timeout set means the session may still be running:
// the engine calls CancelSession for the last id it was told about, as the
// script's Operator.call does (:1180-1202).
type Box interface {
	Run(ctx context.Context, iid, verb string, a BoxArgs, onSession func(id string)) (BoxResult, error)
	CancelSession(ctx context.Context, id string) error
}

// Uncertain is the script's Uncertain: the call may or may not have taken
// effect. It is not a Refusal. Key names the message in Text.
type Uncertain struct {
	Key            string
	Timeout        bool
	ExitCode       *int   // set for a failed provider process (the script's api case)
	OutputTooLarge bool   // the provider's answer exceeded the 4 MiB output cap
	Bucket         string // bucket_region: the bucket whose region is unknown
}

func (u Uncertain) Error() string {
	if u.Key == "bucket_region" {
		return Text(u.Key, "bucket", u.Bucket)
	}
	return Text(u.Key)
}

// Details is the script's exc.details, as the error row records it.
func (u Uncertain) Details() map[string]any {
	d := map[string]any{}
	if u.Timeout {
		d["timeout"] = true
	}
	if u.ExitCode != nil {
		d["exit_code"] = int64(*u.ExitCode)
		d["output_too_large"] = u.OutputTooLarge
	} else if u.OutputTooLarge {
		// An SDK adapter has no process exit code, only the cap.
		d["output_too_large"] = true
	}
	if u.Bucket != "" {
		d["bucket"] = u.Bucket
	}
	return d
}

// RemoteCommand is AWS.remote_command: the full command line for the
// session document's "command" parameter.
func RemoteCommand(verb string, a BoxArgs, nonce string) (string, error) {
	if !boxVerbs[verb] {
		return "", Refusal{Key: "unsupported"}
	}
	command := carlosBinary + " system group-maintenance " + verb
	status := " && " + carlosBinary + " system group-maintenance status"
	switch verb {
	case "drain", "drain-cancel", "fence-clear":
		// groupTransactionID, and never a leading "-" (the verb's own rule).
		tx := a.Transaction
		if !TX.MatchString(tx) || strings.HasPrefix(tx, "-") {
			return "", Refusal{Key: "record"}
		}
		switch verb {
		case "drain-cancel":
			command = fmt.Sprintf("/usr/bin/timeout --signal=TERM --kill-after=30s %ds %s system group-maintenance "+
				"drain --cancel %s && %s system group-maintenance status", CancelBound, carlosBinary, tx, carlosBinary)
		case "drain":
			peers, ok := drainPeersArg(a.Peers)
			if !ok {
				return "", Refusal{Key: "record"}
			}
			command = fmt.Sprintf("/usr/bin/timeout --signal=TERM --kill-after=30s %ds %s %s %s", DrainBound, command, peers, tx)
		default:
			command += " " + tx + status
		}
	case "edge-stop":
		// Prove the process gone with systemd's own answer: MainPID 0.
		command = fmt.Sprintf("/usr/bin/timeout --signal=TERM --kill-after=10s %ds "+
			"/usr/bin/systemctl stop carlos-edge.service; "+
			"/usr/bin/systemctl show --property=MainPID --property=ActiveState "+
			"carlos-edge.service", EdgeStopBound)
	case "prepare":
		if !SHA.MatchString(a.SHA256) {
			return "", Refusal{Key: "prepare"}
		}
		command += " --sha256 " + a.SHA256
	case "permit":
		if a.Permit == nil {
			// The script's a["permit"] KeyError, reported as record.
			return "", Refusal{Key: "record"}
		}
		body, err := pythonEncoded(a.Permit)
		if err != nil {
			return "", Refusal{Key: "record"}
		}
		payload := base64.StdEncoding.EncodeToString(body)
		command = "printf %s " + shellQuote(payload) + " | base64 -d | " + command + status
	case "apply", "rollback":
		command = "/usr/bin/timeout --signal=TERM --kill-after=30s 900s " + command
	}
	// NonInteractiveCommands has no stdin. Carry only the permit in base64
	// and frame both output and status, independent of the plugin exit code.
	script := "[ \"$(id -u)\" = 0 ] || exit 77; " +
		"printf '\\n" + nonce + ":BEGIN\\n'; (" + command +
		"); result=$?; printf '\\n" + nonce + ":END:%s\\n' \"$result\""
	return "/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root /bin/sh -c " + shellQuote(script), nil
}

// shellUnsafe is shlex's _find_unsafe: anything outside [\w@%+=:,./-]
// with ASCII \w.
var shellUnsafe = regexp.MustCompile(`[^A-Za-z0-9_@%+=:,./-]`)

// shellQuote is Python's shlex.quote.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if !shellUnsafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// pythonEncoded is the script's encoded(): json.dumps(sort_keys=True,
// separators=(",", ":"), allow_nan=False) with Python's default
// ensure_ascii, so every character outside printable ASCII is a \u escape
// (a surrogate pair above U+FFFF). It takes the values the strict decoder
// produces and refuses every non-integer number (integersOnly): Python
// writes 1.0 as 1.0, where the journal encoder would write 1.
func pythonEncoded(v any) ([]byte, error) {
	n, err := integersOnly(v)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	if err := writePython(&b, n); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func writePython(b *strings.Builder, v any) error { return writePythonSep(b, v, ",", ":") }

// writePythonSep is json.dumps with the given item and key separators.
func writePythonSep(b *strings.Builder, v any, item, key string) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case json.Number:
		// Only normalize's finite non-integral form reaches here; the
		// permit encoder (integersOnly) never passes one.
		b.WriteString(string(x))
	case string:
		return writePythonString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(item)
			}
			if err := writePythonSep(b, e, item, key); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		// Byte order of UTF-8 is code point order, as Python sorts str.
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteString(item)
			}
			if err := writePythonString(b, k); err != nil {
				return err
			}
			b.WriteString(key)
			if err := writePythonSep(b, x[k], item, key); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("grouproll: cannot encode %T", v)
	}
	return nil
}

func writePythonString(b *strings.Builder, s string) error {
	if !utf8.ValidString(s) {
		return errors.New("grouproll: invalid UTF-8")
	}
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= ' ' && r <= '~':
				b.WriteRune(r)
			case r > 0xFFFF:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xD800|(r>>10)&0x3FF, 0xDC00|r&0x3FF)
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
	return nil
}

// BoxResult is one verb's parsed outcome. Value is exactly what the
// script's request returned (the engine journals it in the response row):
// the decoded body for status, prepare, permit, fence-clear and a
// drain-cancel that exited 0; {"exit", "report"} for drain;
// {"exit": 1, "detail"} for a refused drain-cancel; {"main_pid",
// "active_state"} for edge-stop; {} for revoke, apply and rollback. The
// typed fields repeat what the verb produced.
type BoxResult struct {
	Verb  string
	Value any

	Exit   int            // drain; drain-cancel (1 when refused)
	Report map[string]any // drain: the last {"v":1,...} line, nil if none
	Detail string         // refused drain-cancel: its last 512 characters

	MainPID     int64 // edge-stop
	ActiveState string
}

// Status reads Value as the box status, for the verbs whose body is the
// status (status, permit, fence-clear, and drain-cancel when it exited 0);
// false for any other verb or when the body is not an object.
func (r BoxResult) Status() (BoxStatus, bool) {
	switch {
	case r.Verb == "status", r.Verb == "permit", r.Verb == "fence-clear", r.Verb == "drain-cancel" && r.Exit == 0:
		return DecodeBoxStatus(r.Value)
	}
	return BoxStatus{}, false
}

// BoxStatus is a typed view of `carlos system group-maintenance status`
// (internal/host/group_maintenance_verbs.go groupMaintenanceStatus). Raw
// is the whole decoded object, unknown fields included; the script
// compared some sections whole (s["edge"] == after["edge"]). A field that
// is absent or of another type is nil, as the script's .get() comparisons
// then failed. Integers compare as Python's == did: true is 1 and 1.0 is 1.
// A section that is absent or not an object is nil.
type BoxStatus struct {
	V            *int64
	IID          *string
	BootID       *string
	Account      *string
	Region       *string
	Group        *string
	ConfigDigest *string
	BoxRef       *string
	Edge         *BoxProcess
	BinarySHA256 *string
	BinaryError  *string
	Permit       *BoxPermit
	Health       *BoxHealth
	Fence        *BoxFence
	Drain        *BoxDrain
	Raw          map[string]any
}

type BoxProcess struct {
	State          *string
	PID            *int64
	StartTime      *string
	StartedAt      *string
	StartedAtError *string
	Identity       *string
	Error          *string
	Raw            map[string]any
}

type BoxPermit struct {
	State            *string
	Transaction      *string
	Action           *string
	Expires          *int64
	Consumed         *bool
	Accepted         *bool
	RollbackConsumed *bool
	Error            *string
	Raw              map[string]any
}

type BoxHealth struct {
	State *string
	Code  *int64
	Error *string
	Raw   map[string]any
}

type BoxFence struct {
	State       *string
	Transaction *string
	Error       *string
	Raw         map[string]any
}

type BoxDrain struct {
	State       *string
	Incarnation *string
	Transaction *string
	Step        *string
	Result      *string
	Error       *string
	Raw         map[string]any
}

// DecodeBoxStatus reads a decoded status body; false when v is not an
// object.
func DecodeBoxStatus(v any) (BoxStatus, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return BoxStatus{}, false
	}
	s := BoxStatus{
		V: pyInt(m["v"]), IID: pyStr(m["iid"]), BootID: pyStr(m["boot_id"]), Account: pyStr(m["account"]),
		Region: pyStr(m["region"]), Group: pyStr(m["group"]), ConfigDigest: pyStr(m["config_digest"]),
		BoxRef: pyStr(m["box_ref"]), BinarySHA256: pyStr(m["binary_sha256"]),
		BinaryError: pyStr(m["binary_error"]), Raw: m,
	}
	if e, ok := m["edge"].(map[string]any); ok {
		s.Edge = &BoxProcess{State: pyStr(e["state"]), PID: pyInt(e["pid"]), StartTime: pyStr(e["start_time"]),
			StartedAt: pyStr(e["started_at"]), StartedAtError: pyStr(e["started_at_error"]),
			Identity: pyStr(e["identity"]), Error: pyStr(e["error"]), Raw: e}
	}
	if p, ok := m["permit"].(map[string]any); ok {
		s.Permit = &BoxPermit{State: pyStr(p["state"]), Transaction: pyStr(p["transaction"]),
			Action: pyStr(p["action"]), Expires: pyInt(p["expires"]), Consumed: pyBool(p["consumed"]),
			Accepted: pyBool(p["accepted"]), RollbackConsumed: pyBool(p["rollback_consumed"]),
			Error: pyStr(p["error"]), Raw: p}
	}
	if h, ok := m["health"].(map[string]any); ok {
		s.Health = &BoxHealth{State: pyStr(h["state"]), Code: pyInt(h["code"]), Error: pyStr(h["error"]), Raw: h}
	}
	if f, ok := m["fence"].(map[string]any); ok {
		s.Fence = &BoxFence{State: pyStr(f["state"]), Transaction: pyStr(f["transaction"]),
			Error: pyStr(f["error"]), Raw: f}
	}
	if d, ok := m["drain"].(map[string]any); ok {
		s.Drain = &BoxDrain{State: pyStr(d["state"]), Incarnation: pyStr(d["incarnation"]),
			Transaction: pyStr(d["transaction"]), Step: pyStr(d["step"]), Result: pyStr(d["result"]),
			Error: pyStr(d["error"]), Raw: d}
	}
	return s, true
}

func pyStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func pyBool(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

// pyInt is v as an integer when Python's == would find it equal to one:
// an integer, a bool, or a number with an integral value within int64.
func pyInt(v any) *int64 {
	var i int64
	switch x := v.(type) {
	case int64:
		i = x
	case bool:
		if x {
			i = 1
		}
	case json.Number:
		f, err := strconv.ParseFloat(string(x), 64)
		if err != nil || f < -(1<<63) || f >= 1<<63 || f != float64(int64(f)) {
			return nil
		}
		i = int64(f)
	default:
		return nil
	}
	return &i
}

// ParseFramed reads a session's output for verb: AWS.request's session
// branch (:975-990) with drain_output and edge_stop_output. text is the
// whole session output; nonce is the one RemoteCommand framed it with.
func ParseFramed(text, nonce, verb string) (BoxResult, error) {
	if !boxVerbs[verb] {
		return BoxResult{}, Refusal{Key: "unsupported"}
	}
	// The script decoded the session's bytes as UTF-8 first; bytes that
	// did not decode reached main, which printed the record text.
	if !utf8.ValidString(text) {
		return BoxResult{}, Refusal{Key: "record"}
	}
	frame := regexp.MustCompile(`(?s)` + regexp.QuoteMeta(nonce) + `:BEGIN\r?\n(.*?)\r?\n` +
		regexp.QuoteMeta(nonce) + `:END:([0-9]+)(?:\r?\n|$)`)
	match := frame.FindAllStringSubmatch(text, -1)
	if len(match) != 1 {
		return BoxResult{}, Refusal{Key: "remote"}
	}
	body, code := match[0][1], match[0][2]
	if verb == "drain" {
		return drainOutput(body, code)
	}
	if verb == "drain-cancel" && code == "1" {
		// A refused cancel keeps the fence; carry the verb's reason.
		detail := []rune(strings.TrimFunc(body, pythonSpace))
		if len(detail) > cancelDetail {
			detail = detail[len(detail)-cancelDetail:]
		}
		d := string(detail)
		return BoxResult{Verb: verb, Value: map[string]any{"exit": int64(1), "detail": d}, Exit: 1, Detail: d}, nil
	}
	if code != "0" {
		// The verb's own refusal (prepare's "pointer artifact does not
		// match requested digest", say) is the operator's best clue: carry
		// its last line, printable characters only.
		if d := remoteDetail(body); d != "" {
			return BoxResult{}, Refusal{Key: "remote_said", Args: map[string]string{"detail": d}}
		}
		return BoxResult{}, Refusal{Key: "remote"}
	}
	switch verb {
	case "edge-stop":
		return edgeStopOutput(body)
	case "status", "prepare", "permit", "fence-clear", "drain-cancel":
		if len(body) > StatusBodyCap {
			return BoxResult{}, Refusal{Key: "remote"}
		}
		v, err := decodeStrict([]byte(body))
		if err != nil {
			return BoxResult{}, Refusal{Key: "record"}
		}
		return BoxResult{Verb: verb, Value: v}, nil
	}
	return BoxResult{Verb: verb, Value: map[string]any{}}, nil
}

// remoteDetail is the tail of a failed verb's output for the operator: its
// last non-empty line, with every non-printable character replaced by a
// space and cut to its last cancelDetail characters. Empty when the
// output has no printable text.
func remoteDetail(body string) string {
	lines := pythonSplitLines(body)
	for i := len(lines) - 1; i >= 0; i-- {
		clean := strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return ' '
		}, lines[i])
		clean = strings.Join(strings.Fields(clean), " ")
		if clean == "" {
			continue
		}
		detail := []rune(clean)
		if len(detail) > cancelDetail {
			detail = detail[len(detail)-cancelDetail:]
		}
		return string(detail)
	}
	return ""
}

// drainOutput is AWS.drain_output. The verb prints its report as one JSON
// line and exits 0 only when the report's result is ok; a refusal prints
// no report. 124 is the remote timeout's: the verb was killed, the agent's
// drain goes on, so the outcome is unknown and a rerun joins it.
func drainOutput(body, code string) (BoxResult, error) {
	if code == "124" {
		return BoxResult{}, Uncertain{Key: "remote", Timeout: true}
	}
	if (code != "0" && code != "1") || len(body) > DrainBodyCap {
		return BoxResult{}, Refusal{Key: "remote"}
	}
	var report map[string]any
	for _, line := range pythonSplitLines(body) {
		line = strings.TrimFunc(line, pythonSpace)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		candidate, err := decodeStrict([]byte(line))
		if err != nil {
			continue
		}
		if m, ok := candidate.(map[string]any); ok {
			if v := pyInt(m["v"]); v != nil && *v == 1 {
				report = m
			}
		}
	}
	exit := int64(code[0] - '0')
	value := map[string]any{"exit": exit, "report": nil}
	if report != nil {
		value["report"] = report
	}
	return BoxResult{Verb: "drain", Value: value, Exit: int(exit), Report: report}, nil
}

// edgeStopOutput is AWS.edge_stop_output: exactly MainPID and ActiveState,
// once each, from systemctl show.
func edgeStopOutput(body string) (BoxResult, error) {
	props := map[string]string{}
	for _, line := range pythonSplitLines(body) {
		line = strings.TrimFunc(line, pythonSpace)
		if line == "" {
			continue
		}
		key, value, sep := strings.Cut(line, "=")
		if _, seen := props[key]; !sep || (key != "MainPID" && key != "ActiveState") || seen {
			return BoxResult{}, Refusal{Key: "remote"}
		}
		props[key] = value
	}
	pid, okPID := props["MainPID"]
	state, okState := props["ActiveState"]
	if !okPID || !okState || !mainPID.MatchString(pid) {
		return BoxResult{}, Refusal{Key: "remote"}
	}
	n, err := strconv.ParseInt(pid, 10, 64)
	if err != nil {
		return BoxResult{}, Refusal{Key: "remote"}
	}
	return BoxResult{Verb: "edge-stop", Value: map[string]any{"main_pid": n, "active_state": state},
		MainPID: n, ActiveState: state}, nil
}

var mainPID = regexp.MustCompile(`^[0-9]{1,10}$`)

// pythonSplitLines is str.splitlines(): lines end at \n, \r, \r\n, \v,
// \f, \x1c, \x1d, \x1e, \x85, U+2028 and U+2029; no trailing empty line.
func pythonSplitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			lines = append(lines, s[start:i])
			i += size
			if r == '\r' && i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}
