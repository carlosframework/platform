package edgesfile

import (
	"bytes"
	"encoding/json"
	"slices"
)

// PoolEvidence preserves unknown and malformed membership without losing holder evidence.
type PoolEvidence json.RawMessage

func (p PoolEvidence) Pools() ([]string, bool) {
	if len(p) == 0 || bytes.Equal(bytes.TrimSpace(p), []byte("null")) {
		return nil, false
	}
	var raw []json.RawMessage
	if json.Unmarshal(p, &raw) != nil || raw == nil {
		return nil, false
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		var pool string
		if bytes.Equal(bytes.TrimSpace(item), []byte("null")) || json.Unmarshal(item, &pool) != nil {
			return nil, false
		}
		if len(pool) > 16 {
			return nil, false
		}
		for _, c := range pool {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return nil, false
			}
		}
		if slices.Contains(out, pool) {
			return nil, false
		}
		out = append(out, pool)
	}
	return out, true
}

func (p PoolEvidence) Serves(pool string) bool {
	pools, known := p.Pools()
	return known && slices.Contains(pools, pool)
}

func (p *PoolEvidence) UnmarshalJSON(raw []byte) error { *p = append((*p)[:0], raw...); return nil }
func (p PoolEvidence) MarshalJSON() ([]byte, error) {
	if len(p) == 0 {
		return []byte("null"), nil
	}
	return p, nil
}
