package edge

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// This is test wiring, not a production serving bypass. Task 3 installs the
// transport only after resident admission and puts accounting below gzip.
func demoBannerTestProxy(t *testing.T, target *url.URL, transport http.RoundTripper, host string) http.Handler {
	t.Helper()
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = demoBannerTransport{base: transport, host: host, reportOrigin: "https://console.example.com"}
	e := new(Edge)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e.serveDemoAsset(w, r) {
			return
		}
		if g := newGzipWriter(w, r); g != nil {
			defer g.finish()
			w = g
		}
		w = e.beginDemoResponse(w, r)
		proxy.ServeHTTP(w, r)
	})
}

func TestDemoBannerBrowser(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_BROWSER_TESTS") != "1" {
		t.Skip("set CARLOS_DEMO_BROWSER_TESTS=1 to run installed Chromium via CDP")
	}
	if _, err := exec.LookPath("geckodriver"); err != nil {
		t.Log("Firefox: NOT RUN, outstanding evidence; no Firefox driver is installed.")
	} else {
		t.Log("Firefox: NOT RUN, outstanding evidence; this witness drives Chromium CDP only.")
	}
	t.Log("Safari: NOT RUN, outstanding Task 6 check.")
	if _, err := os.Stat("/usr/bin/chromium"); err != nil {
		t.Fatalf("Chromium required: %v", err)
	}
	tmp := os.Getenv("TMPDIR")
	if tmp == "" || filepath.Clean(tmp) == "/tmp" {
		t.Fatal("set TMPDIR to disk scratch before browser tests")
	}
	scratch, err := os.MkdirTemp(tmp, "db-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(scratch); err != nil {
			t.Error(err)
		}
	})
	binary := filepath.Join(scratch, "shop")
	build := exec.CommandContext(t.Context(), "go", "build", "-p", "1", "-o", binary, ".")
	build.Dir = "testdata/demo-protections"
	build.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=readonly", "GOTOOLCHAIN=local")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v\n%s", err, out)
	}
	socket := filepath.Join(scratch, "shop.sock")
	fixture := exec.Command(binary, "--socket", socket, "--db", filepath.Join(scratch, "shop.db"))
	fixture.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + scratch, "TMPDIR=" + scratch}
	demoBrowserProcess(t, fixture, filepath.Join(scratch, "app.log"))
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(filepath.Join(scratch, "app.log"))
			t.Fatalf("fixture socket: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	upstream := &http.Transport{Proxy: nil, DisableCompression: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer upstream.CloseIdleConnections()
	e, rt, counter := demoTrafficFixture(t, nil)
	e.gzipOn = true
	if err := e.reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	wrapped, ok := e.current()[rt.Host].proxy.(assetScrubbedProxy)
	if !ok {
		t.Fatal("missing production proxy wrapper")
	}
	transport, ok := wrapped.proxy.Transport.(demoBannerTransport)
	if !ok {
		t.Fatal("missing production banner transport")
	}
	transport.base = upstream
	wrapped.proxy.Transport = transport

	var mu sync.Mutex
	requests := map[string]int{}
	foreignRequests := 0
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		foreignRequests++
		mu.Unlock()
		w.WriteHeader(204)
	}))
	defer foreign.Close()
	handler := e
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	defer site.Close()
	// Trust only httptest's certificate key, for this isolated browser profile.
	cert, err := x509.ParseCertificate(site.TLS.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	spki := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	profile := filepath.Join(scratch, "chromium")
	browser := exec.Command("/usr/bin/chromium", "--headless", "--no-sandbox", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps", "--no-proxy-server", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "--remote-allow-origins=http://127.0.0.1", "--host-resolver-rules=MAP "+rt.Host+" 127.0.0.1, MAP * ~NOTFOUND", "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--user-data-dir="+profile, "about:blank")
	browser.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + scratch, "TMPDIR=" + scratch}
	demoBrowserProcess(t, browser, filepath.Join(scratch, "chromium.log"))
	var port string
	deadline = time.Now().Add(15 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(profile, "DevToolsActivePort"))
		if err == nil {
			port = strings.Split(string(b), "\n")[0]
			break
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(filepath.Join(scratch, "chromium.log"))
			t.Fatalf("Chromium startup: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{Proxy: nil}}
	defer client.CloseIdleConnections()
	response, err := client.Get("http://127.0.0.1:" + port + "/json/list")
	if err != nil {
		t.Fatal(err)
	}
	var tabs []struct {
		Type string `json:"type"`
		URL  string `json:"webSocketDebuggerUrl"`
	}
	err = json.NewDecoder(response.Body).Decode(&tabs)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	wsURL := ""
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
	defer ws.Close()
	cdp := &demoCDP{t: t, ws: ws}
	t.Logf("Browser version: %s", cdp.call("Browser.getVersion", nil))
	cdp.call("Page.enable", nil)
	cdp.call("Network.enable", nil)
	parsed, _ := url.Parse(site.URL)
	origin := "https://" + rt.Host + ":" + parsed.Port()
	navigate := func(path string) {
		cdp.call("Page.navigate", map[string]any{"url": origin + path})
		cdp.wait(`window.demoReady === true && location.pathname === ` + demoJSON(strings.Split(path, "?")[0]))
	}
	navigate("/?foreign=" + url.QueryEscape(foreign.URL))
	cdp.check(`document.querySelectorAll('#carlos-demo-warning').length===1 && document.querySelectorAll('link[href="/.carlos/demo/banner.css"]').length===1`)
	cdp.check(`document.querySelector('#carlos-demo-warning').textContent.includes(` + demoJSON(strings.TrimSuffix(demoUXCopy["BANNER-UX-01"], " {hours} h left")) + `) && getComputedStyle(document.querySelector('#carlos-demo-warning')).position==='sticky'`)
	cdp.check(`window.externalRan===true && window.inlineRan!==true && document.querySelector('#fetched').textContent==='shop' && document.cookie.includes('shop_script=1') && document.cookie.includes('shop_server=1')`)
	cdp.check(`document.querySelector('#carlos-demo-warning a').href==='https://console.example.com/demo/report?host=` + rt.Host + `' && document.querySelector('#carlos-demo-warning a').rel==='noopener noreferrer'`)
	t.Log("Chromium DOM: one sticky warning and stylesheet; external same-origin script, self fetch, server cookie and script cookie work; inline script did not run; report URL contains only canonical host.")
	cdp.eval(`document.querySelector('#self-form').submit(); true`)
	cdp.wait(`location.pathname==='/shop' && window.demoReady===true && document.querySelector('#count').textContent==='1'`)
	t.Log("Chromium form: same-origin POST succeeded; SQLite count is 1.")
	cdp.eval(`document.querySelector('#deep').click(); true`)
	cdp.wait(`location.pathname==='/shop/deep' && window.demoReady===true && !!document.querySelector('#carlos-demo-warning')`)
	navigate("/shop/direct?foreign=" + url.QueryEscape(foreign.URL))
	cdp.eval(`document.querySelector("#carlos-demo-warning").open=true; true`)
	// At a 320px viewport, doubling CSS pixel sizes exercises 200% zoom's
	// reflow rather than merely enlarging a screenshot with pinch zoom.
	cdp.call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 320, "height": 900, "deviceScaleFactor": 1, "mobile": true})
	for _, zoom := range []int{1, 2} {
		cdp.eval(fmt.Sprintf("document.documentElement.style.zoom=%d; true", zoom))
		t.Logf("Zoom geometry: %s", cdp.eval(`(()=>{const b=document.querySelector("#carlos-demo-warning");return {banner:b.getBoundingClientRect().toJSON(),link:b.querySelector("a").getBoundingClientRect().toJSON(),main:document.querySelector("main").getBoundingClientRect().toJSON()}})()`))
		cdp.check(`(()=>{const b=document.querySelector('#carlos-demo-warning'),a=b.querySelector('a'),r=b.getBoundingClientRect(),q=a.getBoundingClientRect();return r.left>=0 && r.right<=innerWidth+1 && q.left>=r.left && q.right<=r.right+1 && q.bottom<=r.bottom+1 && document.querySelector('main').getBoundingClientRect().top>=r.bottom && r.height>0 && getComputedStyle(b).fontSize==='14.72px'})()`)
		t.Logf("Chromium layout: 320px width, %d%% CSS zoom, banner and report link fit; geometry=%s", zoom*100, cdp.eval(`(()=>{const r=document.querySelector('#carlos-demo-warning').getBoundingClientRect();return {width:r.width,height:r.height,viewport:innerWidth,zoom:document.documentElement.style.zoom}})()`))
	}
	cdp.eval(`document.documentElement.style.zoom=1; true`)
	// A plain HTTP client supplies no Fetch Metadata headers.
	request, err := http.NewRequestWithContext(t.Context(), "GET", site.URL+"/shop/no-metadata", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Host = rt.Host
	noMetadata, err := site.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(noMetadata.Body)
	noMetadata.Body.Close()
	if err != nil || noMetadata.StatusCode != 200 || strings.Count(string(body), `id="carlos-demo-warning"`) != 1 {
		t.Fatalf("absent Fetch Metadata: %d %v", noMetadata.StatusCode, err)
	}
	t.Log("Direct navigation, clicked deep link and GET without Fetch Metadata retained the app path and received one warning.")
	cdp.eval(`window.hostile(` + demoJSON(foreign.URL) + `); true`)
	cdp.wait(`window.foreignFetchBlocked===true && ['form-action','connect-src','img-src','script-src-elem'].every(d=>window.violations.includes(d))`)
	cdp.check(`!document.querySelector('#carlos-demo-warning') && location.pathname==='/shop/direct'`)
	mu.Lock()
	hits := foreignRequests
	observed := fmt.Sprint(requests)
	mu.Unlock()
	if hits != 0 {
		t.Fatalf("foreign server received %d requests", hits)
	}
	t.Logf("Hostile same-origin JavaScript removed the notice. CSP still blocked foreign form, fetch, image and script; violations=%s; foreign server requests=%d", cdp.eval("window.violations"), hits)
	counter.mu.Lock()
	requestsCount, byteCount := counter.requests, counter.bytes
	counter.mu.Unlock()
	if requestsCount == 0 || byteCount == 0 {
		t.Fatal("browser bypassed resident accounting")
	}
	t.Logf("Production resident pipeline: requests=%d bytes=%d", requestsCount, byteCount)
	t.Logf("Loopback edge network observations: %s", observed)
	for _, path := range []string{"/.carlos/demo/banner.css", "/static/tokens.css", "/static/theme.css", "/static/rastrillo.js", "/style.css", "/app.js", "/api/shop", "/shop", "/shop/deep"} {
		mu.Lock()
		n := requests[path]
		mu.Unlock()
		if n == 0 {
			t.Errorf("missing network request %s", path)
		}
	}
}

func demoBrowserProcess(t *testing.T, cmd *exec.Cmd, logPath string) {
	t.Helper()
	log, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
		_ = log.Close()
	})
}

type demoCDP struct {
	t        *testing.T
	ws       *websocket.Conn
	id       int
	security []string
}

func (c *demoCDP) call(method string, params any) json.RawMessage {
	c.t.Helper()
	c.id++
	_ = c.ws.SetDeadline(time.Now().Add(15 * time.Second))
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": c.id, "method": method, "params": params}); err != nil {
		c.t.Fatal(err)
	}
	for {
		var msg struct {
			Method string `json:"method"`
			Params struct {
				Entry struct{ Source, Text string } `json:"entry"`
			} `json:"params"`
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := websocket.JSON.Receive(c.ws, &msg); err != nil {
			c.t.Fatal(err)
		}
		if msg.Method == "Log.entryAdded" && msg.Params.Entry.Source == "security" && (strings.Contains(msg.Params.Entry.Text, "Content Security Policy") || strings.Contains(msg.Params.Entry.Text, "Content-Security-Policy") || strings.Contains(msg.Params.Entry.Text, "Blocked script execution")) {
			c.security = append(c.security, msg.Params.Entry.Text)
		}
		if msg.ID == c.id {
			if len(msg.Error) > 0 {
				c.t.Fatalf("CDP %s: %s", method, msg.Error)
			}
			return msg.Result
		}
	}
}
func (c *demoCDP) eval(expression string) json.RawMessage {
	c.t.Helper()
	result := c.call("Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true, "awaitPromise": true})
	var out struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(result, &out); err != nil {
		c.t.Fatal(err)
	}
	if len(out.Exception) > 0 {
		c.t.Fatalf("JS %s: %s", expression, out.Exception)
	}
	return out.Result.Value
}
func (c *demoCDP) check(expression string) {
	c.t.Helper()
	if got := string(c.eval(expression)); got != "true" {
		c.t.Fatalf("DOM assertion %s: %s", expression, got)
	}
}
func (c *demoCDP) wait(expression string) {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if string(c.eval(expression)) == "true" {
			return
		}
		if time.Now().After(deadline) {
			c.t.Fatalf("DOM wait: %s", expression)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
func demoJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
