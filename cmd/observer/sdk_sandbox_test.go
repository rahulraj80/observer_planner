//go:build !sbo_omit_apps_sandbox && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxexec"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
	"github.com/marmutapp/superbased-observer/internal/sdkapptoken"
	"github.com/marmutapp/superbased-observer/internal/sdksandbox"
)

// sdkFakeKey is the fake node's API key: it must never appear in an answer
// the app gets.
const sdkFakeKey = "shk_test_SECRET_key_0123456789"

// sdkFakeNode is a Go fake SandHold node: sandboxes, files, the streamed
// exec and profiles, in memory.
type sdkFakeNode struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	seq       int
	boxes     map[string]map[string]any
	files     map[string][]byte
	deleted   []string
	execs     int
	isolation string // what a create gets ("" = what it asked, else vault)
	profiles  map[string]sandhold.ProfileSetup
	// derived is a profile's network from a node with secret hosts: its
	// own hosts plus its bound secrets'. A create from it gets a limited
	// network with that allow list, plus extraAllow (a node that lets a
	// box reach more than the profile holds).
	derived    map[string]*sandhold.ProfileNetwork
	extraAllow []string
}

func newSDKFakeNode(t *testing.T) *sdkFakeNode {
	n := &sdkFakeNode{t: t, boxes: map[string]map[string]any{}, files: map[string][]byte{}, profiles: map[string]sandhold.ProfileSetup{}, derived: map[string]*sandhold.ProfileNetwork{}}
	n.srv = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *sdkFakeNode) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-API-Key") != sdkFakeKey {
		sandholdWriteJSON(w, 401, map[string]string{"error": "unauthorized"})
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/v1/sandboxes":
		var req sandhold.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		n.seq++
		id := fmt.Sprintf("sbx-%d", n.seq)
		iso := req.Isolation
		if iso == "" {
			iso = sandhold.TierVault
			if prof, ok := n.profiles[req.Template]; ok && prof.Isolation != "" {
				iso = prof.Isolation
			}
		}
		if n.isolation != "" {
			iso = n.isolation
		}
		net := sandhold.NetworkNone
		if req.Network != nil && req.Network.Open {
			net = sandhold.NetworkOpen
		}
		sb := map[string]any{
			"id": id, "state": "Running", "isolation": iso, "network": net, "metadata": req.Metadata,
			"expiresAt": time.Now().Add(time.Duration(req.TimeoutSeconds) * time.Second).UTC().Format(time.RFC3339),
		}
		if d := n.derived[req.Template]; d != nil && req.Network == nil {
			sb["network"] = sandhold.NetworkLimited
			sb["allow"] = append(append([]string{}, d.Allow...), n.extraAllow...)
			sb["allowFromSecrets"] = d.FromSecrets
		}
		n.boxes[id] = sb
		sandholdWriteJSON(w, 201, sb)
	case r.Method == http.MethodGet && p == "/v1/sandboxes":
		want := r.URL.Query().Get("metadata")
		var out []map[string]any
		for _, b := range n.boxes {
			md, _ := b["metadata"].(map[string]string)
			for k, v := range md {
				if k+"="+v == want {
					out = append(out, b)
				}
			}
		}
		sandholdWriteJSON(w, 200, map[string]any{"sandboxes": out})
	case strings.HasPrefix(p, "/v1/profiles/"):
		name := strings.TrimPrefix(p, "/v1/profiles/")
		prof, ok := n.profiles[name]
		if !ok {
			sandholdWriteJSON(w, 404, map[string]string{"error": "profile_not_found", "message": "no such profile"})
			return
		}
		sandholdWriteJSON(w, 200, sandhold.Profile{Name: name, Setup: prof, Network: n.derived[name]})
	case strings.HasPrefix(p, "/v1/sandboxes/"):
		rest := strings.TrimPrefix(p, "/v1/sandboxes/")
		id, sub, _ := strings.Cut(rest, "/")
		b, ok := n.boxes[id]
		if !ok {
			sandholdWriteJSON(w, 404, map[string]string{"error": "not_found", "message": "no such sandbox"})
			return
		}
		switch {
		case sub == "" && r.Method == http.MethodGet:
			sandholdWriteJSON(w, 200, b)
		case sub == "" && r.Method == http.MethodDelete:
			delete(n.boxes, id)
			n.deleted = append(n.deleted, id)
			w.WriteHeader(204)
		case sub == "files" && r.Method == http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			n.files[id+":"+r.URL.Query().Get("path")] = data
			w.WriteHeader(204)
		case sub == "files" && r.Method == http.MethodGet:
			data, ok := n.files[id+":"+r.URL.Query().Get("path")]
			if !ok {
				sandholdWriteJSON(w, 404, map[string]string{"error": "not_found", "message": "file not found"})
				return
			}
			_, _ = w.Write(data)
		case sub == "exec" && r.Method == http.MethodPost:
			n.execs++
			var body struct {
				Command string `json:"command"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			n.mu.Unlock()
			n.exec(w, r, id, body.Command)
			n.mu.Lock()
		default:
			w.WriteHeader(404)
		}
	default:
		w.WriteHeader(404)
	}
}

// exec answers the streamed exec: no tar (files go one PUT each), the
// runtime file's code echoed, sleep waits, anything else echoes the command.
func (n *sdkFakeNode) exec(w http.ResponseWriter, r *http.Request, id, cmd string) {
	w.Header().Set("Content-Type", "text/event-stream")
	ev := func(name string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		w.(http.Flusher).Flush()
	}
	switch {
	case strings.Contains(cmd, "command -v tar"):
		ev("exit", map[string]int{"exitCode": 1})
	case strings.Contains(cmd, "/workspace/.sbo-run/main.py"):
		n.mu.Lock()
		code := n.files[id+":/workspace/.sbo-run/main.py"]
		n.mu.Unlock()
		ev("stdout", map[string]string{"text": "ran: " + string(code) + "\n"})
		ev("stderr", map[string]string{"text": "warn\n"})
		ev("exit", map[string]int{"exitCode": 0})
	case strings.Contains(cmd, "'sleep'"):
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	case strings.Contains(cmd, "'big'"):
		ev("stdout", map[string]string{"text": strings.Repeat("x", 5000)})
		ev("exit", map[string]int{"exitCode": 0})
	case strings.Contains(cmd, "'fail'"):
		ev("stderr", map[string]string{"text": "boom\n"})
		ev("exit", map[string]int{"exitCode": 3})
	default:
		ev("stdout", map[string]string{"text": cmd + "\n"})
		ev("exit", map[string]int{"exitCode": 0})
	}
}

func (n *sdkFakeNode) count() (boxes, deleted, execs int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.boxes), len(n.deleted), n.execs
}

// sdkEnv is a facility over a fake node, with its routes on a mux.
type sdkEnv struct {
	t      *testing.T
	node   *sdkFakeNode
	s      *sdkSandbox
	mux    *http.ServeMux
	via    string
	bodies []string
}

func newSDKEnv(t *testing.T, via string) *sdkEnv {
	t.Helper()
	dir := t.TempDir()
	prevActive := sdkSandboxActive
	sdkSandboxActive = func(string) bool { return true }
	t.Cleanup(func() { sdkSandboxActive = prevActive })
	e := &sdkEnv{t: t, node: newSDKFakeNode(t), via: via}
	e.s = newSDKSandbox(filepath.Join(dir, "config.toml"), dir, nil)
	e.s.connect = func(context.Context) (sdkConn, error) {
		box, err := sandhold.NewBox(e.node.srv.URL, sdkFakeKey)
		if err != nil {
			return sdkConn{}, err
		}
		return sdkConn{client: box, via: e.via, endpoint: e.node.srv.URL, secrets: []string{sdkFakeKey}}, nil
	}
	e.s.floors = func() (vocab.IsoClass, []string, bool) { return "", nil, false }
	e.mux = http.NewServeMux()
	for _, r := range e.s.sdkRoutes() {
		e.mux.HandleFunc(r.Pattern, r.Handler)
	}
	return e
}

// call sends one request to the facility and decodes the JSON answer.
func (e *sdkEnv) call(method, path, token string, body any, hdr ...string) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	raw := rec.Body.String()
	e.bodies = append(e.bodies, raw)
	var out map[string]any
	_ = json.Unmarshal([]byte(raw), &out)
	return rec.Code, out
}

// approvedApp asks for a token, approves it and allows the default profile.
func (e *sdkEnv) approvedApp(profiles ...string) (string, string) {
	e.t.Helper()
	code, out := e.call("POST", "/api/sdk/app-token", "", map[string]any{"name": "test-bot"})
	if code != 202 {
		e.t.Fatalf("token: %d %v", code, out)
	}
	tok, id := out["token"].(string), out["app_id"].(string)
	if ref := e.s.decide(context.Background(), id, sdkapptoken.EventApprove); ref != nil {
		e.t.Fatalf("approve: %v", ref)
	}
	for _, p := range append([]string{""}, profiles...) {
		if ref := e.s.allow(context.Background(), id, p, false); ref != nil {
			e.t.Fatalf("allow: %v", ref)
		}
	}
	return tok, id
}

// assertNoSecret: no answer carried the key (SDKSBX-1).
func (e *sdkEnv) assertNoSecret() {
	e.t.Helper()
	for _, b := range e.bodies {
		if strings.Contains(b, sdkFakeKey) {
			e.t.Fatalf("an answer carried the SandHold key: %s", b)
		}
	}
}

func errCode(out map[string]any) string { s, _ := out["error"].(string); return s }

func TestSDKSandboxTokenLifecycle(t *testing.T) {
	e := newSDKEnv(t, "org")
	code, out := e.call("POST", "/api/sdk/app-token", "", map[string]any{"name": "bot"})
	if code != 202 || !strings.HasPrefix(out["token"].(string), sdkapptoken.Prefix) || out["status"] != "pending" {
		t.Fatalf("%d %v", code, out)
	}
	tok, id := out["token"].(string), out["app_id"].(string)
	if code, out := e.call("GET", "/api/sdk/sandbox/status", tok, nil); code != 403 || errCode(out) != sdkapptoken.CodeAppPending {
		t.Fatalf("pending: %d %v", code, out)
	}
	if code, out := e.call("GET", "/api/sdk/sandbox/status", "", nil); code != 401 || errCode(out) != sdkapptoken.CodeUnauthorized {
		t.Fatalf("no token: %d %v", code, out)
	}
	if ref := e.s.decide(context.Background(), id, sdkapptoken.EventApprove); ref != nil {
		t.Fatal(ref)
	}
	if code, out := e.call("GET", "/api/sdk/sandbox/status", tok, nil); code != 200 || out["status"] != "approved" {
		t.Fatalf("approved: %d %v", code, out)
	}
	// The store keeps only the token's hash.
	raw, _ := os.ReadFile(sdkAppsPath(e.s.observerDir))
	if strings.Contains(string(raw), tok) || !strings.Contains(string(raw), sdkapptoken.Hash(tok)) {
		t.Fatal("the app store must hold the hash, never the token")
	}
	// The dashboard list never shows the token or its hash.
	code, out = e.call("GET", "/api/sdk/apps", "", nil)
	b, _ := json.Marshal(out)
	if code != 200 || strings.Contains(string(b), tok) || strings.Contains(string(b), sdkapptoken.Hash(tok)) {
		t.Fatalf("list: %d %s", code, b)
	}
	if ref := e.s.decide(context.Background(), id, sdkapptoken.EventRevoke); ref != nil {
		t.Fatal(ref)
	}
	if code, out := e.call("GET", "/api/sdk/sandbox/status", tok, nil); code != 403 || errCode(out) != sdkapptoken.CodeAppRevoked {
		t.Fatalf("revoked: %d %v", code, out)
	}
}

// TestSDKSandboxScopeAndBrowser: 403 without sdk:sandbox; a browser's marks
// are refused even with a good token.
func TestSDKSandboxScopeAndBrowser(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, id := e.approvedApp()
	if code, out := e.call("GET", "/api/sdk/sandbox/status", tok, nil, "Origin", "http://127.0.0.1:8081"); code != 403 || errCode(out) != sdksandbox.CodeBrowserRefused {
		t.Fatalf("origin: %d %v", code, out)
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{}, "Sec-Fetch-Site", "same-origin"); code != 403 || errCode(out) != sdksandbox.CodeBrowserRefused {
		t.Fatalf("sec-fetch: %d %v", code, out)
	}
	// Node's fetch sends Sec-Fetch-Mode: cors on every request: not a browser.
	if code, out := e.call("GET", "/api/sdk/sandbox/status", tok, nil, "Sec-Fetch-Mode", "cors"); code != 200 {
		t.Fatalf("node fetch: %d %v", code, out)
	}
	if code, _ := e.call("POST", "/api/sdk/app-token", "", map[string]any{"name": "x"}, "Referer", "http://evil.example/"); code != 403 {
		t.Fatalf("a web page asking for a token: %d", code)
	}
	if err := e.s.update(func(f *sdkAppsFile) error { f.find(id).Scopes = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{}); code != 403 || errCode(out) != sdkapptoken.CodeInsufficientScope {
		t.Fatalf("scope: %d %v", code, out)
	}
	if boxes, _, _ := e.node.count(); boxes != 0 {
		t.Fatal("nothing may be created")
	}
}

// TestSDKSandboxBoxLifecycle: create, files, streamed exec, read, delete,
// with the labels on the box, the record and the ledger, and no key in any
// answer.
func TestSDKSandboxBoxLifecycle(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, id := e.approvedApp()
	code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"run_id": "run-7", "ttl_seconds": 300})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	box := out["box"].(map[string]any)
	bid := box["id"].(string)
	if box["network"] != "none" || box["backend"] != "sandhold" {
		t.Fatalf("box %v", box)
	}
	e.node.mu.Lock()
	md := e.node.boxes[bid]["metadata"].(map[string]string)
	e.node.mu.Unlock()
	if md[sdksandbox.LabelApp] != id || md[sdksandbox.LabelSDKRun] != "run-7" || !sdksandbox.IsSDKRun(md[sandboxremote.LabelKey]) {
		t.Fatalf("labels %v", md)
	}
	recs := hostedLoadRecords(e.s.observerDir)
	if len(recs) != 1 || recs[0].VendorID != bid || recs[0].Extra[hostedHelperPIDKey] == "" {
		t.Fatalf("records %+v", recs)
	}
	if code, out := e.call("PUT", "/api/sdk/sandbox/boxes/"+bid+"/files", tok, map[string]any{"files": []map[string]any{
		{"path": "data/in.txt", "content": "hello"}, {"path": "b.bin", "content_b64": base64.StdEncoding.EncodeToString([]byte{1, 2})},
	}}); code != 200 {
		t.Fatalf("write: %d %v", code, out)
	}
	if code, out := e.call("PUT", "/api/sdk/sandbox/boxes/"+bid+"/files", tok, map[string]any{"files": []map[string]any{{"path": "../etc/x", "content": "x"}}}); code != 400 {
		t.Fatalf("escape: %d %v", code, out)
	}
	code, out = e.call("GET", "/api/sdk/sandbox/boxes/"+bid+"/files?path=data/in.txt", tok, nil)
	if got, _ := base64.StdEncoding.DecodeString(out["content_b64"].(string)); code != 200 || string(got) != "hello" {
		t.Fatalf("read: %d %v", code, out)
	}
	// A streamed run of code: NDJSON stdout, stderr, then exit.
	req := httptest.NewRequest("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", strings.NewReader(`{"code":"print(1)","stream":true}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var types []string
	var exit *sdksandbox.ExecResult
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		var ev sdksandbox.Event
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			t.Fatalf("line %q", sc.Text())
		}
		types = append(types, ev.Type)
		if ev.Type == "exit" {
			exit = ev.Result
		}
	}
	e.bodies = append(e.bodies, rec.Body.String())
	if rec.Header().Get("Content-Type") != "application/x-ndjson" || exit == nil || exit.ExitCode != 0 || exit.Outcome != "ok" || !strings.Contains(strings.Join(types, ","), "stdout") {
		t.Fatalf("stream %v %+v\n%s", types, exit, rec.Body.String())
	}
	// Another box is not this app's: 404.
	if code, _ := e.call("DELETE", "/api/sdk/sandbox/boxes/sbx-999", tok, nil); code != 404 {
		t.Fatalf("someone else's box: %d", code)
	}
	if code, out := e.call("DELETE", "/api/sdk/sandbox/boxes/"+bid, tok, nil); code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	if boxes, deleted, _ := e.node.count(); boxes != 0 || deleted != 1 {
		t.Fatalf("node boxes %d deleted %d", boxes, deleted)
	}
	if recs := hostedLoadRecords(e.s.observerDir); len(recs) != 0 {
		t.Fatalf("the record must go with the box: %+v", recs)
	}
	e.assertNoSecret()
}

// TestSDKSandboxLimitsClamp: the app's limits are clamped to the bounds and
// to what the recorder grants; output past output_bytes is cut.
func TestSDKSandboxLimitsClamp(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, _ := e.approvedApp()
	_, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	bid := out["box"].(map[string]any)["id"].(string)
	code, out := e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"big"}, "limits": map[string]int64{"wall_ms": 1 << 40, "output_bytes": 100}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	res := out["result"].(map[string]any)
	granted := res["granted"].(map[string]any)
	if int64(granted["wall_ms"].(float64)) != sdksandbox.MaxWallMS || int64(granted["output_bytes"].(float64)) != 100 {
		t.Fatalf("granted %v", granted)
	}
	if len(res["stdout"].(string)) != 100 || res["stdout_truncated"] != true {
		t.Fatalf("stdout %d truncated %v", len(res["stdout"].(string)), res["stdout_truncated"])
	}
	code, out = e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"sleep"}, "limits": map[string]int64{"wall_ms": 300}})
	if res := out["result"].(map[string]any); code != 200 || res["outcome"] != "timeout" {
		t.Fatalf("wall: %d %v", code, out)
	}
	code, out = e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"fail"}})
	if res := out["result"].(map[string]any); code != 200 || res["outcome"] != "error" || res["exit_code"].(float64) != 3 {
		t.Fatalf("exit 3: %d %v", code, out)
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"ls"}, "limits": map[string]int64{"cpu_ms": 5}}); code != 400 {
		t.Fatalf("unknown limit: %d %v", code, out)
	}
}

// sdkRefusingRecorder refuses every run (a run cap reached).
type sdkRefusingRecorder struct{ begun int }

func (r *sdkRefusingRecorder) Begin(context.Context, string, string, string, string, map[string]int64) (map[string]int64, string, error) {
	r.begun++
	return nil, "run_limit_exceeded", nil
}

func (r *sdkRefusingRecorder) Finish(context.Context, string, string, map[string]int64, string) error {
	return nil
}

// TestSDKSandboxLedgerRefusal: a ledger refusal runs nothing; a ledger
// failure fails closed.
func TestSDKSandboxLedgerRefusal(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, _ := e.approvedApp()
	_, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	bid := out["box"].(map[string]any)["id"].(string)
	_, _, before := e.node.count()
	rec := &sdkRefusingRecorder{}
	e.s.recorder = rec
	code, out := e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"ls"}})
	if code != 429 || errCode(out) != sdksandbox.CodeExecRefused || rec.begun != 1 {
		t.Fatalf("%d %v", code, out)
	}
	if _, _, after := e.node.count(); after != before {
		t.Fatal("a refused run must not reach the node")
	}
	e.s.recorder = sandboxexec.NopRecorder{}
}

// TestSDKSandboxFloorRefusalDeletesBox: the node gives a weaker box than the
// floor: the create is refused and the box deleted; the org floor counts.
func TestSDKSandboxFloorRefusalDeletesBox(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, _ := e.approvedApp()
	e.node.isolation = sandhold.TierShared
	code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"min_isolation": "hw_vm"})
	if code != 409 || errCode(out) != sdksandbox.CodeIsolationRefused {
		t.Fatalf("%d %v", code, out)
	}
	if boxes, deleted, _ := e.node.count(); boxes != 0 || deleted != 1 {
		t.Fatalf("the weaker box must be deleted: boxes %d deleted %d", boxes, deleted)
	}
	if recs := hostedLoadRecords(e.s.observerDir); len(recs) != 0 {
		t.Fatalf("no record may stay: %+v", recs)
	}
	// The org floor alone asks for it too.
	e.s.floors = func() (vocab.IsoClass, []string, bool) { return vocab.ClassUserspaceKernel, nil, false }
	if code, _ := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{}); code != 409 {
		t.Fatalf("org floor: %d", code)
	}
	e.s.floors = func() (vocab.IsoClass, []string, bool) { return "", []string{"bwrap"}, false }
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{}); code != 403 || !strings.Contains(out["message"].(string), "organization") {
		t.Fatalf("allowed backends: %d %v", code, out)
	}
}

// TestSDKSandboxAskAndConsent: the first box on a profile asks; a key
// connection needs the data-leaves consent; an org connection does not.
func TestSDKSandboxAskAndConsent(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, id := e.approvedApp()
	e.node.profiles["py-data"] = sandhold.ProfileSetup{Isolation: sandhold.TierSealed}
	code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"profile": "py-data"})
	if code != 409 || errCode(out) != sdksandbox.CodeApprovalRequired {
		t.Fatalf("ask: %d %v", code, out)
	}
	_, list := e.call("GET", "/api/sdk/apps", "", nil)
	if asks := list["apps"].([]any)[0].(map[string]any)["asks"].([]any); len(asks) != 1 || asks[0] != "py-data" {
		t.Fatalf("asks %v", asks)
	}
	if ref := e.s.allow(context.Background(), id, "py-data", false); ref != nil {
		t.Fatal(ref)
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"profile": "py-data"}); code != 201 {
		t.Fatalf("allowed: %d %v", code, out)
	}

	// A key connection: the app approved while on the org path has no
	// consent, so its box waits for it.
	e.via = "key"
	code, out = e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	if code != 409 || errCode(out) != sdksandbox.CodeConsentRequired || !strings.Contains(out["message"].(string), "leave this machine") {
		t.Fatalf("consent: %d %v", code, out)
	}
	if ref := e.s.allow(context.Background(), id, "", true); ref != nil {
		t.Fatal(ref)
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{}); code != 201 {
		t.Fatalf("after consent: %d %v", code, out)
	}
	e.assertNoSecret()
}

// TestSDKSandboxProfileSecretsNetwork (owner, 2026-12-02): a box from a
// profile with linked secrets gets the profile's derived network (its own
// hosts plus its bound secrets'), even when the app asked none, and says
// internet; a box the node lets reach a host beyond it is deleted.
func TestSDKSandboxProfileSecretsNetwork(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, id := e.approvedApp()
	e.node.profiles["gh-bot"] = sandhold.ProfileSetup{Isolation: sandhold.TierSealed, Secrets: []string{"GH_TOKEN"}}
	e.node.derived["gh-bot"] = &sandhold.ProfileNetwork{Mode: sandhold.NetworkLimited, Allow: []string{"api.github.com"}, FromSecrets: map[string][]string{"GH_TOKEN": {"api.github.com"}}}
	if ref := e.s.allow(context.Background(), id, "gh-bot", false); ref != nil {
		t.Fatal(ref)
	}
	code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"profile": "gh-bot", "network": "none"})
	if code != 201 {
		t.Fatalf("create from a profile with secrets: %d %v", code, out)
	}
	box := out["box"].(map[string]any)
	if box["network"] != "internet" || box["profile"] != "gh-bot" {
		t.Fatalf("box %v", box)
	}
	e.node.mu.Lock()
	got := e.node.boxes[box["id"].(string)]
	e.node.mu.Unlock()
	if got["network"] != sandhold.NetworkLimited {
		t.Fatalf("the node must apply the profile's network: %v", got)
	}

	// The node lets the box reach a host the profile does not hold: the
	// box is deleted before the app sees it.
	e.node.extraAllow = []string{"evil.example"}
	code, out = e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{"profile": "gh-bot"})
	if code < 400 || !strings.Contains(fmt.Sprint(out["message"]), "evil.example") {
		t.Fatalf("beyond the derived network: %d %v", code, out)
	}
	if _, deleted, _ := e.node.count(); deleted != 1 {
		t.Fatalf("the wider box must be deleted: deleted %d", deleted)
	}
	e.assertNoSecret()
}

// TestSDKSandboxQuota: boxes at once and runs per minute refuse in plain
// sentences.
func TestSDKSandboxQuota(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, id := e.approvedApp()
	if err := e.s.update(func(f *sdkAppsFile) error {
		f.find(id).Quota = sdksandbox.Quota{BoxesAtOnce: 1, RunsPerMinute: 2, BoxMinutesPerDay: 60}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	bid := out["box"].(map[string]any)["id"].(string)
	code, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	if code != 429 || errCode(out) != sdksandbox.CodeQuotaExceeded || !strings.HasSuffix(out["message"].(string), ".") {
		t.Fatalf("boxes at once: %d %v", code, out)
	}
	for i := 0; i < 2; i++ {
		if code, _ := e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"ls"}}); code != 200 {
			t.Fatalf("run %d: %d", i, code)
		}
	}
	if code, out := e.call("POST", "/api/sdk/sandbox/boxes/"+bid+"/exec", tok, map[string]any{"argv": []string{"ls"}}); code != 429 || !strings.Contains(out["message"].(string), "last minute") {
		t.Fatalf("runs per minute: %d %v", code, out)
	}
}

// TestSDKSandboxRunCodeOneShot: runCode makes a box, writes the files, runs
// the code and deletes the box.
func TestSDKSandboxRunCodeOneShot(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, _ := e.approvedApp()
	code, out := e.call("POST", "/api/sdk/sandbox/run", tok, map[string]any{"code": "print(42)", "files": []map[string]any{{"path": "in.csv", "content": "a,b"}}})
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	res := out["result"].(map[string]any)
	if res["outcome"] != "ok" || !strings.Contains(res["stdout"].(string), "print(42)") || res["stderr"] != "warn\n" {
		t.Fatalf("result %v", res)
	}
	if boxes, deleted, _ := e.node.count(); boxes != 0 || deleted != 1 {
		t.Fatalf("the one-shot box must be deleted: boxes %d deleted %d", boxes, deleted)
	}
	e.assertNoSecret()
}

// TestSDKSandboxLabelSweep: a box a previous daemon left is listed as a
// leftover and deleted by the next start's sweep, found by its label when
// its id was never recorded.
func TestSDKSandboxLabelSweep(t *testing.T) {
	e := newSDKEnv(t, "org")
	tok, _ := e.approvedApp()
	_, out := e.call("POST", "/api/sdk/sandbox/boxes", tok, map[string]any{})
	bid := out["box"].(map[string]any)["id"].(string)
	// A lost create: a record without the box id, and a box on the node that
	// carries only its run label.
	recs := hostedLoadRecords(e.s.observerDir)
	lost := recs[0]
	lost.RunID, lost.Label, lost.VendorID, lost.State = lost.RunID+"9", lost.Label+"9", "", sandboxremote.StateCreateLost
	if err := hostedSaveRecord(e.s.observerDir, lost); err != nil {
		t.Fatal(err)
	}
	conn, _ := e.s.connect(context.Background())
	if _, err := conn.client.Create(context.Background(), sandboxremote.BoxSpec{RunID: lost.RunID, Labels: map[string]string{sandboxremote.LabelKey: lost.RunID}, TimeoutSeconds: 60, Tier: vocab.TierNone}); err != nil {
		t.Fatal(err)
	}
	_ = bid

	// This daemon's boxes are live, not leftovers.
	if n := e.s.sweepLeftovers(context.Background()); n != 0 {
		t.Fatalf("the live daemon's boxes were swept: %d", n)
	}
	next := newSDKSandbox(e.s.cfgPath, e.s.observerDir, nil)
	next.pid = e.s.pid + 1
	next.connect = e.s.connect
	if n := next.sweepLeftovers(context.Background()); n != 2 {
		t.Fatalf("swept %d, want 2 (one by id, one by label)", n)
	}
	if boxes, _, _ := e.node.count(); boxes != 0 {
		t.Fatalf("%d boxes left on the node", boxes)
	}
	if recs := hostedLoadRecords(e.s.observerDir); len(recs) != 0 {
		t.Fatalf("records left: %+v", recs)
	}
}

// TestSDKSandboxRoutesOffAndAgentRefused: the routes answer 404 while the
// component is off; an approve an agent's process sent is refused.
func TestSDKSandboxRoutesOffAndAgentRefused(t *testing.T) {
	e := newSDKEnv(t, "org")
	e.s.caller = func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return dashapi.InitiatorAgent, ""
	}
	e.mux = http.NewServeMux()
	for _, r := range e.s.sdkRoutes() {
		e.mux.HandleFunc(r.Pattern, r.Handler)
	}
	_, out := e.call("POST", "/api/sdk/app-token", "", map[string]any{"name": "bot"})
	id := out["app_id"].(string)
	req := httptest.NewRequest("POST", "/api/sdk/apps/"+id+"/approve", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(hostedConfirmHeader, strings.Repeat("a", 64))
	req.AddCookie(&http.Cookie{Name: hostedConfirmCookie, Value: strings.Repeat("a", 64)})
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "agent_initiated") {
		t.Fatalf("agent approve: %d %s", rec.Code, rec.Body.String())
	}
	sdkSandboxActive = func(string) bool { return false }
	if code, out := e.call("POST", "/api/sdk/app-token", "", map[string]any{"name": "bot"}); code != 404 || errCode(out) != sdksandbox.CodeUnavailable {
		t.Fatalf("off: %d %v", code, out)
	}
}
