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
// A leaf's Run gets the remaining arguments unchanged. If it, or a
// branch's FallbackErr, returns an error, the nearest OnError on the path
// (leaf first) handles it; with none, Dispatch panics.
func Dispatch(root *Node, args []string) []*Node {
	path, err := DispatchErr(root, args)
	if err != nil {
		panic(fmt.Sprintf("clireg: %s returned an error and no OnError handles it: %v", idOrRoot(path), err))
	}
	return path
}

// DispatchErr is Dispatch for a caller that ends the process itself: an
// error from a leaf or a FallbackErr that no OnError on the path handles
// is returned with the path, rather than a panic. main maps it to an exit
// code, so a command returns its error instead of exiting.
func DispatchErr(root *Node, args []string) ([]*Node, error) {
	path := []*Node{root}
	var words, consumed []string
	n := root
	dropped := map[*Node]bool{} // transparent children dropped at n
	for {
		if n.isLeaf() && !n.isBranch() {
			return path, runLeaf(path, words, args)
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
				return path, runLeaf(path, words, args)
			}
			c := n.child(n.Default)
			if c == nil {
				panic(fmt.Sprintf("clireg: %s: Default %q names no child", idOrRoot(path), n.Default))
			}
			path = append(path, c)
			return path, runLeaf(path, append(words, c.Name), args)
		}
		if n.FallbackErr != nil {
			return path, handled(path, words, n.FallbackErr(args, append([]string{}, consumed...)))
		}
		if n.Fallback == nil {
			panic(fmt.Sprintf("clireg: %s: no child, default or Fallback for %q", idOrRoot(path), args))
		}
		n.Fallback(args, append([]string{}, consumed...))
		return path, nil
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
// nearest OnError; an error none handles is returned.
func runLeaf(path []*Node, words, args []string) error {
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
	return handled(path, words, leaf.Run(&Invocation{Path: words, Raw: args}))
}

// handled gives err to the nearest OnError on path (last node first) and
// returns nil, or returns err when no node on path has one.
func handled(path []*Node, words []string, err error) error {
	if err == nil {
		return nil
	}
	if words == nil {
		words = []string{}
	}
	for i := len(path) - 1; i >= 0; i-- {
		if h := path[i].OnError; h != nil {
			h(append([]string{}, words...), err)
			return nil
		}
	}
	return err
}

func idOrRoot(path []*Node) string {
	if id := ID(path); id != "" {
		return id
	}
	return "<root>"
}
