//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_profiles_routes_test.go pins the Profiles section's
// routes against a fake node reached with an environment key: the key goes
// only to the node and never back to the browser; writes are conditional
// (If-None-Match on a create, If-Match with the ETag on an edit or delete)
// and a conflict comes back as 409 with "reload"; an agent's write is
// refused before the node is called; nothing runs without the confirm
// token.

const profilesTestKey = "sk_profiles_test_key"

type profilesFakeNode struct {
	mu      sync.Mutex
	version int64
	exists  bool
	calls   []string
}

func (n *profilesFakeNode) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.calls = append(n.calls, r.Method+" "+r.URL.Path+" im="+r.Header.Get("If-Match")+" inm="+r.Header.Get("If-None-Match"))
		if r.Header.Get("X-API-Key") != profilesTestKey {
			w.WriteHeader(401)
			return
		}
		view := func() string {
			return `{"name":"tools","owner":"alice","scope":"personal","mine":true,"version":` + profilesItoa(n.version) + `,"etag":"\"` + profilesItoa(n.version) + `\"","setup":{"isolation":"sealed","packages":["jq"],"secrets":["GH_TOKEN"]},"about":"echo ` + profilesTestKey + `"}`
		}
		w.Header().Set("Content-Type", "application/json")
		etag := `"` + profilesItoa(n.version) + `"`
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/profiles":
			if !n.exists {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, "["+view()+"]")
		case r.Method == "GET" && r.URL.Path == "/v1/profiles/tools":
			_, _ = io.WriteString(w, view())
		case r.Method == "PUT" && r.URL.Path == "/v1/profiles/tools":
			if r.Header.Get("If-None-Match") == "*" && n.exists {
				w.WriteHeader(412)
				_, _ = io.WriteString(w, `{"error":"a profile called \"tools\" already exists","code":"profile_exists"}`)
				return
			}
			if im := r.Header.Get("If-Match"); im != "" && im != etag {
				w.WriteHeader(412)
				_, _ = io.WriteString(w, `{"error":"the profile tools changed since you read it","fix":"reload it and save again","code":"profile_changed"}`)
				return
			}
			n.exists = true
			n.version++
			_, _ = io.WriteString(w, view())
		case r.Method == "DELETE" && r.URL.Path == "/v1/profiles/tools":
			if r.Header.Get("If-Match") != etag {
				w.WriteHeader(412)
				_, _ = io.WriteString(w, `{"error":"changed","code":"profile_changed"}`)
				return
			}
			n.exists = false
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
}

func profilesItoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

// profilesCall calls one Profiles route through a mux (for {name}).
func profilesCall(t *testing.T, caller sandholdCaller, method, path, body, token string) (int, string) {
	t.Helper()
	mux := http.NewServeMux()
	for _, rt := range sandholdProfilesRoutes("", caller) {
		mux.HandleFunc(rt.Pattern, rt.Handler)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set(hostedConfirmHeader, token)
		req.AddCookie(&http.Cookie{Name: hostedConfirmCookie, Value: token})
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func TestSandholdProfilesRoutes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	n := &profilesFakeNode{}
	srv := httptest.NewServer(n.handler(t))
	t.Cleanup(srv.Close)
	savedEnv, savedDef := sandholdLookupEnv, sandholdDefaultProfile
	sandholdLookupEnv = func(k string) (string, bool) {
		switch k {
		case sandhold.EnvKey:
			return profilesTestKey, true
		case sandhold.EnvURL:
			return srv.URL, true
		}
		return "", false
	}
	sandholdDefaultProfile = func(string) string { return "tools" }
	t.Cleanup(func() { sandholdLookupEnv, sandholdDefaultProfile = savedEnv, savedDef })
	tok := strings.Repeat("cd", 32)
	const base = "/api/terminal/sandbox/sandhold/profiles"

	if code, _ := profilesCall(t, nil, "GET", base, "", ""); code != http.StatusForbidden || len(n.calls) != 0 {
		t.Fatalf("a list without the confirm token: %d, node calls %v", code, n.calls)
	}
	code, body := profilesCall(t, nil, "GET", base, "", tok)
	if code != 200 || !strings.Contains(body, `"profiles":[]`) || !strings.Contains(body, `"default":"tools"`) {
		t.Fatalf("empty list: %d %s", code, body)
	}
	save := `{"setup":{"isolation":"sealed","packages":["jq"],"secrets":["GH_TOKEN"]},"about":"x","etag":""}`
	if code, _ := profilesCall(t, nil, "PUT", base+"/tools", save, ""); code != http.StatusForbidden {
		t.Fatalf("a save without the confirm token: %d", code)
	}
	if code, _ := profilesCall(t, nil, "PUT", base+"/Bad", save, tok); code != http.StatusBadRequest {
		t.Fatalf("a bad name: %d", code)
	}
	if code, _ := profilesCall(t, nil, "PUT", base+"/tools", `{"setup":{},"nonsense":1}`, tok); code != http.StatusBadRequest {
		t.Fatalf("an unknown field: %d", code)
	}
	code, body = profilesCall(t, nil, "PUT", base+"/tools", save, tok)
	if code != http.StatusCreated || !strings.Contains(body, `"version":1`) {
		t.Fatalf("create: %d %s", code, body)
	}
	if strings.Contains(body, profilesTestKey) {
		t.Fatalf("the key reached the browser: %s", body)
	}
	code, body = profilesCall(t, nil, "PUT", base+"/tools", save, tok)
	if code != http.StatusConflict || !strings.Contains(body, `"code":"profile_exists"`) {
		t.Fatalf("a second create: %d %s", code, body)
	}
	edit := `{"setup":{"isolation":"vault"},"etag":"\"1\""}`
	if code, body = profilesCall(t, nil, "PUT", base+"/tools", edit, tok); code != 200 || !strings.Contains(body, `"version":2`) {
		t.Fatalf("edit: %d %s", code, body)
	}
	code, body = profilesCall(t, nil, "PUT", base+"/tools", edit, tok)
	if code != http.StatusConflict || !strings.Contains(body, `"code":"profile_changed"`) || !strings.Contains(body, "reload") {
		t.Fatalf("a stale edit: %d %s", code, body)
	}

	// An agent's write is refused before the node hears of it; its read
	// is not.
	agent := sandholdCaller(func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return dashapi.InitiatorAgent, "s1"
	})
	before := len(n.calls)
	for _, c := range []struct{ method, path, body string }{
		{"PUT", base + "/tools", edit}, {"DELETE", base + "/tools", `{"etag":"\"2\""}`}, {"POST", base + "/tools/duplicate", `{"to":"tools-2"}`},
	} {
		code, body := profilesCall(t, agent, c.method, c.path, c.body, tok)
		if code != http.StatusForbidden || !strings.Contains(body, `"code":"agent_initiated"`) {
			t.Errorf("an agent's %s %s: %d %s", c.method, c.path, code, body)
		}
	}
	if len(n.calls) != before {
		t.Fatalf("an agent's write reached the node: %v", n.calls[before:])
	}
	if code, _ := profilesCall(t, agent, "GET", base+"/tools", "", tok); code != 200 {
		t.Fatalf("an agent's read: %d", code)
	}

	if code, body = profilesCall(t, nil, "DELETE", base+"/tools", `{"etag":"\"1\""}`, tok); code != http.StatusConflict {
		t.Fatalf("a stale delete: %d %s", code, body)
	}
	if code, body = profilesCall(t, nil, "DELETE", base+"/tools", `{"etag":"\"2\""}`, tok); code != 200 {
		t.Fatalf("delete: %d %s", code, body)
	}
	if code, _ = profilesCall(t, nil, "DELETE", base+"/tools", `{"etag":""}`, tok); code != http.StatusBadRequest {
		t.Fatalf("a delete with no ETag: %d", code)
	}
	for _, c := range n.calls {
		if strings.HasPrefix(c, "PUT ") && !strings.Contains(c, "im=\"") && !strings.Contains(c, "inm=*") {
			t.Errorf("an unconditional write went out: %s", c)
		}
	}
}
