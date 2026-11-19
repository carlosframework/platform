// Package clireg is the carlos CLI's command registry: a tree of nodes,
// one per word the binary dispatches on, the walk that runs it
// (Dispatch) and the checks that keep it well formed (Validate).
//
// Spec: docs/superpowers/specs/2026-11-09-cli-registry-design.md,
// section A.
package clireg

import "strings"

// On is a set of cases in which a branch's default runs.
type On uint8

const (
	// OnAbsent: no argument follows the branch's word.
	OnAbsent On = 1 << iota
	// OnFlag: the next argument starts with "-".
	OnFlag
	// OnWord: the next argument is any other word that matched no child.
	OnWord
)

// Audience says who a command is for.
type Audience string

// The audiences a node may declare.
const (
	Customer Audience = "customer"
	Operator Audience = "operator"
	BoxLocal Audience = "box-local"
	Internal Audience = "internal"
)

// Golden says how the compatibility corpus treats a node.
type Golden struct {
	Skip     string // non-empty: no corpus cases for this node; the reason
	SkipBare string // non-empty: no bare case (daemons, prompts); the reason
}

// Node is one word in the command tree: a branch (Children, plus a
// default or Fallback) or a leaf (Run), never both.
type Node struct {
	Name    string
	Aliases []string
	Summary string // one line

	Children []*Node
	// Default names the child to run when no child matches and
	// DefaultOn admits the case. "" when DefaultLeaf is set or there is
	// no default.
	Default string
	// DefaultLeaf is an unnamed default leaf, reachable only as the
	// default; its ID is the branch's ID.
	DefaultLeaf *Node
	// DefaultOn is the set of cases in which the default runs.
	DefaultOn On
	// Fallback runs when no child matches and no default applies. args
	// are the remaining arguments; consumed is every word the walk
	// dropped, transparent words included.
	Fallback func(args, consumed []string)
	// FallbackErr is Fallback for a branch whose fallback can fail: its
	// error goes where a leaf's would (OnError, else DispatchErr's
	// result). At most one of Fallback and FallbackErr is set.
	FallbackErr func(args, consumed []string) error
	// OnError handles a non-nil error from a leaf at or below this node.
	// The nearest one on the path is called, with the leaf's canonical
	// path.
	OnError func(path []string, err error)

	// Run is the leaf's handler.
	Run func(inv *Invocation) error

	// Transparent nodes are dropped once per branch level and matching
	// continues at the same branch's children. They have no ID.
	Transparent bool
	// When, if set, must return true for the node's word to match.
	When func() bool
	// NoUpdateHint suppresses the update hint for any path through this
	// node.
	NoUpdateHint bool
	Audience     Audience
	Golden       Golden
}

// Invocation is what a leaf's Run receives.
type Invocation struct {
	Path []string // IDs' words as typed in canonical form (aliases resolved)
	Raw  []string // every argument after the last consumed word, unchanged
}

// RawArgs adapts a handler that takes its arguments unparsed. The
// returned Run calls f(inv.Raw) and returns nil.
func RawArgs(f func(args []string)) func(*Invocation) error {
	return func(inv *Invocation) error {
		f(inv.Raw)
		return nil
	}
}

// RawArgsErr is RawArgs for a handler that returns an error.
func RawArgsErr(f func(args []string) error) func(*Invocation) error {
	return func(inv *Invocation) error {
		return f(inv.Raw)
	}
}

// Entry is one runnable command: a leaf, or a branch's unnamed default.
type Entry struct {
	ID      string
	Node    *Node
	Default bool // Node is the branch's DefaultLeaf; ID is the branch's
}

// Runnable lists every leaf and every unnamed default under root, depth
// first in declaration order. Transparent nodes and the root itself
// produce no entry.
func Runnable(root *Node) []Entry {
	var out []Entry
	var walk func(n *Node, words []string)
	walk = func(n *Node, words []string) {
		id := strings.Join(words, " ")
		if n.DefaultLeaf != nil && len(words) > 0 {
			out = append(out, Entry{ID: id, Node: n.DefaultLeaf, Default: true})
		}
		for _, c := range n.Children {
			if c == nil || c.Transparent {
				continue
			}
			w := append(append([]string(nil), words...), c.Name)
			if c.isLeaf() && !c.isBranch() {
				out = append(out, Entry{ID: strings.Join(w, " "), Node: c})
				continue
			}
			walk(c, w)
		}
	}
	walk(root, nil)
	return out
}

// ID joins a path's words with single spaces. The root (path[0]),
// transparent nodes and a branch's unnamed default leaf add no word.
func ID(path []*Node) string {
	var words []string
	for i, n := range path {
		if i == 0 || n.Transparent || path[i-1].DefaultLeaf == n {
			continue
		}
		words = append(words, n.Name)
	}
	return strings.Join(words, " ")
}

func (n *Node) isLeaf() bool { return n.Run != nil }

func (n *Node) isBranch() bool {
	return len(n.Children) > 0 || n.DefaultLeaf != nil || n.Default != ""
}

// matches reports whether word selects n: its name or an alias, with
// When nil or true.
func (n *Node) matches(word string) bool {
	if n.When != nil && !n.When() {
		return false
	}
	if n.Name == word {
		return true
	}
	for _, a := range n.Aliases {
		if a == word {
			return true
		}
	}
	return false
}

// admits reports whether DefaultOn covers the case args present.
func (n *Node) admits(args []string) bool {
	switch {
	case len(args) == 0:
		return n.DefaultOn&OnAbsent != 0
	case strings.HasPrefix(args[0], "-"):
		return n.DefaultOn&OnFlag != 0
	default:
		return n.DefaultOn&OnWord != 0
	}
}

func (n *Node) child(name string) *Node {
	for _, c := range n.Children {
		if c != nil && !c.Transparent && c.Name == name {
			return c
		}
	}
	return nil
}
