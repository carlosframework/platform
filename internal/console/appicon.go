package console

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/appicon"
	"github.com/carlosframework/platform/internal/perf"
)

// An app's icon: the picture shown beside its name on the console's pages
// (docs/superpowers/specs/2026-12-23-app-icons-design.md). The pages read it
// from the console's own database and never ask the app for anything.

const (
	// iconFormMax is the most of the upload form read: the file and its
	// framing.
	iconFormMax = appicon.MaxInput + 16<<10
	// iconJSONMax is the most of the API's body read: the file in base64.
	iconJSONMax = appicon.MaxInput*4/3 + 4<<10
	// iconDrain is how much more of an upload over iconFormMax is read and
	// dropped so that its sender sees the refusal.
	iconDrain = 32 << 20
	// iconDecodes is how many pictures are decoded at once. A hostile file
	// within the limits can take about 150 MB while it is decoded.
	iconDecodes = 1
	// iconDraws is how many SVGs are with the PDF engine at once, and
	// iconDrawTimeout how long one may take.
	iconDraws       = 2
	iconDrawTimeout = 6 * time.Second
	// iconTimeout is one picture's whole budget, the waits for its turns
	// included.
	iconTimeout = 20 * time.Second
	// iconDrawSide is the size an SVG is drawn at, before it is scaled down.
	iconDrawSide = 2 * appicon.Side
)

var (
	errIconNoSVG = errors.New("console: no engine to draw an SVG with")
	errIconDraw  = errors.New("console: the engine did not draw the SVG")
)

// iconPNG turns an uploaded or fetched file into the PNG that is stored. Its
// errors are appicon's, errIconNoSVG, errIconDraw, or ctx's.
func (s *Server) iconPNG(ctx context.Context, data []byte) ([]byte, error) {
	if len(data) > appicon.MaxInput {
		return nil, appicon.ErrTooBig
	}
	if appicon.IsSVG(data) {
		if s.cfg.PDFEngine == "" {
			return nil, errIconNoSVG
		}
		err := inTurn(ctx, s.iconDrawing, func() (err error) {
			ctx, cancel := context.WithTimeout(ctx, iconDrawTimeout)
			defer cancel()
			data, err = svgToPNG(ctx, s.dpaPDFHTTP, s.cfg.PDFEngine, data)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errIconDraw, err)
		}
	}
	var png []byte
	err := inTurn(ctx, s.iconDecode, func() (err error) {
		png, err = appicon.Normalize(data)
		return err
	})
	return png, err
}

// inTurn runs f holding one of slots, or gives up waiting when ctx ends.
func inTurn(ctx context.Context, slots chan struct{}, f func() error) error {
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
		// A free slot and an ended ctx are picked between at random.
		if err := ctx.Err(); err != nil {
			return err
		}
		return f()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// svgToPNG has the PDF engine's Chromium draw an SVG. The SVG goes in as an
// image, where a browser runs none of its scripts and fetches nothing it
// names. Errors are pdfFromHTML's kind: short, with nothing from the engine.
func svgToPNG(ctx context.Context, client *http.Client, engine string, svg []byte) ([]byte, error) {
	base, err := url.Parse(engine)
	if err != nil || base.Scheme != "http" || base.Hostname() == "" {
		return nil, errors.New("engine unreachable")
	}
	html := `<!doctype html><html><body style="margin:0;background:transparent"><img alt="" style="display:block;width:100vw;height:100vh;object-fit:contain" src="data:image/svg+xml;base64,` +
		base64.StdEncoding.EncodeToString(svg) + `"></body></html>`
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	// Writes to a bytes.Buffer cannot fail, so nor can these.
	part, _ := mw.CreateFormFile("files", "index.html")
	_, _ = io.WriteString(part, html)
	side := strconv.Itoa(iconDrawSide)
	for _, kv := range [][2]string{{"width", side}, {"height", side}, {"clip", "true"}, {"format", "png"}, {"omitBackground", "true"}} {
		_ = mw.WriteField(kv[0], kv[1])
	}
	_ = mw.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.JoinPath("forms", "chromium", "screenshot", "html").String(), &body)
	if err != nil {
		return nil, errors.New("engine unreachable")
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := client.Do(req)
	if err != nil {
		return nil, pdfEngineErr(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("engine status %d", resp.StatusCode)
	}
	png, err := io.ReadAll(io.LimitReader(resp.Body, appicon.MaxInput+1))
	if err != nil {
		return nil, pdfEngineErr(ctx, err)
	}
	return png, nil
}

// iconRefusal is what a person is told when a file cannot be an icon, and
// the API's status. "" is a failure that is not the file's.
func iconRefusal(err error) (string, int) {
	switch {
	case errors.Is(err, appicon.ErrTooBig):
		return say("icon.big"), http.StatusRequestEntityTooLarge
	case errors.Is(err, appicon.ErrTooWide):
		return say("icon.wide"), http.StatusUnprocessableEntity
	case errors.Is(err, appicon.ErrUnreadable):
		return say("icon.unreadable"), http.StatusUnprocessableEntity
	case errors.Is(err, errIconNoSVG):
		return say("icon.nosvg"), http.StatusUnprocessableEntity
	case errors.Is(err, errIconDraw):
		return say("icon.draw"), http.StatusBadGateway
	case errors.Is(err, errSettingAppGone):
		return say("icon.failed"), http.StatusNotFound
	}
	return "", 0
}

// iconSender is who changes an icon, and the app as the request found it
// before its body was read. The app may be renamed, moved or replaced while
// the picture arrives and is drawn; the change follows its lifetime.
type iconSender struct {
	acct      *Account
	adm       appAdmission
	addr, via string
}

// setIcon stores data as the app's icon by hand and records it. msg is what
// to tell the person when it was refused or failed, with the API's status.
func (s *Server) setIcon(ctx context.Context, by iconSender, data []byte) (msg string, status int) {
	// One at a time for each account, so nobody's queue is another's wait.
	if _, busy := s.iconBusy.LoadOrStore(by.acct.ID, true); busy {
		return swapCopy.RateLimited, http.StatusTooManyRequests
	}
	defer s.iconBusy.Delete(by.acct.ID)
	ctx, cancel := context.WithTimeout(ctx, iconTimeout)
	defer cancel()
	png, err := s.iconPNG(ctx, data)
	if err == nil {
		err = s.changeIcon(ctx, by, "icon.audit.set", func(ctx context.Context) (bool, error) {
			return true, s.store.SetAppIcon(ctx, by.acct.ID, by.adm.life, iconSet, png, time.Now())
		})
	}
	if err != nil {
		msg, status := iconRefusal(err)
		if msg == "" || status == http.StatusBadGateway {
			log.Printf("console: icon %s: %v", by.acct.Sqid, err)
		}
		if msg == "" {
			msg, status = say("icon.failed"), http.StatusInternalServerError
		}
		return msg, status
	}
	return "", http.StatusOK
}

// removeIcon forgets the icon set by hand, and records it when there was one.
func (s *Server) removeIcon(ctx context.Context, by iconSender) (removed bool, err error) {
	err = s.changeIcon(ctx, by, "icon.audit.removed", func(ctx context.Context) (bool, error) {
		var err error
		removed, err = s.store.RemoveAppIcon(ctx, by.acct.ID, by.adm.life, iconSet)
		return removed, err
	})
	if err != nil && !errors.Is(err, errSettingAppGone) {
		log.Printf("console: icon remove %s: %v", by.acct.Sqid, err)
	}
	return removed, err
}

// changeIcon runs write, and records it in the app's activity if it changed
// anything, as one mutation of the app under the name it has now. The app
// lock holds off a rename or a move between the two.
func (s *Server) changeIcon(ctx context.Context, by iconSender, detail string, write func(context.Context) (bool, error)) error {
	app, err := s.store.appNameNow(ctx, by.acct.ID, by.adm.life)
	if err != nil {
		return err
	}
	if app == "" {
		return errSettingAppGone
	}
	return s.appSettingMutationAs(ctx, by.acct, app, by.adm, "icon", func(ctx context.Context) error {
		changed, err := write(ctx)
		if err != nil || !changed {
			return err
		}
		if err := s.store.RecordEventContext(ctx, by.acct.ID, app, by.addr, "icon", say(detail, "app", app, "via", by.via), time.Now()); err != nil {
			log.Printf("console: audit icon %s/%s: %v", by.acct.Sqid, app, err)
		}
		return nil
	})
}

// handleAppIconSet is the Settings row's form: an upload, a removal, or a
// look at the app's own site.
func (s *Server) handleAppIconSet(w http.ResponseWriter, r *http.Request) {
	var adm appAdmission
	r = withAppAdmission(r, &adm)
	addr, raw, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	// Back to the app the request was for, which may have another name by
	// now, or to the list when it is gone. Never to one that took its name.
	back := func(kind, msg string) {
		s.setFlash(w, kind, msg)
		to := "/a/" + url.PathEscape(acct.Sqid) + "/"
		if now, err := s.store.appNameNow(r.Context(), acct.ID, adm.life); err != nil {
			log.Printf("console: icon %s/%s: %v", acct.Sqid, app, err)
		} else if now != "" {
			to = appSettingsURL(acct.Sqid, now, "general")
		}
		http.Redirect(w, r, to, http.StatusSeeOther)
	}
	// Before the body, which costs something to read.
	if !s.allowWrite(Principal{Kind: PrincipalUser, Address: addr}, time.Now()) {
		back("err", swapCopy.RateLimited)
		return
	}
	by := iconSender{acct, adm, addr, "console"}
	whole := r.Body
	r.Body = http.MaxBytesReader(w, whole, iconFormMax)
	// Only the upload is multipart.
	if err := r.ParseMultipartForm(iconFormMax); err != nil && !errors.Is(err, http.ErrNotMultipart) {
		if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
			// Read the rest away, within reason: a browser still sending a
			// photo when the answer comes shows a broken connection instead.
			_, _ = io.CopyN(io.Discard, whole, iconDrain)
			back("err", say("icon.big"))
			return
		}
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if r.PostFormValue("remove") != "" {
		if _, err := s.removeIcon(r.Context(), by); err != nil {
			back("err", say("icon.failed"))
			return
		}
		back("ok", say("icon.removed"))
		return
	}
	if r.PostFormValue("refresh") != "" {
		looks, err := s.lookAgain(r.Context(), by)
		if err != nil {
			log.Printf("console: icon look %s/%s: %v", acct.Sqid, app, err)
			back("err", say("icon.failed"))
			return
		}
		if !looks {
			back("", "") // the page no longer offers it
			return
		}
		back("ok", say("icon.looking", "app", app))
		return
	}
	data, err := iconUpload(r)
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "That request could not be read.")
		return
	}
	if len(data) == 0 {
		back("err", say("icon.nofile"))
		return
	}
	if msg, _ := s.setIcon(r.Context(), by, data); msg != "" {
		back("err", msg)
		return
	}
	back("ok", say("icon.saved"))
}

// iconUpload is the form's file, empty when none was chosen.
func iconUpload(r *http.Request) ([]byte, error) {
	f, _, err := r.FormFile("icon")
	if errors.Is(err, http.ErrMissingFile) || errors.Is(err, http.ErrNotMultipart) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, appicon.MaxInput+1))
}

// handleAPIIconSet and handleAPIIconRemove are `carlos apps icon`.
func (s *Server) handleAPIIconSet(w http.ResponseWriter, r *http.Request) {
	var adm appAdmission
	r = withAppAdmission(r, &adm)
	addr, acct, _, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	var req struct {
		Image []byte `json:"image"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, iconJSONMax)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		if tooBig := new(http.MaxBytesError); errors.As(err, &tooBig) {
			jsonError(w, http.StatusRequestEntityTooLarge, say("icon.big"))
			return
		}
		jsonError(w, http.StatusBadRequest, "unreadable request body")
		return
	}
	if msg, status := s.setIcon(r.Context(), iconSender{acct, adm, addr, "cli"}, req.Image); msg != "" {
		jsonError(w, status, msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"source": iconSet})
}

func (s *Server) handleAPIIconRemove(w http.ResponseWriter, r *http.Request) {
	var adm appAdmission
	r = withAppAdmission(r, &adm)
	addr, acct, _, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, apiSwapLimited)
		return
	}
	removed, err := s.removeIcon(r.Context(), iconSender{acct, adm, addr, "cli"})
	if errors.Is(err, errSettingAppGone) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		jsonError(w, http.StatusInternalServerError, say("icon.failed"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

// handleAppIcon serves an app's icon to a member. The hash in the URL is the
// picture's own, so a browser may keep it for good; a changed icon has
// another URL. The bytes are always a PNG this console wrote.
func (s *Server) handleAppIcon(w http.ResponseWriter, r *http.Request) {
	_, _, acct, _, app, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	end := perf.Span(r, "db")
	png, err := s.store.AppIconPNG(r.Context(), acct.ID, app, r.PathValue("hash"))
	end()
	if err != nil {
		log.Printf("console: icon read %s/%s: %v", acct.Sqid, app, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if png == nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=31536000, immutable")
	h.Set("Content-Length", strconv.Itoa(len(png)))
	_, _ = w.Write(png)
}

// appMark is what the app_mark template draws: the app's icon with the small
// mark on its corner, or the mark alone when Icon is "".
type appMark struct{ Name, Icon string }

func (r appRow) Mark() appMark { return appMark{r.App, r.Icon} }
func (p page) Mark() appMark   { return appMark{p.AppName, p.AppIconURL} }

func appIconURL(sqid, app string, i AppIcon) string {
	if i.Hash == "" {
		return ""
	}
	return "/a/" + url.PathEscape(sqid) + "/apps/" + url.PathEscape(app) + "/icon/" + i.Hash
}

// loadAppIcon fills an app page's icon.
func (s *Server) loadAppIcon(ctx context.Context, p *page, acct *Account) {
	s.showAppIcon(p, acct, s.appIcon(ctx, acct, p.AppName))
}

// appIcon is the app's icon. A page never fails for want of one: it shows
// the mark.
func (s *Server) appIcon(ctx context.Context, acct *Account, app string) AppIcon {
	i, err := s.store.AppIconOf(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: icon %s/%s: %v", acct.Sqid, app, err)
	}
	return i
}

func (s *Server) showAppIcon(p *page, acct *Account, i AppIcon) {
	p.IconSVG, p.IconFinds = s.cfg.PDFEngine != "", s.findsIcons()
	p.AppIcon, p.AppIconURL = i, appIconURL(acct.Sqid, p.AppName, i)
}

// The Settings row's words and what its file picker offers.

func (p page) IconSetByHand() bool { return p.AppIcon.Source == iconSet }

func (p page) IconState() string {
	switch p.AppIcon.Source {
	case "":
		return say("icon.none")
	case iconFound:
		return say("icon.found", "when", agoWords(p.AppIcon.At, time.Now()))
	}
	return say("icon.set", "when", agoWords(p.AppIcon.At, time.Now()))
}

func (p page) IconFormats() string {
	if p.IconSVG {
		return say("icon.formats.svg")
	}
	return say("icon.formats")
}

func (p page) IconAccept() string {
	const types = "image/png,image/jpeg,image/gif,image/webp,image/x-icon,image/vnd.microsoft.icon,.ico"
	if p.IconSVG {
		return types + ",image/svg+xml"
	}
	return types
}
