package hostbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/rootstate"
)

var (
	ErrTypedInventory = errors.New("hostbox: invalid typed retirement inventory")
	ErrTypedJournal   = errors.New("hostbox: invalid typed retirement journal")
)

type ArtifactKind string

const (
	ArtifactPath      ArtifactKind = "path"
	ArtifactLiveLink  ArtifactKind = "live-link"
	ArtifactUnitState ArtifactKind = "unit-state"
	ArtifactRoute     ArtifactKind = "route"
	ArtifactTimer     ArtifactKind = "timer"
)

// Artifact binds a managed name to the installation identity which created it.
// Root is a configured root identifier, never an arbitrary absolute pathname.
type Artifact struct {
	Identity    rootstate.FileIdentity `json:",omitempty"`
	AllowAbsent bool                   `json:"allow_absent,omitempty"`
	Kind        ArtifactKind           `json:"kind"`
	Root        string                 `json:"root"`
	Name        string                 `json:"name"`
	Owner       string                 `json:"owner"`
	RowID       string                 `json:"row_id,omitempty"`
	Dev         uint64                 `json:"dev,omitempty"`
	Ino         uint64                 `json:"ino,omitempty"`
	Type        uint32                 `json:"type,omitempty"`
}

type RetirementInventory struct {
	Host      string             `json:"host"`
	Captured  hostguard.Captured `json:"captured"`
	Ownership string             `json:"ownership"`
	Artifacts []Artifact         `json:"artifacts"`
}

type RetirementStep struct {
	Artifact Artifact `json:"artifact"`
	Done     bool     `json:"done"`
}
type RetirementJournal struct {
	Target      *hostguard.FenceTarget `json:"target,omitempty"`
	StopReceipt []byte                 `json:"stop_receipt,omitempty"`
	Archives    json.RawMessage        `json:"archives,omitempty"`
	V           int                    `json:"v"`
	ID          string                 `json:"id"`
	Inventory   RetirementInventory    `json:"inventory"`
	Steps       []RetirementStep       `json:"steps"`
	Complete    bool                   `json:"complete"`
}

type FilesystemParker interface {
	Park(context.Context, string, Artifact) error
}
type ConditionalRows interface {
	RetireRows(context.Context, string, []Artifact) error
}
type RetirementAuthority interface {
	WithCleanup(context.Context, hostguard.FenceTarget, func() error) error
}

type TypedRetirement struct {
	JournalDir string
	Authority  RetirementAuthority
	Filesystem FilesystemParker
	Rows       ConditionalRows
	Ack        func(context.Context, RetirementJournal) error
}

func component(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}
func managedName(s string) bool {
	if s == "" || filepath.IsAbs(s) || filepath.Clean(s) != s || strings.ContainsAny(s, "\\\x00") {
		return false
	}
	for _, p := range strings.Split(s, "/") {
		if !component(p) {
			return false
		}
	}
	return true
}

func validateInventory(in RetirementInventory) error {
	if !component(in.Host) || in.Captured.Incarnation == "" || in.Captured.Stamp == 0 || !component(in.Ownership) || len(in.Artifacts) == 0 {
		return ErrTypedInventory
	}
	seen := map[string]bool{}
	for _, a := range in.Artifacts {
		if !component(a.Root) || !managedName(a.Name) || a.Owner != in.Ownership {
			return ErrTypedInventory
		}
		switch a.Kind {
		case ArtifactPath, ArtifactLiveLink, ArtifactUnitState:
			if a.RowID != "" || a.Dev == 0 || a.Ino == 0 || a.Type == 0 {
				return ErrTypedInventory
			}
		case ArtifactRoute, ArtifactTimer:
			if !component(a.RowID) || a.Dev != 0 || a.Ino != 0 || a.Type != 0 {
				return ErrTypedInventory
			}
		default:
			return ErrTypedInventory
		}
		if a.AllowAbsent && a.Kind != ArtifactTimer {
			return ErrTypedInventory
		}
		key := string(a.Kind) + "\x00" + a.Root + "\x00" + a.Name + "\x00" + a.RowID
		if seen[key] {
			return ErrTypedInventory
		}
		seen[key] = true
	}
	return nil
}

func NewRetirementJournal(id string, in RetirementInventory) (RetirementJournal, error) {
	if !component(id) || validateInventory(in) != nil {
		return RetirementJournal{}, ErrTypedInventory
	}
	a := append([]Artifact(nil), in.Artifacts...)
	sort.Slice(a, func(i, j int) bool { return fmt.Sprint(a[i]) < fmt.Sprint(a[j]) })
	in.Artifacts = a
	j := RetirementJournal{V: 1, ID: id, Inventory: in, Steps: make([]RetirementStep, len(a))}
	for i := range a {
		j.Steps[i].Artifact = a[i]
	}
	return j, nil
}

func (r TypedRetirement) Run(ctx context.Context, target hostguard.FenceTarget, intent RetirementJournal) error {
	if ctx == nil || r.JournalDir == "" || r.Authority == nil || r.Filesystem == nil || r.Rows == nil || r.Ack == nil || intent.V != 1 || !component(intent.ID) || validateInventory(intent.Inventory) != nil || target.Host != intent.Inventory.Host || target.Incarnation != intent.Inventory.Captured.Incarnation || target.Stamp != intent.Inventory.Captured.Stamp {
		return ErrTypedInventory
	}
	canonical, err := NewRetirementJournal(intent.ID, intent.Inventory)
	if err != nil {
		return err
	}
	// Callers provide immutable intent only. Progress is trusted exclusively
	// from the durable journal this controller wrote itself.
	if intent.Complete || len(intent.Steps) != len(canonical.Steps) {
		return ErrTypedJournal
	}
	for i := range intent.Steps {
		if intent.Steps[i].Done || intent.Steps[i].Artifact != canonical.Steps[i].Artifact {
			return ErrTypedJournal
		}
	}

	if intent.Target != nil {
		if *intent.Target != target || len(intent.StopReceipt) == 0 {
			return ErrTypedJournal
		}
		copied := *intent.Target
		canonical.Target = &copied
		canonical.StopReceipt = append([]byte(nil), intent.StopReceipt...)
	}
	intent = canonical
	// Root's journal namespace is its own: no symlinked component, and no
	// directory another principal can write.
	if err := checkTrustedJournalDir(r.JournalDir, true); err != nil {
		return err
	}
	path := filepath.Join(r.JournalDir, intent.ID+".json")
	j, err := r.loadOrCreate(path, intent)
	if err != nil {
		return err
	}
	if !j.Complete {
		err = r.Authority.WithCleanup(ctx, target, func() error {
			var rows []Artifact
			for i := range j.Steps {
				if j.Steps[i].Done {
					continue
				}
				a := j.Steps[i].Artifact
				switch a.Kind {
				case ArtifactRoute, ArtifactTimer:
					rows = append(rows, a)
				default:
					if err := r.Filesystem.Park(ctx, j.ID, a); err != nil {
						return err
					}
					j.Steps[i].Done = true
					if err := writeJournal(path, j); err != nil {
						return err
					}
				}
			}
			if len(rows) > 0 {
				var rowErr error
				if durable, ok := r.Rows.(interface {
					RetireRowsJournal(context.Context, string, string, []Artifact, func(json.RawMessage) error) error
				}); ok {
					rowErr = durable.RetireRowsJournal(ctx, j.ID, j.Inventory.Ownership, rows, func(b json.RawMessage) error {
						if len(j.Archives) > 0 && !bytes.Equal(j.Archives, b) {
							return ErrTypedJournal
						}
						j.Archives = append(json.RawMessage(nil), b...)
						return writeJournal(path, j)
					})
				} else {
					rowErr = r.Rows.RetireRows(ctx, j.Inventory.Ownership, rows)
				}
				if err := rowErr; err != nil {
					return err
				}
				for i := range j.Steps {
					if j.Steps[i].Artifact.Kind == ArtifactRoute || j.Steps[i].Artifact.Kind == ArtifactTimer {
						j.Steps[i].Done = true
					}
				}
				if err := writeJournal(path, j); err != nil {
					return err
				}
			}
			for _, s := range j.Steps {
				if !s.Done {
					return ErrTypedJournal
				}
			}
			j.Complete = true
			return writeJournal(path, j)
		})
		if err != nil {
			return err
		}
	}
	// Acknowledgement is deliberately after the complete journal and outside
	// the cleanup guard. A crash here replays only this idempotent call.
	return r.Ack(ctx, j)
}

// SavedRetirementJournals lists root's resumable retirement journals. They are
// read only from a trusted directory and decode strictly; a malformed entry
// refuses the whole listing.
func SavedRetirementJournals(dir string) ([]RetirementJournal, error) {
	entries, err := readTrustedJournalDir(dir)
	if err != nil {
		return nil, err
	}
	var out []RetirementJournal
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		body, err := readTrustedJournal(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		var j RetirementJournal
		if decodeStrict(body, &j) != nil || j.Target == nil || j.ID+".json" != entry.Name() {
			return nil, ErrTypedJournal
		}
		out = append(out, j)
	}
	return out, nil
}

func (r TypedRetirement) loadOrCreate(path string, want RetirementJournal) (RetirementJournal, error) {
	b, err := readTrustedJournal(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := writeJournal(path, want); err != nil {
			return RetirementJournal{}, err
		}
		return want, nil
	}
	if err != nil {
		return RetirementJournal{}, err
	}
	var got RetirementJournal
	if err := decodeStrict(b, &got); err != nil {
		return RetirementJournal{}, ErrTypedJournal
	}

	if (want.Target == nil) != (got.Target == nil) || (want.Target != nil && *want.Target != *got.Target) || !bytes.Equal(want.StopReceipt, got.StopReceipt) {
		return RetirementJournal{}, ErrTypedJournal
	}
	a, _ := json.Marshal(want.Inventory)
	c, _ := json.Marshal(got.Inventory)
	if got.V != 1 || got.ID != want.ID || !bytes.Equal(a, c) || len(got.Steps) != len(want.Steps) {
		return RetirementJournal{}, ErrTypedJournal
	}
	allDone := true
	for i := range got.Steps {
		if got.Steps[i].Artifact != want.Steps[i].Artifact {
			return RetirementJournal{}, ErrTypedJournal
		}
		allDone = allDone && got.Steps[i].Done
	}
	if got.Complete && !allDone {
		return RetirementJournal{}, ErrTypedJournal
	}
	return got, nil
}

func decodeStrict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return ErrTypedJournal
	}
	return nil
}
func writeJournal(path string, j RetirementJournal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	if err := checkTrustedJournalDir(filepath.Dir(path), false); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".retire-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	if ce := tmp.Close(); err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
