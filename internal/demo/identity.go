package demo

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"strings"
)

type Identity struct {
	ID, Name, App string
	Token         string   `json:"-"`
	TokenHash     [32]byte `json:"-"`
}

func NewIdentity(r io.Reader) (Identity, error) {
	var id Identity
	raw := make([]byte, 16)
	if _, err := io.ReadFull(r, raw); err != nil {
		return id, err
	}
	id.ID = base64.RawURLEncoding.EncodeToString(raw)
	raw = make([]byte, 32)
	if _, err := io.ReadFull(r, raw); err != nil {
		return Identity{}, err
	}
	id.Token = base64.RawURLEncoding.EncodeToString(raw)
	id.TokenHash = sha256.Sum256(raw)
	values := [3]int64{}
	for i, n := range []int64{128, 128, 100} {
		v, err := rand.Int(r, big.NewInt(n))
		if err != nil {
			return Identity{}, err
		}
		values[i] = v.Int64()
	}
	id.Name = fmt.Sprintf("%s-%s-%02d", adjectives[values[0]], nouns[values[1]], values[2])
	id.App = AppPrefix + id.Name
	return id, nil
}

func ValidPublicName(s string) bool {
	parts := strings.Split(s, "-")
	if len(parts) != 3 || len(parts[2]) != 2 || parts[2][0] < '0' || parts[2][0] > '9' || parts[2][1] < '0' || parts[2][1] > '9' {
		return false
	}
	found := func(words []string, w string) bool {
		for _, v := range words {
			if v == w {
				return true
			}
		}
		return false
	}
	return found(adjectives[:], parts[0]) && found(nouns[:], parts[1])
}
