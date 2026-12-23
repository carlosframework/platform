package console

import (
	"net/http"
	"strconv"
)

type deploymentsCopyStrings struct{ Title string }

var deploymentsCopy = deploymentsCopyStrings{Title: "Releases"}

func (p page) DeploymentsCopy() deploymentsCopyStrings { return deploymentsCopy }

// maxVersionsPage bounds ?page= on the Releases tab.
const maxVersionsPage = 1000

// versionsPageParam is the Releases tab's ?page=: an integer in [1,
// maxVersionsPage], and 1 for anything else.
func versionsPageParam(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || n < 1 || n > maxVersionsPage {
		return 1
	}
	return n
}

// VersionsNewerPage and VersionsOlderPage are the Versions pager's targets
// on either side of the page shown.
func (p page) VersionsNewerPage() int { return p.VersionsPageNum - 1 }
func (p page) VersionsOlderPage() int { return p.VersionsPageNum + 1 }

// VersionsOlderLink reports whether the pager links an older page: there is
// one, and ?page= accepts it (versionsPageParam reads a page past
// maxVersionsPage as page 1).
func (p page) VersionsOlderLink() bool {
	return p.VersionsMore && p.VersionsPageNum < maxVersionsPage
}

// releaseBackTab is where a release mutation's redirect lands: the Releases
// tab, or "" for the Overview. "deployments" is the retired tab's value, kept
// so a form rendered before the redirect landed still comes back here.
func releaseBackTab(r *http.Request) string {
	switch r.FormValue("back") {
	case "releases", "deployments":
		return "releases"
	}
	return ""
}
