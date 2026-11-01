package interactive

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"golang.org/x/net/websocket"
)

// The frame kinds. Every frame is one binary WebSocket message: the kind
// byte, then its payload.
const (
	KindData   byte = 'd' // terminal bytes, either way
	KindResize byte = 'r' // ResizePayload, CLI to box
	KindAlive  byte = 'k' // keepalive, empty, either way
	KindOpen   byte = 'o' // an Open, CLI to console
	KindStatus byte = 's' // a Status, console to CLI
	KindEnd    byte = 'x' // an End, the last frame
)

var (
	// ErrFrameTooBig is SendFrame's refusal of a frame over its bound. The
	// receiving end refuses one with websocket.ErrFrameTooLarge.
	ErrFrameTooBig = errors.New("interactive: frame over the size limit")
	// ErrBadFrame is Receive's refusal of an empty or non-binary message.
	ErrBadFrame = errors.New("interactive: not a binary frame with a kind")
)

// Send sends one session frame, bounded by MaxFrame.
func Send(ws *websocket.Conn, kind byte, payload []byte) error {
	return SendFrame(ws, kind, payload, MaxFrame)
}

// SendFrame sends kind and payload as one binary message, refusing with
// ErrFrameTooBig, before writing anything, a frame whose kind byte and
// payload together exceed maxFrame.
func SendFrame(ws *websocket.Conn, kind byte, payload []byte, maxFrame int) error {
	if 1+len(payload) > maxFrame {
		return ErrFrameTooBig
	}
	msg := make([]byte, 1+len(payload))
	msg[0] = kind
	copy(msg[1:], payload)
	return websocket.Message.Send(ws, msg)
}

// SendJSON sends v, JSON-encoded, as one session frame of kind.
func SendJSON(ws *websocket.Conn, kind byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return Send(ws, kind, b)
}

// Receive reads one frame: exactly one complete WebSocket message, one
// unfragmented binary frame, whose first byte is the kind.
//
// It reads at the frame level, through x/net's own frame reader, because
// x/net's message codecs neither check the FIN bit (a fragmented message
// would surface as several messages, each bounded alone) nor check that a
// payload arrived whole (a frame cut short would read as a short success).
// So:
//   - a frame without FIN, a continuation, a text frame, a frame with a
//     reserved bit set and an empty frame are ErrBadFrame;
//   - a frame over the connection's MaxPayloadBytes (set by Dial,
//     DialFrame and NewServer) is websocket.ErrFrameTooLarge, before any of
//     its payload is read;
//   - a payload that ends before its declared length is an error wrapping
//     io.ErrUnexpectedEOF;
//   - pings are answered and pongs skipped, and a close is io.EOF, as x/net
//     does.
//
// After any error the connection is done: the caller closes it. Receive is
// the connection's only reader; it must not be mixed with ws.Read or a
// websocket.Codec's Receive, and only one goroutine may call it at a time.
func Receive(ws *websocket.Conn) (kind byte, payload []byte, err error) {
	for {
		fr, err := ws.NewFrameReader()
		if err != nil {
			return 0, nil, err
		}
		// The raw header, read before HandleFrame discards it and rewrites
		// a continuation's opcode to the message's.
		var hdr []byte
		if h := fr.HeaderReader(); h != nil {
			if hdr, err = io.ReadAll(h); err != nil {
				return 0, nil, err
			}
		}
		length, ok := declaredLength(hdr)
		if !ok {
			return 0, nil, ErrBadFrame
		}
		// HandleFrame enforces the masking rule for this end, answers a
		// ping, skips a pong and turns a close into io.EOF.
		f, err := ws.HandleFrame(fr)
		if err != nil {
			return 0, nil, err
		}
		if f == nil {
			continue
		}
		fin, rsv, op := hdr[0]&0x80 != 0, hdr[0]&0x70, hdr[0]&0x0f
		if !fin || rsv != 0 || op != websocket.BinaryFrame || length == 0 {
			return 0, nil, ErrBadFrame
		}
		limit := ws.MaxPayloadBytes
		if limit == 0 {
			limit = websocket.DefaultMaxPayloadBytes
		}
		if length > int64(limit) {
			return 0, nil, websocket.ErrFrameTooLarge
		}
		msg := make([]byte, length)
		if _, err := io.ReadFull(f, msg); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return 0, nil, fmt.Errorf("interactive: frame cut short: %w", err)
		}
		return msg[0], msg[1:], nil
	}
}

// declaredLength reads the payload length from a raw frame header (RFC 6455
// §5.2): 7 bits, or 16 or 63 bits after the markers 126 and 127.
func declaredLength(hdr []byte) (int64, bool) {
	if len(hdr) < 2 {
		return 0, false
	}
	switch n := hdr[1] & 0x7f; n {
	case 126:
		if len(hdr) < 4 {
			return 0, false
		}
		return int64(binary.BigEndian.Uint16(hdr[2:4])), true
	case 127:
		if len(hdr) < 10 {
			return 0, false
		}
		return int64(binary.BigEndian.Uint64(hdr[2:10]) &^ (1 << 63)), true
	default:
		return int64(n), true
	}
}

// ResizePayload is a KindResize payload: cols then rows, each a big-endian
// uint16.
func ResizePayload(cols, rows uint16) []byte {
	p := make([]byte, 4)
	binary.BigEndian.PutUint16(p[0:2], cols)
	binary.BigEndian.PutUint16(p[2:4], rows)
	return p
}

// ParseResize reads a KindResize payload. ok is false unless p is exactly 4
// bytes and both dimensions are in 1..1000.
func ParseResize(p []byte) (cols, rows uint16, ok bool) {
	if len(p) != 4 {
		return 0, 0, false
	}
	cols = binary.BigEndian.Uint16(p[0:2])
	rows = binary.BigEndian.Uint16(p[2:4])
	if cols < 1 || cols > MaxCols || rows < 1 || rows > MaxRows {
		return 0, 0, false
	}
	return cols, rows, true
}

// NewServer is the WebSocket server every session door uses. Its handshake
// accepts only a client that offers Subprotocol, and answers with it. It
// does not check Origin, because every route behind it authenticates by
// header. h starts with the connection bounded at MaxFrame; a run relay
// handler raises ws.MaxPayloadBytes to RunMaxFrame itself.
func NewServer(h func(*websocket.Conn)) websocket.Server {
	return websocket.Server{
		Handshake: func(c *websocket.Config, _ *http.Request) error {
			if !slices.Contains(c.Protocol, Subprotocol) {
				return websocket.ErrBadWebSocketProtocol
			}
			c.Protocol = []string{Subprotocol}
			return nil
		},
		Handler: func(ws *websocket.Conn) {
			ws.MaxPayloadBytes = MaxFrame
			h(ws)
		},
	}
}

// Dial opens a session connection bounded at MaxFrame.
func Dial(ctx context.Context, url, origin string, header http.Header) (*websocket.Conn, error) {
	return DialFrame(ctx, url, origin, header, MaxFrame)
}

// ErrNoSubprotocol is DialFrame's refusal of a server that did not answer
// with exactly Subprotocol.
var ErrNoSubprotocol = errors.New("interactive: the server did not choose " + Subprotocol)

// DialFrame opens a connection to url (ws or wss) offering Subprotocol,
// with header sent on the upgrade request, receiving frames of at most
// maxFrame bytes. TLS offers only http/1.1, since the upgrade is an
// HTTP/1.1 request.
//
// x/net's client accepts a response that names no subprotocol at all, so
// DialFrame keeps the handshake response's bytes and refuses
// (ErrNoSubprotocol) unless it carries exactly one Sec-WebSocket-Protocol
// of Subprotocol.
func DialFrame(ctx context.Context, url, origin string, header http.Header, maxFrame int) (*websocket.Conn, error) {
	cfg, err := websocket.NewConfig(url, origin)
	if err != nil {
		return nil, err
	}
	if header != nil {
		cfg.Header = header.Clone()
	}
	cfg.Protocol = []string{Subprotocol}
	cfg.TlsConfig = &tls.Config{NextProtos: []string{"http/1.1"}}

	raw, err := dialTransport(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return handshake(ctx, cfg, raw, maxFrame)
}

// handshake is DialFrame's upgrade over raw, which it owns: closed on any
// failure. What it reads before the upgrade is done is bounded at
// maxHandshake (handshakeRecorder), so a refusal with a huge or endless
// body ends by size, not only at ctx's deadline.
func handshake(ctx context.Context, cfg *websocket.Config, raw net.Conn, maxFrame int) (*websocket.Conn, error) {
	rec := &handshakeRecorder{Conn: raw}
	if dl, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	ws, err := websocket.NewClient(cfg, rec)
	if !stop() {
		raw.Close()
		return nil, ctx.Err()
	}
	if errors.Is(err, websocket.ErrBadStatus) {
		rec.stopped = true
		raw.Close()
		err = readRefusal(rec)
		return nil, err
	}
	if err == nil {
		err = raw.SetDeadline(time.Time{})
	}
	rec.stopped = true
	if err == nil {
		err = negotiated(rec.buf.Bytes())
	}
	if err != nil {
		raw.Close()
		return nil, err
	}
	ws.MaxPayloadBytes = maxFrame
	return ws, nil
}

// RefusedError is DialFrame's error for a server that answered the upgrade
// request with an HTTP response other than 101: its status, its headers
// and up to MaxRefusalBody bytes of its body, so a caller can show the
// door's own refusal without asking again. It matches
// websocket.ErrBadStatus.
type RefusedError struct {
	Status int
	Header http.Header
	Body   []byte
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("interactive: the server refused the upgrade with status %d", e.Status)
}

func (e *RefusedError) Unwrap() error { return websocket.ErrBadStatus }

// MaxRefusalBody bounds the body a RefusedError keeps.
const MaxRefusalBody = 64 << 10

// readRefusal reads again the refusal x/net turned into ErrBadStatus. x/net
// read the response's head through rec and then drained its body (closing
// it reads it to the end), so rec's copy is the whole response up to
// maxHandshake, where the drain was stopped; a body cut there is kept as it
// came, up to MaxRefusalBody. A body that stalls holds x/net's drain until
// the dial's context ends, as any stalled handshake does.
func readRefusal(rec *handshakeRecorder) error {
	resp, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(rec.buf.Bytes())), nil)
	if err != nil {
		return websocket.ErrBadStatus
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxRefusalBody))
	return &RefusedError{Status: resp.StatusCode, Header: resp.Header, Body: body}
}

// dialTransport opens the TCP or TLS connection cfg.Location names, as
// x/net's own dial does.
func dialTransport(ctx context.Context, cfg *websocket.Config) (net.Conn, error) {
	u := cfg.Location
	port := u.Port()
	switch {
	case port != "":
	case u.Scheme == "ws":
		port = "80"
	case u.Scheme == "wss":
		port = "443"
	}
	addr := net.JoinHostPort(u.Hostname(), port)
	d := &net.Dialer{}
	switch u.Scheme {
	case "ws":
		return d.DialContext(ctx, "tcp", addr)
	case "wss":
		return (&tls.Dialer{NetDialer: d, Config: cfg.TlsConfig}).DialContext(ctx, "tcp", addr)
	}
	return nil, websocket.ErrBadScheme
}

// maxHandshake bounds what the handshake reads from the connection, and
// so what handshakeRecorder keeps: MaxRefusalBody and room for a
// response's head.
const maxHandshake = MaxRefusalBody + 16<<10

// errHandshakeTooBig is handshakeRecorder's read past maxHandshake.
var errHandshakeTooBig = errors.New("interactive: the handshake response is over its size limit")

// handshakeRecorder keeps a copy of every byte read until stopped, so
// DialFrame can read the handshake response x/net does not return, and
// reads no more than maxHandshake bytes before then: x/net drains a
// refusal's body, and a Read past the bound fails instead, which ends the
// drain. It may keep the start of the first frames too; negotiated reads
// only the response's head.
type handshakeRecorder struct {
	net.Conn
	buf     bytes.Buffer
	stopped bool
}

func (r *handshakeRecorder) Read(p []byte) (int, error) {
	if r.stopped {
		return r.Conn.Read(p)
	}
	room := maxHandshake - r.buf.Len()
	if room <= 0 {
		return 0, errHandshakeTooBig
	}
	n, err := r.Conn.Read(p[:min(len(p), room)])
	r.buf.Write(p[:n])
	return n, err
}

func negotiated(resp []byte) error {
	r, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(resp)), nil)
	if err != nil {
		return ErrNoSubprotocol
	}
	if got := r.Header.Values("Sec-WebSocket-Protocol"); len(got) != 1 || got[0] != Subprotocol {
		return ErrNoSubprotocol
	}
	return nil
}
