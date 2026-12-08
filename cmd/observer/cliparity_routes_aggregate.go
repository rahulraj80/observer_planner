//go:build !sbo_omit_egress_aggregate_share

package main

import (
	"errors"
	"net/http"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/aggregate"
	"github.com/marmutapp/superbased-observer/internal/aggregateclient"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// cliparity_routes_aggregate.go: the T18.3 routes of `observer aggregate
// preview|enable|disable|submit` (cliparity_routes.go), for the You page's
// community sharing card beside GET /api/me/aggregate-share (`aggregate
// status`). Each runs the verb's own function: the collector's Preview,
// aggregateEnable, aggregateDisable, aggregateSubmitMonth.
//
// Enabling is a consent and a send shares data, so, like the usage telemetry
// switch (telemetry_dashboard.go), both refuse a request an AI agent opened:
// only a person agrees to share. Enabling also needs the digest of the exact
// disclosure the page showed (the one the receipt pins), so a stale page
// cannot agree to words it never displayed. Stopping and a dry run share
// nothing and stay open.

func init() {
	cliTwinRouteFuncs = append(cliTwinRouteFuncs, aggregateCLITwinRoutes)
	for pattern, verb := range map[string]string{
		"GET /api/me/aggregate-share/preview":  "aggregate preview",
		"POST /api/me/aggregate-share/enable":  "aggregate enable",
		"POST /api/me/aggregate-share/disable": "aggregate disable",
		"POST /api/me/aggregate-share/submit":  "aggregate submit",
	} {
		dashboardWebParity[pattern] = webParity{Verb: verb}
	}
}

func aggregateCLITwinRoutes(env cliTwinEnv) []dashapi.ExtraRoute {
	you := dashapi.Section("you")
	return []dashapi.ExtraRoute{
		env.route("GET /api/me/aggregate-share/preview", "aggregate preview", you, env.aggregatePreviewHandler),
		env.route("POST /api/me/aggregate-share/enable", "aggregate enable", you, env.aggregateEnableHandler),
		env.route("POST /api/me/aggregate-share/disable", "aggregate disable", you, env.aggregateDisableHandler),
		env.route("POST /api/me/aggregate-share/submit", "aggregate submit", you, env.aggregateSubmitHandler),
	}
}

// agentRefused answers 403 agent_initiated when an AI agent opened the
// request (env.Caller, the telemetry switch's check) and reports whether it
// did.
func (env cliTwinEnv) agentRefused(w http.ResponseWriter, r *http.Request, what string) bool {
	if env.Caller == nil {
		return false
	}
	client, server := telemetryRequestEnds(r)
	if who, _ := env.Caller(r.Context(), client, server); who == dashapi.InitiatorAgent {
		cliTwinJSON(w, http.StatusForbidden, map[string]string{
			"error": "An AI agent asked to " + what + ". Only a person does that.",
			"code":  "agent_initiated",
		})
		return true
	}
	return false
}

// aggregatePreviewView is `aggregate preview`: the exact submission, the
// summary the verb prints around it, and the disclosure `enable` shows.
type aggregatePreviewView struct {
	Submission     aggregate.Submission `json:"submission"`
	Enabled        bool                 `json:"enabled"`
	Endpoint       string               `json:"endpoint"`
	TurnsAccurate  int64                `json:"turns_accurate"`
	TurnsEstimated int64                `json:"turns_estimated"`
	CostAccurate   float64              `json:"cost_usd_accurate"`
	CostEstimated  float64              `json:"cost_usd_estimated"`
	Disclosure     string               `json:"disclosure"`
	DisclosureHash string               `json:"disclosure_hash"`
}

// aggregateMonthStatus maps a collector error: a month that is not a
// finalized UTC month is the caller's.
func aggregateMonthStatus(err error) int {
	if strings.Contains(err.Error(), "month") {
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func (env cliTwinEnv) aggregatePreviewHandler(w http.ResponseWriter, r *http.Request) {
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	cfg, err := env.config()
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	col, err := newAggregateCollector(cfg, env.DB)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	sub, err := col.Preview(r.Context(), strings.TrimSpace(r.URL.Query().Get("month")))
	if err != nil {
		cliTwinError(w, aggregateMonthStatus(err), err.Error())
		return
	}
	disclosure := disclosureText(cfg.AggregateShare.Endpoint)
	out := aggregatePreviewView{
		Submission: sub, Enabled: cfg.AggregateShare.Enabled, Endpoint: cfg.AggregateShare.Endpoint,
		Disclosure: disclosure, DisclosureHash: aggregate.HashDisclosure(disclosure),
	}
	if out.Submission.Cells == nil {
		out.Submission.Cells = []aggregate.Cell{}
	}
	for _, c := range sub.Cells {
		out.TurnsAccurate += c.TurnsAcc
		out.TurnsEstimated += c.TurnsEst
		out.CostAccurate += c.CostUSDAcc
		out.CostEstimated += c.CostUSDEst
	}
	cliTwinOK(w, out)
}

// aggregateEnableBody is `aggregate enable`: the digest of the disclosure the
// page showed (the CLI's typed yes after printing it).
type aggregateEnableBody struct {
	DisclosureHash string `json:"disclosure_hash"`
}

func (env cliTwinEnv) aggregateEnableHandler(w http.ResponseWriter, r *http.Request) {
	var body aggregateEnableBody
	if !cliTwinWrite(w, r, &body) {
		return
	}
	if env.agentRefused(w, r, "turn on community aggregate sharing") {
		return
	}
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	cfg, err := env.config()
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	disclosure := disclosureText(cfg.AggregateShare.Endpoint)
	if strings.TrimSpace(body.DisclosureHash) != aggregate.HashDisclosure(disclosure) {
		cliTwinJSON(w, http.StatusConflict, map[string]string{
			"error": "the disclosure changed since the page showed it; read it again before agreeing",
			"code":  "disclosure_changed",
		})
		return
	}
	// The verb shows the preview before it asks; a month that cannot be
	// built stops it there, and here.
	col, err := newAggregateCollector(cfg, env.DB)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, err := col.Preview(r.Context(), ""); err != nil {
		cliTwinError(w, aggregateMonthStatus(err), err.Error())
		return
	}
	if err := aggregateEnable(r.Context(), env.ConfigPath, cfg, env.DB, aggregate.ActorInteractive, disclosure); err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cliTwinOK(w, map[string]any{"enabled": true, "actor": aggregate.ActorInteractive})
}

func (env cliTwinEnv) aggregateDisableHandler(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !cliTwinWrite(w, r, &body) {
		return
	}
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	if err := aggregateDisable(r.Context(), env.ConfigPath, env.DB); err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cliTwinOK(w, map[string]any{
		"enabled": false,
		"note":    "Future sharing stopped. Records already accepted are anonymous and cannot be found or deleted one by one.",
	})
}

// aggregateSubmitBody is `aggregate submit [--month M] [--dry-run]`.
type aggregateSubmitBody struct {
	Month  string `json:"month"`
	DryRun bool   `json:"dry_run"`
}

// aggregateSubmitView is one submission's outcome (aggregatesvc.Result
// without the payload, which preview shows).
type aggregateSubmitView struct {
	Month        string `json:"month"`
	Status       string `json:"status"`
	SubmissionID string `json:"submission_id,omitempty"`
	Endpoint     string `json:"endpoint,omitempty"`
	Cells        int    `json:"cells"`
	Bytes        int    `json:"bytes"`
	Attempts     int    `json:"attempts"`
	Sent         bool   `json:"sent"`
	DryRun       bool   `json:"dry_run"`
	Skipped      string `json:"skipped,omitempty"`
}

func (env cliTwinEnv) aggregateSubmitHandler(w http.ResponseWriter, r *http.Request) {
	var body aggregateSubmitBody
	if !cliTwinWrite(w, r, &body) {
		return
	}
	if !body.DryRun && env.agentRefused(w, r, "send the community aggregate") {
		return
	}
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	cfg, err := env.config()
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	col, err := newAggregateCollector(cfg, env.DB)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	res, err := aggregateSubmitMonth(r.Context(), col, strings.TrimSpace(body.Month), body.DryRun)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, aggregateclient.ErrNotConsented):
			status = http.StatusConflict
		case strings.Contains(err.Error(), "month"):
			status = http.StatusBadRequest
		}
		cliTwinError(w, status, err.Error())
		return
	}
	cliTwinOK(w, aggregateSubmitView{
		Month: res.Month, Status: string(res.Status), SubmissionID: res.SubmissionID, Endpoint: res.Endpoint,
		Cells: res.Cells, Bytes: res.Bytes, Attempts: res.Attempts, Sent: res.Sent, DryRun: res.DryRun, Skipped: res.Skipped,
	})
}
