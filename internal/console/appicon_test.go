package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appicon"
)

// iconFile is a square PNG of one colour.
func iconFile(t *testing.T, side int, c color.Color) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := range side {
		for x := range side {
			m.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

var (
	iconRed  = color.NRGBA{0xd0, 0x30, 0x30, 0xff}
	iconBlue = color.NRGBA{0x30, 0x30, 0xd0, 0xff}
)

// postIcon sends the Settings row's upload form.
func postIcon(t *testing.T, c *http.Client, u, csrf string, file []byte) (int, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("csrf", csrf)
	f, err := mw.CreateFormFile("icon", "../../icon.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write(file)
	_ = mw.Close()
	res, err := c.Post(u, mw.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func iconOf(t *testing.T, fx *consoleFixture, app string) AppIcon {
	t.Helper()
	i, err := fx.st.AppIconOf(context.Background(), OpsAccountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func lifetimeOf(t *testing.T, fx *consoleFixture, app string) string {
	t.Helper()
	l, _, err := fx.st.AppLifetime(context.Background(), OpsAccountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestAppIconUploadShowsOnThePages(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon")
	settings := fx.u("/apps/kass/settings")

	_, _, page := get(t, c, settings)
	pageHas(t, "settings before", page, esc(say("icon.none")), esc(say("icon.formats")))
	if strings.Contains(page, "/icon/") || strings.Contains(page, `name="remove"`) {
		t.Error("an app with no icon shows one, or offers to remove it")
	}

	raw := iconFile(t, 300, iconRed)
	if status, _ := postIcon(t, c, fx.u("/apps/kass/icon"), csrf, raw); status != http.StatusSeeOther {
		t.Fatalf("upload = %d", status)
	}
	i := iconOf(t, fx, "kass")
	src := fx.path("/apps/kass/icon/" + i.Hash)
	if i.Source != iconSet || i.Hash == "" {
		t.Fatalf("icon = %+v", i)
	}
	for name, u := range map[string]string{"the list": fx.u("/"), "the overview": fx.u("/apps/kass"), "its index": fx.u("/apps/kass/index"), "settings": settings} {
		_, _, page := get(t, c, u)
		pageHas(t, name, page, `<img src="`+src+`"`)
	}
	_, _, page = get(t, c, settings)
	pageHas(t, "settings after", page, `name="remove"`, "Uploaded just now")

	res, err := c.Get(fx.ts.URL + src)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, _ := io.ReadAll(res.Body)
	for k, want := range map[string]string{"Content-Type": "image/png", "X-Content-Type-Options": "nosniff", "Cache-Control": "private, max-age=31536000, immutable"} {
		if res.Header.Get(k) != want {
			t.Errorf("%s = %q, want %q", k, res.Header.Get(k), want)
		}
	}
	if m, err := png.Decode(bytes.NewReader(got)); err != nil || m.Bounds().Dx() != appicon.Side {
		t.Errorf("served %v, %v; want a %d px PNG", m, err, appicon.Side)
	}
	if bytes.Equal(got, raw) {
		t.Error("the uploaded file itself was served")
	}

	// Another icon has another URL, and the old one is gone.
	if status, _ := postIcon(t, c, fx.u("/apps/kass/icon"), csrf, iconFile(t, 64, iconBlue)); status != http.StatusSeeOther {
		t.Fatal(status)
	}
	if iconOf(t, fx, "kass").Hash == i.Hash {
		t.Error("the hash did not change with the picture")
	}
	if status, _, _ := get(t, c, fx.ts.URL+src); status != http.StatusNotFound {
		t.Errorf("the replaced icon = %d, want 404", status)
	}

	if status, _, _ := postForm(t, c, fx.u("/apps/kass/icon"), map[string][]string{"csrf": {csrf}, "remove": {"1"}}); status != http.StatusSeeOther {
		t.Fatal(status)
	}
	if i := iconOf(t, fx, "kass"); i.Hash != "" {
		t.Errorf("after removal: %+v", i)
	}
	_, _, page = get(t, c, fx.u("/apps/kass/activity"))
	pageHas(t, "activity", page, esc(say("icon.audit.set", "app", "kass", "via", "console")), esc(say("icon.audit.removed", "app", "kass", "via", "console")))
}

func TestAppIconRefusals(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon-bad")
	for name, tc := range map[string]struct {
		file []byte
		say  string
	}{
		"no file":        {nil, "icon.nofile"},
		"not a picture":  {[]byte("<html><script>alert(1)</script></html>"), "icon.unreadable"},
		"an svg, no pdf": {[]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "icon.nosvg"},
		"too big":        {make([]byte, appicon.MaxInput+1), "icon.big"},
		"a photo":        {make([]byte, 8<<20), "icon.big"},
		"too wide":       {iconFile(t, appicon.MaxSide+1, iconRed), "icon.wide"},
	} {
		if status, _ := postIcon(t, c, fx.u("/apps/kass/icon"), csrf, tc.file); status != http.StatusSeeOther {
			t.Errorf("%s = %d", name, status)
		}
		_, _, page := get(t, c, fx.u("/apps/kass/settings"))
		pageHas(t, name, page, `<p class="banner error">`+esc(say(tc.say)))
	}
	if status, _ := postIcon(t, c, fx.u("/apps/kass/icon"), "nope", iconFile(t, 8, iconRed)); status != http.StatusForbidden {
		t.Errorf("a cross-site upload = %d", status)
	}
	if i := iconOf(t, fx, "kass"); i.Hash != "" {
		t.Errorf("a refused upload was stored: %+v", i)
	}
}

func TestAppIconIsForMembers(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.SetAppIcon(context.Background(), OpsAccountID, lifetimeOf(t, fx, "kass"), iconSet, iconFile(t, 8, iconRed), time.Now()); err != nil {
		t.Fatal(err)
	}
	u := fx.u("/apps/kass/icon/" + iconOf(t, fx, "kass").Hash)
	const otherID = 4243
	if err := fx.st.CreateAccount(otherID, "cdeg", "Other", "eve@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(otherID, "eve@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	eve, csrf := signInAs(t, fx, "eve@keymail.dev", "code-icon-eve")
	if status, _, _ := get(t, eve, u); status != http.StatusNotFound {
		t.Errorf("another account's member reads the icon: %d", status)
	}
	if status, _ := postIcon(t, eve, fx.u("/apps/kass/icon"), csrf, iconFile(t, 8, iconBlue)); status != http.StatusNotFound {
		t.Errorf("another account's member sets the icon: %d", status)
	}
	if status, loc, _ := get(t, noRedirect(), u); status != http.StatusFound || loc != "/" {
		t.Errorf("signed out = %d %q", status, loc)
	}
}

// noRedirect is a signed-out browser that shows its redirects.
func noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func TestAppIconFollowsTheAppLifetime(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, now, pic := context.Background(), time.Now(), iconFile(t, 8, iconRed)
	step := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", now)
	step(err)
	life := lifetimeOf(t, fx, "blog")
	step(fx.st.SetAppIcon(ctx, OpsAccountID, life, iconFound, iconFile(t, 8, iconBlue), now))
	found := iconOf(t, fx, "blog")
	step(fx.st.SetAppIcon(ctx, OpsAccountID, life, iconSet, pic, now))
	if i := iconOf(t, fx, "blog"); i.Source != iconSet || i.Hash == found.Hash {
		t.Fatalf("one set by hand does not win: %+v", i)
	}
	step(fx.st.RenameAppIn(OpsAccountID, "blog", "blog-two"))
	if iconOf(t, fx, "blog-two").Hash == "" {
		t.Error("a rename lost the icon")
	}
	step(fx.st.TrashAppRow(OpsAccountID, "blog-two", now))
	if iconOf(t, fx, "blog-two").Hash != "" {
		t.Error("a trashed app shows its icon")
	}
	if err := fx.st.SetAppIcon(ctx, OpsAccountID, life, iconSet, pic, now); !errors.Is(err, errAppLifetimeNone) {
		t.Errorf("setting a trashed app's icon: %v", err)
	}
	step(fx.st.RestoreAppRow(OpsAccountID, "blog-two"))
	if iconOf(t, fx, "blog-two").Hash == "" {
		t.Error("a restored app lost its icon")
	}
	step(fx.st.TrashAppRow(OpsAccountID, "blog-two", now))
	step(fx.st.PurgeAppRow(OpsAccountID, "blog-two"))
	stored := func() (n int) {
		t.Helper()
		step(fx.st.db.QueryRow(`SELECT COUNT(*) FROM app_icons`).Scan(&n))
		return n
	}
	if n := stored(); n != 0 {
		t.Errorf("%d icons outlived the purge", n)
	}

	// An app moved to another account takes its icon, which goes when that
	// account does.
	const otherID = 4244
	step(fx.st.CreateAccount(otherID, "cdeh", "Other", "paul@keymail.dev", now))
	_, err = fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", now)
	step(err)
	step(fx.st.SetAppIcon(ctx, OpsAccountID, lifetimeOf(t, fx, "shop"), iconSet, pic, now))
	step(fx.st.MoveApp("shop", OpsAccountID, otherID))
	if i, err := fx.st.AppIconOf(ctx, otherID, "shop"); err != nil || i.Hash == "" {
		t.Errorf("a moved app's icon = %+v, %v", i, err)
	}
	step(fx.st.ReapAccount(otherID, now))
	if n := stored(); n != 0 {
		t.Errorf("%d icons outlived the account", n)
	}
}

// iconBy is paul sending an icon for the app as it is now.
func iconBy(t *testing.T, fx *consoleFixture, app string) iconSender {
	t.Helper()
	acct := &Account{ID: OpsAccountID, Sqid: fx.sqid}
	adm, err := fx.srv.admitApp(acct, app)
	if err != nil {
		t.Fatal(err)
	}
	return iconSender{acct, adm, "paul@keymail.dev", "console"}
}

// whileDrawing has the PDF engine draw a red square, after f.
func whileDrawing(t *testing.T, fx *consoleFixture, f func() error) {
	fx.srv.cfg.PDFEngine = "http://engine.invalid"
	fx.srv.dpaPDFHTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		if err := f(); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(iconFile(t, 8, iconRed)))}, nil
	})}
}

// Another app that takes the name while the picture is drawn gets neither it
// nor the line in its activity.
func TestAppIconStaysWithTheAppItWasSentFor(t *testing.T) {
	fx := newConsoleFixture(t)
	freshApp(t, fx, "blog")
	whileDrawing(t, fx, func() error {
		err := fx.st.RenameAppIn(OpsAccountID, "blog", "old-blog")
		freshApp(t, fx, "blog")
		return err
	})
	if msg, _ := fx.srv.setIcon(context.Background(), iconBy(t, fx, "blog"), []byte("<svg/>")); msg != "" {
		t.Fatal(msg)
	}
	if iconOf(t, fx, "blog").Hash != "" || iconOf(t, fx, "old-blog").Hash == "" {
		t.Error("the icon went to the app that took the name")
	}
	for app, want := range map[string]int{"blog": 0, "old-blog": 1} {
		var n int
		if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM audit WHERE account_id = ? AND app = ? AND action = 'icon'`, OpsAccountID, app).Scan(&n); err != nil || n != want {
			t.Errorf("%s has %d icon lines in its activity (%v), want %d", app, n, err, want)
		}
	}
}

// An app that moves to another account while the picture is drawn keeps the
// icon that account gave it, and a removal sent before the move does nothing.
func TestAppIconStopsAtAMove(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx, now := context.Background(), time.Now()
	const otherID = 4244
	if err := fx.st.CreateAccount(otherID, "cdeh", "Other", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	freshApp(t, fx, "blog")
	by := iconBy(t, fx, "blog")
	whileDrawing(t, fx, func() error {
		return errors.Join(fx.st.MoveApp("blog", OpsAccountID, otherID),
			fx.st.SetAppIcon(ctx, otherID, by.adm.life, iconSet, iconFile(t, 8, iconBlue), now))
	})
	if msg, status := fx.srv.setIcon(ctx, by, []byte("<svg/>")); msg != say("icon.failed") || status != http.StatusNotFound {
		t.Errorf("an upload for a moved app = %d %q", status, msg)
	}
	if err := fx.st.SetAppIcon(ctx, OpsAccountID, by.adm.life, iconSet, iconFile(t, 8, iconRed), now); !errors.Is(err, errAppLifetimeNone) {
		t.Errorf("the store took the old account's icon: %v", err)
	}
	if _, err := fx.srv.removeIcon(ctx, by); !errors.Is(err, errSettingAppGone) {
		t.Errorf("a removal for a moved app: %v", err)
	}
	if removed, err := fx.st.RemoveAppIcon(ctx, OpsAccountID, by.adm.life, iconSet); removed || err != nil {
		t.Errorf("the store let the old account remove it: %v %v", removed, err)
	}
	sum := sha256.Sum256(iconFile(t, 8, iconBlue))
	if i, err := fx.st.AppIconOf(ctx, otherID, "blog"); err != nil || i.Hash != hex.EncodeToString(sum[:8]) {
		t.Errorf("the new account's icon = %+v, %v", i, err)
	}
}

// The app is the one that had the name before the body was read, on both
// doors.
func TestAppIconIsForTheAppBeforeTheBody(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon-form")
	token := cliToken(t, fx, "paul@keymail.dev", "code-icon-body")
	pic := iconFile(t, 8, iconRed)
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("csrf", csrf)
	f, _ := mw.CreateFormFile("icon", "icon.png")
	_, _ = f.Write(pic)
	_ = mw.Close()
	js, _ := json.Marshal(map[string]any{"image": pic})
	for i, tc := range []struct {
		method, path, ctype string
		body                []byte
	}{
		{http.MethodPost, fx.u("/apps/%s/icon"), mw.FormDataContentType(), form.Bytes()},
		{http.MethodPut, fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/%s/icon", "application/json", js},
	} {
		app := fmt.Sprintf("blog%d", i)
		freshApp(t, fx, app)
		pr, pw := io.Pipe()
		admitted := make(chan struct{})
		go func() {
			_, _ = pw.Write(tc.body[:1])
			// The handler reads the body only once it has the app.
			<-admitted
			if err := fx.st.RenameAppIn(OpsAccountID, app, "old-"+app); err != nil {
				t.Error(err)
			}
			if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
				t.Error(err)
			}
			_, _ = pw.Write(tc.body[1:])
			_ = pw.Close()
		}()
		req := httptest.NewRequest(tc.method, fmt.Sprintf(tc.path, app), &signalReader{Reader: pr, first: admitted})
		req.Header.Set("Content-Type", tc.ctype)
		if tc.method == http.MethodPut {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			for _, ck := range c.Jar.Cookies(req.URL) {
				req.AddCookie(ck)
			}
		}
		w := httptest.NewRecorder()
		fx.ts.Config.Handler.ServeHTTP(w, req)
		if iconOf(t, fx, app).Hash != "" || iconOf(t, fx, "old-"+app).Hash == "" {
			t.Errorf("%s: the icon went to the app that took the name (%d %s)", tc.method, w.Code, w.Body)
		}
		if want := appSettingsURL(fx.sqid, "old-"+app, "general"); tc.method == http.MethodPost && w.Header().Get("Location") != want {
			t.Errorf("sent back to %q, want %q", w.Header().Get("Location"), want)
		}
	}
}

// The browser's app is the one its gate admitted, and an upload for an app
// that is gone goes back to the list.
func TestAppIconBrowserAdmission(t *testing.T) {
	fx := newConsoleFixture(t)
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon-gone")
	freshApp(t, fx, "blog")
	req := httptest.NewRequest(http.MethodPost, fx.u("/apps/blog/icon"), nil)
	req.SetPathValue("sqid", fx.sqid)
	req.SetPathValue("app", "blog")
	for _, ck := range c.Jar.Cookies(req.URL) {
		req.AddCookie(ck)
	}
	var adm appAdmission
	if _, _, _, _, _, ok := fx.srv.accountApp(httptest.NewRecorder(), withAppAdmission(req, &adm)); !ok || adm.life != lifetimeOf(t, fx, "blog") {
		t.Errorf("admitted %v as %+v", ok, adm)
	}
	whileDrawing(t, fx, func() error {
		err := fx.st.RenameAppIn(OpsAccountID, "blog", "old-blog")
		freshApp(t, fx, "blog")
		return errors.Join(err, fx.st.TrashAppRow(OpsAccountID, "old-blog", time.Now()))
	})
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	_ = mw.WriteField("csrf", csrf)
	f, _ := mw.CreateFormFile("icon", "icon.svg")
	_, _ = f.Write([]byte("<svg/>"))
	_ = mw.Close()
	res, err := c.Post(fx.u("/apps/blog/icon"), mw.FormDataContentType(), &form)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if to := res.Header.Get("Location"); res.StatusCode != http.StatusSeeOther || to != "/a/"+fx.sqid+"/" {
		t.Errorf("an upload for an app that went = %d to %q", res.StatusCode, to)
	}
}

// signalReader closes first at the first Read.
type signalReader struct {
	io.Reader
	first chan struct{}
	once  sync.Once
}

func (r *signalReader) Read(p []byte) (int, error) {
	r.once.Do(func() { close(r.first) })
	return r.Reader.Read(p)
}

// An account sets one icon at a time, and holds up nobody else.
func TestAppIconOneAtATime(t *testing.T) {
	fx := newConsoleFixture(t)
	pic, ctx := iconFile(t, 8, iconRed), context.Background()
	by := iconBy(t, fx, "kass")
	fx.srv.iconBusy.Store(int64(4245), true)
	if msg, status := fx.srv.setIcon(ctx, by, pic); msg != "" {
		t.Fatalf("another account's upload held this one up: %d %s", status, msg)
	}
	fx.srv.iconBusy.Store(by.acct.ID, true)
	if _, status := fx.srv.setIcon(ctx, by, pic); status != http.StatusTooManyRequests {
		t.Errorf("a second at once = %d, want 429", status)
	}
}

func TestInTurnDoesNothingForACallerWhoLeft(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slots := make(chan struct{}, 1)
	for range 100 {
		if err := inTurn(ctx, slots, func() error { t.Error("ran"); return nil }); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if len(slots) != 0 {
		t.Error("a slot was kept")
	}
}

// The pages do without icons when they cannot be read.
func TestPagesDoWithoutUnreadableIcons(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	if _, err := fx.st.db.Exec(`DROP TABLE app_icons`); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/apps/kass", "/apps/kass/index", "/apps/kass/settings"} {
		if status, _, page := get(t, c, fx.u(path)); status != http.StatusOK || !strings.Contains(page, `class="app-mark"`) {
			t.Errorf("%s = %d, or no mark", path, status)
		}
	}
}

// claimIconB64 is a 1 px PNG.
const claimIconB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="

func claimSeedIcon(t *testing.T, cx *claimCase) {
	t.Helper()
	l, _, err := cx.st.AppLifetime(context.Background(), OpsAccountID, "kass")
	if err == nil {
		err = cx.st.SetAppIcon(context.Background(), OpsAccountID, l, iconSet, []byte("png"), time.Now())
	}
	if err != nil {
		t.Fatal(err)
	}
}

// claimIconDoor is a door on kass's icon. Its change lands with a line in
// the app's activity, and neither does while the app is closed.
func claimIconDoor(setup func(*testing.T, *claimCase), do func(*testing.T, *claimCase) int) claimFixture {
	return claimFixture{door: &claimDoor{
		apps:  claimRefs("bab/kass"),
		setup: setup,
		do:    do,
		check: func(t *testing.T, cx *claimCase, open bool) string {
			icons := cx.sqlCount(t, `SELECT COUNT(*) FROM app_icons`)
			lines := cx.sqlCount(t, `SELECT COUNT(*) FROM audit WHERE action = 'icon' AND app = 'kass'`)
			before, after := 0, 1
			if setup != nil { // a removal
				before, after = 1, 0
			}
			if want := map[bool]int{false: before, true: after}[open]; icons != want {
				return fmt.Sprintf("%d icons stored, want %d", icons, want)
			}
			if want := map[bool]int{true: 1}[open]; lines != want {
				return fmt.Sprintf("%d icon lines in the activity, want %d", lines, want)
			}
			return ""
		},
	}}
}

func TestAPIAppIcon(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-icon-api")
	u := fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/kass/icon"
	put := func(file []byte) (int, string) {
		b, _ := json.Marshal(map[string]any{"image": file})
		code, _, body := rawReq(t, http.MethodPut, u, token, string(b))
		return code, body
	}
	if code, body := put(iconFile(t, 200, iconRed)); code != http.StatusOK || !strings.Contains(body, `"source":"set"`) {
		t.Fatalf("set = %d %s", code, body)
	}
	if iconOf(t, fx, "kass").Source != iconSet {
		t.Error("nothing stored")
	}
	for name, tc := range map[string]struct {
		file []byte
		code int
		say  string
	}{
		"empty":       {nil, http.StatusUnprocessableEntity, "icon.unreadable"},
		"at the edge": {make([]byte, appicon.MaxInput), http.StatusUnprocessableEntity, "icon.unreadable"},
		"too big":     {make([]byte, appicon.MaxInput+1), http.StatusRequestEntityTooLarge, "icon.big"},
		"far too big": {make([]byte, 2*appicon.MaxInput), http.StatusRequestEntityTooLarge, "icon.big"},
	} {
		if code, body := put(tc.file); code != tc.code || !strings.Contains(apiErrorText(body), say(tc.say)) {
			t.Errorf("%s = %d %s", name, code, body)
		}
	}
	for _, want := range []string{`"removed":true`, `"removed":false`} {
		if code, _, body := rawReq(t, http.MethodDelete, u, token, ""); code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("remove = %d %s, want %s", code, body, want)
		}
	}
}

// apiErrorText is the sentence in an API refusal.
func apiErrorText(body string) string {
	var out struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &out)
	return out.Error
}

func TestSVGIconIsDrawnByThePDFEngine(t *testing.T) {
	const svg = `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`
	answer, status := iconFile(t, iconDrawSide, iconBlue), http.StatusOK
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, h, err := r.FormFile("files")
		if err != nil || h.Filename != "index.html" || r.URL.Path != "/forms/chromium/screenshot/html" {
			t.Errorf("%s %v %v", r.URL.Path, h, err)
			return
		}
		html, _ := io.ReadAll(f)
		if s := string(html); strings.Contains(s, "alert") || !strings.Contains(s, `<img `) ||
			!strings.Contains(s, "data:image/svg+xml;base64,"+base64.StdEncoding.EncodeToString([]byte(svg))) {
			t.Errorf("the SVG is not an image in the page: %s", s)
		}
		for k, want := range map[string]string{"width": "192", "height": "192", "clip": "true", "format": "png", "omitBackground": "true"} {
			if got := r.FormValue(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write(answer)
	}))
	defer engine.Close()
	fx := newConsoleFixture(t)
	fx.srv.cfg.PDFEngine = engine.URL
	c, csrf := signInAs(t, fx, "paul@keymail.dev", "code-icon-svg")
	_, _, page := get(t, c, fx.u("/apps/kass/settings"))
	pageHas(t, "settings", page, esc(say("icon.formats.svg")), "image/svg&#43;xml")

	if code, _ := postIcon(t, c, fx.u("/apps/kass/icon"), csrf, []byte(svg)); code != http.StatusSeeOther {
		t.Fatal(code)
	}
	good := iconOf(t, fx, "kass")
	if good.Hash == "" {
		t.Fatal("the drawn SVG was not stored")
	}
	// An engine that is busy, or answers with something else, changes nothing.
	for _, bad := range []struct {
		status int
		answer []byte
		say    string
	}{{http.StatusServiceUnavailable, answer, "icon.draw"}, {http.StatusOK, []byte("<svg/>"), "icon.unreadable"}} {
		status, answer = bad.status, bad.answer
		postIcon(t, c, fx.u("/apps/kass/icon"), csrf, []byte(svg))
		_, _, page := get(t, c, fx.u("/apps/kass/settings"))
		pageHas(t, "a failed drawing", page, esc(say(bad.say)))
	}
	if iconOf(t, fx, "kass") != good {
		t.Error("a failed drawing changed the icon")
	}
}
