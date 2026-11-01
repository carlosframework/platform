// Package pubclass is the one classification of what a files publication
// may carry (durability spec §5.3, §3.1 item 16). Every publication's walk
// asks Of for every path before staging it: only App is published as bytes;
// the sealed trio goes only as sealed platform items (§5.4); the rendered
// env files are never published; the databases are Litestream's; and
// everything else the platform names is never published.
//
// It is a leaf: it imports only name helpers, so hostfiles and the
// activator can call it, and internal/layout builds its plans from the
// names it holds (names.go).
package pubclass

import (
	"errors"
	"path"
	"strconv"
	"strings"
)

// Class is what a publication may do with a path.
type Class uint8

const (
	// App is published as bytes: an entry the app made.
	App Class = iota + 1
	// Sealed is <host>.env, instance.key or report.token: never published
	// raw, only as a sealed platform item.
	Sealed
	// Regenerated is <host>.config.env or <host>-sidecar.env: never
	// published; every box renders them from sealed configuration.
	Regenerated
	// Replicated is a database with its WAL, SHM, quarantine and
	// Litestream directories: Litestream's, never files'.
	Replicated
	// Never is everything else the platform names, and anything the
	// inventory does not give the host.
	Never
)

func (c Class) String() string {
	switch c {
	case App:
		return "app"
	case Sealed:
		return "sealed"
	case Regenerated:
		return "regenerated"
	case Replicated:
		return "replicated"
	case Never:
		return "never"
	}
	return "class(" + strconv.Itoa(int(c)) + ")"
}

// Layout is where the host's inventory root is.
type Layout uint8

const (
	// Flat: the inventory root is the data directory.
	Flat Layout = iota + 1
	// Nested: the inventory root is the host's instance directory.
	Nested
)

func (l Layout) String() string {
	switch l {
	case Flat:
		return "flat"
	case Nested:
		return "nested"
	}
	return "layout(" + strconv.Itoa(int(l)) + ")"
}

// ErrSecretPath is a refusal to publish a path whose class is Sealed,
// Regenerated or Never.
var ErrSecretPath = errors.New("pubclass: a secret or platform path would be published")

// The trio's names inside the files directory, and the raw platform item
// an older publisher wrote the env under (hostfiles.EnvItem; a hostfiles
// test pins the two equal).
const (
	instanceKeyName = "instance.key"
	reportTokenName = "report.token"
	rawEnvItem      = "host.env"
)

// clean reports whether rel is a clean, relative slash path naming
// something below the root: not empty, not ".", not absolute, no "..",
// no empty or "." element.
func clean(rel string) bool {
	return rel != "" && rel != "." && path.Clean(rel) == rel && !path.IsAbs(rel) &&
		rel != ".." && !strings.HasPrefix(rel, "../")
}

// Of classifies rel, a clean slash path relative to the host's inventory
// root: the instance directory (Nested) or the data directory (Flat). The
// first rule that matches decides (spec §5.3), and every platform-name rule
// comes before the nested App fallback:
//
//  1. a first element with a platform fixed per-host shape of another host
//     (FixedShapeHost): Never;
//  2. <host>.env, <host>/instance.key, <host>/report.token (the trio only at
//     the files directory's root): Sealed;
//  3. <host>.config.env, <host>-sidecar.env: Regenerated;
//  4. <host>.db, <host>.db-wal, <host>.db-shm, <host>.db.corrupt,
//     ShadowName(host) and <host>.db-litestream, with everything beneath:
//     Replicated;
//  5. nested only: a first element IsNestedPlatformName names (the launch
//     descriptors carry Env): Never;
//  6. any other first element beginning <host>. or .activator-<host>, and
//     any other dot name at the root: Never;
//  7. <host> and everything beneath it, and <host>-<x> with x not
//     sidecar.env: App;
//  8. anything else: Never in Flat (the inventory never gives it to this
//     host); App in Nested (the app's own entry in its instance directory).
//
// Names are classified by where they sit, never by extension: an app's
// Gemfile.lock or config/production.env under <host>/ is App. Every rule
// is by name, so isDir changes no class: a directory at a reserved name is
// refused exactly as a file there would be. Sockets and other non-regular
// files are the walker's to skip. A rel that is not clean, and a layout
// that is neither Flat nor Nested, is Never: a path is only trusted to be
// what its first element says when it cannot climb out of it.
func Of(l Layout, host, rel string, isDir bool) Class {
	if (l != Flat && l != Nested) || !clean(rel) {
		return Never
	}
	first, _, _ := strings.Cut(rel, "/")
	db := host + ".db"

	// 1. Another host's fixed platform shape.
	if x, ok := FixedShapeHost(first); ok && x != host {
		return Never
	}
	// 2. The sealed trio.
	switch rel {
	case host + ".env", host + "/" + instanceKeyName, host + "/" + reportTokenName:
		return Sealed
	}
	// 3. The rendered env files.
	switch rel {
	case host + ".config.env", host + "-sidecar.env":
		return Regenerated
	}
	// 4. The databases and Litestream's directories, with everything beneath.
	switch first {
	case db, db + "-wal", db + "-shm", db + ".corrupt", ShadowName(host), db + "-litestream":
		return Replicated
	}
	// 5. The nested platform names.
	if l == Nested && IsNestedPlatformName(host, first) {
		return Never
	}
	// 6. Every other platform-shaped or dot name at the root (the
	// .activator-<host> forms are dot names).
	if strings.HasPrefix(first, host+".") || strings.HasPrefix(first, ".") {
		return Never
	}
	// 7. The files directory and the app's sibling trees.
	if first == host {
		return App
	}
	if x, ok := strings.CutPrefix(first, host+"-"); ok && x != "" && x != "sidecar.env" {
		return App
	}
	// 8. The fallback.
	if l == Nested {
		return App
	}
	return Never
}

// FilesDirSkip is a hostfiles skip for a sync rooted at <root>/<host>:
// true for every path whose class as host+"/"+rel is not App.
func FilesDirSkip(l Layout, host string, extra ...func(string, bool) bool) func(rel string, isDir bool) bool {
	return func(rel string, isDir bool) bool {
		if Of(l, host, host+"/"+rel, isDir) != App {
			return true
		}
		for _, skip := range extra {
			if skip != nil && skip(rel, isDir) {
				return true
			}
		}
		return false
	}
}

// SealedRel is a path Of classified Sealed, with its hostfiles item name.
// Its fields are unexported: SealedPath is the only way to make one, so
// hostfiles.StageSealed can only be handed a classifier verdict.
type SealedRel struct{ rel, item string }

// Rel is the path relative to the inventory root.
func (r SealedRel) Rel() string { return r.rel }

// Item is the sealed platform item's name: "env.sealed",
// "instance.key.sealed" or "report.token.sealed".
func (r SealedRel) Item() string { return r.item }

// SealedPath is rel as a SealedRel, ok only when Of classifies it Sealed.
func SealedPath(l Layout, host, rel string) (SealedRel, bool) {
	if Of(l, host, rel, false) != Sealed {
		return SealedRel{}, false
	}
	switch rel {
	case host + ".env":
		return SealedRel{rel: rel, item: "env.sealed"}, true
	case host + "/" + instanceKeyName:
		return SealedRel{rel: rel, item: instanceKeyName + ".sealed"}, true
	case host + "/" + reportTokenName:
		return SealedRel{rel: rel, item: reportTokenName + ".sealed"}, true
	}
	return SealedRel{}, false
}

// SealedRels is the three sealed paths: <host>.env, <host>/instance.key,
// <host>/report.token, relative to the inventory root (the same in both
// layouts), in that order. A layout Of does not know gives none.
func SealedRels(l Layout, host string) []SealedRel {
	var out []SealedRel
	for _, rel := range []string{host + ".env", host + "/" + instanceKeyName, host + "/" + reportTokenName} {
		if r, ok := SealedPath(l, host, rel); ok {
			out = append(out, r)
		}
	}
	return out
}

type itemKind uint8

const (
	platformItems itemKind = iota + 1
	filesDirEntries
	inventoryEntries
)

// ItemContext says where a name sits in a publication, so the predicate
// follows the classifier's reserved locations and never an app's filename.
// The zero ItemContext is no context: IsRawSecretItem refuses every name in
// it.
type ItemContext struct {
	kind   itemKind
	layout Layout
	host   string
}

// PlatformItems is a manifest's Platform map.
func PlatformItems() ItemContext { return ItemContext{kind: platformItems} }

// FilesDirEntries is the Entries of a publication rooted at <host>/.
func FilesDirEntries() ItemContext { return ItemContext{kind: filesDirEntries} }

// InventoryEntries is the Entries of a publication rooted at the inventory
// root (step 6's box-level sets).
func InventoryEntries(l Layout, host string) ItemContext {
	return ItemContext{kind: inventoryEntries, layout: l, host: host}
}

// IsRawSecretItem reports whether name, in context c, would carry a secret
// raw. Platform items: only "host.env" (hostfiles.EnvItem). Files-directory
// entries: only "instance.key" and "report.token" at the root (Of's rule
// 2). Inventory entries: a path Of classifies Sealed or Regenerated. Paul's
// ruling: the step 7 copier refuses every object such an item names.
//
// An entry name is read as path.Clean would restore it, so a name that
// climbs back onto a secret's place ("sub/../instance.key") is that
// secret. A context nobody made with one of the three constructors answers
// true: a caller that forgot to say where a name sits is refused.
func IsRawSecretItem(c ItemContext, name string) bool {
	switch c.kind {
	case platformItems:
		return name == rawEnvItem
	case filesDirEntries:
		switch strings.TrimPrefix(path.Clean("/"+name), "/") {
		case instanceKeyName, reportTokenName:
			return true
		}
		return false
	case inventoryEntries:
		switch Of(c.layout, c.host, strings.TrimPrefix(path.Clean("/"+name), "/"), false) {
		case Sealed, Regenerated:
			return true
		}
		return false
	}
	return true
}
