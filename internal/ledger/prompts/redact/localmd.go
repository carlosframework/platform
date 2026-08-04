package redact

import "strings"

// §6.2 #1 — claude-local-md. HAND-WRITTEN, because Eleven's rule is a lazy
// body terminated by a lookahead alternation and RE2 has neither. Written out
// as a scanner it is plainer than the regexp was: find the line that
// introduces the local runbook, then consume forward to the next section
// header or end of text.
//
// It runs FIRST of the mechanical rules so ONE marker replaces the whole
// runbook. Run it last and a gitignored ops file would publish as prose with
// its credentials shredded out of it — which is exactly the material §6.3
// says credential redaction is not enough for.
type localMD struct{}

// blockOpen is the harness's own wording. The check is case-insensitive and
// asks only that the line INTRODUCES a file whose name contains
// CLAUDE.local.md, so a path prefix, a parenthetical suffix or a different
// case all still open a block.
const (
	blockOpen = "contents of "
	localName = "claude.local.md"
)

// blockClose are the section headers the harness writes after an injected
// file. A block ends at the next one, or at end of text — never earlier, so a
// missed terminator over-redacts rather than under-redacts.
var blockClose = []string{"# useremail", "# currentdate"}

func (localMD) Find(s string) []Span {
	starts := lineStarts(s)
	var out []Span
	for i := 0; i < len(starts); {
		if !opensBlock(lineAt(s, starts, i)) {
			i++
			continue
		}
		begin := starts[i]
		j := i + 1
		for ; j < len(starts); j++ {
			if closesBlock(lineAt(s, starts, j)) {
				break
			}
		}
		end := len(s)
		if j < len(starts) {
			end = starts[j]
		}
		// Give the terminator its newline back, so the marker does not weld
		// itself to the section header that follows it.
		for end > begin && (s[end-1] == '\n' || s[end-1] == '\r') {
			end--
		}
		if end > begin {
			out = append(out, Span{Start: begin, End: end})
		}
		i = j
	}
	return out
}

func opensBlock(line string) bool {
	low := strings.ToLower(strings.TrimLeft(line, " \t"))
	return strings.HasPrefix(low, blockOpen) && strings.Contains(low, localName)
}

func closesBlock(line string) bool {
	low := strings.ToLower(strings.TrimLeft(line, " \t"))
	if strings.HasPrefix(low, blockOpen) {
		return true
	}
	for _, c := range blockClose {
		if strings.HasPrefix(low, c) {
			return true
		}
	}
	return false
}

// lineStarts is the byte offset of every line in s, including an empty final
// line only when s does not end in a newline.
func lineStarts(s string) []int {
	if s == "" {
		return nil
	}
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' && i+1 < len(s) {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// lineAt returns line i without its trailing newline.
func lineAt(s string, starts []int, i int) string {
	end := len(s)
	if i+1 < len(starts) {
		end = starts[i+1]
	}
	return strings.TrimRight(s[starts[i]:end], "\r\n")
}
