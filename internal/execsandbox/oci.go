package execsandbox

import (
	"bytes"
	"errors"
	"path"
	"sort"
	"strings"
)

const BundleLimit = 64 << 10

// These types contain only the OCI 1.0.2 fields used by the sandbox.
type Spec struct {
	Version string  `json:"ociVersion"`
	Process Process `json:"process"`
	Root    Root    `json:"root"`
	Mounts  []Mount `json:"mounts"`
	Linux   Linux   `json:"linux"`
}
type Process struct {
	Terminal        bool         `json:"terminal"`
	User            User         `json:"user"`
	Args            []string     `json:"args"`
	Env             []string     `json:"env"`
	Cwd             string       `json:"cwd"`
	Capabilities    Capabilities `json:"capabilities"`
	NoNewPrivileges bool         `json:"noNewPrivileges"`
	Rlimits         []Rlimit     `json:"rlimits"`
}
type User struct {
	UID            uint32   `json:"uid"`
	GID            uint32   `json:"gid"`
	AdditionalGids []uint32 `json:"additionalGids"`
	Umask          *uint32  `json:"umask,omitempty"`
}
type Root struct {
	Path     string `json:"path"`
	Readonly bool   `json:"readonly"`
}
type Mount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type"`
	Source      string   `json:"source"`
	Options     []string `json:"options"`
}
type Linux struct {
	Namespaces []Namespace `json:"namespaces"`
}
type Namespace struct {
	Type string `json:"type"`
}
type Capabilities struct {
	Bounding    []string `json:"bounding"`
	Effective   []string `json:"effective"`
	Inheritable []string `json:"inheritable"`
	Permitted   []string `json:"permitted"`
	Ambient     []string `json:"ambient"`
}
type Rlimit struct {
	Type string `json:"type"`
	Soft uint64 `json:"soft"`
	Hard uint64 `json:"hard"`
}

func EmptyCapabilities() Capabilities {
	return Capabilities{[]string{}, []string{}, []string{}, []string{}, []string{}}
}
func PrivateNamespaces() []Namespace {
	return []Namespace{{"pid"}, {"ipc"}, {"uts"}, {"mount"}, {"network"}}
}

// BindMount is root-selected input, never decoded from a tenant's bundle.
type BindMount struct {
	Destination, Source string
	File, ReadOnly      bool
}
type SkeletonEntry struct {
	Path string
	File bool
}
type MountLayout struct {
	Mounts   []Mount
	Skeleton []SkeletonEntry
}

// NewMountLayout derives the mount list and every skeleton entry together.
// File targets are explicit; constructing a bundle never stats tenant data.
func NewMountLayout(binds []BindMount) (MountLayout, error) {
	p := MountLayout{Mounts: []Mount{
		{"/proc", "proc", "proc", []string{"nosuid", "noexec", "nodev"}},
		{"/dev", "tmpfs", "tmpfs", []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
		{"/dev/pts", "devpts", "devpts", []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
		{"/dev/shm", "tmpfs", "shm", []string{"nosuid", "noexec", "nodev", "mode=1777", "size=65536k"}},
		{"/tmp", "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=1777"}},
	}}
	files := map[string]bool{}
	targets := map[string]bool{}
	for _, m := range p.Mounts {
		targets[m.Destination] = true
	}
	for _, b := range binds {
		if !cleanMountPath(b.Destination) || !cleanMountPath(b.Source) || targets[b.Destination] {
			return MountLayout{}, errors.New("invalid sandbox mount")
		}
		targets[b.Destination] = true
		files[strings.TrimPrefix(b.Destination, "/")] = b.File
		opts := []string{"bind", "ro"}
		if !b.ReadOnly {
			opts = []string{"bind", "rw", "nosuid", "nodev"}
		}
		p.Mounts = append(p.Mounts, Mount{b.Destination, "bind", b.Source, opts})
	}
	entries := map[string]bool{".": false}
	for _, m := range p.Mounts {
		rel := strings.TrimPrefix(m.Destination, "/")
		entries[rel] = files[rel]
		for parent := path.Dir(rel); parent != "."; parent = path.Dir(parent) {
			if files[parent] {
				return MountLayout{}, errors.New("sandbox file target has children")
			}
			entries[parent] = false
		}
	}
	for name, file := range entries {
		p.Skeleton = append(p.Skeleton, SkeletonEntry{name, file})
	}
	sort.Slice(p.Skeleton, func(i, j int) bool { return p.Skeleton[i].Path < p.Skeleton[j].Path })
	return p, nil
}
func cleanMountPath(p string) bool {
	return path.IsAbs(p) && p != "/" && path.Clean(p) == p && !strings.ContainsRune(p, 0)
}

func CompareBundle(raw, want []byte) error {
	if len(raw) == 0 || len(raw) > BundleLimit || len(want) > BundleLimit || !bytes.Equal(raw, want) {
		return errors.New("sandbox bundle differs from root-derived configuration")
	}
	return nil
}

func WriteBundle(id string, raw []byte) error {
	if !ValidID(id) || len(raw) == 0 || len(raw) > BundleLimit {
		return errors.New("invalid sandbox bundle")
	}
	return writeBundleFile(BundleDir(id), raw)
}
func ReadBundle(id string) ([]byte, error) {
	if !ValidID(id) {
		return nil, errors.New("invalid sandbox bundle ID")
	}
	return readBundleFile(BundleDir(id))
}

// EnsureStateDir makes StateDir(id), root's private runsc state directory
// for one container, before the unit that binds it starts.
func EnsureStateDir(id string) error {
	if !ValidID(id) {
		return errors.New("invalid sandbox state ID")
	}
	return ensureStateDirectory(id)
}
func WriteRootfs(id string, p MountLayout) error {
	if !ValidID(id) {
		return errors.New("invalid sandbox rootfs ID")
	}
	return writeRootfsDirectory(RootfsDir(id), p)
}
func VerifyRootfs(id string, p MountLayout) error {
	if !ValidID(id) {
		return errors.New("invalid sandbox rootfs ID")
	}
	return verifyRootfsDirectory(RootfsDir(id), p)
}
