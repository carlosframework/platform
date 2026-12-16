package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// TestSigninWatchPrintsTheRecordHost (branch review P2 #2): a sign-in host
// is printed by its record host, never its namespace alias, which the edge
// answers with a 401 and no sign-in link. The deploying line and both
// watches' live lines say so; a password host keeps its alias.
func TestSigninWatchPrintsTheRecordHost(t *testing.T) {
	const alias = "shop.acme.names.test"
	signinWithAlias := func() []apiInstanceRecord {
		r := signinRec(swHost, swChannel, "", "on")
		r.PublicHost = alias
		return []apiInstanceRecord{r}
	}

	t.Run("deploying line", func(t *testing.T) {
		line := deployingLine([]string{swHost}, swChannel, publicHosts(signinWithAlias()))
		if line != "deploying https://"+swHost {
			t.Fatalf("deploying line = %q, want the record host", line)
		}
	})

	t.Run("password host keeps its alias", func(t *testing.T) {
		gated := true
		recs := []apiInstanceRecord{{Host: swHost, PublicHost: alias, Gated: &gated, GateKind: "password"}}
		if got := watchTargetsFor([]string{swHost}, recs, "")[0].shown(); got != alias {
			t.Fatalf("password host shown as %q, want its alias", got)
		}
	})

	t.Run("static watch", func(t *testing.T) {
		e := versionEdge(t, swVer)
		useSigninTLS(t, e.srv)
		pointWatchAt(t, e)
		recs := signinWithAlias()
		sess := r3Console(t, r3PassOK)
		var out bytes.Buffer
		targets := passGatedTargets(&out, watchTargetsFor([]string{swHost}, recs, ""), gatedHosts(recs), swVer, swChannel,
			sess.watchPassFetcher(apiAcct{Seg: "acme"}, "shop", recs))
		if _, err := watchVersionLive(&out, targets, swVer, 2*time.Second, 50*time.Millisecond, nil); err != nil {
			t.Fatalf("watch: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "live https://"+swHost) || strings.Contains(out.String(), alias) {
			t.Fatalf("the static watch does not name the record host alone:\n%s", out.String())
		}
	})

	t.Run("rollout watch", func(t *testing.T) {
		e := versionEdge(t, swVer)
		useSigninTLS(t, e.srv)
		pointWatchAt(t, e)
		recs := signinWithAlias()
		sess := r3Console(t, r3PassOK, `{"instances":[{"host":"`+swHost+`"}]}`)
		rw := newDeployWatch(context.Background(), sess, apiAcct{Seg: "acme"}, "shop", swVer, swChannel, "", 2*time.Second, gatedHosts(recs))
		var out bytes.Buffer
		rw.w, rw.onURL = &out, nil
		rw.interval, rw.listEvery = 20*time.Millisecond, 50*time.Millisecond
		if err := rw.run(watchTargetsFor([]string{swHost}, recs, "")); err != nil {
			t.Fatalf("watch: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "live https://"+swHost) || strings.Contains(out.String(), alias) {
			t.Fatalf("the rollout watch does not name the record host alone:\n%s", out.String())
		}
	})
}
