package execsandbox

import (
	"bytes"
	"errors"
	"io"
)

const Protocol = 1
const BinaryLimit int64 = 96 << 20

var ProtocolMarker = []byte("CARLOS-EXEC-SANDBOX-PROTOCOL:1\n")
var protocolPrefix = append([]byte(nil), ProtocolMarker[:len(ProtocolMarker)-2]...)
var ErrProtocol = errors.New("exec-sandbox protocol: malformed or duplicate marker")
var ErrFloor = errors.New("exec-sandbox floor")

// ScanProtocol consumes exactly size bytes, keeping prefix overlap across chunks.
func ScanProtocol(r io.Reader, size int64) (int, error) {
	if size < 0 || size > BinaryLimit {
		return 0, ErrProtocol
	}
	buf := make([]byte, 64<<10)
	tail := make([]byte, 0, len(protocolPrefix)-1)
	found, reading, digits := false, false, false
	value := 0
	for left := size; left > 0; {
		n := int64(len(buf))
		if left < n {
			n = left
		}
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return 0, err
		}
		left -= n
		chunk := append(tail, buf[:n]...)
		for i := 0; i < len(chunk); i++ {
			if reading {
				c := chunk[i]
				if c == '\n' {
					if !digits {
						return 0, ErrProtocol
					}
					reading = false
				} else if c >= '0' && c <= '9' {
					d := int(c - '0')
					if value > (int(^uint(0)>>1)-d)/10 {
						return 0, ErrProtocol
					}
					value = value*10 + d
					digits = true
				} else {
					return 0, ErrProtocol
				}
				continue
			}
			if chunk[i] != protocolPrefix[0] {
				continue
			}
			remaining := chunk[i:]
			if len(remaining) < len(protocolPrefix) {
				if left > 0 && bytes.HasPrefix(protocolPrefix, remaining) {
					tail = append(tail[:0], remaining...)
					goto next
				}
				continue
			}
			if bytes.HasPrefix(remaining, protocolPrefix) {
				if found {
					return 0, ErrProtocol
				}
				found = true
				reading = true
				i += len(protocolPrefix) - 1
			}
		}
		tail = tail[:0]
	next:
	}
	if reading {
		return 0, ErrProtocol
	}
	return value, nil
}

func ReadProtocol(path string) (int, error) {
	f, err := openCheckedFile(path, 0, false)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return ScanProtocol(f, st.Size())
}
func AllowsBinary(effective Effective, path string) error {
	if effective == EffectiveSystemd {
		return nil
	}
	if effective != EffectiveGVisor {
		return ErrConfig
	}
	protocol, err := ReadProtocol(path)
	if err != nil {
		return err
	}
	if protocol < Protocol {
		return ErrFloor
	}
	return nil
}
