package host

import "strings"

// Only requested values are extracted. Unrelated assignments, comments and bare
// lines never become configuration errors. Quoting and continuation follow
// systemd's EnvironmentFile grammar; later assignments replace earlier ones.
func sandboxEnvironmentValues(raw []byte) func(string) string {
	return func(want string) string {
		const (
			beforeKey = iota
			key
			beforeValue
			value
			singleQuote
			doubleQuote
			escape
			doubleEscape
			comment
		)
		state := beforeKey
		var name, text strings.Builder
		selected := false
		trailing := -1
		result := ""
		appendByte := func(c byte) {
			if selected {
				text.WriteByte(c)
			}
		}
		finish := func() {
			if selected {
				v := text.String()
				if state == value && trailing >= 0 {
					v = v[:trailing]
				}
				result = v
			}
			name.Reset()
			text.Reset()
			selected = false
			trailing = -1
			state = beforeKey
		}
		space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\r' }
		for _, c := range raw {
			if c == 0 {
				break
			}
			switch state {
			case beforeKey:
				if c == '#' || c == ';' {
					state = comment
				} else if c != '\n' && !space(c) {
					name.WriteByte(c)
					state = key
				}
			case key:
				if c == '\n' {
					name.Reset()
					state = beforeKey
				} else if c == '=' {
					selected = strings.TrimRight(name.String(), " \t\r") == want
					state = beforeValue
				} else {
					name.WriteByte(c)
				}
			case beforeValue:
				switch {
				case c == '\n':
					finish()
				case c == '\'':
					state = singleQuote
				case c == '"':
					state = doubleQuote
				case c == '\\':
					state = escape
				case !space(c):
					appendByte(c)
					state = value
				}
			case value:
				if c == '\n' {
					finish()
				} else if c == '\\' {
					trailing = -1
					state = escape
				} else {
					if space(c) {
						if trailing < 0 {
							trailing = text.Len()
						}
					} else {
						trailing = -1
					}
					appendByte(c)
				}
			case singleQuote:
				if c == '\'' {
					state = beforeValue
				} else {
					appendByte(c)
				}
			case doubleQuote:
				if c == '"' {
					state = beforeValue
				} else if c == '\\' {
					state = doubleEscape
				} else {
					appendByte(c)
				}
			case escape:
				state = value
				if c != '\n' {
					appendByte(c)
				}
			case doubleEscape:
				state = doubleQuote
				if c != '\n' {
					if c != '"' && c != '\\' && c != '`' && c != '$' {
						appendByte('\\')
					}
					appendByte(c)
				}
			case comment:
				if c == '\n' {
					state = beforeKey
				}
			}
		}
		if state != beforeKey && state != key && state != comment {
			finish()
		}
		return result
	}
}
