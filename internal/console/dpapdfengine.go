package console

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"time"
)

const (
	// dpaPDFMax caps the engine's answer; a larger one is an error.
	dpaPDFMax = 10 << 20
	// dpaPDFTimeout is the overall deadline for one engine call.
	dpaPDFTimeout = 30 * time.Second
)

// dpaPDFDeadline is dpaPDFTimeout; tests shorten it.
var dpaPDFDeadline = dpaPDFTimeout

// pdfFromHTML posts the three HTML documents to the engine's Chromium
// route and returns the PDF. It is the operator-side call: it does not use
// the tenant proxy or its metering. Errors are short categories that are
// safe to log; they never carry the engine address or its response.
func pdfFromHTML(ctx context.Context, client *http.Client, engine string, index, header, footer []byte) ([]byte, error) {
	base, err := url.Parse(engine)
	if err != nil || base.Scheme != "http" || base.Hostname() == "" {
		return nil, errors.New("engine unreachable")
	}
	target := base.JoinPath("forms", "chromium", "convert", "html").String()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, f := range []struct {
		name string
		data []byte
	}{{"index.html", index}, {"header.html", header}, {"footer.html", footer}} {
		// Writes to a bytes.Buffer cannot fail, so errors here are not expected.
		part, err := mw.CreateFormFile("files", f.name)
		if err != nil {
			return nil, errors.New("engine unreachable")
		}
		_, _ = part.Write(f.data)
	}
	for _, kv := range [][2]string{
		{"paperWidth", "8.27"}, {"paperHeight", "11.7"},
		{"marginTop", "1"}, {"marginBottom", "1"},
		{"marginLeft", "0.8"}, {"marginRight", "0.8"},
		{"printBackground", "true"},
	} {
		// WriteField only writes to the bytes.Buffer, which cannot fail.
		_ = mw.WriteField(kv[0], kv[1])
	}
	if err := mw.Close(); err != nil {
		return nil, errors.New("engine unreachable")
	}

	ctx, cancel := context.WithTimeout(ctx, dpaPDFDeadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, &body)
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
	pdf, err := io.ReadAll(io.LimitReader(resp.Body, dpaPDFMax+1))
	if err != nil {
		return nil, pdfEngineErr(ctx, err)
	}
	if len(pdf) > dpaPDFMax {
		return nil, errors.New("too large")
	}
	if !bytes.HasPrefix(pdf, []byte("%PDF-")) {
		return nil, errors.New("not a pdf")
	}
	return pdf, nil
}

func pdfEngineErr(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return errors.New("timeout")
	}
	return errors.New("engine unreachable")
}
