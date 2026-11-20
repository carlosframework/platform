package console

// Linked accounts (platform accounts spec §8): a customer account is run by
// the platform account it is linked to, and the console treats it
// differently where that matters. Until slice 2's leave, a linked account's
// end is its platform's door, never a person's Delete account (decision
// D11). Its plan is its platform's: it never gets a payment customer
// (holdBilling, admitDomainBuy), it is no one's free account
// (checkNewFreeAccount), and its plan notices go to the platform's owners
// (planNoticeRecipients).

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// linkedPlatform is the platform account that runs acct, or nil when acct
// is not linked. A link naming a platform this console has no live row for
// is still a link, and every rule for linked accounts still holds: it
// answers an Account carrying only the platform's sqid (ID 0, Name "").
func (s *Server) linkedPlatform(ctx context.Context, acct *Account) (*Account, error) {
	sqid, _, err := s.store.AccountPlatform(ctx, acct.ID)
	if err != nil || sqid == "" {
		return nil, err
	}
	platform, err := s.store.AccountBySqid(sqid)
	if err != nil {
		return nil, err
	}
	if platform == nil {
		return &Account{Sqid: sqid}, nil
	}
	return platform, nil
}

// planNoticeRecipients is who hears acct's cap, grace and lapse notices:
// its owners, or for a linked account its platform's owners alone, whether
// or not the customer has been claimed (spec §8: the platform controls the
// plan, so only it can act). platform is the linked platform, nil when acct
// is not linked; a platform with no live row here has no owners.
func (s *Server) planNoticeRecipients(ctx context.Context, acct *Account) (owners []string, platform *Account, err error) {
	platform, err = s.linkedPlatform(ctx, acct)
	if err != nil {
		return nil, nil, err
	}
	of := acct
	if platform != nil {
		if platform.ID == 0 {
			return nil, platform, nil
		}
		of = platform
	}
	members, err := s.store.Members(of.ID)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range members {
		if m.Role == RoleOwner {
			owners = append(owners, m.Name)
		}
	}
	return owners, platform, nil
}

// ownerNoticeCounts is whether a banner or CLI warning shown to one of
// acct's own owners counts as notice for afterGraceDue. Not for a linked
// account: its notices are its platform's owners' (spec §8), so only a
// delivered email to them (notifyPlanOwners) counts. The customer's owner
// still sees the warning. A failed link read counts nothing.
func (s *Server) ownerNoticeCounts(ctx context.Context, acct *Account) bool {
	platform, _, err := s.store.AccountPlatform(ctx, acct.ID)
	if err != nil {
		log.Printf("console: plan notice %s: platform link: %v", acct.Sqid, err)
		return false
	}
	return platform == ""
}

// platformPlanNoticeLine is planNoticeText's email line for a platform's
// owners: the same, except that a lapse in grace makes no promise about
// the keep page, which the platform's staff cannot open.
func platformPlanNoticeLine(n planNotice) string {
	if n.Stage == "lapse_grace" {
		return fmt.Sprintf(planNoticeCopy["email.platform.lapse_grace"], usagePhrase(n), n.GraceEnds.UTC().Format("2 January 2006"))
	}
	return planNoticeText(n, "email")
}

// platformPlanNoticeEmail is planNoticeEmail for a customer account's
// notice to its platform's owners: the same per-cap lines, and ways out
// through carlos platform instead of links into the customer account,
// which the platform's staff cannot open.
func (s *Server) platformPlanNoticeEmail(cust, platform *Account, due []capState, stage func(capState) string) (subject, body string) {
	lines := []string{fmt.Sprintf(planNoticeCopy["email.platform.intro"], cust.Name, cust.Sqid, platform.Name), ""}
	lapsed := false
	for _, n := range planNoticesOf(due, time.Now(), stage) {
		lines = append(lines, platformPlanNoticeLine(n))
		lapsed = lapsed || n.Stage == "lapse_off"
	}
	if names := s.lapseOffNames(cust); lapsed && len(names) > 0 {
		lines = append(lines, "", fmt.Sprintf(planNoticeCopy["email.platform.lapse_off_list"], strings.Join(names, ", ")))
	}
	lines = append(lines, "", fmt.Sprintf(planNoticeCopy["email.platform.ways_out"], platform.Sqid, cust.Sqid, platform.Sqid, cust.Sqid))
	return fmt.Sprintf(planNoticeCopy["email.platform.subject"], cust.Name, cust.Sqid), strings.Join(lines, "\n") + "\n"
}
