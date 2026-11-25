package console

import (
	"errors"
	"testing"
	"time"
)

func legalTestDoc(version string) LegalDocument {
	return LegalDocument{Kind: "dpa", Version: version, URL: "https://example.com/dpa/" + version,
		BodyURL: "https://example.com/dpa/" + version + "/body", Body: "<p>terms</p>", SHA256: "abc" + version,
		Summary: "s", PublishedAt: time.Unix(1_700_000_000, 0), NeedsNotice: true, PublishedBy: "op@example.com"}
}

// legalTestOwner owns the accounts legalTestAccount makes, and accepts in
// legalTestAcceptance.
const legalTestOwner = "owner@example.com"

// legalTestAccount creates a live account owned by legalTestOwner.
func legalTestAccount(t *testing.T, s *Store, sqid string) int64 {
	t.Helper()
	acct := testAccountID()
	if err := s.CreateAccount(acct, sqid, "Shop", legalTestOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	return acct
}

func legalTestAcceptance(acct, doc, lh int64) DPAAcceptance {
	return DPAAcceptance{AccountID: acct, DocumentID: doc, LetterheadID: lh, LegalName: "Shop Ltd",
		Address: "1 High St", Country: "GB", SignerName: "A Owner", SignerRole: "Director",
		AcceptedBy: legalTestOwner, AcceptedIP: "203.0.113.1", AcceptedAt: time.Unix(1_700_000_100, 0)}
}

func TestLegalDocumentsAppendOnly(t *testing.T) {
	s := openTestStore(t)
	if d, err := s.NewestLegalDocument(t.Context(), "dpa"); err != nil || d != nil {
		t.Fatalf("empty: %v %v", d, err)
	}
	v1 := legalTestDoc("1")
	eff := time.Unix(1_800_000_000, 0)
	v2 := legalTestDoc("2")
	v2.PublishedAt = v1.PublishedAt.Add(time.Hour)
	v2.EffectiveAt = &eff
	id1, err := s.PublishLegalDocument(t.Context(), v1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PublishLegalDocument(t.Context(), v2); err != nil {
		t.Fatal(err)
	}
	n, err := s.NewestLegalDocument(t.Context(), "dpa")
	if err != nil || n == nil || n.Version != "2" {
		t.Fatalf("newest = %+v, %v", n, err)
	}
	if n.EffectiveAt == nil || n.EffectiveAt.Unix() != eff.Unix() || !n.NeedsNotice || n.Body != "<p>terms</p>" {
		t.Fatalf("round trip = %+v", n)
	}
	if _, err := s.PublishLegalDocument(t.Context(), v1); !errors.Is(err, ErrLegalVersionExists) {
		t.Fatalf("duplicate = %v", err)
	}
	all, err := s.LegalDocuments(t.Context(), "dpa")
	if err != nil || len(all) != 2 || all[0].Version != "2" || all[1].Version != "1" {
		t.Fatalf("list = %+v, %v", all, err)
	}
	if all[1].EffectiveAt != nil {
		t.Fatalf("v1 effective_at should be nil: %v", all[1].EffectiveAt)
	}
	g, err := s.LegalDocument(t.Context(), id1)
	if err != nil || g == nil || g.Version != "1" {
		t.Fatalf("by id = %+v, %v", g, err)
	}
	if g, err := s.LegalDocument(t.Context(), 9999); err != nil || g != nil {
		t.Fatalf("missing = %v %v", g, err)
	}
}

func TestDPAAcceptanceOneLivePerAccount(t *testing.T) {
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	acct := legalTestAccount(t, s, "dpa-one")
	a := legalTestAcceptance(acct, doc, lh)
	if _, err := s.AcceptDPA(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptDPA(t.Context(), a); !errors.Is(err, ErrDPAAlreadyInForce) {
		t.Fatalf("second = %v", err)
	}
	live, err := s.LiveDPA(t.Context(), acct)
	if err != nil || live == nil || live.LegalName != "Shop Ltd" || live.EndedAt != nil || live.LetterheadID != lh {
		t.Fatalf("live = %+v, %v", live, err)
	}
	if err := s.EndDPA(t.Context(), acct, time.Unix(1_700_000_200, 0)); err != nil {
		t.Fatal(err)
	}
	if live, _ := s.LiveDPA(t.Context(), acct); live != nil {
		t.Fatalf("still live: %+v", live)
	}
	if _, err := s.AcceptDPA(t.Context(), a); err != nil {
		t.Fatalf("third = %v", err)
	}
}

func TestEndDPAOnAccountDelete(t *testing.T) {
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	acct := testAccountID()
	if err := s.CreateAccount(acct, "dpa-acct", "Shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := s.AcceptDPA(t.Context(), legalTestAcceptance(acct, doc, lh))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.LiveDPAs(t.Context())
	if err != nil || len(rows) != 1 || rows[0].AccountSqid != "dpa-acct" || rows[0].AccountName != "Shop" {
		t.Fatalf("live rows = %+v, %v", rows, err)
	}
	at := time.Unix(1_700_000_300, 0)
	if err := s.DeleteAccount(acct, at); err != nil {
		t.Fatal(err)
	}
	if live, _ := s.LiveDPA(t.Context(), acct); live != nil {
		t.Fatalf("still live: %+v", live)
	}
	var ended int64
	if err := s.db.QueryRow(`SELECT ended_at FROM dpa_acceptances WHERE id = ?`, id).Scan(&ended); err != nil || ended != at.Unix() {
		t.Fatalf("ended_at = %d, %v", ended, err)
	}
}

func TestLetterheadNewestIsCurrent(t *testing.T) {
	s := openTestStore(t)
	if l, err := s.CurrentLetterhead(t.Context()); err != nil || l != nil {
		t.Fatalf("empty: %v %v", l, err)
	}
	l := Letterhead{Logo: []byte("png"), LogoType: "image/png", Entity: "One", RegisteredOffice: "R", CompanyNumber: "1",
		VATNumber: "GB1", Signatory: "S", PrivacyAddress: "p@example.com", Footer: "f", CreatedBy: "op", CreatedAt: time.Unix(5, 0)}
	first, err := s.SetLetterhead(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	l.Entity, l.Logo, l.VATNumber = "Two", nil, ""
	second, err := s.SetLetterhead(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := s.CurrentLetterhead(t.Context())
	if err != nil || cur == nil || cur.ID != second || cur.Entity != "Two" || len(cur.Logo) != 0 {
		t.Fatalf("current = %+v, %v", cur, err)
	}
	old, err := s.LetterheadByID(t.Context(), first)
	if err != nil || old == nil || old.Entity != "One" || string(old.Logo) != "png" || old.VATNumber != "GB1" ||
		old.CreatedAt.Unix() != 5 {
		t.Fatalf("first = %+v, %v", old, err)
	}
}

func legalTestDocAndLetterhead(t *testing.T, s *Store) (doc, lh int64) {
	t.Helper()
	doc, err := s.PublishLegalDocument(t.Context(), legalTestDoc("1"))
	if err != nil {
		t.Fatal(err)
	}
	lh, err = s.SetLetterhead(t.Context(), Letterhead{Entity: "E", RegisteredOffice: "R", CompanyNumber: "1", Signatory: "S",
		PrivacyAddress: "p@example.com", CreatedBy: "op", CreatedAt: time.Unix(1, 0)})
	if err != nil {
		t.Fatal(err)
	}
	return doc, lh
}

func TestEndDPAOnAccountReap(t *testing.T) {
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	acct := testAccountID()
	if err := s.CreateAccount(acct, "dpa-reap", "Shop", "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	id, err := s.AcceptDPA(t.Context(), legalTestAcceptance(acct, doc, lh))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_700_000_400, 0)
	if err := s.ReapAccount(acct, at); err != nil {
		t.Fatal(err)
	}
	if live, err := s.LiveDPA(t.Context(), acct); err != nil || live != nil {
		t.Fatalf("still live: %+v, %v", live, err)
	}
	if rows, err := s.LiveDPAs(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("live rows = %+v, %v", rows, err)
	}
	var ended int64
	if err := s.db.QueryRow(`SELECT ended_at FROM dpa_acceptances WHERE id = ?`, id).Scan(&ended); err != nil || ended != at.Unix() {
		t.Fatalf("ended_at = %d, %v", ended, err)
	}
}

// An acceptance whose request passed the owner gate before the account was
// deleted or reaped is refused when it reaches the store: the deletion
// ended no acceptance (there was none yet), so one inserted now would stay
// live for an account that no longer exists.
func TestAcceptDPAAfterAccountDeletionRefused(t *testing.T) {
	for name, remove := range map[string]func(s *Store, acct int64, at time.Time) error{
		"delete": (*Store).DeleteAccount,
		"reap":   (*Store).ReapAccount,
	} {
		t.Run(name, func(t *testing.T) {
			s := openTestStore(t)
			doc, lh := legalTestDocAndLetterhead(t, s)
			acct := legalTestAccount(t, s, "dpa-gone-"+name)
			// The owner gate passed here; then the deletion commits.
			if err := remove(s, acct, time.Unix(1_700_000_050, 0)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AcceptDPA(t.Context(), legalTestAcceptance(acct, doc, lh)); !errors.Is(err, ErrDPAAccountGone) {
				t.Fatalf("accept after %s = %v, want ErrDPAAccountGone", name, err)
			}
			if live, err := s.LiveDPA(t.Context(), acct); err != nil || live != nil {
				t.Fatalf("live = %+v, %v", live, err)
			}
			var n int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM dpa_acceptances WHERE account_id = ?`, acct).Scan(&n); err != nil || n != 0 {
				t.Fatalf("%d acceptance rows, %v", n, err)
			}
		})
	}
	// An account that never existed is refused the same way.
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	if _, err := s.AcceptDPA(t.Context(), legalTestAcceptance(testAccountID(), doc, lh)); !errors.Is(err, ErrDPAAccountGone) {
		t.Fatalf("no such account = %v, want ErrDPAAccountGone", err)
	}
}

// The accepting address must still be an owner when the row is written.
func TestAcceptDPARefusesNonOwner(t *testing.T) {
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	acct := legalTestAccount(t, s, "dpa-member")
	if err := s.AddMember(acct, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"member@example.com", "stranger@example.com"} {
		a := legalTestAcceptance(acct, doc, lh)
		a.AcceptedBy = addr
		if _, err := s.AcceptDPA(t.Context(), a); !errors.Is(err, ErrDPANotOwner) {
			t.Errorf("%s = %v, want ErrDPANotOwner", addr, err)
		}
	}
	if live, err := s.LiveDPA(t.Context(), acct); err != nil || live != nil {
		t.Fatalf("live = %+v, %v", live, err)
	}
}

// Foreign keys are off, so the REFERENCES on the acceptance's document and
// letterhead columns enforce nothing: AcceptDPA checks both.
func TestAcceptDPARefusesUnknownReferences(t *testing.T) {
	s := openTestStore(t)
	doc, lh := legalTestDocAndLetterhead(t, s)
	acct := legalTestAccount(t, s, "dpa-refs")
	terms := legalTestDoc("t1")
	terms.Kind = "terms"
	termsID, err := s.PublishLegalDocument(t.Context(), terms)
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]DPAAcceptance{
		"missing document":   legalTestAcceptance(acct, doc+1000, lh),
		"missing letterhead": legalTestAcceptance(acct, doc, lh+1000),
		"terms document":     legalTestAcceptance(acct, termsID, lh),
	} {
		if _, err := s.AcceptDPA(t.Context(), a); !errors.Is(err, ErrDPAUnknownReference) {
			t.Errorf("%s = %v, want ErrDPAUnknownReference", name, err)
		}
	}
	if live, err := s.LiveDPA(t.Context(), acct); err != nil || live != nil {
		t.Fatalf("live = %+v, %v", live, err)
	}
}
