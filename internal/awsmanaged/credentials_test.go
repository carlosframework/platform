package awsmanaged

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/carlosframework/platform/internal/fleetstore"
)

type fakeKey struct {
	id, secret string
	status     iamtypes.StatusType
	created    time.Time
}

type fakeUser struct {
	name, path, arn string
	boundary        *iamtypes.AttachedPermissionsBoundary
	inline          map[string]string
	attached        []string
	groups          []string
	keys            []*fakeKey
}

// fakeIAM pages every listing one item at a time, so any item can sit on a
// later page. before fails a call with no effect; after applies it and
// loses the answer. hold, when set, is called outside the lock at the
// start of every call.
type fakeIAM struct {
	t             *testing.T
	mu            sync.Mutex
	users         map[string]*fakeUser
	counts        map[string]int
	before, after func(op string, n int) error
	hold          func(op, user string)
	dropPolicyPut bool
	dropDeletes   bool
	nextKey       int
	clock         time.Time
	keyAttempts   []int
}

func newFakeIAM(t *testing.T) *fakeIAM {
	return &fakeIAM{t: t, users: map[string]*fakeUser{}, counts: map[string]int{}, clock: fixedLaunch}
}

func (f *fakeIAM) count(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counts[op]
}

func (f *fakeIAM) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.counts {
		n += c
	}
	return n
}

func (f *fakeIAM) keyMutations() int { return f.count("DeleteAccessKey") + f.count("CreateAccessKey") }

func (f *fakeIAM) liveKeys(user string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	if u := f.users[user]; u != nil {
		for _, k := range u.keys {
			out = append(out, k.id)
		}
	}
	return out
}

// addKey seeds a key as an operator or an earlier run would have left it.
func (f *fakeIAM) addKey(user string, status iamtypes.StatusType) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mintLocked(f.users[user], status).id
}

func (f *fakeIAM) mintLocked(u *fakeUser, status iamtypes.StatusType) *fakeKey {
	f.nextKey++
	f.clock = f.clock.Add(time.Minute)
	k := &fakeKey{id: fmt.Sprintf("AKIA%016d", f.nextKey), secret: fmt.Sprintf("%s-%d", secretText, f.nextKey), status: status, created: f.clock}
	u.keys = append(u.keys, k)
	return k
}

func (f *fakeIAM) call(op, user string, effect func(u *fakeUser) error) error {
	if f.hold != nil {
		f.hold(op, user)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counts[op]++
	n := f.counts[op]
	if f.before != nil {
		if err := f.before(op, n); err != nil {
			return err
		}
	}
	u := f.users[user]
	if op != "CreateUser" && u == nil {
		return &iamtypes.NoSuchEntityException{Message: aws.String("no user " + secretText)}
	}
	if err := effect(u); err != nil {
		return err
	}
	if f.after != nil {
		return f.after(op, n)
	}
	return nil
}

// page returns item i of items as one page.
func page1[T any](items []T, marker *string) ([]T, bool, *string) {
	i := 0
	if marker != nil {
		i, _ = strconv.Atoi(strings.TrimPrefix(*marker, "m"))
	}
	if i >= len(items) {
		return nil, false, nil
	}
	if i+1 < len(items) {
		return items[i : i+1], true, aws.String("m" + strconv.Itoa(i+1))
	}
	return items[i : i+1], false, nil
}

func (f *fakeIAM) CreateUser(ctx context.Context, in *iam.CreateUserInput, _ ...func(*iam.Options)) (*iam.CreateUserOutput, error) {
	name := aws.ToString(in.UserName)
	err := f.call("CreateUser", name, func(u *fakeUser) error {
		if u != nil {
			return &iamtypes.EntityAlreadyExistsException{Message: aws.String("exists")}
		}
		nu := &fakeUser{name: name, path: aws.ToString(in.Path), arn: "arn:aws:iam::" + testAccount + ":user" + aws.ToString(in.Path) + name, inline: map[string]string{}}
		if in.PermissionsBoundary != nil {
			// The type as IAM sends it (testdata/aws/iam/GetUser.http), not the
			// SDK constant's spelling.
			nu.boundary = &iamtypes.AttachedPermissionsBoundary{PermissionsBoundaryArn: in.PermissionsBoundary, PermissionsBoundaryType: "Policy"}
		}
		f.users[name] = nu
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &iam.CreateUserOutput{}, nil
}

func (f *fakeIAM) GetUser(ctx context.Context, in *iam.GetUserInput, _ ...func(*iam.Options)) (*iam.GetUserOutput, error) {
	out := &iam.GetUserOutput{}
	return out, f.call("GetUser", aws.ToString(in.UserName), func(u *fakeUser) error {
		out.User = &iamtypes.User{UserName: aws.String(u.name), Path: aws.String(u.path), Arn: aws.String(u.arn), PermissionsBoundary: u.boundary}
		return nil
	})
}

func (f *fakeIAM) PutUserPolicy(ctx context.Context, in *iam.PutUserPolicyInput, _ ...func(*iam.Options)) (*iam.PutUserPolicyOutput, error) {
	return &iam.PutUserPolicyOutput{}, f.call("PutUserPolicy", aws.ToString(in.UserName), func(u *fakeUser) error {
		if !f.dropPolicyPut {
			u.inline[aws.ToString(in.PolicyName)] = aws.ToString(in.PolicyDocument)
		}
		return nil
	})
}

func (f *fakeIAM) GetUserPolicy(ctx context.Context, in *iam.GetUserPolicyInput, _ ...func(*iam.Options)) (*iam.GetUserPolicyOutput, error) {
	out := &iam.GetUserPolicyOutput{}
	return out, f.call("GetUserPolicy", aws.ToString(in.UserName), func(u *fakeUser) error {
		doc, ok := u.inline[aws.ToString(in.PolicyName)]
		if !ok {
			return &iamtypes.NoSuchEntityException{}
		}
		// IAM answers RFC 3986 encoding.
		out.PolicyDocument = aws.String(strings.ReplaceAll(url.QueryEscape(doc), "+", "%20"))
		return nil
	})
}

func (f *fakeIAM) ListUserPolicies(ctx context.Context, in *iam.ListUserPoliciesInput, _ ...func(*iam.Options)) (*iam.ListUserPoliciesOutput, error) {
	out := &iam.ListUserPoliciesOutput{}
	return out, f.call("ListUserPolicies", aws.ToString(in.UserName), func(u *fakeUser) error {
		var names []string
		for n := range u.inline {
			names = append(names, n)
		}
		sort.Strings(names)
		out.PolicyNames, out.IsTruncated, out.Marker = page1(names, in.Marker)
		return nil
	})
}

func (f *fakeIAM) ListAttachedUserPolicies(ctx context.Context, in *iam.ListAttachedUserPoliciesInput, _ ...func(*iam.Options)) (*iam.ListAttachedUserPoliciesOutput, error) {
	out := &iam.ListAttachedUserPoliciesOutput{}
	return out, f.call("ListAttachedUserPolicies", aws.ToString(in.UserName), func(u *fakeUser) error {
		var items []iamtypes.AttachedPolicy
		for _, a := range u.attached {
			items = append(items, iamtypes.AttachedPolicy{PolicyArn: aws.String(a)})
		}
		out.AttachedPolicies, out.IsTruncated, out.Marker = page1(items, in.Marker)
		return nil
	})
}

func (f *fakeIAM) ListGroupsForUser(ctx context.Context, in *iam.ListGroupsForUserInput, _ ...func(*iam.Options)) (*iam.ListGroupsForUserOutput, error) {
	out := &iam.ListGroupsForUserOutput{}
	return out, f.call("ListGroupsForUser", aws.ToString(in.UserName), func(u *fakeUser) error {
		var items []iamtypes.Group
		for _, g := range u.groups {
			items = append(items, iamtypes.Group{GroupName: aws.String(g)})
		}
		out.Groups, out.IsTruncated, out.Marker = page1(items, in.Marker)
		return nil
	})
}

func (f *fakeIAM) ListAccessKeys(ctx context.Context, in *iam.ListAccessKeysInput, _ ...func(*iam.Options)) (*iam.ListAccessKeysOutput, error) {
	out := &iam.ListAccessKeysOutput{}
	return out, f.call("ListAccessKeys", aws.ToString(in.UserName), func(u *fakeUser) error {
		var items []iamtypes.AccessKeyMetadata
		for _, k := range u.keys {
			items = append(items, iamtypes.AccessKeyMetadata{AccessKeyId: aws.String(k.id), Status: k.status, CreateDate: aws.Time(k.created), UserName: aws.String(u.name)})
		}
		out.AccessKeyMetadata, out.IsTruncated, out.Marker = page1(items, in.Marker)
		return nil
	})
}

func (f *fakeIAM) DeleteAccessKey(ctx context.Context, in *iam.DeleteAccessKeyInput, _ ...func(*iam.Options)) (*iam.DeleteAccessKeyOutput, error) {
	return &iam.DeleteAccessKeyOutput{}, f.call("DeleteAccessKey", aws.ToString(in.UserName), func(u *fakeUser) error {
		for i, k := range u.keys {
			if k.id == aws.ToString(in.AccessKeyId) {
				if !f.dropDeletes {
					u.keys = append(u.keys[:i:i], u.keys[i+1:]...)
				}
				return nil
			}
		}
		return &iamtypes.NoSuchEntityException{}
	})
}

func (f *fakeIAM) CreateAccessKey(ctx context.Context, in *iam.CreateAccessKeyInput, optFns ...func(*iam.Options)) (*iam.CreateAccessKeyOutput, error) {
	var o iam.Options
	for _, fn := range optFns {
		fn(&o)
	}
	out := &iam.CreateAccessKeyOutput{}
	return out, f.call("CreateAccessKey", aws.ToString(in.UserName), func(u *fakeUser) error {
		f.keyAttempts = append(f.keyAttempts, o.RetryMaxAttempts)
		if len(u.keys) >= 2 {
			return apiErr("LimitExceeded")
		}
		k := f.mintLocked(u, iamtypes.StatusTypeActive)
		out.AccessKey = &iamtypes.AccessKey{AccessKeyId: aws.String(k.id), SecretAccessKey: aws.String(k.secret), Status: k.status, UserName: aws.String(u.name), CreateDate: aws.Time(k.created)}
		return nil
	})
}

// preparedStorage is a Storage whose fleet bucket and user exist.
func preparedStorage(t *testing.T) (testStorage, string) {
	t.Helper()
	s := newTestStorage(t)
	if _, err := s.EnsureFleetStorage(context.Background(), testFleet, testRegion); err != nil {
		t.Fatal(err)
	}
	_, user := testNames(t, testFleet)
	return s, user
}

func rotate(t *testing.T, s testStorage, keep string, delivered ...string) fleetstore.Credentials {
	t.Helper()
	return rotateFleet(t, s, testFleet, keep, delivered...)
}

func rotateFleet(t *testing.T, s testStorage, fleet, keep string, delivered ...string) fleetstore.Credentials {
	t.Helper()
	c, err := s.RotateFleetCredentials(context.Background(), fleet, keep, delivered)
	if err != nil {
		t.Fatalf("rotate keep=%q: %v", keep, err)
	}
	if c.ID == "" || !strings.HasPrefix(string(c.Secret), secretText) {
		t.Fatalf("rotation returned %q", c.ID)
	}
	return c
}

func sameKeys(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) && !(len(got) == 0 && len(want) == 0) {
		t.Fatalf("keys %v, want %v", got, want)
	}
}

func TestAWSFleetExistingUserDrift(t *testing.T) {
	ctx := context.Background()
	bucket, user := testNames(t, testFleet)
	good, err := fleetDataPolicy("arn:aws:s3:::" + bucket)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(u *fakeUser){
		"wrong path":           func(u *fakeUser) { u.path = "/other/"; u.arn = "arn:aws:iam::" + testAccount + ":user/other/" + user },
		"wrong account in ARN": func(u *fakeUser) { u.arn = "arn:aws:iam::" + foreignAcct + ":user" + testUserPath + user },
		"wrong boundary": func(u *fakeUser) {
			u.boundary.PermissionsBoundaryArn = aws.String("arn:aws:iam::" + testAccount + ":policy/wide")
		},
		"no boundary":          func(u *fakeUser) { u.boundary = nil },
		"extra inline policy":  func(u *fakeUser) { u.inline["admin"] = `{"Version":"2012-10-17","Statement":[]}` },
		"managed attachment":   func(u *fakeUser) { u.attached = []string{"arn:aws:iam::aws:policy/AdministratorAccess"} },
		"attachment on page 2": func(u *fakeUser) { u.attached = []string{"", "arn:aws:iam::aws:policy/AdministratorAccess"} },
		"group membership":     func(u *fakeUser) { u.groups = []string{"admins"} },
		"different policy":     func(u *fakeUser) { u.inline[fleetPolicyName] = strings.Replace(good, `"s3:ListBucket"`, `"s3:*"`, 1) },
		"policy with unknown field": func(u *fakeUser) {
			u.inline[fleetPolicyName] = strings.Replace(good, `"Sid":"Bucket",`, `"Sid":"Bucket","Principal":"*",`, 1)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := preparedStorage(t)
			k1 := rotate(t, s, "").ID
			s.iam.mu.Lock()
			u := s.iam.users[user]
			if name != "different policy" && name != "policy with unknown field" {
				delete(u.inline, fleetPolicyName) // missing, so only validation can stop a Put
			}
			mutate(u)
			s.iam.mu.Unlock()
			puts, keys := s.iam.count("PutUserPolicy"), s.iam.keyMutations()
			if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err == nil {
				t.Fatal("prepared a drifted user")
			} else {
				noLeak(t, err.Error())
			}
			if _, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1}); err == nil {
				t.Fatal("rotated keys on a drifted user")
			}
			if _, err := s.FleetCredentials(ctx, testFleet); err == nil {
				t.Fatal("named a key on a drifted user")
			}
			if s.iam.count("PutUserPolicy") != puts || s.iam.keyMutations() != keys {
				t.Fatal("mutated a drifted user")
			}
			sameKeys(t, s.iam.liveKeys(user), k1)
		})
	}
	t.Run("missing policy installed on a valid user", func(t *testing.T) {
		s, _ := preparedStorage(t)
		s.iam.mu.Lock()
		delete(s.iam.users[user].inline, fleetPolicyName)
		s.iam.mu.Unlock()
		puts := s.iam.count("PutUserPolicy")
		if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err != nil {
			t.Fatal(err)
		}
		if s.iam.count("PutUserPolicy") != puts+1 {
			t.Fatal("did not reinstall the policy")
		}
		if _, err := s.verifyFleetUser(ctx, testFleet); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("created user carries path and boundary", func(t *testing.T) {
		s, _ := preparedStorage(t)
		u := s.iam.users[user]
		if u.path != testUserPath || aws.ToString(u.boundary.PermissionsBoundaryArn) != testBoundary {
			t.Fatalf("%+v", u)
		}
	})
	for _, op := range []string{"ListUserPolicies", "ListAttachedUserPolicies", "ListGroupsForUser"} {
		t.Run(op+" failure is not empty", func(t *testing.T) {
			s, _ := preparedStorage(t)
			s.iam.mu.Lock()
			delete(s.iam.users[user].inline, fleetPolicyName)
			s.iam.mu.Unlock()
			puts := s.iam.count("PutUserPolicy")
			s.iam.before = func(o string, _ int) error {
				if o == op {
					return apiErr("Throttling")
				}
				return nil
			}
			if _, err := s.EnsureFleetStorage(ctx, testFleet, testRegion); err == nil || s.iam.count("PutUserPolicy") != puts {
				t.Fatalf("treated a failed %s as empty", op)
			}
		})
	}
	t.Run("truncated page with no marker", func(t *testing.T) {
		s, _ := preparedStorage(t)
		bad := iamMethods{getUser: s.iam.GetUser, listAttached: s.iam.ListAttachedUserPolicies, listGroups: s.iam.ListGroupsForUser, getPolicy: s.iam.GetUserPolicy,
			listPolicies: func(context.Context, *iam.ListUserPoliciesInput, ...func(*iam.Options)) (*iam.ListUserPoliciesOutput, error) {
				return &iam.ListUserPoliciesOutput{IsTruncated: true}, nil
			}}
		s.users = bad
		if _, err := s.verifyFleetUser(ctx, testFleet); err == nil {
			t.Fatal("accepted a truncated listing")
		}
	})
	t.Run("empty boundary refuses construction", func(t *testing.T) {
		cfg := testStorageConfig()
		cfg.BoundaryARN = ""
		if _, err := newStorage(cfg, map[string]s3API{}, newFakeIAM(t)); err == nil {
			t.Fatal("constructed with no boundary")
		}
	})
}

func TestAWSFleetCredentialsDoubleLostRotation(t *testing.T) {
	ctx := context.Background()
	t.Run("lost seal twice keeps K1", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		// K1 is delivered. K2 is minted, then its seal is lost.
		k2 := rotate(t, s, k1, k1).ID
		sameKeys(t, s.iam.liveKeys(user), k1, k2)
		k3 := rotate(t, s, k1, k1).ID
		sameKeys(t, s.iam.liveKeys(user), k1, k3)
		k4 := rotate(t, s, k1, k1).ID
		sameKeys(t, s.iam.liveKeys(user), k1, k4)
	})
	t.Run("keep on page 2 survives", func(t *testing.T) {
		s, user := preparedStorage(t)
		orphan := s.iam.addKey(user, iamtypes.StatusTypeActive)
		keep := s.iam.addKey(user, iamtypes.StatusTypeActive)
		c := rotate(t, s, keep, keep)
		sameKeys(t, s.iam.liveKeys(user), keep, c.ID)
		if c.ID == orphan {
			t.Fatal("reused the orphan")
		}
	})
	t.Run("missing keep changes nothing", func(t *testing.T) {
		s, user := preparedStorage(t)
		orphan := s.iam.addKey(user, iamtypes.StatusTypeActive)
		_, err := s.RotateFleetCredentials(ctx, testFleet, "AKIA9999999999999999", []string{"AKIA9999999999999999"})
		// A complete listing proves the keep key absent (2b-1 carry C2): the
		// console turns exactly this sentinel into needs-operator.
		if !errors.Is(err, fleetstore.ErrKeepKeyMissing) || errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("missing keep: %v", err)
		}
		noLeak(t, err.Error())
		if s.iam.keyMutations() != 0 {
			t.Fatal("reaped or minted without the key to keep")
		}
		sameKeys(t, s.iam.liveKeys(user), orphan)
	})
	t.Run("missing keep on a partial listing is not proven absent", func(t *testing.T) {
		s, user := preparedStorage(t)
		s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.before = func(op string, n int) error {
			if op == "ListAccessKeys" && n == 2 {
				return apiErr("Throttling")
			}
			return nil
		}
		_, err := s.RotateFleetCredentials(ctx, testFleet, "AKIA9999999999999999", []string{"AKIA9999999999999999"})
		if err == nil || errors.Is(err, fleetstore.ErrKeepKeyMissing) {
			t.Fatalf("partial listing proved absence: %v", err)
		}
		if s.iam.keyMutations() != 0 {
			t.Fatal("mutated keys on a partial inventory")
		}
	})
	t.Run("inactive keep is its own refusal", func(t *testing.T) {
		s, user := preparedStorage(t)
		keep := s.iam.addKey(user, iamtypes.StatusTypeInactive)
		_, err := s.RotateFleetCredentials(ctx, testFleet, keep, []string{keep})
		if !errors.Is(err, fleetstore.ErrKeepKeyInactive) || errors.Is(err, fleetstore.ErrKeepKeyMissing) {
			t.Fatalf("inactive keep: %v", err)
		}
		if s.iam.keyMutations() != 0 {
			t.Fatal("mutated keys")
		}
	})
	t.Run("second delivered key still live", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		k2 := rotate(t, s, k1, k1).ID // seal lost after K1; K2 then delivered too
		muts := s.iam.keyMutations()
		_, err := s.RotateFleetCredentials(ctx, testFleet, k2, []string{k1, k2})
		if !errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("got %v", err)
		}
		noLeak(t, err.Error())
		if strings.Contains(err.Error(), k1) {
			t.Fatal("error names the key")
		}
		if s.iam.keyMutations() != muts {
			t.Fatal("reaped or minted past a live delivered key")
		}
		sameKeys(t, s.iam.liveKeys(user), k1, k2)
	})
	t.Run("delivered key on page 2", func(t *testing.T) {
		s, user := preparedStorage(t)
		keep := s.iam.addKey(user, iamtypes.StatusTypeActive)
		old := s.iam.addKey(user, iamtypes.StatusTypeInactive) // inactive is still protected
		if _, err := s.RotateFleetCredentials(ctx, testFleet, keep, []string{old, keep}); !errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("got %v", err)
		}
		if s.iam.keyMutations() != 0 {
			t.Fatal("mutated keys")
		}
	})
	// A missing or deactivated keep key wins over a live delivered key
	// (2b-2 Task 6 fix round 1, Astra P1-1): deleting the older key cannot
	// help, so the surfaced reason names the keep key. Pages hold one key,
	// so the first order puts the keep key on page 2. Nothing is mutated.
	for _, order := range []string{"inactive keep first", "delivered first"} {
		t.Run(order+": an inactive keep wins over a live delivered key", func(t *testing.T) {
			s, user := preparedStorage(t)
			var keep, other string
			if order == "inactive keep first" {
				keep = s.iam.addKey(user, iamtypes.StatusTypeInactive)
				other = s.iam.addKey(user, iamtypes.StatusTypeActive)
			} else {
				other = s.iam.addKey(user, iamtypes.StatusTypeActive)
				keep = s.iam.addKey(user, iamtypes.StatusTypeInactive)
			}
			_, err := s.RotateFleetCredentials(ctx, testFleet, keep, []string{other, keep})
			if !errors.Is(err, fleetstore.ErrKeepKeyInactive) || errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
				t.Fatalf("got %v", err)
			}
			if s.iam.keyMutations() != 0 {
				t.Fatal("mutated keys")
			}
		})
	}
	t.Run("a missing keep wins over a live delivered key", func(t *testing.T) {
		s, user := preparedStorage(t)
		s.iam.addKey(user, iamtypes.StatusTypeActive) // undelivered
		other := s.iam.addKey(user, iamtypes.StatusTypeActive)
		_, err := s.RotateFleetCredentials(ctx, testFleet, "AKIA9999999999999999", []string{other, "AKIA9999999999999999"})
		if !errors.Is(err, fleetstore.ErrKeepKeyMissing) || errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("got %v", err)
		}
		if s.iam.keyMutations() != 0 {
			t.Fatal("mutated keys")
		}
	})
	t.Run("delivered key gone is no obstacle", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		k2 := rotate(t, s, k1, k1).ID
		s.iam.mu.Lock()
		s.iam.users[user].keys = s.iam.users[user].keys[1:] // an operator deleted K1
		s.iam.mu.Unlock()
		k3 := rotate(t, s, k2, k1, k2).ID
		sameKeys(t, s.iam.liveKeys(user), k2, k3)
	})
	t.Run("empty keep reaps only undelivered orphans", func(t *testing.T) {
		s, user := preparedStorage(t)
		s.iam.addKey(user, iamtypes.StatusTypeActive) // an undelivered orphan
		c := rotate(t, s, "")
		sameKeys(t, s.iam.liveKeys(user), c.ID)
		delivered := s.iam.addKey(user, iamtypes.StatusTypeActive)
		if _, err := s.RotateFleetCredentials(ctx, testFleet, "", []string{delivered}); !errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("partial key listing refuses", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.before = func(op string, n int) error {
			if op == "ListAccessKeys" && n == 2 { // page 2 of the first listing
				return apiErr("Throttling")
			}
			return nil
		}
		if _, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1}); err == nil {
			t.Fatal("rotated on a partial inventory")
		}
		if s.iam.keyMutations() != 0 {
			t.Fatal("mutated keys on a partial inventory")
		}
	})
}

func TestAWSFleetKeyFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("failed deletion mints nothing", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		orphan := s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.before = func(op string, _ int) error {
			if op == "DeleteAccessKey" {
				return apiErr("ServiceFailure")
			}
			return nil
		}
		if _, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1}); err == nil {
			t.Fatal("rotated past a failed deletion")
		}
		if s.iam.count("CreateAccessKey") != 1 {
			t.Fatal("minted after a failed deletion")
		}
		sameKeys(t, s.iam.liveKeys(user), k1, orphan)
	})
	t.Run("unconfirmed deletion mints nothing", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		orphan := s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.dropDeletes = true
		if _, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1}); err == nil || s.iam.count("CreateAccessKey") != 1 {
			t.Fatal("minted while a reaped key still listed")
		}
		sameKeys(t, s.iam.liveKeys(user), k1, orphan)
	})
	t.Run("lost mint answer is reaped next time", func(t *testing.T) {
		s, user := preparedStorage(t)
		k1 := rotate(t, s, "").ID
		s.iam.after = func(op string, _ int) error {
			if op == "CreateAccessKey" {
				return apiErr("ServiceUnavailable")
			}
			return nil
		}
		_, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1})
		ambiguous(t, err)
		if n := len(s.iam.keyAttempts); n != 2 || s.iam.keyAttempts[1] != 1 {
			t.Fatalf("CreateAccessKey attempts %v; want a single-attempt send", s.iam.keyAttempts)
		}
		if len(s.iam.liveKeys(user)) != 2 {
			t.Fatal("the lost mint left no orphan to prove the test")
		}
		s.iam.after = nil
		k3 := rotate(t, s, k1, k1).ID
		sameKeys(t, s.iam.liveKeys(user), k1, k3)
	})
	t.Run("inactive kept key refuses", func(t *testing.T) {
		s, user := preparedStorage(t)
		keep := s.iam.addKey(user, iamtypes.StatusTypeInactive)
		if _, err := s.RotateFleetCredentials(ctx, testFleet, keep, []string{keep}); err == nil || s.iam.keyMutations() != 0 {
			t.Fatal("rotated around an inactive key")
		}
	})
	t.Run("malformed IDs refuse", func(t *testing.T) {
		s, _ := preparedStorage(t)
		for _, c := range [][2]string{{"not a key", ""}, {"", "not a key"}} {
			var delivered []string
			if c[1] != "" {
				delivered = []string{c[1]}
			}
			if _, err := s.RotateFleetCredentials(ctx, testFleet, c[0], delivered); err == nil || s.iam.keyMutations() != 0 {
				t.Fatalf("accepted %q", c)
			}
		}
	})
	t.Run("same fleet serialized, other fleet not blocked", func(t *testing.T) {
		s, user := preparedStorage(t)
		if _, err := s.EnsureFleetStorage(ctx, "shop-2", testRegion); err != nil {
			t.Fatal(err)
		}
		_, user2 := testNames(t, "shop-2")
		k1 := rotate(t, s, "").ID
		other := rotateFleet(t, s, "shop-2", "").ID
		release := make(chan struct{})
		entered := make(chan struct{}, 4)
		var mu sync.Mutex
		inFlight := 0
		// A rotation runs from its GetUser to its CreateAccessKey, both
		// inside the fleet lock.
		s.iam.hold = func(op, u string) {
			if u != user {
				return
			}
			if op == "CreateAccessKey" {
				mu.Lock()
				inFlight--
				mu.Unlock()
				return
			}
			if op != "GetUser" {
				return
			}
			mu.Lock()
			inFlight++
			n := inFlight
			mu.Unlock()
			if n > 1 {
				t.Error("two rotations of one fleet ran at once")
			}
			entered <- struct{}{}
			if n == 1 {
				<-release
			}
		}
		done := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := s.RotateFleetCredentials(ctx, testFleet, k1, []string{k1})
				done <- err
			}()
		}
		<-entered
		// The other fleet proceeds while this one is held.
		if _, err := s.RotateFleetCredentials(ctx, "shop-2", other, []string{other}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		if inFlight != 1 {
			t.Errorf("%d rotations in flight", inFlight)
		}
		mu.Unlock()
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		keys := s.iam.liveKeys(user)
		if len(keys) != 2 || !strings.Contains(strings.Join(keys, ","), k1) {
			t.Fatalf("keys %v", keys)
		}
		if ks := s.iam.liveKeys(user2); len(ks) != 2 || !strings.Contains(strings.Join(ks, ","), other) {
			t.Fatalf("other fleet keys %v", ks)
		}
	})
	t.Run("FleetCredentials names the newest active key without a secret", func(t *testing.T) {
		s, user := preparedStorage(t)
		if c, err := s.FleetCredentials(ctx, testFleet); err != nil || c.ID != "" || c.Secret != nil {
			t.Fatalf("%+v %v", c, err)
		}
		older := s.iam.addKey(user, iamtypes.StatusTypeActive)
		s.iam.addKey(user, iamtypes.StatusTypeInactive)
		c, err := s.FleetCredentials(ctx, testFleet)
		if err != nil || c.ID != older || c.Secret != nil {
			t.Fatalf("%+v %v", c, err)
		}
		newer := rotate(t, s, older, older).ID
		s.iam.mu.Lock()
		for _, k := range s.iam.users[user].keys {
			k.created = fixedLaunch // a tie falls to the ID
		}
		s.iam.mu.Unlock()
		muts := s.iam.keyMutations()
		if c, err := s.FleetCredentials(ctx, testFleet); err != nil || c.ID != max(older, newer) || c.Secret != nil {
			t.Fatalf("%+v %v", c, err)
		}
		if s.iam.keyMutations() != muts {
			t.Fatal("FleetCredentials changed keys")
		}
	})
	t.Run("client surfaces", func(t *testing.T) {
		// No SDK call here returns an existing secret: CreateAccessKey is the
		// only source, and S3 has no object, delete or policy call at all.
		methods := func(v any) []string {
			ty := reflect.TypeOf(v).Elem()
			var out []string
			for i := range ty.NumMethod() {
				out = append(out, ty.Method(i).Name)
			}
			return out
		}
		wantIAM := []string{"CreateAccessKey", "CreateUser", "DeleteAccessKey", "GetUser", "GetUserPolicy", "ListAccessKeys", "ListAttachedUserPolicies", "ListGroupsForUser", "ListUserPolicies", "PutUserPolicy"}
		wantS3 := []string{"CreateBucket", "GetBucketEncryption", "GetBucketLifecycleConfiguration", "GetBucketLocation", "GetBucketTagging", "GetBucketVersioning",
			"GetPublicAccessBlock", "PutBucketEncryption", "PutBucketLifecycleConfiguration", "PutBucketVersioning", "PutPublicAccessBlock"}
		if got := methods((*iamAPI)(nil)); !reflect.DeepEqual(got, wantIAM) {
			t.Errorf("iamAPI %v", got)
		}
		if got := methods((*s3API)(nil)); !reflect.DeepEqual(got, wantS3) {
			t.Errorf("s3API %v", got)
		}
	})
}
