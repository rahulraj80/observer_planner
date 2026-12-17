package dashboard

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/approvals"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/db"
)

// personOnlyFixture is a dashboard with one person-only ExtraRoute (the
// SandHold connect route's pattern) whose handler refuses an agent unless
// the person approved the request, as the real cmd/observer handlers do.
type personOnlyFixture struct {
	h      http.Handler
	mu     sync.Mutex
	caller string
	ran    []string // bodies the handler ran
}

func newPersonOnlyFixture(t *testing.T) *personOnlyFixture {
	t.Helper()
	f := &personOnlyFixture{caller: dashapi.InitiatorAgent}
	connect := func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		who := f.caller
		f.mu.Unlock()
		if _, ok := dashapi.PersonApproved(r.Context()); !ok && who == dashapi.InitiatorAgent {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_initiated"})
			return
		}
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.ran = append(f.ran, string(b))
		f.mu.Unlock()
		writeJSONStatus(w, http.StatusAccepted, map[string]string{"state": "waiting", "page": "https://node.example/approve", "user_code": "ABCD-1234"})
	}
	dir := t.TempDir()
	database, err := openTestDB(context.Background(), db.Options{Path: filepath.Join(dir, "observer.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	s, err := New(Options{
		DB: database, DBPath: filepath.Join(dir, "observer.db"),
		PendingLaunches: newFakePending(),
		LaunchCaller: func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.caller == dashapi.InitiatorAgent {
				return f.caller, "sess-agent"
			}
			return f.caller, ""
		},
		ExtraRoutes: []dashapi.ExtraRoute{{Pattern: "POST /api/terminal/sandbox/sandhold/connect", Capability: dashapi.CapabilityLocal, Handler: connect}},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.h = s.Handler()
	return f
}

func (f *personOnlyFixture) as(who string) {
	f.mu.Lock()
	f.caller = who
	f.mu.Unlock()
}

func (f *personOnlyFixture) do(t *testing.T, method, path, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "http://127.0.0.1:8081"+path, strings.NewReader(body))
	if method != http.MethodGet {
		req = armLocalWrite(req)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	var v map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &v)
	return rec.Code, v
}

func (f *personOnlyFixture) runs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.ran)
}

// TestAgentPersonOnlyRequestIsHeldAndThePersonApprovesIt pins the 2026-12-15
// demo fix: Connect to SandHold from a browser an agent started is held (not
// refused), the agent cannot decide it, the person approves it from their
// own browser or terminal and exactly that request runs once.
func TestAgentPersonOnlyRequestIsHeldAndThePersonApprovesIt(t *testing.T) {
	f := newPersonOnlyFixture(t)
	const connect = "/api/terminal/sandbox/sandhold/connect"

	code, v := f.do(t, http.MethodPost, connect, `{"node":"https://node.example"}`)
	if code != http.StatusAccepted || v["code"] != approvalRequiredCode || f.runs() != 0 {
		t.Fatalf("agent connect = %d %v (ran %d), want 202 approval_required and nothing run", code, v, f.runs())
	}
	id, _ := v["request_id"].(string)
	if !strings.HasPrefix(v["fix"].(string), "Approve it from your own browser") {
		t.Fatalf("fix = %q", v["fix"])
	}

	// The agent's browser sees it, and is told it cannot decide.
	code, v = f.do(t, http.MethodGet, "/api/approvals", "")
	viewer, _ := v["viewer"].(map[string]any)
	waiting, _ := v["waiting"].([]any)
	if code != 200 || viewer["can_decide"] != false || viewer["opened_by_agent"] != true || len(waiting) != 1 {
		t.Fatalf("agent read = %d viewer %v waiting %d", code, viewer, len(waiting))
	}
	item := waiting[0].(map[string]any)
	if item["what"] != "Connect this machine to SandHold" || item["subject"] != "node=https://node.example" {
		t.Fatalf("waiting item = %v", item)
	}
	// The agent may read the state, never decide.
	if code, v = f.do(t, http.MethodGet, "/api/approvals/"+id+"/status", ""); code != 200 || v["state"] != approvals.StateWaiting {
		t.Fatalf("agent status = %d %v", code, v)
	}
	for _, verb := range []string{"approve", "reject", "dismiss"} {
		if code, v = f.do(t, http.MethodPost, "/api/approvals/"+id+"/"+verb, `{}`); code != http.StatusForbidden || v["code"] != agentDecisionCode {
			t.Fatalf("agent %s = %d %v, want 403 agent_initiated", verb, code, v)
		}
	}
	if f.runs() != 0 {
		t.Fatal("an agent's decision ran the request")
	}

	// The person approves it for an hour, from the terminal.
	f.as("human_dashboard")
	code, v = f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{"span":"1h","via":"terminal"}`)
	if code != 200 || v["state"] != approvals.StateApproved || f.runs() != 1 || f.ran[0] != `{"node":"https://node.example"}` {
		t.Fatalf("person approve = %d %v ran %v", code, v, f.ran)
	}
	res, _ := v["result"].(map[string]any)
	body, _ := res["body"].(map[string]any)
	if res["status"] != float64(202) || body["user_code"] != "ABCD-1234" {
		t.Fatalf("result = %v (the person gets the answer)", res)
	}
	ex, _ := v["exception"].(map[string]any)
	if ex["span"] != "1h" || ex["active"] != true {
		t.Fatalf("exception = %v", ex)
	}
	if code, _ = f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{}`); code != http.StatusConflict && code != http.StatusNotFound {
		t.Fatalf("a second approve = %d, want refused (single use)", code)
	}

	// The exception covers the agent's next connect to the same node only.
	f.as(dashapi.InitiatorAgent)
	if code, _ = f.do(t, http.MethodPost, connect, `{"node":"https://node.example"}`); code != http.StatusAccepted || f.runs() != 2 {
		t.Fatalf("covered connect = %d ran %d, want it run under the exception", code, f.runs())
	}
	if code, v = f.do(t, http.MethodPost, connect, `{"node":"https://other.example"}`); code != http.StatusAccepted || v["code"] != approvalRequiredCode || f.runs() != 2 {
		t.Fatalf("another node = %d %v, want held", code, v)
	}
	other, _ := v["request_id"].(string)

	// The person removes the exception; the agent's next connect waits again.
	f.as("human_dashboard")
	exID, _ := ex["id"].(string)
	if code, v = f.do(t, http.MethodPost, "/api/approvals/exceptions/"+exID[:2+approvals.MinPrefix]+"/remove", `{}`); code != 200 {
		t.Fatalf("remove = %d %v", code, v)
	}
	f.as(dashapi.InitiatorAgent)
	if code, v = f.do(t, http.MethodPost, connect, `{"node":"https://node.example"}`); v["code"] != approvalRequiredCode || f.runs() != 2 {
		t.Fatalf("after remove = %d %v, want held", code, v)
	}

	// Reject: nothing runs; History says who and how.
	f.as("human_dashboard")
	if code, v = f.do(t, http.MethodPost, "/api/approvals/"+other+"/reject", `{}`); code != 200 || v["state"] != approvals.StateRejected || f.runs() != 2 {
		t.Fatalf("reject = %d %v", code, v)
	}
	_, v = f.do(t, http.MethodGet, "/api/approvals", "")
	hist, _ := v["history"].([]any)
	states := map[string]int{}
	for _, h := range hist {
		m := h.(map[string]any)
		states[m["state"].(string)]++
	}
	if states[approvals.StateApproved] != 1 || states[approvals.StateRejected] != 1 || states[approvals.StateCovered] != 1 {
		t.Fatalf("history states = %v", states)
	}

	// A person's own connect is never held.
	if code, _ = f.do(t, http.MethodPost, connect, `{"node":"https://mine.example"}`); code != http.StatusAccepted || f.runs() != 3 {
		t.Fatalf("person's own connect = %d ran %d", code, f.runs())
	}
}

// TestHeldRequestWithAWarnFieldTakesOnlyOnce pins that a request carrying a
// field to look at twice (the one-step sign-up accepting terms) is approved
// one at a time: no lasting span, no project span without a project.
func TestHeldRequestWithAWarnFieldTakesOnlyOnce(t *testing.T) {
	f := newPersonOnlyFixture(t)
	_, v := f.do(t, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{"account":{"terms":"v1"}}`)
	id, _ := v["request_id"].(string)
	f.as("human_dashboard")
	_, list := f.do(t, http.MethodGet, "/api/approvals", "")
	item := list["waiting"].([]any)[0].(map[string]any)
	if spans := item["spans"].([]any); len(spans) != 1 || item["spans_note"] == "" {
		t.Fatalf("spans = %v note %q", spans, item["spans_note"])
	}
	if code, v := f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{"span":"always"}`); code != http.StatusBadRequest || v["code"] != "span_not_offered" || f.runs() != 0 {
		t.Fatalf("approve always = %d %v", code, v)
	}
	if code, _ := f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{"span":"project"}`); code != http.StatusBadRequest {
		t.Fatalf("approve project = %d", code)
	}
	if code, _ := f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{"span":"once"}`); code != 200 || f.runs() != 1 {
		t.Fatalf("approve once = %d", code)
	}
}

// TestPersonOnlyRoutesTableMatchesRefusingRoutes pins every row's pattern to
// a SandHold or hosted route the daemon registers (cmd/observer refuses an
// agent there and lets an approved request through): a renamed route must
// rename its row.
func TestPersonOnlyRoutesTableMatchesRefusingRoutes(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range personOnlyRoutes {
		if seen[r.pattern] || seen[r.kind] {
			t.Fatalf("duplicate row %q / %q", r.pattern, r.kind)
		}
		seen[r.pattern], seen[r.kind] = true, true
		if !strings.HasPrefix(r.pattern, "POST /api/terminal/sandbox/") || r.what == "" {
			t.Fatalf("row %+v", r)
		}
	}
}

func TestOpenInBrowserLoopbackOnly(t *testing.T) {
	for host, ok := range map[string]bool{"127.0.0.1:8081": true, "localhost:8081": true, "[::1]:8081": true, "evil.example:80": false, "10.0.0.2:8081": false, "127.0.0.1": false} {
		if _, got := loopbackBase(host); got != ok {
			t.Errorf("loopbackBase(%q) = %v", host, got)
		}
	}
	for id, ok := range map[string]bool{"h-3f2a9c11": true, "h-": false, "h-xyz": false, "e-001122": false, "javascript:x": false} {
		if approvalIDShape(id) != ok {
			t.Errorf("approvalIDShape(%q) != %v", id, ok)
		}
	}
}

// TestLaunchExceptionForThisProject pins the per-project span on a held
// launch (Rahul, 2026-12-15: once / for a while / for this project /
// always): approved "for this project", the agent's next launch of the same
// tool and sandbox in that folder is not held; in another folder it is; an
// unsandboxed launch is offered once only.
func TestLaunchExceptionForThisProject(t *testing.T) {
	f := newPersonOnlyFixture(t)
	launch := func(body string) (int, map[string]any) {
		return f.do(t, http.MethodPost, "/api/terminal/launch", body)
	}
	const boxed = `{"tool":"claude-code","project_root":"/w/a","sandbox":true,"backend":"sandhold"}`
	code, v := launch(boxed)
	if code != http.StatusAccepted || v["code"] != dashapi.PendingCodeConfirmRequired {
		t.Fatalf("agent launch = %d %v, want held", code, v)
	}
	id, _ := v["request_id"].(string)
	f.as("human_dashboard")
	_, list := f.do(t, http.MethodGet, "/api/approvals", "")
	item := list["waiting"].([]any)[0].(map[string]any)
	spans := item["spans"].([]any)
	if len(spans) != 6 || item["project"] != "/w/a" {
		t.Fatalf("launch spans = %v project %v", spans, item["project"])
	}
	if code, v = f.do(t, http.MethodPost, "/api/approvals/"+id+"/approve", `{"span":"project"}`); code != 200 {
		t.Fatalf("approve for project = %d %v", code, v)
	}
	ex, _ := v["exception"].(map[string]any)
	if ex["project"] != "/w/a" || ex["span"] != "project" {
		t.Fatalf("exception = %v", ex)
	}
	f.as(dashapi.InitiatorAgent)
	if code, v = launch(boxed); code == http.StatusAccepted && v["code"] == dashapi.PendingCodeConfirmRequired {
		t.Fatalf("the same launch in the same project was held again: %v", v)
	}
	if code, v = launch(`{"tool":"claude-code","project_root":"/w/b","sandbox":true,"backend":"sandhold"}`); v["code"] != dashapi.PendingCodeConfirmRequired {
		t.Fatalf("a launch in another project = %d %v, want held", code, v)
	}
	if _, v = launch(`{"tool":"claude-code","project_root":"/w/a"}`); v["code"] != dashapi.PendingCodeConfirmRequired {
		t.Fatalf("an unsandboxed launch = %v, want held", v)
	}
	f.as("human_dashboard")
	_, list = f.do(t, http.MethodGet, "/api/approvals", "")
	for _, w := range list["waiting"].([]any) {
		m := w.(map[string]any)
		if m["project"] == "/w/a" && len(m["spans"].([]any)) != 1 {
			t.Fatalf("an unsandboxed launch offers %v, want once only", m["spans"])
		}
	}
}
