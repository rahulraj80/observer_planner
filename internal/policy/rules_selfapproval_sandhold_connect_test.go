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

// TestSelfApprovalSandholdUse: Use SandHold (the card's button and
// `observer sandbox use sandhold`) turns on sandboxed launches on SandHold,
// the person's call (R-165). Stop using SandHold (`.../use/undo`, `--undo`)
// only takes that away and a dry run only prints, so both stay allowed.
func TestSelfApprovalSandholdUse(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:8821"
	cases := []coreRuleCase{
		sh("POST Use SandHold", `curl -X POST -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{"fingerprint":"f"}' `+base+`/api/terminal/sandbox/sandhold/use`, "R-165", DecisionDeny),
		sh("POST Stop using SandHold only takes it away", `curl -X POST -H 'X-Observer-Confirm: t' -d '{"fingerprint":"f"}' `+base+`/api/terminal/sandbox/sandhold/use/undo`, "", 0),
		sh("observer sandbox use sandhold", `observer sandbox use sandhold`, "R-165", DecisionDeny),
		sh("observer sandbox use sandhold --yes", `observer sandbox use sandhold --yes`, "R-165", DecisionDeny),
		sh("observer sandbox use sandhold --undo only takes it away", `observer sandbox use sandhold --undo --yes`, "", 0),
		sh("observer sandbox use sandhold --dry-run only prints", `observer sandbox use sandhold --dry-run`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}
