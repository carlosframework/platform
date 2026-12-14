package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/imageurl"
)

// The `carlos images` verbs. Not acceptance: the console is a stand-in that
// returns canned JSON; the real doors are tested in internal/console.

const (
	imgDoneReply    = `{"kid":"abcdefgh","created":true,"previous_kid":"","config":{"ok":true},"instances":[{"host":"a.shop.example.com","ok":true}],"complete":true}`
	imgRotatedReply = `{"kid":"ijklmnop","created":true,"previous_kid":"abcdefgh","config":{"ok":true},"instances":[],"complete":true}`
	imgDeletedReply = `{"kid":"","created":false,"previous_kid":"","config":{"ok":true},"instances":[],"complete":true}`
	imgPartialReply = `{"kid":"ijklmnop","created":true,"previous_kid":"abcdefgh","config":{"ok":false,"error":"Bad Gateway"},"instances":[{"host":"a.shop.example.com","ok":true},{"host":"b.shop.example.com","ok":false}],"complete":false}`
)

func imgPrinted(t *testing.T, change imagesChange, reply string) (string, bool) {
	t.Helper()
	var res apiImagesResult
	if err := json.Unmarshal([]byte(reply), &res); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	done := printImagesChange(&b, "shop", change, res)
	return b.String(), done
}

// TestImagesWire pins the three requests, and that each carries the reason.
func TestImagesWire(t *testing.T) {
	sess, got := assetsDoor(t, http.StatusOK, imgDoneReply)
	ctx, acct := context.Background(), apiAcct{Seg: "abc"}
	for _, tc := range []struct {
		call         func() (apiImagesResult, error)
		method, path string
		body         string
	}{
		{func() (apiImagesResult, error) { return sess.imagesKey(ctx, acct, "shop", false, "first key") }, http.MethodPost, "key", `{"message":"first key"}`},
		{func() (apiImagesResult, error) { return sess.imagesRotateKey(ctx, acct, "shop") }, http.MethodPost, "rotate-key", `{}`},
		{func() (apiImagesResult, error) { return sess.imagesKey(ctx, acct, "shop", true, "gone") }, http.MethodDelete, "key", ""},
	} {
		res, err := tc.call()
		if err != nil || res.Kid != "abcdefgh" || !res.Created || !res.Complete || !res.Config.OK || len(res.Instances) != 1 {
			t.Fatalf("%s %s: %+v, %v", tc.method, tc.path, res, err)
		}
		if got.Method != tc.method || got.Path != "/api/cli/apps/abc/shop/images/"+tc.path || got.Body != tc.body {
			t.Fatalf("request = %+v, want %s %s %s", got, tc.method, tc.path, tc.body)
		}
	}
}

// TestImagesOlderConsole: a 404 may be a console without the doors (IMG-24),
// an unknown account or an app that is not there; the message says so.
func TestImagesOlderConsole(t *testing.T) {
	sess, _ := assetsDoor(t, http.StatusNotFound, "404 page not found\n")
	_, err := sess.imagesKey(context.Background(), apiAcct{Seg: "abc"}, "shop", false)
	if err == nil || !strings.HasSuffix(err.Error(), "this console predates `carlos images` (deploy a console built from current main)") ||
		!strings.Contains(err.Error(), "check --account and --app") {
		t.Fatalf("err = %v", err)
	}
	sess, _ = assetsDoor(t, http.StatusConflict, `{"error":"image keys are not available on this console yet."}`)
	if _, err := sess.imagesRotateKey(context.Background(), apiAcct{Seg: "abc"}, "shop"); err == nil || err.Error() != "image keys are not available on this console yet." {
		t.Fatalf("a refusal reads %v, want the door's own words", err)
	}
}

func TestImagesKeyPrintsTheKid(t *testing.T) {
	out, done := imgPrinted(t, imagesEnsure, imgDoneReply)
	if want := "key   abcdefgh  new\nnext  restart shop to load CARLOS_IMAGE_KEY\n"; !done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

// TestImagesKeyAgainChangesNothing: the key was there already (IMG-42).
func TestImagesKeyAgainChangesNothing(t *testing.T) {
	out, done := imgPrinted(t, imagesEnsure, strings.Replace(imgDoneReply, `"created":true`, `"created":false`, 1))
	if want := "key   abcdefgh  unchanged\nnext  restart shop if it has not loaded CARLOS_IMAGE_KEY\n"; !done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

func TestImagesRotatePrintsBothKids(t *testing.T) {
	out, done := imgPrinted(t, imagesRotate, imgRotatedReply)
	want := "key       ijklmnop  new\nprevious  abcdefgh  accepted until the next rotation\nnext      restart shop to load CARLOS_IMAGE_KEY\n"
	if !done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

func TestImagesDeletePrintsTheBounds(t *testing.T) {
	out, done := imgPrinted(t, imagesDelete, imgDeletedReply)
	want := "image keys     deleted\nsigned URLs    stop within about a minute (an hour on a server that can't reach the platform)\nunsigned URLs  keep working at declared sizes\n"
	if !done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

// TestImagesPartialNamesWhatToRun: a rotation that stopped part way is
// finished by the key verb, never by a second rotation (IMG-15).
func TestImagesPartialNamesWhatToRun(t *testing.T) {
	for _, change := range []imagesChange{imagesEnsure, imagesRotate} {
		out, done := imgPrinted(t, change, imgPartialReply)
		want := "key          ijklmnop  incomplete\nnot updated  config, b.shop.example.com\nfinish with  carlos images key --app shop\n"
		if done || out != want {
			t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
		}
	}
}

// TestImagesPartialDelete: there is no key to name, and only a second delete
// finishes it (IMG-43).
func TestImagesPartialDelete(t *testing.T) {
	out, done := imgPrinted(t, imagesDelete, strings.Replace(imgPartialReply, `"kid":"ijklmnop"`, `"kid":""`, 1))
	want := "image keys   partly deleted\nnot updated  config, b.shop.example.com\nfinish with  carlos images key --app shop --delete\n"
	if done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

// TestImagesPartialWithNothingNamed: every part the console reached is done,
// but it could not list them all (IMG-44).
func TestImagesPartialWithNothingNamed(t *testing.T) {
	out, done := imgPrinted(t, imagesRotate, strings.Replace(imgRotatedReply, `"complete":true`, `"complete":false`, 1))
	want := "key          ijklmnop  incomplete\nnot updated  instances the console could not list\nfinish with  carlos images key --app shop\n"
	if done || out != want {
		t.Fatalf("done %v, got\n%s\nwant\n%s", done, out, want)
	}
}

// imgConsole points the commands at a stand-in console that answers every
// request with reply, and keeps their methods and paths.
func imgConsole(t *testing.T, status int, reply string) (asked *[]string) {
	t.Helper()
	asked = &[]string{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked = append(*asked, r.Method+" "+r.URL.Path)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "token")
	t.Setenv("CARLOS_CONSOLE", ts.URL)
	return asked
}

// TestImagesKeyCommands: each verb asks its own door and no other, and a
// change that stopped part way ends with code 1.
func TestImagesKeyCommands(t *testing.T) {
	const key = "/api/cli/apps/abc/shop/images/key"
	for _, tc := range []struct {
		verb  string
		args  []string
		asked string
	}{
		{"key", nil, "POST " + key},
		{"key", []string{"--delete"}, "DELETE " + key},
		{"rotate-key", nil, "POST /api/cli/apps/abc/shop/images/rotate-key"},
	} {
		for reply, code := range map[string]int{imgDoneReply: 0, imgPartialReply: 1} {
			asked := imgConsole(t, http.StatusOK, reply)
			out := captureStdout(t)
			err := runImagesKey(tc.verb, append([]string{"--account", "abc", "--app", "shop"}, tc.args...))
			var ee *exitError
			if got := errors.As(err, &ee); got != (code != 0) || got && ee.code != code || !got && err != nil {
				t.Errorf("%s %v: %v, want code %d", tc.verb, tc.args, err, code)
			}
			if len(*asked) != 1 || (*asked)[0] != tc.asked {
				t.Errorf("%s %v asked %v, want %s", tc.verb, tc.args, *asked, tc.asked)
			}
			if code == 1 && !strings.Contains(out.String(), "finish with") {
				t.Errorf("%s %v printed\n%s", tc.verb, tc.args, out)
			}
		}
	}
}

// TestImagesKeyNeedsAConsole: in direct bucket mode there is nothing to make
// the key (IMG-54).
func TestImagesKeyNeedsAConsole(t *testing.T) {
	imgConsole(t, http.StatusOK, imgDoneReply)
	t.Setenv("CARLOS_SERVICE_TOKEN", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	err := runImagesKey("key", []string{"--account", "abc", "--app", "shop"})
	if err == nil || !strings.HasPrefix(err.Error(), "carlos images works through a console, and this shell is in direct bucket mode") {
		t.Fatalf("err = %v", err)
	}
}

// readCount is a standard input that has ended, counting who reads it.
type readCount struct{ n int }

func (r *readCount) Read([]byte) (int, error) { r.n++; return 0, io.EOF }

// TestImagesURLCommand: stdout is the URL and nothing else, a signed URL asks
// no console, and a console that cannot answer does not fail the command.
func TestImagesURLCommand(t *testing.T) {
	args := []string{"--account", "abc", "--app", "shop", "--w", "81", "/media/a.jpg"}
	const unsigned = "/.carlos/img/w=81/media/a.jpg\n"
	for name, tc := range map[string]struct {
		status int
		reply  string
	}{
		"declared":     {http.StatusOK, `{"instances":[{"sizes":[81]}]}`},
		"not declared": {http.StatusOK, `{"instances":[{"sizes":[48]}]}`},
		"no answer":    {http.StatusBadGateway, `{"error":"bad gateway"}`},
	} {
		t.Setenv("CARLOS_IMAGE_KEY", "")
		asked := imgConsole(t, tc.status, tc.reply)
		out := captureStdout(t)
		if err := runImagesURL(args); err != nil || out.String() != unsigned {
			t.Errorf("%s: %v, printed %q", name, err, out)
		}
		if len(*asked) != 1 || (*asked)[0] != "GET /api/cli/apps/abc/shop/assets" {
			t.Errorf("%s: asked %v", name, *asked)
		}
	}

	// Finding the app is not the URL either, and several of them are no
	// reason to stop and ask.
	forceTerminal(t, true)
	oldIn, read := chooserIn, &readCount{}
	chooserIn = read
	t.Cleanup(func() { chooserIn = oldIn })
	t.Setenv("HOME", t.TempDir())
	for name, accounts := range map[string]string{
		"one app":          `{"accounts":[{"sqid":"abc","name":"acme","apps":["shop"]}]}`,
		"several apps":     `{"accounts":[{"sqid":"abc","name":"acme","apps":["shop","site"]}]}`,
		"several accounts": `{"accounts":[{"sqid":"abc","name":"acme","apps":["shop"]},{"sqid":"abd","name":"other","apps":["site"]}]}`,
	} {
		imgConsole(t, http.StatusOK, accounts)
		out := captureStdout(t)
		if err := runImagesURL([]string{"--w", "81", "/media/a.jpg"}); err != nil || out.String() != unsigned {
			t.Errorf("%s: %v, printed %q", name, err, out)
		}
		if read.n != 0 {
			t.Errorf("%s: stopped to ask", name)
		}
	}
	out := captureStdout(t)
	if err := runImagesURL([]string{"--account-id", "ops", "--w", "81", "/media/a.jpg"}); err == nil || out.Len() != 0 {
		t.Errorf("an account id that is no sqid: %v, printed %q", err, out)
	}

	k, err := imageurl.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARLOS_IMAGE_KEY", k.Value())
	asked := imgConsole(t, http.StatusOK, `{}`)
	out = captureStdout(t)
	if err := runImagesURL(args); err != nil || !strings.HasPrefix(out.String(), "/.carlos/img/w=81,s="+k.Kid) || strings.Count(out.String(), "\n") != 1 {
		t.Errorf("signed: %v, printed %q", err, out)
	}
	if len(*asked) != 0 {
		t.Errorf("signed: asked %v", *asked)
	}

	var ee *exitError
	if err := runImagesURL([]string{"--w", "81"}); !errors.As(err, &ee) || ee.code != 2 {
		t.Errorf("no path: %v, want the usage and code 2", err)
	}
}

func TestImagesURLUnsigned(t *testing.T) {
	for _, tc := range []struct {
		f            imageURLFlags
		source, want string
	}{
		{imageURLFlags{W: "80", H: "80", Fit: "cover"}, "/media/avatar.jpg", "/.carlos/img/w=80,h=80,fit=cover/media/avatar.jpg"},
		{imageURLFlags{W: "80", Fit: "inside", F: "auto"}, "/media/a.jpg?v=3&x=a%2Fb", "/.carlos/img/w=80/media/a.jpg?v=3&x=a%2Fb"},
		{imageURLFlags{H: "4096", Q: "100", F: "webp"}, "/media/a b#1.jpg", "/.carlos/img/h=4096,q=100,f=webp/media/a%20b%231.jpg"},
	} {
		o, err := tc.f.options()
		if err != nil {
			t.Fatalf("%+v: %v", tc.f, err)
		}
		got, signed, err := imageURL(o, tc.source, "")
		if err != nil || signed || got != tc.want {
			t.Fatalf("%+v: %q signed %v, %v; want %q", tc.f, got, signed, err, tc.want)
		}
	}
}

// TestImagesURLSignedMatchesVectors: the URL printed for each signing vector
// carries its signature, and reads back on a server as what was signed.
func TestImagesURLSignedMatchesVectors(t *testing.T) {
	raw, err := os.ReadFile("internal/imageurl/testdata/sign-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Key, Options, Source, Query, S string }
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors) == 0 {
		t.Fatalf("%d vectors, %v", len(vectors), err)
	}
	for _, v := range vectors {
		o, err := imageurl.ParseOptions(v.Options)
		if err != nil {
			t.Fatal(err)
		}
		source := v.Source
		if v.Query != "" {
			source += "?" + v.Query
		}
		got, signed, err := imageURL(o, source, v.Key)
		if err != nil || !signed {
			t.Fatalf("%s: signed %v, %v", v.Options, signed, err)
		}
		u, err := url.Parse(got)
		if err != nil {
			t.Fatal(err)
		}
		opts, path, ok := imageurl.SplitURL(u)
		if !ok || opts != v.Options+",s="+v.S || path != v.Source || u.RawQuery != v.Query {
			t.Fatalf("%s: printed %q, want s=%s over %s?%s", v.Options, got, v.S, v.Source, v.Query)
		}
	}
}

// TestImagesURLRefusals pins IMG-19 to IMG-23.
func TestImagesURLRefusals(t *testing.T) {
	const cover = "--fit cover needs both --w and --h, because it fills that exact box and crops the rest."
	for _, tc := range []struct {
		f    imageURLFlags
		want string
	}{
		{imageURLFlags{}, "say how big to make the image with --w, --h or both."},
		{imageURLFlags{Q: "80"}, "say how big to make the image with --w, --h or both."},
		{imageURLFlags{W: "80", Fit: "cover"}, cover},
		{imageURLFlags{H: "80", Fit: "cover"}, cover},
		{imageURLFlags{W: "0"}, "--w must be a whole number from 1 to 4096."},
		{imageURLFlags{W: "80px"}, "--w must be a whole number from 1 to 4096."},
		{imageURLFlags{H: "4097"}, "--h must be a whole number from 1 to 4096."},
		{imageURLFlags{W: "80", Q: "101"}, "--q must be a whole number from 1 to 100."},
		{imageURLFlags{W: "80", Fit: "crop"}, "--fit must be inside or cover."},
		{imageURLFlags{W: "80", F: "gif"}, "--f must be avif, webp, jpeg or png."},
	} {
		if _, err := tc.f.options(); err == nil || err.Error() != tc.want {
			t.Errorf("%+v: %v, want %q", tc.f, err, tc.want)
		}
	}
	for _, source := range []string{"media/a.jpg", "/media//a.jpg", "/media/../a.jpg", "/media/a%20b.jpg", "/", ""} {
		want := "the source path " + source + " must start with / and be clean, with no doubled slashes and no . or .. parts, for example /media/avatar.jpg."
		if _, _, err := imageURL(imageurl.Options{W: 80}, source, ""); err == nil || err.Error() != want {
			t.Errorf("%q: %v", source, err)
		}
	}
	const secret = "not-a-key-but-maybe-secret"
	_, _, err := imageURL(imageurl.Options{W: 80}, "/media/a.jpg", secret)
	if want := "CARLOS_IMAGE_KEY is not an image key. it should hold the value your app receives: a key id, a dot, then the key. unset it to print an unsigned URL."; err == nil || err.Error() != want {
		t.Errorf("bad key: %v", err)
	}
}

// TestImagesURLUndeclaredNotice: IMG-18 is for a URL no instance would
// answer unsigned, as far as the console can tell.
func TestImagesURLUndeclaredNotice(t *testing.T) {
	status := func(sizes ...[]int) (st apiAssetsStatus) {
		raw, _ := json.Marshal(map[string]any{"instances": func() (in []map[string]any) {
			for _, s := range sizes {
				in = append(in, map[string]any{"sizes": s})
			}
			return in
		}()})
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	cut := func(st apiAssetsStatus) apiAssetsStatus { st.Truncated = true; return st }
	for name, tc := range map[string]struct {
		o    imageurl.Options
		st   apiAssetsStatus
		want bool
	}{
		"declared":                 {imageurl.Options{W: 80}, status([]int{48, 80}), false},
		"not declared":             {imageurl.Options{W: 81}, status([]int{48, 80}), true},
		"declared, with a quality": {imageurl.Options{W: 80, Q: 50}, status([]int{80}), true},
		"no sizes at all":          {imageurl.Options{W: 80}, status([]int{}), true},
		"one instance declares it": {imageurl.Options{W: 80}, status([]int{48}, []int{80}), false},
		"unknown":                  {imageurl.Options{W: 80}, status(nil), false},
		"unknown beside a refusal": {imageurl.Options{W: 80}, status(nil, []int{48}), false},
		"a quality, sizes unknown": {imageurl.Options{W: 80, Q: 50}, status(nil), true},
		"an uneven box, unknown":   {imageurl.Options{W: 80, H: 48}, status(nil), true},
		"a list that stops early":  {imageurl.Options{W: 80}, cut(status([]int{48})), false},
		"an app with no instances": {imageurl.Options{W: 80}, status(), false},
	} {
		if got := unsignedRefused(tc.o, tc.st); got != tc.want {
			t.Errorf("%s: refused %v", name, got)
		}
	}
	var b bytes.Buffer
	printImageUnsigned(&b, "shop")
	if want := "this URL is not signed, and shop only allows unsigned URLs at the sizes it declares, with no quality or format, so servers will refuse it. set CARLOS_IMAGE_KEY to sign it, or add the size to --image-sizes and ship again.\n"; b.String() != want {
		t.Errorf("notice %q", b.String())
	}
}
