package clireg

import "fmt"

// Dispatch walks root by args and runs what it reaches: a leaf, a
// branch's default, or a branch's Fallback. It returns the path it ran,
// root first; transparent nodes are not on it, and an unnamed default
// leaf is (ID skips it).
//
// At a branch, args[0] is matched against non-transparent children (name,
// then aliases, When nil or true), then against transparent children not
// yet dropped at this level. A transparent word is dropped and matching
// continues at the same branch. With no match, the default runs if
// DefaultOn admits the case, with every remaining argument unchanged;
// otherwise Fallback(args, consumed) runs.
//
// A leaf's Run gets the remaining arguments unchanged. If it returns an
// error, the nearest OnError on the path (leaf first) handles it; with
// none, Dispatch panics.
func Dispatch(root *Node, args []string) []*Node {
	path := []*Node{root}
	var words, consumed []string
	n := root
	dropped := map[*Node]bool{} // transparent children dropped at n
	for {
		if n.isLeaf() && !n.isBranch() {
			runLeaf(path, words, args)
			return path
		}
		if len(args) > 0 {
			if c := matchChild(n, args[0], false, nil); c != nil {
				path = append(path, c)
				words = append(words, c.Name)
				consumed = append(consumed, args[0])
				args = args[1:]
				n = c
				dropped = map[*Node]bool{}
				continue
			}
			if c := matchChild(n, args[0], true, dropped); c != nil {
				dropped[c] = true
				consumed = append(consumed, args[0])
				args = args[1:]
				continue
			}
		}
		if (n.DefaultLeaf != nil || n.Default != "") && n.admits(args) {
			if n.DefaultLeaf != nil {
				path = append(path, n.DefaultLeaf)
				runLeaf(path, words, args)
				return path
			}
			c := n.child(n.Default)
			if c == nil {
				panic(fmt.Sprintf("clireg: %s: Default %q names no child", idOrRoot(path), n.Default))
			}
			path = append(path, c)
			runLeaf(path, append(words, c.Name), args)
			return path
		}
		if n.Fallback == nil {
			panic(fmt.Sprintf("clireg: %s: no child, default or Fallback for %q", idOrRoot(path), args))
		}
		n.Fallback(args, append([]string{}, consumed...))
		return path
	}
}

// matchChild finds n's child selected by word among transparent or
// non-transparent children, skipping those in skip.
func matchChild(n *Node, word string, transparent bool, skip map[*Node]bool) *Node {
	for _, c := range n.Children {
		if c == nil || c.Transparent != transparent || skip[c] {
			continue
		}
		if c.matches(word) {
			return c
		}
	}
	return nil
}

// runLeaf runs the last node on path with args, routing an error to the
// nearest OnError.
func runLeaf(path []*Node, words, args []string) {
	leaf := path[len(path)-1]
	if leaf.Run == nil || leaf.isBranch() {
		panic(fmt.Sprintf("clireg: %s: not a leaf", idOrRoot(path)))
	}
	if words == nil {
		words = []string{}
	}
	if args == nil {
		args = []string{}
	}
	err := leaf.Run(&Invocation{Path: words, Raw: args})
	if err == nil {
		return
	}
	for i := len(path) - 1; i >= 0; i-- {
		if h := path[i].OnError; h != nil {
			h(append([]string{}, words...), err)
			return
		}
	}
	panic(fmt.Sprintf("clireg: %s returned an error and no OnError handles it: %v", idOrRoot(path), err))
}

func idOrRoot(path []*Node) string {
	if id := ID(path); id != "" {
		return id
	}
	return "<root>"
}
