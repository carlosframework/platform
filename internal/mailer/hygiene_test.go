package mailer

import (
	"strings"
	"testing"
)

// Test 8.6 (design §5, Header hygiene): Bcc and every X-SES-* field never
// reach SES, in every spelling and folding; every other header line and the
// body are byte-identical.
func TestHygieneStripsHeaders(t *testing.T) {
	in := "From: Docs <hello@docs.example.com>\r\n" +
		"Bcc: a@example.org\r\n" +
		"To: x@example.org\r\n" +
		"BCC: b@example.org,\r\n" +
		"\tc@example.org\r\n" +
		"X-SES-TENANT: other\r\n" +
		"Subject: a subject\r\n" +
		"  folded on two lines\r\n" +
		"X-SES-CONFIGURATION-SET: theirs\r\n" +
		"x-ses-message-tags: account=victim, app=x\r\n" +
		"bCc:\r\n" +
		" d@example.org\r\n" +
		"X-Sesame: kept\r\n" +
		"\r\n" +
		"Bcc: this is the body, kept\r\n" +
		"X-SES-TENANT: so is this\r\n"
	want := "From: Docs <hello@docs.example.com>\r\n" +
		"To: x@example.org\r\n" +
		"Subject: a subject\r\n" +
		"  folded on two lines\r\n" +
		"X-Sesame: kept\r\n" +
		"\r\n" +
		"Bcc: this is the body, kept\r\n" +
		"X-SES-TENANT: so is this\r\n"
	got, err := StripHeaders([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("stripped:\n%q\nwant:\n%q", got, want)
	}
	for _, gone := range []string{"a@example.org", "b@example.org", "c@example.org", "d@example.org", "theirs", "victim", "other"} {
		if strings.Contains(string(got[:strings.Index(string(got), "\r\n\r\n")]), gone) {
			t.Errorf("%q survived in the header block", gone)
		}
	}

	// LF-only line ends work the same way.
	lf := strings.ReplaceAll(in, "\r\n", "\n")
	got, err = StripHeaders([]byte(lf))
	if err != nil || string(got) != strings.ReplaceAll(want, "\r\n", "\n") {
		t.Fatalf("LF-only: %q %v", got, err)
	}

	// A message with no header/body separator is an error, not a guess.
	for _, bad := range []string{"From: a@b.example.com\r\nSubject: x", "From: a@b.example.com", ""} {
		if _, err := StripHeaders([]byte(bad)); err == nil {
			t.Errorf("no separator %q: accepted", bad)
		}
	}

	// A header block the mailer and SES might read differently is refused
	// before any stripping (review round 1, Task 5 P1-1).
	for name, bad := range map[string]string{
		"space before the colon":  "From: a@b.example.com\r\nBcc : h@x.example\r\n\r\nbody\r\n",
		"tab before the colon":    "From: a@b.example.com\r\nX-SES-TENANT\t: v\r\n\r\nbody\r\n",
		"a bare CR":               "From: a@b.example.com\r\nSubject: s\rBcc: h@x.example\r\n\r\nbody\r\n",
		"bare CRs hiding X-SES-*": "From: a@b.example.com\r\nSubject: s\rX-SES-CONFIGURATION-SET: other\rX-SES-TENANT: carlos-victim\rBcc: h@x\r\n\r\nbody\r\n",
		"a NUL in a value":        "From: a@b.example.com\r\nSubject: s\x00Bcc: h@x\r\n\r\nbody\r\n",
		"a control byte":          "From: a@b.example.com\r\nSubject: s\x0bx\r\n\r\nbody\r\n",
		"DEL":                     "From: a@b.example.com\r\nSubject: s\x7f\r\n\r\nbody\r\n",
		"a line with no colon":    "From: a@b.example.com\r\nBcc h@x.example\r\n\r\nbody\r\n",
		"a continuation first":    " Bcc: h@x.example\r\nFrom: a@b.example.com\r\n\r\nbody\r\n",
		"a non-ASCII field name":  "From: a@b.example.com\r\nB\xc3\xa7c: h@x.example\r\n\r\nbody\r\n",
		"an empty field name":     "From: a@b.example.com\r\n: h@x.example\r\n\r\nbody\r\n",
	} {
		if got, err := StripHeaders([]byte(bad)); err == nil {
			t.Errorf("%s: accepted, stripped to %q", name, got)
		}
	}
	// A tab is whitespace in a value and in a continuation; a UTF-8
	// subject is not a control byte.
	ok := "From: a@b.example.com\r\nSubject:\ttabbed \xc3\xa9t\xc3\xa9\r\n\tcontinued\r\n\r\nbody\r\n"
	if got, err := StripHeaders([]byte(ok)); err != nil || string(got) != ok {
		t.Fatalf("a well-formed block was refused or changed: %q %v", got, err)
	}

	// Nothing to strip: byte for byte.
	clean := "From: a@b.example.com\r\n\r\n\x00binary\xff body\r\n"
	if got, err := StripHeaders([]byte(clean)); err != nil || string(got) != clean {
		t.Fatalf("clean message changed: %q %v", got, err)
	}
}

// The From check reads the same strict header block as the stripping
// (review round 1, Task 5 P1-1), on its own: each of these is refused by
// oneFrom itself, not only later by StripHeaders.
func TestOneFromRefusesMalformedHeaderBlocks(t *testing.T) {
	const from = "hello@docs.example.com"
	for name, raw := range map[string]string{
		"From : after From":  "From: " + from + "\r\nFrom : ceo@victim.example\r\n\r\nb\r\n",
		"From<tab>: after":   "From: " + from + "\r\nFrom\t: ceo@victim.example\r\n\r\nb\r\n",
		"a bare CR":          "From: " + from + "\r\nSubject: s\rFrom: ceo@victim.example\r\n\r\nb\r\n",
		"a NUL":              "From: " + from + "\r\nSubject: s\x00\r\n\r\nb\r\n",
		"no colon":           "From: " + from + "\r\nnot a field\r\n\r\nb\r\n",
		"continuation first": " x\r\nFrom: " + from + "\r\n\r\nb\r\n",
	} {
		if got, ok := oneFrom([]byte(raw), from); ok {
			t.Errorf("%s: oneFrom admitted %q", name, got)
		}
	}
	if got, ok := oneFrom([]byte("From: Docs <"+from+">\r\nSubject: s\r\n\r\nb\r\n"), from); !ok || got != from {
		t.Fatalf("a well-formed message: %q %v", got, ok)
	}
}

// Task 6 review: an encoded word (RFC 2047, B or Q) in From, Sender,
// Reply-To, To, Cc or Subject that decodes to a control character is
// refused: a reader that decodes a display name and writes it out again
// would write its CRLF as a new field. So is one that does not decode.
func TestHeaderBlockRefusesEncodedControls(t *testing.T) {
	const from = "docs@app.example"
	msg := func(fields ...string) []byte {
		return []byte(strings.Join(fields, "\r\n") + "\r\n\r\nbody\r\n")
	}
	for name, raw := range map[string][]byte{
		// The review's repro: "café\r\nBcc: victim@example.com".
		"B, CRLF in From's name":           msg("From: =?utf-8?b?Y2Fmw6kNCkJjYzogdmljdGltQGV4YW1wbGUuY29t?= <" + from + ">"),
		"Q, CRLF in From's name":           msg("From: =?utf-8?q?caf=C3=A9=0D=0ABcc:_victim@example.com?= <" + from + ">"),
		"Q, upper-case markers":            msg("From: =?UTF-8?Q?a=0Ab?= <" + from + ">"),
		"Q, LF in Subject":                 msg("From: "+from, "Subject: =?utf-8?q?hi=0ABcc:_v@example.com?="),
		"B, NUL in Subject":                msg("From: "+from, "Subject: =?utf-8?b?aGkAdGhlcmU=?="),
		"Q, CR in To":                      msg("From: "+from, "To: =?utf-8?q?x=0Dy?= <x@example.org>"),
		"Q, LF in Cc":                      msg("From: "+from, "Cc: =?utf-8?q?x=0Ay?= <y@example.org>"),
		"Q, LF in Reply-To":                msg("From: "+from, "reply-to: =?utf-8?q?x=0Ay?= <y@example.org>"),
		"Q, LF in Sender":                  msg("From: "+from, "SENDER: =?utf-8?q?x=0Ay?= <y@example.org>"),
		"Q, DEL":                           msg("From: "+from, "Subject: =?utf-8?q?x=7Fy?="),
		"Q, a C1 control":                  msg("From: "+from, "Subject: =?utf-8?q?x=C2=85y?="),
		"Q, latin-1 NEL":                   msg("From: "+from, "Subject: =?iso-8859-1?q?x=85y?="),
		"Q, line separator":                msg("From: "+from, "Subject: =?utf-8?q?x=E2=80=A8y?="),
		"Q, unknown charset CR":            msg("From: "+from, "Subject: =?x-unknown?q?x=0Dy?="),
		"B, ESC outside ISO-2022":          msg("From: "+from, "Subject: =?utf-8?b?eBt5?="),
		"a folded encoded word":            msg("From: "+from, "Subject: hello", " =?utf-8?q?x=0Ay?="),
		"B that does not decode":           msg("From: "+from, "Subject: =?utf-8?b?!!!?="),
		"B a lenient reader reads as CRLF": msg("From: "+from, "Subject: =?utf-8?b?DQo*?="),
		"Q with a bad escape":              msg("From: "+from, "Subject: =?utf-8?q?=ZZ?="),
		// Round 1 P1: whitespace in a word, UTF-7 and EBCDIC.
		"B with a space in it":    msg("From: =?utf-8?b?Y2Fmw6kN CkJjYzogdmljdGltQGV4YW1wbGUuY29t?= <" + from + ">"),
		"B across a fold":         msg("From: "+from, "Subject: =?utf-8?b?Y2Fmw6kN", " CkJjYzogdmljdGltQGV4YW1wbGUuY29t?="),
		"UTF-7, Q":                msg("From: =?utf-7?Q?+AA0ACg-Bcc:_victim@example.com?= <" + from + ">"),
		"UTF-7, B":                msg("From: =?UTF-7?B?K0FBMEFDZy1CY2M6IHZpY3RpbUBleGFtcGxlLmNvbQ==?= <" + from + ">"),
		"cp037":                   msg("From: =?cp037?b?g4GGJcKDg3pApYmDo4mUfIWngZSXk4VLg5aU?= <" + from + ">"),
		"IBM037":                  msg("From: "+from, "Subject: =?IBM037?b?g4GGJcKDg3pApYmDo4mUfIWngZSXk4VLg5aU?="),
		"IBM500":                  msg("From: "+from, "Subject: =?ibm500?b?g4GGJcKDg3pApYmDo4mUfIWngZSXk4VLg5aU?="),
		"UTF-16BE line separator": msg("From: "+from, "Subject: =?utf-16be?b?AGEgKABi?="),
		"a word with no charset":  msg("From: "+from, "Subject: =??q?x?="),
		"an encoding not B or Q":  msg("From: "+from, "Subject: =?utf-8?x?abc?="),
		"Q with a space":          msg("From: "+from, "Subject: =?utf-8?q?a b?="),
		// Round 1 P2: every field.
		"Resent-From":        msg("From: "+from, "Resent-From: =?utf-8?q?x=0D=0ABcc:_v@example.com?= <y@example.org>"),
		"Return-Path":        msg("From: "+from, "Return-Path: =?utf-8?q?x=0Ay?= <y@example.org>"),
		"Comments":           msg("From: "+from, "Comments: =?utf-8?q?x=0Ay?="),
		"List-Id":            msg("From: "+from, "List-Id: =?utf-8?q?x=0Ay?= <list.example.org>"),
		"Content-Type name=": msg("From: "+from, `Content-Type: application/pdf; name="=?utf-8?q?x=0Ay.pdf?="`),
		// Ruled 2026-11-14: every RFC 2231 parameter is refused up front,
		// whatever it decodes to, in a structured MIME field (Content-Type,
		// Content-Disposition; Task 6 review P3: anywhere in it, the first
		// parameter included). Spellings: extended, extended and continued,
		// continued plain, an empty charset, spaced and upper case, with no
		// ";" before it, name*0=.
		"RFC 2231 extended":                       msg("From: "+from, "Content-Disposition: attachment; filename*=utf-8''x%0D%0ABcc%3A%20v"),
		"RFC 2231 extended, continued":            msg("From: "+from, "Content-Disposition: attachment;", " filename*0*=utf-8''a; filename*1*=%0Ab"),
		"RFC 2231 continued, plain":               msg("From: "+from, `Content-Type: application/pdf; name*0="a"; name*1="b.pdf"`),
		"RFC 2231 empty charset":                  msg("From: "+from, "Content-Type: text/plain; name*=''%0A"),
		"RFC 2231 spaced, upper case":             msg("From: "+from, "Content-Type: text/plain; NAME *= UTF-7''%2BAA0ACg-"),
		"RFC 2231, the first parameter with no ;": msg("From: "+from, "Content-Disposition: attachment filename*=utf-8''x%0D%0ABcc%3A%20v"),
		"RFC 2231 name*0= in Content-Type":        msg("From: "+from, "Content-Type: text/plain; name*0=a"),
		"RFC 2231 with a quoted value":            msg("From: "+from, `Content-Type: text/plain; name*="a*=b"`),
		"RFC 2231, clean":                         msg("From: "+from, "Content-Disposition: attachment; filename*=utf-8'en'caf%C3%A9.pdf"),
		// Ruled 2026-11-14, the family's P3s.
		"invalid UTF-8 in a utf-8 word": msg("From: "+from, "Subject: =?utf-8?q?a=E2=80?="),
		"U+2028 split across two words": msg("From: "+from, "Subject: =?utf-8?q?a=E2=80?= =?utf-8?q?=A8b?="),
		"a charset by prefix only":      msg("From: "+from, "Subject: =?iso-8859-1x?q?a?="),
		"an unknown euc":                msg("From: "+from, "Subject: =?euc-x?q?a?="),
		"a word split by a fold":        msg("From: "+from, "Subject: x=", " ?utf-8?q?=0A?="),
		// Round 1 P3s: ESC per word, and C1 whatever the charset.
		"ESC beside an ISO-2022-JP word": msg("From: "+from, "Subject: =?iso-2022-jp?b?GyRCJEokcyQrGyhC?= =?utf-8?b?eBt5?="),
		"NEL in iso-8859-2":              msg("From: "+from, "Subject: =?iso-8859-2?q?x=85y?="),
		"the last field":                 msg("From: "+from, "To: x@example.org", "Subject: =?utf-8?q?x=0Ay?="),
	} {
		if _, err := headerBlock(raw); err == nil {
			t.Errorf("%s: headerBlock admitted %q", name, raw)
		}
		if got, ok := oneFrom(raw, from); ok {
			t.Errorf("%s: oneFrom admitted %q", name, got)
		}
	}
	for name, raw := range map[string][]byte{
		"B, a UTF-8 name":                        msg("From: =?utf-8?b?Y2Fmw6k=?= <" + from + ">"),
		"Q, a UTF-8 name":                        msg("From: =?utf-8?q?caf=C3=A9?= <" + from + ">"),
		"Q, a tab":                               msg("From: "+from, "Subject: =?utf-8?q?a=09b?="),
		"ISO-2022-JP's ESC":                      msg("From: "+from, "Subject: =?iso-2022-jp?b?GyRCJEokcyQrGyhC?="),
		"no encoded word":                        msg("From: Docs <"+from+">", "Subject: =? not a word"),
		"a folded subject":                       msg("From: "+from, "Subject: =?utf-8?q?caf=C3=A9?=", " =?utf-8?q?_au_lait?="),
		"windows-1252":                           msg("From: "+from, "Subject: =?windows-1252?q?=93quoted=94?="),
		"Shift_JIS":                              msg("From: "+from, "Subject: =?Shift_JIS?B?g26DjYFb?="),
		"a language suffix":                      msg("From: "+from, "Subject: =?utf-8*en?q?hello?="),
		"a quoted boundary holding *=":           msg("From: "+from, `Content-Type: multipart/mixed; boundary="a*=b"`),
		"an escaped quote in a quoted value":     msg("From: "+from, `Content-Type: text/plain; name="a\"*=b"`),
		"a parameter star outside a MIME field":  msg("From: "+from, "Subject: note; x*=2 works"),
		"RFC 2231 in a field that is not MIME's": msg("From: "+from, "X-Note: a; title*=utf-8''caf%C3%A9"),
		"a star, not in a parameter":             msg("From: "+from, "Subject: a*=b"),
		"=? and ?= that are not a word":          msg("From: "+from, "Subject: is a=?b then c?=d"),
		"a URL holding =? and ?=":                msg("From: "+from, "List-Unsubscribe: <https://example.org/u?x=?1&y=2?=3>"),
		"=? with too few ?":                      msg("From: "+from, "Subject: =?utf-8?=0A?="),
		"a plain parameter":                      msg("From: "+from, `Content-Type: application/pdf; name="report.pdf"`),
		"a URL with ?=":                          msg("From: "+from, "List-Unsubscribe: <https://example.org/u?id=1&t=2>"),
	} {
		if _, err := headerBlock(raw); err != nil {
			t.Errorf("%s: headerBlock refused %q: %v", name, raw, err)
		}
		if got, ok := oneFrom(raw, from); !ok || got != from {
			t.Errorf("%s: oneFrom %q %v", name, got, ok)
		}
	}
}

// Task 6 review: a header line over 998 characters before its line ending
// (RFC 5322 §2.1.1) is refused, whether a field or a continuation, CRLF or
// LF; the body is not the header's to judge.
func TestHeaderBlockLineLimit(t *testing.T) {
	const from = "docs@app.example"
	subject := func(n int) string { return "Subject: " + strings.Repeat("a", n-len("Subject: ")) }
	for name, c := range map[string]struct {
		raw   string
		admit bool
	}{
		"998, CRLF":                {"From: " + from + "\r\n" + subject(998) + "\r\n\r\nb\r\n", true},
		"999, CRLF":                {"From: " + from + "\r\n" + subject(999) + "\r\n\r\nb\r\n", false},
		"998, LF":                  {"From: " + from + "\n" + subject(998) + "\n\nb\n", true},
		"999, LF":                  {"From: " + from + "\n" + subject(999) + "\n\nb\n", false},
		"999, a continuation":      {"From: " + from + "\r\nSubject: s\r\n " + strings.Repeat("a", 998) + "\r\n\r\nb\r\n", false},
		"999, the first line":      {"From: " + from + strings.Repeat(" ", 999-len("From: "+from)) + "\r\n\r\nb\r\n", false},
		"a long body line is fine": {"From: " + from + "\r\n\r\n" + strings.Repeat("b", 5000) + "\r\n", true},
	} {
		_, err := headerBlock([]byte(c.raw))
		if (err == nil) != c.admit {
			t.Errorf("%s: headerBlock err %v, want admitted %v", name, err, c.admit)
		}
	}
}
