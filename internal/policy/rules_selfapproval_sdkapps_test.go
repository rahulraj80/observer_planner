package policy

import "testing"

// TestSelfApprovalSDKApps: approving an app token for the SDK sandbox,
// allowing its profile, agreeing to its data leaving the machine, and
// revoking or removing it are a person's calls, never an agent's (R-165);
// listing the apps and an app asking for a token stay allowed.
func TestSelfApprovalSDKApps(t *testing.T) {
	t.Parallel()
	const base = "http://127.0.0.1:8081"
	cases := []coreRuleCase{
		sh("POST approve an app token", `curl -X POST -H 'X-Observer-Confirm: t' -H 'Content-Type: application/json' -d '{}' `+base+`/api/sdk/apps/app_0011223344556677/approve`, "R-165", DecisionDeny),
		sh("POST allow a profile", `curl -X POST -H 'Content-Type: application/json' -d '{"profile":"py"}' `+base+`/api/sdk/apps/app_00/allow`, "R-165", DecisionDeny),
		sh("POST the data-leaves consent", `curl -X POST -H 'Content-Type: application/json' -d '{}' `+base+`/api/sdk/apps/app_00/consent`, "R-165", DecisionDeny),
		sh("POST revoke", `curl -X POST -d '{}' `+base+`/api/sdk/apps/app_00/revoke`, "R-165", DecisionDeny),
		sh("DELETE an app", `curl -X DELETE -H 'Content-Type: application/json' `+base+`/api/sdk/apps/app_00`, "R-165", DecisionDeny),
		sh("GET the app list is a read", `curl -H 'X-Observer-Confirm: t' `+base+`/api/sdk/apps`, "", 0),
		sh("an app asking for a token only asks", `curl -X POST -H 'Content-Type: application/json' -d '{"name":"bot"}' `+base+`/api/sdk/app-token`, "", 0),
		sh("an app's own sandbox call is not a grant", `curl -X POST -H 'Authorization: Bearer sbat1_x' -d '{}' `+base+`/api/sdk/sandbox/boxes`, "", 0),
	}
	runCoreRuleCases(t, cases, "R-165")
}
