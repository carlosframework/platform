package instancectl

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/execsandbox"
)

type demoBuilder interface {
	Initialize(context.Context) error
	Readiness(context.Context) (demobuild.WorkerReady, error)
	GrantDeadline([]byte) (time.Time, error)
	Build(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error)
}

// The request is a big-endian uint32 grant length, signed grant bytes, then
// the bounded original source archive. There is no path or command field.
func (c *Client) BuildDemo(ctx context.Context, signedJob []byte, source io.Reader) (demobuild.BuildOutput, error) {
	if len(signedJob) == 0 || len(signedJob) > demobuild.MaxJobWire {
		return demobuild.BuildOutput{}, demobuild.ErrJob
	}
	ctx, cancel := context.WithTimeout(ctx, demobuild.BuildWindow+5*time.Second)
	defer cancel()
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(signedJob)))
	body := io.MultiReader(bytes.NewReader(header[:]), bytes.NewReader(signedJob), io.LimitReader(source, demo.SourceMaxBytes+1))
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/demo-build", body)
	if err != nil {
		return demobuild.BuildOutput{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return demobuild.BuildOutput{}, err
	}
	defer resp.Body.Close()
	var out demobuild.BuildOutput
	// JSON's base64 binary encoding expands by 4/3. The reader is bounded
	// before decoding, then the ELF and its digest are independently checked.
	d := json.NewDecoder(io.LimitReader(resp.Body, demobuild.BinaryMaxBytes*4/3+128*1024))
	d.DisallowUnknownFields()
	if d.Decode(&out) != nil || d.Decode(new(any)) != io.EOF {
		return demobuild.BuildOutput{}, demobuild.ErrBuild
	}
	if resp.StatusCode != http.StatusOK {
		out.Binary = nil
		out.SHA256 = ""
		return out, demobuild.ErrBuild
	}
	v, err := demobuild.ValidateOutput(bytes.NewReader(out.Binary))
	if err != nil || v.SHA256 != out.SHA256 {
		return demobuild.BuildOutput{}, demobuild.ErrBuild
	}
	return out, nil
}

func (c *Client) DemoBuildReadiness(ctx context.Context) (demobuild.WorkerReady, error) {
	ctx, cancel := context.WithTimeout(ctx, DeadlineReady)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://control/demo-build/ready", nil)
	if err != nil {
		return demobuild.WorkerReady{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return demobuild.WorkerReady{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return demobuild.WorkerReady{}, demobuild.ErrBuild
	}
	if c.Build != "" && resp.Header.Get(BuildHeader) != c.Build {
		return demobuild.WorkerReady{}, &StaleBuildError{Running: resp.Header.Get(BuildHeader), Want: c.Build}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	var out demobuild.WorkerReady
	if err != nil || len(b) > 8192 || demobuild.DecodeMessage(b, &out) != nil || !out.Valid() {
		return demobuild.WorkerReady{}, demobuild.ErrBuild
	}
	return out, nil
}

func (s *Server) handleDemoBuildReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(BuildHeader, s.Build)
	if !s.sandboxHTTP(w, r) {
		return
	}
	if err := s.demoBuilderFamily(); err != nil {
		http.Error(w, err.Error(), 503)
		return
	}
	if s.DemoBuilder == nil {
		http.Error(w, demobuild.ErrBuild.Error(), http.StatusServiceUnavailable)
		return
	}
	if s.snapshots != nil {
		s.snapshots.ensureReady(r.Context())
	}
	ready, err := s.DemoBuilder.Readiness(r.Context())
	if err != nil {
		http.Error(w, demobuild.ErrBuild.Error(), http.StatusServiceUnavailable)
		return
	}
	ready.ClaimCapability = ""
	if _, ok := s.DemoBuilder.(snapshotSlot); ok && s.snapshots != nil && s.snapshots.ready.Load() {
		ready.ClaimCapability = democlaim.Capability
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ready)
}

func (s *Server) handleDemoBuild(w http.ResponseWriter, r *http.Request) {
	if !s.sandboxHTTP(w, r) {
		return
	}
	if err := s.demoBuilderFamily(); err != nil {
		http.Error(w, err.Error(), 503)
		return
	}
	if s.DemoBuilder == nil {
		http.Error(w, demobuild.ErrBuild.Error(), http.StatusServiceUnavailable)
		return
	}
	if _, err := s.DemoBuilder.Readiness(r.Context()); err != nil {
		http.Error(w, demobuild.ErrBuild.Error(), http.StatusServiceUnavailable)
		return
	}
	// Reading a stalled body must share the hard wall-clock bound. Context
	// cancellation alone does not interrupt a net/http request-body read.
	deadline := time.Now().Add(demobuild.BuildWindow)
	ctl := http.NewResponseController(w)
	_ = ctl.SetReadDeadline(deadline)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	r.Body = http.MaxBytesReader(w, r.Body, 4+demobuild.MaxJobWire+demo.SourceMaxBytes+1)
	var header [4]byte
	if _, err := io.ReadFull(r.Body, header[:]); err != nil {
		http.Error(w, demobuild.ErrJob.Error(), 400)
		return
	}
	n := binary.BigEndian.Uint32(header[:])
	if n == 0 || n > demobuild.MaxJobWire {
		http.Error(w, demobuild.ErrJob.Error(), 400)
		return
	}
	wire := make([]byte, n)
	if _, err := io.ReadFull(r.Body, wire); err != nil {
		http.Error(w, demobuild.ErrJob.Error(), 400)
		return
	}
	grantDeadline, err := s.DemoBuilder.GrantDeadline(wire)
	if err != nil {
		http.Error(w, demobuild.ErrJob.Error(), 400)
		return
	}
	if grantDeadline.Before(deadline) {
		deadline = grantDeadline
		_ = ctl.SetReadDeadline(deadline)
	}
	out, err := s.DemoBuilder.Build(ctx, wire, r.Body)
	// A finished output holds the process's one output turn until its
	// response is written (demobuild.AwaitOutputTransfer). The write is
	// bounded so a stalled reader cannot keep the turn past the earlier of
	// the build window and the signed job's deadline, plus five seconds
	// (the client gives up five seconds after the window too).
	defer out.Release()
	_ = ctl.SetWriteDeadline(deadline.Add(5 * time.Second))
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		out.Binary = nil
		out.SHA256 = ""
		w.WriteHeader(http.StatusUnprocessableEntity)
	}
	json.NewEncoder(w).Encode(out)
}

func (s *Server) initializeDemoBuilder(ctx context.Context) error {
	if _, err := s.unitFamily(s.effectiveSandbox(), roleBuild, nil); err != nil {
		return err
	}
	if s.DemoBuilder == nil {
		return demobuild.ErrBuild
	}
	if err := s.demoBuilderFamily(); err != nil {
		return err
	}
	return s.DemoBuilder.Initialize(ctx)
}

func (s *Server) demoBuilderFamily() error {
	if s.effectiveSandbox() != execsandbox.EffectiveGVisor {
		return nil
	}
	if s.SandboxConfigErr != nil {
		return s.SandboxConfigErr
	}
	b, ok := s.DemoBuilder.(interface{ SandboxFamily() execsandbox.Family })
	if !ok || b.SandboxFamily() != execsandbox.FamilyGVisor {
		return execsandbox.ErrRunsc
	}
	return nil
}
