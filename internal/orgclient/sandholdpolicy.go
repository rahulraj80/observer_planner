package orgclient

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/orgcontract"
	"github.com/marmutapp/superbased-observer/internal/store"
)

// sandholdPolicyRail names this rail in cross-rail key-identity refusals.
const sandholdPolicyRail = "sandhold-policy"

// FetchOrgSandholdPolicy pulls the org's signed SandHold settings (GET
// /api/agent/sandhold-policy: the org's joined node addresses and its Agent
// Access token service, orgcontract/sandholdpolicy.go) and caches it
// node-side after verifying, in order: exactly one JSON value within the
// cap; issued for THIS node's org; the offered key agrees with the org
// identity the other rails and the enrolment pinned (orgpin.go); the Ed25519
// signature over the domain-tagged, org- and version-bound message; and a
// body that keeps the contract.
//
// The state rules are the display-policy rail's, with one addition:
//
//   - 200: a verified document newer than the cached one replaces it (a
//     signed EMPTY body included: the org offers no node, and the node
//     stops offering one); an older or equal version is not re-applied.
//   - 304 (the node sent the cached document's ETag and it is current):
//     nothing changes.
//   - 404 (a server without the rail, or an older server's page), every
//     other status, every transport error and every refused document leave
//     the cache UNTOUCHED: the node keeps its last verified settings.
//
// It rides the push cycle the node already runs, to the server it is
// enrolled with. Returns (true, nil) when a new version was cached.
func (c *Client) FetchOrgSandholdPolicy(ctx context.Context) (bool, error) {
	enr, err := c.store.LoadEnrolment(ctx)
	if err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: enrolment: %w", err)
	}
	if enr == nil {
		return false, ErrNotEnrolled
	}
	bearer, err := c.bearers.LoadBearer()
	if err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: bearer: %w", err)
	}
	cached, hasCached, err := c.store.GetOrgSandholdPolicy(ctx)
	if err != nil {
		return false, err
	}
	// A row signed for another org constrains nothing about THIS org.
	if hasCached && cached.OrgID != enr.OrgID {
		hasCached = false
	}
	url := strings.TrimRight(enr.OrgServerURL, "/") + orgcontract.SandholdPolicyPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if hasCached {
		req.Header.Set("If-None-Match", orgcontract.SandholdPolicyETag(cached.Version, cached.BodyHash))
	}
	resp, err := c.httpClient.Do(req)
	c.noteRenewalFromResponse(RenewalPathOther, resp, err)
	if err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		return false, nil
	}
	if c.classifyRail(sandholdPolicyRail, resp) == railReplyNotSupported {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: server returned %d", resp.StatusCode)
	}
	var doc orgcontract.SandholdPolicyDoc
	if err := orgcontract.DecodeCapped(resp.Body, maxOrgDocBytes, &doc); err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: decode: %w", err)
	}
	if doc.OrgID != enr.OrgID {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: document is for org %q, this node is enrolled with %q - refusing", doc.OrgID, enr.OrgID)
	}
	pinned := doc.PublicKey // first receipt: constrained by checkOrgKeyIdentity below
	repinned := false
	if hasCached {
		if cached.ServerPubkey != doc.PublicKey {
			if err := c.acceptOfferedKeyChange(ctx, sandholdPolicyRail, cached.ServerPubkey, doc.PublicKey); err != nil {
				return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: %w", err)
			}
			repinned = true
		} else {
			pinned = cached.ServerPubkey
		}
	}
	// Verify FIRST, then compare versions (T-655): a version is only a fact
	// once its signature holds.
	if err := c.checkOrgKeyIdentity(ctx, sandholdPolicyRail, doc.PublicKey); err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: %w", err)
	}
	if err := orgcontract.VerifySandholdPolicy(doc, enr.OrgID, pinned); err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: %w", err)
	}
	if hasCached && cached.Version >= doc.Version && !(repinned && doc.Version >= cached.Version) {
		return false, nil // already current (or an older document)
	}
	body, err := orgcontract.DecodeSandholdPolicyBody(doc.Body)
	if err != nil {
		return false, fmt.Errorf("orgclient.FetchOrgSandholdPolicy: %w", err)
	}
	if err := c.store.UpsertOrgSandholdPolicy(ctx, store.OrgSandholdPolicyRow{
		OrgID: doc.OrgID, Version: doc.Version, Body: doc.Body, BodyHash: doc.BodyHash,
		Signature: doc.Signature, ServerPubkey: pinned, ReceivedAt: time.Now().UTC(),
	}); err != nil {
		return false, err
	}
	if repinned || !hasCached {
		c.adoptEnrolmentKeyMaterial(ctx, pinned)
	}
	c.logger.Info("org sandhold policy cached", "version", doc.Version, "nodes", len(body.Nodes))
	return true, nil
}
