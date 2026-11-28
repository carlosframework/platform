package pusher

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/pushsubmit"
)

// ConfDir is the pusher's key directory (design §5): 0750
// root:carlos-pusher, which uid carlos cannot traverse.
const ConfDir = "/etc/carlos-pusher"

// ConfName is the grant file in ConfDir. Its existence arms the box
// (carlos-pusher-arm.path), so the operator writes it after the key.
const ConfName = "apns.conf"

// pusherGroup is the group the key and grant files must carry.
const pusherGroup = "carlos-pusher"

// The grant file's bounds (plan Task 2).
const (
	maxKeys     = 16
	maxGrants   = 1000
	maxConfSize = 256 << 10
	maxKeySize  = 16 << 10
)

// idRe is an Apple key ID or team ID: ten uppercase letters and digits.
var idRe = regexp.MustCompile(`^[A-Z0-9]{10}$`)

// Key is one armed APNs auth key: the .p8 named by a key line, and the
// environment and topics (bundle IDs) the line gives it.
type Key struct {
	ID     string
	Team   string
	Env    string
	Topics []string // sorted

	priv   *ecdsa.PrivateKey
	digest [sha256.Size]byte // of the .p8's bytes
}

// identity is the key's signing identity (plan Task 2): key ID, team ID
// and the .p8's bytes. A provider token stays with it across reloads.
type identity struct {
	id, team string
	digest   [sha256.Size]byte
}

func (k *Key) identity() identity { return identity{k.ID, k.Team, k.digest} }

// carries reports whether the key's line names bundle.
func (k *Key) carries(bundle string) bool {
	i := sort.SearchStrings(k.Topics, bundle)
	return i < len(k.Topics) && k.Topics[i] == bundle
}

// Grant is one grant line: (Account, App) may push to Topic, a bundle ID,
// and so to its Live Activity topic too.
type Grant struct {
	Account, App, Topic string
}

// Conf is the loaded grant file and its keys.
type Conf struct {
	Keys   []*Key
	Grants []Grant

	granted map[Grant]bool
}

// Granted reports whether (acct, app) may push to bundle.
func (c *Conf) Granted(acct, app, bundle string) bool {
	return c != nil && c.granted[Grant{acct, app, bundle}]
}

// KeyFor is the one key whose environment is env and whose topics include
// bundle (design decision 9). LoadConf refuses a file where two would be.
func (c *Conf) KeyFor(env, bundle string) (*Key, bool) {
	if c == nil {
		return nil, false
	}
	for _, k := range c.Keys {
		if k.Env == env && k.carries(bundle) {
			return k, true
		}
	}
	return nil, false
}

// ownerCheck refuses a file not owned by root and group carlos-pusher. A
// test seam: tests cannot chown to root.
var ownerCheck = rootAndPusherGroup

func rootAndPusherGroup(fi os.FileInfo) error {
	uid, gid, ok := fileOwner(fi)
	if !ok {
		return errors.New("cannot read the file's owner on this system")
	}
	g, err := user.LookupGroup(pusherGroup)
	if err != nil {
		return fmt.Errorf("group %s: %w", pusherGroup, err)
	}
	want, err := strconv.Atoi(g.Gid)
	if err != nil {
		return fmt.Errorf("group %s gid %q: %w", pusherGroup, g.Gid, err)
	}
	if uid != 0 || gid != want {
		return fmt.Errorf("owned by %d:%d, want root:%s (0:%d)", uid, gid, pusherGroup, want)
	}
	return nil
}

// readGuarded reads path, refusing anything that is not a regular file of
// mode 0640 owned by root:carlos-pusher, or that is larger than limit. It
// returns the FileInfo it checked, which is what ConfWatch compares.
func readGuarded(path string, limit int64) ([]byte, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o640 {
		return nil, nil, fmt.Errorf("%s: mode %v, want a regular file 0640", path, fi.Mode())
	}
	if err := ownerCheck(fi); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) > limit {
		return nil, nil, fmt.Errorf("%s: larger than %d bytes", path, limit)
	}
	return b, fi, nil
}

// LoadConf reads dir's grant file and every .p8 its key lines name. The
// whole file is refused on any line it cannot read (design §5). No error
// carries a file's contents beyond a line number and a field's name: the
// .p8 is never quoted, and neither is a line of the grant file.
func LoadConf(dir string) (*Conf, error) {
	c, _, err := loadConf(dir)
	return c, err
}

// seenFile is one file a load read, and what it looked like then.
type seenFile struct {
	path string
	fi   os.FileInfo
}

// loadConf is LoadConf, and every file it read.
func loadConf(dir string) (*Conf, []seenFile, error) {
	confPath := filepath.Join(dir, ConfName)
	raw, fi, err := readGuarded(confPath, maxConfSize)
	if err != nil {
		return nil, nil, err
	}
	seen := []seenFile{{confPath, fi}}
	c := &Conf{granted: map[Grant]bool{}}
	keyIDs := map[string]bool{}
	cover := map[[2]string]string{} // (env, topic) -> key ID
	type pending struct {
		g Grant
		n int
	}
	var grants []pending
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		where := fmt.Sprintf("%s:%d", ConfName, n)
		switch f[0] {
		case "key":
			if len(f) < 5 {
				return nil, nil, fmt.Errorf("%s: want \"key <key-id> <team-id> <environment> <topic> [<topic> ...]\"", where)
			}
			if len(c.Keys) == maxKeys {
				return nil, nil, fmt.Errorf("%s: more than %d keys", where, maxKeys)
			}
			k := &Key{ID: f[1], Team: f[2], Env: f[3]}
			switch {
			case !idRe.MatchString(k.ID):
				return nil, nil, fmt.Errorf("%s: the key ID is not ten uppercase letters and digits", where)
			case keyIDs[k.ID]:
				return nil, nil, fmt.Errorf("%s: key %s is named twice", where, k.ID)
			case !idRe.MatchString(k.Team):
				return nil, nil, fmt.Errorf("%s: the team ID is not ten uppercase letters and digits", where)
			case k.Env != pushsubmit.EnvProduction && k.Env != pushsubmit.EnvDevelopment:
				return nil, nil, fmt.Errorf("%s: the environment is not production or development", where)
			}
			topics := map[string]bool{}
			for i, t := range f[4:] {
				if !pushsubmit.ValidBundle(t) {
					return nil, nil, fmt.Errorf("%s: topic %d is not a bundle ID", where, i+1)
				}
				if topics[t] {
					return nil, nil, fmt.Errorf("%s: topic %d is named twice", where, i+1)
				}
				topics[t] = true
				k.Topics = append(k.Topics, t)
			}
			sort.Strings(k.Topics)
			for _, t := range k.Topics {
				if other, dup := cover[[2]string{k.Env, t}]; dup {
					return nil, nil, fmt.Errorf("%s: keys %s and %s both cover %s in %s", where, other, k.ID, t, k.Env)
				}
				cover[[2]string{k.Env, t}] = k.ID
			}
			kf, err := loadP8(dir, k)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", where, err)
			}
			seen = append(seen, kf)
			keyIDs[k.ID] = true
			c.Keys = append(c.Keys, k)
		case "grant":
			if len(f) != 3 {
				return nil, nil, fmt.Errorf("%s: want \"grant <account>/<app> <topic>\"", where)
			}
			if len(grants) == maxGrants {
				return nil, nil, fmt.Errorf("%s: more than %d grants", where, maxGrants)
			}
			acct, app, ok := strings.Cut(f[1], "/")
			switch {
			case !ok || !controlname.ValidAccount(acct):
				return nil, nil, fmt.Errorf("%s: the account is not an account ID", where)
			case !controlname.ValidApp(app):
				return nil, nil, fmt.Errorf("%s: the app is not an app name", where)
			case !pushsubmit.ValidBundle(f[2]):
				return nil, nil, fmt.Errorf("%s: the topic is not a bundle ID", where)
			}
			grants = append(grants, pending{Grant{acct, app, f[2]}, n})
		default:
			return nil, nil, fmt.Errorf("%s: a line is key, grant, a # comment or blank", where)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", ConfName, err)
	}
	if len(c.Keys) == 0 {
		return nil, nil, fmt.Errorf("%s: no key line", ConfName)
	}
	// A grant may name only a topic some key carries, in any environment.
	for _, p := range grants {
		carried := false
		for _, k := range c.Keys {
			if k.carries(p.g.Topic) {
				carried = true
				break
			}
		}
		if !carried {
			return nil, nil, fmt.Errorf("%s:%d: no key line carries the grant's topic", ConfName, p.n)
		}
		c.Grants = append(c.Grants, p.g)
		c.granted[p.g] = true
	}
	return c, seen, nil
}

// loadP8 reads AuthKey_<ID>.p8 beside the grant file into k: a PEM
// "PRIVATE KEY" block holding a PKCS #8 P-256 key, as Apple ships it.
// Its errors never quote the file.
func loadP8(dir string, k *Key) (seenFile, error) {
	name := "AuthKey_" + k.ID + ".p8"
	path := filepath.Join(dir, name)
	raw, fi, err := readGuarded(path, maxKeySize)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return seenFile{}, fmt.Errorf("key %s has no %s", k.ID, name)
		}
		return seenFile{}, err
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		return seenFile{}, fmt.Errorf("%s is not a PEM PRIVATE KEY", name)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return seenFile{}, fmt.Errorf("%s is not a PKCS #8 key", name)
	}
	priv, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || priv.Curve != elliptic.P256() {
		return seenFile{}, fmt.Errorf("%s is not a P-256 key", name)
	}
	k.priv = priv
	k.digest = sha256.Sum256(raw)
	return seenFile{path, fi}, nil
}

// String names the key without its secret, for logs.
func (k *Key) String() string { return k.ID + "/" + k.Env }
