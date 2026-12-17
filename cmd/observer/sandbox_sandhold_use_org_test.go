//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// TestSandholdUseStepRows walks the one decision of how a click connects,
// one case per row of sandholdUseSteps (and the orders between them).
func TestSandholdUseStepRows(t *testing.T) {
	cases := []struct {
		name string
		f    sandholdUseFacts
		want sandholdUseStep
	}{
		{"connected wins over everything", sandholdUseFacts{Connected: true, Asked: true, Org: true, AskedOrg: true, Terms: true}, sandholdUseStepNone},
		{"no account half: settings only", sandholdUseFacts{Org: true}, sandholdUseStepNone},
		{"org shown and in force: through the org", sandholdUseFacts{Asked: true, Org: true, AskedOrg: true}, sandholdUseStepOrg},
		{"org in force beats Terms shown", sandholdUseFacts{Asked: true, Org: true, AskedOrg: true, Terms: true}, sandholdUseStepOrg},
		{"org came since the list was shown", sandholdUseFacts{Asked: true, Org: true, Terms: true}, sandholdUseStepStale},
		{"org went since the list was shown", sandholdUseFacts{Asked: true, AskedOrg: true}, sandholdUseStepStale},
		{"no org, Terms shown: device sign-up", sandholdUseFacts{Asked: true, Terms: true}, sandholdUseStepRegister},
		{"no org, no Terms: browser sign-in", sandholdUseFacts{Asked: true}, sandholdUseStepBrowser},
	}
	for _, tc := range cases {
		if got := sandholdUseStepFor(tc.f); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// sandholdOrgDash gives the dashboard's deps an org path to node (the org
// delivered it) whose connect is connect.
func sandholdOrgDash(t *testing.T, node string, connect func(ctx context.Context, w io.Writer, deps sandholdDeps, node string) error) {
	t.Helper()
	inner := sandholdDashDeps
	sandholdDashDeps = func(cfg string) (sandholdDeps, error) {
		d, err := inner(cfg)
		d.org = &sandholdOrgSeam{
			path: func() (sandholdOrgPath, bool) {
				return sandholdOrgPath{Node: node, NodeName: "Team box", Issuer: "https://org.example", Delivered: true}, true
			},
			connect: connect,
		}
		return d, err
	}
	t.Cleanup(func() { sandholdDashDeps = inner })
}

func sandholdUseOrgPost(t *testing.T, fp string, req sandholdUseAccountReq) (int, map[string]any, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"fingerprint": fp, "account": req})
	return sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/use", string(b), true)
}

// TestSandholdUseOneClickThroughOrg: on an enrolled machine whose org
// delivered its SandHold node, the account view offers the org path (no
// account, no Terms) and one press connects through the org and makes the
// settings, with no device sign-up sent to any node; a click built for the
// device sign-up while the org path is in force is stale and changes
// nothing; a failed org connect changes nothing.
func TestSandholdUseOneClickThroughOrg(t *testing.T) {
	cfgPath, obs, _ := sandholdUseEnv(t)
	f := newSandholdC1Node(t)
	sandholdC1Dash(t, f.srv.URL)
	const orgNode = "https://sandhold.acme.example"
	fail := false
	connects := 0
	sandholdOrgDash(t, orgNode, func(_ context.Context, _ io.Writer, deps sandholdDeps, node string) error {
		connects++
		if fail {
			return errors.New("sandbox connect --org: " + node + " did not accept this member's token")
		}
		return sandholdSaveConnection(deps.observerDir, sandhold.Connection{URL: node, User: "m1", Org: "acme", ConnectedAt: time.Now().UTC(), OrgIssuer: "https://org.example"})
	})

	a := sandholdAccountGet(t)
	if !a.Needed || !a.Org || a.Node != orgNode || a.OrgNodeName != "Team box" || a.OneStep || a.Terms.Version != "" {
		t.Fatalf("account view: %+v", a)
	}
	if got := strings.Join(a.Lines, " "); !strings.Contains(got, "through your org to Team box ("+orgNode+")") || !strings.Contains(got, "No SandHold account is made") {
		t.Fatalf("account lines: %q", got)
	}
	v := sandholdUsePlace(t)

	// A click built for the device sign-up: the path changed, nothing sent.
	if code, m, raw := sandholdUseOrgPost(t, v.Fingerprint, sandholdUseAccountReq{Node: f.srv.URL, Terms: "t-2026-12", DPA: "d-2026-12"}); code != http.StatusConflict || m["code"] != "stale" {
		t.Fatalf("device click on an org machine: %d %s", code, raw)
	}
	// Another node than the org's: stale.
	if code, m, raw := sandholdUseOrgPost(t, v.Fingerprint, sandholdUseAccountReq{Node: "https://other.example", Org: true}); code != http.StatusConflict || m["code"] != "stale" {
		t.Fatalf("other node: %d %s", code, raw)
	}
	// The org refuses the member: nothing changed.
	fail = true
	if code, m, raw := sandholdUseOrgPost(t, v.Fingerprint, sandholdUseAccountReq{Node: orgNode, Org: true}); code != http.StatusUnprocessableEntity || m["code"] != "org_connect_failed" || !strings.Contains(m["fix"].(string), "use:sandbox") {
		t.Fatalf("refused org connect: %d %s", code, raw)
	}
	if _, selected := sandholdUseSettings(t, cfgPath); selected {
		t.Fatal("a failed org connect changed the settings")
	}
	if conn, _ := sandholdLoadConnection(obs); conn != nil {
		t.Fatalf("a failed org connect kept %+v", conn)
	}

	fail = false
	code, m, raw := sandholdUseOrgPost(t, v.Fingerprint, sandholdUseAccountReq{Node: a.Node, Org: true})
	if code != http.StatusOK || m["connected"] != true {
		t.Fatalf("use: %d %s", code, raw)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "Connected through your org to "+orgNode+" as m1 in acme") || !strings.Contains(msg, "No SandHold account was made") {
		t.Fatalf("message: %q", msg)
	}
	sb, selected := sandholdUseSettings(t, cfgPath)
	if !selected || !sb.Enabled || sb.Backends[0] != "sandhold" {
		t.Fatalf("settings: %v %+v", selected, sb)
	}
	if conn, _ := sandholdLoadConnection(obs); conn == nil || conn.URL != orgNode || !conn.ViaOrg() {
		t.Fatalf("connection: %+v", conn)
	}
	if dev, _ := sandholdLoadDevice(obs, orgNode); dev != nil {
		t.Fatal("the org path made a device key")
	}
	if f.posts != 0 || connects != 2 {
		t.Fatalf("device registers %d (want 0), org connects %d (want 2)", f.posts, connects)
	}
}
