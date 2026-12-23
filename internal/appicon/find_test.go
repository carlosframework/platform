package appicon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

// site answers from a map of address to body. A body that starts with ">" is
// a redirect, and one that starts with "!" a status.
type site struct {
	pages map[string]string
	asked []string
}

func (s *site) RoundTrip(r *http.Request) (*http.Response, error) {
	u := r.URL.String()
	s.asked = append(s.asked, u)
	if r.Header.Get("User-Agent") != UserAgent || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
		return nil, fmt.Errorf("headers %v", r.Header)
	}
	body, ok := s.pages[u]
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r}
	switch {
	case !ok:
		res.StatusCode = http.StatusNotFound
	case strings.HasPrefix(body, ">"):
		res.StatusCode = http.StatusFound
		res.Header.Set("Location", body[1:])
	case strings.HasPrefix(body, "!"):
		_, _ = fmt.Sscan(body[1:], &res.StatusCode)
		body = `<link rel="icon" href="/gate.png">`
	}
	res.Body = io.NopCloser(strings.NewReader(body))
	return res, nil
}

func TestFind(t *testing.T) {
	const at = "https://shop.example"
	head := func(links string) string { return "<!doctype html><html><head>" + links + "</head><body>hi" }
	for name, tc := range map[string]struct {
		pages map[string]string
		want  string // the picture's bytes, "" for none
		asked int    // how many requests, 0 for any
	}{
		"apple-touch-icon first, the largest": {map[string]string{
			"/":        head(`<link rel=icon href=/i.png><link rel="apple-touch-icon" sizes="57x57" href="/57.png"><link rel="apple-touch-icon" sizes="180x180" href="/180.png">`),
			"/180.png": "pic 180", "/i.png": "pic i",
		}, "pic 180", 2},
		"then the manifest's largest square": {map[string]string{
			"/":           head(`<link rel="manifest" href="/app/m.json"><link rel="shortcut icon" href="/i.png">`),
			"/i.png":      "pic i",
			"/app/m.json": `{"icons":[{"src":"s.png","sizes":"48x48"},{"src":"l.png","sizes":"192x192 512x512"},{"src":"mask.png","sizes":"1024x1024","purpose":"maskable"},{"src":"wide.png","sizes":"900x200"}]}`,
			"/app/l.png":  "pic l",
		}, "pic l", 3},
		"a broken manifest is passed over": {map[string]string{
			"/": head(`<link rel="manifest" href="/m.json"><link rel="shortcut icon" href="/i.png">`), "/m.json": "<html>", "/i.png": "pic i",
		}, "pic i", 3},
		"a base address": {map[string]string{
			"/": head(`<base href="/v2/"><link rel="icon" href="i.png">`), "/v2/i.png": "pic i",
		}, "pic i", 2},
		"favicon.ico with no links": {map[string]string{"/": "hello", "/favicon.ico": "pic f"}, "pic f", 2},
		"links in the body are not the site's": {map[string]string{
			"/": head("") + `<link rel="icon" href="/user.png">`, "/user.png": "pic user",
		}, "", 2},
		"the next when one is no picture": {map[string]string{
			"/": head(`<link rel="apple-touch-icon" href="/a.png"><link rel="icon" href="/i.png">`), "/a.png": "<html>", "/i.png": "pic i",
		}, "pic i", 3},
		"redirects": {map[string]string{
			"/": ">/a", "/a": ">/b", "/b": ">https://www.shop.example/", "https://www.shop.example/": head(`<link rel=icon href=i.png>`), "https://www.shop.example/i.png": "pic w",
		}, "pic w", 5},
		"too many redirects":      {map[string]string{"/": ">/", "/favicon.ico": "pic f"}, "", 4},
		"redirect to http":        {map[string]string{"/": ">http://shop.example/", "http://shop.example/": "x"}, "", 1},
		"redirect to a port":      {map[string]string{"/": ">https://shop.example:8443/"}, "", 1},
		"an icon over http":       {map[string]string{"/": head(`<link rel=icon href="http://x.example/i.png">`), "http://x.example/i.png": "pic x"}, "", 2},
		"a password page":         {map[string]string{"/": "!401", "/gate.png": "pic gate"}, "", 1},
		"an app that is starting": {map[string]string{"/": "!503", "/favicon.ico": "pic f"}, "", 1},
		"too big a picture":       {map[string]string{"/": "", "/favicon.ico": "pic " + strings.Repeat("x", MaxInput)}, "", 2},
		"nothing past a long page's limit": {map[string]string{
			"/": "<head><!--" + strings.Repeat("x", maxPage) + "--><link rel=icon href=/i.png>", "/i.png": "pic i",
		}, "", 2},
		"a long page is read to its limit": {map[string]string{
			"/": head(`<link rel=icon href=/i.png>`) + strings.Repeat("x", maxPage), "/i.png": "pic i",
		}, "pic i", 2},
		"three pictures at most": {map[string]string{
			"/":            head(`<link rel="apple-touch-icon" href="/a"><link rel=manifest href=/m><link rel=icon href=/i>`),
			"/m":           `{"icons":[{"src":"/l","sizes":"any"}]}`,
			"/favicon.ico": "pic f",
		}, "", 5},
	} {
		t.Run(name, func(t *testing.T) {
			s := &site{pages: map[string]string{}}
			for k, v := range tc.pages {
				if strings.HasPrefix(k, "/") {
					k = at + k
				}
				s.pages[k] = v
			}
			client := &http.Client{Transport: s, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			got, from, err := Find(context.Background(), client, "shop.example", func(_ context.Context, b []byte) ([]byte, error) {
				if !strings.HasPrefix(string(b), "pic ") {
					return nil, ErrUnreadable
				}
				return b, nil
			})
			if string(got) != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("found %.40q (%v), want %q", got, err, tc.want)
			}
			if err == nil && s.pages[from] != tc.want {
				t.Errorf("says it came from %q", from)
			}
			if tc.asked != 0 && len(s.asked) != tc.asked {
				t.Errorf("asked %q, want %d requests", s.asked, tc.asked)
			}
		})
	}
}

func TestFindStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &site{pages: map[string]string{"https://shop.example/": `<link rel=icon href=/a><link rel=apple-touch-icon href=/b>`, "https://shop.example/b": "x"}}
	_, _, err := Find(ctx, &http.Client{Transport: s}, "shop.example", func(context.Context, []byte) ([]byte, error) {
		cancel()
		return nil, ErrUnreadable
	})
	if !errors.Is(err, context.Canceled) || len(s.asked) != 2 {
		t.Errorf("%v after %q", err, s.asked)
	}
}
