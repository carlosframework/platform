package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const suspendDeny = `{"Effect":"Deny","Action":["s3:*"],"Resource":"%"},{"Effect":"Deny","Action":["s3:*"],"Resource":"%/*"}`

// TestDenyAll: a suspended store refuses everything on the bucket and its
// objects, to its user and to its writer, inside IAM's 2048 characters.
func TestDenyAll(t *testing.T) {
	arn := "arn:aws:s3:::" + strings.Repeat("b", 63)
	want := strings.ReplaceAll(suspendDeny, "%", arn)
	rb := time.Now()
	infected := &DenyTag{Key: TagVerdict, Value: string(VerdictInfected)}
	for name, docs := range map[string][2]string{
		"store":         {storePolicyJSON(arn, nil, DenyAll), storePolicyJSON(arn, nil, DenyNone)},
		"store, scans":  {storePolicyJSON(arn, infected, DenyAll), storePolicyJSON(arn, infected, DenyNone)},
		"writer":        {writerPolicyJSON(arn, DenyAll, nil), writerPolicyJSON(arn, DenyNone, nil)},
		"writer, ended": {writerPolicyJSON(arn, DenyAll, &WriteCredentials{RevokedBefore: &rb}), writerPolicyJSON(arn, DenyNone, &WriteCredentials{RevokedBefore: &rb})},
	} {
		all, none := docs[0], docs[1]
		if strings.Count(all, want) != 1 || strings.Contains(none, `"s3:*"`) {
			t.Errorf("%s: want the two denies once when suspended and never otherwise:\n%s\n%s", name, all, none)
		}
		if strings.Replace(all, ","+want, "", 1) != none {
			t.Errorf("%s: suspending changed more than it added:\n%s\n%s", name, all, none)
		}
		if len(all) > 2048 {
			t.Errorf("%s: %d characters, over IAM's 2048", name, len(all))
		}
		if !json.Valid([]byte(all)) {
			t.Errorf("%s: not JSON", name)
		}
	}
}

func TestRecordDenyMode(t *testing.T) {
	plan, sus := &WritesDenied{Reason: "plan storage"}, &Suspended{At: time.Now()}
	for _, c := range []struct {
		rec  Record
		want DenyMode
	}{
		{Record{}, DenyNone},
		{Record{WritesDenied: plan}, DenyWrites},
		{Record{Suspended: sus}, DenyAll},
		{Record{WritesDenied: plan, Suspended: sus}, DenyAll},
	} {
		if got := c.rec.DenyMode(); got != c.want {
			t.Errorf("%+v = %d, want %d", c.rec, got, c.want)
		}
	}
}

// TestConvergeSuspension: suspending and restoring rewrite the policies of
// the store's user and its writer, mint and delete no key, and leave what
// the plan says as it was. A plan regrant in between loosens nothing.
func TestConvergeSuspension(t *testing.T) {
	ctx := context.Background()
	s, p, pub := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	user := UserNameIn("bab", "titogo", "")
	keys := len(p.Users[user].Keys)
	off := func(name string) bool {
		return strings.Contains(p.Users[name].Policy, `"s3:*"],"Resource":"arn:aws:s3:::carlos`)
	}
	converge := func(on bool) {
		t.Helper()
		var sus *Suspended
		if on {
			sus = &Suspended{At: time.Now().UTC()}
		}
		if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", sus); err != nil {
			t.Fatal(err)
		}
		for _, u := range []string{user, WriterName(user)} {
			if off(u) != on {
				t.Fatalf("suspended %v: %s has\n%s", on, u, p.Users[u].Policy)
			}
		}
		rec, _, _ := GetIn(ctx, s, "bab", "titogo", "")
		if (rec.Suspended != nil) != on || rec.SuspendPending {
			t.Fatalf("record after %v: %+v", on, rec)
		}
	}
	converge(true)
	if _, err := SetWritesDenied(ctx, s, "bab", "titogo", "", &WritesDenied{Reason: "plan storage", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if _, err := Grant(ctx, s, p, testDeployment(), storeTestSealer(pub, "bab", "titogo"), "bab", "titogo", "plan", GrantSourceOperator, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if !off(user) || !off(WriterName(user)) {
		t.Fatal("the plan's regrant loosened a suspended store")
	}
	converge(false)
	if writeDenyOf(t, p.PolicyFor(user)) == nil {
		t.Fatal("restoring dropped the plan's write deny")
	}
	if got := len(p.Users[user].Keys); got != keys {
		t.Errorf("%d keys, want the %d there were", got, keys)
	}
}

// TestConvergeSuspensionRetries: a policy that could not be written is
// tried again, because the record says it is still to write.
func TestConvergeSuspensionRetries(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	p.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	sus := &Suspended{At: time.Now().UTC()}
	if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", sus); err == nil {
		t.Fatal("a failed policy write reported success")
	}
	rec, _, _ := GetIn(ctx, s, "bab", "titogo", "")
	if !rec.SuspendPending {
		t.Fatal("not recorded as still to write")
	}
	if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", sus); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.PolicyFor(UserNameIn("bab", "titogo", "")), `"s3:*"`) {
		t.Fatal("the retry wrote no deny")
	}
}

// TestConvergeSuspensionBothFail: a suspension that got as far as one of the
// two policies, then a restore that got no further than the record, still
// ends with nothing refused.
func TestConvergeSuspensionBothFail(t *testing.T) {
	ctx := context.Background()
	s, p, _ := writeFixture(t)
	if _, err := mint(t, s, p, "recordings/", time.Hour, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	user := UserNameIn("bab", "titogo", "")
	p.FailNext = map[string]error{"EnsureWriter": errors.New("iam is down")}
	if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", &Suspended{At: time.Now().UTC()}); err == nil {
		t.Fatal("a failed policy write reported success")
	}
	if !strings.Contains(p.PolicyFor(user), `"s3:*"`) {
		t.Fatal("the test needs the store user's policy written")
	}
	p.FailNext = map[string]error{"EnsureUser": errors.New("iam is down")}
	if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", nil); err == nil {
		t.Fatal("a failed policy write reported success")
	}
	if err := ConvergeSuspension(ctx, s, p, "bab", "titogo", "", nil); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{user, WriterName(user)} {
		if strings.Contains(p.Users[u].Policy, `"s3:*"`) {
			t.Errorf("%s is still refused everything after the restore:\n%s", u, p.Users[u].Policy)
		}
	}
}
