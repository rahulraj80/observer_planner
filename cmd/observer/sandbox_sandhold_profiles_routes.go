//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_profiles_routes.go is the Profiles section of Terminals >
// Sandboxes (SandHold decision 2026-12-01): the connected node's sandbox
// profiles, listed, read, saved, duplicated and deleted over the connection
// this machine already has (a stored key or
// SANDHOLD_API_KEY). SandHold keeps them; Observer keeps nothing but the
// default profile's name ([terminal.sandbox.hosted.sandhold].template).
//
//   - GET    /api/terminal/sandbox/sandhold/profiles          the list, and the default
//   - GET    /api/terminal/sandbox/sandhold/profiles/{name}   one, with its ETag
//   - PUT    /api/terminal/sandbox/sandhold/profiles/{name}   {setup, about, shared, etag}: etag "" creates
//   - DELETE /api/terminal/sandbox/sandhold/profiles/{name}   {etag}
//   - POST   /api/terminal/sandbox/sandhold/profiles/{name}/duplicate {to}
//   - GET    /api/terminal/sandbox/sandhold/secrets           the org's secrets: names, hosts, bound
//     (2026-12-02; the editor's secret picker; values never reach Observer,
//     and setting one is the portal's or `observer sandbox secrets set`)
//
// The rules of the other SandHold routes hold: every route is owner-local, a
// GET needs the confirm token's header and a write the token with a JSON
// body; the key or token never reaches the browser (sandholdDashJSON scrubs
// every answer). Creating, changing, duplicating and deleting a profile is
// a person's call: a write an AI agent's process sent is refused here (and
// by guard rule R-165), while choosing a profile for a launch stays open to
// agents. Every write is conditional, so an edit made elsewhere comes back
// as 409 profile_changed with "reload", never a silent overwrite; the node
// re-checks every save against the org's rules.

// sandholdProfileBodyMax bounds a save's body.
const sandholdProfileBodyMax = 64 << 10

// sandholdProfilesRoutes are the Profiles section's routes.
func sandholdProfilesRoutes(configPath string, caller sandholdCaller) []dashapi.ExtraRoute {
	sec := dashapi.Section("terminals")
	const base = "/api/terminal/sandbox/sandhold/profiles"
	return []dashapi.ExtraRoute{
		{Pattern: "GET " + base, Capability: dashapi.CapabilityLocal, Section: sec, Handler: func(w http.ResponseWriter, r *http.Request) {
			sandholdProfilesListHandler(w, r, configPath)
		}},
		{Pattern: "GET " + base + "/{name}", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdProfileGetHandler},
		{Pattern: "PUT " + base + "/{name}", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdProfileSaveHandler(caller)},
		{Pattern: "DELETE " + base + "/{name}", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdProfileDeleteHandler(caller)},
		{Pattern: "POST " + base + "/{name}/duplicate", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdProfileDuplicateHandler(caller)},
		{Pattern: "GET /api/terminal/sandbox/sandhold/secrets", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdSecretsListHandler},
	}
}

// sandholdSecretsListHandler answers the org's secrets with their hosts and
// bound state, for the profile editor's secret picker (never a value).
func sandholdSecretsListHandler(w http.ResponseWriter, r *http.Request) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	list, err := c.ListSecrets(ctx)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	if list == nil {
		list = []sandhold.Secret{}
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "secrets": list}, key)
}

// sandholdDefaultProfile is [terminal.sandbox.hosted.sandhold].template
// under the config at cfgPath ("" when none or unreadable).
var sandholdDefaultProfile = func(cfgPath string) string {
	cfg, _, err := config.LoadGovernance(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cfg.Terminal.Sandbox.Hosted.SandHold.Template)
}

// sandholdProfileWriteRefused refuses a profile write an AI agent's process
// sent: profiles decide what every later sandbox gets (its isolation,
// network, packages and secrets), so only a person changes them.
func sandholdProfileWriteRefused(w http.ResponseWriter, r *http.Request, caller sandholdCaller) bool {
	if caller == nil {
		return false
	}
	client, server := sandholdRequestEnds(r)
	if who, _ := caller(r.Context(), client, server); who != dashapi.InitiatorAgent {
		return false
	}
	sandholdDashJSON(w, http.StatusForbidden, map[string]string{
		"error": "An AI agent asked to change a SandHold profile. Only a person creates, changes or deletes profiles.",
		"fix":   "Make the change yourself in Terminals > Sandboxes > Profiles. An agent may still start a sandbox from an existing profile.",
		"code":  "agent_initiated",
	}, "")
	return true
}

// sandholdProfileName reads and checks the {name} path value.
func sandholdProfileName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if !sandhold.ValidProfileName(name) {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "a profile's name is lowercase letters, digits and dashes, at most 40 characters"}, "")
		return "", false
	}
	return name, true
}

// sandholdWriteProfileError writes a failed profile call: a conflict as 409
// with the code the page branches on, the rest as sandholdWriteNodeError.
func sandholdWriteProfileError(w http.ResponseWriter, err error, key string) {
	var ae *sandhold.APIError
	_ = errors.As(err, &ae)
	msg, fix := sandhold.PlainLine(err.Error()), ""
	if ae != nil {
		msg, fix = sandhold.PlainLine(ae.Msg), sandhold.PlainLine(ae.Fix)
	}
	switch {
	case errors.Is(err, sandhold.ErrProfileChanged):
		if fix == "" {
			fix = "reload the profile and make your change again"
		}
		sandholdDashJSON(w, http.StatusConflict, map[string]string{"error": msg, "fix": fix, "code": sandhold.CodeProfileChanged}, key)
	case errors.Is(err, sandhold.ErrProfileExists):
		sandholdDashJSON(w, http.StatusConflict, map[string]string{"error": msg, "fix": fix, "code": sandhold.CodeProfileExists}, key)
	case ae == nil && !errors.Is(err, sandhold.ErrUnreachable):
		// Refused before it went out (a bound Observer checks).
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": msg}, key)
	default:
		sandholdWriteNodeError(w, err, key)
	}
}

func sandholdProfilesListHandler(w http.ResponseWriter, r *http.Request, configPath string) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	ps, err := c.ListProfiles(ctx)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	if ps == nil {
		ps = []sandhold.Profile{}
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "profiles": ps, "default": sandholdDefaultProfile(configPath)}, key)
}

func sandholdProfileGetHandler(w http.ResponseWriter, r *http.Request) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	name, ok := sandholdProfileName(w, r)
	if !ok {
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	p, err := c.GetProfile(ctx, name)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "profile": p}, key)
}

// sandholdProfileSaveBody is a save from the page: the profile and the
// ETag it was read with ("" for a new one).
type sandholdProfileSaveBody struct {
	Setup  sandhold.ProfileSetup `json:"setup"`
	About  string                `json:"about"`
	Shared bool                  `json:"shared"`
	ETag   string                `json:"etag"`
}

// sandholdReadJSON decodes a bounded JSON body that holds no unknown field.
func sandholdReadJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, sandholdProfileBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the request body is not the JSON expected"}, "")
		return false
	}
	return true
}

func sandholdProfileSaveHandler(caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdProfileWriteRefused(w, r, caller) {
			return
		}
		name, ok := sandholdProfileName(w, r)
		if !ok {
			return
		}
		var b sandholdProfileSaveBody
		if !sandholdReadJSON(w, r, &b) {
			return
		}
		in := sandhold.ProfileSave{Setup: b.Setup, About: strings.TrimSpace(b.About), Shared: b.Shared}
		if msg := in.Problem(); msg != "" {
			sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": msg}, "")
			return
		}
		c, key, ok := sandholdAdviseClient(w)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
		defer cancel()
		p, err := c.SaveProfile(ctx, name, in, strings.TrimSpace(b.ETag))
		if err != nil {
			sandholdWriteProfileError(w, err, key)
			return
		}
		status := http.StatusOK
		if b.ETag == "" {
			status = http.StatusCreated
		}
		sandholdDashJSON(w, status, map[string]any{"node": c.URL, "profile": p}, key)
	}
}

func sandholdProfileDeleteHandler(caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdProfileWriteRefused(w, r, caller) {
			return
		}
		name, ok := sandholdProfileName(w, r)
		if !ok {
			return
		}
		var b struct {
			ETag string `json:"etag"`
		}
		if !sandholdReadJSON(w, r, &b) {
			return
		}
		c, key, ok := sandholdAdviseClient(w)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
		defer cancel()
		if err := c.DeleteProfile(ctx, name, strings.TrimSpace(b.ETag)); err != nil {
			sandholdWriteProfileError(w, err, key)
			return
		}
		sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "deleted": name}, key)
	}
}

func sandholdProfileDuplicateHandler(caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdProfileWriteRefused(w, r, caller) {
			return
		}
		name, ok := sandholdProfileName(w, r)
		if !ok {
			return
		}
		var b struct {
			To string `json:"to"`
		}
		if !sandholdReadJSON(w, r, &b) {
			return
		}
		to := strings.TrimSpace(b.To)
		if !sandhold.ValidProfileName(to) {
			sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "name the copy with lowercase letters, digits and dashes, at most 40 characters"}, "")
			return
		}
		c, key, ok := sandholdAdviseClient(w)
		if !ok {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
		defer cancel()
		p, err := c.DuplicateProfile(ctx, name, to)
		if err != nil {
			sandholdWriteProfileError(w, err, key)
			return
		}
		sandholdDashJSON(w, http.StatusCreated, map[string]any{"node": c.URL, "profile": p}, key)
	}
}
