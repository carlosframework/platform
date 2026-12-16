package main

// The bounded readers behind getJSON, getJSONHeader, getJSONLimit and
// postJSONLimit.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// getJSONDefaultLimit is how much of an answer getJSON reads.
const getJSONDefaultLimit = 1 << 20

// errResponseTooLarge is an answer longer than the caller's limit: never a
// truncated body handed back as if it were whole.
var errResponseTooLarge = errors.New("the console's answer is larger than this command reads")

// getJSONLimit is getJSON for an answer that can pass 1 MiB: it reads at
// most limit bytes and fails with errResponseTooLarge past them.
func (s *apiSession) getJSONLimit(ctx context.Context, path string, limit int64) (int, []byte, error) {
	status, _, body, err := s.getJSONHeaderLimit(ctx, path, limit)
	return status, body, err
}

// postJSONLimit is postJSON for an answer that can pass 1 MiB: it reads at
// most limit bytes and fails with errResponseTooLarge past them, where
// postJSON would hand back a truncated body.
func (s *apiSession) postJSONLimit(ctx context.Context, path string, in any, limit int64) (int, []byte, error) {
	raw, err := json.Marshal(in)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.c.base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	status, _, body, err := s.doLimit(req, limit)
	return status, body, err
}

// getJSONHeaderLimit is the one GET reader: it reads limit+1 bytes so an
// answer of exactly limit bytes is whole and one byte more is an error.
func (s *apiSession) getJSONHeaderLimit(ctx context.Context, path string, limit int64) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.c.base+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	return s.doLimit(req, limit)
}

// doLimit sends req with the session's bearer and reads at most limit
// bytes of the answer: one byte more is errResponseTooLarge.
func (s *apiSession) doLimit(req *http.Request, limit int64) (int, http.Header, []byte, error) {
	if s.c.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.c.token)
	}
	res, err := s.c.httpc.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer res.Body.Close()
	if merr := consoleMoved(s.c.base, res.StatusCode, res.Header.Get("Location")); merr != nil {
		return res.StatusCode, res.Header, nil, offerConsoleMovedFor(req.Context(), merr)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return res.StatusCode, res.Header, nil, err
	}
	if int64(len(body)) > limit {
		return res.StatusCode, res.Header, nil, errResponseTooLarge
	}
	return res.StatusCode, res.Header, body, nil
}
