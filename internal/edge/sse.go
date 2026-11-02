package edge

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// sseMaxEvent caps the bytes held for one event in progress.
const sseMaxEvent = 64 << 10

var errSSEEventTooLarge = errors.New("edge: SSE event exceeds size cap")

// sseBlock is one event block read from a held leg's body.
type sseBlock struct {
	Raw         []byte // the block's lines normalized to "\n", ending in "\n\n"
	CommentOnly bool   // every line is a comment (starts with ':')
	HasID       bool
	ID          string // valid only when HasID; "" means the spec's reset
}

// sseReader splits an event stream into blocks. It never buffers more than
// sseMaxEvent bytes for a block, including a single over-long line.
type sseReader struct {
	br     *bufio.Reader
	first  bool // no byte read yet (BOM check pending)
	skipLF bool // previous line ended in \r; drop a directly following \n
}

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{br: bufio.NewReaderSize(r, 4096), first: true}
}

// readLine appends one line (without its terminator) to dst. Lines end in
// \r\n, \r or \n. It returns io.EOF only when no byte of a line was read, and
// io.ErrUnexpectedEOF when the stream ends mid-line. limit is the most bytes
// dst may hold after the call (the caller adds the "\n" itself).
func (s *sseReader) readLine(dst []byte, limit int) ([]byte, error) {
	got := false
	for {
		c, err := s.br.ReadByte()
		if err != nil {
			if err == io.EOF && got {
				return dst, io.ErrUnexpectedEOF
			}
			return dst, err
		}
		if s.skipLF {
			s.skipLF = false
			if c == '\n' {
				continue
			}
		}
		if s.first {
			s.first = false
			if c == 0xEF {
				if b, _ := s.br.Peek(2); len(b) == 2 && b[0] == 0xBB && b[1] == 0xBF {
					_, _ = s.br.Discard(2)
					got = true
					continue
				}
			}
		}
		got = true
		switch c {
		case '\n':
			return dst, nil
		case '\r':
			s.skipLF = true
			return dst, nil
		}
		if len(dst) >= limit {
			return dst, errSSEEventTooLarge
		}
		dst = append(dst, c)
	}
}

// Next returns the next non-empty block. A block of nothing but a blank line
// (the spec's empty event) is skipped. A partial block at EOF is dropped and
// reported as io.ErrUnexpectedEOF.
func (s *sseReader) Next() (sseBlock, error) {
	var (
		raw     []byte
		line    []byte
		blk     sseBlock
		comment = true
		lines   int
	)
	for {
		// Leave room for the line's "\n" and the block's closing "\n".
		limit := sseMaxEvent - len(raw) - 2
		if limit < 0 {
			// Only the closing blank line still fits.
			limit = 0
		}
		var err error
		line, err = s.readLine(line[:0], limit)
		if err != nil {
			if err == io.EOF && lines > 0 {
				err = io.ErrUnexpectedEOF
			}
			return sseBlock{}, err
		}
		if len(line) == 0 {
			if lines == 0 {
				continue
			}
			raw = append(raw, '\n')
			blk.Raw = raw
			blk.CommentOnly = comment
			return blk, nil
		}
		lines++
		raw = append(raw, line...)
		raw = append(raw, '\n')
		if line[0] == ':' {
			continue
		}
		comment = false
		name, value := line, []byte(nil)
		if i := bytes.IndexByte(line, ':'); i >= 0 {
			name, value = line[:i], line[i+1:]
			if len(value) > 0 && value[0] == ' ' {
				value = value[1:]
			}
		}
		if string(name) == "id" && bytes.IndexByte(value, 0) < 0 {
			blk.HasID = true
			blk.ID = string(value)
		}
	}
}
