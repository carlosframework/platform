package mailer

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"
)

// The encoded text a header field may carry, checked the same way in every
// field (Task 6 review, rounds 1 and 2; ruled by Paul, 2026-11-14): RFC 2047
// encoded words, which a reader decodes for display names, subjects and
// more, are decoded here strictly and refused if they could decode into a
// line break; RFC 2231 parameters (name*=utf-8''..., name*0*=...), which a
// MIME reader decodes for file names, are refused outright. The mailer
// does not decode a message for SES; it refuses one a reader could decode
// into a new field.
//
// The check on an encoded word is byte-wise, after the transfer encoding
// (B or Q) only, so it needs no charset tables. That is sound only for a
// charset in which a C0 byte always means a C0 character, which is why the
// charsets are an exact allowlist (encodedCharset): UTF-7 (+AA0-) and
// EBCDIC (LF is 0x25) write a line break with no CR or LF byte, and are
// refused with every other charset not listed.

// encodedWordShape is anything shaped like an encoded word: "=?", a
// charset, "?", an encoding, "?", text, "?=". Whitespace is allowed
// anywhere in it, though a well-formed word has none: a lenient reader
// may still decode one that has, and such a word is refused by its
// decoding failing here.
var encodedWordShape = regexp.MustCompile(`=\?[^?]*\?[^?]*\?.*?\?=`)

// rfc2231Param is an RFC 2231 parameter in a structured MIME field (its
// name holds "*": name*=, name*0=, name*1*=, spaced or not): a "*" then
// "=" with only digits, "*" and whitespace between, anywhere in the value,
// the first parameter with no ";" before it included (Task 6 review P3).
var rfc2231Param = regexp.MustCompile(`\*[\s0-9*]*=`)

// unquoted is v with its quoted strings (RFC 5322 quoted-string, a
// backslash escaping the next character) taken out, so the parameter rule
// reads parameter names, never a quoted value: boundary="a*=b" is a
// boundary, not an RFC 2231 parameter (Task 6 review P3). An unclosed
// quote runs to the end.
func unquoted(v string) string {
	var b strings.Builder
	in := false
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case in && c == '\\':
			i++
		case c == '"':
			in = !in
			b.WriteByte(' ')
		case !in:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// mimeParamFields are the structured MIME fields whose parameters a MIME
// reader decodes (RFC 2231), lowercased: the parameter rule applies to
// them alone, so "Subject: note; x*=2 works" is admitted.
var mimeParamFields = map[string]bool{"content-type": true, "content-disposition": true}

// cleanFieldValue reports whether an unfolded header field value carries
// only clean encoded text: no RFC 2231 parameter in a structured MIME
// field (mimeParamFields), and everything shaped
// like an encoded word (=?x?x?…?=) decodes cleanly as one
// (decodeEncodedWord, cleanDecoded). Adjacent words, which a reader joins
// (RFC 2047 §6.2), need no joined check: a C0, DEL or ISO-8859 C1 byte is
// seen in its own word, and a UTF-8 character split across two words (a
// U+2028 among them) leaves each word invalid UTF-8, which is refused.
// Text with "=?" and "?=" that is not shaped
// like a word ("is a=?b then c?=d") is not one, and is admitted (ruled
// 2026-11-14): the leftmost-first match leaves nothing word-shaped behind.
func cleanFieldValue(name, v string) bool {
	if mimeParamFields[strings.ToLower(name)] && rfc2231Param.MatchString(unquoted(v)) {
		return false
	}
	if !strings.Contains(v, "=?") {
		return true
	}
	for _, w := range encodedWordShape.FindAllString(v, -1) {
		cs, raw, ok := decodeEncodedWord(w)
		if !ok || !cleanDecoded(raw, cs) {
			return false
		}
	}
	return true
}

// decodeEncodedWord decodes one encoded word ("=?cs?e?text?=") strictly:
// its charset, lowercased with any RFC 2231 language suffix ("*en")
// dropped, must be on the allowlist, its encoding B or Q, and its text
// must decode. raw is the decoded bytes, in that charset.
func decodeEncodedWord(w string) (cs string, raw []byte, ok bool) {
	parts := strings.SplitN(w[2:len(w)-2], "?", 3)
	if len(parts) != 3 {
		return "", nil, false
	}
	cs, _, _ = strings.Cut(strings.ToLower(parts[0]), "*")
	if !encodedCharset[cs] {
		return "", nil, false
	}
	switch parts[1] {
	case "b", "B":
		b, err := base64.StdEncoding.DecodeString(parts[2])
		if err != nil {
			return "", nil, false
		}
		return cs, b, true
	case "q", "Q":
		b, ok := decodeQ(parts[2])
		return cs, b, ok
	}
	return "", nil, false
}

// encodedCharset is the allowlist, by exact lowercased name: charsets in
// which every byte below 0x20 is the C0 control of that value and stands
// for nothing else, so a byte-wise check sees every line break. gb18030 is
// left out: it can encode NEL and U+2028 in bytes the check cannot read.
var encodedCharset = map[string]bool{
	"utf-8": true, "us-ascii": true,
	"iso-8859-1": true, "iso-8859-2": true, "iso-8859-3": true, "iso-8859-4": true, "iso-8859-5": true,
	"iso-8859-6": true, "iso-8859-7": true, "iso-8859-8": true, "iso-8859-9": true, "iso-8859-10": true,
	"iso-8859-11": true, "iso-8859-13": true, "iso-8859-14": true, "iso-8859-15": true, "iso-8859-16": true,
	"windows-1250": true, "windows-1251": true, "windows-1252": true, "windows-1253": true, "windows-1254": true,
	"windows-1255": true, "windows-1256": true, "windows-1257": true, "windows-1258": true,
	"iso-2022-jp": true, "shift_jis": true, "euc-jp": true, "euc-kr": true,
	"gb2312": true, "gbk": true, "big5": true, "koi8-r": true, "koi8-u": true,
}

// decodeQ is RFC 2047's Q decoding, strictly: "_" is a space, "=XX" is a
// byte in hex, and every other character is printable ASCII other than
// "?", "=" and space.
func decodeQ(text string) ([]byte, bool) {
	out := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c == '_':
			out = append(out, ' ')
		case c == '=':
			if i+2 >= len(text) {
				return nil, false
			}
			b, ok := unhex(text[i+1], text[i+2])
			if !ok {
				return nil, false
			}
			out = append(out, b)
			i += 2
		case c > ' ' && c <= '~' && c != '?':
			out = append(out, c)
		default:
			return nil, false
		}
	}
	return out, true
}

func unhex(a, b byte) (byte, bool) {
	h, ok1 := hexDigit(a)
	l, ok2 := hexDigit(b)
	return h<<4 | l, ok1 && ok2
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// cleanDecoded reports whether decoded bytes in charset cs hold no control
// character. Every charset: no C0 byte but tab, and no DEL; ESC only in
// ISO-2022-JP, whose shifts are written with it. ISO-8859-*: no byte in
// 0x80-0x9f, its C1 controls (NEL is 0x85). UTF-8: valid UTF-8, with no C1
// control and no line or paragraph separator (U+2028, U+2029). The other
// charsets on the allowlist encode none of those.
func cleanDecoded(raw []byte, cs string) bool {
	for _, b := range raw {
		switch {
		case b == '\t', b == 0x1b && cs == "iso-2022-jp":
		case b < 0x20, b == 0x7f:
			return false
		case b >= 0x80 && b <= 0x9f && strings.HasPrefix(cs, "iso-8859-"):
			return false
		}
	}
	if cs == "utf-8" {
		if !utf8.Valid(raw) {
			return false
		}
		for _, r := range string(raw) {
			if (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
				return false
			}
		}
	}
	return true
}
