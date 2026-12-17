package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/marmutapp/superbased-observer/internal/cloudgateway"
	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/telemetry"
	"github.com/marmutapp/superbased-observer/internal/telemetry/contract"
)

// telemetry_cloudlane.go is the cloud telemetry lane's wiring (telemetry plan
// Step 5.2). It reaches the network only through cloudgateway.
//
// Fork delta (Rahul, 2026-12-14 ruling, decision
// baseline-telemetry-default-everywhere): every edition ships the telemetry
// sender, so this file and the lane's other files (telemetry_cloudcmd.go,
// telemetry_legacykey.go, telemetry_link_cloud.go, telemetry_view_cloud.go)
// carry no build tag. Upstream builds them only without
// sbo_omit_cloud_intelligence and swaps in omit twins, which left the minimal
// and managed editions without a sender; here the cloud packages the lane
// needs (cloudgateway, cloudclient, cloudpop, cloudcred) are core, and
// cloud.intelligence keeps only its own code (the evidence builder and the
// `observer cloud` verbs). TestEveryEditionLinksTheTelemetrySender
// (tests/invariant) fails if a sync brings the tag back.

// cloudCredDir resolves the credential-store fallback directory (~/.observer),
// derived from the configured DB path so it tracks a custom --config. It is
// here, not in cloud.go, because the telemetry lane uses it in every edition.
func cloudCredDir(cfg config.Config) string {
	return filepath.Dir(cfg.Observer.DBPath)
}

// newCloudSender opens the consent-gated lane; its consent is the live
// decision (telemetryLiveConsent): the collector's tier while telemetry is
// permitted, off otherwise.
func newCloudSender(cfg config.Config, consent func() string, collector *telemetry.Collector, logger *slog.Logger) (telemetrySender, error) {
	lane, err := openTelemetryLane(cfg, consent)
	if err != nil {
		return nil, err
	}
	return &cloudSender{cfg: cfg, lane: lane, collector: collector, logger: logger}, nil
}

// openTelemetryLane opens the consent-gated cloud telemetry lane at the
// configured endpoint, sharing the cloud device key store.
func openTelemetryLane(cfg config.Config, consent cloudgateway.TelemetryConsent) (*cloudgateway.TelemetryLane, error) {
	gw, err := cloudgateway.Open(cloudgateway.Options{
		CredDir: cloudCredDir(cfg),
		BaseURL: trimRight(cfg.Telemetry.EffectiveEndpoint(), "/"),
	})
	if err != nil {
		return nil, fmt.Errorf("telemetry: open cloud gateway: %w", err)
	}
	lane, err := gw.Telemetry(consent)
	if err != nil {
		return nil, fmt.Errorf("telemetry: open cloud lane: %w", err)
	}
	return lane, nil
}

// cloudSender is the hosted cloud lane.
type cloudSender struct {
	cfg       config.Config
	lane      *cloudgateway.TelemetryLane
	collector *telemetry.Collector
	logger    *slog.Logger
}

// prepare deletes what an earlier version sent under the device key itself
// (TEL-S3: nothing is sent under the new key until that record is gone),
// exchanges (first sight creates the server install), adopts the
// server-derived install id locally, and makes the server hold the local tier.
func (c *cloudSender) prepare(ctx context.Context) error {
	if _, found, err := settleLegacyTelemetry(ctx, c.cfg, legacyDelete, false); err != nil {
		return err
	} else if found && c.logger != nil {
		c.logger.Info("telemetry: deleted the record an earlier version sent under this machine's device key")
	}
	iid, err := c.lane.InstallID(ctx)
	if err != nil {
		return cloudStopErr(err)
	}
	// The exchange created (or reached) the server's record for this
	// machine: from now on `consent off` tells the server (TEL-2).
	markTelemetryCloudRegistered(c.cfg, time.Now())
	if err := c.collector.AdoptInstallID(ctx, iid); err != nil {
		return err
	}
	tier := contract.EffectiveTier(c.collector.Tier())
	digest := ""
	if tier == contract.TierDeep {
		digest = contract.DeepDisclosureDigest()
	}
	return cloudStopErr(c.lane.SyncTier(ctx, tier, digest))
}

// cloudStopErr marks a cloud-lane refusal that tells this install to stop
// (403, 410: telemetry.ErrServerStop) and returns any other error as is.
func cloudStopErr(err error) error {
	if err == nil {
		return nil
	}
	if status, code, ok := cloudgateway.TelemetryErrorCode(err); ok && telemetry.StopStatus(status) {
		return fmt.Errorf("telemetry: %w (http %d %s): %w", telemetry.ErrServerStop, status, code, err)
	}
	return err
}

func (c *cloudSender) maxTier(ctx context.Context) (string, bool) {
	cfg, err := c.lane.Config(ctx)
	if err != nil {
		return "", false
	}
	return cfg.MaxTier, true
}

func (c *cloudSender) send(ctx context.Context, env *contract.Envelope) (*telemetry.IngestResponse, error) {
	body, err := telemetry.EncodeEnvelope(env)
	if err != nil {
		return nil, fmt.Errorf("telemetry: %w", err)
	}
	ack, err := c.lane.Send(ctx, body)
	if err != nil {
		return nil, mapCloudTelemetryErr(err)
	}
	return &telemetry.IngestResponse{Accepted: ack.Accepted, LastSeq: ack.LastSeq, Duplicate: ack.Duplicate}, nil
}

// mapCloudTelemetryErr folds a cloud-lane refusal onto the closed error
// vocabulary the loop acts on: schema-class refusals are permanent (the batch
// is dropped), everything else is transient (back off, retry the same rows).
func mapCloudTelemetryErr(err error) error {
	if errors.Is(err, cloudgateway.ErrTelemetryNotConsented) {
		return fmt.Errorf("telemetry: %w: %w", contract.ErrConsentMissing, err)
	}
	status, code, ok := cloudgateway.TelemetryErrorCode(err)
	if !ok {
		return fmt.Errorf("telemetry: cloud send: %w", err)
	}
	switch {
	case status == http.StatusTooManyRequests:
		return fmt.Errorf("telemetry: %w (http 429)", contract.ErrRateLimited)
	case status == http.StatusUnauthorized:
		return fmt.Errorf("telemetry: %w (http 401)", contract.ErrInstallRevoked)
	case status == http.StatusForbidden && code == "consent_missing":
		return fmt.Errorf("telemetry: %w: %w (http 403)", telemetry.ErrServerStop, contract.ErrConsentMissing)
	case status == http.StatusForbidden:
		// install_mismatch / install_revoked: the server refuses this
		// install; stop until the consent or config changes or a restart
		// (TEL-S4), whose prepare re-adopts the install id.
		return fmt.Errorf("telemetry: %w: %w (http 403 %s)", telemetry.ErrServerStop, contract.ErrInstallRevoked, code)
	case status == http.StatusGone:
		return fmt.Errorf("telemetry: %w (http 410 %s)", telemetry.ErrServerStop, code)
	case status == http.StatusServiceUnavailable:
		return fmt.Errorf("telemetry: cloud ingest unavailable (%s)", code)
	case status >= 400 && status < 500:
		return fmt.Errorf("telemetry: %w (http %d %s)", contract.ErrBadSchema, status, code)
	default:
		return fmt.Errorf("telemetry: cloud server error http %d", status)
	}
}

// cloudConsentSync records a consent change on the hosted cloud lane (the
// default destination; a node with a reporter install token uses the
// reporter endpoints above). Raising or keeping a tier syncs it; withdrawing
// (off) is the user's own withdrawal and purges deep-only events.
//
// TEL-2: nothing reaches the network while the kill switch is on, and
// withdrawing on a machine the server holds no record for is local only:
// reaching the server would create the record the person means to refuse.
func cloudConsentSync(cfg config.Config, tier string) error {
	off := contract.EffectiveTier(tier) == contract.TierOff
	if off && !telemetryCloudRegistered(cfg) && !telemetryLegacyRecordPending(cfg) {
		return nil
	}
	if config.TelemetryKillSwitchActive() {
		return errTelemetryKillSwitch
	}
	lane, err := openTelemetryLane(cfg, func() string {
		if config.TelemetryKillSwitchActive() {
			return contract.TierOff
		}
		return tier
	})
	if err != nil {
		return err
	}
	ctx := context.Background()
	if off {
		// A record an earlier version left under the device key itself is
		// withdrawn too, as v1.49.1 would have (TEL-S3).
		if _, _, err := settleLegacyTelemetry(ctx, cfg, legacyWithdraw, false); err != nil {
			return err
		}
		if !telemetryCloudRegistered(cfg) {
			return nil
		}
		err := lane.OwnWithdraw(ctx)
		if errors.Is(err, cloudgateway.ErrTelemetryNotRegistered) {
			clearTelemetryCloudRegistered(cfg) // nothing held: nothing to tell
			return nil
		}
		return err
	}
	digest := ""
	if tier == contract.TierDeep {
		digest = contract.DeepDisclosureDigest()
	}
	if err := lane.SyncTier(ctx, contract.EffectiveTier(tier), digest); err != nil {
		return err
	}
	markTelemetryCloudRegistered(cfg, time.Now())
	return nil
}
