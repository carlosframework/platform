package boxroles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

type Getter interface {
	Get(context.Context, string) ([]byte, string, error)
}

type Role string

const (
	Booting  Role = "booting"
	Serve    Role = "serve"
	Drain    Role = "drain"
	Platform Role = "platform"
	Scope         = "control/box-roles"
	MaxBody       = 4096
)

type Record struct {
	Role Role      `json:"role"`
	By   string    `json:"by,omitempty"`
	At   time.Time `json:"at,omitempty"`
}

var label = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?$`)

func ValidLabel(v string, max int) bool { return len(v) > 0 && len(v) <= max && label.MatchString(v) }
func Key(target string) (string, error) {
	value, max := target, 63
	if strings.HasPrefix(target, "@region-") {
		value, max = strings.TrimPrefix(target, "@region-"), 32
	}
	if !ValidLabel(value, max) {
		return "", fmt.Errorf("boxroles: invalid target %q", target)
	}
	return Scope + "/" + target + ".json", nil
}

// Read always charges both point reads, including when the first fails.
func Read(ctx context.Context, s Getter, ref, region string) (Role, error) {
	if !ValidLabel(ref, 63) || !ValidLabel(region, 32) {
		return Booting, errors.New("boxroles: invalid box or region")
	}
	own, _ := Key(ref)
	regional, _ := Key("@region-" + region)
	a, ae := read(ctx, s, own)
	b, be := read(ctx, s, regional)
	if err := errors.Join(ae, be); err != nil {
		return Booting, err
	}
	if a != nil {
		return a.Role, nil
	}
	if b != nil {
		return b.Role, nil
	}
	return Serve, nil
}
func read(ctx context.Context, s Getter, key string) (*Record, error) {
	body, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r, err := Decode(body)
	if err != nil {
		return nil, fmt.Errorf("boxroles: %s: %w", key, err)
	}
	return &r, nil
}
func Decode(body []byte) (Record, error) {
	if len(body) > MaxBody {
		return Record{}, errors.New("boxroles: body exceeds 4096 bytes")
	}
	// Tokenize the object to reject duplicate keys as well as unknown fields.
	d := json.NewDecoder(bytes.NewReader(body))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return Record{}, errors.New("boxroles: expected object")
	}
	r := Record{}
	seen := map[string]bool{}
	for d.More() {
		tok, err = d.Token()
		if err != nil {
			return Record{}, err
		}
		k, ok := tok.(string)
		if !ok || seen[k] {
			return Record{}, errors.New("boxroles: duplicate field")
		}
		seen[k] = true
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return Record{}, err
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return Record{}, errors.New("boxroles: null field")
		}
		switch k {
		case "role":
			err = json.Unmarshal(raw, &r.Role)
		case "by":
			err = json.Unmarshal(raw, &r.By)
		case "at":
			err = json.Unmarshal(raw, &r.At)
		default:
			return Record{}, fmt.Errorf("boxroles: unknown field %q", k)
		}
		if err != nil {
			return Record{}, err
		}
	}
	if _, err = d.Token(); err != nil {
		return Record{}, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return Record{}, errors.New("boxroles: trailing data")
	}
	if r.Role != Serve && r.Role != Drain && r.Role != Platform {
		return Record{}, errors.New("boxroles: invalid desired role")
	}
	return r, nil
}
