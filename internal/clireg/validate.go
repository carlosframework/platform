package clireg

import (
	"fmt"
	"strings"
)

// Validate checks the tree under root against the registry's rules
// (spec A8) and returns every violation. Each error starts with the
// node's ID, or "<root>" for the root. It runs in tests, never at
// dispatch.
func Validate(root *Node) []error {
	v := &validator{}
	v.node(root, "", true)
	return v.errs
}

type validator struct{ errs []error }

func (v *validator) fail(id, format string, a ...any) {
	if id == "" {
		id = "<root>"
	}
	v.errs = append(v.errs, fmt.Errorf("%s: %s", id, fmt.Sprintf(format, a...)))
}

func (v *validator) node(n *Node, id string, isRoot bool) {
	if !isRoot && n.Audience == Internal && !strings.HasPrefix(n.Name, "__") {
		v.fail(id, "audience %q on a word without the __ prefix", Internal)
	}
	if n.Transparent {
		if len(n.Children) > 0 || n.Run != nil || n.Default != "" || n.DefaultLeaf != nil {
			v.fail(id, "a transparent node has no children, Run or default")
		}
		return
	}
	switch {
	case n.isLeaf() && n.isBranch():
		v.fail(id, "both a branch and a leaf (Run set with children or a default)")
		return
	case !n.isLeaf() && !n.isBranch():
		v.fail(id, "neither a branch nor a leaf (no Run, no children)")
		return
	case n.isLeaf():
		if n.Audience == "" {
			v.fail(id, "a leaf with no Audience")
		}
		return
	}
	v.branch(n, id)
}

func (v *validator) branch(n *Node, id string) {
	hasDefault := n.Default != "" || n.DefaultLeaf != nil
	if n.Default != "" && n.DefaultLeaf != nil {
		v.fail(id, "Default %q and DefaultLeaf both set", n.Default)
	}
	if n.Default != "" {
		switch c := n.child(n.Default); {
		case c == nil:
			v.fail(id, "Default %q names no child", n.Default)
		case !c.isLeaf() || c.isBranch():
			v.fail(id, "Default %q names a child that is not a leaf", n.Default)
		}
	}
	if hasDefault && n.DefaultOn == 0 {
		v.fail(id, "a default with an empty DefaultOn")
	}
	if n.Fallback != nil && n.FallbackErr != nil {
		v.fail(id, "Fallback and FallbackErr both set")
	}
	if n.Fallback == nil && n.FallbackErr == nil {
		all := OnAbsent | OnFlag | OnWord
		switch {
		case !hasDefault:
			v.fail(id, "a branch with neither a default nor a Fallback")
		case n.DefaultOn&all != all:
			v.fail(id, "no Fallback for the cases DefaultOn does not admit")
		}
	}
	if d := n.DefaultLeaf; d != nil {
		switch {
		case d.Transparent || d.Run == nil || d.isBranch():
			v.fail(id, "DefaultLeaf is not a leaf")
		case d.Audience == "":
			v.fail(id, "a default leaf with no Audience")
		}
		if d.Audience == Internal && !strings.HasPrefix(n.Name, "__") {
			v.fail(id, "audience %q on a word without the __ prefix", Internal)
		}
	}

	seen := map[string]string{} // word -> sibling name that claimed it
	for i, c := range n.Children {
		if c == nil {
			v.fail(id, "child %d is nil", i)
			continue
		}
		cid := strings.TrimSpace(id + " " + c.Name)
		if c.Name == "" {
			v.fail(cid, "a child with no Name")
		}
		for _, w := range append([]string{c.Name}, c.Aliases...) {
			if strings.ContainsAny(w, " \t\n") {
				v.fail(cid, "word %q contains whitespace; a command word is one argument", w)
			}
		}
		for _, a := range c.Aliases {
			if a == "" {
				v.fail(cid, "an empty alias")
			}
		}
		own := map[string]bool{}
		for _, w := range append([]string{c.Name}, c.Aliases...) {
			if w == "" || own[w] {
				continue
			}
			own[w] = true
			if prev, ok := seen[w]; ok {
				v.fail(cid, "word %q already used by sibling %q", w, prev)
				continue
			}
			seen[w] = c.Name
		}
		v.node(c, cid, false)
	}
}
