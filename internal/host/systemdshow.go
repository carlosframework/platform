package host

import (
	"errors"
	"strings"
)

// systemdShowList splits a string-list property as `systemctl show` prints
// it (DropInPaths, say), with or without --value: the strings one space
// apart, each as systemd's shell_maybe_quote(s, 0) left it. A string with
// nothing a shell would need quoted is printed as it is; any other is
// wrapped in double quotes, with a backslash before each `"`, `\`, “ ` “
// and `$` in it and every other byte as it is. So a unit name systemd
// escaped (carlos-instance@shop\x2da.example.service) comes back from a
// drop-in path as "/run/systemd/system.control/carlos-instance@shop\\x2da.example.service.d/50-IPAddressAllow.conf"
// (root-runner run 20261025T184830-a90f6c).
//
// Anything systemd does not print that way is an error: an unterminated
// quote, a backslash inside quotes before any other byte, a quote, a
// backslash or a control byte outside quotes, two spaces in a row, or a
// quoted string with no space after it. The claim checks refuse on an
// error.
func systemdShowList(value string) ([]string, error) {
	var out []string
	for i := 0; i < len(value); {
		if len(out) > 0 {
			if value[i] != ' ' {
				return nil, errors.New("systemctl show list: no space between strings")
			}
			i++
			if i == len(value) {
				return nil, errors.New("systemctl show list: a trailing space")
			}
		}
		if value[i] != '"' {
			j := strings.IndexByte(value[i:], ' ')
			if j < 0 {
				j = len(value) - i
			}
			s := value[i : i+j]
			if s == "" {
				return nil, errors.New("systemctl show list: an empty string")
			}
			for k := 0; k < len(s); k++ {
				if c := s[k]; c < ' ' || c == 127 || c == '"' || c == '\\' {
					return nil, errors.New("systemctl show list: an unquoted string systemd would have quoted")
				}
			}
			out = append(out, s)
			i += j
			continue
		}
		var b strings.Builder
		closed := false
		for i++; i < len(value); i++ {
			c := value[i]
			if c == '"' {
				closed = true
				i++
				break
			}
			if c == '\\' {
				i++
				if i == len(value) || !strings.ContainsRune("\"\\`$", rune(value[i])) {
					return nil, errors.New("systemctl show list: a backslash systemd would not have written")
				}
				c = value[i]
			}
			b.WriteByte(c)
		}
		if !closed {
			return nil, errors.New("systemctl show list: an unterminated quote")
		}
		out = append(out, b.String())
	}
	return out, nil
}
