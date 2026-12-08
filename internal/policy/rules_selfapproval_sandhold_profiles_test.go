package policy

import "testing"

// TestSelfApprovalSandholdProfiles: creating, changing, duplicating and
// deleting a SandHold profile is the person's call, never an agent's
// (R-165); reading the list or one profile stays allowed.
func TestSelfApprovalSandholdProfiles(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:8821"
	cases := []coreRuleCase{
		sh("PUT a new SandHold profile", `curl -X PUT -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{"setup":{"isolation":"sealed"},"etag":""}' `+base+`/api/terminal/sandbox/sandhold/profiles/tools`, "R-165", DecisionDeny),
		sh("PUT an edit of a SandHold profile", `curl -X PUT -H 'Content-Type: application/json' -d '{"setup":{},"etag":"\"2\""}' `+base+`/api/terminal/sandbox/sandhold/profiles/tools`, "R-165", DecisionDeny),
		sh("DELETE a SandHold profile", `curl -X DELETE -H 'Content-Type: application/json' -d '{"etag":"\"1\""}' `+base+`/api/terminal/sandbox/sandhold/profiles/tools`, "R-165", DecisionDeny),
		sh("POST a duplicate of a SandHold profile", `curl -X POST -H 'Content-Type: application/json' -d '{"to":"tools-copy"}' `+base+`/api/terminal/sandbox/sandhold/profiles/tools/duplicate`, "R-165", DecisionDeny),
		sh("GET the SandHold profiles is a read", `curl -H 'X-Observer-Confirm: t' `+base+`/api/terminal/sandbox/sandhold/profiles`, "", 0),
		sh("observer sandbox profiles create", `observer sandbox profiles create tools --isolation sealed --package jq`, "R-165", DecisionDeny),
		sh("observer sandbox profiles edit", `observer sandbox profiles edit tools --allow pypi.org`, "R-165", DecisionDeny),
		sh("observer sandbox profiles dup", `observer sandbox profiles dup tools tools-2`, "R-165", DecisionDeny),
		sh("observer sandbox profiles rm", `observer sandbox profiles rm tools`, "R-165", DecisionDeny),
		sh("observer sandbox profiles ls is a read", `observer sandbox profiles ls`, "", 0),
		sh("observer sandbox profiles show is a read", `observer sandbox profiles show tools --json`, "", 0),
		sh("GET one SandHold profile is a read", `curl -H 'X-Observer-Confirm: t' `+base+`/api/terminal/sandbox/sandhold/profiles/tools`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}

// TestSelfApprovalSandholdSecretRoutes: the dashboard forms of `observer
// sandbox secrets set|rm` are R-165's like the verbs; the list is a read.
func TestSelfApprovalSandholdSecretRoutes(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:8821"
	cases := []coreRuleCase{
		sh("POST a SandHold secret set", `curl -X POST -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{"name":"GH_TOKEN","hosts":["api.github.com"],"value":"x"}' `+base+`/api/terminal/sandbox/sandhold/secrets/set`, "R-165", DecisionDeny),
		sh("POST a SandHold secret rm", `curl -X POST -H 'Content-Type: application/json' -d '{"name":"GH_TOKEN"}' `+base+`/api/terminal/sandbox/sandhold/secrets/rm`, "R-165", DecisionDeny),
		sh("observer sandbox secrets set", `observer sandbox secrets set GH_TOKEN --host api.github.com`, "R-165", DecisionDeny),
		sh("observer sandbox secrets rm", `observer sandbox secrets rm GH_TOKEN --yes`, "R-165", DecisionDeny),
		sh("GET the SandHold secrets is a read", `curl -H 'X-Observer-Confirm: t' `+base+`/api/terminal/sandbox/sandhold/secrets`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}
