package devbox

// The registrar decides who owns a link name on a shared machine (devbox
// mode design §5.3-§5.5, #474). It answers HTTP on a Unix socket any local
// account can reach, and it knows a caller only by the uid the kernel
// reports for the socket's other end (SO_PEERCRED, stamped by ConnContext).
// Nothing a client sends can name another identity: no request field is a
// uid or an owner.
//
// It never returns prose. A refusal is JSON {"code": ..., plus data}; the
// CLI renders every word from the copy deck, so the codes below are a wire
// contract and must stay stable.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// Refusal codes. Each maps onto one refusal in the copy deck.
const (
	CodeOwned        = "owned"          // the name belongs to someone else; carries "owner"
	CodeInvalidName  = "invalid-name"   // not one DNS label
	CodeBadPort      = "bad-port"       // outside 1-65535
	CodeFolderTooBig = "folder-too-big" // upload over MaxFolderBytes, or unpacks past the spool cap
	CodeSpoolFull    = "spool-full"     // the spool has no room for this upload
	CodeNotYours     = "not-yours"      // unshare of someone else's link; carries "owner"
	CodeUnknownLink  = "unknown-link"   // unshare of a name nobody has
	CodeBadRequest   = "bad-request"    // malformed request, or a connection with no identity
	// CodeInternal is not a refusal: the registrar failed (a registry or
	// disk error) and rolled back. The CLI treats it as an answer it does
	// not understand.
	CodeInternal          = "internal"
	CodeSocketPath        = "socket-path"
	CodeNotASocket        = "not-a-socket"
	CodeSocketNotYours    = "socket-not-yours"
	CodeSocketUnreachable = "socket-unreachable"
	CodeSocketUnsupported = "socket-unsupported"
	CodeBadAllow          = "bad-allow"
)

const (
	// MaxFolderBytes caps one folder upload, the compressed site.tar.gz.
	MaxFolderBytes = 200 << 20

	// DefaultSocketsDir is set by serve; an empty SocketsDir refuses socket shares.
	DefaultSocketsDir = "/run/carlos-devbox/sockets"
	// MaxAllowEntries caps the number of requested allow entries before deduplication.
	MaxAllowEntries = 64
	// MaxAllowLogin caps the length of a trimmed ASCII login.
	MaxAllowLogin = 254

	// AnswerTimeout bounds port and socket connection checks.
	AnswerTimeout = 300 * time.Millisecond

	// maxFolderEntries caps what one upload creates: its archive entries
	// plus the distinct directories they imply. It bounds the scan's work
	// and memory; the spool cap, which charges every entry a block, is what
	// bounds the disk.
	maxFolderEntries = 100_000
	// maxEntryName caps one archive entry's name (PATH_MAX). With the entry
	// cap it bounds the scan's work on names.
	maxEntryName = 4096
	// maxDirKeyBytes caps the bytes of directory paths the scan remembers.
	maxDirKeyBytes = 16 << 20
	// publishBlocks is what publishing a snapshot adds to the spool besides
	// the snapshot itself: the link directory, current, and the fresh
	// symlink that is renamed over current (both exist for a moment).
	// Charged on every upload, even when the first two already exist.
	publishBlocks = 3
	// spoolBlock is what every spool entry costs at least, file, directory
	// or symlink: the disk spends a block and an inode on each, so a byte
	// count alone would let an archive of empty files fill the disk.
	spoolBlock = 4096
	// maxJSONBytes caps the JSON request bodies.
	maxJSONBytes = 64 << 10
	// uploadReadTimeout bounds how long one upload may take to arrive, so a
	// client that stalls mid-body gives its upload slot back.
	uploadReadTimeout = 2 * time.Minute
	// maxUploads is how many folder bodies may be held in memory at once.
	maxUploads = 2

	currentLink = "current"
	// Names inside <SpoolRoot>/<name>/ that are not a snapshot. Snapshots
	// are all digits, so neither prefix can collide with one.
	incomingPrefix = ".incoming-"
	swapPrefix     = ".current-"
)

// Registrar owns the devbox's link names. The exported fields are its
// configuration; set them before the first request and leave them.
type Registrar struct {
	SocketsDir string // set by serve; empty refuses socket shares
	Reg        *registry.Registry
	Links      *Links
	Domain     string                  // wildcard parent, e.g. "devbox.example.com"
	SpoolRoot  string                  // same root as edge WithLocalStatic
	SpoolCap   int64                   // total bytes the spool may hold, 5 << 30 in production
	LookupUser func(uid uint32) string // os/user; "" when unknown

	// mu serialises every mutation, so the registry, Links and the spool
	// move together, and an ownership check holds until its write lands.
	mu      sync.Mutex
	once    sync.Once
	uploads chan struct{}
}

// WireError is the body of every refusal.
type WireError struct {
	Code       string `json:"code"`
	Owner      string `json:"owner,omitempty"`
	SocketsDir string `json:"socketsDir,omitempty"`
}

// ListEntry is one link as share, unshare and /list report it.
type ListEntry struct {
	Name string `json:"name"`
	Host string `json:"host"`
	// Owner is the owner's username, or "" when the account is not known
	// on this machine (removed since it shared); OwnerUID is set either way.
	Owner    string    `json:"owner"`
	OwnerUID uint32    `json:"ownerUID"`
	Kind     Kind      `json:"kind"`
	Target   string    `json:"target"` // live: 127.0.0.1:<port>; socket: path; folder: ""
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	// Answering: live or socket, a connection succeeded within AnswerTimeout;
	// folder, the current snapshot resolves.
	Answering bool     `json:"answering"`
	Private   bool     `json:"private"`
	Allow     []string `json:"allow,omitempty"`
}

type peerKey struct{}

// WithPeerUID returns ctx carrying uid as the caller's identity.
func WithPeerUID(ctx context.Context, uid uint32) context.Context {
	return context.WithValue(ctx, peerKey{}, uid)
}

func peerUIDFrom(ctx context.Context) (uint32, bool) {
	uid, ok := ctx.Value(peerKey{}).(uint32)
	return uid, ok
}

// ConnContext is for http.Server.ConnContext. It stamps the connection's
// SO_PEERCRED uid. A connection whose uid cannot be read gets no identity,
// and the handler refuses every request on it.
func ConnContext(ctx context.Context, c net.Conn) context.Context {
	uid, err := PeerUID(c)
	if err != nil {
		return ctx
	}
	return WithPeerUID(ctx, uid)
}

// refusal is a decided answer: an HTTP status and the wire body.
type refusal struct {
	status int
	body   WireError
}

func refuse(status int, code string) *refusal {
	return &refusal{status: status, body: WireError{Code: code}}
}

func internalErr(op string, err error) *refusal {
	log.Printf("devbox registrar: %s: %v", op, err)
	return refuse(http.StatusInternalServerError, CodeInternal)
}

// Handler serves the wire API. The caller's uid comes from the request
// context only (WithPeerUID, ConnContext).
func (r *Registrar) Handler() http.Handler {
	r.once.Do(func() { r.uploads = make(chan struct{}, maxUploads) })
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		uid, ok := peerUIDFrom(req.Context())
		if !ok {
			writeJSON(w, http.StatusBadRequest, WireError{Code: CodeBadRequest})
			return
		}
		if r.Domain == "" || r.SpoolRoot == "" || r.Reg == nil || r.Links == nil {
			writeRefusal(w, internalErr("config", errors.New("registrar not configured")))
			return
		}
		route := req.Method + " " + req.URL.Path
		var (
			out any
			ref *refusal
		)
		switch route {
		case "POST /share/live":
			out, ref = r.serveShareLive(uid, w, req)
		case "POST /share/socket":
			out, ref = r.serveShareSocket(uid, w, req)
		case "POST /share/folder":
			out, ref = r.serveShareFolder(uid, w, req)
		case "POST /unshare":
			out, ref = r.serveUnshare(uid, w, req)
		case "GET /list":
			out = r.list(req.Context(), uid)
		default:
			ref = refuse(http.StatusNotFound, CodeBadRequest)
		}
		if ref != nil {
			writeRefusal(w, ref)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
}

func writeRefusal(w http.ResponseWriter, ref *refusal) { writeJSON(w, ref.status, ref.body) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decodeJSON(w http.ResponseWriter, req *http.Request, v any) *refusal {
	body := http.MaxBytesReader(w, req.Body, maxJSONBytes)
	if err := json.NewDecoder(body).Decode(v); err != nil {
		return refuse(http.StatusBadRequest, CodeBadRequest)
	}
	return nil
}

func (r *Registrar) host(name string) string { return name + "." + r.Domain }

// owner is how a refusal names a uid: its username now, or "uid N" when
// the account is unknown. A ListEntry carries the parts instead (Owner and
// OwnerUID), so the CLI can tell an unknown account apart.
func (r *Registrar) owner(uid uint32) string {
	if r.LookupUser != nil {
		if n := r.LookupUser(uid); n != "" {
			return n
		}
	}
	return "uid " + strconv.FormatUint(uint64(uid), 10)
}

func (r *Registrar) lookupName(uid uint32) string {
	if r.LookupUser == nil {
		return ""
	}
	return r.LookupUser(uid)
}

func (r *Registrar) entry(k Link, uid uint32) ListEntry {
	e := ListEntry{Name: k.Name, Host: r.host(k.Name), Owner: r.lookupName(k.OwnerUID), OwnerUID: k.OwnerUID,
		Kind: k.Kind, Created: k.Created, Updated: k.Updated, Private: len(k.Allow) != 0}
	if k.OwnerUID == uid {
		e.Allow = append([]string(nil), k.Allow...)
	}
	if k.Kind == KindLive {
		e.Target = liveAddr(k.Port)
	} else if k.Kind == KindSocket {
		e.Target = k.Socket
	}
	return e
}

func liveAddr(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

// claim decides whether uid may write name, and returns the link there now.
// The caller holds r.mu and keeps holding it until its write lands.
func (r *Registrar) claim(uid uint32, name string) (prev Link, had bool, ref *refusal) {
	prev, had = r.Links.Get(name)
	if had && prev.OwnerUID != uid {
		return prev, had, &refusal{status: http.StatusConflict, body: WireError{Code: CodeOwned, Owner: r.owner(prev.OwnerUID)}}
	}
	row, err := r.Reg.Get(r.host(name))
	if err != nil {
		return prev, had, internalErr("registry get", err)
	}
	// A row the registrar did not write (an operator's own route at that
	// host) is not a free name. The registrar never leaves a row without a
	// link: it writes Links before the row and removes the row before Links.
	if !had && row != nil {
		return prev, had, refuse(http.StatusConflict, CodeOwned)
	}
	return prev, had, nil
}

// restoreLink puts Links back to what claim saw. Share writes the link
// before the row, and its one row write is a single statement, so when a
// share fails the row has not changed and only the link needs undoing.
//
// The share's own Links write may have failed with ErrUnsynced, which means
// it landed: Links then holds the new link, in memory and on disk, and this
// undoes it like any other. A restore that itself ends in ErrUnsynced landed
// too, which is all a rollback needs.
func (r *Registrar) restoreLink(name string, prev Link, had bool) {
	var err error
	if had {
		err = r.Links.Put(prev)
	} else {
		err = r.Links.Delete(name)
	}
	if err != nil {
		log.Printf("devbox registrar: rollback link %s: %v", name, err)
	}
}

// putFailed handles a share's failed Links.Put. Any error but ErrUnsynced
// changed nothing. ErrUnsynced published the new link with no row behind
// it, so it is undone before the share reports the failure.
func (r *Registrar) putFailed(name string, prev Link, had bool, err error) *refusal {
	if errors.Is(err, ErrUnsynced) {
		r.restoreLink(name, prev, had)
	}
	return internalErr("links put", err)
}

func (r *Registrar) serveShareLive(uid uint32, w http.ResponseWriter, req *http.Request) (any, *refusal) {
	var in struct {
		Name  string   `json:"name"`
		Port  int      `json:"port"`
		Allow []string `json:"allow"`
	}
	if ref := decodeJSON(w, req, &in); ref != nil {
		return nil, ref
	}
	if ValidName(in.Name) != nil {
		return nil, refuse(http.StatusBadRequest, CodeInvalidName)
	}
	allow, ref := validateAllow(in.Allow)
	if ref != nil {
		return nil, ref
	}
	if in.Port < 1 || in.Port > 65535 {
		return nil, refuse(http.StatusBadRequest, CodeBadPort)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev, had, ref := r.claim(uid, in.Name)
	if ref != nil {
		return nil, ref
	}
	now := time.Now().UTC()
	link := Link{Name: in.Name, OwnerName: r.lookupName(uid), OwnerUID: uid, Kind: KindLive, Port: in.Port, Allow: allow, Created: now, Updated: now}
	if had {
		link.Created = prev.Created
	}
	if err := r.Links.Put(link); err != nil {
		return nil, r.putFailed(in.Name, prev, had, err)
	}
	row := registry.Route{Host: r.host(in.Name), Kind: "service", Addr: liveAddr(in.Port), App: in.Name, Status: "ready"}
	if err := r.Reg.UpsertUnlessRootfs(row); err != nil {
		r.restoreLink(in.Name, prev, had)
		return nil, internalErr("registry upsert", err)
	}
	if had && prev.Kind == KindFolder {
		r.removeSpool(in.Name)
	}
	return r.entry(link, uid), nil
}

func (r *Registrar) serveUnshare(uid uint32, w http.ResponseWriter, req *http.Request) (any, *refusal) {
	var in struct {
		Name string `json:"name"`
	}
	if ref := decodeJSON(w, req, &in); ref != nil {
		return nil, ref
	}
	if ValidName(in.Name) != nil {
		return nil, refuse(http.StatusBadRequest, CodeInvalidName)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev, had := r.Links.Get(in.Name)
	if !had {
		return nil, refuse(http.StatusNotFound, CodeUnknownLink)
	}
	if prev.OwnerUID != uid {
		return nil, &refusal{status: http.StatusForbidden, body: WireError{Code: CodeNotYours, Owner: r.owner(prev.OwnerUID)}}
	}
	host := r.host(in.Name)
	prevRow, err := r.Reg.Get(host)
	if err != nil {
		return nil, internalErr("registry get", err)
	}
	// The row first, then the link: a crash between them leaves a link with
	// no row, which its owner can unshare again, never a row with no owner.
	if err := r.Reg.Delete(host); err != nil {
		return nil, internalErr("registry delete", err)
	}
	if err := r.Links.Delete(in.Name); err != nil {
		r.undoUnshare(in.Name, prev, prevRow, err)
		return nil, internalErr("links delete", err)
	}
	r.removeSpool(in.Name)
	return r.entry(prev, uid), nil
}

// undoUnshare rolls back an unshare whose Links.Delete failed after its row
// was deleted. ErrUnsynced means the delete landed, so the link is put back
// first. The row is restored only behind a link that is there now: a row
// with no owner record is what unshare's order exists to prevent, and if
// the link cannot be put back the unshare is finished instead, spool and
// all, so the row and the link are gone together.
func (r *Registrar) undoUnshare(name string, prev Link, prevRow *registry.Route, err error) {
	if errors.Is(err, ErrUnsynced) {
		if perr := r.Links.Put(prev); perr != nil {
			log.Printf("devbox registrar: rollback link %s: %v", name, perr)
		}
	}
	if _, ok := r.Links.Get(name); !ok {
		r.removeSpool(name)
		return
	}
	if prevRow != nil {
		if rerr := r.Reg.UpsertUnlessRootfs(*prevRow); rerr != nil {
			log.Printf("devbox registrar: rollback row %s: %v", prevRow.Host, rerr)
		}
	}
}

func (r *Registrar) serveShareFolder(uid uint32, w http.ResponseWriter, req *http.Request) (any, *refusal) {
	// Folder bodies are tar archives; allow entries are repeated query values.
	query, err := url.ParseQuery(req.URL.RawQuery)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, CodeBadRequest)
	}
	name := query.Get("name")
	allow, ref := validateAllow(query["allow"])
	if ref != nil {
		return nil, ref
	}
	if ValidName(name) != nil {
		return nil, refuse(http.StatusBadRequest, CodeInvalidName)
	}
	// The length is decided up front: a body with no declared length is
	// refused before a byte is read, and one over the cap is refused on its
	// header alone.
	if req.ContentLength < 0 {
		return nil, refuse(http.StatusLengthRequired, CodeBadRequest)
	}
	if req.ContentLength > MaxFolderBytes {
		return nil, refuse(http.StatusRequestEntityTooLarge, CodeFolderTooBig)
	}
	// Cheap early refusals before taking an upload slot. claim repeats them
	// under the lock.
	if k, ok := r.Links.Get(name); ok && k.OwnerUID != uid {
		return nil, &refusal{status: http.StatusConflict, body: WireError{Code: CodeOwned, Owner: r.owner(k.OwnerUID)}}
	}

	select {
	case r.uploads <- struct{}{}:
		defer func() { <-r.uploads }()
	case <-req.Context().Done():
		return nil, refuse(http.StatusServiceUnavailable, CodeInternal)
	}
	// Not supported under httptest; the cap below holds either way.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadReadTimeout))
	data := make([]byte, req.ContentLength)
	body := http.MaxBytesReader(w, req.Body, MaxFolderBytes)
	if _, err := io.ReadFull(body, data); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, refuse(http.StatusRequestEntityTooLarge, CodeFolderTooBig)
		}
		return nil, refuse(http.StatusBadRequest, CodeBadRequest)
	}
	// Anything past the declared length is a lie about it.
	var one [1]byte
	if n, _ := body.Read(one[:]); n != 0 {
		return nil, refuse(http.StatusBadRequest, CodeBadRequest)
	}

	unpacked, ref := scanSite(data, r.SpoolCap)
	if ref != nil {
		return nil, ref
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev, had, ref := r.claim(uid, name)
	if ref != nil {
		return nil, ref
	}
	used, err := spoolUsage(r.SpoolRoot)
	if err != nil {
		return nil, internalErr("spool usage", err)
	}
	need := unpacked
	if int64(len(data)) > need {
		need = int64(len(data))
	}
	need += publishBlocks * spoolBlock
	if used+need > r.SpoolCap {
		return nil, refuse(http.StatusInsufficientStorage, CodeSpoolFull)
	}

	dir, err := r.linkDir(name)
	if err != nil {
		return nil, internalErr("spool dir", err)
	}
	prevSnap := ""
	if had && prev.Kind == KindFolder {
		prevSnap = prev.Snapshot
	}
	// discard undoes this upload's disk writes. With no earlier tree to go
	// back to, the whole link dir goes, so a refused first upload leaves
	// nothing behind.
	discard := func(snapDir string) {
		if prevSnap == "" {
			r.removeSpool(name)
		} else if snapDir != "" {
			os.RemoveAll(snapDir)
		}
	}
	snap, ref := extractSnapshot(data, dir)
	if ref != nil {
		discard("")
		return nil, ref
	}
	snapDir := filepath.Join(dir, snap)

	now := time.Now().UTC()
	link := Link{Name: name, OwnerName: r.lookupName(uid), OwnerUID: uid, Kind: KindFolder, Snapshot: snap, Allow: allow, Created: now, Updated: now}
	if had {
		link.Created = prev.Created
	}
	if err := r.Links.Put(link); err != nil {
		ref := r.putFailed(name, prev, had, err)
		discard(snapDir)
		return nil, ref
	}
	if published, err := swapCurrent(dir, snap); err != nil {
		// The rename can land and the directory sync after it fail: then
		// current already names the new tree, and must be pointed back
		// before that tree goes. With no earlier tree, discard removes
		// current with the rest.
		if published && prevSnap != "" {
			r.repointCurrent(name, dir, prevSnap)
		}
		r.restoreLink(name, prev, had)
		discard(snapDir)
		return nil, internalErr("swap current", err)
	}
	row := registry.Route{Host: r.host(name), Kind: "static", App: name, Status: "ready"}
	if err := r.Reg.UpsertUnlessRootfs(row); err != nil {
		// Point current back where it was; with no earlier tree, discard
		// removes current along with the rest.
		if prevSnap != "" {
			r.repointCurrent(name, dir, prevSnap)
		}
		r.restoreLink(name, prev, had)
		discard(snapDir)
		return nil, internalErr("registry upsert", err)
	}
	pruneSnapshots(dir, snap, prevSnap)
	return r.entry(link, uid), nil
}

// repointCurrent points current back at prevSnap during a rollback. A
// failed sync after the rename still leaves current pointing at prevSnap,
// which is what a rollback needs; only a failed rename leaves it wrong.
func (r *Registrar) repointCurrent(name, dir, prevSnap string) {
	if _, err := swapCurrent(dir, prevSnap); err != nil {
		log.Printf("devbox registrar: rollback current %s: %v", name, err)
	}
}

// linkDir returns <SpoolRoot>/<name>, creating it. Whatever is at that path
// must be a real directory: a symlink there would let a write land outside
// the spool.
func (r *Registrar) linkDir(name string) (string, error) {
	if err := os.MkdirAll(r.SpoolRoot, 0o755); err != nil {
		return "", err
	}
	dir := filepath.Join(r.SpoolRoot, name)
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	return dir, nil
}

// removeSpool deletes a link's spool directory. os.RemoveAll never follows
// a symlink, at the top or below, so a link planted there removes only
// itself.
func (r *Registrar) removeSpool(name string) {
	if err := os.RemoveAll(filepath.Join(r.SpoolRoot, name)); err != nil {
		log.Printf("devbox registrar: remove spool %s: %v", name, err)
	}
}

// extractSnapshot unpacks data into a fresh directory under dir and renames
// it to a snapshot name (unix nanos), returning that name.
func extractSnapshot(data []byte, dir string) (string, *refusal) {
	tmp, err := os.MkdirTemp(dir, incomingPrefix)
	if err != nil {
		return "", internalErr("mkdir temp", err)
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		os.RemoveAll(tmp)
		return "", internalErr("chmod", err)
	}
	if err := edge.ExtractSite(data, tmp); err != nil {
		os.RemoveAll(tmp)
		if errors.Is(err, syscall.ENOSPC) {
			return "", refuse(http.StatusInsufficientStorage, CodeSpoolFull)
		}
		return "", refuse(http.StatusBadRequest, CodeBadRequest)
	}
	// Only a name that exists already is retried; any other Lstat error
	// is returned, since this runs under the registrar lock and a
	// persistent error must not spin there.
	n := time.Now().UnixNano()
	for attempt := 0; attempt < maxSnapshotAttempts; attempt, n = attempt+1, n+1 {
		snap := strconv.FormatInt(n, 10)
		dst := filepath.Join(dir, snap)
		_, err := lstatSnapshot(dst)
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			os.RemoveAll(tmp)
			return "", internalErr("lstat snapshot", err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			os.RemoveAll(tmp)
			return "", internalErr("rename snapshot", err)
		}
		return snap, nil
	}
	os.RemoveAll(tmp)
	return "", internalErr("snapshot name", errors.New("no free snapshot name"))
}

// maxSnapshotAttempts bounds the search for a free snapshot name. Names are
// nanoseconds and the lock serialises uploads, so a clash is already rare.
const maxSnapshotAttempts = 1000

// Seams for failure injection in tests.
var (
	lstatSnapshot = os.Lstat
	syncSpoolDir  = syncDir
)

// swapCurrent points dir/current at snap: a fresh relative symlink renamed
// over the old one, so a reader sees the old tree or the new, never neither.
// published reports whether the rename landed, so current names snap even
// when err (the directory sync after it) is not nil.
func swapCurrent(dir, snap string) (published bool, err error) {
	tmp := filepath.Join(dir, swapPrefix+strconv.FormatInt(time.Now().UnixNano(), 10))
	if err := os.Symlink(snap, tmp); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, filepath.Join(dir, currentLink)); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, syncSpoolDir(dir)
}

// pruneSnapshots removes everything in dir except current, the new snapshot
// and the one before it (ruling R7: a request that resolved current just
// before the swap may still be reading it). Leftovers of a crashed upload go
// too.
func pruneSnapshots(dir, keep, prev string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		log.Printf("devbox registrar: prune %s: %v", dir, err)
		return
	}
	for _, e := range ents {
		n := e.Name()
		if n == currentLink || n == keep || (prev != "" && n == prev) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, n)); err != nil {
			log.Printf("devbox registrar: prune %s/%s: %v", dir, n, err)
		}
	}
}

// blocks is what an entry of size bytes costs the spool: its size rounded
// up to whole blocks, and never less than one block.
func blocks(size int64) int64 {
	if size <= spoolBlock {
		return spoolBlock
	}
	return (size + spoolBlock - 1) / spoolBlock * spoolBlock
}

// spoolUsage is what everything under root costs (blocks). WalkDir does not
// follow symlinks, so a link in the spool counts only itself.
func spoolUsage(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return err
		}
		if p == root {
			return nil
		}
		var size int64
		if d.Type().IsRegular() {
			fi, err := d.Info()
			if err != nil {
				return err
			}
			size = fi.Size()
		}
		total += blocks(size)
		return nil
	})
	return total, err
}

// scanSite reads a site.tar.gz the way edge.ExtractSite will, without
// writing anything, and returns what the snapshot will cost the spool
// (blocks, as spoolUsage counts it): the snapshot directory, every file,
// and every distinct directory, whether the archive names it or
// ExtractSite makes it implicitly for a file's parents. It refuses what
// ExtractSite would refuse (bad-request), and an archive that would unpack
// past limit, hold too many entries, or hold a _headers or _redirects over
// the edge's limit for it (folder-too-big). Decompression stops
// as soon as the declared sizes pass limit, so a gzip bomb costs little.
func scanSite(data []byte, limit int64) (int64, *refusal) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return 0, refuse(http.StatusBadRequest, CodeBadRequest)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	total := int64(spoolBlock) // the snapshot directory itself
	// dirs is every directory the extraction will create, relative to the
	// snapshot. Keys are cloned so no entry name is kept alive whole.
	dirs := map[string]struct{}{}
	dirBytes := 0
	tooBig := refuse(http.StatusRequestEntityTooLarge, CodeFolderTooBig)
	// addDir charges d and each of its parents not seen yet. A seen
	// directory's parents were all charged with it, so the walk stops there.
	addDir := func(d string, entries int) *refusal {
		for d != "." && d != "" {
			if _, ok := dirs[d]; ok {
				return nil
			}
			if entries+len(dirs) >= maxFolderEntries || dirBytes+len(d) > maxDirKeyBytes {
				return tooBig
			}
			dirs[strings.Clone(d)] = struct{}{}
			dirBytes += len(d)
			total += spoolBlock
			d = filepath.Dir(d)
		}
		return nil
	}
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return 0, refuse(http.StatusBadRequest, CodeBadRequest)
		}
		if entries+len(dirs) >= maxFolderEntries {
			return 0, tooBig
		}
		if len(hdr.Name) > maxEntryName {
			return 0, refuse(http.StatusBadRequest, CodeBadRequest)
		}
		// The same path ExtractSite writes to.
		name := filepath.FromSlash(path.Clean(hdr.Name))
		if !filepath.IsLocal(name) || strings.ContainsRune(hdr.Name, 0) {
			return 0, refuse(http.StatusBadRequest, CodeBadRequest)
		}
		switch hdr.Typeflag {
		case tar.TypeXGlobalHeader:
			continue
		case tar.TypeDir:
			if ref := addDir(name, entries); ref != nil {
				return 0, ref
			}
		case tar.TypeReg:
			if hdr.Size < 0 {
				return 0, refuse(http.StatusBadRequest, CodeBadRequest)
			}
			if ref := addDir(filepath.Dir(name), entries); ref != nil {
				return 0, ref
			}
			// A rule file the edge would refuse to read whole is refused
			// here, so a small archive cannot carry a huge one.
			if limit, ok := edge.RuleFileLimit(name); ok && hdr.Size > limit {
				return 0, tooBig
			}
			total += blocks(hdr.Size)
		default:
			return 0, refuse(http.StatusBadRequest, CodeBadRequest)
		}
		if total > limit {
			return 0, refuse(http.StatusRequestEntityTooLarge, CodeFolderTooBig)
		}
	}
}

// list reports every link. It holds no registrar lock: Links.All is a
// consistent copy on its own, and the dials must not stall a share.
func (r *Registrar) list(ctx context.Context, uid uint32) []ListEntry {
	links := r.Links.All()
	out := make([]ListEntry, len(links))
	var wg sync.WaitGroup
	for i, k := range links {
		out[i] = r.entry(k, uid)
		switch k.Kind {
		case KindLive:
			wg.Add(1)
			go func(i, port int) {
				defer wg.Done()
				out[i].Answering = dialAnswer(ctx, port)
			}(i, k.Port)
		case KindSocket:
			wg.Add(1)
			go func(i int, path string) {
				defer wg.Done()
				// This probe may follow a replaced symlink; it connects and closes
				// without sending data. Forwarding checks the listener uid separately.
				c, err := connectSocket(ctx, path)
				if err == nil {
					c.Close()
					out[i].Answering = true
				}
			}(i, k.Socket)
		case KindFolder:
			_, err := filepath.EvalSymlinks(filepath.Join(r.SpoolRoot, k.Name, currentLink))
			out[i].Answering = err == nil
		}
	}
	wg.Wait()
	return out
}

// dialAnswer is answering; a test swaps it for a slow dial.
var dialAnswer = answering

// answering reports whether 127.0.0.1:port takes a TCP connection within
// AnswerTimeout.
func answering(ctx context.Context, port int) bool {
	d := net.Dialer{Timeout: AnswerTimeout}
	c, err := d.DialContext(ctx, "tcp", liveAddr(port))
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// AllowError identifies the entry refused by ValidateAllow.
type AllowError struct{ Login string }

func (e *AllowError) Error() string { return "devbox: invalid allow entry" }

// ValidateAllow normalizes and deduplicates logins for both the CLI and
// registrar. It trims entries, then requires nonempty printable ASCII within
// the caps.
func ValidateAllow(entries []string) ([]string, error) {
	if len(entries) > MaxAllowEntries {
		return nil, &AllowError{Login: entries[MaxAllowEntries]}
	}
	var allow []string
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if len(entry) == 0 || len(entry) > MaxAllowLogin {
			return nil, &AllowError{Login: entry}
		}
		for i := range entry {
			if entry[i] < '!' || entry[i] > '~' {
				return nil, &AllowError{Login: entry}
			}
		}
		entry = strings.ToLower(entry)
		if !seen[entry] {
			allow = append(allow, entry)
			seen[entry] = true
		}
	}
	return allow, nil
}

func validateAllow(entries []string) ([]string, *refusal) {
	allow, err := ValidateAllow(entries)
	if err != nil {
		return nil, refuse(http.StatusBadRequest, CodeBadAllow)
	}
	return allow, nil
}

// AllowFor returns a copy of the allow list for a host under Domain.
// The copy comes from Links.Get through linkForHost.
func (r *Registrar) AllowFor(host string) []string {
	link, ok := r.linkForHost(host)
	if !ok || len(link.Allow) == 0 {
		return nil
	}
	return link.Allow
}

// linkForHost gives both edge lookups the same host matching rules.
func (r *Registrar) linkForHost(host string) (Link, bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	domain := "." + strings.ToLower(strings.TrimSuffix(r.Domain, "."))
	if !strings.HasSuffix(host, domain) {
		return Link{}, false
	}
	name := strings.TrimSuffix(host, domain)
	if ValidName(name) != nil {
		return Link{}, false
	}
	return r.Links.Get(name)
}

// SocketOwnerFor returns the socket path and owner of the link served at host.
// Several links can retain the same path after its listener changes owners.
func (r *Registrar) SocketOwnerFor(host string) (path string, uid uint32, ok bool) {
	link, ok := r.linkForHost(host)
	if !ok || link.Kind != KindSocket {
		return "", 0, false
	}
	return link.Socket, link.OwnerUID, true
}

func (r *Registrar) serveShareSocket(uid uint32, w http.ResponseWriter, req *http.Request) (any, *refusal) {
	var in struct {
		Name  string   `json:"name"`
		Path  string   `json:"path"`
		Allow []string `json:"allow"`
	}
	if ref := decodeJSON(w, req, &in); ref != nil {
		return nil, ref
	}
	if ValidName(in.Name) != nil {
		return nil, refuse(http.StatusBadRequest, CodeInvalidName)
	}
	allow, ref := validateAllow(in.Allow)
	if ref != nil {
		return nil, ref
	}
	socket, ref := checkSocket(req.Context(), r.SocketsDir, in.Path, uid)
	if ref != nil {
		if ref.body.Code == CodeSocketPath {
			ref.body.SocketsDir = r.SocketsDir
		}
		return nil, ref
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	prev, had, ref := r.claim(uid, in.Name)
	if ref != nil {
		return nil, ref
	}
	now := time.Now().UTC()
	link := Link{Name: in.Name, OwnerName: r.lookupName(uid), OwnerUID: uid, Kind: KindSocket, Socket: socket, Allow: allow, Created: now, Updated: now}
	if had {
		link.Created = prev.Created
	}
	if err := r.Links.Put(link); err != nil {
		return nil, r.putFailed(in.Name, prev, had, err)
	}
	row := registry.Route{Host: r.host(in.Name), Kind: "service", Socket: socket, App: in.Name, Status: "ready"}
	if err := r.Reg.UpsertUnlessRootfs(row); err != nil {
		r.restoreLink(in.Name, prev, had)
		return nil, internalErr("registry upsert", err)
	}
	if had && prev.Kind == KindFolder {
		r.removeSpool(in.Name)
	}
	return r.entry(link, uid), nil
}

func connectSocket(ctx context.Context, path string) (net.Conn, error) {
	d := net.Dialer{Timeout: AnswerTimeout}
	return d.DialContext(ctx, "unix", path)
}
