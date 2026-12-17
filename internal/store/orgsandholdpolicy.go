package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/marmutapp/superbased-observer/internal/orgcontract"
)

// Org SandHold-policy cache seam (node fork migration F003; the org's signed
// SandHold settings, GET /api/agent/sandhold-policy). ONE OWNER: the table is
// written exclusively here. NODE-LOCAL: received state, never pushed, pinned
// by the privacy sentinel. The org_display_policy shape: one row, the pinned
// key, the org the document was signed for.

// OrgSandholdPolicyRow is the cached, VERIFIED document.
type OrgSandholdPolicyRow struct {
	OrgID        string
	Version      int64
	Body         string
	BodyHash     string
	Signature    string
	ServerPubkey string
	ReceivedAt   time.Time
}

// UpsertOrgSandholdPolicy replaces the single-row cache. Callers write only
// a document that verified (orgclient.FetchOrgSandholdPolicy).
func (s *Store) UpsertOrgSandholdPolicy(ctx context.Context, row OrgSandholdPolicyRow) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO org_sandhold_policy (id, org_id, version, body, body_hash, signature, server_pubkey, received_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
		  org_id = excluded.org_id, version = excluded.version, body = excluded.body,
		  body_hash = excluded.body_hash, signature = excluded.signature,
		  server_pubkey = excluded.server_pubkey, received_at = excluded.received_at`,
		row.OrgID, row.Version, row.Body, row.BodyHash, row.Signature, row.ServerPubkey, timestamp(row.ReceivedAt))
	if err != nil {
		return fmt.Errorf("store.UpsertOrgSandholdPolicy: %w", err)
	}
	return nil
}

// GetOrgSandholdPolicy returns the cached document. ok=false when absent
// (every solo install, and an enrolled node whose server predates the rail).
func (s *Store) GetOrgSandholdPolicy(ctx context.Context) (OrgSandholdPolicyRow, bool, error) {
	var (
		row OrgSandholdPolicyRow
		ts  string
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT org_id, version, body, body_hash, signature, server_pubkey, received_at
		FROM org_sandhold_policy WHERE id = 1`).
		Scan(&row.OrgID, &row.Version, &row.Body, &row.BodyHash, &row.Signature, &row.ServerPubkey, &ts)
	if errors.Is(err, sql.ErrNoRows) {
		return OrgSandholdPolicyRow{}, false, nil
	}
	if err != nil {
		return OrgSandholdPolicyRow{}, false, fmt.Errorf("store.GetOrgSandholdPolicy: %w", err)
	}
	row.ReceivedAt = parseStamp(ts)
	return row, true, nil
}

// OrgSandhold is what the org delivered for reaching its SandHold node,
// resolved for THIS node's current enrolment.
type OrgSandhold struct {
	// NodeURL is the org's first node (approved joins first).
	NodeURL  string
	NodeName string
	Issuer   string
	TokenURL string
	// Version is the signed document's version.
	Version int64
}

// ResolveOrgSandhold returns the org's delivered SandHold settings when this
// node is enrolled in the org the cached document was signed for and the
// document names a node; ok=false otherwise (not enrolled, nothing cached, a
// departed org's row, or an org that offers no node). The body is
// re-checked against the contract on every read.
func (s *Store) ResolveOrgSandhold(ctx context.Context, enrolledOrgID string) (OrgSandhold, bool, error) {
	if s == nil || enrolledOrgID == "" {
		return OrgSandhold{}, false, nil
	}
	row, ok, err := s.GetOrgSandholdPolicy(ctx)
	if err != nil || !ok || row.OrgID != enrolledOrgID {
		return OrgSandhold{}, false, err
	}
	body, err := orgcontract.DecodeSandholdPolicyBody(row.Body)
	if err != nil {
		return OrgSandhold{}, false, fmt.Errorf("store.ResolveOrgSandhold: %w", err)
	}
	if len(body.Nodes) == 0 || body.Issuer == "" {
		return OrgSandhold{}, false, nil
	}
	return OrgSandhold{
		NodeURL: body.Nodes[0].URL, NodeName: body.Nodes[0].Name,
		Issuer: body.Issuer, TokenURL: body.TokenURL, Version: row.Version,
	}, true, nil
}
