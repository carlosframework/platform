package contributors

import (
	"fmt"
	"testing"
)

func TestAggregateCountsHumansByLogin(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			{SHA: "1", Login: "paulca"},
			{SHA: "2", Login: "paulca"},
			{SHA: "3", Login: "guestdev"},
		},
	}
	profiles := map[string]Profile{
		"paulca":   {Login: "paulca", Name: "Paul Campbell", Bio: "b", URL: "https://github.com/paulca", Avatar: "https://avatars.githubusercontent.com/u/1"},
		"guestdev": {Login: "guestdev", Name: "Guest Dev", URL: "https://github.com/guestdev"},
	}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(rows), rows)
	}
	byID := map[string]Contributor{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	paul, ok := byID["gh:paulca"]
	if !ok {
		t.Fatalf("no row for gh:paulca in %+v", rows)
	}
	if paul.Kind != "human" || paul.Commits != 2 || paul.Name != "Paul Campbell" || paul.Bio != "b" || paul.URL != "https://github.com/paulca" {
		t.Fatalf("paulca row = %+v, not built from the profile", paul)
	}
	guest, ok := byID["gh:guestdev"]
	if !ok || guest.Commits != 1 {
		t.Fatalf("guestdev row = %+v, want commits=1", guest)
	}
}

func TestAggregateCountsAIByTrailerName(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			{SHA: "1", Login: "paulca", CoAuthors: []Trailer{{Name: "Claude Fable 5", EmailDomain: "anthropic.com"}}},
			{SHA: "2", Login: "paulca", CoAuthors: []Trailer{{Name: "Claude Opus 5", EmailDomain: "anthropic.com"}}},
			{SHA: "3", Login: "paulca", CoAuthors: []Trailer{{Name: "Claude Fable 5", EmailDomain: "anthropic.com"}}},
		},
	}
	profiles := map[string]Profile{"paulca": {Login: "paulca", Name: "Paul Campbell"}}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Contributor{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	fable, ok := byID["ai:claude-fable-5"]
	if !ok || fable.Kind != "ai" || fable.Commits != 2 || fable.Name != "Claude Fable 5" {
		t.Fatalf("claude fable 5 row = %+v (present=%v), want kind=ai commits=2 name=%q", fable, ok, "Claude Fable 5")
	}
	opus, ok := byID["ai:claude-opus-5"]
	if !ok || opus.Kind != "ai" || opus.Commits != 1 || opus.Name != "Claude Opus 5" {
		t.Fatalf("claude opus 5 row = %+v (present=%v), want kind=ai commits=1 name=%q", opus, ok, "Claude Opus 5")
	}
	// The two models stay SEPARATE rows — merging them into one "Claude"
	// would erase the fact of which model did the work.
	if fable.ID == opus.ID {
		t.Fatalf("fable and opus collapsed into the same id %q", fable.ID)
	}
	if fable.URL != DefaultAIURL {
		t.Fatalf("fable.URL = %q, want the default AI url %q (no overlay applied here)", fable.URL, DefaultAIURL)
	}
}

func TestAggregateCountsACommitOncePerIdentity(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			// Two trailers naming the SAME AI identity in one commit: must
			// still add exactly one to that identity's count.
			{SHA: "1", Login: "paulca", CoAuthors: []Trailer{
				{Name: "Claude Sonnet 5", EmailDomain: "anthropic.com"},
				{Name: "Claude Sonnet 5", EmailDomain: "anthropic.com"},
			}},
		},
	}
	profiles := map[string]Profile{"paulca": {Login: "paulca", Name: "Paul Campbell"}}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == "ai:claude-sonnet-5" && r.Commits != 1 {
			t.Fatalf("claude sonnet 5 commits = %d, want 1 (a commit counts once per identity even with a repeated trailer)", r.Commits)
		}
		if r.ID == "gh:paulca" && r.Commits != 1 {
			t.Fatalf("paulca commits = %d, want 1", r.Commits)
		}
	}
}

func TestAggregateSkipsBotAccounts(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			{SHA: "1", Login: "dependabot[bot]", IsBot: true},
			{SHA: "2", Login: "paulca"},
		},
	}
	profiles := map[string]Profile{"paulca": {Login: "paulca", Name: "Paul Campbell"}}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == "gh:dependabot[bot]" {
			t.Fatalf("bot account appeared in aggregated rows: %+v", rows)
		}
	}
	if len(rows) != 1 || rows[0].ID != "gh:paulca" {
		t.Fatalf("rows = %+v, want exactly gh:paulca", rows)
	}
}

func TestAggregateOmitsUnattributedCommits(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			{SHA: "1", Login: ""}, // GitHub could not attribute this commit
			{SHA: "2", Login: "paulca"},
		},
	}
	profiles := map[string]Profile{"paulca": {Login: "paulca", Name: "Paul Campbell"}}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "gh:paulca" || rows[0].Commits != 1 {
		t.Fatalf("rows = %+v, want exactly one row (gh:paulca, commits=1) — the unattributed commit counts toward nobody", rows)
	}
}

func TestAggregateSortsByCommitsThenID(t *testing.T) {
	commits := map[string][]Commit{
		"carlosframework/platform": {
			{SHA: "1", Login: "bcontributor"},
			{SHA: "2", Login: "acontributor"},
			{SHA: "3", Login: "acontributor"},
			{SHA: "4", Login: "acontributor"},
		},
	}
	profiles := map[string]Profile{
		"acontributor": {Login: "acontributor", Name: "A"},
		"bcontributor": {Login: "bcontributor", Name: "B"},
	}

	rows, err := Aggregate(commits, profiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(rows), rows)
	}
	if rows[0].ID != "gh:acontributor" || rows[0].Commits != 3 {
		t.Fatalf("rows[0] = %+v, want gh:acontributor with 3 commits (highest count first)", rows[0])
	}
	if rows[1].ID != "gh:bcontributor" || rows[1].Commits != 1 {
		t.Fatalf("rows[1] = %+v, want gh:bcontributor with 1 commit", rows[1])
	}

	// A tie in commit count breaks by ascending id.
	tied := map[string][]Commit{
		"r": {
			{SHA: "1", Login: "zed"},
			{SHA: "2", Login: "abe"},
		},
	}
	tiedProfiles := map[string]Profile{
		"zed": {Login: "zed", Name: "Zed"},
		"abe": {Login: "abe", Name: "Abe"},
	}
	tiedRows, err := Aggregate(tied, tiedProfiles, "anthropic.com")
	if err != nil {
		t.Fatal(err)
	}
	if len(tiedRows) != 2 || tiedRows[0].ID != "gh:abe" || tiedRows[1].ID != "gh:zed" {
		t.Fatalf("tied rows = %+v, want gh:abe before gh:zed on a tie", tiedRows)
	}
}

func TestAggregateRefusesOverContributorCap(t *testing.T) {
	var commits []Commit
	profiles := make(map[string]Profile)
	for i := 0; i <= MaxContributors; i++ { // MaxContributors+1 distinct logins
		login := fmt.Sprintf("user%03d", i)
		commits = append(commits, Commit{SHA: fmt.Sprintf("sha%03d", i), Login: login})
		profiles[login] = Profile{Login: login, Name: login}
	}

	_, err := Aggregate(map[string][]Commit{"r": commits}, profiles, "anthropic.com")
	if err == nil {
		t.Fatal("want an error for more than MaxContributors distinct identities, got nil")
	}
}
