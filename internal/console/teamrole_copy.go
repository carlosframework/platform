package console

import "strings"

// teamRoleCopy is the Team page's role controls (handleMemberRole): the
// buttons and the notices after a role change. Approved 2026-12-03 and
// pinned to docs/superpowers/specs/2026-12-03-team-roles-copy-approved.json
// by TestTeamRoleCopyMatchesApproved. {address} is the person's address.
var teamRoleCopy = map[string]string{
	"team.make_owner":      "Make owner",
	"team.make_member":     "Make member",
	"team.role_owner_ok":   "{address} is now an owner of this account.",
	"team.role_member_ok":  "{address} is no longer an owner of this account. They are still a member.",
	"team.role_not_member": "{address} is not a member of this account. Invite them first.",
	"team.role_last_owner": "{address} is the last owner of this account. Make someone else an owner first.",
	"team.role_failed":     "Could not change {address}'s role. Try again.",
}

// teamRoleText is copyText for teamRoleCopy.
func teamRoleText(id string, kv ...string) string {
	text, ok := teamRoleCopy[id]
	if !ok {
		panic("console: unknown team role copy id " + id)
	}
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(text)
}
