package main

import (
	"strings"
)

// cliwebtwins.go is the CLI -> web parity table (T18, Rahul 2026-12-07:
// "anything that we do on console, we should also be able to do via the web
// UI"), the reverse of webparity.go. A route verb (dashverbs.go, or a verb a
// webparity.go row names) needs no row: its twin is the page that calls its
// route, and TestEveryCLIVerbHasAWebTwin finds that page by scanning the web
// app's sources. Every OTHER leaf verb of the command tree has one row here:
//
//   - Page + Route: the page (a file under web/src, or webcloud/src for an
//     Observer Cloud console route) that does the same thing through Route,
//     which the app must call (checked: the page exists and a file of the
//     app spells the route, usually the page or its lib/api.ts client);
//   - Exempt: why it cannot be a web action. The reason starts with one of
//     the kinds in cliWebExemptKinds;
//   - TODO: a gap not built yet; cliWebTwinTODOMax only shrinks.
//
// The org console's route verbs are checked against web2 by
// TestEveryOrgConsoleVerbHasAWebTwin; their exemptions are orgConsoleWebExempt.

// cliWebTwins is the CLI -> web parity table (T18, Rahul 2026-12-07:
// "anything that we do on console, we should also be able to do via the web
// UI"), the reverse of webparity.go. A route verb (dashverbs.go, or a verb a
// webparity.go row names) needs no row: its twin is the page that calls its
// route, and TestEveryCLIVerbHasAWebTwin finds that page by scanning the web
// app's sources. Every OTHER leaf verb of the command tree has one row here:
//
//   - Page + Route: the page (a file under web/src, or webcloud/src for an
//     Observer Cloud console route) that does the same thing through Route,
//     which the app must call (checked: the page exists and a file of the
//     app spells the route, usually the page or its lib/api.ts client);
//   - Exempt: why it cannot be a web action. The reason starts with one of
//     the kinds in cliWebExemptKinds;
//   - TODO: a gap not built yet; cliWebTwinTODOMax only shrinks.
//
// The org console (`observer org-console`, web2) is private-only.

// cliWebTwin is one row.
type cliWebTwin struct {
	Page   string
	Route  string
	Exempt string
	TODO   string
}

// cliWebTwinTODOMax is the ratchet on TODO rows: lower it when a twin lands.
const cliWebTwinTODOMax = 158

// cliWebExemptKinds are the only reasons a verb may have no web twin.
var cliWebExemptKinds = []string{
	"tty",       // it runs an interactive program in the caller's own terminal
	"daemon",    // it starts, stops or is the server that serves the web UI (or another foreground server)
	"machine",   // a program calls it (an AI tool's hook, an MCP client, CI, the daemon itself), not a person
	"localfile", // its whole point is a file or directory the caller names on their own machine
	"bootstrap", // it runs before the web server exists, or where none exists
	"generic",   // a generic caller whose every reachable route has a page (checked)
	"help",      // it prints reference text and changes nothing
	"trust",     // it holds or changes the trust root the web session itself depends on
}

// check reports what is wrong with a row ("" = sound).
func (r cliWebTwin) check() string {
	set := 0
	for _, s := range []string{r.Page, r.Exempt, r.TODO} {
		if strings.TrimSpace(s) != "" {
			set++
		}
	}
	if set != 1 {
		return "set exactly one of Page, Exempt, TODO"
	}
	if (r.Page != "") != (r.Route != "") {
		return "a Page row names the Route its page calls (and only a Page row does)"
	}
	if r.Exempt != "" {
		kind, why, ok := strings.Cut(r.Exempt, ": ")
		if !ok || strings.TrimSpace(why) == "" {
			return "an exemption reads \"<kind>: <reason>\""
		}
		for _, k := range cliWebExemptKinds {
			if k == kind {
				return ""
			}
		}
		return "exemption kind " + kind + " is not one of " + strings.Join(cliWebExemptKinds, ", ")
	}
	return ""
}

// cliWebTwins is the table.
var cliWebTwins = map[string]cliWebTwin{
	"update extension-version":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry reset-id":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry register":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry nudge-scan":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry enable":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry disable":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry delete":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry data":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"security scan history":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"security editor":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report latency":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report errors":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report cache":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"process findings":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views save":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views list":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views delete":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces tail":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces show":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces list":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts show":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts rollout":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts rollback":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts list":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts label":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts diff":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts create":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs egress lint":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts slack test":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts slack set":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts rules set":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts rules list":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts pagerduty test":       {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts pagerduty set":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission test":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission status":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission setup":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission budget status":     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm setup":                       {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm remove":                      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm list":                        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"kinds stats":                     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"kinds backfill":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard rescan":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard repair-anchors":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard relink-gaps":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard dedup-events":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"file state":                      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"export-xlsx":                     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"eval dataset list":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"eval dataset create-from-traces": {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"demoseed":                        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cost":                            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"config reload":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"components teardown":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"codex-support":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cloud-session token revoke":      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cloud-session token list":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing triage":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing session":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing opportunities":          {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ledger":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing diagnose":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing coaching":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ask-past":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ask":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	// The org console's own verbs (its route verbs are checked against web2).
	// Hidden verbs other programs call.
	"enroll":                            {Page: "pages/settings/EnrolmentSection.tsx", Route: "/api/enrolment/enrol"},
	"org enroll":                        {Page: "pages/settings/EnrolmentSection.tsx", Route: "/api/enrolment/enrol"},
	"org unenroll":                      {Page: "pages/settings/AccountSection.tsx", Route: "/api/enrolment/leave"},
	"cloud-session otel-receiver serve": {Exempt: "daemon: the foreground loopback receiver `otel-receiver ensure` starts inside a cloud agent's sandbox"},
	"cloud-session worker serve":        {Exempt: "daemon: the background proxy `worker start` runs on a customer worker"},
	"guard control-probe-child":         {Exempt: "machine: a child process the guard's control probe spawns to test itself"},
	"hook-bridge":                       {Exempt: "machine: Windows runs it to reach a WSL daemon's hook"},
	"mcp-relay wrap":                    {Exempt: "machine: the stdio wrapper a wrapped AI client spawns for its MCP server"},
	"process-bridge":                    {Exempt: "machine: streams process events to the WSL cross-OS bridge"},
	"sandbox relay-gate":                {Exempt: "machine: the capture relay runs a sandboxed launch's checks host-side through it"},
	"security precommit":                {Exempt: "machine: the git pre-commit hook's secret check"},
	"security prepush":                  {Exempt: "machine: the git pre-push hook's secret check"},
	"security provenance trailer":       {Exempt: "machine: the prepare-commit-msg hook step"},
	"security scan-child":               {Exempt: "machine: the dependency scan child the daemon starts through its runner"},
	"shell-wrap launch-env":             {Exempt: "machine: a Windows bridge shim calls it through wsl.exe"},
	"cloud grade-commit":                {Page: "components/projectdetail/PromptsTab.tsx", Route: "POST /api/project/{id}/prompts/{action_id}/grade"}, // the route's cloud tier calls CommitAlignmentAvailability, the function whose answer the verb prints
	"cloud job":                         {TODO: "no dashboard route shows one hosted enrichment job's status"},
	"unenroll":                          {Page: "pages/settings/AccountSection.tsx", Route: "/api/enrolment/leave"},
	"sdk status":                        {Exempt: "machine: the SDK sandbox status an app reads with its own Bearer sandbox token; the route refuses any browser request by design (SDKSBX-2)"},
	"statusline":                        {Page: "pages/settings/StatuslineCard.tsx", Route: "/api/statusline"},
	"eval run":                          {TODO: "scoring a dataset runs in the CLI process; GET /api/obs/eval/experiments/{id} (AppEvals run slide-over) only reads an SDK experiment"},
	// `observer api`: the dashboard's generic caller.
	"api get":                             {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api post":                            {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api put":                             {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api patch":                           {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api delete":                          {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"advise":                              {Page: "pages/Suggestions.tsx", Route: "GET /api/suggestions"},
	"agent-config common clear":           {Page: "pages/agentconfig/CommonTab.tsx", Route: "POST /api/agent-config/common/save"},
	"agent-config unset":                  {Page: "pages/agentconfig/ToolsTab.tsx", Route: "POST /api/agent-config/save"},
	"aggregate disable":                   {TODO: "only GET /api/me/aggregate-share exists; needs disable route + control on You page"},
	"aggregate enable":                    {TODO: "needs consent/enable route + disclosure dialog"},
	"aggregate preview":                   {TODO: "no route"},
	"aggregate submit":                    {TODO: "no route"},
	"aider":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"aigateway env":                       {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway keys mint":                 {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway policy set":                {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway policy show":               {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway providers":                 {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway setup":                     {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway status":                    {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway token clear":               {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway token set":                 {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway token status":              {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway upstreams add":             {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway upstreams disable":         {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway upstreams list":            {TODO: "its twin is an org console (web2) page, which is private-only"},
	"antigravity-cli":                     {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"apps lane add":                       {Page: "pages/apps/ModelCalls.tsx", Route: "POST /api/apps/lanes"},
	"archive reclaim":                     {Exempt: "daemon: --run swaps the live database (VACUUM INTO) and needs the daemon that serves the web UI stopped; the measuring half is Settings > Storage (GET /api/storage)"},
	"archive rehydrate":                   {TODO: "no route"},
	"archive status":                      {TODO: "no route"},
	"benchmark export":                    {Page: "pages/Benchmarks.tsx", Route: "GET /api/benchmarks/{run_id}/export"},
	"browser hook":                        {Exempt: "machine: the browser extension's native host pipes a captured chatbot turn to it on stdin"},
	"chart cache-share":                   {TODO: "timeseries no chart"},
	"claude":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cline-cli":                           {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cloud-agents disconnect":             {Page: "pages/settings/CloudAgentsCard.tsx", Route: "POST /api/cloud-agents/accounts/{id}/disconnect"},
	"cloud-agents users":                  {Page: "pages/settings/CloudAgentsCard.tsx", Route: "POST /api/cloud-agents/accounts/{id}/users"},
	"cloud-session defer":                 {Exempt: "machine: an exit-code probe the plugin's hooks run inside a cloud agent's sandbox"},
	"cloud-session flush":                 {Exempt: "bootstrap: runs inside a managed cloud agent's sandbox, where no dashboard exists"},
	"cloud-session gate":                  {Exempt: "machine: the guard gate the hooks run inside a cloud agent's sandbox"},
	"cloud-session init":                  {TODO: "no route"},
	"cloud-session otel-receiver ensure":  {Exempt: "bootstrap: starts a loopback receiver inside a cloud agent's sandbox, where no dashboard exists"},
	"cloud-session remove":                {TODO: "no route"},
	"cloud-session setup":                 {Exempt: "bootstrap: the vendor sandbox's setup step builds the database the committed MCP server reads; no dashboard exists there"},
	"cloud-session status":                {Exempt: "bootstrap: reports whether this process runs inside a cloud agent's sandbox; it means nothing to the dashboard host"},
	"cloud-session token mint":            {Page: "pages/settings/CloudSessionTokensCard.tsx", Route: "POST /api/cloud-session/tokens"},
	"cloud-session worker check":          {Exempt: "bootstrap: runs on customer-run worker compute for one agent run, where no dashboard exists"},
	"cloud-session worker run":            {Exempt: "daemon: a foreground proxy plus the agent child on a customer worker"},
	"cloud-session worker start":          {Exempt: "daemon: starts a background proxy on a customer worker for one run"},
	"cloud-session worker stop":           {Exempt: "daemon: stops the customer worker's proxy for one run"},
	"codeintel architecture":              {TODO: "no route"},
	"codeintel deadcode":                  {TODO: "no route"},
	"codeintel explain":                   {TODO: "no route"},
	"codeintel impact":                    {TODO: "no route"},
	"codeintel query":                     {TODO: "no route"},
	"codeintel related":                   {TODO: "no route"},
	"codeintel search":                    {TODO: "no route"},
	"codeintel similar":                   {TODO: "no route"},
	"codeintel surfaces":                  {TODO: "no route"},
	"codex":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"command-code":                        {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"components add":                      {Page: "pages/Components.tsx", Route: "POST /api/components/apply"},
	"components remove":                   {Page: "pages/Components.tsx", Route: "POST /api/components/apply"},
	"components show":                     {Page: "pages/Components.tsx", Route: "GET /api/components"},
	"config migrate":                      {TODO: "restart migrates"},
	"config proposals reject":             {Page: "pages/settings/SettingsProposalsCard.tsx", Route: "POST /api/config/proposals/{id}/resolve"},
	"contract":                            {TODO: "no route"},
	"copilot-cli":                         {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"crush":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cursor":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"dashboard":                           {Exempt: "daemon: it is the server that serves the web UI"},
	"db import":                           {Exempt: "localfile: merges another observer.db file the caller names on their own machine"},
	"delivery connect":                    {Page: "pages/settings/CodeHostsCard.tsx", Route: "POST /api/delivery/links"},
	"devin":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"digest send":                         {TODO: "no route"},
	"droid":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"eval scorers":                        {TODO: "no route"},
	"experiment start":                    {Page: "components/ExperimentsCard.tsx", Route: "POST /api/experiments"},
	"export":                              {TODO: "export.xlsx no caller"},
	"freebuff":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"gemini":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"goose":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"grok":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"guard disable":                       {Page: "pages/Security.tsx", Route: "PUT /api/config/section/guard"},
	"guard enable":                        {Page: "pages/Security.tsx", Route: "PUT /api/config/section/guard"},
	"guard mcp report":                    {Page: "pages/Security.tsx", Route: "GET /api/guard/mcp"},
	"guard report":                        {Page: "pages/Security.tsx", Route: "POST /api/guard/evidence"},
	"guard revoke":                        {Page: "pages/Security.tsx", Route: "DELETE /api/guard/approvals/{id}"},
	"guidance scan":                       {TODO: "no POST"},
	"handoff list":                        {TODO: "no route"},
	"hermes":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"hook":                                {Exempt: "machine: an AI tool's hook calls it with the event on stdin"},
	"ide":                                 {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"index delete":                        {TODO: "no route"},
	"index ignore":                        {TODO: "no route"},
	"index status":                        {TODO: "no route"},
	"intel enable":                        {Page: "pages/settings/OrgIntelSection.tsx", Route: "POST /api/intel/accept"},
	"junie":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kilo":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kimi":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kiro":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"learn":                               {TODO: "no route"},
	"loc reconcile":                       {TODO: "no route"},
	"mcp connect":                         {Page: "components/security/MCPAccessSection.tsx", Route: "GET /api/mcp-access/status"},
	"mcp relay":                           {Exempt: "machine: the foreground stdio relay a wrapped AI client spawns for its MCP server"},
	"mcp-audit denied":                    {TODO: "no route"},
	"mcp-audit list":                      {TODO: "no route"},
	"mcp-audit purge":                     {TODO: "no route"},
	"mcp-audit stats":                     {TODO: "no route"},
	"mcp-audit top-paths":                 {TODO: "no route"},
	"mcp-relay restore":                   {Page: "components/security/MCPAccessSection.tsx", Route: "POST /api/jobs/mcp-unwrap"},
	"mcp-relay status":                    {Page: "components/security/MCPAccessSection.tsx", Route: "GET /api/mcp-access/status"},
	"metrics":                             {Exempt: "daemon: serves Prometheus /metrics in the foreground"},
	"model-value":                         {TODO: "no route"},
	"muse":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"obs admission lint":                  {TODO: "no route"},
	"obs admission simulate":              {TODO: "no route"},
	"obs admission verify":                {TODO: "no route"},
	"obs alerts pagerduty clear":          {Page: "pages/AppAlerts.tsx", Route: "PUT /api/obs/alerts/pagerduty"},
	"obs alerts slack clear":              {Page: "pages/AppAlerts.tsx", Route: "PUT /api/obs/alerts/slack"},
	"obs eval dataset create-from-traces": {TODO: "snapshotting recent spans into a dataset runs in the CLI process; AppEvals New dataset (POST /api/obs/eval/datasets) creates an empty one"},
	"obs eval dataset list":               {Page: "pages/AppEvals.tsx", Route: "GET /api/obs/eval/datasets"},
	"obs eval run":                        {TODO: "no route"},
	"obs eval scorers":                    {TODO: "no route"},
	"open-interpreter":                    {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"openclaw":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"opencode":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"org backfill":                        {Page: "pages/settings/EnrolmentSection.tsx", Route: "POST /api/enrolment/share-history"},
	"org emit-managed-settings":           {TODO: "no route"},
	"org policy decline":                  {Page: "pages/settings/PolicyFamiliesCard.tsx", Route: "POST /api/enrolment/policy-families/decide"},
	"org policy repair":                   {TODO: "no route"},
	"org request":                         {Page: "pages/Requests.tsx", Route: "POST /api/requests"}, // the route sends through PostAccessRequest; PostOrgRequest wraps it
	"org requests":                        {Page: "pages/Requests.tsx", Route: "GET /api/requests"},  // the handler calls ListMyOrgRequests, as the verb does
	"pi":                                  {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"plans refresh":                       {Page: "pages/Plans.tsx", Route: "POST /api/plans/accounts/{id}/refresh"},
	"plans sources":                       {Page: "components/plans/AddAccountModal.tsx", Route: "GET /api/plans"},
	"plans usage":                         {Page: "components/plans/UsageByDay.tsx", Route: "GET /api/plans/accounts/{id}/usage"},
	"pool":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"predict":                             {Page: "components/cockpit/CockpitContent.tsx", Route: "GET /api/session/{id}/predict"},
	"prime-agent":                         {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"process compact":                     {TODO: "no route"},
	"process list":                        {Page: "components/ProcessesSection.tsx", Route: "GET /api/session/{id}/processes"},
	"process prune":                       {Page: "pages/Settings.tsx", Route: "POST /api/prune/run"},
	"process stats":                       {TODO: "no route"},
	"process status":                      {TODO: "no route"},
	"process tree":                        {Page: "components/ProcessesSection.tsx", Route: "GET /api/session/{id}/processes"},
	"profile create":                      {Page: "pages/Settings.tsx", Route: "POST /api/config/profiles"},
	"profile delete":                      {Page: "pages/Settings.tsx", Route: "DELETE /api/config/profiles/{name}"},
	"profile set":                         {Page: "pages/Settings.tsx", Route: "PATCH /api/config/profiles/{name}"},
	"proxy start":                         {Exempt: "daemon: runs the proxy server in the foreground (the daemon runs it already)"},
	"qoder":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"qwen":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"relay serve":                         {Exempt: "daemon: the foreground fail-open relay server on the Windows host"},
	"relay status":                        {Page: "pages/settings/HealthSection.tsx", Route: "GET /api/health/doctor"},
	"report share":                        {TODO: "no route"},
	"request access":                      {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request budget":                      {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request component":                   {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request feature":                     {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request model":                       {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request tool":                        {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request withdraw":                    {Page: "pages/Requests.tsx", Route: "POST /api/requests/{id}/withdraw"},
	"routing advise":                      {Page: "pages/Routing.tsx", Route: "GET /api/routing/decisions"},
	"routing import-benchmark":            {TODO: "no route"},
	"run":                                 {Exempt: "machine: the shell-filter wrapper the shell-wrap integration runs around a command"},
	"sandbox content fetch":               {TODO: "no route"},
	"sandbox content status":              {TODO: "no route"},
	"sandbox hosted adopt":                {Exempt: "tty: re-attaches the caller's own terminal to a running hosted box whose helper is gone"},
	"sandbox hosted leftovers":            {Page: "components/SandboxHostedStatus.tsx", Route: "GET /api/terminal/sandbox/hosted"},
	"sandbox oci devcontainer accept":     {TODO: "no route"},
	"sandbox oci devcontainer revoke":     {TODO: "no route"},
	"sandbox oci forget-engine":           {TODO: "no route"},
	"sandbox oci image prune":             {TODO: "no route"},
	"sandbox oci image pull":              {TODO: "no route"},
	"sandbox oci pull":                    {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox org-shell discard":           {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/{verb}"},
	"sandbox org-shell fetch":             {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/fetch"},
	"sandbox org-shell hold":              {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/hold"},
	"sandbox org-shell opt-out":           {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/laptop-relay"},
	"sandbox profiles dup":                {Page: "components/SandholdProfiles.tsx", Route: "PUT /api/terminal/sandbox/sandhold/profiles/{name}"}, // Duplicate opens a copy of the profile in the editor and saves it under the new name
	"sandbox profiles create":             {Page: "components/SandholdProfiles.tsx", Route: "PUT /api/terminal/sandbox/sandhold/profiles/{name}"},
	"sandbox secrets rm":                  {TODO: "no route"},
	"sandbox secrets set":                 {TODO: "no route"},
	"sandbox secrets show":                {Page: "components/SandholdProfiles.tsx", Route: "GET /api/terminal/sandbox/sandhold/secrets"},
	"sandbox setup check":                 {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/check"},
	"sandbox setup records":               {Page: "components/SandboxSetupPanel.tsx", Route: "GET /api/terminal/sandbox/setup/{backend}"},
	"sandbox setup repair":                {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox setup undo":                  {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox setup update":                {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sdk sign-in":                         {Page: "pages/settings/SdkDestinationCard.tsx", Route: "POST /api/sdk/credential"},
	"sdk sign-out":                        {Page: "pages/settings/SdkDestinationCard.tsx", Route: "DELETE /api/sdk/credential"},
	"security actionlint":                 {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security assess box install-nuclei":  {TODO: "no route"},
	"security assess check":               {Exempt: "machine: a dry-run lint of an assessment.json the agent writes during the run; the dashboard's validate records the run's stored copy (a different operation)"},
	"security code install-opengrep":      {Page: "components/security/OpengrepScannerCard.tsx", Route: "GET /api/security/code/install"},
	"security code refresh":               {TODO: "no route"},
	"security code rules import":          {TODO: "no route"},
	"security code rules list":            {TODO: "no route"},
	"security code scan":                  {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security code status":                {Page: "components/security/OpengrepScannerCard.tsx", Route: "GET /api/security/code/install"},
	"security deps check":                 {TODO: "no route"},
	"security deps disclosure":            {Page: "pages/codesecurity/PackageChecksCard.tsx", Route: "POST /api/security/deps"},
	"security deps import":                {TODO: "no route"},
	"security exception add":              {Page: "pages/codesecurity/FindingDrawer.tsx", Route: "POST /api/security/exceptions"},
	"security exception request":          {TODO: "POST /api/requests; no finding button"},
	"security export":                     {TODO: "no route"},
	"security githooks install":           {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/githooks"},
	"security githooks uninstall":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/githooks"},
	"security iac scan":                   {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security iac status":                 {Page: "components/security/IaCInstallCard.tsx", Route: "GET /api/security/iac/install"},
	"security licenses":                   {TODO: "no route"},
	"security lookup kinds":               {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup mode":                {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup private":             {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup withdraw":            {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security provenance consent":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/provenance"},
	"security provenance export":          {TODO: "no route"},
	"security provenance records":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "GET /api/security/provenance"},
	"security provenance rotate-key":      {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/provenance"},
	"security report":                     {TODO: "no route"},
	"security sbom export":                {Page: "pages/codesecurity/SbomExportButton.tsx", Route: "GET /api/security/sbom"},
	"security sbom scan":                  {TODO: "no route"},
	"security scan artifacts disable":     {Page: "components/security/ArtifactFoldersRow.tsx", Route: "PUT /api/security/artifacts"},
	"security scan artifacts enable":      {Page: "components/security/ArtifactFoldersRow.tsx", Route: "PUT /api/security/artifacts"},
	"security scan db accept":             {Page: "components/security/ScannersCard.tsx", Route: "POST /api/security/scanners/db"},
	"security scan db import":             {TODO: "no route"},
	"security scan db refresh":            {TODO: "no route"},
	"security scan image driver":          {Page: "components/security/ScannersCard.tsx", Route: "PUT /api/config/keys"},
	"security scan install-osv-scanner":   {Page: "components/security/ScannersCard.tsx", Route: "GET /api/security/scanners"},
	"security scan reach disable":         {Page: "components/security/ReachSourceRow.tsx", Route: "PUT /api/security/reach/go-source"},
	"security scan reach enable":          {Page: "components/security/ReachSourceRow.tsx", Route: "PUT /api/security/reach/go-source"},
	"security scan status":                {Page: "components/security/ScannersCard.tsx", Route: "GET /api/security/scanners"},
	"security scan trivy-db accept":       {Page: "components/security/ScannersCard.tsx", Route: "POST /api/security/scanners/trivydb"},
	"security scan trivy-db refresh":      {TODO: "no route"},
	"security scanners audit":             {Page: "components/security/CustomScannersCard.tsx", Route: "GET /api/security/scanners/custom/audit"},
	"security scanners preview":           {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/preview"},
	"security scanners run":               {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/run"},
	"security scanners self-test":         {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/selftest"},
	"security scanners templates":         {Page: "components/security/CustomScannersCard.tsx", Route: "GET /api/security/scanners/custom"},
	"security trust accept":               {Page: "lib/trustChip.ts", Route: "POST /api/security/trust"},
	"security trust check":                {Page: "lib/trustChip.ts", Route: "GET /api/security/trust"},
	"security trust revoke":               {TODO: "no revoke route"},
	"security verify commits":             {Exempt: "machine: the CI verify step (writes the org lookup request for a pull request's commits)"},
	"security verify fetch":               {Exempt: "machine: the CI verify step with the CI credential"},
	"security verify template":            {Exempt: "machine: prints the CI required-workflow template the CI verify step runs"},
	"serve":                               {Exempt: "daemon: the MCP server on stdio, spawned by AI tools"},
	"service install":                     {Page: "pages/settings/StartAtLoginCard.tsx", Route: "POST /api/setup/login-start"},
	"service logs":                        {TODO: "no route"},
	"service start":                       {Exempt: "daemon: starts the server that serves the web UI"},
	"service status":                      {TODO: "no route"},
	"service stop":                        {Exempt: "daemon: stops the server that serves the web UI"},
	"service uninstall":                   {Exempt: "daemon: stops and removes the unit of the server that serves the web UI (the sign-in entry alone is Settings > Start at login)"},
	"service upgrade":                     {Exempt: "daemon: repoints the unit at the caller's binary and restarts the server that serves the web UI"},
	"sessions hold":                       {TODO: "no route"},
	"sessions holds":                      {TODO: "no route"},
	"sessions release":                    {TODO: "no route"},
	"setup autostart":                     {Page: "pages/settings/StartAtLoginCard.tsx", Route: "POST /api/setup/login-start"},
	"setup path":                          {Exempt: "bootstrap: Windows per-user Path of the install directory, for the shell the CLI itself runs in"},
	"shell-wrap preview":                  {Page: "pages/settings/ShellWrapCard.tsx", Route: "POST /api/shell-wrap/apply"},
	"start":                               {Exempt: "daemon: runs the proxy, watcher and dashboard in the foreground (the server that serves the web UI)"},
	"tag":                                 {Page: "components/sessiondetail/SessionEnrichmentHeader.tsx", Route: "POST /api/session/{id}/tags"},
	"tags rm":                             {Page: "components/TagManageList.tsx", Route: "POST /api/sessions/tags/manage"},
	"terminals reject":                    {Page: "components/HeldLaunches.tsx", Route: "POST /api/terminal/pending/{id}/reject"},
	"terminals stop":                      {TODO: "no route"},
	"terminals wait":                      {Exempt: "machine: a blocking wait that scripts and agents use to sequence a launch"},
	"uninstall":                           {Page: "pages/settings/SetupWizard.tsx", Route: "POST /api/setup/hooks"},
	"update check":                        {Page: "pages/settings/HealthSection.tsx", Route: "GET /api/update/status"},
	"update rollback":                     {Page: "pages/settings/UpdateRollbackControls.tsx", Route: "POST /api/update/apply"},
	"usage":                               {Exempt: "bootstrap: a one-shot cost table with no daemon and a throwaway database"},
	"vibe":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"watch":                               {Exempt: "daemon: the foreground fsnotify watcher"},
	"workspaces rm":                       {TODO: "no route"},
	"zcode":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"api routes":                          {Exempt: "help: prints the dashboard route table with each route's verb; changes nothing"},
}
