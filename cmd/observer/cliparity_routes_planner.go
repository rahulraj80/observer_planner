package main

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// cliparity_routes_planner.go: the routes of this fork's own verbs that had
// none (T23d, Rahul 2026-12-07: "anything that we do on console, we should
// also be able to do via the web UI"): `observer llm list|setup|remove`
// (Settings > LLM analysis) and `observer kinds stats|backfill` (Settings >
// Backfill). `observer demoseed` is cliparity_routes_demoseed.go (build tag
// sbo_omit_demo leaves it out). Each handler runs the verb's own function
// (llmConnectionRows, llmSetupLocal, llmRemoveConnection, kindsStats,
// kindsBackfill). None of these verbs is guarded for an agent (no R-165,
// R-167 or R-168 row), so neither is its route. No route here takes an API
// key: `llm setup` adds keyless loopback servers only, and a key is saved
// through PUT /api/config/llm/key/<id>, which never answers with it.

func init() {
	cliTwinRouteFuncs = append(cliTwinRouteFuncs, plannerCLITwinRoutes)
	for pattern, row := range map[string]webParity{
		"GET /api/config/llm/connections": {Verb: "llm list"},
		"POST /api/config/llm/setup":      {Verb: "llm setup"},
		"POST /api/config/llm/remove":     {Verb: "llm remove"},
		"GET /api/kinds/stats":            {Verb: "kinds stats"},
		"POST /api/kinds/backfill":        {Verb: "kinds backfill"},
	} {
		dashboardWebParity[pattern] = row
	}
}

func plannerCLITwinRoutes(env cliTwinEnv) []dashapi.ExtraRoute {
	settings := dashapi.Section("settings")
	llm, backfill := settings.WithSettings("intelligence"), settings.WithSettings("backfill")
	return []dashapi.ExtraRoute{
		env.route("GET /api/config/llm/connections", "llm list", llm, env.llmListHandler),
		env.route("POST /api/config/llm/setup", "llm setup", llm, env.llmSetupHandler),
		env.route("POST /api/config/llm/remove", "llm remove", llm, env.llmRemoveHandler),
		env.route("GET /api/kinds/stats", "kinds stats", backfill, env.kindsStatsHandler),
		env.route("POST /api/kinds/backfill", "kinds backfill", backfill, env.kindsBackfillHandler),
	}
}

// llmConfig loads config.toml the way the llm verbs do (loadLLMConfig).
func (env cliTwinEnv) llmConfig(w http.ResponseWriter) (string, config.Config, bool) {
	path, cfg, err := loadLLMConfig(env.ConfigPath)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return "", config.Config{}, false
	}
	return path, cfg, true
}

// ---- llm list | setup | remove -------------------------------------------------

func (env cliTwinEnv) llmListHandler(w http.ResponseWriter, _ *http.Request) {
	path, cfg, ok := env.llmConfig(w)
	if !ok {
		return
	}
	cliTwinOK(w, map[string]any{"connections": llmConnectionRows(cfg), "config": path})
}

func (env cliTwinEnv) llmSetupHandler(w http.ResponseWriter, r *http.Request) {
	var body struct{}
	if !cliTwinWrite(w, r, &body) {
		return
	}
	path, cfg, ok := env.llmConfig(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := llmSetupLocal(ctx, path, cfg)
	if err != nil {
		cliTwinError(w, http.StatusBadRequest, err.Error())
		return
	}
	cliTwinOK(w, res)
}

func (env cliTwinEnv) llmRemoveHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if !cliTwinWrite(w, r, &body) {
		return
	}
	id := strings.TrimSpace(body.ID)
	if id == "" {
		cliTwinError(w, http.StatusBadRequest, "id is required")
		return
	}
	path, cfg, ok := env.llmConfig(w)
	if !ok {
		return
	}
	if _, exists := cfg.LLM.Connections[id]; !exists {
		cliTwinError(w, http.StatusNotFound, "no connection "+id+" - nothing removed")
		return
	}
	if err := llmRemoveConnection(path, cfg, id); err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cliTwinOK(w, map[string]any{"removed": id, "config": path})
}

// ---- kinds stats | backfill ----------------------------------------------------

func (env cliTwinEnv) kindsStatsHandler(w http.ResponseWriter, r *http.Request) {
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	stats, total, err := kindsStats(r.Context(), env.DB)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cliTwinOK(w, map[string]any{"total": total, "by_kind": stats})
}

func (env cliTwinEnv) kindsBackfillHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Since  string `json:"since"`
		Batch  int    `json:"batch"`
		DryRun bool   `json:"dry_run"`
	}
	if !cliTwinWrite(w, r, &body) {
		return
	}
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	opts := kindsBackfillOptions{Batch: body.Batch, DryRun: body.DryRun}
	if s := strings.TrimSpace(body.Since); s != "" {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			cliTwinError(w, http.StatusBadRequest, "since: an RFC 3339 time (2026-12-01T00:00:00Z)")
			return
		}
		opts.Since = &t
	}
	if opts.Batch < 0 || opts.Batch > 100000 {
		cliTwinError(w, http.StatusBadRequest, "batch: 1 to 100000 rows (0 = the verb's 1000)")
		return
	}
	res, err := kindsBackfill(r.Context(), env.DB, opts, nil)
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, err.Error())
		return
	}
	cliTwinOK(w, res)
}
