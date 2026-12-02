//go:build !sbo_omit_apps_sandbox && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sdkapptoken"
	"github.com/marmutapp/superbased-observer/internal/sdksandbox"
)

// sdk_sandbox_routes.go is the HTTP face of the SDK sandbox facility
// (sdk_sandbox.go). Two kinds of route:
//
// The app's routes (an app process, never a browser):
//
//   - POST   /api/sdk/app-token                     {name, scopes}: a pending token, once
//   - GET    /api/sdk/sandbox/status                where the app stands, its quota
//   - POST   /api/sdk/sandbox/boxes                 {profile, min_isolation, network, ttl_seconds, run_id}
//   - PUT    /api/sdk/sandbox/boxes/{id}/files      {files: [{path, content | content_b64, mode}]}
//   - GET    /api/sdk/sandbox/boxes/{id}/files?path=&max=
//   - POST   /api/sdk/sandbox/boxes/{id}/exec       {argv | code, runtime, stream, limits}
//   - DELETE /api/sdk/sandbox/boxes/{id}
//   - POST   /api/sdk/sandbox/run                   one-shot {code, runtime, files, profile, ...}
//
// Every one but the token request needs the app token (Authorization:
// Bearer sbat1_...) with sdk:sandbox, and every one refuses a request that
// carries a browser's marks (Origin, Referer, Sec-Fetch-Site, -Dest or -User): a web page
// must never drive a sandbox, even from this machine (SDKSBX-2). They are
// owner-local (the loopback listener only).
//
// The dashboard's routes (the Apps list on Terminals > Sandboxes):
//
//   - GET    /api/sdk/apps                          the apps, their asks and the connection
//   - POST   /api/sdk/apps/{id}/approve|deny|revoke
//   - POST   /api/sdk/apps/{id}/allow               {profile}: the ask rule's allow
//   - POST   /api/sdk/apps/{id}/consent             the data-leaves consent on a key connection
//   - DELETE /api/sdk/apps/{id}
//
// The writes need the confirm token and are a person's call: a write an AI
// agent's process sent is refused here and by guard rule R-165.

// sdkSandboxBodyMax bounds a request body (files carry up to
// MaxTotalBytes, base64 a third more).
const sdkSandboxBodyMax = sdksandbox.MaxTotalBytes*4/3 + 64<<10

// sdkSandboxRoutes are the facility's routes (nil when the observer dir
// cannot be found).
func sdkSandboxRoutes(configPath string, caller func(context.Context, netip.AddrPort, netip.AddrPort) (string, string)) []dashapi.ExtraRoute {
	dir, err := hostedObserverDir()
	if err != nil {
		return nil
	}
	s := newSDKSandbox(configPath, dir, sandholdCaller(caller))
	go func() {
		if !sdkSandboxActive(configPath) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		s.sweepLeftovers(ctx)
	}()
	return s.sdkRoutes()
}

// routes are the facility's routes over s.
func (s *sdkSandbox) sdkRoutes() []dashapi.ExtraRoute {
	sec := dashapi.Section("terminals")
	app := func(pattern string, h func(http.ResponseWriter, *http.Request, sdkAppRecord)) dashapi.ExtraRoute {
		return dashapi.ExtraRoute{Pattern: pattern, Capability: dashapi.CapabilityLocal, Handler: s.appGate(h)}
	}
	dash := func(pattern string, h http.HandlerFunc) dashapi.ExtraRoute {
		return dashapi.ExtraRoute{Pattern: pattern, Capability: dashapi.CapabilityLocal, Section: sec, Handler: s.dashGate(h)}
	}
	const sb = "/api/sdk/sandbox"
	return []dashapi.ExtraRoute{
		{Pattern: "POST /api/sdk/app-token", Capability: dashapi.CapabilityLocal, Handler: s.tokenHandler},
		app("GET "+sb+"/status", s.statusHandler),
		app("POST "+sb+"/boxes", s.createHandler),
		app("PUT "+sb+"/boxes/{id}/files", s.writeHandler),
		app("GET "+sb+"/boxes/{id}/files", s.readHandler),
		app("POST "+sb+"/boxes/{id}/exec", s.execHandler),
		app("DELETE "+sb+"/boxes/{id}", s.deleteHandler),
		app("POST "+sb+"/run", s.runHandler),
		dash("GET /api/sdk/apps", s.listHandler),
		dash("POST /api/sdk/apps/{id}/approve", s.decideHandler(sdkapptoken.EventApprove)),
		dash("POST /api/sdk/apps/{id}/deny", s.decideHandler(sdkapptoken.EventDeny)),
		dash("POST /api/sdk/apps/{id}/revoke", s.decideHandler(sdkapptoken.EventRevoke)),
		dash("POST /api/sdk/apps/{id}/allow", s.allowHandler(false)),
		dash("POST /api/sdk/apps/{id}/consent", s.allowHandler(true)),
		dash("DELETE /api/sdk/apps/{id}", s.removeHandler),
	}
}

// writeRefusal answers a refusal envelope.
func writeRefusal(w http.ResponseWriter, ref *sdksandbox.Refusal) {
	sdkJSON(w, ref.Status, map[string]any{"error": ref.Code, "message": ref.Message, "api_version": sdksandbox.APIVersion})
}

// sdkJSON answers JSON, never cached.
func sdkJSON(w http.ResponseWriter, status int, v any) {
	sandholdDashJSON(w, status, v, "")
}

// browserMarked reports a request a browser sent: an Origin, a Referer, or
// Sec-Fetch-Site, Sec-Fetch-Dest or Sec-Fetch-User (a browser sets them on
// every fetch and navigation, and a page cannot unset them). Not
// Sec-Fetch-Mode: Node's own fetch (undici) sends "Sec-Fetch-Mode: cors" on
// every request, so an SDK in Node carries it.
func browserMarked(r *http.Request) bool {
	for _, h := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Dest", "Sec-Fetch-User"} {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

// errBrowser refuses a browser.
var errBrowser = &sdksandbox.Refusal{Status: 403, Code: sdksandbox.CodeBrowserRefused, Message: "The sandbox routes answer apps, not web pages: this request came from a browser."}

// errOff answers while the component is off.
var errOff = &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeUnavailable, Message: "The SDK sandbox is off on this machine. Turn on the apps.sandbox component (it needs SandHold sandboxes) to use it."}

// appGate checks the component, the browser marks and the app token.
func (s *sdkSandbox) appGate(h func(http.ResponseWriter, *http.Request, sdkAppRecord)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if browserMarked(r) {
			writeRefusal(w, errBrowser)
			return
		}
		if !sdkSandboxActive(s.cfgPath) {
			writeRefusal(w, errOff)
			return
		}
		rec, ref := s.authorize(sdkapptoken.Bearer(r.Header.Get("Authorization")))
		if ref != nil {
			writeRefusal(w, ref)
			return
		}
		h(w, r, rec)
	}
}

// dashGate checks the component for the dashboard's routes, and for a write
// the confirm token and that no AI agent's process sent it.
func (s *sdkSandbox) dashGate(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !sdkSandboxActive(s.cfgPath) {
			writeRefusal(w, errOff)
			return
		}
		if r.Method != http.MethodGet {
			if !hostedConfirmed(w, r) || sandholdAgentRefused(w, r, s.caller) {
				return
			}
		}
		h(w, r)
	}
}

// readBody decodes a JSON body strictly.
func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, sdkSandboxBodyMax))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeRefusal(w, sdksandbox.BadRequest("The request body is not the JSON this route takes."))
		return false
	}
	return true
}

// tokenHandler mints a pending app token. Not authenticated (an app has
// nothing yet): it allows nothing until a person approves it, and the
// pending list is capped.
func (s *sdkSandbox) tokenHandler(w http.ResponseWriter, r *http.Request) {
	if browserMarked(r) {
		writeRefusal(w, errBrowser)
		return
	}
	if !sdkSandboxActive(s.cfgPath) {
		writeRefusal(w, errOff)
		return
	}
	var body struct {
		Name   string   `json:"name"`
		Scopes []string `json:"scopes"`
	}
	if !readBody(w, r, &body) {
		return
	}
	if len(body.Scopes) == 0 {
		body.Scopes = []string{sdkapptoken.ScopeSandbox}
	}
	tok, app, ref := s.requestToken(strings.TrimSpace(body.Name), body.Scopes)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusAccepted, map[string]any{
		"app_id": app.ID, "token": tok, "status": app.Status, "scopes": app.Scopes, "api_version": sdksandbox.APIVersion,
		"message": "Keep this token; it is shown once. A person approves the app on the Observer dashboard (Terminals > Sandboxes > Apps) before it can use a sandbox.",
	})
}

// statusHandler answers where the app stands.
func (s *sdkSandbox) statusHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	s.mu.Lock()
	s.reapLocked()
	u := s.usageLocked(rec)
	s.mu.Unlock()
	q := rec.Quota.Fill()
	sdkJSON(w, http.StatusOK, map[string]any{
		"app_id": rec.ID, "name": rec.Name, "status": rec.Status, "scopes": rec.Scopes, "backend": sdkSandboxBackend,
		"quota": q, "usage": map[string]int{"open_boxes": u.OpenBoxes, "runs_last_minute": u.RunsLastMinute, "box_minutes_today": u.BoxMinutesToday},
		"profiles_allowed": nonNil(rec.Profiles), "runtimes": sdksandbox.Runtimes(), "api_version": sdksandbox.APIVersion,
	})
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// createHandler creates a box.
func (s *sdkSandbox) createHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	var body sdksandbox.CreateRequest
	if !readBody(w, r, &body) {
		return
	}
	in, ref := sdksandbox.CheckCreate(body)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	box, ref := s.createBox(r.Context(), rec, in)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusCreated, map[string]any{"box": box, "api_version": sdksandbox.APIVersion})
}

// writeHandler writes files.
func (s *sdkSandbox) writeHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	var body sdksandbox.WriteFilesRequest
	if !readBody(w, r, &body) {
		return
	}
	files, ref := sdksandbox.CheckFiles(body.Files, base64.StdEncoding.DecodeString)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	if ref := s.writeFiles(r.Context(), rec.ID, r.PathValue("id"), files); ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusOK, map[string]any{"written": len(files), "api_version": sdksandbox.APIVersion})
}

// readHandler reads a file.
func (s *sdkSandbox) readHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	p, ref := sdksandbox.BoxPath(r.URL.Query().Get("path"))
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	max := int64(sdksandbox.MaxReadBytes)
	if v := r.URL.Query().Get("max"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeRefusal(w, sdksandbox.BadRequest("max must be a positive number of bytes."))
			return
		}
		max = min(n, max)
	}
	b, ref := s.readFile(r.Context(), rec.ID, r.PathValue("id"), p, max+1)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	truncated := int64(len(b)) > max
	if truncated {
		b = b[:max]
	}
	sdkJSON(w, http.StatusOK, map[string]any{
		"path": r.URL.Query().Get("path"), "content_b64": base64.StdEncoding.EncodeToString(b), "size": len(b),
		"truncated": truncated, "api_version": sdksandbox.APIVersion,
	})
}

// deleteHandler deletes a box.
func (s *sdkSandbox) deleteHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	if ref := s.deleteBox(r.Context(), rec.ID, r.PathValue("id")); ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusOK, map[string]any{"deleted": true, "api_version": sdksandbox.APIVersion})
}

// execHandler runs in a box; with stream, the output comes back as NDJSON
// events (stdout, stderr, then exit or error).
func (s *sdkSandbox) execHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	var body sdksandbox.ExecRequest
	if !readBody(w, r, &body) {
		return
	}
	ex, ref := sdksandbox.CheckExec(body)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	id := r.PathValue("id")
	if !ex.Stream {
		res, ref := s.run(r.Context(), rec, id, ex, nil)
		if ref != nil {
			writeRefusal(w, ref)
			return
		}
		sdkJSON(w, http.StatusOK, map[string]any{"result": res, "api_version": sdksandbox.APIVersion})
		return
	}
	if s.box(rec.ID, id) == nil {
		writeRefusal(w, errNoBox)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	bw := bufio.NewWriter(w)
	var mu sync.Mutex
	emit := func(ev sdksandbox.Event) {
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = bw.Write(append(b, '\n'))
		_ = bw.Flush()
		if flusher != nil {
			flusher.Flush()
		}
	}
	res, ref := s.run(r.Context(), rec, id, ex, func(stream string, chunk []byte) {
		emit(sdksandbox.Event{Type: stream, Data: string(chunk)})
	})
	if ref != nil {
		emit(sdksandbox.Event{Type: sdksandbox.EventError, Error: ref.Code, Message: ref.Message})
		return
	}
	// The output went out as it came; the exit event carries the rest.
	res.Stdout, res.Stderr = "", ""
	emit(sdksandbox.Event{Type: sdksandbox.EventExit, Result: &res})
}

// runHandler is the one-shot run.
func (s *sdkSandbox) runHandler(w http.ResponseWriter, r *http.Request, rec sdkAppRecord) {
	var body sdksandbox.RunCodeRequest
	if !readBody(w, r, &body) {
		return
	}
	in, ref := sdksandbox.CheckCreate(body.CreateRequest)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	ex, ref := sdksandbox.CheckExec(sdksandbox.ExecRequest{Code: body.Code, Runtime: body.Runtime, Limits: body.Limits})
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	var files []sdksandbox.File
	if len(body.Files) > 0 {
		if files, ref = sdksandbox.CheckFiles(body.Files, base64.StdEncoding.DecodeString); ref != nil {
			writeRefusal(w, ref)
			return
		}
	}
	res, ref := s.runCode(r.Context(), rec, in, files, ex)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusOK, map[string]any{"result": res, "api_version": sdksandbox.APIVersion})
}

// ---- the dashboard's routes ----------------------------------------------

// sdkAppView is one app on the dashboard: never the token or its hash.
type sdkAppView struct {
	ID              string           `json:"id"`
	Name            string           `json:"name"`
	Scopes          []string         `json:"scopes"`
	Status          string           `json:"status"`
	RequestedAt     string           `json:"requested_at"`
	DecidedAt       string           `json:"decided_at,omitempty"`
	Quota           sdksandbox.Quota `json:"quota"`
	ProfilesAllowed []string         `json:"profiles_allowed"`
	Asks            []string         `json:"asks"`
	OpenBoxes       int              `json:"open_boxes"`
	BoxMinutesToday int              `json:"box_minutes_today"`
	// ConsentNeeded: the connection is a key and the app's data-leaves
	// consent is missing or no longer matches.
	ConsentNeeded bool `json:"consent_needed"`
}

// listHandler lists the apps for the dashboard.
func (s *sdkSandbox) listHandler(w http.ResponseWriter, r *http.Request) {
	confirm := hostedConfirmToken(w, r)
	s.mu.Lock()
	f, err := s.load()
	s.mu.Unlock()
	if err != nil {
		writeRefusal(w, asRefusal(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	conn, cerr := s.connect(ctx)
	via, node, why := "", "", ""
	if cerr == nil {
		via, node = conn.via, conn.endpoint
	} else {
		why = sentence(cerr.Error())
	}
	out := make([]sdkAppView, 0, len(f.Apps))
	s.mu.Lock()
	s.reapLocked()
	for _, a := range f.Apps {
		v := sdkAppView{
			ID: a.ID, Name: a.Name, Scopes: a.Scopes, Status: string(a.Status), RequestedAt: a.RequestedAt.UTC().Format(time.RFC3339),
			Quota: a.Quota.Fill(), ProfilesAllowed: nonNil(a.Profiles), Asks: []string{},
			BoxMinutesToday: a.BoxMinutes[sandboxremote.DayOf(s.now())],
		}
		if !a.DecidedAt.IsZero() {
			v.DecidedAt = a.DecidedAt.UTC().Format(time.RFC3339)
		}
		for p := range s.asks[a.ID] {
			v.Asks = append(v.Asks, p)
		}
		sort.Strings(v.Asks)
		for _, b := range s.boxes {
			if b.App == a.ID {
				v.OpenBoxes++
			}
		}
		if cerr == nil && conn.via != "org" && a.Status == sdkapptoken.StatusApproved {
			v.ConsentNeeded = sandboxremote.CheckConsent(a.Consent, s.consentFacts(a.ID, conn)) != sandboxremote.ConsentOK
		}
		out = append(out, v)
	}
	s.mu.Unlock()
	sdkJSON(w, http.StatusOK, map[string]any{
		"apps": out, "via": via, "node": node, "connection_problem": why, "confirm_token": confirm,
		"data_leaves": via != "" && via != "org",
	})
}

// decideHandler approves, denies or revokes an app.
func (s *sdkSandbox) decideHandler(ev sdkapptoken.Event) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct{}
		if !readBody(w, r, &body) {
			return
		}
		if ref := s.decide(r.Context(), r.PathValue("id"), ev); ref != nil {
			writeRefusal(w, ref)
			return
		}
		sdkJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// allowHandler records a profile allow or the data-leaves consent.
func (s *sdkSandbox) allowHandler(consent bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Profile string `json:"profile"`
		}
		if !readBody(w, r, &body) {
			return
		}
		profile := strings.TrimSpace(body.Profile)
		if profile == sdksandbox.DefaultProfileKey {
			profile = ""
		}
		if !consent && profile != "" {
			if _, ref := sdksandbox.CheckCreate(sdksandbox.CreateRequest{Profile: profile}); ref != nil {
				writeRefusal(w, ref)
				return
			}
		}
		if ref := s.allow(r.Context(), r.PathValue("id"), profile, consent); ref != nil {
			writeRefusal(w, ref)
			return
		}
		sdkJSON(w, http.StatusOK, map[string]any{"ok": true})
	}
}

// removeHandler forgets a denied or revoked app.
func (s *sdkSandbox) removeHandler(w http.ResponseWriter, r *http.Request) {
	if ref := s.remove(r.PathValue("id")); ref != nil {
		writeRefusal(w, ref)
		return
	}
	sdkJSON(w, http.StatusOK, map[string]any{"ok": true})
}
