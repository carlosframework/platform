// Package boxid binds the name a claim uses for a box to one AWS instance
// (region HA spec 1 §5.1). The binding is the box's own AWS-signed identity
// document, written once. Nothing else is evidence of a box's identity: not
// an edges file, not a status snapshot.
package boxid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/carlosframework/platform/internal/release"
)

const Prefix = "control/boxes/"

func Key(box string) string     { return Prefix + box + ".json" }
func BindKey(box string) string { return Prefix + box + ".bind.json" }

type Record struct {
	V                 int    `json:"v"`
	Box               string `json:"box"`
	IdentityDocument  string `json:"identity_document"`
	IdentitySignature string `json:"identity_signature"`
	WrittenAt         string `json:"written_at"`
}

// Bind is an operator's statement that a legacy label belongs to one
// instance. It names the exact record bytes it vouches for.
type Bind struct {
	RecordSHA256   string `json:"record_sha256"`
	InstanceID     string `json:"instance_id"`
	TofuInstanceID string `json:"tofu_instance_id"`
	Operator       string `json:"operator"`
	At             string `json:"at"`
}

// Publish writes a box's record create-only. Writing the same bytes again
// succeeds; a different record for the same box is ErrCASConflict, because
// a record is never replaced.
func Publish(ctx context.Context, s release.Store, rec Record) error {
	body, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("boxid: marshal: %w", err)
	}
	_, err = s.Put(ctx, Key(rec.Box), body, "")
	if !errors.Is(err, release.ErrCASConflict) {
		return err
	}
	cur, _, gerr := s.Get(ctx, Key(rec.Box))
	if gerr != nil {
		return fmt.Errorf("boxid: %s exists and cannot be read: %w", rec.Box, gerr)
	}
	if bytes.Equal(cur, body) {
		return nil
	}
	return fmt.Errorf("boxid: %s already has a different record: %w", rec.Box, release.ErrCASConflict)
}

// Load returns a box's record, its exact bytes (which a Bind's hash is over)
// and its bind when one exists. A missing record is os.ErrNotExist-wrapped.
// A record that names a different box than the key it is stored under is
// ErrUnverified: the key is part of the binding.
func Load(ctx context.Context, s release.Store, box string) (Record, []byte, *Bind, error) {
	raw, _, err := s.Get(ctx, Key(box))
	if err != nil {
		return Record{}, nil, nil, err
	}
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return Record{}, nil, nil, fmt.Errorf("boxid: %s: %w", box, err)
	}
	if rec.Box != box {
		// Another box's record, intact and validly signed, copied under
		// this name. Verify would accept it as that other box.
		return Record{}, nil, nil, fmt.Errorf("%w: the record stored for %q names %q", ErrUnverified, box, rec.Box)
	}
	braw, _, err := s.Get(ctx, BindKey(box))
	if errors.Is(err, os.ErrNotExist) {
		return rec, raw, nil, nil
	}
	if err != nil {
		return Record{}, nil, nil, err
	}
	var b Bind
	if err := json.Unmarshal(braw, &b); err != nil {
		return Record{}, nil, nil, fmt.Errorf("boxid: %s bind: %w", box, err)
	}
	return rec, raw, &b, nil
}
