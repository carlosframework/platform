package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// instanceDelete retires one instance record. Idempotent server-side (the
// caller's goal is "not there"). A 202 is a delete the console accepted
// and will finish once a box has cleaned up (a file seed that was never
// ready, FS-13); a caller that only needs "accepted" treats it as done.
func (s *apiSession) instanceDelete(ctx context.Context, a apiAcct, app, host string, messages ...string) error {
	_, err := s.instanceDeleteAnswer(ctx, a, app, host, messages...)
	return err
}

// instanceDeleteAnswer is instanceDelete that also returns the console's
// sentence for a 202 (pending), "" for a delete that is done.
func (s *apiSession) instanceDeleteAnswer(ctx context.Context, a apiAcct, app, host string, messages ...string) (pending string, err error) {
	status, body, err := s.deleteJSON(ctx, apiPath(a, app, "/instances/"+url.PathEscape(host)), messages...)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
		return "", nil
	case http.StatusAccepted:
		var out struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &out) != nil || out.Message == "" {
			return "", errors.New("unreadable response")
		}
		return out.Message, nil
	}
	return "", apiErrorFromBody(status, body)
}

// printInstanceDeleted is instances delete's success output: the console's
// own sentence for a pending delete (FS-13), else the ordinary line.
func printInstanceDeleted(w io.Writer, host, pending string) {
	if pending != "" {
		fmt.Fprintln(w, pending)
		return
	}
	fmt.Fprintf(w, "%s %s — its route retires on the next reconcile pass; parked data stays\n",
		colorFor(w).ok("deleted instance"), host)
}
