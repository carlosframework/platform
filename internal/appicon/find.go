package appicon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// UserAgent says bot, so an app's visit counts leave the look out.
	UserAgent = "Mozilla/5.0 (compatible; CarlosIconBot/1.0)"

	maxPage      = 256 << 10
	maxManifest  = 64 << 10
	maxRedirects = 3
	maxTries     = 3
)

// ErrNone is a site that answered and has no picture that can be used.
var ErrNone = errors.New("no icon on the site")

// Find is the icon a site's front page gives itself, as normalize returns it:
// the first that can be used of its apple-touch-icon, its web manifest's, its
// rel=icon and /favicon.ico, in that order and trying three at most. from is
// the address that answered with it.
//
// client must refuse private addresses at each connection, follow no
// redirect itself and have a timeout. Only https on its usual port is asked,
// and only a 200 is an answer, so a sign-in or password page is none.
func Find(ctx context.Context, client *http.Client, host string, normalize func(context.Context, []byte) ([]byte, error)) (icon []byte, from string, err error) {
	page, at, err := get(ctx, client, &url.URL{Scheme: "https", Host: host, Path: "/"}, maxPage, true)
	if err != nil {
		return nil, "", err
	}
	links := readLinks(page, at)
	var found []*url.URL
	add := func(us ...*url.URL) {
		for _, u := range us {
			if u != nil && !slices.ContainsFunc(found, func(f *url.URL) bool { return f.String() == u.String() }) {
				found = append(found, u)
			}
		}
	}
	add(links.apple)
	if links.manifest != nil {
		if b, at, err := get(ctx, client, links.manifest, maxManifest, false); err == nil {
			add(manifestIcon(b, at))
		}
	}
	add(links.icon, at.ResolveReference(&url.URL{Path: "/favicon.ico"}))
	for _, u := range found[:min(len(found), maxTries)] {
		b, at, err := get(ctx, client, u, MaxInput, false)
		if err == nil {
			b, err = normalize(ctx, b)
		}
		if err == nil {
			return b, at.String(), nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
	}
	return nil, "", ErrNone
}

// get reads u, following redirects, and says where the answer came from. More
// than most is an error, or cut off there when cut is set.
func get(ctx context.Context, client *http.Client, u *url.URL, most int64, cut bool) ([]byte, *url.URL, error) {
	for range maxRedirects + 1 {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if u.Scheme != "https" || u.Host == "" || u.User != nil || u.Port() != "" && u.Port() != "443" {
			return nil, nil, errors.New("not a public https address")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("User-Agent", UserAgent)
		resp, err := client.Do(req)
		if err != nil {
			return nil, nil, err
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			to, err := resp.Location()
			resp.Body.Close()
			if err != nil {
				return nil, nil, err
			}
			u = to
			continue
		case http.StatusOK:
		default:
			resp.Body.Close()
			return nil, nil, errors.New("status " + strconv.Itoa(resp.StatusCode))
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, most+1))
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if int64(len(b)) > most {
			if !cut {
				return nil, nil, ErrTooBig
			}
			b = b[:most]
		}
		return b, u, nil
	}
	return nil, nil, errors.New("too many redirects")
}

type siteLinks struct{ apple, icon, manifest *url.URL }

// readLinks reads the links in a page's head. Of several of one kind it takes
// the largest that is stated.
func readLinks(page []byte, at *url.URL) siteLinks {
	var out siteLinks
	base := at
	apple, icon := -1, -1
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return out
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		if t.DataAtom == atom.Body {
			return out
		}
		attr := map[string]string{}
		for _, a := range t.Attr {
			if _, twice := attr[a.Key]; !twice {
				attr[a.Key] = strings.TrimSpace(a.Val)
			}
		}
		if t.DataAtom != atom.Link && t.DataAtom != atom.Base || attr["href"] == "" {
			continue
		}
		u, err := base.Parse(attr["href"])
		if err != nil {
			continue
		}
		if t.DataAtom == atom.Base {
			base = u
			continue
		}
		size := largest(attr["sizes"])
		for _, rel := range strings.Fields(strings.ToLower(attr["rel"])) {
			switch rel {
			case "apple-touch-icon", "apple-touch-icon-precomposed":
				if size > apple {
					apple, out.apple = size, u
				}
			case "icon":
				if size > icon {
					icon, out.icon = size, u
				}
			case "manifest":
				if out.manifest == nil {
					out.manifest = u
				}
			}
		}
	}
}

// manifestIcon is the largest icon a web manifest lists for ordinary use,
// passing over ones that are not square or are drawn to be cropped.
func manifestIcon(b []byte, at *url.URL) (out *url.URL) {
	var m struct {
		Icons []struct{ Src, Sizes, Purpose string }
	}
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	best := 0
	for _, i := range m.Icons {
		purpose := strings.Fields(strings.ToLower(i.Purpose))
		if len(purpose) > 0 && !slices.Contains(purpose, "any") || i.Src == "" {
			continue
		}
		if size := largest(i.Sizes); size > best {
			if u, err := at.Parse(i.Src); err == nil {
				best, out = size, u
			}
		}
	}
	return out
}

// largest is the side of the largest square a sizes attribute names, 0 for
// none. "any", a drawing that scales, is larger than all of them.
func largest(sizes string) (side int) {
	for _, f := range strings.Fields(strings.ToLower(sizes)) {
		if f == "any" {
			return MaxSide + 1
		}
		w, h, _ := strings.Cut(f, "x")
		n, err := strconv.Atoi(w)
		if err == nil && w == h && n <= MaxSide {
			side = max(side, n)
		}
	}
	return side
}
