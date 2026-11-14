package mailer

import (
	"bytes"
	"errors"
	"strings"
)

// errNoSeparator is a message with no empty line between its header block
// and its body.
var errNoSeparator = errors.New("mailer: message has no header/body separator")

// splitHeader is raw's header block and body: the header lines up to the
// first empty line (CRLF or LF), and everything after that line, byte for
// byte. ok is false when there is no empty line.
func splitHeader(raw []byte) (header, body []byte, ok bool) {
	for i := 0; i <= len(raw); {
		j := bytes.IndexByte(raw[i:], '\n')
		if j < 0 {
			return nil, nil, false
		}
		line := raw[i : i+j]
		if len(line) == 0 || (len(line) == 1 && line[0] == '\r') {
			return raw[:i], raw[i+j+1:], true
		}
		i += j + 1
	}
	return nil, nil, false
}

// errHeaderSyntax is a header block the mailer will not interpret: one
// that SES might read differently from the mailer's own checks.
var errHeaderSyntax = errors.New("mailer: malformed header block")

// headerBlock is raw's header block, split from the body and checked
// strictly (review round 1, Task 5 P1-1). It is the one parse both the From
// check (oneFrom) and the header hygiene (StripHeaders) read, so the two,
// and SES after them, cannot disagree about which fields a message has.
//
// A header block is refused when it has:
//   - a bare CR (one not immediately before LF): a reader that splits on CR
//     would see fields this one does not;
//   - a NUL or any other control byte, or DEL; a tab is allowed only as
//     whitespace in a field's value or a continuation;
//   - a line that is neither a continuation (leading space or tab, never
//     the first line) nor a field name of printable ASCII (RFC 5322 ftext,
//     33-126 without the colon) immediately followed by ":". So "From :"
//     and "From\t:", which a lenient reader takes as From and net/mail
//     keys as "From ", are refused rather than guessed at;
//   - a line longer than 998 characters before its line ending (RFC 5322
//     §2.1.1), which a relay may fold or cut where it likes (Task 6 review);
//   - in any field, an RFC 2047 encoded word that does not decode, is in
//     a charset outside the allowlist, or decodes to a control character:
//     CR, LF, NUL and the rest; and any RFC 2231 parameter (a parameter
//     name holding "*"), refused up front (cleanFieldValue, encoded.go;
//     ruled 2026-11-14). A reader that decodes it and writes it out again
//     would otherwise write the decoded line break as a new header field.
func headerBlock(raw []byte) ([]byte, error) {
	header, _, ok := splitHeader(raw)
	if !ok {
		return nil, errNoSeparator
	}
	first := true
	// The value of the field being read, unfolded two ways: with each
	// fold's whitespace kept (RFC 5322's unfolding), and with it removed,
	// as a reader that drops the fold whole would read it. Both are
	// checked (ruled 2026-11-14).
	var name string
	var value, joined []byte
	field := func() bool { return cleanFieldValue(name, string(value)) && cleanFieldValue(name, string(joined)) }
	for i := 0; i < len(header); {
		j := bytes.IndexByte(header[i:], '\n')
		line := bytes.TrimSuffix(header[i:i+j], []byte{'\r'})
		i += j + 1
		if len(line) > maxLine {
			return nil, errHeaderSyntax
		}
		rest := line
		if line[0] == ' ' || line[0] == '\t' {
			if first {
				return nil, errHeaderSyntax
			}
			value = append(value, line...)
			joined = append(joined, bytes.TrimLeft(line, " \t")...)
		} else {
			c := bytes.IndexByte(line, ':')
			if c <= 0 {
				return nil, errHeaderSyntax
			}
			for _, b := range line[:c] {
				if b < 33 || b > 126 {
					return nil, errHeaderSyntax
				}
			}
			if !first && !field() {
				return nil, errHeaderSyntax
			}
			rest = line[c+1:]
			name = string(line[:c])
			value = append([]byte(nil), rest...)
			joined = append([]byte(nil), rest...)
		}
		for _, b := range rest {
			if (b < 0x20 && b != '\t') || b == 0x7f {
				return nil, errHeaderSyntax
			}
		}
		first = false
	}
	if !first && !field() {
		return nil, errHeaderSyntax
	}
	return header, nil
}

// maxLine is RFC 5322 §2.1.1's limit on a line, without its CRLF.
const maxLine = 998

// strippedField reports whether a header field of this name never reaches
// SES (design §5, Header hygiene): Bcc, and every X-SES-* field. SMTP
// honours X-SES-TENANT, X-SES-CONFIGURATION-SET and X-SES-MESSAGE-TAGS, and
// §9.0 found the v2 raw path honours the last two when the parameters are
// absent; the mailer always passes the parameters and strips the headers
// regardless.
func strippedField(name string) bool {
	return strings.EqualFold(name, "Bcc") || (len(name) >= 6 && strings.EqualFold(name[:6], "X-SES-"))
}

// StripHeaders removes every header field named Bcc or starting X-SES-,
// case-insensitively, together with its folded continuation lines. Only
// the header block is touched: the body, and the line separating it, are
// returned byte for byte, and so is every other header line. A message
// with no separator, or one whose header block headerBlock refuses, is an
// error: there is no field name with whitespace before its colon left to
// guess at.
func StripHeaders(raw []byte) ([]byte, error) {
	header, err := headerBlock(raw)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(raw))
	dropping := false
	for i := 0; i < len(header); {
		j := bytes.IndexByte(header[i:], '\n')
		line := header[i : i+j+1] // the header block ends in "\n" by construction
		i += j + 1
		if line[0] == ' ' || line[0] == '\t' {
			// A continuation belongs to the field above it.
			if !dropping {
				out = append(out, line...)
			}
			continue
		}
		dropping = false
		if c := bytes.IndexByte(line, ':'); c > 0 {
			if strippedField(string(line[:c])) {
				dropping = true
				continue
			}
		}
		out = append(out, line...)
	}
	return append(out, raw[len(header):]...), nil
}
