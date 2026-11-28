package console

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
)

// huntRelease is one authentic vendor release: its signed checksum list,
// signature and assets, all made with the feed's one vendor key.
type huntRelease struct {
	sums   string
	sig    string
	assets map[string][]byte
}

// huntFeed is the vendor feed over real HTTP with a mutable latest.txt and a
// mutable map of what each tag's download paths serve, so a test can replay
// one release's authentic files under another tag's paths.
type huntFeed struct {
	mu     sync.Mutex
	priv   ed25519.PrivateKey
	latest string
	serve  map[string]huntRelease // tag path -> what is served there
	real   map[string]huntRelease // tag -> its authentic files
}

func newHuntFeed(t *testing.T, fx *consoleFixture) *huntFeed {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	f := &huntFeed{priv: priv, serve: map[string]huntRelease{}, real: map[string]huntRelease{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/latest.txt", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		fmt.Fprintln(w, f.latest)
	})
	mux.HandleFunc("/dl/", func(w http.ResponseWriter, r *http.Request) {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/dl/"), "/", 2)
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		rel, ok := f.serve[parts[0]]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		switch parts[1] {
		case "SHA256SUMS.txt":
			fmt.Fprint(w, rel.sums)
		case "SHA256SUMS.txt.sig":
			fmt.Fprintln(w, rel.sig)
		default:
			b, ok := rel.assets[parts[1]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Write(b)
		}
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	fx.srv.cfg.SystemFeed = publicrelease.Feed{LatestURL: ts.URL + "/latest.txt", DownloadBase: ts.URL + "/dl", PubKey: base64.StdEncoding.EncodeToString(pub)}
	return f
}

// publish makes tag an authentic signed release with the given assets and
// serves it at its own paths. extraSums lines (e.g. versioned deb names)
// go into the signed list too.
func (f *huntFeed) publish(tag string, assets map[string][]byte, extraSums ...string) {
	var names []string
	for n := range assets {
		names = append(names, n)
	}
	sort.Strings(names)
	var sums strings.Builder
	for _, n := range names {
		s := sha256.Sum256(assets[n])
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(s[:]), n)
	}
	for _, l := range extraSums {
		sums.WriteString(l + "\n")
	}
	rel := huntRelease{sums: sums.String(), sig: base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, []byte(sums.String()))), assets: assets}
	f.mu.Lock()
	f.real[tag], f.serve[tag] = rel, rel
	f.mu.Unlock()
}

func (f *huntFeed) setLatest(tag string) { f.mu.Lock(); f.latest = tag; f.mu.Unlock() }

// replayAt serves release from's authentic files at tag at's paths.
func (f *huntFeed) replayAt(at, from string) {
	f.mu.Lock()
	f.serve[at] = f.real[from]
	f.mu.Unlock()
}
func (f *huntFeed) repair(tag string) { f.mu.Lock(); f.serve[tag] = f.real[tag]; f.mu.Unlock() }

func huntUpdate(t *testing.T, fx *consoleFixture, owner string, body map[string]any) map[string]any {
	t.Helper()
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", body, owner)
	if st != http.StatusOK {
		t.Fatalf("update %v = %d %v", body, st, out)
	}
	return waitJob(t, fx, owner, str(t, out, "job"))
}

// H6-M3: latest.txt is unsigned and the latest-resolved tag is never compared
// with the channel's current version. SECURE expectation: a "latest" request
// never moves the pointer to an older release than the channel already serves.
func TestHunt_H6_M3_LatestDiscoveryCannotRollTheChannelBack(t *testing.T) {
	fx := newConsoleFixture(t)
	feed := newHuntFeed(t, fx)
	feed.publish("v0.30.0", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.0 arm64")})
	feed.publish("v0.30.1", map[string][]byte{"carlos-linux-arm64": []byte("ELF v0.30.1 arm64 (security fix)")})
	seedBox(t, fx, "ie", "linux-arm64", "stable", "v0.30.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-hunt-m3")

	feed.setLatest("v0.30.1")
	if job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "spread": "0s"}); job["error"] != "" {
		t.Fatalf("setup: first update: %v", job)
	}
	before, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil || before.Current.Version != "v0.30.1" {
		t.Fatalf("setup: pointer %+v, %v", before, err)
	}

	// The attacker controls latest.txt and names the older authentic tag.
	feed.setLatest("v0.30.0")
	job := huntUpdate(t, fx, owner, map[string]any{"channel": "stable", "spread": "0s"})
	after, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	if after.Current.Version != "v0.30.1" {
		t.Fatalf("H6-M3: a no-version (latest) update moved stable BACK from v0.30.1 to %s with a fresh signature (PromotedAt %s -> %s); job %v",
			after.Current.Version, before.PromotedAt.Format("15:04:05"), after.PromotedAt.Format("15:04:05"), job["error"])
	}
}
