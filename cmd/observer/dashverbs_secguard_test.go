package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// secAssessRunner runs one verb line against a stubbed daemon answering resp
// and returns what it sent, its stdout, its stderr and its exit code.
func secAssessRunner(t *testing.T, resp dashResponse, args ...string) (sent []string, stdout, stderr string, exit int) {
	t.Helper()
	orig := dashCall
	t.Cleanup(func() { dashCall = orig })
	dashCall = func(_ context.Context, _ string, method, path string, body []byte) (dashResponse, error) {
		sent = append(sent, method+" "+path+" "+string(body))
		return resp, nil
	}
	root := newRootCmd()
	var out, errb strings.Builder
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&errb)
	if err := root.Execute(); err != nil {
		var ec exitErr
		if !errors.As(err, &ec) {
			t.Fatalf("%v: %v", args, err)
		}
		exit = int(ec)
	}
	return sent, out.String(), errb.String(), exit
}

// TestSecurityAssessVerbsGuards pins what the ten assessment verbs refuse
// before they send anything: a change that stops, deletes, withdraws or launches
// without --yes, and a run verb without its run, both exit 2 and send nothing.
func TestSecurityAssessVerbsGuards(t *testing.T) {
	ok := dashResponse{Status: 200, Body: []byte(`{"ok":true}`)}
	for _, line := range []string{
		"security assess cancel r1",
		"security assess delete-data r1",
		"security assess stop r1",
		"security assess fix r1 --item i2 --prompt-sha256 ab",
	} {
		sent, _, stderr, exit := secAssessRunner(t, ok, strings.Fields(line)...)
		if exit != 2 || len(sent) != 0 || !strings.Contains(stderr, "--yes") {
			t.Errorf("%q without --yes: exit %d, sent %v, stderr %q; want exit 2, nothing sent, a --yes hint", line, exit, sent, stderr)
		}
	}
	for _, line := range []string{
		"security assess cancel --yes",
		"security assess delete-data --yes",
		"security assess stop --yes",
		"security assess fix --yes",
		"security assess export",
		"security assess fix-plan",
		"security assess import",
		"security assess model",
		"security assess validate",
		"security assess request",
	} {
		sent, _, _, exit := secAssessRunner(t, ok, strings.Fields(line)...)
		if exit != 2 || len(sent) != 0 {
			t.Errorf("%q without its run: exit %d, sent %v; want exit 2, nothing sent", line, exit, sent)
		}
	}
	// A blank run is not a run.
	if sent, _, _, exit := secAssessRunner(t, ok, "security", "assess", "stop", "  ", "--yes"); exit != 2 || len(sent) != 0 {
		t.Errorf("a blank run: exit %d, sent %v; want exit 2, nothing sent", exit, sent)
	}
	// A run id with path or query characters is escaped into the body, never
	// into the route: these verbs carry the run in a JSON body or one query value.
	sent, _, _, exit := secAssessRunner(t, ok, "security", "assess", "model", "r1&since=x#y")
	if exit != 0 || len(sent) != 1 || sent[0] != "GET /api/security/assessments/model?run=r1%26since%3Dx%23y " {
		t.Errorf("a run id with query characters: exit %d, sent %v", exit, sent)
	}
}

// TestSecurityAssessVerbsExitCodes pins the exit codes and where the answer
// goes: a refusal keeps the daemon's body on stdout and only the status on
// stderr (a finding's words must not reach a log), and a launch the daemon
// holds for a human is exit 6, not a success.
func TestSecurityAssessVerbsExitCodes(t *testing.T) {
	const body = `{"error":"the model holds the secret-finding-words","code":"not_validated"}`
	sent, stdout, stderr, exit := secAssessRunner(t, dashResponse{Status: 409, Body: []byte(body)}, "security", "assess", "import", "r1")
	if exit != 4 || len(sent) != 1 {
		t.Fatalf("a 409: exit %d, sent %v; want exit 4 (refused) after one call", exit, sent)
	}
	if !strings.Contains(stdout, "secret-finding-words") || strings.Contains(stderr, "secret-finding-words") || !strings.Contains(stderr, "HTTP 409") {
		t.Errorf("a 409: stdout %q, stderr %q; want the body on stdout, only the status on stderr", stdout, stderr)
	}
	// A text answer (an http.Error line) is kept byte for byte.
	_, stdout, _, exit = secAssessRunner(t, dashResponse{Status: 404, Body: []byte("unknown run\n")}, "security", "assess", "model", "nope")
	if exit != 3 || stdout != "unknown run\n" {
		t.Errorf("an unknown run: exit %d, stdout %q; want exit 3 (not found) and the text kept", exit, stdout)
	}

	held := dashResponse{Status: 202, Body: []byte(`{"code":"confirm_required","message":"an agent asked for this launch","pending":{"id":"pend-1"}}`)}
	_, stdout, stderr, exit = secAssessRunner(t, held, "security", "assess", "fix", "r1", "--item", "i2", "--prompt-sha256", "ab", "--yes")
	if exit != 6 || !strings.Contains(stdout, "pend-1") || !strings.Contains(stderr, "terminals confirm") || !strings.Contains(stderr, "nothing has started") {
		t.Errorf("a held fix: exit %d, stdout %q, stderr %q; want exit 6, the hold on stdout, how to confirm on stderr", exit, stdout, stderr)
	}
	// A held answer is never written to --output as if it were the download.
	out := filepath.Join(t.TempDir(), "held.json")
	_, _, _, exit = secAssessRunner(t, held, "security", "assess", "export", "r1", "--format", "json", "-o", out)
	if exit != 6 {
		t.Errorf("a held answer under --output: exit %d, want 6", exit)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("a held answer was written to --output")
	}
	// Any other 202 is a success.
	if _, _, _, exit = secAssessRunner(t, dashResponse{Status: 202, Body: []byte(`{"accepted":true}`)}, "security", "assess", "import", "r1"); exit != 0 {
		t.Errorf("a plain 202: exit %d, want 0", exit)
	}
	// A download goes to --output (owner-only) and its size to stderr, not its words.
	out = filepath.Join(t.TempDir(), "report.md")
	_, stdout, stderr, exit = secAssessRunner(t, dashResponse{Status: 200, Body: []byte("# threat model\nsecret-finding-words\n"), Type: "text/plain"}, "security", "assess", "export", "r1", "--format", "md", "-o", out)
	if exit != 0 || stdout != "" || strings.Contains(stderr, "secret-finding-words") {
		t.Errorf("an export to a file: exit %d, stdout %q, stderr %q; want exit 0 and the words only in the file", exit, stdout, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || !strings.Contains(string(b), "secret-finding-words") {
		t.Errorf("the export file: %q, %v", b, err)
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the export file mode: %v, %v; want 0600", fi, err)
	}
}
