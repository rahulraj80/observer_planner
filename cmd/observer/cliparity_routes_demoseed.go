//go:build !sbo_omit_demo

package main

import (
	"net/http"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/demo"
)

// cliparity_routes_demoseed.go: the route of `observer demoseed` (T23d,
// cliparity_routes_planner.go), Settings > Storage "Load demo data". It runs
// demo.Seed, the verb's own call: synthetic multi-user activity written into
// THIS database (re-running replaces only rows a previous seed wrote). The
// page asks for an explicit confirmation first, and the route refuses a body
// without confirm=true, as the verb's purge twins do. The verb is not
// guarded for an agent, so neither is the route.

func init() {
	cliTwinRouteFuncs = append(cliTwinRouteFuncs, demoSeedCLITwinRoutes)
	dashboardWebParity["POST /api/demo/seed"] = webParity{Verb: "demoseed"}
}

func demoSeedCLITwinRoutes(env cliTwinEnv) []dashapi.ExtraRoute {
	storage := dashapi.Section("settings").WithSettings("storage")
	return []dashapi.ExtraRoute{env.route("POST /api/demo/seed", "demoseed", storage, env.demoSeedHandler)}
}

func (env cliTwinEnv) demoSeedHandler(w http.ResponseWriter, r *http.Request) {
	body := struct {
		Days    int  `json:"days"`
		Future  int  `json:"future"`
		Users   int  `json:"users"`
		Confirm bool `json:"confirm"`
	}{Days: 5, Future: 20, Users: 30} // the verb's flag defaults
	if !cliTwinWrite(w, r, &body) {
		return
	}
	if !body.Confirm {
		cliTwinError(w, http.StatusBadRequest, "loads demo data into this database: send confirm=true (the page asks first)")
		return
	}
	if body.Days < 1 || body.Days > 90 || body.Future < 0 || body.Future > 90 || body.Users < 1 || body.Users > 30 {
		cliTwinError(w, http.StatusBadRequest, "days 1 to 90, future 0 to 90, users 1 to 30")
		return
	}
	if env.DB == nil {
		cliTwinError(w, http.StatusServiceUnavailable, "no database")
		return
	}
	res, err := demo.Seed(r.Context(), env.DB, demo.SeedOptions{Days: body.Days, FutureDays: body.Future, Users: body.Users})
	if err != nil {
		cliTwinError(w, http.StatusInternalServerError, "demoseed: "+err.Error())
		return
	}
	cliTwinOK(w, res)
}
