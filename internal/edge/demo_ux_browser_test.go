package edge

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestDemoUXBrowser(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_BROWSER_TESTS") != "1" {
		t.Skip("set CARLOS_DEMO_BROWSER_TESTS=1 for Chromium")
	}
	e, _ := movedEdgeFixture(t, time.Now().Add(21*time.Hour).Unix())
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/plain" || r.URL.Path == "/hostile-css" {
			w = e.beginDemoResponse(w, r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			markup, err := demoBannerMarkup("shop.demos.example.com", "https://console.example.com", "https://example.com/terms/demos/", time.Now().Add(21*time.Hour).Unix())
			if err != nil {
				t.Error(err)
				return
			}
			style := ""
			if r.URL.Path == "/hostile-css" {
				style = `<link rel="stylesheet" href="/tenant.css">`
			}
			fmt.Fprint(w, `<!doctype html><html><head><meta name="viewport" content="width=device-width, initial-scale=1">`+style+`</head><body>`+markup+`<main><h1>Saturday pottery class</h1><p>Book a seat at the studio. Aprons provided.</p></main></body></html>`)
			return
		}
		if r.URL.Path == "/tenant.css" {
			w.Header().Set("Content-Type", "text/css")
			fmt.Fprint(w, `details, summary, div, span, p, a, svg { font: 40px serif; margin: 50px; padding: 40px; color: red; background: pink; } summary { display: none; }`)
			return
		}
		if r.URL.Path == demoAssetPrefix+"banner.css" {
			e.serveDemoAsset(w, r)
			return
		}
		e.ServeHTTP(w, r)
	}))
	defer site.Close()
	cdp, origin := demoUXBrowser(t, site, "shop.demos.example.com")
	cdp.call("Log.enable", nil)
	cdp.call("Page.enable", nil)
	for _, width := range []int{390, 1280} {
		for _, theme := range []string{"light", "dark"} {
			for _, motion := range []string{"no-preference", "reduce"} {
				cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": 900, "deviceScaleFactor": 1, "mobile": false})
				cdp.call("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-color-scheme", "value": theme}, {"name": "prefers-reduced-motion", "value": motion}}})
				for _, page := range []string{"plain", "hostile-css", "moved"} {
					cdp.security = nil
					cdp.call("Page.navigate", map[string]any{"url": origin + "/" + page})
					cdp.wait(`location.pathname===` + demoJSON("/"+page) + ` && document.readyState==='complete'`)
					cdp.check(`document.querySelectorAll('script, [style]').length===0`)
					if page == "moved" {
						cdp.check(`getComputedStyle(document.querySelector('.go')).display==='flex' && document.querySelectorAll('a').length===1 && !document.querySelector('form')`)
						cdp.check(`document.documentElement.scrollWidth<=innerWidth`)
						demoUXScreenshot(t, cdp, fmt.Sprintf("moved-%d-%s-%s", width, theme, motion))
					} else {
						cdp.check(`document.querySelector('#carlos-demo-warning').open===false && document.querySelector('#carlos-demo-warning summary').getBoundingClientRect().height>=44`)
						cdp.check(`(()=>{const b=document.querySelector('#carlos-demo-warning'), r=b.getBoundingClientRect();return r.height<=90 && document.querySelector('main').getBoundingClientRect().top>=r.bottom && document.documentElement.scrollWidth<=innerWidth})()`)
						if page == "plain" {
							demoUXScreenshot(t, cdp, fmt.Sprintf("banner-closed-%d-%s-%s", width, theme, motion))
						}
						// Exercise the native, keyboard-operated disclosure without app script.
						cdp.eval(`document.querySelector('#carlos-demo-warning summary').focus(); true`)
						cdp.call("Input.dispatchKeyEvent", map[string]any{"type": "keyDown", "text": "\r", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13})
						cdp.call("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13})
						cdp.wait(`document.querySelector('#carlos-demo-warning').open===true`)
						cdp.check(`(()=>{const b=document.querySelector('#carlos-demo-warning'),r=b.getBoundingClientRect(),links=[...b.querySelectorAll('a')];return links.length===2 && links[1].textContent==='Demo terms' && links.every(a=>{const x=a.getBoundingClientRect();return x.width>0 && x.left>=r.left && x.right<=r.right && x.bottom<=r.bottom && a.target==='_blank' && a.rel==='noopener noreferrer'})})()`)
						cdp.check(`(()=>{const b=document.querySelector('#carlos-demo-warning'),r=b.getBoundingClientRect(),a=b.querySelector('a').getBoundingClientRect();return a.width>0 && a.left>=r.left && a.right<=r.right && a.bottom<=r.bottom && document.querySelector('main').getBoundingClientRect().top>=r.bottom})()`)
						if page == "plain" {
							demoUXScreenshot(t, cdp, fmt.Sprintf("banner-open-%d-%s-%s", width, theme, motion))
						}
					}
					cdp.call("Runtime.evaluate", map[string]any{"expression": "true"})
					if len(cdp.security) > 0 {
						t.Fatalf("%s CSP violations: %v", page, cdp.security)
					}
				}
			}
		}
	}
}

func demoUXScreenshot(t *testing.T, c *demoCDP, name string) {
	t.Helper()
	dir := os.Getenv("CARLOS_DEMO_UX_SHOTS")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var shot struct{ Data string }
	if err := json.Unmarshal(c.call("Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": false}), &shot); err != nil {
		t.Fatal(err)
	}
	b, err := base64.StdEncoding.DecodeString(shot.Data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".png"), b, 0644); err != nil {
		t.Fatal(err)
	}
}

func demoUXBrowser(t *testing.T, site *httptest.Server, host string) (*demoCDP, string) {
	t.Helper()
	tmp := os.Getenv("TMPDIR")
	if tmp == "" || filepath.Clean(tmp) == "/tmp" {
		t.Fatal("set TMPDIR to disk scratch")
	}
	scratch, err := os.MkdirTemp(tmp, "claim-ux-browser-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(scratch) })
	cert, err := x509.ParseCertificate(site.TLS.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	spki := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	profile := filepath.Join(scratch, "chromium")
	browser := exec.Command("/usr/bin/chromium", "--headless", "--no-sandbox", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps", "--no-proxy-server", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "--remote-allow-origins=http://127.0.0.1", "--host-resolver-rules=MAP "+host+" 127.0.0.1, MAP * ~NOTFOUND", "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--user-data-dir="+profile, "about:blank")
	browser.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + scratch, "TMPDIR=" + scratch}
	demoBrowserProcess(t, browser, filepath.Join(scratch, "chromium.log"))
	deadline := time.Now().Add(15 * time.Second)
	var port string
	for {
		b, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if err == nil {
			port = strings.Split(string(b), "\n")[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Chromium startup timeout")
		}
		time.Sleep(20 * time.Millisecond)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	resp, err := client.Get("http://127.0.0.1:" + port + "/json/list")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tabs []struct {
		Type string
		URL  string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&tabs); err != nil {
		t.Fatal(err)
	}
	var wsURL string
	for _, tab := range tabs {
		if tab.Type == "page" {
			wsURL = tab.URL
			break
		}
	}
	ws, err := websocket.Dial(wsURL, "", "http://127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.Close() })
	parsed, _ := url.Parse(site.URL)
	return &demoCDP{t: t, ws: ws}, "https://" + host + ":" + parsed.Port()
}
