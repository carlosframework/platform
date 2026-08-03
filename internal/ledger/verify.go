package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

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

type VerifyResult struct {
	Count      int
	HeadSHA256 string
}

// Verify walks HEAD back to the genesis entry, re-hashing every stored
// byte. It proves: HEAD's sha matches the head entry's bytes, every
// prev_sha256 matches the previous entry's bytes, the walk terminates at
// prev_key "", and the walked length equals HEAD's count.
//
// The walk itself is Walk's — the prefix pin, the re-hash and the ledger-name
// check live there now, so a verifier and a reader can never drift apart on
// what "checked" means. What stays here is the part only a full verification
// can say: that the chain is exactly as long as HEAD claims. Verify's job is
// the WHOLE chain, so it pages until the cursor comes back zero.
func Verify(ctx context.Context, get Getter, sqid, app, name string) (VerifyResult, error) {
	hb, err := get(ctx, HeadKey(sqid, app, name))
	if err != nil {
		return VerifyResult{}, err
	}
	var head Head
	if err := json.Unmarshal(hb, &head); err != nil {
		return VerifyResult{}, fmt.Errorf("ledger: HEAD corrupt: %w", err)
	}

	cur := Cursor{Key: head.HeadKey, SHA256: head.HeadSHA256}
	walked := 0
	for cur.Key != "" {
		// Ask for ONE more than HEAD says is left. A chain longer than its
		// count is a corruption Verify must name, and the only way to see it
		// is to be willing to read past the claimed end — bounded, and only
		// ever by one.
		limit := head.Count - walked + 1
		if limit > MaxWalk {
			limit = MaxWalk
		}
		if limit < 1 {
			limit = 1
		}
		steps, next, err := Walk(ctx, get, sqid, app, name, cur, limit)
		if err != nil {
			return VerifyResult{}, err
		}
		if len(steps) == 0 {
			// A live cursor that yields nothing would spin this loop forever.
			// Walk cannot produce it today; refusing costs one comparison and
			// means it never can.
			return VerifyResult{}, fmt.Errorf("ledger: %s: walk made no progress", cur.Key)
		}
		walked += len(steps)
		if walked > head.Count {
			return VerifyResult{}, fmt.Errorf("ledger: chain longer than HEAD count %d", head.Count)
		}
		cur = next
	}
	if walked != head.Count {
		return VerifyResult{}, fmt.Errorf("ledger: walked %d entries, HEAD count %d", walked, head.Count)
	}
	return VerifyResult{Count: walked, HeadSHA256: head.HeadSHA256}, nil
}
