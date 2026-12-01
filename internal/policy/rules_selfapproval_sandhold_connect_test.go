package policy

import "testing"

// TestSelfApprovalSandholdConnect: the SandHold card's Connect buttons sign
// this machine in to a SandHold account, the person's call, never an
// agent's (R-165). Stopping a sign-in, reading where it stands and the
// disconnect stay allowed.
func TestSelfApprovalSandholdConnect(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:8821"
	cases := []coreRuleCase{
		sh("POST the SandHold connect", `curl -X POST -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{}' `+base+`/api/terminal/sandbox/sandhold/connect`, "R-165", DecisionDeny),
		sh("POST the SandHold org connect", `curl -X POST -H 'X-Observer-Confirm: t' -d '{}' `+base+`/api/terminal/sandbox/sandhold/connect/org`, "R-165", DecisionDeny),
		sh("POST the SandHold connect to another node", `curl -X POST -d '{"node":"https://node.example"}' `+base+`/api/terminal/sandbox/sandhold/connect`, "R-165", DecisionDeny),
		sh("GET where the SandHold sign-in stands is a read", `curl -H 'X-Observer-Confirm: t' `+base+`/api/terminal/sandbox/sandhold/connect`, "", 0),
		sh("POST Open in SandHold", `curl -X POST -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{}' `+base+`/api/terminal/sandbox/sandhold/open`, "R-165", DecisionDeny),
		sh("observer sandbox open", `observer sandbox open`, "R-165", DecisionDeny),
		sh("observer sandbox open --no-browser", `observer sandbox open --no-browser --page /sandboxes`, "R-165", DecisionDeny),
		sh("POST the SandHold disconnect only takes access away", `curl -X POST -d '{}' `+base+`/api/terminal/sandbox/sandhold/disconnect`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}
