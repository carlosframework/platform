// Package imagewire is the protocol between the edge and the image helper
// (edge image resize spec §8): one job per connection on a unix socket.
//
// The edge writes a request frame and then exactly SrcLen source bytes, and
// nothing after them. The worker reads all of it, writes a reply frame and,
// for a resized answer, exactly Len output bytes.
//
// The end of the connection is the proof that the worker has gone, which is
// what frees its slot. So the worker never shuts down or closes its side
// itself: the connection ends when the process does, right after the reply.
// The edge never closes first. To give up on a job it half-closes
// (CloseWrite); a worker that reads the end of its input, or any byte past
// the request, stops and exits within WorkerExitGrace, whatever it is doing.
//
// A frame is a 4-byte big-endian length, at most MaxHeader, then that many
// bytes of JSON. Unknown JSON fields are ignored, so either side may be the
// newer one.
package imagewire

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

const (
	// MaxHeader bounds a frame's JSON.
	MaxHeader = 4096
	// MaxOutput bounds a resized answer's body (§9).
	MaxOutput = 16 << 20
	// MaxSource bounds a job's source (§9).
	MaxSource = 32 << 20
	// JobTimeout bounds one job from the dial to the last output byte (§9).
	JobTimeout = 10 * time.Second
	// WorkerExitGrace is how long a worker may outlive the end of its input
	// before it forces its own exit.
	WorkerExitGrace = time.Second
)

// Version is the protocol version a Request carries.
const Version = 1

// The request ops.
const (
	OpTransform = "transform"
	OpInfo      = "info"
)

// The reply statuses. StatusInfo answers OpInfo and only OpInfo.
const (
	StatusResized     = "resized"
	StatusPassthrough = "passthrough"
	StatusTooLarge    = "too-large"
	StatusInvalid     = "invalid"
	StatusInfo        = "info"
)

// Request is what the edge asks for. A transform carries the canonical
// options without a signature, the format class and the source's length; info
// carries none of them.
type Request struct {
	V       int    `json:"v"`
	Op      string `json:"op"`
	Options string `json:"options,omitempty"`
	Class   string `json:"class,omitempty"`
	SrcLen  int64  `json:"src_len,omitempty"`
}

// Reply is the worker's answer. Type and Len describe a resized body; AVIF
// and Inputs answer info. Engine is in both: info says what the helper is,
// and a resized reply says what made the body, so the edge stores it only
// under the engine that did (edge image resize plan 2, Paul's ruling of
// 2026-12-18).
type Reply struct {
	Status string   `json:"status"`
	Type   string   `json:"type,omitempty"`
	Len    int64    `json:"len,omitempty"`
	Engine string   `json:"engine,omitempty"`
	AVIF   bool     `json:"avif,omitempty"`
	Inputs []string `json:"inputs,omitempty"`
}

func (q Request) valid() error {
	if q.V != Version {
		return fmt.Errorf("imagewire: request version %d", q.V)
	}
	switch q.Op {
	case OpTransform:
		if q.Options == "" || q.Class == "" {
			return errors.New("imagewire: transform without options or a class")
		}
		if q.SrcLen <= 0 || q.SrcLen > MaxSource {
			return fmt.Errorf("imagewire: transform of %d bytes", q.SrcLen)
		}
	case OpInfo:
		if q.SrcLen != 0 {
			return errors.New("imagewire: info with a source")
		}
	default:
		return fmt.Errorf("imagewire: unknown op %q", q.Op)
	}
	return nil
}

// valid checks a reply's shape. It does not cap Len at MaxOutput: that is
// the edge's refusal to make, and its tests send one.
func (p Reply) valid() error {
	switch p.Status {
	case StatusResized:
		if p.Len <= 0 || p.Type == "" {
			return fmt.Errorf("imagewire: resized with %d bytes of type %q", p.Len, p.Type)
		}
		if !ValidEngine(p.Engine) {
			return errors.New("imagewire: resized without a valid engine version")
		}
	case StatusPassthrough, StatusTooLarge, StatusInvalid:
		if p.Len != 0 {
			return fmt.Errorf("imagewire: %s with a body", p.Status)
		}
	case StatusInfo:
		if p.Len != 0 {
			return errors.New("imagewire: info with a body")
		}
		if !ValidEngine(p.Engine) {
			return errors.New("imagewire: info without a valid engine version")
		}
	default:
		return fmt.Errorf("imagewire: unknown status %q", p.Status)
	}
	return nil
}

// WriteRequest writes q and then exactly q.SrcLen bytes of src, which may be
// nil when there are none. A src that ends early is io.ErrUnexpectedEOF.
func WriteRequest(w io.Writer, q Request, src io.Reader) error {
	if err := q.valid(); err != nil {
		return err
	}
	if err := writeFrame(w, q); err != nil {
		return err
	}
	return copyExactly(w, src, q.SrcLen)
}

// ReadRequest reads a request frame. The caller then reads exactly SrcLen
// bytes.
func ReadRequest(r io.Reader) (Request, error) {
	var q Request
	if err := readFrame(r, &q); err != nil {
		return Request{}, err
	}
	if err := q.valid(); err != nil {
		return Request{}, err
	}
	return q, nil
}

// WriteReply writes p and then exactly p.Len bytes of out, which may be nil
// when there are none.
func WriteReply(w io.Writer, p Reply, out io.Reader) error {
	if err := p.valid(); err != nil {
		return err
	}
	if err := writeFrame(w, p); err != nil {
		return err
	}
	return copyExactly(w, out, p.Len)
}

// ReadReply reads a reply frame. For a resized reply the caller then checks
// Len against its own cap and reads exactly that many bytes. A connection
// that ends before the frame is whole is io.EOF or io.ErrUnexpectedEOF.
func ReadReply(r io.Reader) (Reply, error) {
	var p Reply
	if err := readFrame(r, &p); err != nil {
		return Reply{}, err
	}
	if err := p.valid(); err != nil {
		return Reply{}, err
	}
	return p, nil
}

// ValidEngine reports whether v may be an engine version: 1 to 64 characters
// of A-Z a-z 0-9 . _ + -. It is part of every variant's cache key.
func ValidEngine(v string) bool {
	if v == "" || len(v) > 64 {
		return false
	}
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '+', c == '-':
		default:
			return false
		}
	}
	return true
}

func writeFrame(w io.Writer, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(body) > MaxHeader {
		return fmt.Errorf("imagewire: header of %d bytes", len(body))
	}
	frame := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(body)), uint32(len(body)))
	_, err = w.Write(append(frame, body...))
	return err
}

func readFrame(r io.Reader, v any) error {
	var n [4]byte
	if _, err := io.ReadFull(r, n[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(n[:])
	if size == 0 || size > MaxHeader {
		return fmt.Errorf("imagewire: header of %d bytes", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("imagewire: header: %w", err)
	}
	return nil
}

func copyExactly(w io.Writer, r io.Reader, n int64) error {
	if n == 0 {
		return nil
	}
	if r == nil {
		return io.ErrUnexpectedEOF
	}
	if _, err := io.CopyN(w, r, n); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	return nil
}
