package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

type Getter func(ctx context.Context, key string) ([]byte, error)

func StoreGetter(st release.Store) Getter {
	return func(ctx context.Context, key string) ([]byte, error) {
		b, _, err := st.Get(ctx, key)
		return b, err
	}
}

func HTTPGetter(client *http.Client, base string) Getter {
	return func(ctx context.Context, key string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+key, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("ledger: GET %s: %s", key, resp.Status)
		}
		return io.ReadAll(io.LimitReader(resp.Body, MaxBlob+1))
	}
}

// checkHead refuses a HEAD that cannot name a chain. There is no empty
// ledger HEAD: Append writes HEAD.json only after the entry it points at, so
// a ledger with no entries has no HEAD object and the GET for it fails.
// Every HEAD therefore names at least one entry: a non-empty head_key, that
// entry's sha256 as 64 lowercase hex digits, and a count of one or more.
// Without this a HEAD of {} or null decodes to the zero value, the walk never
// starts, and the empty chain "verifies" with no head digest at all.
func checkHead(h Head) error {
	switch {
	case h.Count < 1:
		return fmt.Errorf("ledger: HEAD malformed: count %d, a HEAD names at least one entry", h.Count)
	case h.HeadKey == "":
		return fmt.Errorf("ledger: HEAD malformed: no head_key")
	case !isSHA256Hex(h.HeadSHA256):
		return fmt.Errorf("ledger: HEAD malformed: head_sha256 %q is not a sha256 digest", h.HeadSHA256)
	}
	return nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

type VerifyResult struct {
	Count      int
	HeadSHA256 string
}

// Verify walks HEAD back to the genesis entry, re-hashing every stored
// byte. It proves: HEAD's sha matches the head entry's bytes, every
// prev_sha256 matches the previous entry's bytes, the walk terminates at
// prev_key "", and the walked length equals HEAD's count.
func Verify(ctx context.Context, get Getter, sqid, app, name string) (VerifyResult, error) {
	hb, err := get(ctx, HeadKey(sqid, app, name))
	if err != nil {
		return VerifyResult{}, err
	}
	var head Head
	if err := json.Unmarshal(hb, &head); err != nil {
		return VerifyResult{}, fmt.Errorf("ledger: HEAD corrupt: %w", err)
	}
	if err := checkHead(head); err != nil {
		return VerifyResult{}, err
	}

	// The walk follows keys the CHAIN supplies (HEAD.json's head_key, then
	// each entry's prev_key), so those keys are exactly as trustworthy as the
	// bytes under verification. Pinning them to this ledger's own entries/
	// prefix is what stops a chain from grafting another ledger's history —
	// or any other object in the bucket — onto its own and still verifying
	// clean: every hash would agree, because the hashes are only ever
	// checked against what the chain itself claims.
	want := Prefix(sqid, app, name) + "entries/"

	key, wantSHA := head.HeadKey, head.HeadSHA256
	walked := 0
	for key != "" {
		if walked >= head.Count {
			return VerifyResult{}, fmt.Errorf("ledger: chain longer than HEAD count %d", head.Count)
		}
		if !strings.HasPrefix(key, want) {
			return VerifyResult{}, fmt.Errorf("ledger: %s: chain leaves ledger %q — key is outside %s", key, name, want)
		}
		eb, err := get(ctx, key)
		if err != nil {
			return VerifyResult{}, fmt.Errorf("ledger: %s: %w", key, err)
		}
		if got := SHA256Hex(eb); got != wantSHA {
			return VerifyResult{}, fmt.Errorf("ledger: %s: sha %s, chain says %s — bytes were altered", key, got, wantSHA)
		}
		var e Entry
		if err := json.Unmarshal(eb, &e); err != nil {
			return VerifyResult{}, fmt.Errorf("ledger: %s corrupt: %w", key, err)
		}
		if e.Ledger != name {
			return VerifyResult{}, fmt.Errorf("ledger: %s: entry names ledger %q, walking %q", key, e.Ledger, name)
		}
		key, wantSHA = e.PrevKey, e.PrevSHA256
		walked++
	}
	if walked != head.Count {
		return VerifyResult{}, fmt.Errorf("ledger: walked %d entries, HEAD count %d", walked, head.Count)
	}
	return VerifyResult{Count: walked, HeadSHA256: head.HeadSHA256}, nil
}
