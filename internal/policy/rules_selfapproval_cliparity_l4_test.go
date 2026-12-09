package policy

import (
	"strings"
	"testing"
)

// TestSelfApprovalCLIParityL4 pins the cli-parity L4 rows of R-165 (plan
// docs/plans/dashboard-cli-parity-plan-2026-11-06.md): the [guard.cloud]
// consent card's write (B-G5, decision P-2) and the audit chain repair,
// through its dashboard route and its CLI verbs (B-G8), are the developer's
// actions. Reads and dry runs stay allowed.
func TestSelfApprovalCLIParityL4(t *testing.T) {
	t.Parallel()
	cases := []coreRuleCase{
		// The consent card's route: every write matches, the GET is a read.
		sh("PUT the guard cloud consent", `curl -X PUT -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' http://127.0.0.1:8821/api/guard/cloud -d '{"cloud_enabled":true,"reputation_enabled":true}'`, "R-165", DecisionDeny),
		sh("PUT turning the judge on", `curl -X PUT http://localhost:8821/api/guard/cloud -d '{"llm_judge":{"enabled":true,"endpoint":"https://x.example/v1"}}'`, "R-165", DecisionDeny),
		sh("PUT the guard cloud dry run", `curl -X PUT 'http://127.0.0.1:8821/api/guard/cloud?dry_run=1' -d '{"cloud_enabled":true}'`, "R-165", DecisionDeny),
		sh("POST to the guard cloud route", `curl -X POST http://127.0.0.1:8821/api/guard/cloud -d '{}'`, "R-165", DecisionDeny),
		sh("GET the guard cloud state is a read", `curl http://127.0.0.1:8821/api/guard/cloud`, "", 0),
		// The chain repair route: every write matches (an apply rewrites
		// guard_events rows), the GET is a read.
		sh("POST a chain repair apply", `curl -X POST -H 'X-Observer-Confirm: t' http://127.0.0.1:8821/api/guard/jobs/chain -d '{"kind":"relink-gaps-apply"}'`, "R-165", DecisionDeny),
		sh("POST a chain repair dry run", `curl -X POST http://127.0.0.1:8821/api/guard/jobs/chain -d '{"kind":"dedup-events"}'`, "R-165", DecisionDeny),
		sh("GET the chain repair kinds is a read", `curl http://127.0.0.1:8821/api/guard/jobs/chain`, "", 0),
		// The CLI verbs: an apply rewrites the chain, a report does not.
		sh("guard repair-anchors --apply", `observer guard repair-anchors --apply`, "R-165", DecisionDeny),
		sh("guard dedup-events --apply", `observer guard dedup-events --apply --keep-hashes`, "R-165", DecisionDeny),
		sh("guard relink-gaps --apply", `observer guard relink-gaps --apply`, "R-165", DecisionDeny),
		sh("guard relink-gaps --apply=false still matches (deny-biased)", `observer guard relink-gaps --apply=false`, "R-165", DecisionDeny),
		sh("guard repair-anchors through npx", `npx -y @superbased/observer guard repair-anchors --apply --radius 0`, "R-165", DecisionDeny),
		sh("guard repair-anchors dry run is a read", `observer guard repair-anchors --radius 0`, "", 0),
		sh("guard dedup-events dry run is a read", `observer guard dedup-events`, "", 0),
		sh("guard relink-gaps dry run is a read", `observer guard relink-gaps`, "", 0),
		sh("guard verify-audit is a read", `observer guard verify-audit`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}

// TestCLIParityL4AdviceNamesTheDashboard pins the rule advice rewording (plan
// section 3): advice the dashboard shows as a rule tooltip, and an agent or
// the CLI reads, names the dashboard place first and keeps the CLI twin.
func TestCLIParityL4AdviceNamesTheDashboard(t *testing.T) {
	t.Parallel()
	advice := map[string][]string{}
	for _, r := range builtinRules() {
		advice[r.ID] = append(advice[r.ID], r.Advice)
	}
	cases := []struct {
		rule      string
		dashboard string
		cli       string
	}{
		{"R-301", "Security > MCP", "observer guard mcp approve"},
		{"R-302", "Security > MCP", "observer guard mcp approve"},
		{"R-305", "Security > MCP", "observer guard mcp approve"},
		{"T-505", "Security > MCP", "observer guard mcp approve"},
		{"R-204", "Apply policy changes", "observer guard compile"},
		{"B-601", "Security > Budgets", "[guard.budget].session_usd"},
		{"B-602", "Security > Budgets", "[guard.budget].daily_usd"},
		{"B-603", "Settings > Guard", "[guard.budget].monthly_usd"},
		{"B-604", "Settings > Guard", "[guard.budget].weekly_usd"},
		{"B-621", "Settings > Guard", "[guard.budget].session_tokens"},
		{"B-622", "Settings > Guard", "[guard.budget].daily_tokens"},
		{"B-623", "Settings > Guard", "[guard.budget].monthly_tokens"},
		{"B-624", "Settings > Guard", "[guard.budget].weekly_tokens"},
		{"R-150", "Settings > Guard", "[guard.boundary] allow_paths"},
		{"T-502", "Settings > Guard", "[guard.boundary].allow_paths"},
		{"R-111", "Settings > Guard", "[guard.boundary]"},
		{"R-172", "Settings > Guard", "[guard."},
		{"R-190", "Settings > Guard", "[guard.prompt] allow"},
	}
	for _, tc := range cases {
		rows, ok := advice[tc.rule]
		if !ok {
			t.Errorf("%s: no such rule in the built-in table", tc.rule)
			continue
		}
		// A rule may carry several advice rows (R-172 has three); a row that
		// names no CLI or config twin at all (e.g. "pass credentials via
		// files") has nothing to order. Every row that names the twin must
		// name the dashboard place first, and at least one row must name it.
		checked := 0
		for _, a := range rows {
			d, c := strings.Index(a, tc.dashboard), strings.Index(a, tc.cli)
			if c < 0 {
				continue
			}
			checked++
			if d < 0 || c < d {
				t.Errorf("%s advice must name %q before %q: %q", tc.rule, tc.dashboard, tc.cli, a)
			}
		}
		if checked == 0 {
			t.Errorf("%s: no advice row names %q any more", tc.rule, tc.cli)
		}
	}
}

// TestSelfApprovalT18TelemetryAndRescan pins the T18.3 rows of R-165: the CLI
// verbs whose dashboard twins refuse an AI agent (usage telemetry changes)
// and `guard rescan`, which persists new verdicts, are the developer's.
// Reads stay allowed.
func TestSelfApprovalT18TelemetryAndRescan(t *testing.T) {
	t.Parallel()
	cases := []coreRuleCase{
		sh("guard rescan", `observer guard rescan`, "R-165", DecisionDeny),
		sh("guard rescan through npx", `npx -y @superbased/observer guard rescan`, "R-165", DecisionDeny),
		sh("telemetry enable", `observer telemetry enable`, "R-165", DecisionDeny),
		sh("telemetry disable", `observer telemetry disable`, "R-165", DecisionDeny),
		sh("telemetry consent off", `observer telemetry consent off`, "R-165", DecisionDeny),
		sh("telemetry register", `observer telemetry register --code abc`, "R-165", DecisionDeny),
		sh("telemetry reset-id", `observer telemetry reset-id --yes`, "R-165", DecisionDeny),
		sh("telemetry delete", `observer telemetry delete --yes`, "R-165", DecisionDeny),
		sh("telemetry link join", `observer telemetry link join ABCD-1234`, "R-165", DecisionDeny),
		sh("telemetry nudge-scan --apply", `observer telemetry nudge-scan --apply`, "R-165", DecisionDeny),
		sh("telemetry nudge-scan report is a read", `observer telemetry nudge-scan --days 7`, "", 0),
		sh("telemetry show is a read", `observer telemetry show`, "", 0),
		sh("telemetry data is a read", `observer telemetry data`, "", 0),
		sh("aggregate enable", `observer aggregate enable --yes`, "R-165", DecisionDeny),
		sh("aggregate submit", `observer aggregate submit --month 2026-11`, "R-165", DecisionDeny),
		sh("aggregate submit dry run is a rehearsal", `observer aggregate submit --month 2026-11 --dry-run`, "", 0),
		sh("aggregate preview is a read", `observer aggregate preview`, "", 0),
		sh("aggregate disable stops sharing", `observer aggregate disable`, "", 0),
		sh("guard status is a read", `observer guard status`, "", 0),
	}
	runCoreRuleCases(t, cases)
}

// TestSelfApprovalT18DaemonOnlyVerbs pins the CLI verbs whose daemon routes
// already refuse an AI agent (personOnly): sandbox oci devcontainer accept,
// cloud-session init and cloud-session remove. Every spelling is denied;
// --help stays open.
func TestSelfApprovalT18DaemonOnlyVerbs(t *testing.T) {
	t.Parallel()
	var cases []coreRuleCase
	for _, v := range []struct{ name, verb string }{
		{"devcontainer accept", "sandbox oci devcontainer accept"},
		{"cloud-session init", "cloud-session init"},
		{"cloud-session remove", "cloud-session remove"},
	} {
		first, rest := v.verb[:strings.IndexByte(v.verb, ' ')], v.verb[strings.IndexByte(v.verb, ' ')+1:]
		cases = append(cases,
			sh(v.name+" plain", "observer "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" with flags", "observer "+v.verb+" --agent claude-code --repo .", "R-165", DecisionDeny),
			sh(v.name+" flags first", "observer --config /tmp/c.toml "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" flag with value before the verb", "observer --config /tmp/c.toml "+first+" --repo . "+rest, "R-165", DecisionDeny),
			sh(v.name+" through npx", "npx -y @superbased/observer "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" through npx flags first", "npx -y @superbased/observer --config /tmp/c.toml "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" dry run still denied", "observer "+v.verb+" --dry-run", "R-165", DecisionDeny),
			sh(v.name+" help is open", "observer "+v.verb+" --help", "", 0),
		)
	}
	runCoreRuleCases(t, cases)
}

// TestSelfApprovalTelemetryRoutes pins the U149b rows: curl to the usage
// telemetry card's write routes is held like the CLI verbs above, so the
// route is no easier way to change the person's telemetry choice; the reads
// stay open and the nudge scan is a write only when it applies.
func TestSelfApprovalTelemetryRoutes(t *testing.T) {
	t.Parallel()
	post := `curl -X POST -H 'Content-Type: application/json' -H 'X-Observer-Confirm: t' http://127.0.0.1:8821/api/telemetry/`
	cases := []coreRuleCase{
		sh("POST enable", post+`enable -d '{}'`, "R-165", DecisionDeny),
		sh("POST disable", post+`disable -d '{}'`, "R-165", DecisionDeny),
		sh("POST consent", post+`consent -d '{"tier":"off"}'`, "R-165", DecisionDeny),
		sh("POST register", post+`register -d '{"code":"x"}'`, "R-165", DecisionDeny),
		sh("POST reset-id", post+`reset-id -d '{}'`, "R-165", DecisionDeny),
		sh("POST delete", post+`delete -d '{}'`, "R-165", DecisionDeny),
		sh("POST link join", post+`link/join -d '{"code":"x"}'`, "R-165", DecisionDeny),
		sh("POST link leave", post+`link/leave -d '{}'`, "R-165", DecisionDeny),
		sh("POST nudge-scan apply", post+`nudge-scan -d '{"apply":true}'`, "R-165", DecisionDeny),
		sh("POST nudge-scan report is a read", post+`nudge-scan -d '{"days":7}'`, "", 0),
		sh("GET settings is a read", `curl http://127.0.0.1:8821/api/telemetry/settings`, "", 0),
		sh("GET link is a read", `curl http://127.0.0.1:8821/api/telemetry/link`, "", 0),
		sh("python POSTs enable", `python3 -c "import urllib.request as u; u.urlopen(u.Request('http://127.0.0.1:8821/api/telemetry/enable', data=b'{}'))"`, "R-165", DecisionDeny),
	}
	runCoreRuleCases(t, cases)
}

// TestSelfApprovalT18DaemonOnlyVerbs pins the four CLI verbs whose daemon
// routes already refuse an AI agent (personOnly): sandbox key, sandbox oci
// devcontainer accept, cloud-session init and cloud-session remove. Every
// spelling is denied; --help stays open.
func TestSelfApprovalT18DaemonOnlyVerbs(t *testing.T) {
	t.Parallel()
	var cases []coreRuleCase
	for _, v := range []struct{ name, verb string }{
		{"sandbox key", "sandbox key"},
		{"devcontainer accept", "sandbox oci devcontainer accept"},
		{"cloud-session init", "cloud-session init"},
		{"cloud-session remove", "cloud-session remove"},
	} {
		first, rest := v.verb[:strings.IndexByte(v.verb, ' ')], v.verb[strings.IndexByte(v.verb, ' ')+1:]
		cases = append(cases,
			sh(v.name+" plain", "observer "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" with flags", "observer "+v.verb+" --agent claude-code --repo . --ttl 1h --name x", "R-165", DecisionDeny),
			sh(v.name+" flags first", "observer --config /tmp/c.toml "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" flag with value before the verb", "observer --config /tmp/c.toml "+first+" --repo . "+rest, "R-165", DecisionDeny),
			sh(v.name+" through npx", "npx -y @superbased/observer "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" through npx flags first", "npx -y @superbased/observer --config /tmp/c.toml "+v.verb, "R-165", DecisionDeny),
			sh(v.name+" dry run still denied", "observer "+v.verb+" --dry-run", "R-165", DecisionDeny),
			sh(v.name+" help is open", "observer "+v.verb+" --help", "", 0),
		)
	}
	runCoreRuleCases(t, cases)
}
