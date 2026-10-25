//go:build linux && rootrunner

package host

import (
	"crypto/ed25519"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
)

func lifecycleArmGuard(t *testing.T, store release.Store, key ed25519.PrivateKey, actor hostbox.Actor, pointer release.SystemPointer, resume bool) {
	t.Helper()
	endpoint := activationS3Fixture(t, store)
	env := []string{"PLAN14_LIFECYCLE_GUARD=1", "CARLOS_DEPLOYMENT_BUCKET=" + actor.ControlBucket, "CARLOS_S3_ENDPOINT=" + endpoint, "AWS_REGION=eu-west-1", "AWS_DEFAULT_REGION=eu-west-1"}
	for _, name := range []string{"CARLOS_RELEASE_PUBKEY", "CARLOS_DATA_DIR", "CARLOS_OPT_DIR", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_EC2_METADATA_DISABLED", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		env = append(env, name+"="+os.Getenv(name))
	}
	lifecycleCheck(t, "guard environment", os.WriteFile("/etc/carlos/host.env", []byte(strings.Join(env, "\n")+"\n"), 0600))
	for _, unit := range []string{"carlos-edge.service", "carlos-system-update.service", "carlos-system-recover.service"} {
		path := "/etc/systemd/system/" + unit + ".d"
		if !resume {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("pre-existing guard drop-in", path, err)
			}
		}
		t.Cleanup(func() {
			if os.Getenv("PLAN14_LIFECYCLE_PHASE") != "1" || t.Failed() {
				os.RemoveAll(path)
			}
			exec.Command("systemctl", "daemon-reload").Run()
		})
	}
	if !resume {
		floor, err := json.Marshal(hostfloor.Floor{Min: 1, MinRelease: "v2.0.0"})
		lifecycleCheck(t, "guard floor", err)
		auth, err := release.SignRootEnvelope(release.RootSigner(key), hostfloor.Authorization{Schema: 1, Purpose: "moves-protocol", DeploymentBucket: actor.ControlBucket, Key: hostfloor.Key, SHA256: hostfloor.Digest(floor)})
		lifecycleCheck(t, "guard authorization", err)
		policy, err := json.Marshal(hostfloor.Policy{Schema: 1, DeploymentBucket: actor.ControlBucket, Mode: "armed", Floor: floor, Authorization: auth})
		lifecycleCheck(t, "guard policy", err)
		identity, err := release.SignRootEnvelope(release.RootSigner(key), pointer)
		lifecycleCheck(t, "guard signed identity", err)
		enrollment, err := json.Marshal(hostfloor.Enrollment{Box: actor.Box, Enrollment: actor.Enrollment, InstanceID: actor.Cloud.InstanceID})
		lifecycleCheck(t, "guard enrollment", err)
		for name, raw := range map[string][]byte{"policy": policy, "identity": identity, "enrollment": enrollment} {
			lifecycleCheck(t, "guard input", os.WriteFile("/etc/carlos/"+name+".json", raw, 0600))
		}
		cmd := exec.Command("/opt/carlos/carlos", "system", "guard-arm", "--policy", "/etc/carlos/policy.json", "--identity", "/etc/carlos/identity.json", "--enrollment", "/etc/carlos/enrollment.json")
		cmd.Env = append(env, "PATH=/usr/sbin:/usr/bin:/sbin:/bin")
		out, err := cmd.CombinedOutput()
		lifecycleCheck(t, "real guard-arm: "+string(out), err)
	}
	raw, err := os.ReadFile("/etc/systemd/system/carlos-edge.service.d/90-host-floor.conf")
	lifecycleCheck(t, "guard drop-in", err)
	if string(raw) != "[Unit]\nRequires=carlos-system-recover.service\nAfter=carlos-system-recover.service\n[Service]\nExecStart=\nExecStart=/opt/carlos/system/guard/carlos system guard-exec edge\n" {
		t.Fatal("edge does not retain guard-arm drop-in", string(raw))
	}
	guard, err := os.Stat("/opt/carlos/system/guard/carlos")
	lifecycleCheck(t, "guard inode", err)
	current, err := os.Stat("/opt/carlos/carlos")
	lifecycleCheck(t, "current inode", err)
	if os.SameFile(guard, current) {
		t.Fatal("guard must be an independent copy")
	}
}

// activationS3Fixture serves s as a minimal S3 endpoint for the real
// carlos binary. Moved here from the deleted activation root-runner test.
func activationS3Fixture(t *testing.T, s release.Store) string {
	t.Helper()
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		fail := func(code int, name string) {
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(code)
			fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", name)
		}
		switch r.Method {
		case "GET", "HEAD":
			if key == "" {
				prefix := r.URL.Query().Get("prefix")
				keys, e := s.List(r.Context(), prefix)
				if e != nil {
					fail(500, "InternalError")
					return
				}
				type item struct{ Key string }
				type common struct{ Prefix string }
				result := struct {
					XMLName        xml.Name `xml:"ListBucketResult"`
					IsTruncated    bool
					Contents       []item
					CommonPrefixes []common
				}{}
				seen := map[string]bool{}
				for _, k := range keys {
					if delim := r.URL.Query().Get("delimiter"); delim != "" {
						rest := strings.TrimPrefix(k, prefix)
						if at := strings.Index(rest, delim); at >= 0 {
							p := prefix + rest[:at+len(delim)]
							if !seen[p] {
								result.CommonPrefixes = append(result.CommonPrefixes, common{p})
								seen[p] = true
							}
							continue
						}
					}
					result.Contents = append(result.Contents, item{k})
				}
				w.Header().Set("Content-Type", "application/xml")
				xml.NewEncoder(w).Encode(result)
				return
			}
			raw, tag, e := s.Get(r.Context(), key)
			if e != nil {
				fail(404, "NoSuchKey")
				return
			}
			w.Header().Set("ETag", `"`+tag+`"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(raw)))
			if r.Method == "GET" {
				w.Write(raw)
			}
		case "PUT":
			raw, e := io.ReadAll(r.Body)
			if e != nil {
				fail(400, "IncompleteBody")
				return
			}
			_, old, e := s.Get(r.Context(), key)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				fail(500, "InternalError")
				return
			}
			before := strings.Trim(r.Header.Get("If-Match"), `"`)
			if r.Header.Get("If-None-Match") == "*" && old != "" || before != "" && before != old {
				fail(412, "PreconditionFailed")
				return
			}
			tag, e := s.Put(r.Context(), key, raw, old)
			if e != nil {
				fail(412, "PreconditionFailed")
				return
			}
			w.Header().Set("ETag", `"`+tag+`"`)
		case "DELETE":
			if e := s.Delete(r.Context(), key); e != nil && !errors.Is(e, os.ErrNotExist) {
				fail(500, "InternalError")
				return
			}
			w.WriteHeader(204)
		default:
			fail(400, "InvalidRequest")
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}
