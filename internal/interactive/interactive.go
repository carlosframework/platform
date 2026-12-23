// Package interactive is what the console, the box and the CLI share about
// one interactive session (`carlos instances exec -it`, rootfs spec §5.10):
// ids, the session's object under its app's subtree, the limits, the
// messages that open and end a session, the WebSocket frame protocol
// (frames.go) and the signed grant that sends a box to the console's attach
// door (grant.go). Like package runs, it holds no policy beyond validation.
package interactive

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"io"
	"net/url"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	// Subprotocol is the WebSocket subprotocol every session connection
	// speaks; NewServer accepts no other.
	Subprotocol = "carlos-interactive/1"
	// MaxFrame bounds one session frame, kind byte included, at both ends.
	MaxFrame = 64 << 10
	// RunChunkHeader is the header of a run relay's data frame: seq as a
	// big-endian uint64, the stream byte, then 3 reserved zero bytes.
	RunChunkHeader = 12
	// RunMaxFrame is the run relay's frame bound (Task 16): the kind byte,
	// the header and one full output chunk, 262,157 bytes. Sessions keep
	// MaxFrame.
	RunMaxFrame = 1 + RunChunkHeader + runs.ChunkBytes

	KeepaliveEvery = 15 * time.Second
	KeepaliveLost  = 45 * time.Second
	// PickupWindow is how long a granted session waits for its box to
	// attach: the run design's window.
	PickupWindow = runs.PickupWindow
	IdleTimeout  = 30 * time.Minute
	// MaxDuration is the run design's maximum duration.
	MaxDuration = runs.MaxTimeout
	HangupGrace = 10 * time.Second
	OpenWait    = 10 * time.Second

	DefaultTerm              = "xterm-256color"
	DefaultCols, DefaultRows = 80, 24
	MaxCols, MaxRows         = 1000, 1000

	// HeaderToken carries the box's bearer on the attach dial.
	HeaderToken = "X-Carlos-Session-Token"
	// AttachPathPrefix is the console's box door; a session's attach URL is
	// the console origin, this prefix and the session id.
	AttachPathPrefix = "/api/box/interactive/"
	// RunAttachPathPrefix is the console's run door (Task 16, ruling R7): a
	// fleet box dials it, at the origin, this prefix and the run id, to
	// carry one run whose bucket writes the console makes.
	RunAttachPathPrefix = "/api/box/runs/"
)

// Grant kinds (Grant.Kind).
const (
	KindSession = "session"
	KindRun     = "run"
)

var idEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

var idShape = regexp.MustCompile(`^tty_[a-z2-7]{26}$`)

// NewID mints a session id from r: "tty_" and 26 lowercase base32
// characters, the encoding of 16 random bytes (128 bits), as runs.NewID
// does for a run. Production code mints with MintID; NewID takes a reader
// only so a test can supply a fixed one.
func NewID(r io.Reader) (string, error) {
	var b [16]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	return "tty_" + idEnc.EncodeToString(b[:]), nil
}

// MintID mints a session id from the operating system's cryptographic
// random source.
func MintID() (string, error) { return NewID(rand.Reader) }

// ValidID reports whether id is a session id. Every id that passes is
// exactly 30 bytes of [a-z2-7_], so it is one clean path element and one
// clean URL path segment: no slash, no dot, never empty.
func ValidID(id string) bool { return idShape.MatchString(id) }

// Prefix is where an app's session grants live: under its own subtree, so
// the owner gate maps onto them and app trash and purge sweep them.
func Prefix(acct, app string) string { return release.AppPrefix(acct, app) + "interactive/" }

// GrantKey is the object a session's signed grant is written to. It does
// not check its arguments; callers validate acct, app and id first.
func GrantKey(acct, app, id string) string { return Prefix(acct, app) + id + ".json" }

// AttachURL is the console door a box dials for session id. origin is the
// console's origin with no trailing slash.
func AttachURL(origin, id string) string { return origin + AttachPathPrefix + id }

// RunGrantKey is the object a fleet run's signed grant is written to: in the
// run's own directory, so the run sweep's delete of the run takes it too.
// It does not check its arguments; callers validate acct, app and runID
// first.
func RunGrantKey(acct, app, runID string) string { return runs.Prefix(acct, app, runID) + "grant.json" }

// RunAttachURL is the console's run door a box dials for run runID. origin
// is the console's origin with no trailing slash.
func RunAttachURL(origin, runID string) string { return origin + RunAttachPathPrefix + runID }

// ErrNotHTTP is WebSocketURL's refusal of a URL that is not http or https.
var ErrNotHTTP = errors.New("interactive: not an http or https URL")

// WebSocketURL turns an http(s) URL into the ws(s) URL that dials it:
// https becomes wss and http becomes ws. Any other scheme is refused.
func WebSocketURL(httpURL string) (string, error) {
	u, err := url.Parse(httpURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", ErrNotHTTP
	}
	if u.Host == "" {
		return "", ErrNotHTTP
	}
	return u.String(), nil
}

// Open is the CLI's first frame (KindOpen): what to run and the terminal
// it runs in. Exactly one of Argv and Process names the command.
type Open struct {
	Schema  int      `json:"schema"` // 1
	Argv    []string `json:"argv,omitempty"`
	Process string   `json:"process,omitempty"` // "" or release.ProcessConsole
	Term    string   `json:"term"`
	Cols    int      `json:"cols"`
	Rows    int      `json:"rows"`
	// Approve is 1 when the CLI can show a passkey approval prompt (Status
	// StateApproval and StateOwnerApproval). A console that gates sessions on
	// a passkey approval refuses an Open without it (RefusedApprovalNeeded);
	// an older console ignores it. The console strips it before the box gets
	// the Open.
	Approve int `json:"approve,omitempty"`
}

var (
	ErrBadSchema       = errors.New("interactive: unknown open schema")
	ErrNoCommand       = errors.New("interactive: no command and no process")
	ErrProcessWithArgv = errors.New("interactive: both a command and a process")
	ErrBadProcess      = errors.New("interactive: not the console process")
	ErrBadTerm         = errors.New("interactive: not a terminal type")
	ErrBadSize         = errors.New("interactive: terminal size outside 1 to 1000")
)

var termShape = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`)

// Normalized fills the defaults a CLI may leave out: DefaultTerm for an
// empty Term, and 80x24 when either dimension is 0.
func (o Open) Normalized() Open {
	if o.Term == "" {
		o.Term = DefaultTerm
	}
	if o.Cols == 0 || o.Rows == 0 {
		o.Cols, o.Rows = DefaultCols, DefaultRows
	}
	return o
}

// Check validates o as given; callers check o.Normalized(). An empty Term
// or a 0 dimension is refused here, not defaulted.
func (o Open) Check() error {
	if o.Schema != 1 {
		return ErrBadSchema
	}
	if o.Process != "" {
		if o.Process != release.ProcessConsole {
			return ErrBadProcess
		}
		if len(o.Argv) > 0 {
			return ErrProcessWithArgv
		}
	} else {
		if len(o.Argv) == 0 {
			return ErrNoCommand
		}
		if err := runs.CheckArgv(o.Argv); err != nil {
			return err
		}
	}
	if !termShape.MatchString(o.Term) {
		return ErrBadTerm
	}
	if o.Cols < 1 || o.Cols > MaxCols || o.Rows < 1 || o.Rows > MaxRows {
		return ErrBadSize
	}
	return nil
}

// Status is a KindStatus frame: how far the session has got before its
// command runs, and, after Started, StateSuperseded (#2090) when the
// instance moves to a newer build or restarts while the session runs.
type Status struct {
	State string `json:"state"`
	// URL, Code and Expires come with StateApproval and StateOwnerApproval:
	// the approve page's link (which carries the code), the code to compare,
	// and when the approval lapses. Every other state leaves them out.
	URL     string    `json:"url,omitempty"`
	Code    string    `json:"code,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// Build and Live come with StateSuperseded: the build the session
	// keeps running and the build its instance serves now. Every other
	// state leaves them out.
	Build string `json:"build,omitempty"`
	Live  string `json:"live,omitempty"`
}

const (
	StateWaiting  = "waiting"
	StateStarting = "starting"
	StateStarted  = "started"
	// StateApproval: the session waits for the requester's passkey
	// approval in the console, at URL.
	StateApproval = "approval"
	// StateOwnerApproval: the requester approved, and the session now waits
	// for another owner of the account, who approves at URL.
	StateOwnerApproval = "owner-approval"
	// StateSuperseded: after StateStarted, a deploy or restart switched the
	// instance to a newer build (Live) and the session keeps running its
	// own (Build) until it ends (#2090). The box sends it at most once. A
	// CLI that does not know the state ignores it.
	StateSuperseded = "superseded"
)

// End is a KindEnd frame, the last frame of a session: why it ended and,
// for EndExited, the command's exit status.
type End struct {
	Reason  string    `json:"reason"`
	Exit    int       `json:"exit"`
	Refused string    `json:"refused,omitempty"`
	Detail  string    `json:"detail,omitempty"` // a console sentence, a wake reason, a stop reason
	Started time.Time `json:"started,omitempty"`
	Ended   time.Time `json:"ended"`
	Box     string    `json:"box,omitempty"`
}

// End reasons.
const (
	EndExited      = "exited"
	EndIdle        = "idle"
	EndLimit       = "limit"
	EndHangup      = "hangup"
	EndInterrupted = "interrupted"
	EndLost        = "lost"
	EndExpired     = "expired"
	EndCancelled   = "cancelled"
	EndReplaced    = "replaced"
	EndRefused     = "refused"
)

// Why a session was refused, beside runs.Refused* (flat, claim, wake,
// incarnation, import), which End.Refused also carries.
const (
	RefusedOff  = "off"
	RefusedBusy = "busy"
	// The passkey approval refusals. Each End carries the console's sentence
	// in Detail, so a CLI that does not know the code prints it too.
	//
	// RefusedApprovalNeeded: the app needs a passkey approval per session
	// and the Open did not say the CLI can show one (an older CLI).
	RefusedApprovalNeeded = "approval-needed"
	// RefusedApprovalDenied: the request was denied in the console.
	RefusedApprovalDenied = "approval-denied"
	// RefusedApprovalExpired: nobody approved it in time.
	RefusedApprovalExpired = "approval-expired"
	// RefusedApprovalUnavailable: no approval can be had now (the console
	// cannot step up, or owner approval is on with one owner).
	RefusedApprovalUnavailable = "approval-unavailable"
	// RefusedApprovalLimit: too many approvals are waiting for this person.
	RefusedApprovalLimit = "approval-limit"
	// RefusedApprovalRevoked: authority changed while it waited (access,
	// the credential, the instance, the console process, the settings).
	RefusedApprovalRevoked = "approval-revoked"
)

// The run relay (Task 16, ruling R7): a fleet box carries one run over the
// run door, and the console makes the run's bucket writes. Its frames, in
// order:
//
//	box -> console: KindOpen, a RunHello, first and once;
//	console -> box: KindStatus, a RunPicked: RunStatePicked once the pickup
//	  CAS has landed, RunStateNotPicked when it has not;
//	box -> console, only after picked: KindData, each a RunChunkHeader (seq
//	  as a big-endian uint64, the stream byte, 3 zero bytes) and one chunk
//	  body of 1 to runs.ChunkBytes bytes; then KindEnd, a runs.Result;
//	console -> box: KindEnd, the runs.Result the console stored, once
//	  result.json has landed;
//	KindAlive both ways, as for sessions.
//
// The connection runs at RunMaxFrame at both ends.

// RunHello is the box's first frame on the run door.
type RunHello struct {
	Schema int    `json:"schema"` // 1
	Run    string `json:"run"`    // must equal the door path's id
	Box    string `json:"box"`    // the runs worker's box label, stored as RunState.Box
	// Boot is the runs worker's agent boot: newBootID(), the agent
	// process's own id, stored as RunState.BootID. It is never the kernel
	// boot id (#451) and never the record's incarnation.
	Boot string `json:"boot"`
}

// MaxRunHelloField bounds RunHello's Box and Boot.
const MaxRunHelloField = 128

// RunPicked is the console's answer to a RunHello.
type RunPicked struct {
	State    string    `json:"state"` // RunStatePicked or RunStateNotPicked
	Box      string    `json:"box,omitempty"`
	Boot     string    `json:"boot,omitempty"`
	Deadline time.Time `json:"deadline,omitempty"`
	// Why is RunNotPickedCutover when the console's lifetimes gate was
	// draining: the box forgets the run for good and never dials it again.
	Why string `json:"why,omitempty"`
}

const (
	RunStatePicked    = "picked"
	RunStateNotPicked = "not-picked"
	// RunNotPickedCutover is RunPicked.Why while the console's lifetimes
	// gate drains: the run cannot be picked before its pickup deadline.
	RunNotPickedCutover = "cutover"
)

// ErrBadRunChunk is ParseRunChunk's refusal of a payload that is not a
// chunk header and a body of 1 to runs.ChunkBytes bytes.
var ErrBadRunChunk = errors.New("interactive: not a run chunk")

// RunChunk is a KindData payload of the run relay: the header, then body.
// It does not check its arguments.
func RunChunk(seq uint64, stream byte, body []byte) []byte {
	p := make([]byte, RunChunkHeader+len(body))
	binary.BigEndian.PutUint64(p[0:8], seq)
	p[8] = stream
	copy(p[RunChunkHeader:], body)
	return p
}

// ParseRunChunk reads a run relay's KindData payload: a seq of at least 1,
// a stream of runs.StreamOut or runs.StreamErr, 3 zero bytes and a body of 1
// to runs.ChunkBytes bytes. The body aliases p.
func ParseRunChunk(p []byte) (seq uint64, stream string, body []byte, err error) {
	if len(p) <= RunChunkHeader || len(p) > RunChunkHeader+runs.ChunkBytes {
		return 0, "", nil, ErrBadRunChunk
	}
	seq = binary.BigEndian.Uint64(p[0:8])
	stream = string(p[8:9])
	if seq == 0 || (stream != runs.StreamOut && stream != runs.StreamErr) || p[9] != 0 || p[10] != 0 || p[11] != 0 {
		return 0, "", nil, ErrBadRunChunk
	}
	return seq, stream, p[RunChunkHeader:], nil
}
