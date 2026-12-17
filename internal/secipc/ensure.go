package secipc

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"time"

	"github.com/marmutapp/superbased-observer/internal/localipc"
)

// KindEnsurePosture asks the running daemon to compute and sign a single
// project's posture sidecar on demand when a hook encounters a missing or
// expired file for a valid repository (eliminating the ResignEvery ticker
// race while staying fail-closed whenever the daemon is stopped, unreachable,
// or refuses the root).
const (
	KindEnsurePosture = "ensure_posture"
	ensureVersion     = 1
	EnsureBudget      = 150 * time.Millisecond
	ensureServeBudget = 200 * time.Millisecond
)

// EnsurePostureFunc signs one allowed project root's posture immediately.
type EnsurePostureFunc func(ctx context.Context, projectRoot string) error

type ensureWireRequest struct {
	V           int    `json:"v"`
	Kind        string `json:"kind"`
	ProjectRoot string `json:"project_root"`
}

type ensureWireResponse struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason,omitempty"`
}

func ensureRequestOf(raw []byte) (ensureWireRequest, bool) {
	var q ensureWireRequest
	if json.Unmarshal(raw, &q) != nil || q.Kind != KindEnsurePosture {
		return ensureWireRequest{}, false
	}
	return q, true
}

func serveEnsureConn(ctx context.Context, conn net.Conn, q ensureWireRequest, fn EnsurePostureFunc, allow func(string) bool) {
	write := func(resp ensureWireResponse) {
		if line, err := json.Marshal(resp); err == nil {
			_, _ = conn.Write(append(line, '\n'))
		}
	}
	if fn == nil {
		write(ensureWireResponse{OK: false, Reason: "ensure_not_available"})
		return
	}
	if q.V != ensureVersion || q.ProjectRoot == "" || !filepath.IsAbs(q.ProjectRoot) {
		write(ensureWireResponse{OK: false, Reason: "bad_request"})
		return
	}
	if allow != nil && !allow(q.ProjectRoot) {
		write(ensureWireResponse{OK: false, Reason: "root_not_allowed"})
		return
	}
	sctx, cancel := context.WithTimeout(ctx, ensureServeBudget)
	defer cancel()
	if err := fn(sctx, q.ProjectRoot); err != nil {
		write(ensureWireResponse{OK: false, Reason: "ensure_failed"})
		return
	}
	write(ensureWireResponse{OK: true})
}

// AskEnsurePosture asks the daemon on endpoint to sign projectRoot's posture
// within budget. It returns true only when the daemon confirmed OK.
func AskEnsurePosture(ctx context.Context, endpoint, projectRoot string, budget time.Duration) bool {
	if endpoint == "" || projectRoot == "" || !filepath.IsAbs(projectRoot) {
		return false
	}
	if budget <= 0 {
		budget = EnsureBudget
	}
	deadline := time.Now().Add(budget)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	conn, err := localipc.DefaultTransport().Dial(ctx, endpoint, time.Until(deadline))
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(deadline)
	line, err := json.Marshal(ensureWireRequest{V: ensureVersion, Kind: KindEnsurePosture, ProjectRoot: projectRoot})
	if err != nil {
		return false
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return false
	}
	raw, err := readLine(conn)
	if err != nil {
		return false
	}
	var resp ensureWireResponse
	if json.Unmarshal(raw, &resp) != nil {
		return false
	}
	return resp.OK
}
