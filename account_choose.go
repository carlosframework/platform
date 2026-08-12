// The interactive account chooser: what an omitted -account means when the
// caller belongs to several accounts and a human is at the terminal. The
// non-interactive shape of the same question is severalAccountsErr — a
// script cannot answer a prompt, and refusing loudly beats hanging; the
// refusal doubles as membership discovery, since it names every account.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// apiAccountEntry is one row of GET /api/cli/apps's "accounts" list
// (internal/console handleAPIApps) — only the fields this client reads.
// The endpoint's order is the store's creation order, so entry 1 is the
// personal account minted at sign-up.
type apiAccountEntry struct {
	Name string `json:"name"`
	Sqid string `json:"sqid"`
	Role string `json:"role"`
}

// severalAccountsErr refuses an ambiguous omitted -account, naming every
// membership so the refusal itself answers "what could I have said".
func severalAccountsErr(accts []apiAccountEntry) error {
	names := make([]string, 0, len(accts))
	for _, a := range accts {
		names = append(names, fmt.Sprintf("%s (%s)", a.Name, a.Sqid))
	}
	return fmt.Errorf("you belong to several accounts — say which with -account: %s",
		strings.Join(names, ", "))
}

// interactiveTerminal reports whether a prompt has a human on both ends.
// Stdin AND stdout must be terminals: a redirected stdout means the output
// is for a parser, and a redirected stdin has no one to answer.
func interactiveTerminal() bool {
	return charDevice(os.Stdin) && charDevice(os.Stdout)
}

// chooseAccount asks which account an omitted -account means, then whether
// to remember the answer as the project's default (the caller writes the
// config; this function only asks). A junk answer re-prompts once; two
// misses, or EOF at the pick, fall back to the non-interactive refusal so
// the caller's error path is identical either way. EOF or anything but
// y/Y at the save prompt means no — the pick itself stands.
func chooseAccount(in io.Reader, out io.Writer, console string, accts []apiAccountEntry) (apiAccountEntry, bool, error) {
	fmt.Fprintf(out, "you belong to several accounts on %s:\n", console)
	for i, a := range accts {
		fmt.Fprintf(out, "  %d. %s (%s)\n", i+1, a.Name, a.Sqid)
	}
	sc := bufio.NewScanner(in)
	var picked *apiAccountEntry
	for attempt := 0; attempt < 2 && picked == nil; attempt++ {
		fmt.Fprintf(out, "account [1-%d]: ", len(accts))
		if !sc.Scan() {
			return apiAccountEntry{}, false, severalAccountsErr(accts)
		}
		if n, err := strconv.Atoi(strings.TrimSpace(sc.Text())); err == nil && n >= 1 && n <= len(accts) {
			picked = &accts[n-1]
		}
	}
	if picked == nil {
		return apiAccountEntry{}, false, severalAccountsErr(accts)
	}
	fmt.Fprintf(out, "save %s as this project's default account? [y/N] ", picked.Name)
	save := sc.Scan() && strings.EqualFold(strings.TrimSpace(sc.Text()), "y")
	return *picked, save, nil
}
