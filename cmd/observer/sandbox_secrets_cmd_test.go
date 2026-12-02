//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_secrets_cmd_test.go pins `observer sandbox secrets` and the
// dashboard's secrets route against a fake node: a value is read from
// standard input and goes only to the node, never back out; set needs
// --host or --plain (never both, never neither) and refuses a value on the
// command line; rm asks first; the list carries hosts and bound state.

type secretsFakeNode struct {
	mu    sync.Mutex
	calls []string
	puts  []map[string]any
}

func (n *secretsFakeNode) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.calls = append(n.calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("X-API-Key") != profilesTestKey {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/secrets":
			_, _ = io.WriteString(w, `{"secrets":[{"name":"GH_TOKEN","hosts":["github.com"],"bound":true,"updatedAt":"2026-12-02T00:00:00Z","updatedBy":"root"},{"name":"NOTE","hosts":[],"bound":false,"updatedAt":"2026-12-02T00:00:00Z","updatedBy":"root"}]}`)
		case r.Method == "PUT" && r.URL.Path == "/v1/secrets/GH_TOKEN":
			var body map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &body)
			n.puts = append(n.puts, body)
			w.WriteHeader(201)
			if body["plain"] == true {
				_, _ = io.WriteString(w, `{"name":"GH_TOKEN","hosts":[],"bound":false,"warning":"the sandbox sees this secret's real value"}`)
				return
			}
			_, _ = io.WriteString(w, `{"name":"GH_TOKEN","hosts":["github.com"],"bound":true}`)
		case r.Method == "DELETE" && r.URL.Path == "/v1/secrets/GH_TOKEN":
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	})
}

func secretsTestNode(t *testing.T) *secretsFakeNode {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	n := &secretsFakeNode{}
	srv := httptest.NewServer(n.handler(t))
	t.Cleanup(srv.Close)
	saved := sandholdLookupEnv
	sandholdLookupEnv = func(k string) (string, bool) {
		switch k {
		case sandhold.EnvKey:
			return profilesTestKey, true
		case sandhold.EnvURL:
			return srv.URL, true
		}
		return "", false
	}
	t.Cleanup(func() { sandholdLookupEnv = saved })
	return n
}

func secretsRun(t *testing.T, in string, args ...string) (string, error) {
	t.Helper()
	cmd := newSandboxSecretsCmd(&profilesCLIFlags{})
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(in))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	return out.String(), err
}

func TestSandboxSecretsCmd(t *testing.T) {
	n := secretsTestNode(t)
	const value = "ghp_not-a-real-value-123"

	out, err := secretsRun(t, "", "ls")
	if err != nil || !strings.Contains(out, "bound to github.com") || !strings.Contains(out, "plain") {
		t.Fatalf("ls: %v\n%s", err, out)
	}
	// Refused before the node hears of it: neither, both, a value as an
	// argument, a bad name.
	for _, args := range [][]string{
		{"set", "GH_TOKEN"},
		{"set", "GH_TOKEN", "--plain", "--host", "github.com"},
		{"set", "GH_TOKEN", value, "--host", "github.com"},
		{"set", "9BAD", "--host", "github.com"},
	} {
		before := len(n.calls)
		if _, err := secretsRun(t, value+"\n", args...); err == nil {
			t.Errorf("%v was not refused", args)
		}
		if len(n.calls) != before {
			t.Errorf("%v reached the node", args)
		}
	}
	out, err = secretsRun(t, value+"\n", "set", "GH_TOKEN", "--host", "github.com")
	if err != nil || !strings.Contains(out, "bound to github.com") || strings.Contains(out, value) {
		t.Fatalf("set: %v\n%s", err, out)
	}
	if len(n.puts) != 1 || n.puts[0]["value"] != value || n.puts[0]["plain"] != nil {
		t.Fatalf("the node got %v", n.puts)
	}
	if hs, _ := n.puts[0]["hosts"].([]any); len(hs) != 1 || hs[0] != "github.com" {
		t.Fatalf("hosts sent: %v", n.puts[0]["hosts"])
	}
	out, err = secretsRun(t, value, "set", "GH_TOKEN", "--plain")
	if err != nil || !strings.Contains(out, "Warning:") || n.puts[1]["plain"] != true || n.puts[1]["hosts"] != nil {
		t.Fatalf("plain: %v %v\n%s", err, n.puts, out)
	}
	if _, err := secretsRun(t, "", "rm", "GH_TOKEN"); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("rm without --yes: %v", err)
	}
	if out, err := secretsRun(t, "", "rm", "GH_TOKEN", "--yes"); err != nil || !strings.Contains(out, "Deleted") {
		t.Fatalf("rm: %v %s", err, out)
	}
}

func TestSandholdSecretsRoute(t *testing.T) {
	n := secretsTestNode(t)
	tok := strings.Repeat("ef", 32)
	const path = "/api/terminal/sandbox/sandhold/secrets"
	if code, _ := profilesCall(t, nil, "GET", path, "", ""); code != http.StatusForbidden || len(n.calls) != 0 {
		t.Fatalf("without the confirm token: %d, node calls %v", code, n.calls)
	}
	code, body := profilesCall(t, nil, "GET", path, "", tok)
	if code != 200 || !strings.Contains(body, `"name":"GH_TOKEN"`) || !strings.Contains(body, `"bound":true`) || strings.Contains(body, profilesTestKey) {
		t.Fatalf("list: %d %s", code, body)
	}
}
