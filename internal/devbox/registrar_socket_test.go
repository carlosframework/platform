package devbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestShareSocketRequiresConfiguredDirectory(t *testing.T) {
	f := newFixture(t)
	code := CodeSocketPath
	if runtime.GOOS != "linux" {
		code = CodeSocketUnsupported
	}
	wantCode(t, f.do(t, 1001, "POST", "/share/socket", strings.NewReader(`{"name":"shop","path":"/run/carlos-devbox/sockets/shop.sock"}`)), code)
}

func TestShareLiveStoresAllow(t *testing.T) {
	f := newFixture(t)
	wantOK(t, f.do(t, 1001, "POST", "/share/live", strings.NewReader(`{"name":"shop","port":8080,"allow":[" Alice@GitHub ","alice@github","bob@example.com"]}`)))
	k, _ := f.r.Links.Get("shop")
	data, err := json.Marshal(k)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Allow []string `json:"allow"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !equal(got.Allow, []string{"alice@github", "bob@example.com"}) {
		t.Fatalf("allow = %v", got.Allow)
	}
}

func TestBadAllowLoginBeforeWrite(t *testing.T) {
	f := newFixture(t)
	wantCode(t, f.do(t, 1001, "POST", "/share/live", strings.NewReader(`{"name":"shop","port":8080,"allow":["alice @github"]}`)), "bad-allow")
	if len(f.r.Links.All()) != 0 || f.row(t, "shop") != nil {
		t.Fatal("invalid allow wrote state")
	}
}

func shareAllow(t *testing.T, f *fixture, uid uint32, kind Kind, name, path string, allow []string) *httptest.ResponseRecorder {
	t.Helper()
	if kind == KindFolder {
		q := url.Values{"name": {name}}
		for _, login := range allow {
			q.Add("allow", login)
		}
		return f.do(t, uid, "POST", "/share/folder?"+q.Encode(), bytes.NewReader(packSite(t, map[string]string{"index.html": "shop"})))
	}
	in := map[string]any{"name": name, "port": 8080, "path": path}
	if allow != nil {
		in["allow"] = allow
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return f.do(t, uid, "POST", "/share/"+string(kind), bytes.NewReader(data))
}

func TestAllowForReturnsList(t *testing.T) {
	f := newFixture(t)
	wantOK(t, shareAllow(t, f, 1001, KindLive, "shop", "", []string{"Alice@GitHub", "bob@example.com"}))
	wantOK(t, f.shareLive(t, 1001, "open", 8080))
	want := []string{"alice@github", "bob@example.com"}
	for _, host := range []string{"shop." + testDomain, "SHOP.DEVBOX.EXAMPLE.COM", "shop." + testDomain + ".", "shop." + testDomain + ":443", "SHOP.DEVBOX.EXAMPLE.COM.:443"} {
		got := f.r.AllowFor(host)
		if !equal(got, want) {
			t.Fatalf("AllowFor(%q) = %v", host, got)
		}
		got[0] = "changed@example.com"
	}
	for _, host := range []string{"open." + testDomain, "missing." + testDomain, "shop", testDomain, "shop.other.example.com", "shop." + testDomain + ".evil", "prefix.shop." + testDomain, "shop." + testDomain + ":443:444"} {
		if got := f.r.AllowFor(host); got != nil {
			t.Fatalf("AllowFor(%q) = %v, want nil", host, got)
		}
	}
	f.r.Domain = strings.ToUpper(testDomain) + "."
	if got := f.r.AllowFor("shop." + testDomain); !equal(got, want) {
		t.Fatalf("configured domain match = %v", got)
	}
}

func TestReshareReplacesAllow(t *testing.T) {
	f := newFixture(t)
	for _, kind := range []Kind{KindLive, KindFolder, KindLive} {
		for _, allow := range [][]string{{"Alice@GitHub"}, {"bob@example.com"}, {}, {"alice@github"}, nil} {
			wantOK(t, shareAllow(t, f, 1001, kind, "shop", "", allow))
			want := make([]string, len(allow))
			for i, login := range allow {
				want[i] = strings.ToLower(login)
			}
			if got := f.r.AllowFor("shop." + testDomain); !equal(got, want) {
				t.Fatalf("%s: allow = %v, want %v", kind, got, want)
			}
			before, _ := f.r.Links.Get("shop")
			wantCode(t, shareAllow(t, f, 1002, kind, "shop", "", []string{"other@example.com"}), CodeOwned)
			after, _ := f.r.Links.Get("shop")
			if !reflect.DeepEqual(before, after) {
				t.Fatal("other owner changed link")
			}
		}
	}
}

func TestBadAllowLogin(t *testing.T) {
	cases := map[string][]string{
		"empty": {""}, "blank": {" \t "}, "space": {"alice @github"}, "tab": {"alice\t@github"},
		"newline": {"alice\n@github"}, "control": {"alice\x00@github"}, "delete": {"alice\x7f@github"},
		"non-ascii": {"alíce@github"}, "long": {strings.Repeat("a", 255)},
		"too-many": make([]string, 65),
	}
	for i := range cases["too-many"] {
		cases["too-many"][i] = "alice@github"
	}
	for name, allow := range cases {
		t.Run(name, func(t *testing.T) {
			for _, kind := range []Kind{KindLive, KindFolder, KindSocket} {
				f := newFixture(t)
				wantCode(t, shareAllow(t, f, 1001, kind, "shop", "", allow), CodeBadAllow)
				if len(f.r.Links.All()) != 0 || f.row(t, "shop") != nil {
					t.Fatalf("%s wrote state", kind)
				}
				if _, err := os.Stat(f.spool); !os.IsNotExist(err) {
					t.Fatalf("%s spool: %v", kind, err)
				}
				wantOK(t, shareAllow(t, f, 1001, KindLive, "shop", "", []string{"alice@github"}))
				before, _ := f.r.Links.Get("shop")
				wantCode(t, shareAllow(t, f, 1002, kind, "shop", "", allow), CodeBadAllow)
				after, _ := f.r.Links.Get("shop")
				if !reflect.DeepEqual(before, after) {
					t.Fatal("invalid allow changed existing link")
				}
			}
		})
	}
	f := newFixture(t)
	allow := []string{strings.Repeat("a", 254)}
	for i := 1; i < 64; i++ {
		allow = append(allow, fmt.Sprintf("alice%d@example.com", i))
	}
	wantOK(t, shareAllow(t, f, 1001, KindLive, "shop", "", allow))
	if got := f.r.AllowFor("shop." + testDomain); !equal(got, allow) {
		t.Fatalf("boundary allow = %v", got)
	}
}

func TestListMarksPrivate(t *testing.T) {
	f := newFixture(t)
	wantOK(t, shareAllow(t, f, 1001, KindLive, "shop", "", []string{"alice@github"}))
	wantOK(t, shareAllow(t, f, 1002, KindFolder, "site", "", []string{"bob@example.com"}))
	wantOK(t, f.shareLive(t, 1001, "open", 8080))
	for _, uid := range []uint32{1001, 1002, 1003} {
		for _, entry := range f.list(t, uid) {
			if entry.Private != (entry.Name != "open") {
				t.Fatalf("private = %+v", entry)
			}
			if entry.OwnerUID == uid && entry.Private {
				want := []string{"alice@github"}
				if uid == 1002 {
					want = []string{"bob@example.com"}
				}
				if !equal(entry.Allow, want) {
					t.Fatalf("owner list = %+v", entry)
				}
			} else if entry.Allow != nil {
				t.Fatalf("allow leaked: %+v", entry)
			}
		}
	}
	rec := f.do(t, 1003, "GET", "/list", nil)
	if strings.Contains(rec.Body.String(), `"allow"`) || strings.Contains(rec.Body.String(), "@") {
		t.Fatalf("wire leaked allow: %s", rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"private":false`) {
		t.Fatal("public entry omitted private=false")
	}
}

func TestLinksAllowCopiesAndPersistence(t *testing.T) {
	f := newFixture(t)
	k := sample("shop")
	k.Allow = []string{"alice@github"}
	if err := f.r.Links.Put(k); err != nil {
		t.Fatal(err)
	}
	k.Allow[0] = "changed@example.com"
	got, _ := f.r.Links.Get("shop")
	if got.Allow[0] != "alice@github" {
		t.Fatal("Put retained caller slice")
	}
	got.Allow[0] = "changed@example.com"
	all := f.r.Links.All()
	if all[0].Allow[0] != "alice@github" {
		t.Fatal("Get exposed store slice")
	}
	all[0].Allow[0] = "changed@example.com"
	got, _ = f.r.Links.Get("shop")
	if got.Allow[0] != "alice@github" {
		t.Fatal("All exposed store slice")
	}
	again, err := OpenLinks(f.linksPath)
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := again.Get("shop")
	if !reflect.DeepEqual(got, saved) {
		t.Fatalf("disk = %+v, memory = %+v", saved, got)
	}
}

func TestAllowForConcurrentReads(t *testing.T) {
	f := newFixture(t)
	k := sample("shop")
	k.Allow = []string{"alice@github"}
	if err := f.r.Links.Put(k); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				got := f.r.AllowFor("shop." + testDomain)
				if len(got) != 1 || got[0] != "alice@github" {
					t.Errorf("allow = %v", got)
					return
				}
				got[0] = "changed@example.com"
			}
		}()
	}
	for range 20 {
		if err := f.r.Links.Put(k); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
}

func TestSocketOwnerForSharedPath(t *testing.T) {
	for _, names := range [][2]string{{"zzz", "copy"}, {"copy", "zzz"}} {
		t.Run(names[0], func(t *testing.T) {
			f := newFixture(t)
			path := DefaultSocketsDir + "/shop.sock"
			for i, name := range names {
				link := sample(name)
				link.Kind, link.Port, link.Socket = KindSocket, 0, path
				link.OwnerUID = uint32(1001 + i)
				if i == 1 {
					link.Allow = []string{"bob@example.com"}
				}
				if err := f.r.Links.Put(link); err != nil {
					t.Fatal(err)
				}
			}

			for i, name := range names {
				for _, host := range []string{name + "." + testDomain, strings.ToUpper(name + "." + testDomain), name + "." + testDomain + ".", name + "." + testDomain + ":443", strings.ToUpper(name+"."+testDomain) + ".:443"} {
					gotPath, uid, ok := f.r.SocketOwnerFor(host)
					if !ok || gotPath != path || uid != uint32(1001+i) {
						t.Fatalf("SocketOwnerFor(%q) = %q, %d, %v", host, gotPath, uid, ok)
					}
					allow := f.r.AllowFor(host)
					if i == 0 && allow != nil || i == 1 && !equal(allow, []string{"bob@example.com"}) {
						t.Fatalf("AllowFor(%q) = %v", host, allow)
					}
				}
			}
			link := sample("live")
			link.Socket = path
			if err := f.r.Links.Put(link); err != nil {
				t.Fatal(err)
			}
			for _, host := range []string{"live." + testDomain, "missing." + testDomain, "zzz.other.example.com", "copy." + testDomain + ".evil", "nested.copy." + testDomain, "copy", testDomain, "copy." + testDomain + ":443:444"} {
				gotPath, uid, ok := f.r.SocketOwnerFor(host)
				if ok || gotPath != "" || uid != 0 {
					t.Fatalf("SocketOwnerFor(%q) = %q, %d, %v; want no socket", host, gotPath, uid, ok)
				}
			}
			f.r.Domain = strings.ToUpper(testDomain) + "."
			if gotPath, uid, ok := f.r.SocketOwnerFor(names[1] + "." + testDomain); !ok || gotPath != path || uid != 1002 {
				t.Fatalf("configured domain match = %q, %d, %v", gotPath, uid, ok)
			}
		})
	}
}
