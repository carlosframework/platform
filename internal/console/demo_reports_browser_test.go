package console

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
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

// Follows internal/edge/demo_banner_browser_test.go's opt-in CDP harness.
func TestDemoReportBrowser(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_BROWSER_TESTS") != "1" {
		t.Skip("set CARLOS_DEMO_BROWSER_TESTS=1 to run installed Chromium via CDP")
	}
	if _, err := os.Stat("/usr/bin/chromium"); err != nil {
		t.Fatalf("Chromium required: %v", err)
	}
	if tmp := os.Getenv("TMPDIR"); tmp == "" || filepath.Clean(tmp) == "/tmp" {
		t.Fatal("set TMPDIR to disk scratch before browser tests")
	}
	// Keep Chromium's Unix socket path below the platform length limit.
	scratch, err := os.MkdirTemp(os.Getenv("TMPDIR"), "dr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })
	s, d := reportFixture(t)
	posts := make(chan http.Header, 1)
	site := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/demo/report" {
			select {
			case posts <- r.Header.Clone():
			default:
				t.Error("unexpected extra report submission")
			}
		}
		s.mux.ServeHTTP(w, r)
	}))
	defer site.Close()
	parsed, err := url.Parse(site.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Origin = "https://console.example.com:" + parsed.Port()
	cert, err := x509.ParseCertificate(site.TLS.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	spki := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	profile := filepath.Join(scratch, "chromium")
	browser := exec.Command("/usr/bin/chromium", "--headless", "--no-sandbox", "--disable-gpu", "--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps", "--no-proxy-server", "--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0", "--remote-allow-origins=http://127.0.0.1", "--host-resolver-rules=MAP console.example.com 127.0.0.1, MAP * ~NOTFOUND", "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--user-data-dir="+profile, "about:blank")
	browser.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + scratch, "TMPDIR=" + scratch}
	reportBrowserProcess(t, browser, filepath.Join(scratch, "chromium.log"))
	var port string
	deadline := time.Now().Add(15 * time.Second)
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
	cdp := &reportCDP{t: t, ws: ws}
	t.Logf("Browser version: %s", cdp.call("Browser.getVersion", nil))
	cdp.call("Page.enable", nil)
	formURL := s.cfg.Origin + "/demo/report?host=" + url.QueryEscape(d.Host)
	cdp.call("Page.navigate", map[string]any{"url": formURL})
	cdp.wait(`document.readyState==='complete' && !!document.querySelector('form')`)
	cdp.check(`document.querySelector('#details').maxLength===300 && !document.cookie.includes('__Host-carlos-demo-report')`)
	// Submit through the browser, without supplying an Origin or a cookie.
	cdp.eval(`document.querySelector('#details').value='界'.repeat(300); document.querySelector('form').requestSubmit(); true`)
	cdp.wait(`!!document.querySelector('[role="status"]')`)
	confirmation, _ := json.Marshal(demoReportCopy["sent"])
	cdp.check(`document.querySelector('[role="status"]').textContent===` + string(confirmation))
	select {
	case headers := <-posts:
		if headers.Get("Origin") != s.cfg.Origin || headers.Get("Referer") != formURL {
			t.Fatalf("browser Origin=%q Referer=%q", headers.Get("Origin"), headers.Get("Referer"))
		}
		cookies := (&http.Request{Header: headers}).CookiesNamed(demoReportCookie)
		if len(cookies) != 1 {
			t.Fatalf("browser sent %d report cookies", len(cookies))
		}
	default:
		t.Fatal("browser did not POST the form")
	}
	rows, _, err := s.store.ListDemoReports(t.Context(), "", 50)
	if err != nil || len(rows) != 1 || rows[0].Host != d.Host || rows[0].Details != strings.Repeat("界", 300) {
		t.Fatalf("browser reports=%+v error=%v", rows, err)
	}
	t.Log("Chromium loaded the HTTPS form, sent the exact Origin and signed cookie, and stored one 900-byte report with a rendered confirmation.")
	t.Log("Firefox and Safari: NOT RUN, outstanding browser evidence.")
}

func reportBrowserProcess(t *testing.T, cmd *exec.Cmd, logPath string) {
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

type reportCDP struct {
	t  *testing.T
	ws *websocket.Conn
	id int
}

func (c *reportCDP) call(method string, params any) json.RawMessage {
	c.t.Helper()
	c.id++
	_ = c.ws.SetDeadline(time.Now().Add(15 * time.Second))
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": c.id, "method": method, "params": params}); err != nil {
		c.t.Fatal(err)
	}
	for {
		var msg struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := websocket.JSON.Receive(c.ws, &msg); err != nil {
			c.t.Fatal(err)
		}
		if msg.ID == c.id {
			if len(msg.Error) > 0 {
				c.t.Fatalf("CDP %s: %s", method, msg.Error)
			}
			return msg.Result
		}
	}
}
func (c *reportCDP) eval(expression string) json.RawMessage {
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
func (c *reportCDP) check(expression string) {
	c.t.Helper()
	if got := string(c.eval(expression)); got != "true" {
		c.t.Fatalf("DOM assertion %s: %s", expression, got)
	}
}
func (c *reportCDP) wait(expression string) {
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
