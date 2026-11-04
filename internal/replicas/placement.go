package replicas

import (
	"bytes"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
)

func (a *Assignment) Contains(box string) bool {
	return a != nil && slices.Contains(a.Boxes, box)
}

func ValidateAssignment(a Assignment) error {
	if len(a.invalid) != 0 || a.Desired <= 0 || len(a.Boxes) > a.Desired {
		return ErrInvalid
	}
	seen := make(map[string]bool, len(a.Boxes)+len(a.Retiring))
	for _, labels := range [][]string{a.Boxes, a.Retiring} {
		for i, label := range labels {
			if !controlname.ValidLabel(label) || seen[label] || (i > 0 && labels[i-1] >= label) {
				return ErrInvalid
			}
			seen[label] = true
		}
	}
	return nil
}

// HasUnknownFields identifies assignments a typed writer cannot edit safely.
func (a Assignment) HasUnknownFields() bool { return len(a.extra) != 0 }

func (a Assignment) MarshalJSON() ([]byte, error) {
	if len(a.invalid) != 0 {
		return a.invalid, nil
	}
	type wire Assignment
	raw, err := json.Marshal(wire(a))
	if err != nil || len(a.extra) == 0 {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	for name, value := range a.extra {
		fields[name] = value
	}
	return json.Marshal(fields)
}

// Decode additive members without making the whole record unreadable.
// Validation, rather than decoding, decides whether a shape can be used.
func (a *Assignment) UnmarshalJSON(raw []byte) error {
	canonical, err := json.Marshal(json.RawMessage(raw))
	if err != nil {
		return err
	}
	var next Assignment
	invalid := false
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		*a = Assignment{invalid: canonical}
		return nil
	}
	seen := map[string]bool{}
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return err
		}
		name := token.(string)
		if seen[name] {
			invalid = true
		}
		seen[name] = true
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return err
		}
		var target any
		switch name {
		case "revision":
			target = &next.Revision
		case "desired":
			target = &next.Desired
		case "boxes":
			target = &next.Boxes
		case "retiring":
			target = &next.Retiring
		default:
			for _, known := range []string{"revision", "desired", "boxes", "retiring"} {
				if strings.EqualFold(name, known) {
					invalid = true
				}
			}
			if next.extra == nil {
				next.extra = map[string]json.RawMessage{}
			}
			next.extra[name], err = json.Marshal(value)
			if err != nil {
				return err
			}
			continue
		}
		if bytes.Equal(value, []byte("null")) || json.Unmarshal(value, target) != nil {
			invalid = true
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	if invalid {
		next.invalid = canonical
	}
	*a = next
	return nil
}

type Candidate struct {
	Label    string
	Load     int
	Eligible bool
}

func Place(current Assignment, candidates []Candidate) (Assignment, error) {
	if current.HasUnknownFields() {
		return Assignment{}, ErrInvalid
	}
	current.Boxes = slices.Clone(current.Boxes)
	current.Retiring = slices.Clone(current.Retiring)
	sort.Strings(current.Boxes)
	sort.Strings(current.Retiring)
	// Lowering Desired is how the caller asks for a scale-down. Validate the
	// old membership before selecting the deterministic surviving prefix.
	shape := current
	if shape.Desired > 0 && len(shape.Boxes) > shape.Desired {
		shape.Desired = len(shape.Boxes)
	}
	if err := ValidateAssignment(shape); err != nil {
		return Assignment{}, err
	}
	byLabel := make(map[string]Candidate, len(candidates))
	for _, c := range candidates {
		if !controlname.ValidLabel(c.Label) || c.Load < 0 {
			return Assignment{}, ErrInvalid
		}
		if old, ok := byLabel[c.Label]; ok && old != c {
			return Assignment{}, ErrInvalid
		}
		byLabel[c.Label] = c
	}
	next := Assignment{Revision: current.Revision, Desired: current.Desired, Retiring: current.Retiring}
	for _, box := range current.Boxes {
		if byLabel[box].Eligible && len(next.Boxes) < next.Desired {
			next.Boxes = append(next.Boxes, box)
		} else {
			next.Retiring = append(next.Retiring, box)
		}
	}
	available := make([]Candidate, 0, len(byLabel))
	for _, c := range byLabel {
		if c.Eligible && !next.Contains(c.Label) && !slices.Contains(next.Retiring, c.Label) {
			available = append(available, c)
		}
	}
	sort.Slice(available, func(i, j int) bool {
		if available[i].Load != available[j].Load {
			return available[i].Load < available[j].Load
		}
		return available[i].Label < available[j].Label
	})
	for _, c := range available {
		if len(next.Boxes) == next.Desired {
			break
		}
		next.Boxes = append(next.Boxes, c.Label)
	}
	sort.Strings(next.Boxes)
	sort.Strings(next.Retiring)
	return next, ValidateAssignment(next)
}
