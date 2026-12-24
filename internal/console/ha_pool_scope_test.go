package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestHAPoolConfig(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		valid       bool
	}{
		{"absent", "", true},
		{"named", `,"ha_pools":["ha","other"]`, true},
		{"empty", `,"ha_pools":[]`, false},
		{"duplicate", `,"ha_pools":["ha","ha"]`, false},
		{"shared", `,"ha_pools":[""]`, false},
		{"shared-token", `,"ha_pools":["@shared"]`, false},
		{"bad-name", `,"ha_pools":["HA"]`, false},
		{"long-name", `,"ha_pools":["abcdefghijklmnopq"]`, false},
		{"string", `,"ha_pools":"ha"`, false},
		{"object", `,"ha_pools":{}`, false},
		{"number", `,"ha_pools":[1]`, false},
		{"null", `,"ha_pools":null`, false},
		{"case", `,"HA_POOLS":["ha"]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(haTestConfig, `"aws_region":"eu-west-1"`, `"aws_region":"eu-west-1"`+tc.field, 1)
			_, err := parseHACapacityConfig(raw, []string{"ie"}, "ie")
			if (err == nil) != tc.valid {
				t.Fatalf("parse = %v; valid=%v", err, tc.valid)
			}
		})
	}
}

func TestHAPoolCreatePredicate(t *testing.T) {
	raw := strings.ReplaceAll(haTestConfig, `"de"`, `"us"`)
	raw = strings.Replace(raw, `"aws_region":"eu-central-1"`, `"ha_pools":["ha"],"aws_region":"eu-central-1"`, 1)
	for _, invalid := range []bool{false, true} {
		config := raw
		if invalid {
			config = ""
		}
		fx := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(c *Config) {
			c.HomeRegion = "ie"
			c.HARegions = []string{"ie", "us"}
			c.HACapacityConfig = config
		}})
		if fx.srv.haScopeInvalid != invalid {
			t.Fatalf("scope invalid = %v", fx.srv.haScopeInvalid)
		}
		for _, tc := range []struct {
			region, pool string
			want         bool
		}{
			{"", "", true}, {"ie", "other", true}, {"us", "ha", true},
			{"us", "", invalid}, {"us", "other", invalid}, {"uk", "ha", false},
		} {
			if got := fx.srv.haCreate(tc.region, tc.pool); got != tc.want {
				t.Errorf("haCreate(%q,%q) = %v", tc.region, tc.pool, got)
			}
		}
	}
}

func haPoolRaw(region string, scoped bool) string {
	scope := ""
	if scoped {
		scope = `,"ha_pools":["ha"]`
	}
	ie, us := "", ""
	if region == "ie" {
		ie = scope
	} else {
		us = scope
	}
	return fmt.Sprintf(`{"v":1,"regions":{"ie":{"aws_region":"eu-west-1","data_bucket":"ie-config-data","data_bucket_region":"eu-west-1"%s},"us":{"aws_region":"us-east-1","data_bucket":"us-config-data","data_bucket_region":"us-east-1"%s}},"fixed_boxes":{"leo":{"region_code":%q,"instance_id":"i-0123456789abcdef0"},"mismatch":{"region_code":%q,"instance_id":"i-0123456789abcdef1"}}}`, ie, us, region, region)
}

type haPoolWorld struct {
	*consoleFixture
	token, region, aws, bucket string
	control, home, data        *haCreateStore
	evidence                   release.Store
	observer                   *haObserver
	signer                     *boxidtest.Signer
}

func haPoolWorldNew(t *testing.T, region, pool string, tweak func(*Config)) *haPoolWorld {
	t.Helper()
	var root string
	var deployment release.Store
	home := &haCreateStore{Store: release.NewDirStore(t.TempDir())}
	data := &haCreateStore{Store: release.NewDirStore(t.TempDir())}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{
		Tweak: func(c *Config) {
			deployment = c.Releases
			ds := deployment.(*deletableStore)
			root = ds.root
			ds.Store.(*release.DirStore).EnableChangeIndex()
			keys, err := deployment.List(context.Background(), "")
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range keys {
				if strings.HasPrefix(key, "control/edges/") || strings.HasPrefix(key, "control/boxes/") || strings.HasPrefix(key, "status/boxes/") {
					if err := deployment.Delete(context.Background(), key); err != nil {
						t.Fatal(err)
					}
				}
			}
			c.HomeRegion = "ie"
			c.HARegions = []string{region}
			c.HACapacityConfig = haPoolRaw(region, true)
			c.HACapacityDirectory = root
			c.HibernateBucket, c.HibernatePrefix = "home-data-a", "custom"
			c.SeedData = home
			c.HADataStores = map[string]release.Store{region: data}
			c.SecretsPub = testKeyPub
			// The world's account may use the restricted pool "ha"
			// (hapool.go: an empty list is nobody). A tweak that sets the
			// list to nil exercises the gate.
			c.HAPoolAccounts = []string{"bab"}
			if tweak != nil {
				tweak(c)
			}
		},
	})
	if _, err := fx.st.CreateAppIn(OpsAccountID, "titogo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	m := titoManifest()
	m.Pool, m.Regions = pool, nil
	enableInstances(t, fx, "titogo", m)
	sm := titoSidecarManifest()
	sm.Pool, sm.Regions = pool, nil
	enableSidecars(t, fx, "titogo", sm)
	w := &haPoolWorld{consoleFixture: fx, token: cliToken(t, fx, "alice@keymail.dev", "pool-scope"), region: region, aws: "us-east-1", bucket: "us-config-data", home: home, data: data, evidence: deployment, signer: boxidtest.NewSigner(t)}
	if region == "ie" {
		w.aws, w.bucket = "eu-west-1", "ie-config-data"
	}
	for i, ref := range []string{"leo", "mismatch"} {
		id := fmt.Sprintf("i-0123456789abcdef%d", i)
		record, _ := w.signer.Record(t, ref, moveTestAccount, w.aws, id)
		if err := boxid.Publish(context.Background(), deployment, record); err != nil {
			t.Fatal(err)
		}
		haPut(t, deployment, "status/boxes/"+ref+".json", []byte(fmt.Sprintf(`{"label":%q,"generated_at":%q,"metrics":{"instance_id":%q}}`, ref, time.Now().UTC().Format(time.RFC3339Nano), id)))
	}
	w.edge(t, "leo", nil)
	config, _ := parseHACapacityConfig(fx.srv.cfg.HACapacityConfig, fx.srv.cfg.HARegions, fx.srv.cfg.HomeRegion)
	w.observer = newHAObserver(config, newHACapacityStore(deployment.(*deletableStore).Store, root), boxid.Verifier{Account: moveTestAccount, Certs: w.signer.Certs()}, testKeyFP)
	w.refresh()
	if config != nil {
		obs := w.observer.current.Load()
		if obs.Decide(region, "ha", time.Now()).Kind != HACapacityAllow {
			t.Fatalf("fixture capacity: unavailable=%q blockers=%+v", obs.unavailable, obs.CreateBlockers(region, "ha", time.Now()))
		}
	}
	fx.srv.haCapacity.Store(w.observer)
	fx.srv.LoadRegionNames(context.Background())
	fx.srv.dbReplica = rootReplica(func(context.Context, string) (replicaReader, error) {
		t.Error("scoped proof opened the home LTX reader")
		return nil, errors.New("unexpected home read")
	})
	w.track()
	return w
}

// legacyAdmitted makes the hostname history active over the world's region
// as it is now, so a legacy (non-HA, unpooled) control create there passes
// the shared data-transfer rule (H3-M6): the region is out of the home
// console's sight.
func (w *haPoolWorld) legacyAdmitted(t *testing.T) {
	t.Helper()
	forceHostsState(t, w.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:" + w.region}})
}

func (w *haPoolWorld) edge(t *testing.T, ref string, edit func(map[string]any)) {
	t.Helper()
	body := haEdit(t, haGolden(t), func(m map[string]any) {
		m["box"], m["box_id"] = ref, ref
		m["placement"] = w.region
		if w.region == "ie" {
			m["placement"] = ""
		}
		m["region"], m["data_bucket"], m["data_bucket_region"] = w.aws, w.bucket, w.aws
		m["generation"] = time.Now().UTC().Format(time.RFC3339Nano)
		m["secrets_key_fp"] = testKeyFP
		m["named_pools"], m["served_pools"] = []string{"ha", "other"}, []string{"", "ha", "other"}
		m["serves_shared_pool"] = true
		if edit != nil {
			edit(m)
		}
	})
	haPut(t, w.evidence, "control/edges/"+ref+".json", body)
}
func (w *haPoolWorld) refresh() {
	w.observer.current.Store(w.observer.observe(context.Background(), time.Now()))
}
func (w *haPoolWorld) track() {
	w.control = &haCreateStore{Store: w.evidence}
	w.srv.cfg.Releases = w.control
}
func (w *haPoolWorld) post(t *testing.T, sidecar bool, body string) (int, http.Header, string) {
	t.Helper()
	url := instancesURL(w.consoleFixture, "bab", "titogo")
	if sidecar {
		url = sidecarsURL(w.consoleFixture, "bab", "titogo")
	}
	return rawReq(t, http.MethodPost, url, w.token, body)
}
func (w *haPoolWorld) body(sidecar bool) string {
	if sidecar {
		return fmt.Sprintf(`{"name":"bot","region":%q}`, w.region)
	}
	return fmt.Sprintf(`{"host":"acme.go.tito.io","region":%q}`, w.region)
}
func (w *haPoolWorld) noWrites(t *testing.T) {
	t.Helper()
	haCreateNoWrites(t, w.control, w.data)
	if writes, pages := w.home.counts(); writes != 0 || len(pages) != 0 {
		t.Fatalf("home store touched: %d %v", writes, pages)
	}
}

func TestHAPoolScopedBirth(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		t.Run(fmt.Sprint(sidecar), func(t *testing.T) {
			w := haPoolWorldNew(t, "us", "ha", nil)
			code, _, out := w.post(t, sidecar, w.body(sidecar))
			if code != 201 {
				t.Fatalf("create = %d %s", code, out)
			}
			host := "acme.go.tito.io"
			if sidecar {
				rec, err := provision.GetSidecarRecord(context.Background(), w.evidence, "bab", "titogo", "bot")
				if err != nil || !rec.HA || rec.Region != "us" || rec.Pool != "ha" {
					t.Fatalf("record=%+v err=%v", rec, err)
				}
				host = rec.Host
			} else {
				rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "titogo", host)
				if err != nil || !rec.HA || rec.Region != "us" || rec.Pool != "ha" {
					t.Fatalf("record=%+v err=%v", rec, err)
				}
			}
			_, pages := w.data.counts()
			want := []string{"custom/" + host + "/||1", "moves/" + host + "/||1", fmt.Sprintf("moves/@offline/%s/||%d", host, offlineStagingPage)}
			if !reflect.DeepEqual(pages, want) {
				t.Fatalf("LISTs=%v want=%v", pages, want)
			}
			if writes, pages := w.home.counts(); writes != 0 || len(pages) != 0 {
				t.Fatalf("home accessed: %d %v", writes, pages)
			}
		})
	}
}

func TestHAPoolProofRefusals(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		for _, mode := range []string{"instance-leftover", "moves-leftover", "offline-leftover", "missing-activator", "missing-store", "unbounded-store", "list-error", "home-bucket-b"} {
			t.Run(fmt.Sprintf("%t/%s", sidecar, mode), func(t *testing.T) {
				region := "us"
				if mode == "home-bucket-b" {
					region = "ie"
				}
				w := haPoolWorldNew(t, region, "ha", func(c *Config) {
					switch mode {
					case "missing-activator":
						c.HibernateBucket = ""
					case "missing-store":
						c.HADataStores = nil
					case "unbounded-store":
						c.HADataStores[region] = struct{ release.Store }{c.HADataStores[region]}
					}
				})
				host := "acme.go.tito.io"
				if sidecar {
					host = botHost
				}
				status := 503
				class := "files"
				switch mode {
				case "instance-leftover", "home-bucket-b":
					haPut(t, w.data.Store, "custom/"+host+"/files/0/manifest", []byte("old"))
					status = 409
				case "moves-leftover":
					haPut(t, w.data.Store, "moves/"+host+"/anything", []byte("old"))
					status = 409
					class = "replica"
				case "offline-leftover":
					haPut(t, w.data.Store, "moves/@offline/"+host+"/mv_x/replica/0000/x.ltx", []byte("old"))
					status = 409
					class = "replica"
				case "list-error":
					w.data.pageErr = errors.New("secret-bucket failed")
				}
				before := bucketState(t, w.evidence)
				code, hdr, out := w.post(t, sidecar, w.body(sidecar))
				if code != status {
					t.Fatalf("create=%d %s want=%d", code, out, status)
				}
				if status == 409 && !strings.Contains(errorText(out), "still holds "+class) {
					t.Fatal(out)
				}
				if status == 503 && hdr.Get("Retry-After") != "60" {
					t.Fatalf("Retry-After=%q", hdr.Get("Retry-After"))
				}
				if strings.Contains(out, "secret-bucket") || strings.Contains(out, w.bucket) {
					t.Fatalf("private bucket in %s", out)
				}
				w.noWrites(t)
				if !reflect.DeepEqual(before, bucketState(t, w.evidence)) {
					t.Fatal("control bucket changed")
				}
				if mode == "missing-activator" {
					if _, pages := w.data.counts(); len(pages) != 0 {
						t.Fatalf("LIST without activator: %v", pages)
					}
				}
			})
		}
	}
}

func TestHAPoolInvalidConfig(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		for _, pool := range []string{"ha", ""} {
			for _, raw := range []string{"", `{"v":1}`} {
				t.Run(fmt.Sprintf("%t/%s/%s", sidecar, pool, raw), func(t *testing.T) {
					w := haPoolWorldNew(t, "us", pool, func(c *Config) { c.HACapacityConfig = raw })
					code, hdr, out := w.post(t, sidecar, w.body(sidecar))
					want := fmt.Sprintf(haCapacityUnknownRefusal, w.srv.offlinePlace("us"))
					if code != 503 || errorText(out) != want || hdr.Get("Retry-After") != "60" {
						t.Fatalf("invalid config=%d %v %s", code, hdr, out)
					}
					w.noWrites(t)
					if _, pages := w.data.counts(); len(pages) != 0 {
						t.Fatalf("invalid config listed %v", pages)
					}
				})
			}
		}
	}
}

func TestHAPoolDuplicateBeforeInvalidConfig(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		for _, region := range []string{"us", "ie"} {
			t.Run(fmt.Sprintf("%t/%s", sidecar, region), func(t *testing.T) {
				w := haPoolWorldNew(t, region, "ha", nil)
				if code, _, out := w.post(t, sidecar, w.body(sidecar)); code != 201 {
					t.Fatalf("setup=%d %s", code, out)
				}
				cfg := w.srv.cfg
				cfg.HACapacityConfig = "invalid"
				srv, err := NewServer(cfg, w.st)
				if err != nil {
					t.Fatal(err)
				}
				before := bucketState(t, w.evidence)
				w.track()
				srv.cfg.Releases = w.control
				req := httptest.NewRequest(http.MethodPost, "/api/cli/apps/bab/titogo/instances", strings.NewReader(w.body(sidecar)))
				if sidecar {
					req = httptest.NewRequest(http.MethodPost, "/api/cli/apps/bab/titogo/sidecars", strings.NewReader(w.body(sidecar)))
				}
				req.Header.Set("Authorization", "Bearer "+w.token)
				req.Header.Set("Content-Type", "application/json")
				rr := httptest.NewRecorder()
				srv.ServeHTTP(rr, req)
				if rr.Code != 409 || !strings.Contains(rr.Body.String(), "already exists") {
					t.Fatalf("duplicate=%d %s", rr.Code, rr.Body)
				}
				if writes, _ := w.control.counts(); writes != 0 {
					t.Fatal("duplicate wrote control")
				}
				if !reflect.DeepEqual(before, bucketState(t, w.evidence)) {
					t.Fatal("duplicate changed control")
				}
				if _, pages := w.data.counts(); len(pages) != 3 {
					t.Fatalf("duplicate listed: %v", pages)
				}
			})
		}
	}
}

func TestHAPoolLegacyMatchesDisabled(t *testing.T) {
	for _, pool := range []string{"", "other"} {
		for _, sidecar := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", pool, sidecar), func(t *testing.T) {
				var responses []map[string]any
				var records []map[string]any
				for _, enabled := range []bool{true, false} {
					w := haPoolWorldNew(t, "us", pool, func(c *Config) {
						if !enabled {
							c.HARegions = nil
						}
					})
					w.srv.haCapacity.Store(nil)
					w.legacyAdmitted(t)
					code, _, out := w.post(t, sidecar, w.body(sidecar))
					if code != 201 {
						t.Fatalf("legacy=%d %s", code, out)
					}
					var response map[string]any
					if err := json.Unmarshal([]byte(out), &response); err != nil {
						t.Fatal(err)
					}
					delete(response, "created_at")
					delete(response, "asset_gen")
					responses = append(responses, response)
					key := provision.RecordKey("bab", "titogo", "acme.go.tito.io")
					if sidecar {
						key = provision.SidecarRecordKey("bab", "titogo", "bot")
					}
					raw, _, err := w.evidence.Get(context.Background(), key)
					if err != nil {
						t.Fatal(err)
					}
					var rec map[string]any
					if err := json.Unmarshal(raw, &rec); err != nil {
						t.Fatal(err)
					}
					if rec["ha"] == true {
						t.Fatalf("legacy stamped %s", raw)
					}
					delete(rec, "created_at")
					delete(rec, "asset_gen")
					records = append(records, rec)
					if _, pages := w.data.counts(); len(pages) != 0 {
						t.Fatalf("legacy listed %v", pages)
					}
				}
				if !reflect.DeepEqual(responses[0], responses[1]) || !reflect.DeepEqual(records[0], records[1]) {
					t.Fatalf("legacy differs: responses=%v records=%v", responses, records)
				}
			})
		}
	}
}

func TestHAPoolShapeAndDevScope(t *testing.T) {
	no := false
	w := haPoolWorldNew(t, "us", "ha", nil)
	for _, pool := range []string{"ha", "", "other"} {
		ref := w.srv.haCreateShapeRefusal(provision.Record{Region: "us", Pool: pool, Hibernate: &no})
		if (ref != nil) != (pool == "ha") {
			t.Fatalf("pool %q shape=%+v", pool, ref)
		}
	}
	dev := haPoolWorldNew(t, "ie", "ha", func(c *Config) { c.HACapacityConfig = haPoolRaw("ie", false) })
	if ref := dev.srv.haCreateShapeRefusal(provision.Record{Pool: "ha", Hibernate: &no}); ref == nil || ref.Status != 400 {
		t.Fatalf("dev F1=%+v", ref)
	}
	code, _, out := dev.post(t, false, dev.body(false))
	want := fmt.Sprintf("high availability data creation is not available yet in %s. use the console's home region without a pool.", dev.srv.offlinePlace(""))
	if code != 409 || errorText(out) != want {
		t.Fatalf("dev F5=%d %s", code, out)
	}
	for _, pool := range []string{"ha", ""} {
		t.Run("sidecar-"+pool, func(t *testing.T) {
			w := haPoolWorldNew(t, "us", pool, nil)
			m := titoSidecarManifest()
			m.Pool, m.Regions, m.Hibernate = pool, nil, &no
			enableSidecars(t, w.consoleFixture, "titogo", m)
			if pool == "" {
				w.legacyAdmitted(t)
			}
			w.track()
			code, _, out := w.post(t, true, w.body(true))
			if pool == "ha" {
				if code != 400 || errorText(out) != "high availability sidecars must allow hibernation." {
					t.Fatalf("F1=%d %s", code, out)
				}
				w.noWrites(t)
			} else if code != 201 {
				t.Fatalf("legacy nonhibernating sidecar=%d %s", code, out)
			}
		})
	}
}

func TestHAPoolMixedStorage(t *testing.T) {
	for _, field := range []string{"data_bucket", "data_bucket_region"} {
		for _, stale := range []bool{false, true} {
			for _, remove := range []bool{false, true} {
				for _, sidecar := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/stale=%t/delete=%t/sidecar=%t", field, stale, remove, sidecar), func(t *testing.T) {
						w := haPoolWorldNew(t, "us", "ha", nil)
						w.edge(t, "mismatch", func(m map[string]any) {
							value := "other-data"
							if field == "data_bucket_region" {
								value = "eu-west-2"
							}
							m[field] = value
							if stale {
								m["generation"] = time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339Nano)
							}
						})
						w.refresh()
						obs, available := w.srv.HACapacity()
						if !available || obs.Decide("us", "ha", time.Now()).Kind != HACapacityAllow {
							t.Fatal("matching box must independently offer room")
						}
						before := bucketState(t, w.evidence)
						code, hdr, out := w.post(t, sidecar, w.body(sidecar))
						label := w.srv.offlinePlace("us")
						if label == "us" {
							t.Fatal("fixture did not load the region label")
						}
						want := fmt.Sprintf("%s has a box using different data storage: %s. Nothing was created. An operator must reconfigure or retire that box.", label, "mismatch")
						if code != 503 || hdr.Get("Retry-After") != "60" || errorText(out) != want {
							t.Fatalf("I-B10=%d %v %s", code, hdr, out)
						}
						w.noWrites(t)
						if !reflect.DeepEqual(before, bucketState(t, w.evidence)) {
							t.Fatal("I-B10 refusal wrote control")
						}
						m := titoManifest()
						m.Pool, m.Regions = "", nil
						enableInstances(t, w.consoleFixture, "titogo", m)
						w.legacyAdmitted(t)
						code, _, out = w.post(t, false, `{"host":"plain.go.tito.io","region":"us"}`)
						if code != 201 {
							t.Fatalf("plain create blocked by mixed storage=%d %s", code, out)
						}
						if remove {
							if err := w.evidence.Delete(context.Background(), "control/edges/mismatch.json"); err != nil {
								t.Fatal(err)
							}
						} else {
							w.edge(t, "mismatch", nil)
						}
						w.refresh()
						m.Pool = "ha"
						enableInstances(t, w.consoleFixture, "titogo", m)
						code, _, out = w.post(t, sidecar, w.body(sidecar))
						if code != 201 {
							t.Fatalf("repaired create=%d %s", code, out)
						}
					})
				}
			}
		}
	}
	t.Run("unscoped-home", func(t *testing.T) {
		w := haPoolWorldNew(t, "ie", "", func(c *Config) { c.HACapacityConfig = haPoolRaw("ie", false) })
		w.edge(t, "mismatch", func(m map[string]any) { m["data_bucket"] = "other-data" })
		w.refresh()
		root := t.TempDir()
		w.srv.dbReplica = rootReplica(func(_ context.Context, p string) (replicaReader, error) {
			return lsfile.NewReplicaClient(filepath.Join(root, p)), nil
		})
		code, _, out := w.post(t, false, w.body(false))
		if code != 201 {
			t.Fatalf("unscoped=%d %s", code, out)
		}
		if _, pages := w.data.counts(); len(pages) != 0 {
			t.Fatalf("unscoped used scoped store: %v", pages)
		}
	})
}

func TestHAPoolTransfersRemainRegional(t *testing.T) {
	for _, from := range []string{"ie", "us"} {
		t.Run(from, func(t *testing.T) {
			w := haPoolWorldNew(t, "us", "", nil)
			root := t.TempDir()
			w.srv.dbReplica = rootReplica(func(_ context.Context, p string) (replicaReader, error) {
				return lsfile.NewReplicaClient(filepath.Join(root, p)), nil
			})
			if err := w.st.SetOperator("alice@keymail.dev", true); err != nil {
				t.Fatal(err)
			}
			// A legacy create out of the console's region is admitted by the
			// shared data-transfer rule (H3-M6) only under an active history
			// that examined it.
			forceHostsState(t, w.srv, provision.HostsState{Mode: provision.HostsModeActive, Examined: []string{"region:ie", "region:us"}})
			code, _, out := w.post(t, false, fmt.Sprintf(`{"host":"acme.go.tito.io","region":%q}`, from))
			if code != 201 {
				t.Fatalf("legacy setup=%d %s", code, out)
			}
			rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "titogo", "acme.go.tito.io")
			if err != nil || rec.HA {
				t.Fatalf("not legacy: %+v %v", rec, err)
			}
			to := "us"
			if from == "us" {
				to = "ie"
			}
			w.track()
			before := bucketState(t, w.evidence)
			url := instancesURL(w.consoleFixture, "bab", "titogo") + "/acme.go.tito.io/move/offline"
			code, _, out = rawReq(t, http.MethodPost, url, w.token, fmt.Sprintf(`{"region":%q}`, to))
			if code != 409 || errorText(out) != haMoveSentence("us") {
				t.Fatalf("move=%d %s", code, out)
			}
			if writes, _ := w.control.counts(); writes != 0 {
				t.Fatal("move wrote control")
			}
			if !reflect.DeepEqual(before, bucketState(t, w.evidence)) {
				t.Fatal("move changed control")
			}
		})
	}
	t.Run("import", func(t *testing.T) {
		w := haPoolWorldNew(t, "us", "", nil)
		body := fmt.Sprintf(`{"host":"acme.go.tito.io","region":"us","import":{"sha256":%q,"bytes":10,"replaces":"127.0.0.1:8401"}}`, importSHA)
		code, _, out := w.post(t, false, body)
		if code != 409 || errorText(out) != haImportSentence("us") {
			t.Fatalf("import=%d %s", code, out)
		}
		w.noWrites(t)
	})
}

// TestHAPoolUnprovenStorage: a box whose edges file cannot be read or parsed
// (the observer marks both malformed), or whose placement is not a valid
// region, could be on any bucket, so scoped HA creates fail closed (Opus
// create-path review F1, F2). The HA gate leaves a plain create alone: shown
// here only on a console with no data bucket, since with one a plain create
// out of the console's region meets the shared data-transfer rule (H3-M6),
// which refuses it while this box's edges file does not read complete.
func TestHAPoolUnprovenStorage(t *testing.T) {
	for _, mode := range []string{"malformed", "bad-placement"} {
		t.Run(mode, func(t *testing.T) {
			w := haPoolWorldNew(t, "us", "ha", nil)
			if mode == "malformed" {
				haPut(t, w.evidence, "control/edges/mismatch.json", []byte(`{"v":`))
			} else {
				w.edge(t, "mismatch", func(m map[string]any) { m["placement"] = "US" })
			}
			w.refresh()
			code, hdr, out := w.post(t, false, w.body(false))
			want := fmt.Sprintf(haCapacityUnknownRefusal, w.srv.offlinePlace("us"))
			if code != 503 || hdr.Get("Retry-After") != "60" || errorText(out) != want {
				t.Fatalf("unproven=%d %v %s", code, hdr, out)
			}
			w.noWrites(t)
			m := titoManifest()
			m.Pool, m.Regions = "", nil
			enableInstances(t, w.consoleFixture, "titogo", m)
			// The plain control runs with no data bucket, which the shared
			// data-transfer rule (H3-M6) leaves to the box: an active history
			// would refuse it here, since the unproven box's edges file does
			// not read complete.
			bucket := w.srv.cfg.HibernateBucket
			w.srv.cfg.HibernateBucket = ""
			code, _, out = w.post(t, false, `{"host":"plain.go.tito.io","region":"us"}`)
			w.srv.cfg.HibernateBucket = bucket
			if code != 201 {
				t.Fatalf("plain create on a no-bucket console blocked by the HA gate=%d %s", code, out)
			}
		})
	}
}

func TestHAPoolMixedStorageSeededSimulation(t *testing.T) {
	w := haPoolWorldNew(t, "us", "ha", nil)
	golden := haGolden(t)
	admitted, refused := 0, 0
	for _, seed := range []int64{1, 10, 23, 2026, 591} {
		rng := rand.New(rand.NewSource(seed))
		for iteration := 0; iteration < 100; iteration++ {
			wantMixed, wantUnproven := false, false
			for i := 0; i < 4; i++ {
				placement := []string{"us", "", "uk"}[rng.Intn(3)]
				bucket := []string{w.bucket, "other-data", "", "bad/bucket"}[rng.Intn(4)]
				bucketRegion := []string{w.aws, "eu-west-2", "", "bad-region"}[rng.Intn(4)]
				malformed := rng.Intn(8) == 0
				if !malformed && placement == "us" && (bucket == "other-data" || bucketRegion == "eu-west-2") {
					wantMixed = true
				}
				if malformed {
					wantUnproven = true
				}
				body := haEdit(t, golden, func(m map[string]any) {
					m["placement"], m["data_bucket"], m["data_bucket_region"] = placement, bucket, bucketRegion
					m["named_pools"] = [][]string{{"ha"}, {"other"}, nil}[rng.Intn(3)]
					m["generation"] = time.Now().Add(-time.Duration(rng.Intn(48)) * time.Hour).UTC().Format(time.RFC3339Nano)
					if bucket == "" {
						delete(m, "data_bucket")
					}
					if bucketRegion == "" {
						delete(m, "data_bucket_region")
					}
				})
				if malformed {
					body = []byte(`{"v":`)
				}
				haPut(t, w.evidence, fmt.Sprintf("control/edges/random-%d.json", i), body)
			}
			w.refresh()
			ref := w.srv.requireHACreateCapacity(context.Background(), "us", "ha")
			if ref == nil {
				admitted++
				if wantMixed || wantUnproven {
					t.Fatalf("I-B10 seed=%d iteration=%d: admitted ha create with mismatched or unproven storage", seed, iteration)
				}
			} else {
				refused++
				if !(wantMixed || wantUnproven) || ref.Status != 503 || ref.haCapacityRetryAfter != 60 {
					t.Fatalf("seed=%d iteration=%d mixed=%v unproven=%v refusal=%+v", seed, iteration, wantMixed, wantUnproven, ref)
				}
			}
		}
	}
	if admitted == 0 || refused == 0 {
		t.Fatalf("simulation coverage: admitted=%d refused=%d", admitted, refused)
	}
}

func TestHAPoolRefusalsBeforeLifetimeAndStoreGrant(t *testing.T) {
	for _, lifetimes := range []bool{false, true} {
		for _, mode := range []string{"instance-leftover", "moves-leftover", "missing-store", "list-error", "mixed-storage"} {
			t.Run(fmt.Sprintf("lifetimes=%t/%s", lifetimes, mode), func(t *testing.T) {
				clock := useLifetimesClock(t)
				w := haPoolWorldNew(t, "us", "ha", func(c *Config) {
					if mode == "missing-store" {
						c.HADataStores = nil
					}
				})
				fake := objstore.NewMemProvisioner("us-east-1")
				w.srv.cfg.StoreProvisioner = fake
				w.srv.cfg.StoreDeployment = objstore.Deployment{Backend: "mem", Region: "us-east-1", BucketPrefix: "carlos-"}
				approveStoreAccount(t, w.consoleFixture, "operator@keymail.dev")
				m := titoManifest()
				m.Pool, m.Regions, m.PrivateStorage = "ha", nil, true
				enableInstances(t, w.consoleFixture, "titogo", m)
				if lifetimes {
					turnLifetimesOn(t, w.srv, clock)
				}
				status := 409
				switch mode {
				case "instance-leftover":
					haPut(t, w.data.Store, "custom/acme.go.tito.io/lock.json", []byte("old"))
				case "moves-leftover":
					haPut(t, w.data.Store, "moves/acme.go.tito.io/anything", []byte("old"))
				case "missing-store":
					status = 503
				case "list-error":
					status = 503
					w.data.pageErr = errors.New("secret-list-error")
				case "mixed-storage":
					status = 503
					w.edge(t, "mismatch", func(m map[string]any) { m["data_bucket"] = "other-data" })
					w.refresh()
				}
				w.track()
				before := bucketState(t, w.evidence)
				code, _, out := w.post(t, false, w.body(false))
				if code != status {
					t.Fatalf("private create=%d %s want %d", code, out, status)
				}
				if status == 409 && !strings.Contains(out, "still holds") {
					t.Fatal(out)
				}
				if mode == "mixed-storage" && !strings.Contains(out, "different data storage") {
					t.Fatal(out)
				}
				w.noWrites(t)
				if !reflect.DeepEqual(before, bucketState(t, w.evidence)) {
					t.Fatal("refusal changed record, lifetime, grant or index")
				}
				if len(fake.Buckets) != 0 || len(fake.Users) != 0 {
					t.Fatal("refusal provisioned storage")
				}
			})
		}
	}
}
